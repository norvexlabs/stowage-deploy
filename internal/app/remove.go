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
// each state, in the reverse order, its boxes' protection lifted by an ordinary apply of the whole
// unit (deletion_protection = false, never -target), then destroyed; its state deleted, then its
// record. The secrets exports and backups are kept.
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
			for other := range dep.Units {
				for _, n := range stack.Needs(other) {
					if n == unitName && other != unitName {
						return fmt.Errorf("%s: %s is wired to %s (or after it): remove %s first", slug, other, unitName, other)
					}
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
	var files []string
	if unitName == "" {
		if files, err = r.operatorFiles(); err != nil {
			return err
		}
	}
	// A unit's inputs name the kits other units issued it (a taken kit keeps its box made), read
	// from the record while the issuer is in it: so the remove is recorded as under way first, with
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

// liftOne lifts one state's protection by an ordinary apply, and returns the inputs it gave, which
// its destroy gives too (nil when the state holds nothing), and whether the lift ran (a root that
// declares deletion_protection).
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
	if _, err := o.Change(in, unit.PlanOpts{Expect: o.Expect()}, "its protection lifted"); err != nil {
		return nil, false, err
	}
	return in, true, nil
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
	key := r.a.Layout.State(r.dep.Slug, ref.String())
	for _, k := range []string{key, key + ".tflock", key + ".backup"} {
		if err := r.a.Store.Delete(r.ctx, k); err != nil && !errors.Is(err, store.ErrNotFound) {
			return err
		}
	}
	if msg, err := r.a.P.Cleanup(r.ctx, r.resourceName(ref)); err != nil {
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

// lifted is a unit's inputs with its protection lifted. A producer gone already (a create
// stopped half-way) leaves its wired variables out.
func (r *run) lifted(o *Opened) (unit.Inputs, error) {
	in, err := r.inputs(o)
	if err != nil && strings.Contains(err.Error(), "not applied yet") {
		in, err = r.a.Inputs(o, nil)
	}
	if err != nil {
		return nil, err
	}
	in["deletion_protection"] = unit.Value{V: false}
	return in, nil
}
