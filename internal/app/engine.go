package app

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"sort"
	"strings"

	"github.com/norvexlabs/stowage-deploy/internal/backup"
	"github.com/norvexlabs/stowage-deploy/internal/model"
	"github.com/norvexlabs/stowage-deploy/internal/plan"
	"github.com/norvexlabs/stowage-deploy/internal/remote"
	"github.com/norvexlabs/stowage-deploy/internal/stowagecli"
	"github.com/norvexlabs/stowage-deploy/internal/ui"
	"github.com/norvexlabs/stowage-deploy/internal/unit"
)

// ErrNotProven is a handoff whose kit check said its kit was not taken (exit 1): the run stops.
var ErrNotProven = errors.New("not proven")

// run is one operation on a deployment: its units opened once, the values of this run alone
// (secret options, kits), the boxes of each applied unit.
type run struct {
	a     *App
	ctx   context.Context
	dep   *model.Deployment
	stack *model.Stack

	opened map[string]*Opened
	// clouds is the clouds this run applies units on (on): a unit on another is opened on its state
	// alone.
	clouds map[string]bool
	// pre is the command's check of this machine's access, one for all its deployments.
	pre *preflight
	// sealRaw is .env as written, for a run that seals the operator's files after it (sealing),
	// and sealWarned the problems it warned of, each once.
	sealRaw    map[string]string
	sealWarned map[string]bool
	// extra is this run's values per unit: secret options, overrides.
	extra map[string]unit.Inputs
	// options is this run's options by name (a handoff's answer may name one).
	options map[string]any
	// kits is the kits issued and not taken yet, per target unit: given at its next apply.
	kits map[string][]*issued
	// describes is each box's describe --json, by address.
	describes map[string]*describe
	// tmp is this run's 0700 directory of kit files, removed at its end.
	tmp string
	// state is each applied unit's outputs as last read (cleared by its apply or refresh).
	state map[string]map[string]any
	// names is each applied unit's cloud resource names as last read (cleared with state).
	names map[string]map[[2]string]string
	// resume is a run on a deployment that exists: its operator files are its own.
	resume bool
	// fromSet is the set a create makes the deployment from (none: an ordinary run).
	fromSet *backup.Set
	// setExports is the boxes of that set, checked, by unit (setBoxes).
	setExports map[string]map[string]*setBox
	// restoring, set by a create from set, restores a unit made from its exports.
	restoring func(model.Ref) error
	// again is the command that takes a restore under way up (restore --set, create --from-set).
	// It holds --unrecorded when the operator gave it (takenUpBy).
	again string
	// unrecorded is --unrecorded: the operator's word for every backup nothing proves.
	unrecorded bool
	// create is a create from a set (else again is a restore's).
	create bool
	// removing is a remove's run: its units are given the stack_ipv6 recorded (none when nothing
	// is) and run where they are recorded, whatever the stack says now: kept is not checked, nothing is
	// recorded.
	removing bool
	// typed is a command run as typed (tf): what is wired from a unit whose state holds nothing is
	// left to its -var.
	typed bool
	// unsaved is a stack_ipv6 recorded by inputs and not written yet: an apply writes the record
	// first.
	unsaved bool
}

// issued is one kit held in memory between its issue and its take.
type issued struct {
	from     model.Ref
	handoff  string
	h        model.Handoff
	instance string
	kit      []byte
	code     string
	file     string
	check    bool
	fromBox  plan.Box
}

func (a *App) newRun(ctx context.Context, dep *model.Deployment, stack *model.Stack) *run {
	return &run{a: a, ctx: ctx, dep: dep, stack: stack, opened: map[string]*Opened{}, clouds: map[string]bool{}, pre: a.newPreflight(), extra: map[string]unit.Inputs{},
		options: map[string]any{}, kits: map[string][]*issued{}, describes: map[string]*describe{}, state: map[string]map[string]any{}, names: map[string]map[[2]string]string{}}
}

// close removes what the run kept on disk (its kit files).
func (r *run) close() {
	if r.tmp != "" {
		_ = os.RemoveAll(r.tmp)
	}
}

// open is ref opened once: with its cloud's keys when the run applies units on its cloud (on), else on
// its state alone, and again once the run does.
func (r *run) open(ref model.Ref) (*Opened, error) {
	inst, err := r.dep.Get(ref)
	if err != nil {
		return nil, err
	}
	on := r.clouds[inst.Cloud]
	if o, ok := r.opened[ref.String()]; ok && (!on || !o.stateOnly) {
		return o, nil
	}
	o, err := r.a.openFor(r.ctx, r.dep, r.stack, ref, opening{stateOnly: !on})
	if err != nil {
		return nil, err
	}
	r.sealableProduct(o.Descriptor)
	r.opened[ref.String()] = o
	return o, nil
}

func (r *run) put() error { return r.a.PutDeployment(r.ctx, r.dep) }

// present is the units of the deployment.
func (r *run) present() map[string]bool {
	p := map[string]bool{}
	for u := range r.dep.Units {
		p[u] = true
	}
	return p
}

// refs is the deployment's states in the stack's order (a repeated unit's instances by name).
func (r *run) refs(reverse bool) ([]model.Ref, error) {
	order, err := r.stack.Order(r.present())
	if err != nil {
		return nil, err
	}
	if reverse {
		for i, j := 0, len(order)-1; i < j; i, j = i+1, j-1 {
			order[i], order[j] = order[j], order[i]
		}
	}
	var out []model.Ref
	for _, u := range order {
		if r.dep.Units[u].Instance != nil {
			out = append(out, model.Ref{Unit: u})
			continue
		}
		var names []string
		for n := range r.dep.Units[u].Instances {
			names = append(names, n)
		}
		sort.Strings(names)
		if reverse {
			sort.Sort(sort.Reverse(sort.StringSlice(names)))
		}
		for _, n := range names {
			out = append(out, model.Ref{Unit: u, Name: n})
		}
	}
	return out, nil
}

// boxes is an applied unit's boxes as its state holds them, and its raw outputs.
func (r *run) boxes(ref model.Ref) (map[string]plan.Box, map[string]any, error) {
	inst, err := r.dep.Get(ref)
	if err != nil || !inst.Applied {
		return nil, nil, err
	}
	values, ok := r.state[ref.String()]
	if !ok {
		o, err := r.open(ref)
		if err != nil {
			return nil, nil, err
		}
		out, err := o.Outputs()
		if err != nil {
			return nil, nil, err
		}
		values = out.Values
		r.state[ref.String()] = values
	}
	b, err := plan.BoxesOf(values["boxes"])
	if err != nil {
		return nil, nil, fmt.Errorf("%s/%s: %w", r.dep.Slug, ref, err)
	}
	return b, values, nil
}

// inputs is what an ordinary apply of ref gives: the unit's inputs, this run's values, and its
// handoffs' kits (those issued for it now, and the instances whose kit it took before: still
// named, with no file, so the root keeps the box made).
func (r *run) inputs(o *Opened) (unit.Inputs, error) {
	if !r.removing {
		if err := r.a.kept(r.dep, r.stack, o.Ref, o.Instance); err != nil {
			return nil, err
		}
		recorded, err := recordStackIPv6(o)
		if err != nil {
			return nil, err
		}
		r.unsaved = r.unsaved || recorded
	}
	wired, err := r.a.Wired(r.ctx, o, r.removing, r.typed)
	if err != nil {
		return nil, err
	}
	in, err := r.a.Inputs(o, wired)
	if err != nil {
		return nil, err
	}
	if !r.removing {
		if err := stackIPv6Root(o); err != nil {
			return nil, err
		}
	}
	for k, v := range r.extra[o.Ref.String()] {
		in[k] = v
	}
	kitVars, codeVars := map[string]map[string]any{}, map[string]map[string]any{}
	ts, err := r.targets(o.Ref)
	if err != nil {
		return nil, err
	}
	for _, t := range ts {
		if r.dep.IsTaken(t.from, t.handoff) {
			if kitVars[t.h.KitVar] == nil {
				kitVars[t.h.KitVar] = map[string]any{}
			}
			kitVars[t.h.KitVar][t.instance] = ""
		}
	}
	for _, k := range r.kits[o.Ref.String()] {
		if kitVars[k.h.KitVar] == nil {
			kitVars[k.h.KitVar] = map[string]any{}
		}
		if codeVars[k.h.CodeVar] == nil {
			codeVars[k.h.CodeVar] = map[string]any{}
		}
		kitVars[k.h.KitVar][k.instance] = k.file
		codeVars[k.h.CodeVar][k.instance] = k.code
	}
	for v, m := range kitVars {
		in[v] = unit.Value{V: m, Required: true}
	}
	for v, m := range codeVars {
		in[v] = unit.Value{V: m, Secret: true, Required: true}
	}
	return in, nil
}

// target is an install handoff of another unit whose target box is in this one.
type target struct {
	from     model.Ref
	handoff  string
	h        model.Handoff
	instance string
}

// targets is the install handoffs whose kit this unit's boxes take, from every unit of the
// deployment: one that does not open is an error, never a kit left out.
func (r *run) targets(ref model.Ref) ([]target, error) {
	var out []target
	for _, from := range r.dep.Refs() {
		o, err := r.open(from)
		if err != nil {
			return nil, fmt.Errorf("%s: the handoffs %s issues: %w", ref, from, err)
		}
		for name, h := range o.Descriptor.Handoffs {
			if h.Mode != "install" {
				continue
			}
			if t, err := r.targetOf(o, h); err == nil && t == ref {
				out = append(out, target{from: from, handoff: name, h: h, instance: instanceOf(name, h)})
			}
		}
	}
	sort.Slice(out, func(i, j int) bool { return out[i].handoff < out[j].handoff })
	return out, nil
}

// issuer is the handoff taken, another unit's than not, whose kit is to's entry for handoff name (h):
// two units of one product issue it alike, and the first in order gives it. nil: none.
func (r *run) issuer(to, not model.Ref, name string, h model.Handoff) (*target, error) {
	ts, err := r.targets(to)
	if err != nil {
		return nil, err
	}
	refs, err := r.refs(false)
	if err != nil {
		return nil, err
	}
	for _, from := range refs {
		for _, t := range ts {
			if t.from == from && from != not && t.h.KitVar == h.KitVar && t.instance == instanceOf(name, h) && r.dep.IsTaken(from, t.handoff) {
				return &t, nil
			}
		}
	}
	return nil, nil
}

// givable refuses what .env lacks for the products of refs (their release keys and .env keys), before
// the run changes the first of them.
func (r *run) givable(refs ...model.Ref) error {
	for _, ref := range refs {
		o, err := r.open(ref)
		if err != nil {
			return err
		}
		if _, err := r.a.keysOf(o); err != nil {
			return err
		}
		if _, err := r.a.envInputs(o.Descriptor); err != nil {
			return fmt.Errorf("%s: %w", o.Name(), err)
		}
	}
	return nil
}

func instanceOf(name string, h model.Handoff) string {
	if h.Instance != "" {
		return h.Instance
	}
	return name
}

// targetOf is the unit holding a handoff's target box: an applied unit whose boxes hold it, else
// the first unit in order whose product has it.
func (r *run) targetOf(from *Opened, h model.Handoff) (model.Ref, error) {
	refs, err := r.refs(false)
	if err != nil {
		return model.Ref{}, err
	}
	var found []model.Ref
	unread := map[model.Ref]bool{} // applied, its state holding no boxes: its descriptor says them
	for _, ref := range refs {
		if ref.Name != "" {
			continue // a repeated unit's instance takes no kit at create
		}
		inst, _ := r.dep.Get(ref)
		if inst.Applied {
			b, _, err := r.boxes(ref)
			if err != nil {
				unread[ref] = true
			} else if _, ok := b[h.To]; ok {
				found = append(found, ref)
			}
		}
	}
	if len(found) == 1 {
		return found[0], nil
	}
	if len(found) > 1 {
		return model.Ref{}, fmt.Errorf("box %s is in units %v: which takes the kit?", h.To, found)
	}
	for _, ref := range refs {
		inst, _ := r.dep.Get(ref)
		if ref.Name != "" || inst.Applied && !unread[ref] {
			continue
		}
		o, err := r.open(ref)
		if err != nil {
			return model.Ref{}, err
		}
		if _, ok := o.Descriptor.Installers[h.To]; ok {
			return ref, nil
		}
	}
	return model.Ref{}, errNoTarget
}

// errNoTarget is a handoff whose target box no unit of the deployment holds yet: it waits (an
// optional unit added later takes it).
var errNoTarget = errors.New("no unit holds its target box")

// apply applies ref ordinarily (plan, show, ask, apply), gives it its kits, and records it.
func (r *run) apply(ref model.Ref, label string) error { return r.applyReplacing(ref, label, nil) }

// applyReplacing is apply with addresses replaced (-replace=).
func (r *run) applyReplacing(ref model.Ref, label string, replace []string) error {
	o, err := r.open(ref)
	if err != nil {
		return err
	}
	in, err := r.inputs(o)
	if err != nil {
		return err
	}
	if r.unsaved {
		if err := r.put(); err != nil {
			return err
		}
		r.unsaved = false
	}
	before := r.disjoint(ref)
	if r.fromSet != nil {
		disjoint, made := before, r.madeAsTheSet(ref)
		before = func(p *unit.Planned) error {
			if err := made(p); err != nil {
				return err
			}
			return disjoint(p)
		}
	}
	if _, err := o.Change(in, unit.PlanOpts{Expect: o.Expect(), Before: before, Replace: replace}, label); err != nil {
		return err
	}
	o.Instance.Applied = true
	delete(r.state, ref.String())
	delete(r.names, ref.String())
	r.a.recordSources(o)
	given := r.kits[ref.String()]
	delete(r.kits, ref.String())
	for _, k := range given {
		r.dep.MarkTaken(k.from, k.handoff)
		r.dep.SetUnproven(k.from, k.handoff, k.check)
		_ = os.Remove(k.file)
	}
	if err := r.put(); err != nil {
		return err
	}
	for _, k := range given {
		if err := r.kitCheck(k); err != nil {
			return err
		}
	}
	return nil
}

// disjoint refuses a plan of ref whose boxes' names are another unit's (contract rule 10).
func (r *run) disjoint(ref model.Ref) func(*unit.Planned) error {
	return func(p *unit.Planned) error {
		all := map[string]map[string]plan.Box{ref.String(): p.Boxes}
		names := map[string]map[[2]string]string{ref.String(): p.Plan.Names()}
		for _, other := range r.dep.Refs() {
			if other == ref {
				continue
			}
			b, _, err := r.boxes(other)
			if err != nil {
				return err
			}
			if b == nil {
				continue // not applied
			}
			all[other.String()] = b
			n, err := r.resourceNames(other)
			if err != nil {
				return err
			}
			names[other.String()] = n
		}
		return plan.Disjoint(all, names)
	}
}

// recordedOptions gives the run every option the deployment's units were made with (a kit's answer
// may name another unit's): a plain one from its settings, a secret one from its operator file.
// What this run was given stays.
func (r *run) recordedOptions() error {
	for _, ref := range r.dep.Refs() {
		inst, _ := r.dep.Get(ref)
		_, d, err := r.a.productAt(r.ctx, r.dep.Units[ref.Unit].Product, inst)
		if err != nil {
			return err
		}
		for name, o := range d.CreateOptions {
			if _, ok := r.options[name]; ok {
				continue
			}
			if v, ok := inst.Settings[o.Var]; ok && !o.Secret {
				r.options[name] = v
				continue
			}
			if o.Secret && o.OperatorFile != "" {
				if b, err := os.ReadFile(r.a.operatorFile(o, r.dep.Slug)); err == nil {
					r.options[name] = strings.TrimRight(string(b), "\r\n")
				}
			}
		}
	}
	return nil
}

// resourceNames is an applied unit's cloud resource names, from its state (cached for the run).
func (r *run) resourceNames(ref model.Ref) (map[[2]string]string, error) {
	if n, ok := r.names[ref.String()]; ok {
		return n, nil
	}
	o, err := r.open(ref)
	if err != nil {
		return nil, err
	}
	n, err := o.StateNames()
	if err != nil {
		return nil, err
	}
	r.names[ref.String()] = n
	return n, nil
}

// converge applies every unit not applied, in order, and runs the handoffs once their boxes are
// made: an interrupted run, run again, starts from the last unit applied and the last handoff
// taken, issuing again a kit not taken (contract rule 9).
func (r *run) converge() error {
	refs, err := r.refs(false)
	if err != nil {
		return err
	}
	if err := r.recordedOptions(); err != nil {
		return err
	}
	if err := r.recheck(); err != nil {
		return err
	}
	for _, ref := range refs {
		inst, err := r.dep.Get(ref)
		if err != nil {
			return err
		}
		if !inst.Applied {
			// The kits its first install takes, issued first.
			if err := r.handoffs(); err != nil {
				return err
			}
			if err := r.apply(ref, "make it"); err != nil {
				return err
			}
		}
		if r.restoring != nil {
			if err := r.restoring(ref); err != nil {
				return err
			}
		}
		if err := r.handoffs(); err != nil {
			return err
		}
	}
	if len(r.kits) > 0 {
		var left []string
		for u := range r.kits {
			left = append(left, u)
		}
		sort.Strings(left)
		return fmt.Errorf("kits issued for %s, never applied", strings.Join(left, ", "))
	}
	return nil
}

// handoffs runs every handoff ready: its from box made, its kit not taken. An install kit for an
// applied unit is given by applying it again; one for a unit not applied yet waits for its first
// apply; a take is given to the running target.
func (r *run) handoffs() error {
	// Each handoff gives its kit once a run: more rounds than handoffs is a loop.
	rounds := 0
	for progress := true; progress; rounds++ {
		if rounds > 2*len(r.dep.Refs())*8+2 {
			return fmt.Errorf("the handoffs go round without end (a kit taken never recorded?)")
		}
		progress = false
		refs, err := r.refs(false)
		if err != nil {
			return err
		}
		for _, from := range refs {
			inst, _ := r.dep.Get(from)
			if !inst.Applied {
				continue
			}
			o, err := r.open(from)
			if err != nil {
				return err
			}
			boxes, _, err := r.boxes(from)
			if err != nil {
				return err
			}
			names := make([]string, 0, len(o.Descriptor.Handoffs))
			for n := range o.Descriptor.Handoffs {
				names = append(names, n)
			}
			sort.Strings(names)
			for _, name := range names {
				h := o.Descriptor.Handoffs[name]
				if r.dep.IsTaken(from, name) || r.pending(from, name) {
					continue
				}
				fb, ok := boxes[h.From]
				if !ok || !fb.Made {
					continue
				}
				done, err := r.handoff(o, from, name, h, fb)
				if err != nil {
					return fmt.Errorf("%s: handoff %s: %w", o.Name(), name, err)
				}
				progress = progress || done
			}
		}
	}
	return nil
}

func (r *run) pending(from model.Ref, name string) bool {
	for _, ks := range r.kits {
		for _, k := range ks {
			if k.from == from && k.handoff == name {
				return true
			}
		}
	}
	return false
}

// handoff runs one handoff whose from box is made: whether it gave a kit (or found it given).
func (r *run) handoff(o *Opened, from model.Ref, name string, h model.Handoff, fb plan.Box) (bool, error) {
	to, err := r.targetOf(o, h)
	if errors.Is(err, errNoTarget) {
		return false, nil
	}
	if err != nil {
		return false, err
	}
	toInst, _ := r.dep.Get(to)
	var tb plan.Box
	if toInst.Applied {
		b, _, err := r.boxes(to)
		if err != nil {
			return false, err
		}
		tb = b[h.To]
	}
	switch h.Mode {
	case "install":
		if tb.Made {
			if first, err := r.issuer(to, from, name, h); err != nil || first != nil {
				return false, err // the kit it took is another's
			}
			// Made already: its first install took the kit (a run cut off before it was recorded).
			r.dep.MarkTaken(from, name)
			return true, r.put()
		}
		// One kit for one entry of its variable: two units of one product issue it alike, and the
		// first in order gives it.
		for _, k := range r.kits[to.String()] {
			if k.h.KitVar == h.KitVar && k.instance == instanceOf(name, h) {
				return false, nil
			}
		}
	case "take":
		if !tb.Made {
			return false, nil // it takes the kit once it runs
		}
	}
	k, err := r.issue(from, name, h, fb)
	if err != nil {
		return false, err
	}
	if h.Mode == "install" {
		if err := r.kitFile(k); err != nil {
			return false, err
		}
		r.kits[to.String()] = append(r.kits[to.String()], k)
		if !toInst.Applied {
			ui.Say("%s: kit %s issued, taken by %s's first apply", o.Name(), name, to)
			return true, nil
		}
		ui.Say("%s: kit %s issued, taken by %s's next apply", o.Name(), name, to)
		return true, r.apply(to, "its kit "+name+" taken")
	}
	// take: the target runs; its unit refreshed, its ctl_path is this machine's.
	t, err := r.open(to)
	if err != nil {
		return false, err
	}
	in, err := r.inputs(t)
	if err != nil {
		return false, err
	}
	if err := t.Refresh(in); err != nil {
		return false, err
	}
	delete(r.state, to.String())
	b, _, err := r.boxes(to)
	if err != nil {
		return false, err
	}
	tb = b[h.To]
	if tb.CtlPath == "" {
		return false, fmt.Errorf("box %s has no ctl_path after a refresh: its unit's root records none (contract rule 4)", h.To)
	}
	ui.Say("%s: kit %s given to %s, running", o.Name(), name, h.To)
	if err := r.a.Taker.Take(r.ctx, tb.CtlPath, r.a.target(tb), k.kit, k.code); err != nil {
		return false, err
	}
	r.dep.MarkTaken(from, name)
	r.dep.SetUnproven(from, name, k.check)
	if err := r.put(); err != nil {
		return false, err
	}
	return true, r.kitCheck(k)
}

// target is a box as SSH reaches it.
func (a *App) target(b plan.Box) remote.Target {
	return remote.Target{Address: b.Address, User: b.User, KeyFile: a.SSHKey(), HostKey: b.HostKeyLine}
}

// describe is what stowage-deploy reads of describe --json.
type describe struct {
	Format    int    `json:"format"`
	ShortName string `json:"short_name"`
	Handoffs  []struct {
		Name     string `json:"name"`
		For      string `json:"for"`
		Instance string `json:"instance"`
		Ask      []struct {
			Key    string `json:"key"`
			Secret bool   `json:"secret"`
		} `json:"ask"`
		Check bool `json:"check"`
	} `json:"handoffs"`
}

// describeOf is a box's release's describe --json.
func (r *run) describeOf(b plan.Box) (*describe, error) {
	if d, ok := r.describes[b.Address]; ok {
		return d, nil
	}
	res, err := r.a.Remote.Run(r.ctx, r.a.target(b), "sudo "+b.ShortName+"-stow describe --json", nil)
	if err != nil {
		return nil, err
	}
	if res.Code != 0 {
		return nil, fmt.Errorf("%s-stow describe --json exited %d: %s", b.ShortName, res.Code, strings.TrimSpace(res.Stderr))
	}
	var d describe
	if err := json.Unmarshal(res.Stdout, &d); err != nil {
		return nil, fmt.Errorf("describe --json: %w", err)
	}
	if !stowagecli.ReadsFormat(d.Format) {
		return nil, fmt.Errorf("describe --json: format %d, this stowage-deploy reads %s", d.Format, stowagecli.FormatsText())
	}
	r.describes[b.Address] = &d
	return &d, nil
}

// issue has the from box issue the handoff's kit: the request built from describe --json's
// questions and the descriptor's answers, given on standard input; the kit and its code held in
// memory.
func (r *run) issue(from model.Ref, name string, h model.Handoff, fb plan.Box) (*issued, error) {
	d, err := r.describeOf(fb)
	if err != nil {
		return nil, err
	}
	i := -1
	for j := range d.Handoffs {
		if d.Handoffs[j].Name == name {
			i = j
		}
	}
	if i < 0 {
		return nil, fmt.Errorf("the release of box %s declares no handoff %s", h.From, name)
	}
	dh := d.Handoffs[i]
	answers := map[string]string{}
	for _, q := range dh.Ask {
		a, ok := h.Answers[q.Key]
		if !ok {
			return nil, fmt.Errorf("its release asks %s, which the descriptor's answers do not give", q.Key)
		}
		switch {
		case a.Value != nil:
			if q.Secret {
				return nil, fmt.Errorf("%s is secret: its answer comes from an option or an operator file, never value", q.Key)
			}
			answers[q.Key] = *a.Value
		case a.Option != "":
			v, ok := r.options[a.Option]
			if !ok {
				return nil, fmt.Errorf("%s: its answer, --%s, is not given", q.Key, a.Option)
			}
			answers[q.Key] = text(v)
		default:
			v, err := r.output(a.Output)
			if err != nil {
				return nil, fmt.Errorf("%s: %w", q.Key, err)
			}
			answers[q.Key] = text(v)
		}
	}
	req := map[string]any{"answers": answers}
	if h.Instance != "" {
		req["instance"] = h.Instance
	} else if dh.Instance != "" {
		return nil, fmt.Errorf("its release asks the instance (%s): the descriptor's instance gives it", dh.Instance)
	}
	body, _ := json.Marshal(req)
	ui.Say("%s: issuing kit %s on box %s", from, name, h.From)
	res, err := r.a.Remote.Run(r.ctx, r.a.target(fb), "sudo "+fb.ShortName+"-stow kit create "+name+" --json", body)
	if err != nil {
		return nil, err
	}
	if res.Code != 0 {
		return nil, fmt.Errorf("kit create exited %d: %s", res.Code, strings.TrimSpace(res.Stderr))
	}
	var out kitAnswer
	if err := json.Unmarshal(res.Stdout, &out); err != nil || out.Kit == "" || out.Code == "" {
		return nil, fmt.Errorf("kit create --json gave no kit and code: what it issued is lost (it is issued again on the next run)")
	}
	return &issued{from: from, handoff: name, h: h, instance: instanceOf(name, h), kit: []byte(out.Kit), code: out.Code, check: dh.Check, fromBox: fb}, nil
}

// kitAnswer is what stowage-deploy reads of `kit create --json`.
type kitAnswer struct {
	Kit  string `json:"kit"`
	Code string `json:"code"`
}

// kitFile writes the kit to a 0600 file in the run's 0700 directory.
func (r *run) kitFile(k *issued) error {
	if r.tmp == "" {
		d, err := os.MkdirTemp(r.a.TempDir, "stowage-deploy-kits-*")
		if err != nil {
			return err
		}
		if err := os.Chmod(d, 0o700); err != nil {
			return err
		}
		r.tmp = d
	}
	k.file = filepath.Join(r.tmp, k.handoff+"-"+k.instance+".kit")
	return os.WriteFile(k.file, k.kit, 0o600)
}

// kitCheck runs kit check on the issuing box when its release says the handoff can be checked:
// 0 proven, 1 not proven (the run stops), 2 or no answer unknown (said; the run goes on).
func (r *run) kitCheck(k *issued) error {
	if !k.check {
		return nil
	}
	res, err := r.a.Remote.Run(r.ctx, r.a.target(k.fromBox), "sudo "+k.fromBox.ShortName+"-stow kit check "+k.handoff+" "+k.instance, nil)
	unproven := false
	switch v := kitVerdict(res, err, k.handoff, k.instance); v {
	case "proven":
		ui.Ok("%s: kit %s %s: proven", k.from, k.handoff, k.instance)
	case "not proven":
		unproven = true
	default:
		ui.Warn("%s: kit %s %s: unknown (%s)", k.from, k.handoff, k.instance, v)
	}
	r.dep.SetUnproven(k.from, k.handoff, unproven)
	if err := r.put(); err != nil {
		return err
	}
	if unproven {
		return fmt.Errorf("%s: kit %s %s: %w (kit check on box %s): run the same command again to check it again", k.from, k.handoff, k.instance, ErrNotProven, k.h.From)
	}
	return nil
}

// kitVerdict reads `kit check`'s answer over SSH as Stowage's machine interface says it: its exit 0
// and 1 are proven and not proven only with the verdict line it prints for handoff and instance
// (sudo and ssh failing exit 1 or 255 too: no answer, never not proven). Any other answer is
// unknown, said with why.
func kitVerdict(res remote.Result, err error, handoff, instance string) string {
	said := func(verdict string) bool {
		for _, l := range strings.Split(string(res.Stdout), "\n") {
			if l == handoff+" "+instance+": "+verdict || (verdict == "not proven" && strings.HasPrefix(l, handoff+" "+instance+": not proven (")) {
				return true
			}
		}
		return false
	}
	switch {
	case err != nil:
		return err.Error()
	case res.Code == 0 && said("proven"):
		return "proven"
	case res.Code == 1 && said("not proven"):
		return "not proven"
	case res.Code == 0 || res.Code == 1:
		return fmt.Sprintf("kit check exited %d without its verdict: %s", res.Code, strings.TrimSpace(res.Stderr))
	}
	return fmt.Sprintf("kit check exited %d", res.Code)
}

// recheck checks again the handoffs taken and not proven (a run cut off before its check, or a
// check that said not proven): a run taken up proves them before it says it is done.
func (r *run) recheck() error {
	for _, key := range append([]string(nil), r.dep.Unproven...) {
		refStr, name, _ := strings.Cut(key, ":")
		var from model.Ref
		found := false
		for _, ref := range r.dep.Refs() {
			if ref.String() == refStr {
				from, found = ref, true
			}
		}
		if !found {
			r.dep.SetUnproven(model.Ref{Unit: refStr}, name, false)
			continue
		}
		o, err := r.open(from)
		if err != nil {
			return err
		}
		h, ok := o.Descriptor.Handoffs[name]
		if !ok {
			r.dep.SetUnproven(from, name, false)
			continue
		}
		boxes, _, err := r.boxes(from)
		if err != nil {
			return err
		}
		fb := boxes[h.From]
		d, err := r.describeOf(fb)
		if err != nil {
			return err
		}
		check := false
		for _, dh := range d.Handoffs {
			if dh.Name == name {
				check = dh.Check
			}
		}
		if err := r.kitCheck(&issued{from: from, handoff: name, h: h, instance: instanceOf(name, h), check: check, fromBox: fb}); err != nil {
			return err
		}
		if !check {
			r.dep.SetUnproven(from, name, false)
		}
	}
	return r.put()
}

// output is a box's output, boxes.<box>.<field>, from the applied units' states.
func (r *run) output(path string) (any, error) {
	parts := strings.Split(path, ".")
	refs, err := r.refs(false)
	if err != nil {
		return nil, err
	}
	for _, ref := range refs {
		_, raw, err := r.boxes(ref)
		if err != nil || raw == nil {
			continue
		}
		if bx, ok := raw["boxes"].(map[string]any); ok {
			if _, ok := bx[parts[1]]; ok {
				return model.Lookup(raw, path)
			}
		}
	}
	return nil, fmt.Errorf("no applied unit has box %s", parts[1])
}

func text(v any) string {
	if s, ok := v.(string); ok {
		return s
	}
	b, _ := json.Marshal(v)
	return string(b)
}
