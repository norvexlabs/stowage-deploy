package app

import (
	"fmt"
	"strings"

	"github.com/norvexlabs/stowage-deploy/internal/model"
)

// A unit's stack_ipv6 (docs/stack.md) is read by its boxes once, when they are made: it is
// recorded in the unit's settings before the unit is first planned (true, false, or null for
// left out), given from the record on every run, and the stack saying otherwise refuses every run
// but a remove before anything is planned.

// stackSays is the stack's stack_ipv6 for unit u: true, false, or nil (left out).
func stackSays(stack *model.Stack, u string) any {
	if v := stack.Units[u].StackIPv6; v != nil {
		return *v
	}
	return nil
}

// madeWith is the stack_ipv6 an instance's boxes were made with (nil: left out), and whether it
// is known: the one recorded; none recorded, left out for a unit applied (made before it was
// recorded), unknown for one never planned.
func madeWith(inst *model.Instance) (any, bool) {
	if v, ok := inst.Settings["stack_ipv6"]; ok {
		return v, true
	}
	return nil, inst.Applied
}

// rootLacks is why o's root cannot take stack_ipv6 and the fix, for a refusal: its release's root,
// or a development run's local package (--root-dir).
func rootLacks(o *Opened) (why, fix string) {
	if d := o.Instance.Dev; d != nil {
		return "its local package cannot take it", fmt.Sprintf("declare a stack_ipv6 variable (bool) in the root of its local package (--root-dir %s)", d.RootDir)
	}
	return "its release cannot take it", "pin a release whose root declares it"
}

// recordStackIPv6 records the stack's stack_ipv6 as the unit's when its value is not known yet
// (madeWith), saying whether it did: before its first plan, so whatever that plan's apply makes is
// made with it (the caller writes the record before it applies; adopt only once its apply went
// through: a carried unit's boxes were made by another tool, and one refusing the value leaves
// nothing recorded). A value for a root that declares no stack_ipv6 is refused, nothing recorded.
func recordStackIPv6(o *Opened) (bool, error) {
	if _, known := madeWith(o.Instance); known {
		return false, nil
	}
	v, err := stackGiven(o)
	if err != nil {
		return false, err
	}
	if o.Instance.Settings == nil {
		o.Instance.Settings = map[string]any{}
	}
	o.Instance.Settings["stack_ipv6"] = v
	return true, nil
}

// stackGiven is the stack's stack_ipv6 for o, refused for a root that declares none.
func stackGiven(o *Opened) (any, error) {
	v := stackSays(o.Stack, o.Ref.Unit)
	if v != nil && !o.Declares("stack_ipv6") {
		why, fix := rootLacks(o)
		return nil, fmt.Errorf("%s: stacks/%s.yaml gives units.%s.stack_ipv6, and the root of %s on %s declares no stack_ipv6 (%s): take the key out of the stack, or %s", o.Name(), o.Stack.Stack, o.Ref.Unit, o.Descriptor.Product, o.Deployment.Cloud, why, fix)
	}
	return v, nil
}

// stackIPv6Root refuses a unit recorded with a stack_ipv6 whose root (a new pin's, a set's, a
// local package's) declares none: its boxes were made with it. A remove does not check it: the
// root, declaring none, is given none.
func stackIPv6Root(o *Opened) error {
	v := o.Instance.Settings["stack_ipv6"]
	if v == nil || o.Declares("stack_ipv6") {
		return nil
	}
	why, fix := rootLacks(o)
	return fmt.Errorf("%s: its boxes were made with stack_ipv6 %v (units.%s.stack_ipv6 of stacks/%s.yaml), and the root of %s on %s declares no stack_ipv6 (%s): %s", o.Name(), v, o.Ref.Unit, o.Stack.Stack, o.Descriptor.Product, o.Deployment.Cloud, why, fix)
}

// stackIPv6Kept refuses an instance whose stack_ipv6 in the stack is not the one its boxes were
// made with (madeWith), naming the commands that make them again (remakeCommands).
func stackIPv6Kept(dep *model.Deployment, stack *model.Stack, ref model.Ref, inst *model.Instance) error {
	made, known := madeWith(inst)
	now := stackSays(stack, ref.Unit)
	if !known || now == made {
		return nil
	}
	show := func(v any) string {
		if v == nil {
			return "left out"
		}
		return fmt.Sprint(v)
	}
	back := "take it out of the stack"
	if made != nil {
		back = fmt.Sprintf("set it back to %v", made)
	}
	return fmt.Errorf("%s/%s: units.%s.stack_ipv6 in stacks/%s.yaml is %s, and the unit's boxes were made with it %s: a box reads it once, when it is made; %s, or make the boxes again with it: %s", dep.Slug, ref, ref.Unit, stack.Stack, show(now), show(made), back, remakeCommands(dep, stack, ref))
}

// remakeCommands is the commands that make ref's boxes again, as remove and add take them: a
// repeated unit's instance alone; an optional unit with the units of the deployment that need it
// (wiring or after, at any depth: remove refuses it before them) removed first, in the order
// remove takes them, and added again in the stack's order; otherwise, or when one of those is made
// by create, the whole deployment.
func remakeCommands(dep *model.Deployment, stack *model.Stack, ref model.Ref) string {
	slug := dep.Slug
	whole := fmt.Sprintf("stowage-deploy remove %s, then stowage-deploy create %s --stack %s [options]", slug, slug, stack.Stack)
	su := stack.Units[ref.Unit]
	if su.Repeated {
		return fmt.Sprintf("stowage-deploy remove %s %s %s, then stowage-deploy add %s %s %s [options]", slug, ref.Unit, ref.Name, slug, ref.Unit, ref.Name)
	}
	if !su.Optional {
		return whole
	}
	present := func(u string) bool {
		rec := dep.Units[u]
		return rec != nil && (rec.Instance != nil || len(rec.Instances) > 0)
	}
	set := map[string]bool{ref.Unit: true}
	for grew := true; grew; {
		grew = false
		for _, u := range sortedNames(stack.Units) {
			if set[u] || !present(u) {
				continue
			}
			for _, n := range stack.Needs(u) {
				if set[n] {
					set[u], grew = true, true
					break
				}
			}
		}
	}
	for u := range set {
		if x := stack.Units[u]; !x.Optional && !x.Repeated {
			return whole
		}
	}
	rev, err := stack.Reverse(set)
	if err != nil {
		return whole
	}
	order, err := stack.Order(set)
	if err != nil {
		return whole
	}
	each := func(verb, u, opts string) []string {
		if !stack.Units[u].Repeated {
			return []string{fmt.Sprintf("stowage-deploy %s %s %s%s", verb, slug, u, opts)}
		}
		var out []string
		for _, n := range sortedNames(dep.Units[u].Instances) {
			out = append(out, fmt.Sprintf("stowage-deploy %s %s %s %s%s", verb, slug, u, n, opts))
		}
		return out
	}
	var cmds []string
	for _, u := range rev {
		cmds = append(cmds, each("remove", u, "")...)
	}
	for _, u := range order {
		cmds = append(cmds, each("add", u, " [options]")...)
	}
	return strings.Join(cmds, ", then ")
}

// stackIPv6Kept is stackIPv6Kept for every instance of the run's deployment, before the run plans
// or changes anything: a run applying one unit and refusing the next would leave it half done.
func (r *run) stackIPv6Kept() error {
	for _, u := range sortedNames(r.dep.Units) {
		rec := r.dep.Units[u]
		if _, ok := r.stack.Units[u]; !ok {
			continue // the stack's own check names a unit it lacks
		}
		if rec.Instance != nil {
			if err := stackIPv6Kept(r.dep, r.stack, model.Ref{Unit: u}, rec.Instance); err != nil {
				return err
			}
		}
		for _, n := range sortedNames(rec.Instances) {
			if err := stackIPv6Kept(r.dep, r.stack, model.Ref{Unit: u, Name: n}, rec.Instances[n]); err != nil {
				return err
			}
		}
	}
	return nil
}
