package app

import (
	"context"
	"errors"
	"fmt"
	"maps"
	"os"
	"path/filepath"
	"slices"
	"strings"

	"github.com/norvexlabs/stowage-deploy/internal/model"
	"github.com/norvexlabs/stowage-deploy/internal/plan"
	"github.com/norvexlabs/stowage-deploy/internal/store"
	"github.com/norvexlabs/stowage-deploy/internal/ui"
	"github.com/norvexlabs/stowage-deploy/internal/unit"
)

// Remove removes a deployment (unitName ""), one of its units, or an instance of a repeated unit:
// each state, in the reverse order, its boxes' protection lifted (deletion_protection = false,
// protection changes alone: liftOne), then destroyed; its state deleted, then its record. The
// secrets exports and backups are kept.
func (a *App) Remove(ctx context.Context, slug, unitName, instance string) error {
	release, err := a.lock(ctx, slug, "remove")
	if err != nil {
		return err
	}
	defer release()
	dep, err := a.Deployment(ctx, slug)
	if err != nil {
		return err
	}
	stack, err := a.Stack(dep.Stack)
	if err != nil {
		return err
	}
	r := a.newRun(ctx, dep, stack)
	defer r.close()
	r.removing = true
	r.sealing()
	all, err := r.refs(true)
	if err != nil {
		return err
	}
	var gone []model.Ref
	switch {
	case unitName == "":
		gone = all
	default:
		u, ok := dep.Units[unitName]
		if !ok {
			return fmt.Errorf("%s has no unit %s", slug, unitName)
		}
		su := stack.Units[unitName]
		if !su.Optional && !su.Repeated {
			return fmt.Errorf("%s: unit %s is made by create: remove the deployment (remove %s)", slug, unitName, slug)
		}
		if (u.Instances != nil) != (instance != "") {
			return fmt.Errorf("%s: unit %s: an instance's name goes with a repeated unit alone", slug, unitName)
		}
		if instance != "" {
			if _, ok := u.Instances[instance]; !ok {
				return fmt.Errorf("%s: unit %s has no instance %s", slug, unitName, instance)
			}
			gone = []model.Ref{{Unit: unitName, Name: instance}}
		} else {
			gone = []model.Ref{{Unit: unitName}}
			// A unit that needs it and is there (a repeated unit with an instance left) is removed
			// first; a repeated unit whose instances are all removed holds nothing that needs it.
			for _, other := range sortedNames(dep.Units) {
				o := dep.Units[other]
				if other == unitName || (o.Instance == nil && len(o.Instances) == 0) {
					continue
				}
				for _, n := range stack.Needs(other) {
					if n != unitName {
						continue
					}
					first := "remove " + slug + " " + other
					if o.Instance == nil {
						var each []string
						for _, name := range sortedNames(o.Instances) {
							each = append(each, "remove "+slug+" "+other+" "+name)
						}
						first = strings.Join(each, ", then ")
					}
					return fmt.Errorf("%s: %s is wired to %s (or after it): %s first", slug, other, unitName, first)
				}
			}
		}
	}
	if unitName != "" && dep.Restore != nil {
		_, err := settled(dep)
		return fmt.Errorf("%w (a unit or an instance is removed once it is done; remove %s removes the whole deployment)", err, slug)
	}
	if p := dep.Removing; p != nil && unitName != "" && (p.Unit != unitName || p.Name != instance) {
		return fmt.Errorf("%s: a remove is under way: %s takes it up", slug, p.Command(slug))
	}
	if unitName != "" {
		if err := r.keptByKit(gone[0]); err != nil {
			return err
		}
	}
	// Its own clouds' keys alone: the units that stay are read from their states.
	if err := r.on(gone...); err != nil {
		return err
	}
	var files []string
	if unitName == "" {
		if files, err = r.operatorFiles(); err != nil {
			return err
		}
	}
	// A unit's inputs name the kits other units issued it (a taken kit keeps its box made), read
	// from the record while the issuer is in it: so, every unit's destroy planned and checked first
	// (checkDestroy, nothing applied), the remove is recorded as under way, with
	// the handoffs it forgets found while every state is whole; then every unit's protection is
	// lifted before any is destroyed; the record drops the units and their handoffs only once every
	// one is destroyed. A remove stopped while destroying found every protection lifted already: its
	// next run lifts and destroys what is left (a unit destroyed already holds nothing, and is
	// skipped).
	forget := map[string]bool{}
	if dep.Removing != nil {
		for _, k := range dep.Removing.Forget {
			forget[k] = true
		}
	}
	for _, ref := range gone {
		hs, err := r.targeting(ref)
		if err != nil {
			return err
		}
		for _, h := range hs {
			forget[h[0]+":"+h[1]] = true
		}
	}
	// Every unit's destroy is planned unrefreshed (what it checks reads the configuration and the
	// state alone) and checked (plan.Undeclared) before anything is recorded or lifted.
	for _, ref := range gone {
		if err := r.checkDestroy(ref); err != nil {
			if dep.Removing != nil {
				return fmt.Errorf("%w (a remove is under way: what it lifted or destroyed already stays so)", err)
			}
			return err
		}
	}
	before := dep.Removing
	dep.Removing = &model.Removing{Unit: unitName, Name: instance, Forget: slices.Sorted(maps.Keys(forget))}
	if err := r.put(); err != nil {
		return err
	}
	lifted := map[string]unit.Inputs{}
	var done []string
	for _, ref := range gone {
		in, ran, err := r.liftOne(ref)
		if err != nil {
			if len(done) > 0 {
				return fmt.Errorf("%w (%s: protection lifted already; remove it again once that is fixed)", err, strings.Join(done, ", "))
			}
			if before == nil {
				// Nothing destroyed: no remove under way (the next ordinary apply protects again what this
				// failed lift may have lifted).
				dep.Removing = nil
				if perr := r.put(); perr != nil {
					return errors.Join(err, perr)
				}
			}
			return fmt.Errorf("%w (remove it again once that is fixed)", err)
		}
		lifted[ref.String()] = in
		if ran {
			done = append(done, ref.String())
		}
	}
	for _, ref := range gone {
		if err := r.removeOne(ref, lifted[ref.String()]); err != nil {
			if und := (*plan.Undeclared)(nil); errors.As(err, &und) {
				return err // its way out ends with the run again
			}
			return fmt.Errorf("%w (remove it again once that is fixed)", err)
		}
	}
	if err := r.forgetAll(gone); err != nil {
		return err
	}
	if unitName == "" {
		if err := a.Store.Delete(ctx, a.Layout.Deployment(slug)); err != nil {
			return err
		}
		_ = os.RemoveAll(filepath.Join(a.Cache, "tofu", slug))
		// Its options' operator files go with it, so a deployment made again under its slug never
		// takes them for its own; the archive is sealed again without them.
		for _, f := range files {
			if err := os.Remove(f); err != nil && !errors.Is(err, os.ErrNotExist) {
				return err
			}
		}
		if len(files) > 0 {
			a.sealAfter(ctx)
		}
		ui.Ok("%s: removed (its backup sets kept)", slug)
		return nil
	}
	ui.Ok("%s: %s removed", slug, gone[0])
	return nil
}

// operatorFiles is the deployment's options' operator files there are.
func (r *run) operatorFiles() ([]string, error) {
	seen := map[string]bool{}
	var out []string
	for _, ref := range r.dep.Refs() {
		inst, _ := r.dep.Get(ref)
		_, d, err := r.a.productAt(r.ctx, r.dep.Units[ref.Unit].Product, inst)
		if err != nil {
			return nil, err
		}
		for _, o := range d.CreateOptions {
			if o.OperatorFile == "" {
				continue
			}
			f := r.a.operatorFile(o, r.dep.Slug)
			if _, err := os.Stat(f); err == nil && !seen[f] {
				seen[f] = true
				out = append(out, f)
			}
		}
	}
	return out, nil
}

// bareUnit is the unit that names its cloud resources by the bare slug (contract rule 10): the
// first, in the stack's order, of the units create makes (neither optional nor repeated).
func (r *run) bareUnit() string {
	order, err := r.stack.Order(nil)
	if err != nil {
		return ""
	}
	for _, u := range order {
		if su := r.stack.Units[u]; !su.Optional && !su.Repeated {
			return u
		}
	}
	return ""
}

// resourceName is the name a unit's cloud resources start with (contract rule 10): the bare slug
// for the bare-slug unit, <slug>-<unit> for another, <slug>-<unit_name> for a repeated instance.
func (r *run) resourceName(ref model.Ref) string {
	switch {
	case ref.Name != "":
		return r.dep.Slug + "-" + ref.Name
	case ref.Unit == r.bareUnit():
		return r.dep.Slug
	}
	return r.dep.Slug + "-" + ref.Unit
}

// targeting is the handoffs recorded (taken, or not proven) that ref issued or whose target box it
// holds: removed with it, so a unit made again takes its kits again. A unit that does not open is
// an error, never a handoff left recorded.
func (r *run) targeting(ref model.Ref) ([][2]string, error) {
	var out [][2]string
	seen := map[string]bool{}
	for _, key := range append(append([]string{}, r.dep.Taken...), r.dep.Unproven...) {
		if seen[key] {
			continue
		}
		seen[key] = true
		refStr, name, _ := strings.Cut(key, ":")
		if refStr == ref.String() {
			out = append(out, [2]string{refStr, name})
			continue
		}
		for _, from := range r.dep.Refs() {
			if from.String() != refStr {
				continue
			}
			o, err := r.open(from)
			if err != nil {
				return nil, fmt.Errorf("%s: the handoffs %s issued: %w", ref, from, err)
			}
			h, ok := o.Descriptor.Handoffs[name]
			if !ok {
				continue
			}
			if to, err := r.targetOf(o, h); err == nil && to == ref {
				out = append(out, [2]string{refStr, name})
			}
		}
	}
	return out, nil
}

// keptByKit refuses to remove ref alone while a unit that stays took a kit ref issued: that unit's
// inputs name the kit only while its issuer is recorded, and without it the unit's next apply would
// plan the box the kit installed destroyed.
func (r *run) keptByKit(ref model.Ref) error {
	for _, key := range r.dep.Taken {
		from, name, _ := strings.Cut(key, ":")
		if from != ref.String() {
			continue
		}
		o, err := r.open(ref)
		if err != nil {
			return err
		}
		h, ok := o.Descriptor.Handoffs[name]
		if !ok || h.Mode != "install" {
			continue
		}
		to, err := r.targetOf(o, h)
		if errors.Is(err, errNoTarget) {
			continue
		}
		if err != nil {
			return fmt.Errorf("%s: the unit that took the kit %s issued (%s): %w", r.dep.Slug, ref, name, err)
		}
		if other, err := r.issuer(to, ref, name, h); err != nil {
			return err
		} else if other != nil {
			// That unit's kit keeps the box. A stowage-deploy before 0.11.0 recorded both, whichever gave it.
			warnf("%s: %s took the kit (%s) of %s or of %s, the record does not say which: from %s, it loses what it was joined to", r.dep.Slug, to, name, other.from, ref, ref)
			continue
		}
		if to != ref {
			fix := fmt.Sprintf("remove the whole deployment (remove %s)", r.dep.Slug)
			if su := r.stack.Units[to.Unit]; su.Optional || su.Repeated {
				fix = fmt.Sprintf("remove %s first, or %s", to, fix)
			}
			return fmt.Errorf("%s: %s took the kit %s issued (%s), which keeps its box %s made: %s", r.dep.Slug, to, ref, name, h.To, fix)
		}
	}
	return nil
}

// errReplan stops a lift whose plan does more than turn protections off: it is planned again with
// -target of what it lifts.
var errReplan = errors.New("planned again")

// errNoLift stops a lift whose plan does more than turn protections off and lifts none: nothing is
// applied.
var errNoLift = errors.New("no protection to lift")

// liftOne lifts one state's protection for its destroy, and returns the inputs it gave, which its destroy gives too
// (nil when the state holds nothing), and whether a lift was applied (a root that declares
// deletion_protection, a plan that lifts one). The lift applies protection changes alone: a plan
// that does nothing else (plan.Beyond) is applied whole; otherwise only the resources it updates in
// place turning their protection off are applied (-target), with the in-place updates that plan
// holds, none at all when there are none, and what it would make, replace or destroy besides is
// left to the destroy (a resource absent, a box whose install failed, is nothing to destroy). It
// is refused, before anything of the unit is applied, naming the command that clears it, when the
// plan destroys or replaces an object the state holds protected (its destroy would refuse:
// untainted, a tainted one is lifted in place; a deposed one, which no apply lifts, or another,
// taken out of the state with its address, is forgotten), or when the targeted plan creates,
// replaces, destroys or forgets anything (applied alone first with -target, it is done; else the
// targets the state records as needing it, taken out of the state, are forgotten).
func (r *run) liftOne(ref model.Ref) (unit.Inputs, bool, error) {
	o, err := r.open(ref)
	if err != nil {
		return nil, false, err
	}
	addrs, err := o.StateList()
	if err != nil || len(addrs) == 0 {
		return nil, false, err
	}
	in, err := r.lifted(o)
	if err != nil {
		return nil, false, err
	}
	if !o.Declares("deletion_protection") {
		return in, false, nil
	}
	tf := o.TfPrefix()
	forget := func(addrs []string, deposed bool) string { return forgetHint(tf, addrs, deposed) }
	var targets []string
	opts := unit.PlanOpts{Kind: plan.Lift, Expect: o.Expect()}
	opts.Before = func(p *unit.Planned) error {
		if opts.Target != nil {
			// The targeted lift: its in-place updates (a target's or what -target pulls in, such as an
			// input changed since the unit's last apply) are applied with it, shown in its plan.
			makes := p.Plan.Makes()
			if len(makes) == 0 {
				return nil
			}
			var what []string
			for _, e := range makes {
				what = append(what, e.What)
			}
			return fmt.Errorf("%s: %s", o.Name(), targetedHint(tf, what, makes, opts.Target, p.Plan.Needing(opts.Target, makes)))
		}
		if len(p.Plan.Beyond()) == 0 {
			return nil
		}
		if held := p.Plan.Protected(); len(held) > 0 {
			// An address with an object the lift cannot reach (a deposed one, or one destroyed or
			// replaced otherwise) is forgotten whole by state rm: untainting its current object first
			// would change nothing.
			var did, tainted, other []string
			deposed := false
			for _, h := range held {
				did = append(did, h.What)
				if !h.Tainted && !slices.Contains(other, h.Address) {
					other = append(other, h.Address)
				}
				deposed = deposed || h.Deposed != ""
			}
			for _, h := range held {
				if h.Tainted && !slices.Contains(other, h.Address) {
					tainted = append(tainted, tf+" untaint "+shellQuote(h.Address))
				}
			}
			var fix []string
			if len(tainted) > 0 {
				fix = append(fix, fmt.Sprintf("untaint what its state holds tainted first (%s): the lift then updates %s in place", strings.Join(tainted, "; "), plural(len(tainted), "it", "them")))
			}
			if len(other) > 0 {
				fix = append(fix, forget(other, deposed))
			}
			return fmt.Errorf("%s: its lift would %s, which its state holds protected: %s",
				o.Name(), strings.Join(did, ", "), strings.Join(fix, "; "))
		}
		if targets = p.Plan.Lifts(); len(targets) == 0 {
			return errNoLift
		}
		return errReplan
	}
	for {
		_, err := o.Change(in, opts, "its protection lifted")
		switch {
		case errors.Is(err, errReplan):
			opts.Target = targets
			continue
		case errors.Is(err, errNoLift):
			ui.Ok("%s: no protection to lift", o.Name())
			return in, false, nil
		case err != nil:
			return nil, false, err
		}
		return in, true, nil
	}
}

// checkDestroy plans one state's destroy, unrefreshed, with the inputs its destroy gives, applying
// nothing, and returns its plan.Undeclared (named and explained by unit.Plan): refused before any
// unit of the remove is lifted or destroyed. Any other failure of that plan is warned, the unit
// not checked first, and left to its destroy's own plan, in its turn (which checks it then). A
// state that holds nothing is skipped, said when the unit was applied.
func (r *run) checkDestroy(ref model.Ref) error {
	o, err := r.open(ref)
	if err != nil {
		return err
	}
	addrs, err := o.StateList()
	if err != nil || len(addrs) == 0 {
		if err == nil && o.Instance.Applied {
			warnf("%s: its state holds nothing: nothing of it is destroyed here; what still runs of it is deleted on its cloud by hand", o.Name())
		}
		return err
	}
	in, err := r.lifted(o)
	if err != nil {
		return err
	}
	p, err := o.Plan(in, unit.PlanOpts{Kind: plan.Destroy, NoRefresh: true})
	if und := (*plan.Undeclared)(nil); errors.As(err, &und) {
		return err
	}
	if err != nil {
		ui.Warn("%s: its destroy could not be checked before the lifts (%v): it is checked at its own destroy, after the units before it", o.Name(), err)
		return nil
	}
	p.Discard()
	return nil
}

// forgetHint is the state rm way out for addrs (tf is the unit's `stowage-deploy tf …` prefix): it
// forgets each address's objects, its deposed ones with it.
func forgetHint(tf string, addrs []string, deposed bool) string {
	quoted := make([]string, len(addrs))
	for i, a := range addrs {
		quoted[i] = shellQuote(a)
	}
	it := plural(len(addrs), "it", "them")
	with := ""
	if deposed {
		with = " (the deposed objects with the current ones)"
	}
	return fmt.Sprintf("take %s out of the state first (%s state rm %s): OpenTofu then forgets %s%s, and the remove destroys nothing of %s, so delete by hand what %s made",
		it, tf, strings.Join(quoted, " "), it, with, it, strings.Join(addrs, ", "))
}

// targetedHint is the refusal of a targeted lift whose plan also does what (makes: what it
// creates, replaces, destroys or forgets), need the targets the state records as needing it.
// Applying those changes alone first (tf … apply -target, given what a run gives, which a remove
// under way does not refuse) leaves the lift nothing more to do; never a target's own change (tf
// gives it deletion_protection = true, which refuses its replacement or destroy), each address
// once. Else, or when that cannot be done, the targets needing it are forgotten.
func targetedHint(tf string, what []string, makes []plan.Extra, targets, need []string) string {
	var apply []string
	for _, e := range makes {
		if !slices.Contains(apply, e.Address) && !slices.Contains(targets, e.Address) {
			apply = append(apply, e.Address)
		}
	}
	first := ""
	if len(apply) > 0 {
		quoted := make([]string, len(apply))
		for i, a := range apply {
			quoted[i] = "-target=" + shellQuote(a)
		}
		first = fmt.Sprintf("apply %s first (%s apply %s)", plural(len(apply), "it", "them"), tf, strings.Join(quoted, " "))
	}
	// need holds every target among makes (Needing), so with none needed there is one to apply.
	switch {
	case len(need) == 0:
		return fmt.Sprintf("lifting its protection alone would also %s, which no resource its state holds records as needed (its cause is not in the state): %s",
			strings.Join(what, ", "), first)
	case first == "":
		return fmt.Sprintf("lifting the protection of %s alone would also %s: %s", strings.Join(need, ", "), strings.Join(what, ", "), forgetHint(tf, need, false))
	}
	return fmt.Sprintf("lifting the protection of %s alone would also %s: %s; or, when that cannot be done, %s",
		strings.Join(need, ", "), strings.Join(what, ", "), first, forgetHint(tf, need, false))
}

// plural is one when n is 1, else many.
func plural(n int, one, many string) string {
	if n == 1 {
		return one
	}
	return many
}

// removeOne removes one state, its protection lifted by liftOne (which gave in): destroyed, its
// objects deleted. Its record stays until forgetAll.
func (r *run) removeOne(ref model.Ref, in unit.Inputs) error {
	o, err := r.open(ref)
	if err != nil {
		return err
	}
	if in != nil {
		if _, err := o.Change(in, unit.PlanOpts{Kind: plan.Destroy}, "destroyed"); err != nil {
			return err
		}
	}
	// Recorded before its state goes: a unit applied has one (stateKept), so a remove stopped here is
	// taken up.
	if o.Instance.Applied {
		o.Instance.Applied = false
		if err := r.put(); err != nil {
			return err
		}
	}
	key := r.a.Layout.State(r.dep.Slug, ref.String())
	for _, k := range []string{key, key + ".tflock", key + ".backup"} {
		if err := r.a.Store.Delete(r.ctx, k); err != nil && !errors.Is(err, store.ErrNotFound) {
			return err
		}
	}
	c, err := r.a.cloud(o.Instance.Cloud)
	if err != nil {
		return err
	}
	if msg, err := c.Cleanup(r.ctx, r.resourceName(ref)); err != nil {
		ui.Warn("%s: leftovers not cleaned: %v", o.Name(), err)
	} else if msg != "" {
		ui.Ok("%s: %s", o.Name(), msg)
	}
	return nil
}

// forgetAll drops the removed units from the record, with the handoffs the remove under way
// forgets, once every one is destroyed; the remove is no longer under way.
func (r *run) forgetAll(gone []model.Ref) error {
	for _, k := range r.dep.Removing.Forget {
		r.dep.ForgetKey(k)
	}
	r.dep.Removing = nil
	for _, ref := range gone {
		if ref.Name != "" {
			delete(r.dep.Units[ref.Unit].Instances, ref.Name)
		} else {
			delete(r.dep.Units, ref.Unit)
		}
		delete(r.opened, ref.String())
		delete(r.state, ref.String())
	}
	if len(r.dep.Units) > 0 {
		return r.put()
	}
	return nil
}

// lifted is a unit's inputs with its protection lifted. A producer not applied (a create stopped
// half-way) or whose state holds nothing leaves its wired variables out, and nothing else.
func (r *run) lifted(o *Opened) (unit.Inputs, error) {
	in, err := r.inputs(o)
	if err != nil {
		return nil, err
	}
	in["deletion_protection"] = unit.Value{V: false}
	return in, nil
}
