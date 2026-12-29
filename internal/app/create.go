package app

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"sort"
	"strings"

	"github.com/norvexlabs/stowage-deploy/internal/backup"
	"github.com/norvexlabs/stowage-deploy/internal/model"
	"github.com/norvexlabs/stowage-deploy/internal/operator"
	"github.com/norvexlabs/stowage-deploy/internal/store"
	"github.com/norvexlabs/stowage-deploy/internal/ui"
	"github.com/norvexlabs/stowage-deploy/internal/unit"
)

// CreateOpts is what create (and add) is given.
type CreateOpts struct {
	// Stack is the stack's name (none: the one stack of stacks/).
	Stack string
	// Template is a template of the products' descriptors.
	Template string
	// With is the optional units made too.
	With []string
	// Location is where the new units on PROVIDER's cloud are made that the stack gives no location
	// (none: newPlaces).
	Location string
	// Options is the create options given.
	Options Given
	// Dev points a product's units at a local package directory (--root-dir), by product.
	Dev map[string]*model.Dev
	// FromSet makes the deployment from its backup set taken at that time (--from-set).
	FromSet string
	// Unrecorded is, with FromSet, the operator's word for the backups nothing proves (--unrecorded).
	Unrecorded bool
}

// Create makes a deployment: its units in the stack's order (repeated units and the optional
// units not named left out), the handoffs between applies, `later` values left out. Run again, it
// takes an interrupted create up from the last unit applied and the last handoff taken.
//
// From a set (FromSet: a deployment that does not exist, its slug's set), the set's units are made
// too (an optional unit or a repeated unit's instance among them) at the set's releases, each from
// its boxes' exports pending its restore; each unit then has its boxes' backups restored and is
// applied as usual. The handoffs to the set's boxes are not run: their exports hold what the kits
// gave (contract rule 8).
func (a *App) Create(ctx context.Context, slug string, o CreateOpts) error {
	if err := model.ValidSlug(slug); err != nil {
		return err
	}
	release, err := a.lock(ctx, slug, "create")
	if err != nil {
		return err
	}
	defer release()
	dep, err := a.Deployment(ctx, slug)
	resume := err == nil
	if err != nil && !strings.Contains(err.Error(), "no deployment") {
		return err
	}
	if resume {
		if dep.Removing != nil {
			_, err := settled(dep)
			return err
		}
		if p := dep.Restore; p != nil && p.NotItself != "" {
			_, err := settled(dep) // its set is not of these boxes: never restored again
			return err
		}
		switch p := dep.Restore; {
		case p != nil && p.Create && o.FromSet != p.Set:
			return fmt.Errorf("%s: a create from set %s is under way: create %s --from-set %s takes it up", slug, p.Set, slug, p.Set)
		case o.FromSet != "" && (p == nil || !p.Create):
			return fmt.Errorf("%s exists: --from-set makes a deployment that does not (restore %s --set %s makes this one's boxes again from it)", slug, slug, o.FromSet)
		case p == nil || !p.Create:
			if _, err := settled(dep); err != nil {
				return err
			}
		}
	}
	if o.FromSet != "" && len(o.Dev) > 0 {
		return fmt.Errorf("--from-set: a set's units are made at the set's releases, never from a local package directory (--root-dir)")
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
		dep = &model.Deployment{Slug: slug, Stack: stackName, Units: map[string]*model.Unit{}}
	}
	with := map[string]bool{}
	for _, u := range o.With {
		su, ok := stack.Units[u]
		if !ok || !su.Optional {
			return fmt.Errorf("--with %s: not an optional unit of stack %s", u, stackName)
		}
		with[u] = true
	}
	var refs []model.Ref
	for name, su := range stack.Units {
		if su.Repeated || (su.Optional && !with[name]) {
			continue
		}
		refs = append(refs, model.Ref{Unit: name})
	}
	var set *backup.Set
	pins := map[string]*model.Pin{}
	if o.FromSet != "" {
		if set, err = a.set(ctx, slug, o.FromSet); err != nil {
			return err
		}
		if refs, err = setRefs(set, stack, refs, pins); err != nil {
			return err
		}
	}
	sort.Slice(refs, func(i, j int) bool { return refs[i].String() < refs[j].String() })
	r := a.newRun(ctx, dep, stack)
	r.resume = resume
	if err := r.follow(); err != nil {
		return err
	}
	if err := r.kept(); err != nil {
		return err
	}
	var check func(*Opened) error
	if set != nil {
		r.create = true
		r.takenUpBy("create "+slug+" --from-set "+set.Time, o.Unrecorded)
		// Before its options are asked: each root of the set's units takes its exports.
		check = func(un *Opened) error {
			if set.Units[un.Ref.String()] != nil && (!un.Declares("secrets_export") || !un.Declares("restore_pending")) {
				return fmt.Errorf("%s: unit %s's root takes no secrets_export or restore_pending: it cannot be made from its exports (contract rules 3 and 7)", slug, un.Ref)
			}
			return nil
		}
	}
	defer r.close()
	r.sealing()
	var boxes map[string]map[string]*setBox
	if set != nil {
		// The set checked whole before any option is asked.
		if boxes, err = a.setBoxes(ctx, slug, set); err != nil {
			return err
		}
		defer closeSet(boxes)
		if err := r.provable(set, boxes); err != nil {
			return err
		}
		r.setExports = boxes
	}
	resolved, err := a.prepare(r, refs, pins, o, check)
	if err != nil {
		return err
	}
	if set != nil {
		if err := a.fromSet(r, set, refs, boxes); err != nil {
			return err
		}
	}
	if err := r.onConverge(); err != nil {
		return err
	}
	// The operator files after every check: a create its checks refuse leaves none.
	if err := writeFiles(resolved); err != nil {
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
		if set != nil {
			if strings.Contains(err.Error(), r.again) || errors.Is(err, errNotItself) {
				return err
			}
			return fmt.Errorf("%w — %s is not made whole: run %s again (it takes it up), or remove it", err, slug, r.again)
		}
		return fmt.Errorf("%w — %s is not made whole: run the same create again (it takes it up), or remove it", err, slug)
	}
	if set != nil {
		dep.Restore = nil
		if err := r.put(); err != nil {
			return err
		}
	}
	a.sealAfter(ctx)
	ui.Ok("%s: made (stack %s)", slug, stackName)
	return nil
}

// setRefs is the states a create from set makes: those of the stack (refs) and the set's, each of
// the set's a unit of the stack, of its product, at the set's release (pins).
func setRefs(set *backup.Set, stack *model.Stack, refs []model.Ref, pins map[string]*model.Pin) ([]model.Ref, error) {
	have := map[model.Ref]bool{}
	for _, ref := range refs {
		have[ref] = true
	}
	for _, k := range sortedNames(set.Units) {
		u := set.Units[k]
		ref, err := model.ParseRef(k)
		if err != nil {
			return nil, fmt.Errorf("set %s: %w", set.Time, err)
		}
		su, ok := stack.Units[ref.Unit]
		switch {
		case !ok:
			return nil, fmt.Errorf("set %s holds unit %s, which stack %s has not", set.Time, ref.Unit, stack.Stack)
		case su.Product != u.Product:
			return nil, fmt.Errorf("set %s holds unit %s of %s; stack %s says %s", set.Time, ref.Unit, u.Product, stack.Stack, su.Product)
		case su.Repeated != (ref.Name != ""):
			return nil, fmt.Errorf("set %s holds %s: an instance's name goes with a repeated unit alone (stack %s)", set.Time, k, stack.Stack)
		}
		pins[k] = u.Pin
		if !have[ref] {
			refs = append(refs, ref)
			have[ref] = true
		}
	}
	return refs, nil
}

// fromSet readies a create from set, its boxes checked (setBoxes): each unit not restored yet given
// its boxes' exports and pending its restore; the handoffs to the set's boxes marked taken; the create from
// set recorded; and each unit's first plan checked to make the set's boxes, then each unit
// restored once it is made.
func (a *App) fromSet(r *run, set *backup.Set, refs []model.Ref, boxes map[string]map[string]*setBox) error {
	dep := r.dep
	if dep.Restore == nil {
		dep.Restore = &model.Restore{Set: set.Time, Create: true}
	}
	for _, k := range sortedNames(set.Units) {
		ref, _ := model.ParseRef(k)
		o, err := r.open(ref)
		if err != nil {
			return err
		}
		if containsStr(dep.Restore.Done, k) || containsStr(dep.Restore.Restored, k) {
			continue
		}
		o.Instance.Settings["restore_pending"] = true
		if r.extra[k] == nil {
			r.extra[k] = unit.Inputs{}
		}
		r.extra[k]["secrets_export"] = unit.Value{V: exportsOf(boxes[k]), Secret: true, Required: true}
	}
	order, err := r.refs(false) // the first in order gives a kit two would (issuer)
	if err != nil {
		return err
	}
	for _, from := range order {
		o, err := r.open(from)
		if err != nil {
			return err
		}
		for _, name := range sortedNames(o.Descriptor.Handoffs) {
			h := o.Descriptor.Handoffs[name]
			to, err := r.targetOf(o, h)
			if errors.Is(err, errNoTarget) {
				continue
			}
			if err != nil {
				return fmt.Errorf("%s: handoff %s: %w", o.Name(), name, err)
			}
			inSet := func(ref model.Ref, box string) bool {
				u := set.Units[ref.String()]
				return u != nil && u.Boxes[box] != nil
			}
			switch {
			case inSet(to, h.To) && inSet(from, h.From):
				first, err := r.issuer(to, from, name, h)
				if err != nil {
					return err
				}
				if first == nil {
					dep.MarkTaken(from, name)
				}
			case inSet(to, h.To):
				return fmt.Errorf("%s: set %s holds box %s of %s, and not box %s of %s, whose kit it took (handoff %s): a box made from its export takes no new kit (contract rule 8); a set holds both", dep.Slug, set.Time, h.To, to, h.From, from, name)
			}
		}
	}
	r.fromSet = set
	r.restoring = func(ref model.Ref) error {
		su := set.Units[ref.String()]
		if su == nil || containsStr(dep.Restore.Done, ref.String()) {
			return nil
		}
		return r.finishRestore(ref, su, boxes[ref.String()])
	}
	return nil
}

// madeAsTheSet refuses a plan, while ref is pending its restore from the set a create makes it
// from, whose made boxes are not the set's: a box of the set left reserved would lose its backup,
// and a box made outside the set would be a new install among boxes made again.
func (r *run) madeAsTheSet(ref model.Ref) func(*unit.Planned) error {
	return func(p *unit.Planned) error {
		su := r.fromSet.Units[ref.String()]
		inst, _ := r.dep.Get(ref)
		if su == nil || inst == nil || inst.Settings["restore_pending"] != true {
			return nil
		}
		var errs []string
		for _, name := range sortedNames(p.Boxes) {
			b := p.Boxes[name]
			switch {
			case b.Unknown["made"]:
				errs = append(errs, "box "+name+": whether it is made is unknown at plan")
			case b.Made && su.Boxes[name] == nil:
				errs = append(errs, "box "+name+" is made, and the set holds no backup of it")
			}
		}
		for _, name := range sortedNames(su.Boxes) {
			if b, ok := p.Boxes[name]; !ok || !b.Made {
				errs = append(errs, "box "+name+" of the set is not made")
			}
		}
		if len(errs) > 0 {
			return fmt.Errorf("%s/%s, made from set %s: %s", r.dep.Slug, ref, r.fromSet.Time, strings.Join(errs, "; "))
		}
		return nil
	}
}

// Add adds an optional unit, or an instance of a repeated one, to a deployment that exists; the
// units wired from it are applied again.
func (a *App) Add(ctx context.Context, slug, unitName, instance string, o CreateOpts) error {
	if o.Stack != "" || len(o.With) > 0 || o.FromSet != "" {
		return fmt.Errorf("add makes the one unit it names, of the deployment's own stack: --stack, --with and --from-set are create's")
	}
	release, err := a.lock(ctx, slug, "add")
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
	if err := r.follow(); err != nil {
		return err
	}
	if err := r.kept(); err != nil {
		return err
	}
	defer r.close()
	r.sealing()
	resolved, err := a.prepare(r, []model.Ref{{Unit: unitName, Name: instance}}, nil, o, nil)
	if err != nil {
		return err
	}
	// Its consumers take what it gives.
	var wired []model.Ref
	for _, ref := range dep.Refs() {
		if ref.Unit != unitName && slices.Contains(stack.Needs(ref.Unit), unitName) {
			wired = append(wired, ref)
		}
	}
	if err := r.onConverge(wired...); err != nil {
		return err
	}
	// The operator files after every check: an add its checks refuse leaves none.
	if err := writeFiles(resolved); err != nil {
		return err
	}
	if err := r.put(); err != nil {
		return err
	}
	if err := r.converge(); err != nil {
		return fmt.Errorf("%w — not added whole: run the same add again, or remove it", err)
	}
	refs, err := r.refs(false)
	if err != nil {
		return err
	}
	for _, ref := range refs {
		if slices.Contains(wired, ref) {
			if err := r.apply(ref, "wired from "+unitName); err != nil {
				return err
			}
		}
	}
	a.sealAfter(ctx)
	ui.Ok("%s: %s added", slug, model.Ref{Unit: unitName, Name: instance})
	return nil
}

// onConverge has the run apply what converge does (converges) and also, once its units are prepared,
// and checks every cloud they are on: what the run needs is refused before it records anything.
func (r *run) onConverge(also ...model.Ref) error {
	refs, err := r.converges()
	if err != nil {
		return err
	}
	refs = append(refs, also...)
	if err := r.on(refs...); err != nil {
		return err
	}
	if err := r.preflight(); err != nil {
		return err
	}
	return r.givable(refs...)
}

// place puts each of refs the record does not hold in it, where newPlaces says, at its product's pin
// (or the one pins gives it), and one begun and never made whole where newPlaces says now: every
// cloud, location and root checked before the record is written.
func (r *run) place(refs []model.Ref, pins map[string]*model.Pin, o CreateOpts) error {
	a, dep, stack := r.a, r.dep, r.stack
	for _, ref := range refs {
		if rec, su := dep.Units[ref.Unit], stack.Units[ref.Unit]; rec != nil && rec.Product != su.Product {
			return fmt.Errorf("%s: unit %s is of %s; stack %s says %s", dep.Slug, ref.Unit, rec.Product, stack.Stack, su.Product)
		}
	}
	places, err := r.newPlaces(refs, o.Location)
	if err != nil {
		return err
	}
	insts := map[model.Ref]*model.Instance{}
	var errs []error
	for _, ref := range refs {
		at, ok := places[ref]
		if !ok {
			continue
		}
		su := stack.Units[ref.Unit]
		inst, _ := dep.Get(ref)
		if inst == nil {
			pin := pins[ref.String()]
			if pin == nil {
				if pin, err = model.ReadPin(a.Home, su.Product); err != nil {
					return err
				}
			}
			inst = &model.Instance{Pin: pin, Settings: map[string]any{"power": "on"}, Dev: o.Dev[su.Product]}
		}
		inst.Cloud, inst.Location = at.cloud, at.location
		_, d, err := a.productAt(r.ctx, su.Product, inst)
		if err != nil {
			return err
		}
		if _, err := d.Root(at.cloud, su.Root); err != nil {
			errs = append(errs, fmt.Errorf("%s/%s, on %s: %w", dep.Slug, ref, at.cloud, err))
		}
		insts[ref] = inst
	}
	if err := errors.Join(errs...); err != nil {
		return err
	}
	for ref, inst := range insts {
		rec := dep.Units[ref.Unit]
		if rec == nil {
			rec = &model.Unit{Product: stack.Units[ref.Unit].Product}
			dep.Units[ref.Unit] = rec
		}
		if !stack.Units[ref.Unit].Repeated {
			rec.Instance = inst
			continue
		}
		if rec.Instances == nil {
			rec.Instances = map[string]*model.Instance{}
		}
		rec.Instances[ref.Name] = inst
	}
	return nil
}

// prepare puts units' states (refs) in the record if they are not (place), checks this machine's
// access to the clouds the run applies on, opens each (check, when given, refuses one), then
// resolves the options given for each and keeps this run's secret values.
func (a *App) prepare(r *run, refs []model.Ref, pins map[string]*model.Pin, o CreateOpts, check func(*Opened) error) ([]*resolved, error) {
	dep := r.dep
	given, inArgs, err := splitInputs(o.Options)
	if err != nil {
		return nil, err
	}
	used := map[string]bool{}
	var all []*resolved
	var units []*Opened
	made := map[string]bool{}
	tpls := map[*Opened]model.Template{}
	tplFound := o.Template == ""
	if err := r.place(refs, pins, o); err != nil {
		return nil, err
	}
	if err := r.preflight(); err != nil {
		return nil, err
	}
	for _, ref := range refs {
		un, err := r.open(ref)
		if err != nil {
			return nil, err
		}
		if check != nil {
			if err := check(un); err != nil {
				return nil, err
			}
		}
		units = append(units, un)
	}
	making := slices.DeleteFunc(slices.Clone(refs), func(ref model.Ref) bool { i, _ := dep.Get(ref); return i.Applied })
	if err := r.givable(making...); err != nil { // before an option is asked
		return nil, err
	}
	for i, ref := range refs {
		un, inst := units[i], units[i].Instance
		var tpl model.Template
		if o.Template != "" {
			if t, ok := un.Descriptor.Templates[o.Template]; ok {
				tpl, tplFound = t, true
				if !inst.Applied {
					ui.Say("%s: from template %s (%s)", ref, o.Template, t.Description())
				}
			}
		}
		tpls[un] = tpl
		if inst.Applied {
			// Made already: its options are what it was made with; a change is reconfigure's.
			if err := a.sameOptions(un, given, tpl, used); err != nil {
				return nil, err
			}
			made[ref.String()] = true
			continue
		}
		res, err := a.resolveOptions(un, given, tpl, used, forCreate, r.resume, r.setExports[ref.String()])
		if err != nil {
			return nil, err
		}
		all = append(all, res)
		for k, v := range res.settings {
			inst.Settings[k] = v
		}
		// Recorded before the record is first written: what the unit's boxes are made with.
		if _, err := recordStackIPv6(un); err != nil {
			return nil, err
		}
		for _, v := range res.kept {
			inst.Kept = addOnce(inst.Kept, v)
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
				return nil, err
			}
			inst.Settings["backup"] = b
		}
	}
	if !tplFound {
		return nil, fmt.Errorf("-t %s: no template of that name in the units' descriptors (stowage-deploy templates)", o.Template)
	}
	if err := unknownOptions(given, used); err != nil {
		return nil, err
	}
	if err := giveInputs(dep.Slug, units, made, inArgs, func(un *Opened) model.Template { return tpls[un] }); err != nil {
		return nil, err
	}
	return all, nil
}

// sameOptions refuses an option given again for a unit made already, with another value than it
// was made with: the value the same create would record, a template's (tpl) list added to and map
// merged under.
func (a *App) sameOptions(un *Opened, given Given, tpl model.Template, used map[string]bool) error {
	slug, ref, inst := un.Deployment.Slug, un.Ref, un.Instance
	for name, raw := range given {
		o, ok := un.Descriptor.CreateOptions[name]
		if !ok || !takes(un, name, o) {
			continue
		}
		used[name] = true
		items, err := a.givenItems(name, o, raw)
		if err != nil {
			return err
		}
		var base []string
		switch x := tpl[name].(type) {
		case []any:
			for _, e := range x {
				base = append(base, fmt.Sprint(e))
			}
		case model.Template, map[string]any:
			base = model.TemplateEntries(x)
		case string:
			base = []string{x}
		}
		if o.List {
			items = append(base, items...)
		}
		var now, was any = items, nil
		switch {
		case o.Secret:
			b, err := os.ReadFile(a.operatorFile(o, slug))
			if err != nil {
				return fmt.Errorf("--%s: %s/%s is made already, and keeps no value of it to compare: stowage-deploy reconfigure %s --%s …", name, slug, ref, slug, name)
			}
			was = []string{strings.TrimRight(string(b), "\r\n")}
		case o.Map:
			if now, err = o.MapValue(base, items); err != nil {
				return fmt.Errorf("--%s: %v", name, err)
			}
			was = inst.Settings[o.Var]
		default:
			was = inst.Settings[o.Var]
			if s, ok := was.(string); ok {
				was = []string{s}
			}
		}
		if !sameJSON(now, was) {
			return fmt.Errorf("--%s: %s/%s is made already with another value: a change is stowage-deploy reconfigure %s --%s …", name, slug, ref, slug, name)
		}
	}
	return nil
}

// sameJSON is whether a and b are the same as JSON (a list of text and a []any of it alike; nil and
// an empty list too).
func sameJSON(a, b any) bool {
	norm := func(v any) string {
		if l, ok := v.([]string); ok && len(l) == 0 {
			v = nil
		}
		if l, ok := v.([]any); ok && len(l) == 0 {
			v = nil
		}
		j, _ := json.Marshal(v)
		return string(j)
	}
	return norm(a) == norm(b)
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
		ui.Warn("the operator's files not sealed: %v (stowage-deploy backup --all seals them first)", err)
	}
}
