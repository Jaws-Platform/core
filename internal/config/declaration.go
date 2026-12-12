package config

import (
	"bytes"
	"crypto/sha256"
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strings"

	"github.com/Jaws-Platform/contract"
	"github.com/dlclark/regexp2"
	"github.com/hashicorp/hcl/v2"
	"github.com/hashicorp/hcl/v2/hclsyntax"
	"github.com/santhosh-tekuri/jsonschema/v6"
	"github.com/santhosh-tekuri/jsonschema/v6/kind"
	"github.com/zclconf/go-cty/cty"
)

var registryBlocks = map[string][]string{
	"accounts": {"account"}, "sites": {"site"}, "pipelines": {"pipeline"},
	"organizations": {"organization"}, "identities": {"managed_group"},
	"profiles": {"profile"}, "projects": {"project"}, "infrastructure": {"infrastructure"},
	"applications": {"application"}, "environments": {"environment"},
	// Legacy blocks remain parseable for read-only upgrade diagnostics.
	"onboarding": {"onboarding"}, "resource_types": {"resource_type"},
	"contacts": {"primary_contact", "alternate_contact"},
}

type declaration struct {
	path      string
	source    []byte
	data      map[string]any
	positions map[string]hcl.Range
	revision  string

	file      *hclsyntax.Body
	typed     bool
	project   bool
	eval      *hcl.EvalContext // nil while the declaration is literal-only
	computed  map[string]bool  // fields whose value came from an expression
	iterators []string         // dynamic block iterators in scope
}

// These contract versions grant pipelines at the repository level. Validation
// still requires the exact schema pinned in the binary for normal operations.
func (d *declaration) legacyOperations() bool {
	version := d.data["contract_version"]
	return version == "0.5.0" || version == "0.6.0"
}

var selectionIndex = regexp.MustCompile(`(environments|approval_required_in)\.([0-9]+)$`)

func (d *declaration) problem(field, format string, args ...any) error {
	loc := hcl.Range{Filename: d.path, Start: hcl.Pos{Line: 1}}
	for key := field; key != ""; {
		if r, ok := d.positions[key]; ok {
			loc = r
			break
		}
		i := strings.LastIndexByte(key, '.')
		if i < 0 {
			break
		}
		key = key[:i]
	}
	if d.typed {
		field = selectionIndex.ReplaceAllString(field, "${1}[${2}]")
	}
	return fmt.Errorf("%s:%d: %s: %s", loc.Filename, loc.Start.Line, field, fmt.Sprintf(format, args...))
}

func fieldPath(prefix, name string) string {
	if prefix == "" {
		return name
	}
	return prefix + "." + name
}

func (d *declaration) quoted(r hcl.Range, field string) (string, error) {
	raw := r.SliceBytes(d.source)
	if bytes.Contains(raw, []byte("${")) || bytes.Contains(raw, []byte("%{")) {
		return "", d.problem(field, "templates are unsupported")
	}
	var s string
	if err := json.Unmarshal(raw, &s); err != nil {
		return "", d.problem(field, "expected a quoted literal string")
	}
	return s, nil
}

func (d *declaration) literal(expr hclsyntax.Expression, field string) (any, error) {
	d.positions[field] = expr.Range()
	switch e := expr.(type) {
	case *hclsyntax.TemplateExpr, *hclsyntax.TemplateWrapExpr:
		return d.quoted(e.Range(), field)
	case *hclsyntax.LiteralValueExpr:
		if e.Val.Type() == cty.Bool {
			return e.Val.True(), nil
		}
		raw := string(e.Range().SliceBytes(d.source))
		if e.Val.Type() == cty.Number && strings.Trim(raw, "0123456789") == "" {
			return json.Number(raw), nil
		}
	case *hclsyntax.TupleConsExpr:
		values := make([]any, 0, len(e.Exprs))
		for i, item := range e.Exprs {
			v, err := d.literal(item, fmt.Sprintf("%s.%d", field, i))
			if err != nil {
				return nil, err
			}
			values = append(values, v)
		}
		return values, nil
	case *hclsyntax.ObjectConsExpr:
		values := map[string]any{}
		for _, item := range e.Items {
			r := item.KeyExpr.Range()
			name := string(r.SliceBytes(d.source))
			if strings.HasPrefix(name, "\"") {
				var err error
				name, err = d.quoted(r, field)
				if err != nil {
					return nil, err
				}
			} else if !hclsyntax.ValidIdentifier(name) {
				return nil, d.problem(field, "expected a literal field name")
			}
			child := fieldPath(field, name)
			if _, ok := values[name]; ok {
				return nil, d.problem(child, "duplicate field")
			}
			v, err := d.literal(item.ValueExpr, child)
			if err != nil {
				return nil, err
			}
			values[name] = v
		}
		return values, nil
	}
	return nil, d.problem(field, "expected a literal value")
}

// originReference admits one traversal only. All other fields still use the
// literal parser. The normalized value contains no executable HCL.
func (d *declaration) originReference(expr hclsyntax.Expression, field string) (map[string]any, error) {
	d.positions[field] = expr.Range()
	bad := func() (map[string]any, error) {
		return nil, d.problem(field, "expected an unquoted resource.<label>.origin traversal")
	}
	ref, ok := expr.(*hclsyntax.ScopeTraversalExpr)
	if !ok || len(ref.Traversal) != 3 || ref.Traversal.RootName() != "resource" {
		return bad()
	}
	resource, resourceOK := ref.Traversal[1].(hcl.TraverseAttr)
	output, outputOK := ref.Traversal[2].(hcl.TraverseAttr)
	if !resourceOK || !outputOK || output.Name != "origin" {
		return bad()
	}
	return map[string]any{"resource": resource.Name, "capability": output.Name}, nil
}

func (d *declaration) body(body *hclsyntax.Body, prefix string, allowed []string) (map[string]any, error) {
	result := map[string]any{}
	for _, name := range slices.Sorted(maps.Keys(body.Attributes)) {
		attr := body.Attributes[name]
		field := fieldPath(prefix, name)
		d.positions[field] = attr.NameRange
		if slices.Contains(allowed, name) {
			return nil, d.problem(field, "expected a labeled block")
		}
		var val any
		var err error
		switch {
		case name == "origin" && strings.HasPrefix(prefix, "resource."):
			val, err = d.originReference(attr.Expr, field)
		case d.eval == nil || field == "contract_version" || field == "registries":
			val, err = d.literal(attr.Expr, field)
		default:
			val, err = d.value(attr.Expr, field, strings.SplitN(prefix, ".", 2)[0], name)
		}
		if err != nil {
			return nil, err
		}
		if _, null := val.(omitted); !null {
			result[name] = val
		}
	}
	for _, block := range body.Blocks {
		name := block.Type
		if name == "locals" && prefix == "" {
			continue // Checked by literalOnly or evaluated by evaluateLocals.
		}
		if name == "dynamic" {
			if err := d.dynamic(block, prefix, allowed, result); err != nil {
				return nil, err
			}
			continue
		}
		field := fieldPath(prefix, name)
		d.positions[field] = block.TypeRange
		if !slices.Contains(allowed, name) || len(block.Labels) != 1 {
			return nil, d.problem(field, "expected a supported block with one quoted label")
		}
		label, err := d.quoted(block.LabelRanges[0], field)
		if err != nil {
			return nil, err
		}
		if err := d.entry(result, name, field, label, block.LabelRanges[0], block.Body); err != nil {
			return nil, err
		}
	}
	return result, nil
}

// entry normalizes one labeled block, written or generated, into its parent.
func (d *declaration) entry(result map[string]any, name, field, label string, at hcl.Range, body *hclsyntax.Body) error {
	entries, _ := result[name].(map[string]any)
	if entries == nil {
		entries = map[string]any{}
		result[name] = entries
	}
	child := fieldPath(field, label)
	if _, exists := entries[label]; exists {
		return rangeProblem(at, child, "duplicate block label, first declared at %s", d.positions[child])
	}
	d.positions[child] = at
	attrs, err := d.body(body, child, nestedBlocks(name))
	if err != nil {
		return err
	}
	entries[label] = attrs
	return nil
}

func nestedBlocks(parent string) []string {
	switch parent {
	case "organization", "ou":
		return []string{"ou", "access"}
	case "account":
		return []string{"access"}
	default:
		return nil
	}
}

// parseDeclaration reads the syntax only. read normalizes it into data.
func parseDeclaration(path string) (*declaration, error) {
	if filepath.Ext(path) != ".hcl" {
		return nil, fmt.Errorf("%s: expected a .hcl declaration", path)
	}
	src, err := os.ReadFile(path)
	if err != nil {
		return nil, err
	}
	file, diags := hclsyntax.ParseConfig(src, path, hcl.InitialPos)
	if diags.HasErrors() {
		return nil, errors.New(diags.Error())
	}
	return &declaration{path: path, source: src, positions: map[string]hcl.Range{}, computed: map[string]bool{},
		file: file.Body.(*hclsyntax.Body)}, nil
}

func (d *declaration) read(allowed []string) (err error) {
	d.data, err = d.body(d.file, "", allowed)
	return err
}

// header reads a top-level field that must stay literal in every version.
func (d *declaration) header(name string) (any, error) {
	attr, ok := d.file.Attributes[name]
	if !ok {
		return nil, nil
	}
	return d.literal(attr.Expr, name)
}

type registry struct {
	name string
	*declaration
}

// parseRegistries parses each listed registry file without normalizing it, so
// local values from every file are known before any attribute is evaluated.
func (d *declaration) parseRegistries() ([]registry, error) {
	raw, err := d.header("registries")
	if raw == nil || err != nil {
		return nil, err
	}
	names, ok := raw.([]any)
	if !ok {
		return nil, d.problem("registries", "expected a list")
	}
	root, err := filepath.EvalSymlinks(filepath.Dir(d.path))
	if err != nil {
		return nil, err
	}
	var regs []registry
	for _, v := range names {
		name, _ := v.(string)
		if _, ok := registryBlocks[name]; !ok {
			return nil, d.problem("registries", "unknown registry %v", v)
		}
		path := filepath.Join(root, "registries", name+".hcl")
		real, err := filepath.EvalSymlinks(path)
		if err != nil || real != path {
			return nil, d.problem("registries", "expected a regular file at %s", path)
		}
		info, err := os.Stat(path)
		if err != nil || !info.Mode().IsRegular() {
			return nil, d.problem("registries", "expected a regular file at %s", path)
		}
		reg, err := parseDeclaration(path)
		if err != nil {
			return nil, err
		}
		regs = append(regs, registry{name, reg})
	}
	return regs, nil
}

func (d *declaration) loadRegistries(regs []registry) error {
	for _, r := range regs {
		name, reg, path := r.name, r.declaration, r.path
		blocks := registryBlocks[name]
		if err := reg.read(platformBlocks()); err != nil {
			return err
		}
		for _, field := range slices.Sorted(maps.Keys(reg.data)) {
			if !slices.Contains(blocks, field) {
				return reg.problem(field, "%s accepts only %s blocks", name, strings.Join(blocks, " and "))
			}
		}
		for _, block := range blocks {
			if _, exists := d.data[block]; exists {
				return d.problem(block, "declare all %s blocks in %s", block, path)
			}
			entries := reg.data[block]
			if entries == nil {
				entries = map[string]any{}
			}
			d.data[block] = entries
		}
		maps.Copy(d.positions, reg.positions)
		maps.Copy(d.computed, reg.computed)
	}
	return nil
}

func platformBlocks() []string {
	var allowed []string
	for _, blocks := range registryBlocks {
		allowed = append(allowed, blocks...)
	}
	return allowed
}

func readDeclaration(path, typ string) (*declaration, error) {
	d, err := parseDeclaration(path)
	if err != nil {
		return nil, err
	}
	if typ != "platform" {
		d.project = true
		if err := d.literalOnly(); err != nil {
			return nil, err
		}
		return d, d.read([]string{"deployment", "job", "resource"})
	}
	version, err := d.header("contract_version")
	if err != nil {
		return nil, err
	}
	regs, err := d.parseRegistries()
	if err != nil {
		return nil, err
	}
	files := []*declaration{d}
	for _, r := range regs {
		files = append(files, r.declaration)
	}
	if expressionsAllowed(version) {
		var symbols map[string]cty.Value
		if version == applicationVersion {
			symbols, err = referenceSymbols(files)
			if err != nil {
				return nil, err
			}
		}
		ctx, err := evaluateLocals(files, symbols)
		if err != nil {
			return nil, err
		}
		for _, f := range files {
			f.eval = ctx
		}
	} else {
		for _, f := range files {
			if err := f.literalOnly(); err != nil {
				return nil, err
			}
		}
	}
	if err := d.read(platformBlocks()); err != nil {
		return nil, err
	}
	return d, d.loadRegistries(regs)
}

func (d *declaration) validate(typ string) error {
	name := typ + ".schema.json"
	version, _ := d.data["contract_version"].(string)
	schemas, err := contract.SchemasFor(version)
	if err != nil {
		return d.problem("contract_version", "unsupported Contract version %q; use 0.11.0, 0.12.0, 0.13.0, 0.14.0, 0.15.0 or 0.16.0", version)
	}
	file, err := schemas.Open(name)
	if err != nil {
		return err
	}
	defer file.Close()
	resource, err := jsonschema.UnmarshalJSON(file)
	if err != nil {
		return err
	}
	c := jsonschema.NewCompiler()
	c.AssertFormat()
	c.UseRegexpEngine(compilePattern)
	if err = c.AddResource(name, resource); err != nil {
		return err
	}
	schema, err := c.Compile(name)
	if err != nil {
		return err
	}
	if err = schema.Validate(d.data); err != nil {
		var v *jsonschema.ValidationError
		if errors.As(err, &v) {
			for len(v.Causes) > 0 {
				v = v.Causes[0]
			}
			parts := v.InstanceLocation
			if extra, ok := v.ErrorKind.(*kind.AdditionalProperties); ok && len(extra.Properties) > 0 {
				parts = append(slices.Clone(parts), extra.Properties[0])
			}
			field := strings.Join(parts, ".")
			return d.problem(field, "%s%s", v, d.evaluated(field))
		}
		return err
	}
	return nil
}

func (d *declaration) decode(out any) error {
	data := d.data
	if _, platform := out.(*Platform); platform {
		data = policyFields(data)
	}
	raw, err := json.Marshal(data)
	if err != nil {
		return err
	}
	// JSON orders the normalized map keys, including all operational registry fields.
	d.revision = fmt.Sprintf("%x", sha256.Sum256(raw))
	return json.Unmarshal(raw, out)
}

// Presentation fields stay in the parsed HCL for catalog consumers. Exclude
// them only on the blocks that declare them. A managed group's display_name
// and nested policy keys with the same spelling still identify real authority.
func policyFields(data map[string]any) map[string]any {
	policy := maps.Clone(data)
	for _, kind := range []string{"environment", "organization", "account", "application", "project", "infrastructure", "pipeline", "profile", "site"} {
		if entries, ok := data[kind].(map[string]any); ok {
			policy[kind] = operationalBlocks(entries)
		}
	}
	return policy
}

func operationalBlocks(entries map[string]any) map[string]any {
	blocks := maps.Clone(entries)
	for name, block := range entries {
		attrs, ok := block.(map[string]any)
		if !ok {
			continue // The schema reports invalid block types.
		}
		fields := maps.Clone(attrs)
		for _, key := range []string{"display_name", "description", "homepage", "icon", "tags"} {
			delete(fields, key)
		}
		if children, ok := fields["ou"].(map[string]any); ok {
			fields["ou"] = operationalBlocks(children)
		}
		if children, ok := fields["projects"].(map[string]any); ok {
			fields["projects"] = operationalBlocks(children)
		}
		blocks[name] = fields
	}
	return blocks
}

// The contract uses ECMAScript patterns, including Unicode escapes in file keys.
type schemaPattern struct{ *regexp2.Regexp }

func (p schemaPattern) MatchString(value string) bool {
	matched, err := p.Regexp.MatchString(value)
	return err == nil && matched
}

func compilePattern(pattern string) (jsonschema.Regexp, error) {
	re, err := regexp2.Compile(pattern, regexp2.ECMAScript)
	if err != nil {
		return nil, err
	}
	return schemaPattern{re}, nil
}

// In 0.16 string lists are sets except for the application's account order.
// Preserve arrays of objects (stages and gates) exactly as reviewed.
func canonical(value any, path ...string) any {
	switch v := value.(type) {
	case map[string]any:
		out := maps.Clone(v)
		for key, item := range v {
			out[key] = canonical(item, append(path, key)...)
		}
		return out
	case []any:
		if len(path) == 3 && path[0] == "application" && path[2] == "environments" {
			return v
		}
		items := make([]string, len(v))
		for i, item := range v {
			s, ok := item.(string)
			if !ok {
				return v
			}
			items[i] = s
		}
		slices.Sort(items)
		return items
	}
	return value
}
