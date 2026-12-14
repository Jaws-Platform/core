package config

import (
	"encoding/json"
	"fmt"
	"maps"
	"slices"
	"strconv"
	"strings"

	"github.com/hashicorp/hcl/v2"
	"github.com/hashicorp/hcl/v2/hclsyntax"
	"github.com/zclconf/go-cty/cty"
	"github.com/zclconf/go-cty/cty/function"
)

// From Contract 0.15.0, platform declarations and their registry files may use
// HCL expressions over a shared set of local values. Project declarations,
// contract_version and registries stay literal. There are no functions and no
// inputs, so the normalized result depends only on the reviewed files.

// omitted marks an attribute whose expression evaluated to null.
type omitted struct{}

func expressionsAllowed(version any) bool {
	s, _ := version.(string)
	parts := strings.Split(s, ".")
	if len(parts) != 3 {
		return false
	}
	var n [3]int
	for i, p := range parts {
		v, err := strconv.Atoi(p)
		if err != nil {
			return false
		}
		n[i] = v
	}
	return n[0] > 0 || n[1] >= 15
}

func rangeProblem(r hcl.Range, field, format string, args ...any) error {
	return fmt.Errorf("%s:%d: %s: %s", r.Filename, r.Start.Line, field, fmt.Sprintf(format, args...))
}

// literalOnly rejects locals blocks in files that must stay literal.
func (d *declaration) literalOnly() error {
	for _, block := range d.file.Blocks {
		if block.Type != "locals" {
			continue
		}
		if d.project {
			return rangeProblem(block.TypeRange, "locals", "project declarations accept only literal values")
		}
		return rangeProblem(block.TypeRange, "locals", "expressions require contract 0.15.0 or later")
	}
	return nil
}

type localValue struct {
	expr hclsyntax.Expression
	name hcl.Range
}

// evaluateLocals reads every locals block across the platform files, orders
// them by their references and evaluates each once.
func evaluateLocals(files []*declaration, symbols map[string]cty.Value) (*hcl.EvalContext, error) {
	defs := map[string]localValue{}
	for _, f := range files {
		for _, block := range f.file.Blocks {
			if block.Type != "locals" {
				continue
			}
			if len(block.Labels) != 0 || len(block.Body.Blocks) != 0 {
				return nil, rangeProblem(block.TypeRange, "locals", "expected an unlabeled block of attributes")
			}
			for _, name := range slices.Sorted(maps.Keys(block.Body.Attributes)) {
				attr := block.Body.Attributes[name]
				if prev, ok := defs[name]; ok {
					return nil, rangeProblem(attr.NameRange, "local."+name, "duplicate local value; first defined at %s:%d",
						prev.name.Filename, prev.name.Start.Line)
				}
				defs[name] = localValue{attr.Expr, attr.NameRange}
			}
		}
	}
	deps := map[string][]string{}
	for _, name := range slices.Sorted(maps.Keys(defs)) {
		refs, err := checkExpression(defs[name].expr, "local."+name, func(ref string) bool { _, ok := defs[ref]; return ok }, symbols != nil)
		if err != nil {
			return nil, err
		}
		deps[name] = refs
	}

	ctx := &hcl.EvalContext{
		Variables: map[string]cty.Value{"local": cty.EmptyObjectVal},
		Functions: map[string]function.Function{},
	}
	maps.Copy(ctx.Variables, symbols)
	values := map[string]cty.Value{}
	state := map[string]int{} // 1 while visiting, 2 once evaluated
	var stack []string
	var visit func(string) error
	visit = func(name string) error {
		switch state[name] {
		case 2:
			return nil
		case 1:
			i := slices.Index(stack, name)
			loop := append(slices.Clone(stack[i:]), name)
			for j := range loop {
				loop[j] = "local." + loop[j]
			}
			return rangeProblem(defs[loop[0][6:]].name, loop[0], "cycle %s", strings.Join(loop, " -> "))
		}
		state[name] = 1
		stack = append(stack, name)
		for _, ref := range deps[name] {
			if err := visit(ref); err != nil {
				return err
			}
		}
		stack = stack[:len(stack)-1]
		ctx.Variables["local"] = cty.ObjectVal(values)
		if symbols != nil {
			if err := checkComputedKeys(defs[name].expr, ctx, "local."+name); err != nil {
				return err
			}
		}
		v, diags := defs[name].expr.Value(ctx)
		if diags.HasErrors() {
			return diagnosticProblem(diags, "local."+name)
		}
		if !v.IsWhollyKnown() {
			return rangeProblem(defs[name].expr.Range(), "local."+name, "value is not known")
		}
		values[name] = v
		state[name] = 2
		return nil
	}
	for _, name := range slices.Sorted(maps.Keys(defs)) {
		if err := visit(name); err != nil {
			return nil, err
		}
	}
	ctx.Variables["local"] = cty.ObjectVal(values)
	return ctx, nil
}

// checkExpression checks local dependencies, active iterators and the two
// reserved reference namespaces. It returns local dependencies in lexical order.
func checkExpression(expr hclsyntax.Expression, field string, defined func(string) bool, typed bool, iterators ...string) ([]string, error) {
	var err error
	hclsyntax.VisitAll(expr, func(node hclsyntax.Node) hcl.Diagnostics {
		if err != nil {
			return nil
		}
		switch n := node.(type) {
		case *hclsyntax.FunctionCallExpr:
			err = rangeProblem(n.NameRange, field, "functions are not supported in platform declarations; found %s()", n.Name)
		case *hclsyntax.ObjectConsExpr:
			seen := map[string]hcl.Range{}
			for _, item := range n.Items {
				key, diags := item.KeyExpr.Value(nil)
				if diags.HasErrors() || !key.IsKnown() || key.IsNull() || key.Type() != cty.String {
					continue
				}
				if first, exists := seen[key.AsString()]; exists {
					err = rangeProblem(item.KeyExpr.Range(), fieldPath(field, key.AsString()), "duplicate field, first declared at %s", first)
					return nil
				}
				seen[key.AsString()] = item.KeyExpr.Range()
			}
		}
		return nil
	})
	if err != nil {
		return nil, err
	}
	refs := map[string]bool{}
	for _, tr := range expr.Variables() {
		if typed && (tr.RootName() == "account" || tr.RootName() == "environment") {
			if len(tr) != 2 {
				return nil, rangeProblem(tr.SourceRange(), field, "expected a single literal selector on %s", tr.RootName())
			}
			continue
		}
		if slices.Contains(iterators, tr.RootName()) {
			continue
		}
		if tr.RootName() != "local" {
			return nil, rangeProblem(tr.SourceRange(), field, "only local values can be referenced; found %s", tr.RootName())
		}
		if len(tr) < 2 {
			return nil, rangeProblem(tr.SourceRange(), field, "expected local.<name>")
		}
		attr, ok := tr[1].(hcl.TraverseAttr)
		if !ok {
			return nil, rangeProblem(tr.SourceRange(), field, "expected local.<name>")
		}
		if !defined(attr.Name) {
			return nil, rangeProblem(tr.SourceRange(), field, "local.%s is not defined", attr.Name)
		}
		refs[attr.Name] = true
	}
	return slices.Sorted(maps.Keys(refs)), nil
}

func diagnosticProblem(diags hcl.Diagnostics, field string) error {
	for _, diag := range diags {
		if diag.Severity != hcl.DiagError {
			continue
		}
		msg := diag.Summary
		if diag.Detail != "" {
			msg += ": " + diag.Detail
		}
		if diag.Subject != nil {
			return rangeProblem(*diag.Subject, field, "%s", msg)
		}
		return fmt.Errorf("%s: %s", field, msg)
	}
	return fmt.Errorf("%s: %s", field, diags.Error())
}

// value evaluates one attribute and converts it to the shapes literal returns.
func (d *declaration) value(expr hclsyntax.Expression, field, parent, attr string) (any, error) {
	path, err := d.referencePath(expr, field, parent, attr)
	if err != nil {
		return nil, err
	}
	d.positions[field] = expr.Range()
	v, err := d.evaluate(expr, field)
	if err != nil {
		return nil, err
	}
	if v.IsNull() {
		return omitted{}, nil
	}
	if len(expr.Variables()) > 0 {
		d.computed[field] = true
	}
	return d.normalize(v, field, path)
}

func (d *declaration) evaluate(expr hclsyntax.Expression, field string) (cty.Value, error) {
	locals := d.eval
	for locals.Parent() != nil {
		locals = locals.Parent()
	}
	if _, err := checkExpression(expr, field, func(name string) bool {
		return locals.Variables["local"].Type().HasAttribute(name)
	}, d.typed, d.iterators...); err != nil {
		return cty.NilVal, err
	}
	if d.typed {
		if err := checkComputedKeys(expr, d.eval, field); err != nil {
			return cty.NilVal, err
		}
	}
	v, diags := expr.Value(d.eval)
	if diags.HasErrors() {
		return cty.NilVal, diagnosticProblem(diags, field)
	}
	if !v.IsWhollyKnown() {
		return cty.NilVal, rangeProblem(expr.Range(), field, "value is not known")
	}
	return v, nil
}

// dynamic generates one labeled block per element of for_each:
//
//	dynamic "account" {
//	  for_each = local.accounts
//	  labels   = [account.key]
//	  content {
//	    aws_account_id = account.value
//	  }
//	}
//
// Inside labels and content, the iterator (named after the block type unless
// iterator sets another name) has key and value. Maps and objects iterate in
// key order and lists in index order, so the result is deterministic.
func (d *declaration) dynamic(block *hclsyntax.Block, prefix string, allowed []string, result map[string]any) error {
	at := func(r hcl.Range, format string, args ...any) error {
		return rangeProblem(r, fieldPath(prefix, "dynamic"), format, args...)
	}
	if d.eval == nil {
		if d.project {
			return at(block.TypeRange, "project declarations accept only literal values")
		}
		return at(block.TypeRange, "expressions require contract 0.15.0 or later")
	}
	if len(block.Labels) != 1 {
		return at(block.TypeRange, "expected one quoted block type")
	}
	name, err := d.quoted(block.LabelRanges[0], fieldPath(prefix, "dynamic"))
	if err != nil {
		return err
	}
	field := fieldPath(prefix, name)
	if name == "build" && slices.Contains(allowed, name) {
		return at(block.LabelRanges[0], "a dynamic block cannot generate build")
	}
	if !slices.Contains(allowed, name) {
		return at(block.LabelRanges[0], "%s blocks are not supported here", name)
	}
	body := block.Body
	for attr := range body.Attributes {
		if !slices.Contains([]string{"for_each", "labels", "iterator"}, attr) {
			return at(body.Attributes[attr].NameRange, "unexpected %s; expected for_each, labels, iterator and one content block", attr)
		}
	}
	if len(body.Blocks) != 1 || body.Blocks[0].Type != "content" || len(body.Blocks[0].Labels) != 0 {
		return at(block.TypeRange, "expected exactly one content block")
	}
	each, labels := body.Attributes["for_each"], body.Attributes["labels"]
	if each == nil || labels == nil {
		return at(block.TypeRange, "for_each and labels are required")
	}
	iterator := name
	if attr := body.Attributes["iterator"]; attr != nil {
		tr, diags := hcl.AbsTraversalForExpr(attr.Expr)
		if diags.HasErrors() || len(tr) != 1 {
			return at(attr.Expr.Range(), "iterator must be a single name")
		}
		iterator = tr.RootName()
	}
	if d.typed && (iterator == "account" || iterator == "environment") || iterator == "local" || slices.Contains(d.iterators, iterator) {
		return at(block.TypeRange, "iterator %s is already in use; set iterator to another name", iterator)
	}
	collection, err := d.evaluate(each.Expr, field+".for_each")
	if err != nil {
		return err
	}
	if collection.IsNull() || !collection.CanIterateElements() {
		return at(each.Expr.Range(), "for_each must be a list, set, map or object")
	}
	outer, scope := d.eval, d.iterators
	defer func() { d.eval, d.iterators = outer, scope }()
	d.iterators = append(slices.Clone(scope), iterator)
	for it := collection.ElementIterator(); it.Next(); {
		key, value := it.Element()
		d.eval = outer.NewChild()
		d.eval.Variables = map[string]cty.Value{iterator: cty.ObjectVal(map[string]cty.Value{"key": key, "value": value})}
		got, err := d.evaluate(labels.Expr, field+".labels")
		if err != nil {
			return err
		}
		if got.IsNull() || !got.Type().IsTupleType() && !got.Type().IsListType() || got.LengthInt() != 1 {
			return at(labels.Expr.Range(), "labels must be a list of one string")
		}
		label := got.Index(cty.NumberIntVal(0))
		if label.IsNull() || label.Type() != cty.String || label.AsString() == "" {
			return at(labels.Expr.Range(), "labels must be a list of one string")
		}
		if err := d.entry(result, name, field, label.AsString(), labels.Expr.Range(), body.Blocks[0].Body); err != nil {
			return err
		}
	}
	return nil
}

func (d *declaration) normalize(v cty.Value, field string, path []string) (any, error) {
	if !v.IsWhollyKnown() {
		return nil, d.problem(field, "value is not known")
	}
	if v.IsNull() {
		return nil, d.problem(field, "null is only allowed as an attribute or object field value")
	}
	ty := v.Type()
	if ns := expectedReference(path); d.typed && ns != "" {
		if ty != referenceType || v.EncapsulatedValue().(*reference).namespace != ns {
			return nil, d.problem(field, "expected %s reference", ns)
		}
		return v.EncapsulatedValue().(*reference).name, nil
	}
	switch {
	case ty == cty.String:
		return v.AsString(), nil
	case ty == cty.Bool:
		return v.True(), nil
	case ty == cty.Number:
		n := v.AsBigFloat()
		if !n.IsInt() {
			return nil, d.problem(field, "expected a whole number, got %s", n.Text('g', -1))
		}
		return json.Number(n.Text('f', 0)), nil
	case ty.IsListType() || ty.IsTupleType() || ty.IsSetType():
		values := []any{}
		for it, i := v.ElementIterator(), 0; it.Next(); i++ {
			_, elem := it.Element()
			child := fmt.Sprintf("%s.%d", field, i)
			if elem.IsNull() {
				return nil, d.problem(child, "null is only allowed as an attribute or object field value")
			}
			item, err := d.normalize(elem, child, append(path, strconv.Itoa(i)))
			if err != nil {
				return nil, err
			}
			values = append(values, item)
		}
		return values, nil
	case ty.IsMapType() || ty.IsObjectType():
		values := map[string]any{}
		for it := v.ElementIterator(); it.Next(); {
			key, elem := it.Element()
			if elem.IsNull() {
				continue
			}
			child := fieldPath(field, key.AsString())
			item, err := d.normalize(elem, child, append(path, key.AsString()))
			if err != nil {
				return nil, err
			}
			values[key.AsString()] = item
		}
		return values, nil
	}
	return nil, d.problem(field, "unsupported value type %s", ty.FriendlyName())
}

// evaluated describes a computed value in a schema or policy error.
func (d *declaration) evaluated(field string) string {
	parts := strings.Split(field, ".")
	for i := len(parts); i > 0; i-- {
		if d.computed[strings.Join(parts[:i], ".")] {
			var value any = d.data
			for _, part := range parts {
				m, ok := value.(map[string]any)
				if !ok {
					if list, isList := value.([]any); isList {
						n, err := strconv.Atoi(part)
						if err != nil {
							n = slices.IndexFunc(list, func(s any) bool { return stageName(s) == part })
						}
						if n >= 0 && n < len(list) {
							value = list[n]
							continue
						}
					}
					return ""
				}
				value = m[part]
			}
			raw, err := json.Marshal(value)
			if err != nil {
				return ""
			}
			return fmt.Sprintf(" (evaluated to %s)", raw)
		}
	}
	return ""
}

// Normalized returns the evaluated platform declaration, with registries
// merged and map keys sorted, as the schema and policy checks read it.
func (p *Platform) Normalized() ([]byte, error) {
	raw, err := json.MarshalIndent(p.data, "", "  ")
	if err != nil {
		return nil, err
	}
	return append(raw, '\n'), nil
}
