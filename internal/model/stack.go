package model

import (
	"fmt"
	"os"
	"sort"
	"strings"
)

// Stack is an operator's stacks/<name>.yaml (docs/stack.md).
type Stack struct {
	Format int                         `yaml:"format"`
	Stack  string                      `yaml:"stack"`
	Units  map[string]StackUnit        `yaml:"units"`
	Wiring map[string]map[string]Wire  `yaml:"wiring"`
	Later  map[string]map[string]Later `yaml:"later"`
}

// StackUnit is one unit of a stack.
type StackUnit struct {
	Product  string   `yaml:"product"`
	Root     string   `yaml:"root"`
	Optional bool     `yaml:"optional"`
	Repeated bool     `yaml:"repeated"`
	After    []string `yaml:"after"`
	// StackIPv6 is the root variable stack_ipv6 its root is given on every run: IPv6 on its boxes'
	// stacks apart from their links. nil: not given (the root's default).
	StackIPv6 *bool `yaml:"stack_ipv6"`
}

// Wire gives a consumer's variable from a producer's output.
type Wire struct {
	From   string `yaml:"from"`
	Output string `yaml:"output"`
	Secret bool   `yaml:"secret"`
}

// Later is a variable given once the deployment runs.
type Later struct {
	Option string   `yaml:"option"`
	With   []string `yaml:"with"`
}

// ReadStack reads and checks the stack at path.
func ReadStack(path string) (*Stack, error) {
	b, err := os.ReadFile(path)
	if err != nil {
		return nil, err
	}
	return ParseStack(path, b)
}

// ParseStack reads and checks a stack's content.
func ParseStack(name string, data []byte) (*Stack, error) {
	var s Stack
	if err := decodeYAML(name, data, &s); err != nil {
		return nil, err
	}
	if err := s.Validate(); err != nil {
		return nil, fmt.Errorf("%s: %w", name, err)
	}
	return &s, nil
}

// Validate checks a stack's own consistency, its order included (a cycle is refused).
func (s *Stack) Validate() error {
	var errs []string
	bad := func(f string, a ...any) { errs = append(errs, fmt.Sprintf(f, a...)) }
	if s.Format != 1 {
		bad("format: %d, this stowage-deploy reads format 1", s.Format)
	}
	if !productRe.MatchString(s.Stack) {
		bad("stack: %q is not a stack name", s.Stack)
	}
	if len(s.Units) == 0 {
		bad("units: none")
	}
	made := 0
	for name, u := range s.Units {
		if err := ValidName("unit", name); err != nil {
			bad("units: %v", err)
		}
		if !productRe.MatchString(u.Product) {
			bad("units.%s.product: %q is not a product name", name, u.Product)
		}
		if u.Root != "" && ValidName("root", u.Root) != nil {
			bad("units.%s.root: %q is not a root name", name, u.Root)
		}
		if u.Optional && u.Repeated {
			bad("units.%s: optional or repeated, not both (a repeated unit is never made by create)", name)
		}
		if !u.Optional && !u.Repeated {
			made++
		}
		for _, a := range u.After {
			if _, ok := s.Units[a]; !ok || a == name {
				bad("units.%s.after: %q is not another unit", name, a)
			}
		}
	}
	if len(s.Units) > 0 && made == 0 {
		bad("units: every unit is optional or repeated: create would make none")
	}
	for c, vars := range s.Wiring {
		if _, ok := s.Units[c]; !ok {
			bad("wiring.%s: not a unit", c)
			continue
		}
		for v, w := range vars {
			if !varRe.MatchString(v) {
				bad("wiring.%s: %q is not a variable name", c, v)
			}
			if ContractVariables[v] {
				bad("wiring.%s.%s: a variable stowage-deploy gives itself", c, v)
			}
			p, ok := s.Units[w.From]
			if !ok || w.From == c {
				bad("wiring.%s.%s.from: %q is not another unit", c, v, w.From)
				continue
			}
			if p.Repeated {
				bad("wiring.%s.%s.from: %s is repeated: which of its instances would give it?", c, v, w.From)
			}
			if err := validOutput(w.Output); err != nil {
				bad("wiring.%s.%s.output: %v", c, v, err)
			}
		}
	}
	for u, vars := range s.Later {
		if _, ok := s.Units[u]; !ok {
			bad("later.%s: not a unit", u)
			continue
		}
		for v, l := range vars {
			if !varRe.MatchString(v) || ContractVariables[v] {
				bad("later.%s: %q is not a product variable", u, v)
			}
			if _, wired := s.Wiring[u][v]; wired {
				bad("later.%s.%s: wired too: a variable is given one way", u, v)
			}
			if !optionRe.MatchString(l.Option) {
				bad("later.%s.%s.option: %q is not an option name", u, v, l.Option)
			}
			for _, w := range l.With {
				if !varRe.MatchString(w) || w == v {
					bad("later.%s.%s.with: %q is not another variable", u, v, w)
				}
				if ContractVariables[w] {
					bad("later.%s.%s.with: %s is a variable stowage-deploy gives itself", u, v, w)
				}
			}
		}
	}
	if len(errs) == 0 {
		if _, err := s.Order(nil); err != nil {
			bad("%v", err)
		}
	}
	if len(errs) > 0 {
		sort.Strings(errs)
		return fmt.Errorf("%s", strings.Join(errs, "; "))
	}
	return nil
}

// validOutput refuses what is not boxes.<box>.<field> or an output's name.
func validOutput(o string) error {
	p := strings.Split(o, ".")
	if p[0] == "boxes" {
		if len(p) != 3 || !boxRe.MatchString(p[1]) || !isBoxField(p[2]) {
			return fmt.Errorf("%q is not boxes.<box>.<field>", o)
		}
		return nil
	}
	if len(p) != 1 || !varRe.MatchString(o) {
		return fmt.Errorf("%q is not boxes.<box>.<field> or an output's name", o)
	}
	return nil
}

// Needs is the units u is planned after: the producers of its wiring and its after, sorted.
func (s *Stack) Needs(u string) []string {
	set := map[string]bool{}
	for _, w := range s.Wiring[u] {
		set[w.From] = true
	}
	for _, a := range s.Units[u].After {
		set[a] = true
	}
	var out []string
	for n := range set {
		out = append(out, n)
	}
	sort.Strings(out)
	return out
}

// Order is the units of present (every unit when nil) in the order they are applied: a consumer
// after its producers (Terragrunt's semantics), ties by name. A unit absent from present imposes no
// order. A cycle is refused, named.
func (s *Stack) Order(present map[string]bool) ([]string, error) {
	in := func(u string) bool { return present == nil || present[u] }
	indeg := map[string]int{}
	next := map[string][]string{}
	for u := range s.Units {
		if !in(u) {
			continue
		}
		indeg[u] += 0
		for _, n := range s.Needs(u) {
			if in(n) {
				indeg[u]++
				next[n] = append(next[n], u)
			}
		}
	}
	for p := range present {
		if _, ok := s.Units[p]; !ok {
			return nil, fmt.Errorf("%s is not a unit of stack %s", p, s.Stack)
		}
	}
	var ready, order []string
	for u, d := range indeg {
		if d == 0 {
			ready = append(ready, u)
		}
	}
	for len(ready) > 0 {
		sort.Strings(ready)
		u := ready[0]
		ready = ready[1:]
		order = append(order, u)
		for _, c := range next[u] {
			if indeg[c]--; indeg[c] == 0 {
				ready = append(ready, c)
			}
		}
	}
	if len(order) != len(indeg) {
		var stuck []string
		for u, d := range indeg {
			if d > 0 {
				stuck = append(stuck, u)
			}
		}
		sort.Strings(stuck)
		return nil, fmt.Errorf("the units %s wait on one another (wiring and after make a cycle)", strings.Join(stuck, ", "))
	}
	return order, nil
}

// Reverse is the order destroys and power-offs go in: Order's, reversed.
func (s *Stack) Reverse(present map[string]bool) ([]string, error) {
	o, err := s.Order(present)
	if err != nil {
		return nil, err
	}
	for i, j := 0, len(o)-1; i < j; i, j = i+1, j-1 {
		o[i], o[j] = o[j], o[i]
	}
	return o, nil
}

// CheckProducts checks the stack against its products' descriptors on a cloud (accountVars: its
// account variables): each unit (CheckUnit), and each wired box of its producer.
func (s *Stack) CheckProducts(descs map[string]*Descriptor, cloud string, accountVars []string) error {
	var errs []string
	for name, u := range s.Units {
		d, ok := descs[u.Product]
		if !ok {
			errs = append(errs, fmt.Sprintf("units.%s: no descriptor of product %s", name, u.Product))
			continue
		}
		if err := s.CheckUnit(name, d, cloud, accountVars); err != nil {
			errs = append(errs, err.Error())
		}
	}
	for c, vars := range s.Wiring {
		for v, w := range vars {
			p := strings.Split(w.Output, ".")
			if d := descs[s.Units[w.From].Product]; d != nil && p[0] == "boxes" {
				if _, ok := d.Installers[p[1]]; !ok {
					errs = append(errs, fmt.Sprintf("wiring.%s.%s: %s has no box %s", c, v, d.Product, p[1]))
				}
			}
		}
	}
	if len(errs) > 0 {
		sort.Strings(errs)
		return fmt.Errorf("stack %s: %s", s.Stack, strings.Join(errs, "; "))
	}
	return nil
}

// CheckUnit checks unit u of the stack against its product's descriptor d on a cloud: its root;
// no variable it is wired or given later that stowage-deploy gives itself (the location variable,
// the cloud's account variables); each later variable that of its create option, and a secret one
// kept in an operator file (never in the deployment's record).
func (s *Stack) CheckUnit(u string, d *Descriptor, cloud string, accountVars []string) error {
	var errs []string
	bad := func(f string, a ...any) { errs = append(errs, fmt.Sprintf(f, a...)) }
	if _, err := d.Root(cloud, s.Units[u].Root); err != nil {
		bad("units.%s: %v", u, err)
	}
	if err := d.CheckCloud(cloud, accountVars); err != nil {
		bad("units.%s: %v", u, err)
	}
	given := map[string]bool{d.LocationVar.For(cloud): true}
	for _, v := range accountVars {
		given[v] = true
	}
	for v := range s.Wiring[u] {
		if given[v] {
			bad("wiring.%s.%s: a variable stowage-deploy gives itself", u, v)
		}
	}
	for v, l := range s.Later[u] {
		if given[v] {
			bad("later.%s.%s: a variable stowage-deploy gives itself", u, v)
		}
		for _, w := range l.With {
			if given[w] {
				bad("later.%s.%s.with: %s is a variable stowage-deploy gives itself", u, v, w)
			}
		}
		o, ok := d.CreateOptions[l.Option]
		if !ok {
			bad("later.%s.%s: %s has no create option %s", u, v, d.Product, l.Option)
			continue
		}
		if o.Var != v {
			bad("later.%s.%s: its option %s gives %s, not %s", u, v, l.Option, o.Var, v)
		}
		if o.Secret && o.OperatorFile == "" {
			bad("later.%s.%s: its option %s is secret and names no operator_file: a secret given later is kept there, never in the deployment's record", u, v, l.Option)
		}
	}
	if len(errs) > 0 {
		sort.Strings(errs)
		return fmt.Errorf("%s", strings.Join(errs, "; "))
	}
	return nil
}

// LeftOut is the variables of unit u left out (null) until reconfigure gives them: every `later`
// variable not in given, with the variables in its `with`.
func (s *Stack) LeftOut(u string, given map[string]bool) map[string]bool {
	out := map[string]bool{}
	for v, l := range s.Later[u] {
		if given[v] {
			continue
		}
		out[v] = true
		for _, w := range l.With {
			out[w] = true
		}
	}
	return out
}

// WiredValue is a wired variable's value, from its producer's output.
type WiredValue struct {
	V      any
	Secret bool
}

// Wired is consumer's wired variables from its producers' outputs (by unit; nil for a producer not
// applied yet). A producer absent from the deployment (an optional unit not made) leaves its
// variables out; one present and not applied refuses: a consumer is never planned before its
// producer is applied. A value from an output the producer marks sensitive (by unit, by output
// name) is a secret, whatever the wiring says.
func (s *Stack) Wired(consumer string, present map[string]bool, outputs map[string]map[string]any, sensitive map[string]map[string]bool) (map[string]WiredValue, error) {
	out := map[string]WiredValue{}
	vars := s.Wiring[consumer]
	names := make([]string, 0, len(vars))
	for v := range vars {
		names = append(names, v)
	}
	sort.Strings(names)
	for _, v := range names {
		w := vars[v]
		if !present[w.From] {
			continue
		}
		outs, ok := outputs[w.From]
		if !ok || outs == nil {
			return nil, fmt.Errorf("%s is wired from %s, which is not applied yet: %s is planned after it", consumer, w.From, consumer)
		}
		x, err := Lookup(outs, w.Output)
		if err != nil {
			return nil, fmt.Errorf("wiring %s.%s from %s: %w", consumer, v, w.From, err)
		}
		name, _, _ := strings.Cut(w.Output, ".")
		out[v] = WiredValue{V: x, Secret: w.Secret || sensitive[w.From][name]}
	}
	return out, nil
}

// Lookup is an output's value by its path: <output name>, or boxes.<box>.<field>.
func Lookup(outputs map[string]any, path string) (any, error) {
	parts := strings.Split(path, ".")
	cur, ok := outputs[parts[0]]
	if !ok {
		return nil, fmt.Errorf("no output %s", parts[0])
	}
	for i, p := range parts[1:] {
		m, ok := cur.(map[string]any)
		if !ok {
			return nil, fmt.Errorf("%s is not a map", strings.Join(parts[:i+1], "."))
		}
		if cur, ok = m[p]; !ok {
			return nil, fmt.Errorf("no %s", strings.Join(parts[:i+2], "."))
		}
	}
	return cur, nil
}
