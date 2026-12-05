// Package rootmod reads what stowage-deploy needs of a root module before running it, by parsing
// its *.tf, *.tofu, *.tf.json and *.tofu.json files with HCL (never by regex): the variables it
// declares (contract rule 3), its backend (rule 1), its encryption block (rule 2) and its override
// files (none allowed). It also checks a value against a variable's declared type.
package rootmod

import (
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"sort"
	"strings"

	"github.com/hashicorp/hcl/v2"
	"github.com/hashicorp/hcl/v2/ext/typeexpr"
	"github.com/hashicorp/hcl/v2/hclparse"
	"github.com/hashicorp/hcl/v2/hclsyntax"
	"github.com/hashicorp/hcl/v2/hclwrite"
	"github.com/zclconf/go-cty/cty"
	"github.com/zclconf/go-cty/cty/convert"
	ctyjson "github.com/zclconf/go-cty/cty/json"
)

// Variable is one `variable` block of a root.
type Variable struct {
	Name string
	// Type is the declared type constraint (cty.DynamicPseudoType when none: any).
	Type cty.Type
	// Typed is whether a type is declared: OpenTofu reads a TF_VAR_* of an untyped or primitive
	// variable literally, and any other as an HCL expression.
	Typed      bool
	Sensitive  bool
	Ephemeral  bool
	Nullable   bool // OpenTofu's default: true
	HasDefault bool
}

// Root is a root module as read from its files.
type Root struct {
	Dir       string
	Variables map[string]*Variable
	// Backends is the kind of each `backend` block (one, for a root that meets rule 1).
	Backends []string
	// BackendSettings is whether a backend block sets anything (rule 1: it is empty; the tool
	// gives the rest).
	BackendSettings bool
	// Encryption is whether a `terraform { encryption {} }` block is declared.
	Encryption bool
	// KeyProviders and Methods are the encryption block's <type>.<name>s.
	KeyProviders, Methods []string
}

var (
	fileSchema = &hcl.BodySchema{Blocks: []hcl.BlockHeaderSchema{
		{Type: "variable", LabelNames: []string{"name"}},
		{Type: "terraform"},
	}}
	terraformSchema = &hcl.BodySchema{Blocks: []hcl.BlockHeaderSchema{
		{Type: "backend", LabelNames: []string{"type"}},
		{Type: "encryption"},
	}}
	encryptionSchema = &hcl.BodySchema{Blocks: []hcl.BlockHeaderSchema{
		{Type: "key_provider", LabelNames: []string{"type", "name"}},
		{Type: "method", LabelNames: []string{"type", "name"}},
	}}
	variableSchema = &hcl.BodySchema{Attributes: []hcl.AttributeSchema{
		{Name: "type"}, {Name: "default"}, {Name: "sensitive"}, {Name: "ephemeral"}, {Name: "nullable"},
	}}
)

// files is the root's configuration files as OpenTofu loads them: a .tofu file takes the place of
// the .tf file of the same name (and .tofu.json of .tf.json).
func files(dir string) (cfg, overrides []string, err error) {
	entries, err := os.ReadDir(dir)
	if err != nil {
		return nil, nil, err
	}
	have := map[string]bool{}
	for _, e := range entries {
		if !e.IsDir() {
			have[e.Name()] = true
		}
	}
	for name := range have {
		var base string
		switch {
		case strings.HasSuffix(name, ".tf"):
			if have[strings.TrimSuffix(name, ".tf")+".tofu"] {
				continue
			}
			base = strings.TrimSuffix(name, ".tf")
		case strings.HasSuffix(name, ".tf.json"):
			if have[strings.TrimSuffix(name, ".tf.json")+".tofu.json"] {
				continue
			}
			base = strings.TrimSuffix(name, ".tf.json")
		case strings.HasSuffix(name, ".tofu.json"):
			base = strings.TrimSuffix(name, ".tofu.json")
		case strings.HasSuffix(name, ".tofu"):
			base = strings.TrimSuffix(name, ".tofu")
		default:
			continue
		}
		if strings.HasPrefix(name, ".") {
			continue
		}
		if base == "override" || strings.HasSuffix(base, "_override") {
			overrides = append(overrides, name)
			continue
		}
		cfg = append(cfg, filepath.Join(dir, name))
	}
	sort.Strings(cfg)
	sort.Strings(overrides)
	return cfg, overrides, nil
}

// Read parses the root module in dir and checks rules 1 and 2 of the contract on it: no override
// file, one backend of kind backendKind, no encryption block but the contract's.
func Read(dir, backendKind string) (*Root, error) {
	r, overrides, err := parse(dir)
	if err != nil {
		return nil, err
	}
	if len(overrides) > 0 {
		return nil, fmt.Errorf("%s: an override file (%s): the root contract allows none (rule 1)", dir, strings.Join(overrides, ", "))
	}
	if len(r.Backends) != 1 || r.Backends[0] != backendKind {
		return nil, fmt.Errorf("%s: the root declares backend %v; the contract wants one empty `backend %q {}` (rule 1)", dir, r.Backends, backendKind)
	}
	if r.BackendSettings {
		return nil, fmt.Errorf("%s: the root's backend block sets something; the contract wants it empty, the rest given by stowage-deploy (rule 1)", dir)
	}
	if r.Encryption {
		kp, m := strings.Join(r.KeyProviders, ","), strings.Join(r.Methods, ",")
		if kp != "pbkdf2.state" || m != "aes_gcm.state" {
			return nil, fmt.Errorf("%s: the root's encryption block declares key providers [%s] and methods [%s]; the contract allows only pbkdf2.state and aes_gcm.state (rule 2)", dir, kp, m)
		}
	}
	return r, nil
}

func parse(dir string) (*Root, []string, error) {
	cfg, overrides, err := files(dir)
	if err != nil {
		return nil, nil, err
	}
	if len(cfg) == 0 && len(overrides) == 0 {
		return nil, nil, fmt.Errorf("no OpenTofu root at %s", dir)
	}
	p := hclparse.NewParser()
	r := &Root{Dir: dir, Variables: map[string]*Variable{}}
	var diags hcl.Diagnostics
	for _, f := range cfg {
		var file *hcl.File
		var d hcl.Diagnostics
		if strings.HasSuffix(f, ".json") {
			file, d = p.ParseJSONFile(f)
		} else {
			file, d = p.ParseHCLFile(f)
		}
		diags = append(diags, d...)
		if file == nil {
			continue
		}
		content, _, d := file.Body.PartialContent(fileSchema)
		diags = append(diags, d...)
		for _, b := range content.Blocks {
			switch b.Type {
			case "variable":
				v, d := variable(b, strings.HasSuffix(f, ".json"))
				diags = append(diags, d...)
				if v == nil {
					continue
				}
				if _, dup := r.Variables[v.Name]; dup {
					return nil, nil, fmt.Errorf("%s: variable %q declared twice", f, v.Name)
				}
				r.Variables[v.Name] = v
			case "terraform":
				tc, _, d := b.Body.PartialContent(terraformSchema)
				diags = append(diags, d...)
				for _, tb := range tc.Blocks {
					switch tb.Type {
					case "backend":
						r.Backends = append(r.Backends, tb.Labels[0])
						if attrs, d := tb.Body.JustAttributes(); d.HasErrors() || len(attrs) > 0 {
							r.BackendSettings = true
						}
					case "encryption":
						r.Encryption = true
						ec, _, d := tb.Body.PartialContent(encryptionSchema)
						diags = append(diags, d...)
						for _, eb := range ec.Blocks {
							name := eb.Labels[0] + "." + eb.Labels[1]
							if eb.Type == "key_provider" {
								r.KeyProviders = append(r.KeyProviders, name)
							} else {
								r.Methods = append(r.Methods, name)
							}
						}
					}
				}
			}
		}
	}
	if diags.HasErrors() {
		return nil, nil, fmt.Errorf("%s: %s", dir, diags.Error())
	}
	sort.Strings(r.KeyProviders)
	sort.Strings(r.Methods)
	return r, overrides, nil
}

func variable(b *hcl.Block, isJSON bool) (*Variable, hcl.Diagnostics) {
	v := &Variable{Name: b.Labels[0], Type: cty.DynamicPseudoType, Nullable: true}
	c, _, diags := b.Body.PartialContent(variableSchema)
	if diags.HasErrors() {
		return nil, diags
	}
	if a, ok := c.Attributes["type"]; ok {
		expr := a.Expr
		if isJSON {
			// A JSON file writes the type as a string holding the native syntax.
			val, d := expr.Value(nil)
			if d.HasErrors() || val.Type() != cty.String || val.IsNull() {
				return nil, append(diags, &hcl.Diagnostic{Severity: hcl.DiagError, Summary: "variable " + v.Name + ": its type is not a string", Subject: a.Range.Ptr()})
			}
			e, d := hclsyntax.ParseExpression([]byte(val.AsString()), a.Range.Filename, a.Range.Start)
			if d.HasErrors() {
				return nil, append(diags, d...)
			}
			expr = e
		}
		ty, _, d := typeexpr.TypeConstraintWithDefaults(expr)
		if d.HasErrors() {
			return nil, append(diags, d...)
		}
		v.Type, v.Typed = ty, true
	}
	for name, dst := range map[string]*bool{"sensitive": &v.Sensitive, "ephemeral": &v.Ephemeral, "nullable": &v.Nullable} {
		a, ok := c.Attributes[name]
		if !ok {
			continue
		}
		val, d := a.Expr.Value(nil)
		if d.HasErrors() || val.Type() != cty.Bool || val.IsNull() {
			return nil, append(diags, &hcl.Diagnostic{Severity: hcl.DiagError, Summary: "variable " + v.Name + ": " + name + " is not true or false", Subject: a.Range.Ptr()})
		}
		*dst = val.True()
	}
	_, v.HasDefault = c.Attributes["default"]
	return v, diags
}

// Value is a Go value (as encoding/json reads and writes it) as a cty value of its implied type.
func Value(x any) (cty.Value, error) {
	b, err := json.Marshal(x)
	if err != nil {
		return cty.NilVal, err
	}
	ty, err := ctyjson.ImpliedType(b)
	if err != nil {
		return cty.NilVal, err
	}
	return ctyjson.Unmarshal(b, ty)
}

// Convert is x as variable v takes it: an error when x is not of a compatible type (rule 3), or
// null for a variable that refuses null.
func (v *Variable) Convert(x any) (cty.Value, error) {
	if x == nil {
		if !v.Nullable {
			return cty.NilVal, fmt.Errorf("variable %s: null given, and it is declared nullable = false", v.Name)
		}
		return cty.NullVal(v.Type), nil
	}
	val, err := Value(x)
	if err != nil {
		return cty.NilVal, fmt.Errorf("variable %s: %w", v.Name, err)
	}
	out, err := convert.Convert(val, v.Type)
	if err != nil {
		return cty.NilVal, fmt.Errorf("variable %s: the value given is not a %s: %v", v.Name, v.Type.FriendlyName(), err)
	}
	return out, nil
}

// Literal is whether OpenTofu reads this variable's TF_VAR_* as a literal string.
func (v *Variable) Literal() bool { return !v.Typed || v.Type.IsPrimitiveType() }

// EnvValue is x as this variable's TF_VAR_* value: the text itself for a variable read literally,
// an HCL expression otherwise. x is checked against the declared type first.
func (v *Variable) EnvValue(x any) (string, error) {
	val, err := v.Convert(x)
	if err != nil {
		return "", err
	}
	if val.IsNull() {
		return "", fmt.Errorf("variable %s: null cannot be given in the environment", v.Name)
	}
	if v.Literal() {
		switch val.Type() {
		case cty.String:
			return val.AsString(), nil
		case cty.Number:
			return val.AsBigFloat().Text('f', -1), nil
		case cty.Bool:
			return fmt.Sprint(val.True()), nil
		}
		s, err := convert.Convert(val, cty.String)
		if err != nil {
			return "", fmt.Errorf("variable %s: an untyped variable takes text, not a %s", v.Name, val.Type().FriendlyName())
		}
		return s.AsString(), nil
	}
	return string(hclwrite.TokensForValue(val).Bytes()), nil
}
