// Package plan reads a saved plan as `tofu show -json <planfile>` gives it, and checks it against
// the root contract (docs/contract.md, "What stowage-deploy checks") before anything is applied:
// the `boxes` output (rule 4), a power plan (rule 5), a restore plan (rule 7), and names across
// units (rule 10).
package plan

import (
	"bytes"
	"encoding/json"
	"fmt"
	"maps"
	"reflect"
	"slices"
	"sort"
	"strings"

	"github.com/norvexlabs/stowage-deploy/internal/model"
	"github.com/norvexlabs/stowage-deploy/internal/ui"
)

// Plan is what stowage-deploy reads of a saved plan.
type Plan struct {
	ResourceChanges []ResourceChange        `json:"resource_changes"`
	OutputChanges   map[string]OutputChange `json:"output_changes"`
	// PriorState is the state the plan was made from, as OpenTofu refreshed it.
	PriorState struct {
		Values *struct {
			Root stateModule `json:"root_module"`
		} `json:"values"`
	} `json:"prior_state"`
	// Variables is the root's variables as the plan was made with them.
	Variables map[string]struct {
		Value json.RawMessage `json:"value"`
	} `json:"variables"`
	// Configuration is the root as the plan read it: the resources it declares, module by module.
	Configuration struct {
		Root configModule `json:"root_module"`
	} `json:"configuration"`
}

// configModule is a module of the plan's configuration: its resources and its module calls.
type configModule struct {
	Resources []struct {
		Mode string `json:"mode"`
		Type string `json:"type"`
		Name string `json:"name"`
	} `json:"resources"`
	Calls map[string]struct {
		Module configModule `json:"module"`
	} `json:"module_calls"`
}

// ResourceChange is one resource the plan covers (no-ops included).
type ResourceChange struct {
	Address string `json:"address"`
	// Module is the address of the module instance it is in ("" in the root), Name its name there.
	Module  string `json:"module_address"`
	Mode    string `json:"mode"`
	Type    string `json:"type"`
	Name    string `json:"name"`
	Deposed string `json:"deposed"`
	// ActionReason is why OpenTofu plans the action: replace_because_tainted for a resource the
	// state holds tainted.
	ActionReason string `json:"action_reason"`
	Change       struct {
		Actions      []string        `json:"actions"`
		Before       json.RawMessage `json:"before"`
		After        json.RawMessage `json:"after"`
		AfterUnknown json.RawMessage `json:"after_unknown"`
	} `json:"change"`
}

// OutputChange is one output the plan covers: its known value after, and which parts of it are
// unknown until applied.
type OutputChange struct {
	Actions      []string        `json:"actions"`
	After        json.RawMessage `json:"after"`
	AfterUnknown json.RawMessage `json:"after_unknown"`
}

// Parse reads `tofu show -json <planfile>`.
func Parse(js []byte) (*Plan, error) {
	var p Plan
	if err := json.Unmarshal(js, &p); err != nil {
		return nil, fmt.Errorf("the plan could not be read: %w", err)
	}
	return &p, nil
}

func (rc ResourceChange) action() string { return strings.Join(rc.Change.Actions, ",") }

// changes is whether the resource is managed and the plan does something to it.
func (rc ResourceChange) changes() bool {
	a := rc.action()
	return rc.Mode == "managed" && a != "no-op" && a != "read" && a != ""
}

// pathsOnly is whether rc is in a power plan's reach without touching a box (rule 5): its install
// updated in place in its `power` (to the plan's) and its `private_key_file` (to the plan's
// `ssh_key_file`, each machine's ~/ form, or to null: a root that leaves it to the environment, which
// every OpenTofu of a unit is given the same key by, unit.KeyFileVar), a seed's ctl_path (the planning machine's installer: the
// provider plans it at every plan), or a box's terraform_data (one its remake names, the VM
// module's disk directory) whose input moves to the plan's `disk_dir` (on the planning machine; its
// output, unknown until applied, follows). A change to a variable the plan does not have is none
// of these.
func (p *Plan) pathsOnly(rc ResourceChange, remake map[string]bool) bool {
	v := func(name string) (json.RawMessage, bool) {
		js := p.Variables[name].Value
		return js, len(js) > 0 && string(js) != "null"
	}
	switch rc.Type {
	case "stowage_vm_install":
		power, okp := v("power")
		key, okk := v("ssh_key_file")
		paths := map[string]json.RawMessage{}
		if okp {
			paths["power"] = power
		}
		if okk {
			paths["private_key_file"] = key
		}
		if len(paths) == 0 {
			return false
		}
		if rc.updatesOnly(paths, nil) {
			return true
		}
		if okk {
			paths["private_key_file"] = json.RawMessage("null")
			return rc.updatesOnly(paths, nil)
		}
		return false
	case "stowage_vm_seed":
		return rc.updatesOnly(map[string]json.RawMessage{"ctl_path": nil}, nil)
	case "terraform_data":
		dir, ok := v("disk_dir")
		return ok && remake[rc.Address] && rc.updatesOnly(map[string]json.RawMessage{"input": dir}, []string{"output"})
	}
	return false
}

// updatesOnly is whether rc is an in-place update that changes something, each change at one of
// paths (a dotted path into nested objects) to its value there (nil: any value), present before
// and after; nothing unknown until applied but the top-level keys of unknown, which are left out of
// the comparison.
func (rc ResourceChange) updatesOnly(paths map[string]json.RawMessage, unknown []string) bool {
	if rc.action() != "update" {
		return false
	}
	var u map[string]json.RawMessage
	if len(rc.Change.AfterUnknown) > 0 {
		if json.Unmarshal(rc.Change.AfterUnknown, &u) != nil {
			return false
		}
	}
	for k, js := range u {
		if !slices.Contains(unknown, k) && hasTrue(js) {
			return false
		}
	}
	b, okb := decodeExact(rc.Change.Before)
	a, oka := decodeExact(rc.Change.After)
	before, _ := b.(map[string]any)
	after, _ := a.(map[string]any)
	if !okb || !oka || before == nil || after == nil {
		return false
	}
	for _, k := range unknown {
		delete(before, k)
		delete(after, k)
	}
	changed := false
	for _, path := range slices.Sorted(maps.Keys(paths)) {
		keys := strings.Split(path, ".")
		bv, bok := at(before, keys)
		av, aok := at(after, keys)
		if !bok || !aok {
			if bok != aok {
				return false // added or taken away: not a value moved
			}
			continue
		}
		if reflect.DeepEqual(av, bv) {
			continue
		}
		if want := paths[path]; want != nil {
			if w, ok := decodeExact(want); !ok || !reflect.DeepEqual(w, av) {
				return false
			}
		}
		parent, _ := at(before, keys[:len(keys)-1])
		parent.(map[string]any)[keys[len(keys)-1]] = av
		changed = true
	}
	return changed && reflect.DeepEqual(before, after)
}

// at is the value at keys in v, a path through nested objects, and whether it is there (an empty
// path is v itself).
func at(v any, keys []string) (any, bool) {
	for _, k := range keys {
		m, ok := v.(map[string]any)
		if !ok {
			return nil, false
		}
		if v, ok = m[k]; !ok {
			return nil, false
		}
	}
	return v, true
}

// decodeExact is a JSON value decoded for comparison: numbers kept as written (json.Number), never
// rounded to a float; nil for an absent one.
func decodeExact(js json.RawMessage) (any, bool) {
	if len(js) == 0 {
		return nil, true // absent
	}
	d := json.NewDecoder(bytes.NewReader(js))
	d.UseNumber()
	var v any
	if d.Decode(&v) != nil || d.More() {
		return nil, false
	}
	return v, true
}

// hasTrue is whether an after_unknown value marks anything unknown (a true anywhere in it).
func hasTrue(js json.RawMessage) bool {
	var v any
	if len(js) == 0 || json.Unmarshal(js, &v) != nil {
		return len(js) != 0
	}
	var walk func(any) bool
	walk = func(v any) bool {
		switch t := v.(type) {
		case bool:
			return t
		case []any:
			for _, e := range t {
				if walk(e) {
					return true
				}
			}
		case map[string]any:
			for _, e := range t {
				if walk(e) {
					return true
				}
			}
		}
		return false
	}
	return walk(v)
}

// removes is whether the plan destroys or forgets the resource (alone or in a replacement).
func (rc ResourceChange) removes() bool {
	for _, a := range rc.Change.Actions {
		if a == "delete" || a == "forget" {
			return true
		}
	}
	return false
}

// Changes is the managed resources the plan changes (reads and no-ops left out), for ui.ShowPlan.
func (p *Plan) Changes() []ui.Change {
	var out []ui.Change
	for _, rc := range p.ResourceChanges {
		if rc.changes() {
			out = append(out, ui.Change{Action: rc.action(), Address: rc.Address})
		}
	}
	return out
}

// ChangedOutputs is the outputs the plan changes, sorted.
func (p *Plan) ChangedOutputs() []string {
	var out []string
	for name, oc := range p.OutputChanges {
		if strings.Join(oc.Actions, ",") != "no-op" {
			out = append(out, name)
		}
	}
	sort.Strings(out)
	return out
}

// Protection is the attribute that protects a resource from its destroy: the provider's installs'
// deletion_protection (an attribute of that name at any depth of a resource's values).
const Protection = "deletion_protection"

// Extra is one change a plan makes beyond turning protections off: its resource's address, and
// what it does ("<action> <address>", an update with the first path it changes otherwise).
type Extra struct{ Address, What string }

// Beyond is the changes the plan makes beyond turning protections off, sorted: every change but an
// update in place whose values differ only by a deletion_protection going from true to false and
// by values the provider computes again (absent from after, unknown until applied).
func (p *Plan) Beyond() []Extra {
	var bad []Extra
	for _, rc := range p.ResourceChanges {
		if !rc.changes() {
			continue
		}
		if rc.action() != "update" {
			bad = append(bad, Extra{rc.Address, rc.what()})
			continue
		}
		var before, after, unknown any
		if json.Unmarshal(rc.Change.Before, &before) != nil || json.Unmarshal(rc.Change.After, &after) != nil {
			bad = append(bad, Extra{rc.Address, "update " + rc.Address + " (unreadable)"})
			continue
		}
		if len(rc.Change.AfterUnknown) > 0 {
			_ = json.Unmarshal(rc.Change.AfterUnknown, &unknown)
		}
		if path, ok := onlyLifted("", before, after, unknown); !ok {
			bad = append(bad, Extra{rc.Address, "update " + rc.Address + " (" + path + ")"})
		}
	}
	sortExtras(bad)
	return bad
}

// what is "<action> <address>", and a deposed object's key: "delete <address> (deposed <key>)".
func (rc ResourceChange) what() string {
	if rc.Deposed != "" {
		return rc.action() + " " + rc.Address + " (deposed " + rc.Deposed + ")"
	}
	return rc.action() + " " + rc.Address
}

// Makes is the changes the plan makes that create, replace, destroy or forget a resource (a
// forgotten one leaves the state, never destroyed: what it made stays), sorted: what a remove's
// targeted lift must not do. A deposed object's delete is none: a lift refuses one held protected
// before it targets (Protected), and an unprotected one is deleted as the destroy would.
func (p *Plan) Makes() []Extra {
	var out []Extra
	for _, rc := range p.ResourceChanges {
		if rc.Mode != "managed" || rc.Deposed != "" {
			continue
		}
		a := rc.Change.Actions
		switch {
		case slices.Contains(a, "forget"):
			out = append(out, Extra{rc.Address, rc.what() + " (out of the state, never destroyed: delete by hand what it made)"})
		case slices.Contains(a, "create") || slices.Contains(a, "delete"):
			out = append(out, Extra{rc.Address, rc.what()})
		}
	}
	sortExtras(out)
	return out
}

// sortExtras sorts extras by address, then by what they do.
func sortExtras(e []Extra) {
	sort.Slice(e, func(i, j int) bool {
		if e[i].Address != e[j].Address {
			return e[i].Address < e[j].Address
		}
		return e[i].What < e[j].What
	})
}

// LiftOnly refuses a plan that does anything but turn protections off (Beyond), naming each other
// change.
func (p *Plan) LiftOnly() error {
	if bad := p.Beyond(); len(bad) > 0 {
		var what []string
		for _, e := range bad {
			what = append(what, e.What)
		}
		return fmt.Errorf("lifting the protection changes more than the protection: %s", strings.Join(what, ", "))
	}
	return nil
}

// Held is a resource object the state holds protected that the plan destroys, alone or in a
// replacement.
type Held struct {
	Address string
	// Deposed is the key of a deposed object (one a create_before_destroy replacement left behind,
	// its delete failed), "" for the current one.
	Deposed string
	// Tainted: the plan replaces it because the state holds it tainted.
	Tainted bool
	// What is "<action> <address>", with a deposed object's key.
	What string
}

// Protected is the resource objects the state holds protected (a deletion_protection true in the
// plan's before) that the plan destroys or replaces, a deposed object's delete included, sorted
// by address, then deposed key: a destroy their protection refuses.
func (p *Plan) Protected() []Held {
	var out []Held
	for _, rc := range p.ResourceChanges {
		if rc.Mode != "managed" || !slices.Contains(rc.Change.Actions, "delete") {
			continue
		}
		var before any
		if json.Unmarshal(rc.Change.Before, &before) != nil || !holds(before, true) {
			continue
		}
		out = append(out, Held{Address: rc.Address, Deposed: rc.Deposed, Tainted: rc.Deposed == "" && rc.ActionReason == "replace_because_tainted", What: rc.what()})
	}
	sort.Slice(out, func(i, j int) bool {
		if out[i].Address != out[j].Address {
			return out[i].Address < out[j].Address
		}
		return out[i].Deposed < out[j].Deposed
	})
	return out
}

// Lifts is the resources the plan updates in place turning a deletion_protection from true to
// false, sorted: a lift's targets.
func (p *Plan) Lifts() []string {
	var out []string
	for _, rc := range p.ResourceChanges {
		if rc.Mode != "managed" || rc.Deposed != "" || rc.action() != "update" {
			continue
		}
		var before, after any
		if json.Unmarshal(rc.Change.Before, &before) == nil && json.Unmarshal(rc.Change.After, &after) == nil && turnsOff(before, after) {
			out = append(out, rc.Address)
		}
	}
	sort.Strings(out)
	return out
}

// holds is whether v holds a deletion_protection of value want at any depth.
func holds(v any, want bool) bool {
	switch x := v.(type) {
	case map[string]any:
		for k, e := range x {
			if b, ok := e.(bool); ok && k == Protection && b == want {
				return true
			}
			if holds(e, want) {
				return true
			}
		}
	case []any:
		for _, e := range x {
			if holds(e, want) {
				return true
			}
		}
	}
	return false
}

// turnsOff is whether a deletion_protection true in a is false at the same place in b.
func turnsOff(a, b any) bool {
	switch x := a.(type) {
	case map[string]any:
		y, _ := b.(map[string]any)
		for k, v := range x {
			if bv, ok := v.(bool); ok && k == Protection {
				if av, ok := y[k].(bool); ok && bv && !av {
					return true
				}
				continue
			}
			if turnsOff(v, y[k]) {
				return true
			}
		}
	case []any:
		y, _ := b.([]any)
		for i, v := range x {
			if i < len(y) && turnsOff(v, y[i]) {
				return true
			}
		}
	}
	return false
}

// Needing is those of targets whose lift needs one of extras (Makes: never a deposed object): a
// target that is one of them (replaced), or whose prior state's depends_on (whole: what it depends
// on through others too, and what the configuration makes it depend on now) names one by its
// address without instance keys, sorted; none when no target is found to need one.
func (p *Plan) Needing(targets []string, extras []Extra) []string {
	of := map[string]bool{}
	self := map[string]bool{}
	for _, e := range extras {
		of[configAddress(e.Address)] = true
		self[e.Address] = true
	}
	want := map[string]bool{}
	for _, t := range targets {
		want[t] = true
	}
	found := map[string]bool{}
	for _, t := range targets {
		if self[t] {
			found[t] = true
		}
	}
	var walk func(m stateModule)
	walk = func(m stateModule) {
		for _, r := range m.Resources {
			if r.Mode != "managed" || !want[r.Address] {
				continue
			}
			for _, d := range r.DependsOn {
				if of[configAddress(d)] {
					found[r.Address] = true
					break
				}
			}
		}
		for _, c := range m.Children {
			walk(c)
		}
	}
	if p.PriorState.Values != nil {
		walk(p.PriorState.Values.Root)
	}
	return slices.Sorted(maps.Keys(found))
}

// configAddress is a resource instance's address without its instance keys (module.a["x"].t.n[0]
// → module.a.t.n), as a state's depends_on names it. A key's quoted string may hold brackets.
func configAddress(addr string) string {
	var b strings.Builder
	depth, quoted, escaped := 0, false, false
	for _, c := range addr {
		switch {
		case depth == 0 && c == '[':
			depth = 1
		case depth == 0:
			b.WriteRune(c)
		case escaped:
			escaped = false
		case quoted && c == '\\':
			escaped = true
		case c == '"':
			quoted = !quoted
		case !quoted && c == ']':
			depth = 0
		}
	}
	return b.String()
}

// isTrue is whether an after_unknown part says the whole value is unknown until applied.
func unknownWhole(u any) bool { b, ok := u.(bool); return ok && b }

// onlyLifted is whether a and b differ only by a deletion_protection true in a and false in b, and
// by values the provider computes again (absent from b, unknown until applied in u); else the first
// path that differs otherwise.
func onlyLifted(path string, a, b, u any) (string, bool) {
	switch x := a.(type) {
	case map[string]any:
		y, ok := b.(map[string]any)
		if !ok {
			return path, false
		}
		um, _ := u.(map[string]any)
		for _, k := range slices.Sorted(maps.Keys(x)) {
			if _, ok := y[k]; !ok && !unknownWhole(um[k]) {
				return path + "." + k, false
			}
		}
		for _, k := range slices.Sorted(maps.Keys(y)) {
			if p, ok := onlyLifted(path+"."+k, x[k], y[k], um[k]); !ok {
				return p, false
			}
		}
		return "", true
	case []any:
		y, ok := b.([]any)
		if !ok || len(x) != len(y) {
			return path, false
		}
		ul, _ := u.([]any)
		for i := range x {
			var ui any
			if i < len(ul) {
				ui = ul[i]
			}
			if p, ok := onlyLifted(fmt.Sprintf("%s[%d]", path, i), x[i], y[i], ui); !ok {
				return p, false
			}
		}
		return "", true
	case bool:
		if y, ok := b.(bool); ok && (x == y || (x && !y && strings.HasSuffix(path, "."+Protection))) {
			return "", true
		}
		return path, false
	}
	ja, _ := json.Marshal(a)
	jb, _ := json.Marshal(b)
	if string(ja) == string(jb) {
		return "", true
	}
	if path == "" {
		path = "its value"
	}
	return path, false
}

// Removed is the managed resources the plan destroys or forgets (alone or in a replacement).
func (p *Plan) Removed() []string {
	var out []string
	for _, rc := range p.ResourceChanges {
		if rc.Mode == "managed" && rc.removes() {
			out = append(out, rc.Address)
		}
	}
	return out
}

// Empty is whether the plan changes nothing: no resource, no output.
func (p *Plan) Empty() bool { return len(p.Changes()) == 0 && len(p.ChangedOutputs()) == 0 }

// Box is one box of the `boxes` output as planned. A field the plan cannot know yet (an address
// not reserved yet) is in Unknown and zero here. A reserved box (Made false) has no Server and an
// empty Remake; its other fields but Address and Names may be null. Addresses are opaque strings
// (module.x.module.core[0].stowage_vm_install.vm), compared whole.
type Box struct {
	Made        bool
	Address     string
	User        string
	HostKeyLine string
	ShortName   string
	Version     string
	Names       []string
	CtlPath     string
	Server      string
	Remake      []string
	Unknown     map[string]bool
}

// Boxes is the planned `boxes` output, checked complete (rule 4): every box has every field, known
// or to be known at apply; its server and remake known, since they are literal addresses; its box
// names known.
func (p *Plan) Boxes() (map[string]Box, error) {
	oc, ok := p.OutputChanges["boxes"]
	if !ok {
		return nil, fmt.Errorf("the root has no `boxes` output (contract rule 4)")
	}
	if isTrue(oc.AfterUnknown) {
		return nil, fmt.Errorf("the `boxes` output is unknown until applied: its boxes, their server and remake must be known at plan (contract rule 4)")
	}
	var after map[string]map[string]json.RawMessage
	if err := json.Unmarshal(oc.After, &after); err != nil || after == nil {
		return nil, fmt.Errorf("the `boxes` output is not a map of boxes (contract rule 4)")
	}
	unknown := map[string]json.RawMessage{}
	if len(oc.AfterUnknown) > 0 && string(oc.AfterUnknown) != "false" {
		if err := json.Unmarshal(oc.AfterUnknown, &unknown); err != nil {
			return nil, fmt.Errorf("the `boxes` output's unknown parts could not be read: %w", err)
		}
	}
	for name := range unknown {
		if _, ok := after[name]; !ok {
			after[name] = nil
		}
	}
	out := map[string]Box{}
	var errs []string
	for name, fields := range after {
		if isTrue(unknown[name]) {
			errs = append(errs, fmt.Sprintf("boxes.%s is unknown until applied", name))
			continue
		}
		unk := map[string]json.RawMessage{}
		if raw := unknown[name]; len(raw) > 0 && string(raw) != "false" {
			if err := json.Unmarshal(raw, &unk); err != nil {
				errs = append(errs, fmt.Sprintf("boxes.%s: its unknown parts could not be read", name))
				continue
			}
		}
		b := Box{Unknown: map[string]bool{}}
		for _, f := range model.BoxFields {
			v, known := fields[f]
			if isTrue(unk[f]) {
				b.Unknown[f] = true
				continue
			}
			if !known {
				errs = append(errs, fmt.Sprintf("boxes.%s lacks %s", name, f))
				continue
			}
			if f == "names" {
				if err := b.setNames(v, unk["names"]); err != nil {
					errs = append(errs, fmt.Sprintf("boxes.%s.names: %v", name, err))
				}
				continue
			}
			if err := b.set(f, v); err != nil {
				errs = append(errs, fmt.Sprintf("boxes.%s.%s: %v", name, f, err))
			}
		}
		for _, f := range []string{"made", "server", "remake"} {
			if b.Unknown[f] {
				errs = append(errs, fmt.Sprintf("boxes.%s.%s is unknown until applied: it must be known at plan", name, f))
			}
		}
		if !b.Unknown["server"] && !b.Unknown["remake"] && b.Server != "" && !contains(b.Remake, b.Server) {
			errs = append(errs, fmt.Sprintf("boxes.%s: its server %s is not in its remake", name, b.Server))
		}
		out[name] = b
	}
	if len(errs) > 0 {
		sort.Strings(errs)
		return nil, fmt.Errorf("the `boxes` output (contract rule 4): %s", strings.Join(errs, "; "))
	}
	return out, nil
}

// BoxesOf is the `boxes` output as a state holds it (`tofu output -json`'s value: every part
// known), checked as a plan's is.
func BoxesOf(v any) (map[string]Box, error) {
	raw, err := json.Marshal(v)
	if err != nil {
		return nil, err
	}
	p := &Plan{OutputChanges: map[string]OutputChange{"boxes": {After: raw, AfterUnknown: json.RawMessage("false")}}}
	return p.Boxes()
}

func (b *Box) set(f string, raw json.RawMessage) error {
	if string(raw) == "null" {
		switch f {
		case "made":
			return fmt.Errorf("null")
		case "server", "remake":
			// A reserved box (made = false) has no server yet, so nothing a restore remakes.
			if b.Made {
				return fmt.Errorf("null, for a box made")
			}
		}
		return nil
	}
	var err error
	switch f {
	case "made":
		err = json.Unmarshal(raw, &b.Made)
	case "remake":
		err = json.Unmarshal(raw, &b.Remake)
		if err == nil && len(b.Remake) == 0 && b.Made {
			err = fmt.Errorf("empty, for a box made")
		}
	default:
		var s string
		err = json.Unmarshal(raw, &s)
		switch f {
		case "address":
			b.Address = s
		case "user":
			b.User = s
		case "host_key_line":
			b.HostKeyLine = s
		case "short_name":
			b.ShortName = s
		case "version":
			b.Version = s
		case "ctl_path":
			b.CtlPath = s
		case "server":
			b.Server = s
			if err == nil && s == "" && b.Made {
				err = fmt.Errorf("empty, for a box made")
			}
		}
	}
	if err != nil {
		return fmt.Errorf("not of the contract's type: %v", err)
	}
	return nil
}

// setNames reads the box's names one by one: a name unknown until applied (its after_unknown
// element true) or null is none yet, and an empty one is none.
func (b *Box) setNames(raw, unknown json.RawMessage) error {
	if string(raw) == "null" {
		return nil
	}
	var items []json.RawMessage
	if err := json.Unmarshal(raw, &items); err != nil {
		return fmt.Errorf("not of the contract's type: %v", err)
	}
	var unk []bool
	if len(unknown) > 0 && unknown[0] == '[' {
		if err := json.Unmarshal(unknown, &unk); err != nil {
			return fmt.Errorf("its unknown parts could not be read: %v", err)
		}
	}
	for i, it := range items {
		if (i < len(unk) && unk[i]) || string(it) == "null" {
			continue
		}
		var n string
		if err := json.Unmarshal(it, &n); err != nil {
			return fmt.Errorf("not of the contract's type: %v", err)
		}
		if n != "" {
			b.Names = append(b.Names, n)
		}
	}
	return nil
}

func isTrue(raw json.RawMessage) bool { return strings.TrimSpace(string(raw)) == "true" }

func contains(l []string, s string) bool {
	for _, x := range l {
		if x == s {
			return true
		}
	}
	return false
}

// Kind is what a plan is for: what the contract allows it to change.
type Kind int

const (
	// Apply is an ordinary plan.
	Apply Kind = iota
	// Power changes the `power` variable alone (rule 5).
	Power
	// Restore replaces the remake addresses (rule 7).
	Restore
	// Destroy destroys the whole unit (remove).
	Destroy
	// Lift is a remove's protection lift. One that does more than turn protections off (Beyond) is
	// planned again with -target of what it lifts, or refused: either way its boxes output is not
	// what is applied, so one it cannot read (rule 4: unknown, or, with -target, left out as
	// depending on what is not targeted) is no refusal, and none is returned. Otherwise it is
	// checked as an ordinary plan's.
	Lift
)

// Expect is what the product's descriptor says of a unit's plan.
type Expect struct {
	// Boxes is the product's boxes (its installers): every box of the output is one of them. Nil
	// checks none.
	Boxes []string
	// Exact: the unit is the product's only root on its cloud, so every box of the product is in
	// its output (made or reserved).
	Exact bool
	// Replace is a restore's -replace list: the one thing it may destroy (contract rule 7).
	Replace []string
	// Target is a lift's -target list.
	Target []string
}

// Check checks a plan of kind against the contract and returns its boxes (none for a destroy, nor
// for a lift whose boxes output it cannot read and need not: see Lift).
func Check(p *Plan, kind Kind, e Expect) (map[string]Box, error) {
	if kind == Destroy {
		return nil, p.undeclared()
	}
	boxes, err := p.Boxes()
	if err != nil {
		if kind == Lift && (len(e.Target) > 0 || len(p.Beyond()) > 0) {
			return nil, nil
		}
		return nil, err
	}
	if e.Boxes != nil {
		known := map[string]bool{}
		var errs []string
		for _, b := range e.Boxes {
			known[b] = true
			if _, ok := boxes[b]; e.Exact && !ok {
				errs = append(errs, "box "+b+" is missing from it")
			}
		}
		for b := range boxes {
			if !known[b] {
				errs = append(errs, "box "+b+" is none of the product's (its installers)")
			}
		}
		if len(errs) > 0 {
			sort.Strings(errs)
			return nil, fmt.Errorf("the `boxes` output (contract rule 4): %s", strings.Join(errs, "; "))
		}
	}
	remake := map[string]bool{}
	servers := map[string]bool{}
	for _, b := range boxes {
		for _, a := range b.Remake {
			remake[a] = true
		}
		if b.Server != "" {
			servers[b.Server] = true
		}
	}
	var stray []string
	for _, rc := range p.ResourceChanges {
		if rc.Mode == "managed" && rc.Type == "stowage_vm_install" && rc.action() != "delete" && !remake[rc.Address] {
			stray = append(stray, rc.Address)
		}
	}
	if len(stray) > 0 {
		sort.Strings(stray)
		return nil, fmt.Errorf("%s: a stowage_vm_install in no box's remake (contract rule 4): every install is a box", strings.Join(stray, ", "))
	}
	switch kind {
	case Power:
		var other []string
		for _, rc := range p.ResourceChanges {
			if !rc.changes() {
				continue
			}
			if servers[rc.Address] && rc.action() == "update" {
				continue
			}
			if p.pathsOnly(rc, remake) { // every install is in a box's remake (rule 4, above)
				continue
			}
			other = append(other, rc.action()+" "+rc.Address)
		}
		if len(other) > 0 {
			sort.Strings(other)
			return nil, fmt.Errorf("a power change changes its boxes' servers alone, in place, their installs' power and the planning machine's paths their states keep (the installs' key file, the seeds' ctl_path, the disk directory) (contract rule 5); this plan also does: %s — while the boxes run, apply those first (`reconfigure`); while they are stopped, nothing reaches them: undo the stack or .env changes made since the unit was last applied, start it, then make them again and run `reconfigure`", strings.Join(other, ", "))
		}
	case Restore:
		allowed := map[string]bool{}
		for _, a := range e.Replace {
			allowed[a] = true
		}
		var other []string
		for _, rc := range p.ResourceChanges {
			if rc.Mode == "managed" && rc.removes() && !(allowed[rc.Address] && remake[rc.Address]) {
				other = append(other, rc.Address)
			}
		}
		if len(other) > 0 {
			sort.Strings(other)
			return nil, fmt.Errorf("a restore destroys nothing but what it replaces, of its boxes' remake (contract rule 7); this plan destroys: %s", strings.Join(other, ", "))
		}
	}
	return boxes, nil
}

// Names is a unit's cloud resource names as planned: (type, name) of every managed resource whose
// planned value has a `name` attribute, to its address.
func (p *Plan) Names() map[[2]string]string {
	out := map[[2]string]string{}
	for _, rc := range p.ResourceChanges {
		if rc.Mode != "managed" || rc.action() == "delete" || len(rc.Change.After) == 0 {
			continue
		}
		var after struct {
			Name *string `json:"name"`
		}
		if json.Unmarshal(rc.Change.After, &after) == nil && after.Name != nil && *after.Name != "" {
			out[[2]string{rc.Type, *after.Name}] = rc.Address
		}
	}
	return out
}

// stateModule is a module of `tofu show -json` (a state): its resources and its children.
type stateModule struct {
	Resources []struct {
		Address   string   `json:"address"`
		Mode      string   `json:"mode"`
		Type      string   `json:"type"`
		DependsOn []string `json:"depends_on"`
		Values    struct {
			Name *string `json:"name"`
		} `json:"values"`
	} `json:"resources"`
	Children []stateModule `json:"child_modules"`
}

// StateNames is a unit's cloud resource names as its state holds them (`tofu show -json`): (type,
// name) of every managed resource with a `name` attribute, to its address. An empty state has none.
func StateNames(js []byte) (map[[2]string]string, error) {
	out := map[[2]string]string{}
	if len(strings.TrimSpace(string(js))) == 0 {
		return out, nil
	}
	var st struct {
		Values *struct {
			Root stateModule `json:"root_module"`
		} `json:"values"`
	}
	if err := json.Unmarshal(js, &st); err != nil {
		return nil, fmt.Errorf("the state as tofu shows it: %w", err)
	}
	if st.Values == nil {
		return out, nil
	}
	var walk func(m stateModule)
	walk = func(m stateModule) {
		for _, r := range m.Resources {
			if r.Mode == "managed" && r.Values.Name != nil && *r.Values.Name != "" {
				out[[2]string{r.Type, *r.Values.Name}] = r.Address
			}
		}
		for _, c := range m.Children {
			walk(c)
		}
	}
	walk(st.Values.Root)
	return out, nil
}

// Disjoint refuses units of one deployment whose boxes' names overlap, or whose cloud resources of
// one type share a name (contract rule 10). boxes and names are by unit ref (<unit>[.<name>]).
func Disjoint(boxes map[string]map[string]Box, names map[string]map[[2]string]string) error {
	var errs []string
	seen := map[string][2]string{} // name → (ref, box)
	for _, ref := range sortedKeys(boxes) {
		for _, b := range sortedKeys(boxes[ref]) {
			for _, n := range boxes[ref][b].Names {
				if n == "" {
					continue
				}
				if o, ok := seen[n]; ok && o[0] != ref {
					errs = append(errs, fmt.Sprintf("%s is the name of %s's box %s and of %s's box %s", n, o[0], o[1], ref, b))
					continue
				}
				seen[n] = [2]string{ref, b}
			}
		}
	}
	res := map[[2]string]string{}
	for _, ref := range sortedKeys(names) {
		for k, addr := range names[ref] {
			if o, ok := res[k]; ok {
				errs = append(errs, fmt.Sprintf("%s %q is the name of %s and of %s's %s", k[0], k[1], o, ref, addr))
				continue
			}
			res[k] = ref + "'s " + addr
		}
	}
	if len(errs) > 0 {
		sort.Strings(errs)
		return fmt.Errorf("the units' names overlap (contract rule 10): %s", strings.Join(errs, "; "))
	}
	return nil
}

func sortedKeys[V any](m map[string]V) []string {
	var out []string
	for k := range m {
		out = append(out, k)
	}
	sort.Strings(out)
	return out
}

// installTypes is the provider's install resources, whose `inputs` are what the installer is given.
var installTypes = map[string]bool{"stowage_vm_install": true, "stowage_docker_install": true, "stowage_kubernetes_install": true}

// Input is one input of one install: its resource address and its key.
type Input struct{ Address, Key string }

// String is the input as messages name it, and as adopt --drop takes it: `<address>: <KEY>`.
func (i Input) String() string { return i.Address + ": " + i.Key }

// InputsKept is, for each install the plan updates, the inputs its state gives a value (an empty
// or null one is as none: the installer takes them alike) that the plan takes away (or gives
// empty), gives another value, or knows only at the apply (a key, or the whole map), each sorted by its String: keys
// alone, never values. A new input is none of these.
func (p *Plan) InputsKept() (taken, changed, later []Input, err error) {
	for _, rc := range p.ResourceChanges {
		if rc.Mode != "managed" || !installTypes[rc.Type] || rc.action() != "update" {
			continue
		}
		var before, after struct {
			Inputs map[string]*string `json:"inputs"`
		}
		var unknown struct {
			Inputs json.RawMessage `json:"inputs"`
		}
		if err := json.Unmarshal(rc.Change.Before, &before); err != nil {
			return nil, nil, nil, fmt.Errorf("%s: its state's inputs: %w", rc.Address, err)
		}
		// An unknown value, or a whole unknown map, is left out of after and true in after_unknown.
		if err := json.Unmarshal(rc.Change.After, &after); err != nil {
			return nil, nil, nil, fmt.Errorf("%s: its planned inputs: %w", rc.Address, err)
		}
		if len(rc.Change.AfterUnknown) > 0 {
			if err := json.Unmarshal(rc.Change.AfterUnknown, &unknown); err != nil {
				return nil, nil, nil, fmt.Errorf("%s: %w", rc.Address, err)
			}
		}
		all := isTrue(unknown.Inputs)
		keys := map[string]bool{}
		if !all && len(unknown.Inputs) > 0 {
			_ = json.Unmarshal(unknown.Inputs, &keys)
		}
		for k, v := range before.Inputs {
			// An input given empty (or null) is one never given: the installer takes either alike.
			was, now := "", ""
			if v != nil {
				was = *v
			}
			w, given := after.Inputs[k]
			if w != nil {
				now = *w
			}
			in := Input{Address: rc.Address, Key: k}
			switch {
			case was == "":
			case all || keys[k]:
				later = append(later, in)
			case !given || now == "": // given empty: the provider gives it empty, as taken away
				taken = append(taken, in)
			case now != was:
				changed = append(changed, in)
			}
		}
	}
	for _, l := range [][]Input{taken, changed, later} {
		sort.Slice(l, func(i, j int) bool { return l[i].String() < l[j].String() })
	}
	return taken, changed, later, nil
}

// stepTypes is the resource types whose destroy-time step, a `when = destroy` provisioner, is in
// the root's configuration, not in a provider: an object of one the root no longer declares is
// destroyed without it.
var stepTypes = map[string]bool{"terraform_data": true, "null_resource": true}

// Undeclared is a destroy plan that destroys objects of a step type (stepTypes) whose resource the
// root no longer declares: a destroy-time step they may hold (the state records no provisioner),
// gone with the configuration, would not run (a VM module's stop before its disks are deleted,
// say), so a remove refuses it. An ordinary apply of the root drops them as the root now says; a
// restore plan's destroys outside its remake are refused by rule 7 already.
type Undeclared struct {
	// Addresses is theirs, sorted.
	Addresses []string
}

func (u *Undeclared) Error() string {
	return fmt.Sprintf("its destroy would destroy %s, which its root no longer declares: a destroy-time step it may hold (the state records no provisioner) would not run", strings.Join(u.Addresses, ", "))
}

// undeclared is the plan's Undeclared, or nil.
func (p *Plan) undeclared() error {
	var out []string
	for _, rc := range p.ResourceChanges {
		if rc.Mode == "managed" && stepTypes[rc.Type] && slices.Contains(rc.Change.Actions, "delete") && !p.declares(rc) && !slices.Contains(out, rc.Address) {
			out = append(out, rc.Address)
		}
	}
	if len(out) == 0 {
		return nil
	}
	sort.Strings(out)
	return &Undeclared{Addresses: out}
}

// declares is whether the plan's configuration declares rc's resource: its module, each call by
// name (the instance keys left out), then a managed resource of its type and name. An address it
// cannot read is undeclared.
func (p *Plan) declares(rc ResourceChange) bool {
	calls, ok := moduleCalls(rc.Module)
	if !ok {
		return false
	}
	m := p.Configuration.Root
	for _, c := range calls {
		call, ok := m.Calls[c]
		if !ok {
			return false
		}
		m = call.Module
	}
	for _, r := range m.Resources {
		if r.Mode == "managed" && r.Type == rc.Type && r.Name == rc.Name {
			return true
		}
	}
	return false
}

// moduleCalls is a module instance's address (module.a["k"].module.b[0]) as its calls' names
// (a, b): each `module.<name>` with an optional key, a number or a quoted string.
func moduleCalls(addr string) ([]string, bool) {
	var out []string
	for addr != "" {
		rest, ok := strings.CutPrefix(addr, "module.")
		if !ok {
			return nil, false
		}
		i := strings.IndexAny(rest, ".[")
		if i < 0 {
			i = len(rest)
		}
		if i == 0 {
			return nil, false
		}
		out = append(out, rest[:i])
		rest = rest[i:]
		if strings.HasPrefix(rest, "[") {
			end, ok := keyEnd(rest)
			if !ok {
				return nil, false
			}
			rest = rest[end:]
		}
		if rest == "" {
			break
		}
		if addr, ok = strings.CutPrefix(rest, "."); !ok || addr == "" {
			return nil, false
		}
	}
	return out, true
}

// keyEnd is the length of the instance key s starts with: [<digits>] or ["<string>"] (backslash
// escapes in the string).
func keyEnd(s string) (int, bool) {
	if strings.HasPrefix(s, `["`) {
		for i := 2; i < len(s); i++ {
			switch s[i] {
			case '\\':
				i++
			case '"':
				if i+1 < len(s) && s[i+1] == ']' {
					return i + 2, true
				}
				return 0, false
			}
		}
		return 0, false
	}
	i := 1
	for i < len(s) && s[i] >= '0' && s[i] <= '9' {
		i++
	}
	if i == 1 || i >= len(s) || s[i] != ']' {
		return 0, false
	}
	return i + 1, true
}
