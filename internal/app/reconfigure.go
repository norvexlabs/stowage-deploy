package app

import (
	"context"
	"fmt"
	"sort"
	"strings"

	"github.com/norvexlabs/stowage-deploy/internal/model"
	"github.com/norvexlabs/stowage-deploy/internal/ui"
)

// Reconfigure gives a deployment its later values and changed options, and .env's SSH sources and
// AGE_RECIPIENTS: a later value is marked given in the record (a secret one kept in its option's
// operator file, sealed with the operator's files; a plain one in the settings); then every unit
// is applied, in order.
func (a *App) Reconfigure(ctx context.Context, slug string, given Given) error {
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
	refs, err := r.refs(false)
	if err != nil {
		return err
	}
	used := map[string]bool{}
	var all []*resolved
	for _, ref := range refs {
		inst, _ := dep.Get(ref)
		if !inst.Applied {
			return fmt.Errorf("%s/%s was never made whole: create %s again, or remove it", slug, ref, slug)
		}
		o, err := r.open(ref)
		if err != nil {
			return err
		}
		res, err := a.resolveOptions(slug, ref.Unit, stack, o.Descriptor, given, nil, used, forReconfigure, true)
		if err != nil {
			return err
		}
		all = append(all, res)
		for k, v := range res.settings {
			inst.Settings[k] = v
		}
		if len(res.secret) > 0 {
			r.extra[ref.String()] = res.secret
		}
		for v := range res.later {
			inst.Given = addOnce(inst.Given, v)
		}
		for k, v := range res.values {
			r.options[k] = v
		}
		if a.Env.Get("AGE_RECIPIENTS") != "" {
			b, err := a.keys().BackupSettings(ctx)
			if err != nil {
				return err
			}
			inst.Settings["backup"] = b
		}
	}
	if err := unknownOptions(given, used); err != nil {
		return err
	}
	if err := writeFiles(all); err != nil {
		return err
	}
	if err := a.preflight(ctx); err != nil {
		return err
	}
	if err := r.put(); err != nil {
		return err
	}
	for _, ref := range refs {
		if err := r.apply(ref, "reconfigured"); err != nil {
			return err
		}
	}
	a.sealAfter(ctx)
	ui.Ok("%s: reconfigured", slug)
	return nil
}

func addOnce(l []string, v string) []string {
	for _, x := range l {
		if x == v {
			return l
		}
	}
	l = append(l, v)
	sort.Strings(l)
	return l
}

// Targets is slugs, or every deployment with all.
func (a *App) Targets(ctx context.Context, slugs []string, all bool) ([]string, error) {
	if all && len(slugs) > 0 {
		return nil, fmt.Errorf("--all, or slugs: not both")
	}
	if all {
		every, err := a.Slugs(ctx)
		if err != nil {
			return nil, err
		}
		// A deployment carried from another tool waits for its adopt: --all leaves it, named.
		for _, s := range every {
			d, err := a.Record(ctx, s)
			if err == nil {
				if c := d.Carried(); len(c) > 0 {
					ui.Warn("%s: skipped, %s carried from another tool (stowage-deploy adopt %s)", s, refList(c), s)
					continue
				}
			}
			slugs = append(slugs, s) // a record that does not read fails its own run, named
		}
		if len(slugs) == 0 && len(every) > 0 {
			return nil, fmt.Errorf("no deployment but carried ones: adopt them first")
		}
	}
	if len(slugs) == 0 {
		return nil, fmt.Errorf("no deployment")
	}
	for _, s := range slugs {
		if err := model.ValidSlug(s); err != nil {
			return nil, err
		}
	}
	return slugs, nil
}

// each runs fn on every slug in turn, stopping at the first failure and naming those not done.
func each(slugs []string, what string, fn func(string) error) error {
	var done []string
	for i, slug := range slugs {
		if err := fn(slug); err != nil {
			ui.Fail("%s failed (left as the failure found it); not %s: %s", slug, what, strings.Join(slugs[i:], " "))
			if len(done) > 0 {
				ui.Ok("%s: %s", what, strings.Join(done, " "))
			}
			return err
		}
		done = append(done, slug)
	}
	ui.Ok("%s: %s", what, strings.Join(done, " "))
	return nil
}

// Credentials gives the .env credentials to deployments again: per unit, in order,
// secret_inputs_version raised and the descriptor's sealed resources replaced. A unit powered off
// is started for it and powered off again.
func (a *App) Credentials(ctx context.Context, slugs []string, all bool) error {
	slugs, err := a.Targets(ctx, slugs, all)
	if err != nil {
		return err
	}
	if err := a.preflight(ctx); err != nil {
		return err
	}
	return each(slugs, "credentials given again", func(slug string) error {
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
		refs, err := r.refs(false)
		if err != nil {
			return err
		}
		for _, ref := range refs {
			if err := r.credentials(ref); err != nil {
				return err
			}
		}
		return nil
	})
}

func (r *run) credentials(ref model.Ref) error {
	inst, _ := r.dep.Get(ref)
	if !inst.Applied {
		return fmt.Errorf("%s/%s was never made whole: create it again, or remove it", r.dep.Slug, ref)
	}
	o, err := r.open(ref)
	if err != nil {
		return err
	}
	addrs, err := o.StateList()
	if err != nil {
		return err
	}
	inState := map[string]bool{}
	for _, a := range addrs {
		inState[a] = true
	}
	var replace []string
	for _, s := range o.Descriptor.Sealed {
		if inState[s.Resource] {
			replace = append(replace, s.Resource)
		}
	}
	if !o.Declares("secret_inputs_version") && len(replace) == 0 {
		ui.Say("%s: its root takes no credential again", o.Name())
		return nil
	}
	if p, _ := inst.Settings["power"].(string); p == "off" {
		if err := r.power(ref, "on"); err != nil {
			return err
		}
		defer func() {
			if err := r.power(ref, "off"); err != nil {
				ui.Warn("%s: started for its credentials, not powered off again: %v", o.Name(), err)
			}
		}()
	}
	v := 1
	switch x := inst.Settings["secret_inputs_version"].(type) {
	case float64:
		v = int(x)
	case int:
		v = x
	}
	inst.Settings["secret_inputs_version"] = v + 1
	return r.applyReplacing(ref, fmt.Sprintf("its credentials given again (secret_inputs_version %d)", v+1), replace)
}
