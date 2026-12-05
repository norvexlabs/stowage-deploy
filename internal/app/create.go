package app

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"sort"
	"strings"

	"github.com/norvexlabs/stowage-deploy/internal/env"
	"github.com/norvexlabs/stowage-deploy/internal/model"
	"github.com/norvexlabs/stowage-deploy/internal/operator"
	"github.com/norvexlabs/stowage-deploy/internal/store"
	"github.com/norvexlabs/stowage-deploy/internal/ui"
)

// CreateOpts is what create (and add) is given.
type CreateOpts struct {
	// Stack is the stack's name (none: the one stack of stacks/).
	Stack string
	// Template is a template of the products' descriptors.
	Template string
	// With is the optional units made too.
	With []string
	// Location is where the units are made (none: the cloud's default).
	Location string
	// Options is the create options given.
	Options Given
	// Dev points a product's units at a local package directory (--root-dir), by product.
	Dev map[string]*model.Dev
}

// Create makes a deployment: its units in the stack's order (repeated units and the optional
// units not named left out), the handoffs between applies, `later` values left out. Run again, it
// takes an interrupted create up from the last unit applied and the last handoff taken.
func (a *App) Create(ctx context.Context, slug string, o CreateOpts) error {
	if err := model.ValidSlug(slug); err != nil {
		return err
	}
	dep, err := a.Deployment(ctx, slug)
	resume := err == nil
	if err != nil && !strings.Contains(err.Error(), "no deployment") {
		return err
	}
	stackName := o.Stack
	if resume {
		if stackName != "" && stackName != dep.Stack {
			return fmt.Errorf("%s is a deployment of stack %s, begun already: create %s takes it up, remove removes it", slug, dep.Stack, slug)
		}
		stackName = dep.Stack
	}
	if stackName == "" {
		if stackName, err = a.onlyStack(); err != nil {
			return err
		}
	}
	stack, err := a.Stack(stackName)
	if err != nil {
		return err
	}
	if !resume {
		loc := o.Location
		if loc == "" {
			loc = a.P.DefaultLocation()
		}
		if err := a.P.CheckLocation(loc); err != nil {
			return err
		}
		dep = &model.Deployment{Format: model.RecordFormat, Slug: slug, Stack: stackName, Cloud: a.P.Name(), Location: loc, Units: map[string]*model.Unit{}}
	} else if o.Location != "" && o.Location != dep.Location {
		return fmt.Errorf("%s was begun in %s: remove it to make it elsewhere", slug, dep.Location)
	}
	with := map[string]bool{}
	for _, u := range o.With {
		su, ok := stack.Units[u]
		if !ok || !su.Optional {
			return fmt.Errorf("--with %s: not an optional unit of stack %s", u, stackName)
		}
		with[u] = true
	}
	var made []string
	for name, su := range stack.Units {
		if su.Repeated || (su.Optional && !with[name]) {
			continue
		}
		made = append(made, name)
	}
	sort.Strings(made)
	r := a.newRun(ctx, dep, stack)
	r.resume = resume
	defer r.close()
	if err := a.prepare(r, made, nil, o); err != nil {
		return err
	}
	if err := a.preflight(ctx); err != nil {
		return err
	}
	if resume {
		ui.Say("%s: taken up where it stopped", slug)
	}
	// Recorded before anything is made: a create stopped half-way is listed, taken up, removed.
	if err := r.put(); err != nil {
		return err
	}
	if err := r.converge(); err != nil {
		return fmt.Errorf("%w — %s is not made whole: run the same create again (it takes it up), or remove it", err, slug)
	}
	a.sealAfter(ctx)
	ui.Ok("%s: made (stack %s)", slug, stackName)
	return nil
}

// Add adds an optional unit, or an instance of a repeated one, to a deployment that exists; the
// units wired from it are applied again.
func (a *App) Add(ctx context.Context, slug, unitName, instance string, o CreateOpts) error {
	dep, err := a.Deployment(ctx, slug)
	if err != nil {
		return err
	}
	stack, err := a.Stack(dep.Stack)
	if err != nil {
		return err
	}
	su, ok := stack.Units[unitName]
	if !ok {
		return fmt.Errorf("%s: stack %s has no unit %s", slug, dep.Stack, unitName)
	}
	switch {
	case su.Repeated && instance == "":
		return fmt.Errorf("%s: unit %s is repeated: name its instance (add %s %s <name>)", slug, unitName, slug, unitName)
	case su.Repeated:
		if err := model.ValidName("instance", instance); err != nil {
			return err
		}
		if u := dep.Units[unitName]; u != nil {
			if i := u.Instances[instance]; i != nil && i.Applied {
				return fmt.Errorf("%s: %s.%s exists already", slug, unitName, instance)
			}
		}
	case !su.Optional:
		return fmt.Errorf("%s: unit %s is made by create, not added", slug, unitName)
	case instance != "":
		return fmt.Errorf("%s: unit %s is not repeated: it has no instance", slug, unitName)
	default:
		if u := dep.Units[unitName]; u != nil && u.Instance != nil && u.Instance.Applied {
			return fmt.Errorf("%s: %s exists already", slug, unitName)
		}
	}
	r := a.newRun(ctx, dep, stack)
	r.resume = true // the deployment's own operator files are its
	defer r.close()
	if err := a.prepare(r, []string{unitName}, map[string]string{unitName: instance}, o); err != nil {
		return err
	}
	if err := a.preflight(ctx); err != nil {
		return err
	}
	if err := r.put(); err != nil {
		return err
	}
	if err := r.converge(); err != nil {
		return fmt.Errorf("%w — not added whole: run the same add again, or remove it", err)
	}
	// Its consumers take what it gives.
	refs, err := r.refs(false)
	if err != nil {
		return err
	}
	for _, ref := range refs {
		for _, n := range stack.Needs(ref.Unit) {
			if n == unitName && ref.Unit != unitName {
				if err := r.apply(ref, "wired from "+unitName); err != nil {
					return err
				}
			}
		}
	}
	a.sealAfter(ctx)
	ui.Ok("%s: %s added", slug, model.Ref{Unit: unitName, Name: instance})
	return nil
}

// prepare puts units (with their instances, for a repeated one) in the record if they are not,
// resolves the options given for each, and keeps this run's secret values.
func (a *App) prepare(r *run, units []string, instances map[string]string, o CreateOpts) error {
	dep, stack := r.dep, r.stack
	used := map[string]bool{}
	var all []*resolved
	tplFound := o.Template == ""
	for _, u := range units {
		su := stack.Units[u]
		rec := dep.Units[u]
		if rec != nil && rec.Product != su.Product {
			return fmt.Errorf("%s: unit %s is of %s; stack %s says %s", dep.Slug, u, rec.Product, stack.Stack, su.Product)
		}
		ref := model.Ref{Unit: u, Name: instances[u]}
		inst, _ := dep.Get(ref)
		if inst == nil {
			pin, err := model.ReadPin(a.Home, su.Product)
			if err != nil {
				return err
			}
			inst = &model.Instance{Pin: pin, Settings: map[string]any{"power": "on"}, Dev: o.Dev[su.Product]}
			if rec == nil {
				rec = &model.Unit{Product: su.Product}
				dep.Units[u] = rec
			}
			if su.Repeated {
				if rec.Instances == nil {
					rec.Instances = map[string]*model.Instance{}
				}
				rec.Instances[ref.Name] = inst
			} else {
				rec.Instance = inst
			}
		}
		_, d, err := a.productAt(r.ctx, su.Product, inst)
		if err != nil {
			return err
		}
		if inst.Applied {
			// Made already: its options are what it was made with; a change is reconfigure's.
			if err := a.sameOptions(dep.Slug, ref, su, d, inst, o.Options, used); err != nil {
				return err
			}
			continue
		}
		var tpl model.Template
		if o.Template != "" {
			if t, ok := d.Templates[o.Template]; ok {
				tpl, tplFound = t, true
				ui.Say("%s: from template %s (%s)", ref, o.Template, t.Description())
			}
		}
		res, err := a.resolveOptions(dep.Slug, u, stack, d, o.Options, tpl, used, forCreate, r.resume)
		if err != nil {
			return err
		}
		all = append(all, res)
		for k, v := range res.settings {
			inst.Settings[k] = v
		}
		for k, v := range res.values {
			r.options[k] = v
		}
		if len(res.secret) > 0 {
			r.extra[ref.String()] = res.secret
		}
		if a.Env.Get("AGE_RECIPIENTS") != "" {
			b, err := a.keys().BackupSettings(r.ctx)
			if err != nil {
				return err
			}
			inst.Settings["backup"] = b
		}
	}
	if !tplFound {
		return fmt.Errorf("-t %s: no template of that name in the units' descriptors (stowage-deploy templates)", o.Template)
	}
	if err := unknownOptions(o.Options, used); err != nil {
		return err
	}
	return writeFiles(all)
}

// sameOptions refuses an option given again for a unit made already, with another value than it
// was made with.
func (a *App) sameOptions(slug string, ref model.Ref, su model.StackUnit, d *model.Descriptor, inst *model.Instance, given Given, used map[string]bool) error {
	for name, raw := range given {
		o, ok := d.CreateOptions[name]
		if !ok || (o.Unit != "" && o.Unit != su.Root) {
			continue
		}
		used[name] = true
		var items []string
		for _, g := range raw {
			v, err := a.optionValue(name, o, g)
			if err != nil {
				return err
			}
			if o.List {
				items = append(items, env.List(v)...)
			} else {
				items = append(items, v)
			}
		}
		var was []string
		if o.Secret {
			b, err := os.ReadFile(a.operatorFile(o, slug))
			if err != nil {
				return fmt.Errorf("--%s: %s/%s is made already, and keeps no value of it to compare: stowage-deploy reconfigure %s --%s …", name, slug, ref, slug, name)
			}
			was = []string{strings.TrimRight(string(b), "\r\n")}
		} else {
			switch v := inst.Settings[o.Var].(type) {
			case []any:
				for _, x := range v {
					was = append(was, fmt.Sprint(x))
				}
			case nil:
			default:
				was = []string{fmt.Sprint(v)}
			}
		}
		if strings.Join(items, "\x00") != strings.Join(was, "\x00") {
			return fmt.Errorf("--%s: %s/%s is made already with another value: a change is stowage-deploy reconfigure %s --%s …", name, slug, ref, slug, name)
		}
	}
	return nil
}

// onlyStack is the operator's one stack, when there is one.
func (a *App) onlyStack() (string, error) {
	files, err := filepath.Glob(filepath.Join(a.Home, "stacks", "*.yaml"))
	if err != nil {
		return "", err
	}
	if len(files) != 1 {
		return "", fmt.Errorf("--stack: %d stacks in %s", len(files), filepath.Join(a.Home, "stacks"))
	}
	return strings.TrimSuffix(filepath.Base(files[0]), ".yaml"), nil
}

// preflight refuses an apply from an address SSH_SOURCES does not admit: this machine's, as .env's
// PUBLIC_ADDRESS gives it. Unset, it is refused (an apply could shut this machine out unseen); none
// checks nothing; a lookup that finds nothing is warned of.
func (a *App) preflight(ctx context.Context) error {
	src := env.List(a.Env.Get("SSH_SOURCES"))
	if err := ValidSSHSources(src); err != nil {
		return err
	}
	here, why, err := a.publicAddress(ctx)
	if err != nil {
		return err
	}
	if here == "" {
		ui.Warn("%s: SSH_SOURCES not checked against this machine's address", why)
		return nil
	}
	return SSHPreflight(here, src)
}

// publicAddress is this machine's address as .env's PUBLIC_ADDRESS gives it: the address written,
// or with lookup the one asked of the Internet; "" and why when it is not checked (none, or a
// lookup that found nothing). Unset is refused, naming the three.
func (a *App) publicAddress(ctx context.Context) (string, string, error) {
	switch v := a.Env.Get("PUBLIC_ADDRESS"); v {
	case "":
		return "", "", fmt.Errorf("PUBLIC_ADDRESS is not set in .env: an apply gives SSH_SOURCES to the boxes and could shut this machine out of them. Set it to this machine's address as the boxes see it (203.0.113.4), to lookup (asked of https://1.1.1.1/cdn-cgi/trace at each apply), or to none (not checked)")
	case "none":
		return "", "PUBLIC_ADDRESS=none", nil
	case "lookup":
		if a.Here != nil {
			if h := a.Here(ctx); h != "" {
				return h, "", nil
			}
		}
		return "", "this machine's address could not be looked up (PUBLIC_ADDRESS=lookup)", nil
	default:
		return v, "", nil
	}
}

// keys is the operator's keys in the store.
func (a *App) keys() *operator.Keys {
	return &operator.Keys{Store: a.Store, Layout: a.Layout, Recipients: a.Env.Get("AGE_RECIPIENTS"), IdentityFile: a.identityFile()}
}

func (a *App) identityFile() string {
	return a.path(a.Env.Or("AGE_IDENTITY_FILE", filepath.Join(userHome(), ".config", "sops", "age", "keys.txt")))
}

// sealAfter seals the operator's files after a change that may have written one; a failure is said,
// never the change's.
func (a *App) sealAfter(ctx context.Context) {
	if a.Env.Get("AGE_RECIPIENTS") == "" {
		ui.Warn("AGE_RECIPIENTS names no one: the operator's files are not sealed in the store")
		return
	}
	if err := a.SealOperator(ctx); err != nil && !errors.Is(err, store.ErrNotFound) {
		ui.Warn("the operator's files not sealed: %v (stowage-deploy backup seals them)", err)
	}
}
