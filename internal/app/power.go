package app

import (
	"context"
	"errors"
	"fmt"
	"sort"
	"strings"
	"time"

	"github.com/norvexlabs/stowage-deploy/internal/model"
	"github.com/norvexlabs/stowage-deploy/internal/plan"
	"github.com/norvexlabs/stowage-deploy/internal/ui"
	"github.com/norvexlabs/stowage-deploy/internal/unit"
)

// Power powers a deployment on or off, unit by unit: in order for on, in the reverse order for
// off. Each unit's change is planned unrefreshed (a stopped box answers nothing) and given the SSH
// sources its boxes were last given, so it changes their servers, and their installs' power,
// alone (contract rule 5). A start
// is done when every made box is ready.
func (a *App) Power(ctx context.Context, slug, want string) error {
	if want != "on" && want != "off" {
		return fmt.Errorf("power %q: on or off", want)
	}
	release, err := a.lock(ctx, slug, map[string]string{"on": "start", "off": "stop"}[want])
	if err != nil {
		return err
	}
	defer release()
	dep, err := a.Settled(ctx, slug)
	if err != nil {
		return err
	}
	stack, err := a.Stack(dep.Stack)
	if err != nil {
		return err
	}
	r := a.newRun(ctx, dep, stack)
	defer r.close()
	if err := r.kept(); err != nil {
		return err
	}
	refs, err := r.refs(want == "off")
	if err != nil {
		return err
	}
	// The units it changes, each judged before the first is changed.
	var changed []model.Ref
	for _, ref := range refs {
		done, err := r.powered(ref, want)
		if err != nil {
			return err
		}
		if !done {
			changed = append(changed, ref)
		}
	}
	if err := r.on(changed...); err != nil {
		return err
	}
	if err := r.givable(changed...); err != nil {
		return err
	}
	for _, ref := range refs {
		if err := r.power(ref, want); err != nil {
			return err
		}
	}
	ui.Ok("%s: power %s", slug, want)
	return nil
}

// powered is whether ref's power is recorded want already; a unit never made whole is refused.
func (r *run) powered(ref model.Ref, want string) (bool, error) {
	inst, err := r.dep.Get(ref)
	if err != nil {
		return false, err
	}
	if !inst.Applied {
		return false, fmt.Errorf("%s/%s was never made whole: create it again, or remove it", r.dep.Slug, ref)
	}
	p, _ := inst.Settings["power"].(string)
	return p == want || (p == "" && want == "on"), nil
}

// power changes one unit's power, and waits for its made boxes to be ready when on.
func (r *run) power(ref model.Ref, want string) error {
	done, err := r.powered(ref, want)
	if err != nil {
		return err
	}
	inst, _ := r.dep.Get(ref)
	if done {
		ui.Ok("%s/%s: power %s already", r.dep.Slug, ref, want)
		if want == "on" {
			return r.ready(ref) // done when every box is ready, whatever the record says
		}
		return nil
	}
	o, err := r.open(ref)
	if err != nil {
		return err
	}
	in, err := r.inputs(o)
	if err != nil {
		return err
	}
	in["power"] = unit.Value{V: want}
	if src, ok := inst.Settings["ssh_sources"]; ok {
		in["ssh_sources"] = unit.Value{V: src}
	}
	if _, err := o.Change(in, unit.PlanOpts{Kind: plan.Power, Expect: o.Expect()}, "power "+want); err != nil {
		return err
	}
	inst.Settings["power"] = want
	delete(r.state, ref.String())
	if err := r.put(); err != nil {
		return err
	}
	if want == "on" {
		return r.ready(ref)
	}
	return nil
}

// ready waits for every made box of ref to answer ready (`<short>-stow health`), each probe and
// the whole wait bounded.
func (r *run) ready(ref model.Ref) error {
	boxes, _, err := r.boxes(ref)
	if err != nil {
		return err
	}
	for _, name := range sortedBoxes(boxes) {
		b := boxes[name]
		if !b.Made {
			continue
		}
		deadline := time.Now().Add(r.a.ReadyTimeout)
		var last error
		for {
			pctx, cancel := context.WithTimeout(r.ctx, 30*time.Second)
			res, err := r.a.Remote.Run(pctx, r.a.target(b), "sudo "+b.ShortName+"-stow health", nil)
			cancel()
			if err == nil && res.Code == 0 {
				ui.Ok("%s/%s: box %s ready", r.dep.Slug, ref, name)
				break
			}
			last = err
			if last == nil {
				last = errors.New(strings.TrimSpace(res.Stderr))
			}
			if time.Now().After(deadline) {
				return fmt.Errorf("%s/%s: box %s not ready after %s (the last answer: %v); it is started: stowage-deploy check %s", r.dep.Slug, ref, name, r.a.ReadyTimeout, last, r.dep.Slug)
			}
			select {
			case <-r.ctx.Done():
				return r.ctx.Err()
			case <-time.After(r.a.ReadyEvery):
			}
		}
	}
	return nil
}

func sortedBoxes(b map[string]plan.Box) []string {
	var out []string
	for n := range b {
		out = append(out, n)
	}
	sort.Strings(out)
	return out
}
