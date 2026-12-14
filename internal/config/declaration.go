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
	"strconv"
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
	"organizations": {"organization"}, "identities": {"managed_group", "approver"},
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

const oneBuild = "expected one build block without a label"

func (d *declaration) body(body *hclsyntax.Body, prefix string, allowed []string) (map[string]any, error) {
	result := map[string]any{}
	for _, name := range slices.Sorted(maps.Keys(body.Attributes)) {
		attr := body.Attributes[name]
		field := fieldPath(prefix, name)
		d.positions[field] = attr.NameRange
		if slices.Contains(allowed, name) {
			if name == "build" {
				return nil, d.problem(field, oneBuild)
			}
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
		if name == "build" && slices.Contains(allowed, name) {
			if _, exists := result[name]; exists || len(block.Labels) != 0 {
				return nil, d.problem(field, oneBuild)
			}
			attrs, err := d.body(block.Body, field, nil)
			if err != nil {
				return nil, err
			}
			result[name] = attrs
			continue
		}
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
// Stages run in the order they are written, so they form a list and carry
// their label as a name. Every other block is an entry in a map.
func (d *declaration) entry(result map[string]any, name, field, label string, at hcl.Range, body *hclsyntax.Body) error {
	child := fieldPath(field, label)
	stages, _ := result[name].([]any)
	entries, _ := result[name].(map[string]any)
	if entries == nil && name != "stage" {
		entries = map[string]any{}
		result[name] = entries
	}
	_, exists := entries[label]
	if exists || slices.ContainsFunc(stages, func(s any) bool { return stageName(s) == label }) {
		return rangeProblem(at, child, "duplicate block label, first declared at %s", d.positions[child])
	}
	d.positions[child] = at
	attrs, err := d.body(body, child, nestedBlocks(name))
	if err != nil {
		return err
	}
	if name == "stage" {
		if _, written := attrs["name"]; written {
			return d.problem(child+".name", "unexpected field; the label names the stage")
		}
		attrs["name"] = label
		result[name] = append(stages, attrs)
		return nil
	}
	entries[label] = attrs
	return nil
}

func stageName(stage any) string {
	fields, _ := stage.(map[string]any)
	name, _ := fields["name"].(string)
	return name
}

// named joins a schema location into a field, with the label of a stage in
// place of its index.
func (d *declaration) named(location []string) string {
	parts := slices.Clone(location)
	var value any = d.data
	for i, part := range location {
		switch v := value.(type) {
		case map[string]any:
			value = v[part]
		case []any:
			n, err := strconv.Atoi(part)
			if err != nil || n < 0 || n >= len(v) {
				return strings.Join(parts, ".")
			}
			value = v[n]
			if name := stageName(value); name != "" && location[i-1] == "stage" {
				parts[i] = name
			}
		}
	}
	return strings.Join(parts, ".")
}

// cause follows a schema error to its first detail, or to a field name that is
// not allowed. A deployment has two forms, and one with stages is judged as the
// second, which is the service's.
func (d *declaration) cause(v *jsonschema.ValidationError) *jsonschema.ValidationError {
	for len(v.Causes) > 0 {
		if _, name := v.ErrorKind.(*kind.PropertyNames); name {
			return v
		}
		next := v.Causes[0]
		at := v.InstanceLocation
		if _, forms := v.ErrorKind.(*kind.OneOf); forms && len(v.Causes) == 2 && len(at) == 2 && at[0] == "deployment" {
			entries, _ := d.data["deployment"].(map[string]any)
			fields, _ := entries[at[1]].(map[string]any)
			for _, key := range []string{"pipeline", "build", "stage"} {
				if _, ok := fields[key]; ok {
					next = v.Causes[1]
				}
			}
		}
		v = next
	}
	return v
}

func nestedBlocks(parent string) []string {
	switch parent {
	case "organization", "ou":
		return []string{"ou", "access"}
	case "account":
		return []string{"access"}
	case "pipeline", "deployment": // Schemas before 0.22.0 refuse both blocks.
		return []string{"build", "stage"}
	default:
		return nil
	}
}

// parseDeclaration reads the syntax only. read normalizes it into data.
func parseDeclaration(root *os.Root, name string) (*declaration, error) {
	path := filepath.Join(root.Name(), name)
	src, err := readHCL(root, name)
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
func (d *declaration) parseRegistries(root *os.Root) ([]registry, error) {
	raw, err := d.header("registries")
	if raw == nil || err != nil {
		return nil, err
	}
	names, ok := raw.([]any)
	if !ok {
		return nil, d.problem("registries", "expected a list")
	}
	dir := filepath.Join(filepath.Dir(d.path), "registries")
	var regs []registry
	for _, v := range names {
		name, _ := v.(string)
		if _, ok := registryBlocks[name]; !ok {
			return nil, d.problem("registries", "unknown registry %v", v)
		}
		if info, err := root.Lstat("registries"); err != nil || !info.IsDir() {
			return nil, d.problem("registries", "expected a real directory at %s", dir)
		}
		reg, err := parseDeclaration(root, filepath.Join("registries", name+".hcl"))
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
			if entries == nil && block == "approver" {
				continue // Schemas before 0.22.0 do not have it.
			}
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
	root, name, err := openEntry(path, typ)
	if err != nil {
		return nil, err
	}
	defer root.Close()
	if typ != "platform" {
		return readProjectFile(root, name, "deployment", "job", "resource")
	}
	d, err := parseDeclaration(root, name)
	if err != nil {
		return nil, err
	}
	version, err := d.header("contract_version")
	if err != nil {
		return nil, err
	}
	regs, err := d.parseRegistries(root)
	if err != nil {
		return nil, err
	}
	files := []*declaration{d}
	for _, r := range regs {
		files = append(files, r.declaration)
	}
	if expressionsAllowed(version) {
		var symbols map[string]cty.Value
		if typedVersion(version) {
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

// readProjectFile reads a file that a project keeps, in which every value is
// literal.
func readProjectFile(root *os.Root, name string, blocks ...string) (*declaration, error) {
	d, err := parseDeclaration(root, name)
	if err != nil {
		return nil, err
	}
	return d, d.readLiteral(blocks...)
}

func (d *declaration) readLiteral(blocks ...string) error {
	d.project = true
	if err := d.literalOnly(); err != nil {
		return err
	}
	return d.read(blocks)
}

func (d *declaration) validate(typ string) error {
	name := typ + ".schema.json"
	version, _ := d.data["contract_version"].(string)
	schemas, err := contract.SchemasFor(version)
	if err != nil {
		return d.problem("contract_version", "unsupported Contract version %q; use 0.11.0 through 0.20.0, or 0.22.0", version)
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
			v = d.cause(v)
			if _, key := v.ErrorKind.(*kind.PropertyNames); key {
				if one, err := c.Compile(name + "#/$defs/pipeline"); err == nil {
					if err := d.pipelineFields(one); err != nil {
						return err
					}
				}
				for len(v.Causes) > 0 {
					v = v.Causes[0]
				}
			}
			parts := v.InstanceLocation
			if len(parts) > 1 && parts[0] == "pipeline" && writesPipelines(version) {
				entries, _ := d.data["pipeline"].(map[string]any)
				if fields, _ := entries[parts[1]].(map[string]any); fields["stage"] != nil && fields["workload"] == "container-service" {
					// The contract's package explains its own limits better.
					if _, err := d.template(parts[1], fields); err != nil {
						return err
					}
				}
			}
			if extra, ok := v.ErrorKind.(*kind.AdditionalProperties); ok && len(extra.Properties) > 0 {
				parts = append(slices.Clone(parts), extra.Properties[0])
			}
			field := d.named(parts)
			return d.problem(field, "%s%s", v, d.evaluated(field))
		}
		return err
	}
	return nil
}

// pipelineFields reports a field that a pipeline's workload does not take. It
// checks one pipeline at a time because jsonschema v6.0.3 does not copy the
// location of a property name error, and checking the next block overwrites it.
func (d *declaration) pipelineFields(schema *jsonschema.Schema) error {
	entries, _ := d.data["pipeline"].(map[string]any)
	for _, name := range slices.Sorted(maps.Keys(entries)) {
		var v *jsonschema.ValidationError
		if !errors.As(schema.Validate(entries[name]), &v) {
			continue
		}
		if bad, ok := d.cause(v).ErrorKind.(*kind.PropertyNames); ok {
			fields, _ := entries[name].(map[string]any)
			return d.problem("pipeline."+name+"."+bad.Property, "unexpected field for workload %q", fields["workload"])
		}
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
		// A template's digest covers the order of its choices.
		if len(path) == 3 && path[0] == "application" && path[2] == "environments" ||
			path[0] == "pipeline" && path[len(path)-1] == "one_of" {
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
