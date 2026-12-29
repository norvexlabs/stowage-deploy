package app

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"github.com/norvexlabs/stowage-deploy/internal/remote"
	"path/filepath"
	"slices"
	"sort"
	"strings"
	"time"

	"github.com/norvexlabs/stowage-deploy/internal/mirror"
	"github.com/norvexlabs/stowage-deploy/internal/model"
	"github.com/norvexlabs/stowage-deploy/internal/plan"
	"github.com/norvexlabs/stowage-deploy/internal/roots"
	"github.com/norvexlabs/stowage-deploy/internal/stowagecli"
	"github.com/norvexlabs/stowage-deploy/internal/ui"
	"github.com/norvexlabs/stowage-deploy/internal/unit"
)

// PinOpts is what pin is given beside the product and version.
type PinOpts struct {
	// From is the installer repository whose release ships the product's OpenTofu package
	// (<prefix>/<name>-installer; its current pin's when not given).
	From string
	// Channel is the channel to take the release from ("": the one channel holding it).
	Channel string
}

// Pin pins a product's release: its OpenTofu package fetched (stowage fetch: the release's
// signature checked with the operator's keys) into the cache, its descriptor read there, each
// box's installer resolved by its signature (stowage resolve), the providers its roots need mirrored; then pins/<product>.env written, and nothing
// else.
func (a *App) Pin(ctx context.Context, product, version string, o PinOpts) error {
	if err := model.ValidVersion(version); err != nil {
		return err
	}
	from := o.From
	if from == "" {
		cur, err := model.ReadPin(a.Home, product)
		if err != nil {
			return fmt.Errorf("%w (a first pin names --from <prefix>/<name>-installer)", err)
		}
		from = cur.From
	}
	if err := model.ValidFrom(from); err != nil {
		return fmt.Errorf("--from %w", err)
	}
	if a.Releases == nil {
		return fmt.Errorf("no stowage to take the release with")
	}
	if err := a.pinChangelog(ctx, product, from, o.Channel, version); err != nil {
		return err
	}
	dir, r, err := roots.Fetch(ctx, a.Releases, a.Cache, stowagecli.Want{Repo: from, Version: version, Channel: o.Channel})
	if err != nil {
		return err
	}
	if err := roots.Check(dir); err != nil {
		return err
	}
	d, err := Descriptor(dir, product)
	if err != nil {
		return err
	}
	prefix := from[:strings.LastIndex(from, "/")]
	pin := &model.Pin{Product: product, From: from, Version: version, Revision: r.Release.Revision, Channel: r.Channel,
		OpenTofu: r.OpenTofu, SignedBy: r.SignedBy, Installers: map[string]string{}}
	for _, box := range d.Boxes() {
		name := d.Installers[box]
		w := stowagecli.Want{Repo: prefix + "/" + name, Version: version, Channel: r.Channel}
		if w.Repo == from {
			w.Revision = r.Release.Revision // the package's own release: that revision
		}
		ir, err := a.Releases.Resolve(ctx, w)
		if err != nil {
			return fmt.Errorf("box %s: %w", box, err)
		}
		if ir.OpenTofu != "" && ir.OpenTofu != r.OpenTofu {
			return fmt.Errorf("box %s: %s %s revision %d names the package %s, not %s that was fetched: released apart; pin it again once the publisher's releases agree", box, w.Repo, version, ir.Release.Revision, ir.OpenTofu, r.OpenTofu)
		}
		pin.Installers[box] = ir.Installer
	}
	if err := pin.Matches(d); err != nil {
		return err
	}
	keys := make([]string, 0, len(d.Roots))
	for k := range d.Roots {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	// The providers of every cloud the product may run on here; in a directory init makes, the first
	// run mirrors its root's.
	clouds, err := a.cloudsOf(ctx, product)
	if err != nil {
		ui.Warn("not read for the clouds %s may run on, whose providers the first run there mirrors: %v", product, err)
	}
	for _, k := range keys {
		if c, _, _ := strings.Cut(k, "/"); slices.Contains(clouds, c) {
			if err := a.ensureProviders(ctx, dir, d.Roots[k]); err != nil {
				return err
			}
		}
	}
	if err := pin.Write(a.Home); err != nil {
		return err
	}
	ui.Ok("pins/%s.env: %s %s (revision %d, %s), signed by %s", product, product, version, pin.Revision, pin.Channel, pin.SignedBy)
	return nil
}

// UpgradeOpts is what upgrade is given.
type UpgradeOpts struct {
	All      bool
	Product  string
	NoBackup bool
}

// Upgrade moves deployments' units to their products' pins, never back (each box's installer says
// whether the pin comes after its release: the release scheme's order is Stowage's): a backup set first
// (unless NoBackup), then each unit of the product, in order, applied at its pin. A deployment
// made from a local package directory is refused.
func (a *App) Upgrade(ctx context.Context, slugs []string, o UpgradeOpts) error {
	slugs, err := a.Targets(ctx, slugs, o.All)
	if err != nil {
		return err
	}
	pre := a.newPreflight()
	return each(slugs, "upgraded", func(slug string) error { return a.upgradeOne(ctx, slug, o, pre) })
}

// upgradeOne is Upgrade of one deployment.
func (a *App) upgradeOne(ctx context.Context, slug string, o UpgradeOpts, pre *preflight) error {
	release, err := a.lock(ctx, slug, "upgrade")
	if err != nil {
		return err
	}
	defer release()
	dep, err := a.Settled(ctx, slug)
	if err != nil {
		return err
	}
	if dep.IsDev() {
		return fmt.Errorf("%s was made from a local package directory (--root-dir): no upgrade", slug)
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
	pins := map[string]*model.Pin{}
	var moving []model.Ref
	for _, ref := range refs {
		product := dep.Units[ref.Unit].Product
		if o.Product != "" && product != o.Product {
			continue
		}
		if pins[product] == nil {
			if pins[product], err = model.ReadPin(a.Home, product); err != nil {
				return err
			}
		}
		if inst, _ := dep.Get(ref); !inst.Pin.Same(pins[product]) {
			moving = append(moving, ref)
		}
	}
	if len(moving) == 0 {
		ui.Ok("%s: at its pins already", slug)
		return nil
	}
	if err := r.on(moving...); err != nil {
		return err
	}
	if err := r.preflight(); err != nil {
		return err
	}
	// Each made box's installer says whether its pin comes after the release it runs (the
	// release scheme's order is Stowage's): never back, before anything is backed up or planned.
	// Each unit is opened at its new pin to read its state, in a copy of the record: the record
	// gives a unit its new pin only once it is applied.
	b, err := dep.Marshal()
	if err != nil {
		return err
	}
	cp, err := model.ParseDeployment(slug, b)
	if err != nil {
		return err
	}
	for _, ref := range moving {
		inst, _ := cp.Get(ref)
		inst.Pin = pins[dep.Units[ref.Unit].Product]
	}
	cr := a.newRun(ctx, cp, stack)
	defer cr.close()
	cr.clouds = r.clouds
	// What the new pins' descriptors refuse, before any box is asked.
	for _, ref := range moving {
		un, err := cr.open(ref)
		if err != nil {
			return err
		}
		if err := keptByOne(un); err != nil {
			return err
		}
		if err := stackIPv6Root(un); err != nil {
			return err
		}
	}
	if err := cr.givable(moving...); err != nil {
		return err
	}
	for _, ref := range moving {
		if _, err := a.orderChecked(cr, slug, ref, pins[dep.Units[ref.Unit].Product]); err != nil {
			return err
		}
	}
	if !o.NoBackup {
		t, skipped, err := a.backupLocked(ctx, slug, BackupOpts{})
		if err != nil || skipped != "" {
			return fmt.Errorf("%s: its backup first: %v%s (--no-backup upgrades without it)", slug, err, skipped)
		}
		ui.Ok("%s: backed up first (set %s)", slug, t)
	}
	for _, ref := range moving {
		inst, _ := dep.Get(ref)
		p := pins[dep.Units[ref.Unit].Product]
		was := inst.Pin.Version
		inst.Pin = p
		if _, err := r.reopen(ref); err != nil {
			return err
		}
		if err := r.apply(ref, fmt.Sprintf("upgraded %s → %s", was, p.Version)); err != nil {
			return err
		}
	}
	return nil
}

// updatesDoc is what stowage-deploy reads of `updates --json`.
type updatesDoc struct {
	Current release `json:"current"`
	// Installed is the release a VM's install runs when it is not its OS's (a crossing whose boot
	// fell back): the one the box runs.
	Installed      *release `json:"installed"`
	NeedsUnordered bool     `json:"needs_unordered"`
	Target         release  `json:"target"`
	Available      bool     `json:"available"`
	Follows        string   `json:"follows"`
	NoInstaller    bool     `json:"no_installer"`
	LeftByRollback bool     `json:"left_by_rollback"`
}

type release struct {
	Version  string `json:"version"`
	Revision int    `json:"revision"`
}

// updatesTimeout bounds the order check's run on one box (it reads the registry).
var updatesTimeout = 2 * time.Minute

// comesAfter refuses a pin the box's installer would not upgrade to, asked with
// `updates --version V --channel C --json`: stowage-deploy orders no release, Stowage's answer
// decides. A box at the pin's release passes; otherwise the release Stowage finds must be the
// pin's and come after the one the box runs (available), and its refusal names Stowage's reason. A
// box whose installer does not answer is refused.
func (a *App) comesAfter(ctx context.Context, b plan.Box, p *model.Pin) error {
	ctx, cancel := context.WithTimeout(ctx, updatesTimeout)
	defer cancel()
	res, err := a.Remote.Run(ctx, a.target(b), "sudo "+b.ShortName+"-stow updates --version "+p.Version+" --channel "+p.Channel+" --json", nil)
	if err != nil {
		return err
	}
	if res.Code != 0 {
		msg := strings.TrimSpace(res.Stderr)
		if strings.Contains(msg, "unknown flag") || strings.Contains(msg, "unknown command") {
			msg += " (an installer too old for stowage-deploy: upgrade the install by hand to a later release)"
		}
		return fmt.Errorf("%s-stow updates --version %s exited %d: %s", b.ShortName, p.Version, res.Code, msg)
	}
	var u updatesDoc
	if err := json.Unmarshal(res.Stdout, &u); err != nil {
		return fmt.Errorf("%s-stow updates --version %s --json: its answer is no updates object (%v)", b.ShortName, p.Version, err)
	}
	cur := u.Current
	if u.Installed != nil {
		cur = *u.Installed
	}
	runs := fmt.Sprintf("%s revision %d", cur.Version, cur.Revision)
	switch {
	case cur == release{p.Version, p.Revision}:
		return nil
	case u.NeedsUnordered:
		return fmt.Errorf("%s orders its versions with its own command, which Stowage does not run to order a release: upgrade the box by hand (`%s-stow upgrade --version %s --unordered`) once you checked it comes after %s", p.Version, b.ShortName, p.Version, runs)
	case u.Target.Version != p.Version:
		return fmt.Errorf("%s-stow updates --version %s answered %s", b.ShortName, p.Version, u.Target.Version)
	case u.Follows != "":
		return fmt.Errorf("it follows the channel %s, the pin is on %s: pin the version from %s (pin --channel %s)", u.Follows, p.Channel, u.Follows, u.Follows)
	case u.NoInstaller:
		return fmt.Errorf("%s on %s was published without the installer its upgrade fetches: pin another version", p.Version, p.Channel)
	case u.LeftByRollback:
		return fmt.Errorf("it went back from %s on %s (a rollback), and does not upgrade to it again: pin a new revision or a later version", p.Version, p.Channel)
	case !u.Available:
		return fmt.Errorf("%s on %s is no upgrade of %s, the release it runs, as its installer answers (not after it, yanked, or without what the box needs): an upgrade never moves back; pin a later version", p.Version, p.Channel, runs)
	case u.Target.Revision != p.Revision:
		return fmt.Errorf("the latest revision of %s on %s is %d, the pin's %d: pin the version again", p.Version, p.Channel, u.Target.Revision, p.Revision)
	}
	return nil
}

// orderChecked runs comesAfter on each made box of ref's unit, opened at the pin it is given and
// read from its state. A unit never applied has no made box. A powered-off unit is refused (its
// boxes answer nothing: start it first), but a carried one, which stowage-deploy cannot start, is
// not asked; nor is a carried state with no boxes output (a root that did not meet the contract):
// skipped says why, for the caller to warn of.
func (a *App) orderChecked(r *run, slug string, ref model.Ref, p *model.Pin) (skipped string, err error) {
	inst, _ := r.dep.Get(ref)
	if pw, _ := inst.Settings["power"].(string); pw == "off" {
		if inst.Carried {
			return fmt.Sprintf("%s/%s: powered off: its boxes not asked whether %s comes after what they run", slug, ref, p.Version), nil
		}
		return "", fmt.Errorf("%s/%s is powered off: its boxes cannot say whether %s comes after what they run (stowage-deploy start %s first)", slug, ref, p.Version, slug)
	}
	if !inst.Applied && !inst.Carried {
		return "", nil
	}
	o, err := r.reopen(ref)
	if err != nil {
		return "", err
	}
	out, err := o.Outputs()
	if err != nil {
		return "", err
	}
	raw, ok := out.Values["boxes"]
	if !ok && inst.Carried {
		return fmt.Sprintf("%s/%s: its state has no boxes output: its boxes not asked whether %s comes after what they run", slug, ref, p.Version), nil
	}
	boxes, err := plan.BoxesOf(raw)
	if err != nil {
		return "", fmt.Errorf("%s/%s: %w", slug, ref, err)
	}
	hint := "a stopped box: start it"
	if inst.Carried {
		hint = `a stopped box: start it with the tool that made it, or record "power": "off" in the unit's settings`
	}
	for _, name := range sortedBoxes(boxes) {
		if b := boxes[name]; b.Made {
			if err := a.comesAfter(r.ctx, b, p); errors.Is(err, remote.ErrUnreachable) {
				return "", fmt.Errorf("%s/%s: box %s: %w (%s)", slug, ref, name, err, hint)
			} else if err != nil {
				return "", fmt.Errorf("%s/%s: box %s: %w", slug, ref, name, err)
			}
		}
	}
	return "", nil
}

// Adopt takes up the units of a deployment carried from another tool (its record written by hand,
// each such unit marked carried, with no pin): each planned at its product's pin, and refused when
// the plan destroys or replaces anything, or takes away or changes an input an install runs with
// (the installs keep what they were given; a new input passes); applied, it records the pin. The
// install refuses a pin older than the release it runs.
func (a *App) Adopt(ctx context.Context, slug string, drop []string) error {
	dropped := map[string]bool{}
	for _, d := range drop {
		ref, rest, ok1 := strings.Cut(d, ": ")
		addr, k, ok2 := cutLast(rest, ": ")
		if !ok1 || !ok2 || ref == "" || strings.ContainsAny(ref, " /") || addr == "" || !model.ValidInputKey(k) {
			return fmt.Errorf("--drop %q: an install's input as adopt names it, '<unit>: <address>: <KEY>'", d)
		}
		dropped[d] = true
	}
	release, err := a.lock(ctx, slug, "adopt")
	if err != nil {
		return err
	}
	defer release()
	matched := map[string]bool{}
	dep, err := a.Record(ctx, slug)
	if err != nil {
		return err
	}
	carried := map[model.Ref]bool{}
	for _, ref := range dep.Carried() {
		carried[ref] = true
	}
	if len(carried) == 0 {
		return fmt.Errorf("%s holds no unit carried from another tool (\"carried\": true in its record): nothing to adopt", slug)
	}
	if dep.IsDev() {
		return fmt.Errorf("%s was made from a local package directory (--root-dir): no adopt", slug)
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
	if err := r.on(dep.Carried()...); err != nil {
		return err
	}
	if err := r.preflight(); err != nil {
		return err
	}
	// Every carried unit opens at its product's pin from the start, so a unit's wiring and the
	// handoffs it takes read the units still carried; the record gives a unit its pin only once
	// it is applied (put, below).
	for _, ref := range dep.Carried() {
		inst, _ := dep.Get(ref)
		if inst.Pin, err = model.ReadPin(a.Home, dep.Units[ref.Unit].Product); err != nil {
			return err
		}
	}
	if err := r.givable(dep.Carried()...); err != nil {
		return err
	}
	put := func() error {
		var held []*model.Instance
		for ref := range carried {
			if inst, _ := dep.Get(ref); inst.Carried {
				held = append(held, inst)
			}
		}
		pins := make([]*model.Pin, len(held))
		for i, inst := range held {
			pins[i], inst.Pin = inst.Pin, nil
		}
		defer func() {
			for i, inst := range held {
				inst.Pin = pins[i]
			}
		}()
		return r.put()
	}
	refs, err := r.refs(false)
	if err != nil {
		return err
	}
	for _, ref := range refs { // never back: every carried unit asked before any is planned
		if inst, _ := dep.Get(ref); carried[ref] {
			skipped, err := a.orderChecked(r, slug, ref, inst.Pin)
			if err != nil {
				return err
			}
			if skipped != "" {
				ui.Warn("%s", skipped)
			}
		}
	}
	for _, ref := range refs {
		if !carried[ref] {
			continue // taken up already (a run that stopped after it)
		}
		inst, _ := dep.Get(ref)
		pin := inst.Pin
		o, err := r.reopen(ref)
		if err != nil {
			return err
		}
		in, err := r.inputs(o)
		if err != nil {
			return err
		}
		keep := func(p *unit.Planned) error {
			unchecked := map[string]bool{}
			if err := adoptKeeps(slug, ref, p.Plan, dropped, matched, unchecked); err != nil {
				return err
			}
			if u := unmatchedDrops(unchecked, nil); len(u) > 0 { // before the plan is shown and asked
				ui.Warn("%s/%s: inputs known only at the apply, not checked: %s", slug, ref, strings.Join(u, ", "))
			}
			return nil
		}
		if _, err := o.Change(in, unit.PlanOpts{Expect: o.Expect(), Before: keep}, fmt.Sprintf("adopted at %s", pin.Version)); err != nil {
			return err
		}
		// The record is written only now (its stack_ipv6 among it, recorded by inputs): a carried
		// unit's boxes were made by another tool, and an adopt they refuse records nothing.
		inst.Applied, inst.Carried = true, false
		a.recordSources(o)
		if err := put(); err != nil {
			return err
		}
	}
	if unmatched := unmatchedDrops(dropped, matched); len(unmatched) > 0 {
		ui.Warn("%s: --drop %s: no plan of this run took that input away", slug, strings.Join(unmatched, ", "))
	}
	ui.Ok("%s: adopted", slug)
	return nil
}

// ensureProviders installs into the mirror the providers in no registry a root (rel in the
// product's package dir) needs, and writes the CLI configuration OpenTofu takes them with.
func (a *App) ensureProviders(ctx context.Context, dir, rel string) error {
	_, err := a.providersFor(ctx, dir, rel)
	return err
}

// providersFor is ensureProviders, returning the CLI configuration's path ("" with no mirror).
func (a *App) providersFor(ctx context.Context, dir, rel string) (string, error) {
	if a.Mirror == nil {
		return "", nil
	}
	if err := a.Mirror.Ensure(ctx, filepath.Join(dir, filepath.FromSlash(rel))); err != nil {
		return "", err
	}
	p := filepath.Join(a.Cache, "tofu", "cli.tfrc")
	if err := model.WriteFile(p, []byte(mirror.CLIConfig(a.Mirror.Dir)), 0o600); err != nil {
		return "", err
	}
	return p, nil
}

// adoptKeeps refuses an adopt's plan that destroys or replaces anything, or that takes away from an
// install an input its state gives (but one dropped: one the root now gives in secret_inputs_wo,
// which the provider does not give empty) or gives one another value, naming every one in one
// refusal; keys alone, never values. An input is named `<unit>: <address>: <KEY>`, as --drop takes
// it. One known only at the apply cannot be checked at plan: it is recorded in unchecked, which the
// caller warns of. A dropped input taken away is recorded in matched.
func adoptKeeps(slug string, ref model.Ref, p *plan.Plan, dropped, matched, unchecked map[string]bool) error {
	name := func(in plan.Input) string { return ref.String() + ": " + in.String() }
	quoted := func(l []string) string { return "'" + strings.Join(l, "', '") + "'" } // as --drop takes each
	var why []string
	if gone := p.Removed(); len(gone) > 0 {
		sort.Strings(gone)
		why = append(why, "destroys or replaces "+strings.Join(gone, ", ")+" (moved blocks carry the addresses)")
	}
	taken, changed, later, err := p.InputsKept()
	if err != nil {
		return fmt.Errorf("%s/%s: %w", slug, ref, err)
	}
	var left, other []string
	for _, in := range taken {
		if dropped[name(in)] {
			matched[name(in)] = true
			continue
		}
		left = append(left, name(in))
	}
	if len(left) > 0 {
		why = append(why, "takes away (or empties) inputs its installs run with ("+quoted(left)+"), which the provider would give empty")
	}
	for _, in := range changed {
		other = append(other, name(in))
	}
	if len(other) > 0 {
		why = append(why, "gives inputs its installs run with another value ("+quoted(other)+")")
	}
	for _, in := range later {
		unchecked[name(in)] = true
	}
	if len(why) == 0 {
		return nil
	}
	fix := "fix the carried record's settings (its deployment.json) by hand until the plan keeps everything"
	if len(left) > 0 {
		fix += "; --drop '<unit>: <address>: <KEY>' lets an input the root now gives in secret_inputs_wo go"
	}
	return fmt.Errorf("%s/%s: adopting it %s: refused (%s)", slug, ref, strings.Join(why, "; it "), fix)
}

// unmatchedDrops is each --drop no plan took away, sorted.
func unmatchedDrops(dropped, matched map[string]bool) []string {
	var out []string
	for d := range dropped {
		if !matched[d] {
			out = append(out, d)
		}
	}
	sort.Strings(out)
	return out
}

// cutLast is s cut at the last sep (an address may hold one; a key never does).
func cutLast(s, sep string) (string, string, bool) {
	i := strings.LastIndex(s, sep)
	if i < 0 {
		return s, "", false
	}
	return s[:i], s[i+len(sep):], true
}
