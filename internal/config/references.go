package config

import (
	"fmt"
	"reflect"
	"slices"

	"github.com/hashicorp/hcl/v2"
	"github.com/hashicorp/hcl/v2/hclsyntax"
	"github.com/zclconf/go-cty/cty"
)

// Typed environment and account references start in applicationVersion and
// continue in every later version.
const applicationVersion = "0.16.0"

func typedVersion(version any) bool {
	return version == applicationVersion || version == "0.17.0" || version == "0.18.0" || version == "0.19.0" || version == "0.20.0" || version == "0.22.0"
}

// writesPipelines reports whether owners write service pipelines as templates
// and projects write them out. Every later version must be added here too.
func writesPipelines(version any) bool { return version == "0.22.0" }

// A capsule cannot be forged with an HCL object or converted from a string.
// Collect symbols before evaluation so dynamic labels and forward references
// work. Inventory membership is checked after all registries are merged.
type reference struct{ namespace, name string }

var referenceType = cty.Capsule("placement reference", reflect.TypeOf(reference{}))

func referenceSymbols(files []*declaration) (map[string]cty.Value, error) {
	symbols := map[string]map[string]cty.Value{"environment": {}, "account": {}}
	var err error
	for _, f := range files {
		f.typed = true
		hclsyntax.VisitAll(f.file, func(node hclsyntax.Node) hcl.Diagnostics {
			if err != nil {
				return nil
			}
			switch n := node.(type) {
			case *hclsyntax.ForExpr:
				if symbols[n.KeyVar] != nil || symbols[n.ValVar] != nil {
					err = rangeProblem(n.Range(), "iterator", "reserved reference namespace")
				}
			case *hclsyntax.TemplateWrapExpr:
				for _, tr := range n.Variables() {
					if symbols[tr.RootName()] != nil {
						err = rangeProblem(n.Range(), "template", "use a direct reference instead of interpolation")
					}
				}
			case *hclsyntax.ScopeTraversalExpr:
				tr := n.Traversal
				ns := tr.RootName()
				if symbols[ns] == nil || len(tr) == 1 {
					return nil
				}
				var name string
				if len(tr) == 2 {
					switch part := tr[1].(type) {
					case hcl.TraverseAttr:
						name = part.Name
					case hcl.TraverseIndex:
						if part.Key.Type() == cty.String {
							name = part.Key.AsString()
						}
					}
				}
				if name == "" {
					err = rangeProblem(n.Range(), ns, "expected one literal reference selector")
					return nil
				}
				symbols[ns][name] = cty.CapsuleVal(referenceType, &reference{ns, name})
			}
			return nil
		})
		if err != nil {
			return nil, err
		}
	}
	return map[string]cty.Value{"environment": cty.ObjectVal(symbols["environment"]), "account": cty.ObjectVal(symbols["account"])}, nil
}

// The path is structural. Dots in project IDs must never select another field.
func expectedReference(path []string) string {
	if len(path) == 2 && (path[0] == "account" || path[0] == "pipeline") && path[1] == "environment" {
		return "environment"
	}
	if len(path) < 3 || path[0] != "application" {
		return ""
	}
	if len(path) == 3 {
		switch path[1] {
		case "supported_environments":
			return "environment"
		case "environments":
			return "account"
		}
	}
	if path[1] == "projects" {
		if len(path) == 5 && path[3] == "environments" {
			return "environment"
		}
		if len(path) == 7 && path[3] == "infrastructure_grants" && (path[5] == "environments" || path[5] == "approval_required_in") {
			return "environment"
		}
	}
	return ""
}

func (d *declaration) remember(expr hclsyntax.Expression, field string) {
	d.positions[field] = expr.Range()
	switch e := expr.(type) {
	case *hclsyntax.TupleConsExpr:
		for i, item := range e.Exprs {
			d.remember(item, fmt.Sprintf("%s.%d", field, i))
		}
	case *hclsyntax.ObjectConsExpr:
		for _, item := range e.Items {
			if key, diags := item.KeyExpr.Value(nil); !diags.HasErrors() && key.Type() == cty.String && !key.IsNull() {
				d.remember(item.ValueExpr, fieldPath(field, key.AsString()))
			}
		}
	}
}

func (d *declaration) referencePath(expr hclsyntax.Expression, field, parent, attr string) ([]string, error) {
	if !d.typed {
		return nil, nil
	}
	d.remember(expr, field)
	if parent == "account" && attr == "environment" {
		tr, ok := expr.(*hclsyntax.ScopeTraversalExpr)
		if ok && slices.Contains(d.iterators, tr.Traversal.RootName()) {
			t := tr.Traversal
			if len(t) == 3 {
				a, _ := t[1].(hcl.TraverseAttr)
				b, _ := t[2].(hcl.TraverseAttr)
				if a.Name == "value" && b.Name == "environment" {
					return []string{parent, attr}, nil
				}
			}
		}
		if !ok || tr.Traversal.RootName() != "environment" {
			return nil, d.problem(field, "expected environment reference or iterator.value.environment")
		}
	}
	return []string{parent, attr}, nil
}

// HCL object literals can overwrite an earlier key when two expressions
// evaluate to the same string. Recheck keys with the available local and
// dynamic iterator values before constructing an enrollment or local table.
func checkComputedKeys(expr hclsyntax.Expression, ctx *hcl.EvalContext, field string) error {
	var err error
	hclsyntax.VisitAll(expr, func(node hclsyntax.Node) hcl.Diagnostics {
		if err != nil {
			return nil
		}
		switch object := node.(type) {
		case *hclsyntax.TemplateWrapExpr:
			// A single interpolation preserves the inner type, even for a capsule.
			if v, diags := object.Value(ctx); !diags.HasErrors() && v.Type() == referenceType {
				err = rangeProblem(object.Range(), field, "interpolation cannot select a reference")
			}
		case *hclsyntax.ObjectConsExpr:
			seen := map[string]hcl.Range{}
			for _, item := range object.Items {
				key, diags := item.KeyExpr.Value(ctx)
				if diags.HasErrors() || key.IsNull() || !key.IsKnown() || key.Type() != cty.String {
					continue
				}
				name := key.AsString()
				if prev, ok := seen[name]; ok {
					err = rangeProblem(item.KeyExpr.Range(), fieldPath(field, name), "duplicate field, first declared at %s", prev)
					break
				}
				seen[name] = item.KeyExpr.Range()
			}
		}
		return nil
	})
	return err
}
