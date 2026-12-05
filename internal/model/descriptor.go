package model

import (
	"fmt"
	"os"
	"path/filepath"
	"sort"
	"strings"

	"go.yaml.in/yaml/v3"
)

// DescriptorFile is a product descriptor's name at the top of its OpenTofu package.
const DescriptorFile = "stowage-deploy.yaml"

// LocationVar is location_var: the root variable a unit's location is given in, one for every
// cloud (a name) or one per cloud (a map, cloud → name).
type LocationVar struct {
	All     string
	ByCloud map[string]string
}

// UnmarshalYAML takes a name or a mapping, each strictly.
func (l *LocationVar) UnmarshalYAML(n *yaml.Node) error {
	switch n.Kind {
	case yaml.ScalarNode:
		return n.Decode(&l.All)
	case yaml.MappingNode:
		return n.Decode(&l.ByCloud)
	}
	return fmt.Errorf("line %d: location_var: a variable name, or one per cloud ({<cloud>: <variable>})", n.Line)
}

// For is the location variable on cloud ("" when none is named for it).
func (l LocationVar) For(cloud string) string {
	if l.ByCloud != nil {
		return l.ByCloud[cloud]
	}
	return l.All
}

// names is every location variable, sorted.
func (l LocationVar) names() []string {
	if l.ByCloud == nil {
		return []string{l.All}
	}
	var out []string
	for _, v := range l.ByCloud {
		out = append(out, v)
	}
	sort.Strings(out)
	return out
}

// Descriptor is a product's stowage-deploy.yaml (docs/descriptor.md).
type Descriptor struct {
	Format        int                 `yaml:"format"`
	Product       string              `yaml:"product"`
	LocationVar   LocationVar         `yaml:"location_var"`
	Roots         map[string]string   `yaml:"roots"`
	Installers    map[string]string   `yaml:"installers"`
	Env           map[string]EnvKey   `yaml:"env"`
	CreateOptions map[string]Option   `yaml:"create_options"`
	Templates     map[string]Template `yaml:"templates"`
	Sealed        []Sealed            `yaml:"sealed"`
	Checks        map[string]string   `yaml:"checks"`
	Identity      map[string]string   `yaml:"identity"`
	ClosedPorts   map[string][]int    `yaml:"closed_ports"`
	Handoffs      map[string]Handoff  `yaml:"handoffs"`
}

// EnvKey maps a .env key to a root variable.
type EnvKey struct {
	Var          string   `yaml:"var"`
	Secret       bool     `yaml:"secret"`
	File         string   `yaml:"file"`
	Optional     bool     `yaml:"optional"`
	OperatorFile bool     `yaml:"operator_file"`
	With         []string `yaml:"with"`
}

// Option is a create (and reconfigure) option mapped to a root variable.
type Option struct {
	Var          string   `yaml:"var"`
	Secret       bool     `yaml:"secret"`
	Ask          bool     `yaml:"ask"`
	FileOK       bool     `yaml:"file_ok"`
	Prefix       string   `yaml:"prefix"`
	OneOf        []string `yaml:"one_of"`
	List         bool     `yaml:"list"`
	OperatorFile string   `yaml:"operator_file"`
	Unit         string   `yaml:"unit"`
}

// Template is a preset of create options, with its description.
type Template map[string]any

// Description is the template's description.
func (t Template) Description() string { s, _ := t["description"].(string); return s }

// Options is the template's options, each as text or a list of text.
func (t Template) Options() map[string]any {
	out := map[string]any{}
	for k, v := range t {
		if k != "description" {
			out[k] = v
		}
	}
	return out
}

// Sealed is a file a root writes sealed beside itself.
type Sealed struct {
	File     string `yaml:"file"`
	Var      string `yaml:"var"`
	Resource string `yaml:"resource"`
}

// Handoff is a kit one box issues for another.
type Handoff struct {
	From     string            `yaml:"from"`
	To       string            `yaml:"to"`
	Mode     string            `yaml:"mode"`
	KitVar   string            `yaml:"kit_var"`
	CodeVar  string            `yaml:"code_var"`
	Instance string            `yaml:"instance"`
	Answers  map[string]Answer `yaml:"answers"`
}

// Answer is where a handoff's question takes its answer: one of a box output, an option, a value.
type Answer struct {
	Output string  `yaml:"output"`
	Option string  `yaml:"option"`
	Value  *string `yaml:"value"`
}

// ReadDescriptor reads and checks the descriptor at path.
func ReadDescriptor(path string) (*Descriptor, error) {
	b, err := os.ReadFile(path)
	if err != nil {
		return nil, err
	}
	return ParseDescriptor(path, b)
}

// ParseDescriptor reads and checks a descriptor's content.
func ParseDescriptor(name string, data []byte) (*Descriptor, error) {
	var d Descriptor
	if err := decodeYAML(name, data, &d); err != nil {
		return nil, err
	}
	if err := d.Validate(); err != nil {
		return nil, fmt.Errorf("%s: %w", name, err)
	}
	return &d, nil
}

// Boxes is the product's boxes, sorted: those it has installers for.
func (d *Descriptor) Boxes() []string {
	var out []string
	for b := range d.Installers {
		out = append(out, b)
	}
	sort.Strings(out)
	return out
}

// Root is the root module for a cloud (and, for a product with several roots per cloud, a root
// name): its directory, directly under the package.
func (d *Descriptor) Root(cloud, root string) (string, error) {
	key := cloud
	if root != "" {
		key = cloud + "/" + root
	}
	p, ok := d.Roots[key]
	if !ok {
		var have []string
		for k := range d.Roots {
			have = append(have, k)
		}
		sort.Strings(have)
		return "", fmt.Errorf("product %s has no root %s (roots: %s)", d.Product, key, strings.Join(have, ", "))
	}
	return p, nil
}

// Validate checks a descriptor's own consistency (what needs a release's describe --json is checked
// against it later).
func (d *Descriptor) Validate() error {
	var errs []string
	bad := func(f string, a ...any) { errs = append(errs, fmt.Sprintf(f, a...)) }
	if d.Format != 1 {
		bad("format: %d, this stowage-deploy reads format 1", d.Format)
	}
	if !productRe.MatchString(d.Product) {
		bad("product: %q is not a product name (lower-case letters, digits, dashes)", d.Product)
	}
	if d.LocationVar.ByCloud == nil {
		if !varRe.MatchString(d.LocationVar.All) {
			bad("location_var: %q is not a variable name", d.LocationVar.All)
		}
	} else {
		if len(d.LocationVar.ByCloud) == 0 {
			bad("location_var: no cloud named")
		}
		for c, v := range d.LocationVar.ByCloud {
			if !productRe.MatchString(c) || !varRe.MatchString(v) {
				bad("location_var.%s: %q is not a cloud's variable name", c, v)
			}
		}
		for k := range d.Roots {
			if c, _, _ := strings.Cut(k, "/"); d.LocationVar.For(c) == "" {
				bad("location_var: no variable for %s, a cloud roots names", c)
			}
		}
	}
	if len(d.Roots) == 0 {
		bad("roots: none")
	}
	for k, p := range d.Roots {
		cloud, root, several := strings.Cut(k, "/")
		if !productRe.MatchString(cloud) || (several && ValidName("root", root) != nil) {
			bad("roots: %q is not <cloud> or <cloud>/<root>", k)
		}
		if !rootDirRe.MatchString(p) || p == "modules" {
			bad("roots.%s: %q is not a root module of the package: a directory directly under it, not modules", k, p)
		}
	}
	if len(d.Installers) == 0 {
		bad("installers: none (a product has one box at least)")
	}
	boxes := map[string]bool{}
	for b, name := range d.Installers {
		if !boxRe.MatchString(b) {
			bad("installers: %q is not a box name (lower-case letters, digits, underscores)", b)
		}
		if name == "" || strings.ContainsAny(name, "@:/ ") {
			bad("installers.%s: %q is not an image name under the registry prefix", b, name)
		}
		boxes[b] = true
	}
	for k, e := range d.Env {
		if !envKeyRe.MatchString(k) {
			bad("env: %q is not a .env key", k)
		}
		if !varRe.MatchString(e.Var) {
			bad("env.%s.var: %q is not a variable name", k, e.Var)
		}
		if e.File != "" && e.File != "base64" {
			bad("env.%s.file: %q (base64 only)", k, e.File)
		}
		if e.OperatorFile && e.File == "" {
			bad("env.%s: operator_file names a file: file: base64 is needed", k)
		}
		for _, w := range e.With {
			if _, ok := d.Env[w]; !ok || w == k {
				bad("env.%s.with: %q is not another key of env", k, w)
			}
		}
	}
	units := map[string]bool{}
	for k := range d.Roots {
		if _, root, ok := strings.Cut(k, "/"); ok {
			units[root] = true
		}
	}
	for name, o := range d.CreateOptions {
		if !optionRe.MatchString(name) {
			bad("create_options: %q is not an option name (lower-case letters, digits, dashes)", name)
		}
		if !varRe.MatchString(o.Var) {
			bad("create_options.%s.var: %q is not a variable name", name, o.Var)
		}
		if o.Unit != "" && !units[o.Unit] {
			bad("create_options.%s.unit: %q is not a root of the product (roots: <cloud>/<root>)", name, o.Unit)
		}
		if o.OperatorFile != "" {
			if c := filepath.Clean(strings.ReplaceAll(o.OperatorFile, "{slug}", "x")); !filepath.IsLocal(c) {
				bad("create_options.%s.operator_file: %q is not a path inside the operator's directory", name, o.OperatorFile)
			}
		}
		if o.Secret && len(o.OneOf) > 0 {
			bad("create_options.%s: a secret has no one_of", name)
		}
	}
	for name, t := range d.Templates {
		if !optionRe.MatchString(name) {
			bad("templates: %q is not a template name", name)
		}
		if _, ok := t["description"].(string); !ok {
			bad("templates.%s.description: none", name)
		}
		for k, v := range t.Options() {
			o, ok := d.CreateOptions[k]
			if !ok {
				bad("templates.%s.%s: not a create option", name, k)
				continue
			}
			if o.Secret {
				bad("templates.%s.%s: a secret is never in a template", name, k)
			}
			if err := templateValue(o, v); err != nil {
				bad("templates.%s.%s: %v", name, k, err)
			}
		}
	}
	for i, s := range d.Sealed {
		if s.File == "" || !strings.Contains(s.File, "{slug}") || strings.ContainsAny(s.File, "/\\") {
			bad("sealed[%d].file: %q is a file name holding {slug}", i, s.File)
		}
		if !varRe.MatchString(s.Var) {
			bad("sealed[%d].var: %q is not a variable name", i, s.Var)
		}
		if s.Resource == "" {
			bad("sealed[%d].resource: none", i)
		}
	}
	for what, m := range map[string]map[string]string{"checks": d.Checks, "identity": d.Identity} {
		for b, cmd := range m {
			if !boxes[b] {
				bad("%s.%s: not a box of installers", what, b)
			}
			if strings.TrimSpace(cmd) == "" {
				bad("%s.%s: no command", what, b)
			}
		}
	}
	for b, ports := range d.ClosedPorts {
		if !boxes[b] {
			bad("closed_ports.%s: not a box of installers", b)
		}
		for _, p := range ports {
			if p < 1 || p > 65535 {
				bad("closed_ports.%s: %d is not a port", b, p)
			}
		}
	}
	for name, h := range d.Handoffs {
		if !boxes[h.From] {
			bad("handoffs.%s.from: %q is not a box of installers", name, h.From)
		}
		if !boxRe.MatchString(h.To) {
			bad("handoffs.%s.to: %q is not a box name", name, h.To)
		}
		switch h.Mode {
		case "install":
			if !varRe.MatchString(h.KitVar) || !varRe.MatchString(h.CodeVar) {
				bad("handoffs.%s: mode install names its kit_var and code_var", name)
			}
		case "take":
			if h.KitVar != "" || h.CodeVar != "" {
				bad("handoffs.%s: mode take has no kit_var or code_var (the kit goes by vm kit take)", name)
			}
		default:
			bad("handoffs.%s.mode: %q (install or take)", name, h.Mode)
		}
		for q, a := range h.Answers {
			n := 0
			if a.Output != "" {
				n++
				p := strings.Split(a.Output, ".")
				if len(p) != 3 || p[0] != "boxes" || !boxRe.MatchString(p[1]) || !isBoxField(p[2]) {
					bad("handoffs.%s.answers.%s.output: %q is not boxes.<box>.<field>", name, q, a.Output)
				}
			}
			if a.Option != "" {
				n++
				if _, ok := d.CreateOptions[a.Option]; !ok {
					bad("handoffs.%s.answers.%s.option: %q is not a create option", name, q, a.Option)
				}
			}
			if a.Value != nil {
				n++
			}
			if n != 1 {
				bad("handoffs.%s.answers.%s: one of output, option, value", name, q)
			}
		}
	}
	errs = append(errs, d.collisions("", nil)...)
	if len(errs) > 0 {
		sort.Strings(errs)
		return fmt.Errorf("%s", strings.Join(errs, "; "))
	}
	return nil
}

// vars is every root variable the descriptor names for the product (env, options, sealed files,
// handoffs' kits and codes), each with where it is named.
func (d *Descriptor) vars() [][2]string {
	var out [][2]string
	for k, e := range d.Env {
		out = append(out, [2]string{"env." + k + ".var", e.Var})
	}
	for n, o := range d.CreateOptions {
		out = append(out, [2]string{"create_options." + n + ".var", o.Var})
	}
	for i, s := range d.Sealed {
		out = append(out, [2]string{fmt.Sprintf("sealed[%d].var", i), s.Var})
	}
	for n, h := range d.Handoffs {
		if h.KitVar != "" {
			out = append(out, [2]string{"handoffs." + n + ".kit_var", h.KitVar})
		}
		if h.CodeVar != "" {
			out = append(out, [2]string{"handoffs." + n + ".code_var", h.CodeVar})
		}
	}
	return out
}

// collisions is every product variable that is also one stowage-deploy gives (a contract variable,
// the location variable — the one for every cloud, or cloud's: one per cloud is checked on its
// cloud alone —, one of accountVars: the cloud's account variables), and every variable two .env
// keys give.
func (d *Descriptor) collisions(cloud string, accountVars []string) []string {
	var errs []string
	account := map[string]bool{}
	for _, v := range accountVars {
		account[v] = true
	}
	loc := map[string]bool{}
	for _, v := range d.LocationVar.names() {
		if ContractVariables[v] {
			errs = append(errs, fmt.Sprintf("location_var: %s is a variable stowage-deploy gives itself", v))
			continue
		}
		if loc[v] || (d.LocationVar.ByCloud != nil && v != d.LocationVar.For(cloud)) {
			continue
		}
		loc[v] = true
		if account[v] {
			errs = append(errs, fmt.Sprintf("location_var: %s is a variable stowage-deploy gives itself", v))
		}
	}
	for _, wv := range d.vars() {
		switch v := wv[1]; {
		case ContractVariables[v]:
			errs = append(errs, fmt.Sprintf("%s: %s is a variable stowage-deploy gives itself", wv[0], v))
		case loc[v]:
			errs = append(errs, fmt.Sprintf("%s: %s is the location variable", wv[0], v))
		case account[v]:
			errs = append(errs, fmt.Sprintf("%s: %s is one of the cloud's account variables", wv[0], v))
		}
	}
	byVar := map[string][]string{}
	for k, e := range d.Env {
		byVar[e.Var] = append(byVar[e.Var], k)
	}
	for v, keys := range byVar {
		if len(keys) > 1 {
			sort.Strings(keys)
			errs = append(errs, fmt.Sprintf("env: %s all give %s", strings.Join(keys, ", "), v))
		}
	}
	return errs
}

// CheckCloud refuses a descriptor naming one of a cloud's account variables (accountVars) as its
// product's.
func (d *Descriptor) CheckCloud(cloud string, accountVars []string) error {
	if errs := d.collisions(cloud, accountVars); len(errs) > 0 {
		sort.Strings(errs)
		return fmt.Errorf("the descriptor of %s on %s: %s", d.Product, cloud, strings.Join(errs, "; "))
	}
	return nil
}

func isBoxField(f string) bool {
	for _, x := range BoxFields {
		if x == f {
			return true
		}
	}
	return false
}

// templateValue refuses a template's value its option would refuse.
func templateValue(o Option, v any) error {
	var items []string
	switch x := v.(type) {
	case string:
		items = []string{x}
	case int, bool, float64:
		items = []string{fmt.Sprint(x)}
	case []any:
		if !o.List {
			return fmt.Errorf("a list, for an option that is not one")
		}
		for _, e := range x {
			s, ok := e.(string)
			if !ok {
				return fmt.Errorf("a list of text")
			}
			items = append(items, s)
		}
	default:
		return fmt.Errorf("text or a list of text")
	}
	for _, s := range items {
		if err := o.Check(s); err != nil {
			return err
		}
	}
	return nil
}

// Check refuses a value the option does not take (its prefix, its one_of).
func (o Option) Check(v string) error {
	if o.Prefix != "" && !strings.HasPrefix(v, o.Prefix) {
		return fmt.Errorf("it starts with %s", o.Prefix)
	}
	if len(o.OneOf) > 0 {
		for _, x := range o.OneOf {
			if v == x {
				return nil
			}
		}
		return fmt.Errorf("%q: one of %s", v, strings.Join(o.OneOf, ", "))
	}
	return nil
}
