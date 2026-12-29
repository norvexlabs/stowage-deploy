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
	release, err := a.lock(ctx, slug, "reconfigure")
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
	r.sealing()
	refs, err := r.refs(false)
	if err != nil {
		return err
	}
	if err := r.on(refs...); err != nil {
		return err
	}
	if err := r.preflight(); err != nil {
		return err
	}
	if err := r.givable(refs...); err != nil {
		return err
	}
	given, inArgs, err := splitInputs(given)
	if err != nil {
		return err
	}
	used := map[string]bool{}
	var all []*resolved
	var units []*Opened
	for _, ref := range refs {
		inst, _ := dep.Get(ref)
		if !inst.Applied {
			return fmt.Errorf("%s/%s was never made whole: create %s again, or remove it", slug, ref, slug)
		}
		o, err := r.open(ref)
		if err != nil {
			return err
		}
		units = append(units, o)
		res, err := a.resolveOptions(o, given, nil, used, forReconfigure, true, nil)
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
		for _, v := range res.kept {
			inst.Kept = addOnce(inst.Kept, v)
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
	if err := giveInputs(slug, units, nil, inArgs, nil); err != nil {
		return err
	}
	if err := writeFiles(all); err != nil {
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

// Targets is the deployments a command runs on: the slugs given, or with --all every deployment
// but those carried from another tool and those a restore holds (each skipped, named in a warning).
func (a *App) Targets(ctx context.Context, slugs []string, all bool) ([]string, error) {
	out, _, err := a.targets(ctx, slugs, all)
	return out, err
}

// targetArgs refuses what no command runs on: --all and slugs together, or neither.
func targetArgs(slugs []string, all bool) error {
	switch {
	case all && len(slugs) > 0:
		return fmt.Errorf("--all, or slugs: not both")
	case !all && len(slugs) == 0:
		return fmt.Errorf("no deployment")
	}
	for _, s := range slugs {
		if err := model.ValidSlug(s); err != nil {
			return err
		}
	}
	return nil
}

// targets is Targets, and with --all the deployments a restore holds (skipped), from one read of
// each record.
func (a *App) targets(ctx context.Context, slugs []string, all bool) ([]string, []string, error) {
	if err := targetArgs(slugs, all); err != nil {
		return nil, nil, err
	}
	if !all {
		return slugs, nil, nil
	}
	every, err := a.Slugs(ctx)
	if err != nil {
		return nil, nil, err
	}
	var held []string
	for _, s := range every {
		d, err := a.Record(ctx, s)
		if err == nil {
			if c := d.Carried(); len(c) > 0 {
				ui.Warn("%s: skipped, %s carried from another tool (stowage-deploy adopt %s)", s, refList(c), s)
				continue
			}
			if _, err := settled(d); err != nil {
				ui.Warn("skipped: %v", err)
				held = append(held, s)
				continue
			}
		}
		slugs = append(slugs, s) // a record that does not read fails its own run, named
	}
	if len(slugs) == 0 {
		if len(every) > 0 {
			return nil, held, fmt.Errorf("no deployment but carried ones (adopt them first) or ones a restore holds (the warnings above)")
		}
		return nil, held, fmt.Errorf("no deployment")
	}
	return slugs, held, nil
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
// secret_inputs_version raised (a root replaces what depends on it). A unit powered off is started
// for it and powered off again.
func (a *App) Credentials(ctx context.Context, slugs []string, all bool) error {
	slugs, err := a.Targets(ctx, slugs, all)
	if err != nil {
		return err
	}
	pre := a.newPreflight()
	return each(slugs, "credentials given again", func(slug string) error {
		release, err := a.lock(ctx, slug, "credentials")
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
		r.pre = pre
		if err := r.kept(); err != nil {
			return err
		}
		refs, err := r.refs(false)
		if err != nil {
			return err
		}
		// The units given them, each judged before the first is changed.
		var given []model.Ref
		for _, ref := range refs {
			if inst, _ := dep.Get(ref); !inst.Applied {
				return fmt.Errorf("%s/%s was never made whole: create it again, or remove it", slug, ref)
			}
			o, err := r.open(ref)
			if err != nil {
				return err
			}
			if o.Declares("secret_inputs_version") {
				given = append(given, ref)
			}
		}
		if err := r.on(given...); err != nil {
			return err
		}
		if err := r.preflight(); err != nil {
			return err
		}
		if err := r.givable(given...); err != nil {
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

// credentials gives one applied unit its credentials again; one whose root takes none is left.
func (r *run) credentials(ref model.Ref) error {
	inst, _ := r.dep.Get(ref)
	o, err := r.open(ref)
	if err != nil {
		return err
	}
	if !o.Declares("secret_inputs_version") {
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
	return r.apply(ref, fmt.Sprintf("its credentials given again (secret_inputs_version %d)", v+1))
}
