package model

import (
	"fmt"
	"maps"
	"os"
	"path/filepath"
	"slices"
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
	Checks        map[string]string   `yaml:"checks"`
	Identity      map[string]string   `yaml:"identity"`
	ClosedPorts   map[string][]int    `yaml:"closed_ports"`
	Handoffs      map[string]Handoff  `yaml:"handoffs"`
	// WorkflowIdentities is whether the roots' provider takes a release workflow's identity as a
	// key: release_public_key_files then holds the operator's identities beside the public keys.
	WorkflowIdentities bool `yaml:"workflow_identities"`
	// Stacks are the stacks the product offers, each a stack file's content under its name:
	// `init` writes them to stacks/<name>.yaml.
	Stacks map[string]yaml.Node `yaml:"stacks"`
}

// EnvKey maps a .env key to a root variable.
type EnvKey struct {
	Var          string   `yaml:"var"`
	Secret       bool     `yaml:"secret"`
	File         string   `yaml:"file"`
	Optional     bool     `yaml:"optional"`
	OperatorFile bool     `yaml:"operator_file"`
	With         []string `yaml:"with"`
	// Description is the key's meaning, written above it in the .env `init` makes.
	Description string `yaml:"description"`
}

// Option is a create (and reconfigure) option mapped to a root variable.
type Option struct {
	Var          string    `yaml:"var"`
	Secret       bool      `yaml:"secret"`
	Ask          bool      `yaml:"ask"`
	FileOK       bool      `yaml:"file_ok"`
	Prefix       string    `yaml:"prefix"`
	OneOf        []string  `yaml:"one_of"`
	List         bool      `yaml:"list"`
	Map          bool      `yaml:"map"`
	Generate     *Generate `yaml:"generate"`
	FromExport   string    `yaml:"from_export"`
	OperatorFile string    `yaml:"operator_file"`
	Unit         string    `yaml:"unit"`
}

// Template is a preset of create options, with its description.
type Template map[string]any

// UnmarshalYAML reads a template with every scalar as the text written (`18.10` stays 18.10, never
// a number printed again), a sequence as a list and a mapping as a Template; a key twice is refused.
func (t *Template) UnmarshalYAML(n *yaml.Node) error {
	w := &templateWalk{visiting: map[*yaml.Node]bool{}}
	v, err := w.node(n)
	if err != nil {
		return err
	}
	m, ok := v.(Template)
	if !ok {
		return fmt.Errorf("line %d: a template is a mapping", n.Line)
	}
	*t = m
	return nil
}

// maxTemplateNodes bounds a template's nodes, aliases expanded: a few aliases nested in one another
// would otherwise expand without end.
const maxTemplateNodes = 10000

// templateWalk reads a template's nodes, refusing an alias inside what it names (a cycle) and a
// template past maxTemplateNodes.
type templateWalk struct {
	visiting map[*yaml.Node]bool
	count    int
}

func (w *templateWalk) node(n *yaml.Node) (any, error) {
	if n.Kind == yaml.AliasNode {
		if w.visiting[n.Alias] {
			return nil, fmt.Errorf("line %d: *%s is inside &%s itself", n.Line, n.Value, n.Value)
		}
		n = n.Alias
	}
	if w.count++; w.count > maxTemplateNodes {
		return nil, fmt.Errorf("line %d: a template of more than %d values, aliases expanded", n.Line, maxTemplateNodes)
	}
	w.visiting[n] = true
	defer delete(w.visiting, n)
	switch n.Kind {
	case yaml.ScalarNode:
		if n.Tag == "!!null" {
			return nil, nil
		}
		return n.Value, nil
	case yaml.SequenceNode:
		out := []any{}
		for _, c := range n.Content {
			v, err := w.node(c)
			if err != nil {
				return nil, err
			}
			out = append(out, v)
		}
		return out, nil
	case yaml.MappingNode:
		out := Template{}
		var merged []Template
		for i := 0; i+1 < len(n.Content); i += 2 {
			kn, vn := n.Content[i], n.Content[i+1]
			if kn.Kind == yaml.AliasNode {
				kn = kn.Alias
			}
			if kn.Kind != yaml.ScalarNode {
				return nil, fmt.Errorf("line %d: a key is text", kn.Line)
			}
			if kn.Tag == "!!merge" {
				// <<: a mapping, or a list of them, whose keys this one's own replace.
				v, err := w.node(vn)
				if err != nil {
					return nil, err
				}
				switch m := v.(type) {
				case Template:
					merged = append(merged, m)
				case []any:
					for _, e := range m {
						t, ok := e.(Template)
						if !ok {
							return nil, fmt.Errorf("line %d: <<: a mapping or a list of mappings", kn.Line)
						}
						merged = append(merged, t)
					}
				default:
					return nil, fmt.Errorf("line %d: <<: a mapping or a list of mappings", kn.Line)
				}
				continue
			}
			k := kn.Value
			if _, dup := out[k]; dup {
				return nil, fmt.Errorf("line %d: %s given twice", kn.Line, k)
			}
			v, err := w.node(vn)
			if err != nil {
				return nil, err
			}
			out[k] = v
		}
		// The first mapping merged wins over the later ones, as YAML's merge key has it.
		for _, m := range merged {
			for k, v := range m {
				if _, ok := out[k]; !ok {
					out[k] = v
				}
			}
		}
		return out, nil
	}
	return nil, fmt.Errorf("line %d: not a template's value", n.Line)
}

// Description is the template's description.
func (t Template) Description() string { s, _ := t["description"].(string); return s }

// Options is the template's options, each as text, a list of text or a mapping (a map option's).
func (t Template) Options() map[string]any {
	out := map[string]any{}
	for k, v := range t {
		if !templateKeys[k] {
			out[k] = v
		}
	}
	return out
}

// templateKeys is a template's keys that are not options: no option is named so (nor input, the
// flag giving inputs).
var templateKeys = map[string]bool{"description": true, "inputs": true}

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

// Stack is the descriptor's stack name as a stack file's content, checked as one (its `stack`
// the name it is given under).
func (d *Descriptor) Stack(name string) ([]byte, error) {
	n, ok := d.Stacks[name]
	if !ok {
		return nil, fmt.Errorf("stacks: no stack %s", name)
	}
	b, err := yaml.Marshal(&n)
	if err != nil {
		return nil, fmt.Errorf("stacks.%s: %w", name, err)
	}
	st, err := ParseStack("stacks."+name, b)
	if err != nil {
		return nil, err
	}
	if st.Stack != name {
		return nil, fmt.Errorf("stacks.%s: its stack is %q, not %s", name, st.Stack, name)
	}
	return b, nil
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
	for _, name := range slices.Sorted(maps.Keys(d.Stacks)) {
		if _, err := d.Stack(name); err != nil {
			bad("%v", err)
		}
	}
	for _, k := range slices.Sorted(maps.Keys(d.Env)) {
		if strings.ContainsAny(d.Env[k].Description, "\n\r") {
			bad("env.%s.description: one line", k)
		}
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
		for _, p := range []string{"SSH_SOURCES_", "PUBLIC_ADDRESS_"} {
			if strings.HasPrefix(k, p) {
				bad("env: %s: %s<CLOUD> is stowage-deploy's key", k, p)
			}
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
		if templateKeys[name] || name == "input" {
			bad("create_options: %s is a name stowage-deploy keeps (description, inputs, input)", name)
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
		if o.List && o.Map {
			bad("create_options.%s: a list or a map, not both", name)
		}
		if o.Secret && o.Map {
			bad("create_options.%s: a secret is not a map", name)
		}
		if o.FromExport != "" {
			if !o.Secret || o.OperatorFile == "" || o.List {
				bad("create_options.%s.from_export: on a secret option with an operator_file, not a list", name)
			}
			if !envKeyRe.MatchString(o.FromExport) {
				bad("create_options.%s.from_export: %q is not a secret's key", name, o.FromExport)
			}
		}
		if g := o.Generate; g != nil {
			if !o.Secret || o.OperatorFile == "" || o.List || o.Map {
				bad("create_options.%s.generate: on a secret option with an operator_file, neither a list nor a map", name)
			}
			if o.Ask || o.Prefix != "" {
				bad("create_options.%s.generate: neither ask nor prefix beside it", name)
			}
			if err := g.check(); err != nil {
				bad("create_options.%s.generate: %v", name, err)
			}
		}
	}
	for name, t := range d.Templates {
		if !optionRe.MatchString(name) {
			bad("templates: %q is not a template name", name)
		}
		if _, ok := t["description"].(string); !ok {
			bad("templates.%s.description: none", name)
		}
		if in, ok := t["inputs"]; ok {
			m, isMap := templateMap(in)
			if !isMap {
				bad("templates.%s.inputs: a mapping, KEY: value", name)
			}
			for k, v := range m {
				if _, ok := v.(string); !ok {
					bad("templates.%s.inputs.%s: text", name, k)
				}
				if !ValidInputKey(k) {
					bad("templates.%s.inputs: %q is not an input's key (a letter or _, then letters, digits or _; not tls)", name, k)
				}
			}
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

// vars is every root variable the descriptor names for the product (env, options, handoffs'
// kits and codes), each with where it is named.
func (d *Descriptor) vars() [][2]string {
	var out [][2]string
	for k, e := range d.Env {
		out = append(out, [2]string{"env." + k + ".var", e.Var})
	}
	for n, o := range d.CreateOptions {
		out = append(out, [2]string{"create_options." + n + ".var", o.Var})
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
	if m, ok := templateMap(v); ok != o.Map {
		if o.Map {
			return fmt.Errorf("a mapping of text, for a map option")
		}
		return fmt.Errorf("a mapping, for an option that is not a map")
	} else if ok {
		for _, k := range slices.Sorted(maps.Keys(m)) {
			if _, ok := m[k].(string); !ok {
				return fmt.Errorf("%s: text, for a map option's value", k)
			}
		}
		_, err := o.MapValue(TemplateEntries(v), nil)
		return err
	}
	var items []string
	switch x := v.(type) {
	case string:
		items = []string{x}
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

// templateMap is a template's value as a mapping, when it is one (YAML decodes a mapping nested in
// a Template as one).
func templateMap(v any) (map[string]any, bool) {
	switch m := v.(type) {
	case map[string]any:
		return m, true
	case Template:
		return m, true
	}
	return nil, false
}

// TemplateEntries is a template's value as a map option's entries, <key>=<value>, sorted by key;
// nil when it is not a mapping.
func TemplateEntries(v any) []string {
	m, ok := templateMap(v)
	if !ok {
		return nil
	}
	out := make([]string, 0, len(m))
	for k, v := range m {
		out = append(out, k+"="+fmt.Sprint(v))
	}
	sort.Strings(out)
	return out
}

// entry is a map option's entry, <key>=<value>: a key and a value, neither empty, neither holding
// "," or "=".
func entry(e string) (string, string, error) {
	p := strings.Split(e, "=")
	if len(p) != 2 || p[0] == "" || p[1] == "" || strings.Contains(e, ",") {
		return "", "", fmt.Errorf("%q is not <key>=<value> (neither empty, neither holding , or =)", e)
	}
	return p[0], p[1], nil
}

// MapValue is a map option's value: base's entries (a template's), then given's, each given key
// once, a given key's value replacing base's; each value checked as the option checks one.
func (o Option) MapValue(base, given []string) (map[string]any, error) {
	out := map[string]any{}
	for _, e := range base {
		k, v, err := entry(e)
		if err != nil {
			return nil, err
		}
		out[k] = v
	}
	seen := map[string]bool{}
	for _, e := range given {
		k, v, err := entry(e)
		if err != nil {
			return nil, err
		}
		if seen[k] {
			return nil, fmt.Errorf("key %s given twice", k)
		}
		seen[k] = true
		out[k] = v
	}
	keys := make([]string, 0, len(out))
	for k := range out {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	for _, k := range keys {
		if err := o.Check(out[k].(string)); err != nil {
			return nil, fmt.Errorf("%s: %v", k, err)
		}
	}
	return out, nil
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
