package app

import (
	"context"
	"errors"
	"fmt"
	"io"
	"regexp"
	"sort"
	"strings"
	"time"

	"filippo.io/age"

	"github.com/norvexlabs/stowage-deploy/internal/backup"
	"github.com/norvexlabs/stowage-deploy/internal/env"
	"github.com/norvexlabs/stowage-deploy/internal/model"
	"github.com/norvexlabs/stowage-deploy/internal/operator"
	"github.com/norvexlabs/stowage-deploy/internal/plan"
	"github.com/norvexlabs/stowage-deploy/internal/remote"
	"github.com/norvexlabs/stowage-deploy/internal/spool"
	"github.com/norvexlabs/stowage-deploy/internal/store"
	"github.com/norvexlabs/stowage-deploy/internal/tofu"
	"github.com/norvexlabs/stowage-deploy/internal/ui"
	"github.com/norvexlabs/stowage-deploy/internal/unit"
)

// shellQuote is s as one sh word.
func shellQuote(s string) string { return unit.ShellQuote(s) }

// onBox runs a descriptor's command on a box with sudo: its KEY=VALUE lines.
func (a *App) onBox(ctx context.Context, b plan.Box, cmd string) (map[string]string, error) {
	cctx, cancel := context.WithTimeout(ctx, 2*time.Minute)
	defer cancel()
	res, err := a.Remote.Run(cctx, a.target(b), "sudo sh -c "+shellQuote(cmd), nil)
	if err != nil {
		return nil, err
	}
	if res.Code != 0 {
		return nil, fmt.Errorf("%s exited %d: %s", cmd, res.Code, strings.TrimSpace(res.Stderr))
	}
	return backup.KeyValues(string(res.Stdout)), nil
}

// identity is a box's identity, as its descriptor's command prints it (none without one).
func (r *run) identity(o *Opened, name string, b plan.Box) (map[string]string, error) {
	cmd, ok := o.Descriptor.Identity[name]
	if !ok {
		return nil, nil
	}
	id, err := r.a.onBox(r.ctx, b, cmd)
	if err != nil {
		return nil, fmt.Errorf("%s: box %s's identity: %w", o.Name(), name, err)
	}
	return id, nil
}

// BackupOpts is what backup is given.
type BackupOpts struct {
	All bool
	// NewIdentity records a box whose identity changed on purpose, over the sets of the one it was.
	NewIdentity bool
}

// Backup seals the operator's files, then takes one set per deployment: every made box of every
// unit backed up over SSH (`backup run --output - --json`, its sha256 checked, encrypted to the
// backup identity and the operators), its secrets export stored, its identity recorded; set.json
// written last. A deployment that fails is named and the others backed up all the same; with
// --all, one with a unit powered off is skipped and named (a daily run backs up what runs), and one
// a restore holds under way is skipped and counted failed (it goes without its backups).
func (a *App) Backup(ctx context.Context, slugs []string, o BackupOpts) error {
	if err := targetArgs(slugs, o.All); err != nil {
		return err
	}
	// Once for every deployment named, before any is backed up.
	if err := tofu.Look(); err != nil {
		return err
	}
	var failed []string
	if err := a.SealOperator(ctx); err != nil {
		ui.Fail("%v", err)
		failed = append(failed, "the operator's files")
	}
	// A deployment a restore holds goes without its backups: --all skips it, and fails for it.
	slugs, held, err := a.targets(ctx, slugs, o.All)
	failed = append(failed, held...)
	if err != nil {
		if len(failed) > 0 {
			return fmt.Errorf("%w; not backed up: %s", err, strings.Join(failed, ", "))
		}
		return err
	}
	var done []string
	for _, slug := range slugs {
		t, skipped, err := a.backupOne(ctx, slug, o)
		switch {
		case skipped != "":
			ui.Say("%s: %s, not backed up", slug, skipped)
		case err != nil:
			ui.Fail("%s: not backed up: %v", slug, err)
			failed = append(failed, slug)
		default:
			done = append(done, slug+" ("+t+")")
		}
	}
	if len(done) > 0 {
		ui.Ok("backed up: %s", strings.Join(done, ", "))
	}
	if len(failed) > 0 {
		return fmt.Errorf("not backed up: %s", strings.Join(failed, ", "))
	}
	return nil
}

// backupOne takes one deployment's set, its lock held: its time, or why it was skipped.
func (a *App) backupOne(ctx context.Context, slug string, o BackupOpts) (string, string, error) {
	release, err := a.lock(ctx, slug, "backup")
	if err != nil {
		return "", "", err
	}
	defer release()
	return a.backupLocked(ctx, slug, o)
}

// backupLocked is backupOne by a run holding the deployment's lock (upgrade's backup first).
func (a *App) backupLocked(ctx context.Context, slug string, o BackupOpts) (_ string, _ string, err error) {
	dep, err := a.Settled(ctx, slug)
	if err != nil {
		return "", "", err
	}
	stack, err := a.Stack(dep.Stack)
	if err != nil {
		return "", "", err
	}
	r := a.newRun(ctx, dep, stack)
	defer r.close()
	refs, err := r.refs(false)
	if err != nil {
		return "", "", err
	}
	for _, ref := range refs {
		inst, _ := dep.Get(ref)
		if !inst.Applied {
			return "", "", fmt.Errorf("%s was never made whole", ref)
		}
		if p, _ := inst.Settings["power"].(string); p == "off" {
			if o.All {
				return "", ref.String() + " powered off", nil
			}
			return "", "", fmt.Errorf("%s is powered off: start it first", ref)
		}
		if inst.Settings["restore_pending"] == true {
			return "", "", fmt.Errorf("%s is pending its restore: restore %s first", ref, slug)
		}
	}
	a.warnClassic() // a backup set is sealed for AGE_RECIPIENTS too
	_, recips, err := a.keys().BackupRecipients(ctx)
	if err != nil {
		return "", "", err
	}
	prev, err := a.latestSet(ctx, slug)
	if err != nil {
		return "", "", fmt.Errorf("its latest set, to compare its boxes' identities: %w", err)
	}
	t := backup.NewTime()
	// The set's time is this run's alone: another backup of the deployment started in the same
	// second would write into its set.
	if err := a.Store.PutNew(ctx, a.Layout.Claim(slug, t), []byte(t)); errors.Is(err, store.ErrExists) {
		return "", "", fmt.Errorf("another backup of %s started this second (set %s): run it again", slug, t)
	} else if err != nil {
		return "", "", err
	}
	var wrote []string // the objects this run stored
	defer func() {
		if err != nil { // what this run stored is no set: removed, and the second free again
			err = a.unstore(ctx, err, wrote, a.Layout.Claim(slug, t))
		}
	}()
	set := &backup.Set{Time: t, Units: map[string]*backup.Unit{}}
	for _, ref := range refs {
		op, err := r.open(ref)
		if err != nil {
			return "", "", err
		}
		boxes, _, err := r.boxes(ref)
		if err != nil {
			return "", "", err
		}
		u := &backup.Unit{Product: dep.Units[ref.Unit].Product, Pin: op.Instance.Pin, Boxes: map[string]*backup.Box{}}
		for _, name := range sortedBoxes(boxes) {
			b := boxes[name]
			if !b.Made {
				continue
			}
			id, err := r.identity(op, name, b)
			if err != nil {
				return "", "", err
			}
			if prev != nil && !o.NewIdentity {
				if pu := prev.Units[ref.String()]; pu != nil && pu.Boxes[name] != nil && pu.Boxes[name].Identity != nil && !sameIdentity(pu.Boxes[name].Identity, id) {
					return "", "", fmt.Errorf("%s: box %s is not the box its sets are of (its identity changed since %s): not backed up; if it changed on purpose: backup --new-identity %s", ref, name, prev.Time, slug)
				}
			}
			bx, err := r.backupBox(ref, name, b, recips, t, &wrote)
			if err != nil {
				return "", "", err
			}
			bx.Identity = id
			u.Boxes[name] = bx
		}
		if len(u.Boxes) > 0 {
			set.Units[ref.String()] = u
		}
	}
	if len(set.Units) == 0 {
		return "", "", fmt.Errorf("no made box to back up")
	}
	js := set.Marshal()
	// The description last: a set without it is no set (a run cut off). A write that failed may
	// have stored it all the same: removed with the rest.
	wrote = append(wrote, a.Layout.Set(slug, t))
	if err := a.Store.Put(ctx, a.Layout.Set(slug, t), js); err != nil {
		return "", "", err
	}
	return t, "", nil
}

// backupBox streams one box's backup into the store, checked, and stores its secrets export: each
// key stored added to wrote.
func (r *run) backupBox(ref model.Ref, name string, b plan.Box, recips []string, t string, wrote *[]string) (*backup.Box, error) {
	var rflags string
	for _, rc := range recips {
		rflags += " --recipient " + rc
	}
	// The archive passes through a spool file, hashed as it comes: never whole in memory.
	f, err := spool.New(spool.Dir(r.a.Cache))
	if err != nil {
		return nil, err
	}
	defer f.Close()
	// The box writes its whole backup before it sends it: BoxWork for its first byte, then no
	// StreamIdle without one.
	work, idle := positive(r.a.BoxWork), positive(r.a.StreamIdle)
	ctx, g, stop := watchIdle(r.ctx, work, "the box sent no byte of its backup within "+work.String())
	defer stop()
	ui.Say("%s/%s: backing up box %s", r.dep.Slug, ref, name)
	out := g.Writer(f, idle, "no byte of the box's backup moved for "+idle.String())
	res, err := r.a.Remote.Stream(ctx, r.a.target(b), "sudo "+b.ShortName+"-stow backup run --output - --json"+rflags, nil, out)
	if err != nil {
		return nil, fmt.Errorf("box %s: %w", name, g.explain(err))
	}
	if res.Code != 0 {
		return nil, fmt.Errorf("box %s: backup run exited %d: %s", name, res.Code, strings.TrimSpace(res.Stderr))
	}
	info, err := backup.ParseInfo(res.Stderr)
	if err != nil {
		return nil, fmt.Errorf("box %s: %w", name, err)
	}
	// The box's own sha256 of what it wrote, required: a stream cut at an entry boundary is a
	// well-formed tar, and only this tells it from the whole.
	if f.SHA256() != info.SHA256 {
		return nil, fmt.Errorf("box %s: the backup pulled differs from what the box wrote (sha256)", name)
	}
	if _, err := backup.Objects(f.Reader(), nil); err != nil {
		return nil, fmt.Errorf("box %s: the backup run wrote no archive of age objects: %w", name, err)
	}
	key := r.a.Layout.Backup(r.dep.Slug, t, ref.String(), name)
	*wrote = append(*wrote, key) // a failed upload may leave part of it
	if err := r.a.Store.PutFrom(r.ctx, key, f.Reader(), f.Size()); err != nil {
		return nil, err
	}
	var oflags string
	for _, rc := range env.List(r.a.Env.Get("AGE_RECIPIENTS")) {
		oflags += " --recipient " + rc
	}
	ex, err := r.a.Remote.Run(r.ctx, r.a.target(b), "sudo "+b.ShortName+"-stow secrets export -o -"+oflags, nil)
	if err != nil {
		return nil, err
	}
	if ex.Code != 0 || !operator.IsAge(ex.Stdout) {
		return nil, fmt.Errorf("box %s: its secrets export is no age file (exit %d)", name, ex.Code)
	}
	key = r.a.Layout.Export(r.dep.Slug, t, ref.String(), name)
	*wrote = append(*wrote, key)
	if err := r.a.Store.Put(r.ctx, key, ex.Stdout); err != nil {
		return nil, err
	}
	return &backup.Box{Object: info.Object, SHA256: info.SHA256, Release: info.Release.Version}, nil
}

func sameIdentity(a, b map[string]string) bool {
	if len(a) != len(b) {
		return false
	}
	for k, v := range a {
		if b[k] != v {
			return false
		}
	}
	return true
}

// unstoreTimeout bounds a failed run's cleanup: it runs past an interrupt, so never unbounded.
var unstoreTimeout = 2 * time.Minute

// unstore removes what a failed run stored, every version of each (a versioned bucket keeps a
// deleted object's bytes), then its claim, within unstoreTimeout; it returns the run's error. A
// key whose purge failed may still be there: each is named, and the claim is kept (no run takes
// that set's time while they are), for the operator to look and remove them by hand.
func (a *App) unstore(ctx context.Context, failed error, keys []string, claim string) error {
	ctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), unstoreTimeout)
	defer cancel()
	var left []string
	for _, k := range keys {
		if a.Store.Purge(ctx, k) != nil {
			left = append(left, k)
		}
	}
	if len(left) > 0 {
		return fmt.Errorf("%w; these may still be in the store, unremoved (they are no set; its claim %s is kept until they are removed by hand): %s", failed, claim, strings.Join(left, ", "))
	}
	if a.Store.Delete(ctx, claim) != nil {
		return fmt.Errorf("%w; its claim %s is left (remove it by hand to free that second)", failed, claim)
	}
	return failed
}

// latestSet is a deployment's latest set (nil and no error: none).
func (a *App) latestSet(ctx context.Context, slug string) (*backup.Set, error) {
	keys, err := a.Store.List(ctx, a.Layout.Backups(slug))
	if err != nil {
		return nil, err
	}
	times := backup.Times(a.Layout.Backups(slug), keys)
	if len(times) == 0 {
		return nil, nil
	}
	return a.set(ctx, slug, times[len(times)-1])
}

func (a *App) set(ctx context.Context, slug, t string) (*backup.Set, error) {
	if err := backup.ValidTime(t); err != nil {
		return nil, err
	}
	key := a.Layout.Set(slug, t)
	b, err := a.Store.Get(ctx, key)
	if errors.Is(err, store.ErrNotFound) {
		return nil, fmt.Errorf("%s has no set %s", slug, t)
	}
	if err != nil {
		return nil, err
	}
	return backup.Parse(key, b)
}

// RestoreOpts is what restore is given.
type RestoreOpts struct {
	// Set is the set's time (none: the latest, or the one a restore under way restores from).
	Set string
	// Partial restores the units and boxes the set holds, leaving made boxes it lacks as they are.
	Partial bool
	// Unrecorded is the operator's word for the backups their boxes find no proof of (restoreBox).
	Unrecorded bool
}

// Restore makes a deployment's boxes again as themselves from a set: everything checked first
// (the set's units are the deployment's, of the same products, its boxes in their units; a made
// box the set lacks refused unless Partial; each backup's sha256 and objects opened with the
// backup identity; each export opened with the operator's key and marked an export; each unit's
// restore plan checked against contract rule 7, its wired values those of its upstream units now);
// then, per
// unit in order, its protection lifted (an apply that changes nothing else), every remake address
// of its boxes in the set replaced at the set's release from their exports with restore_pending (a
// restore plan destroys nothing outside that list: contract rule 7), each box's backup restored
// (`restore --input -`), its identity compared with the set's, and an ordinary apply with
// restore_pending false. The restore under way is recorded: run again, it skips the units done.
func (a *App) Restore(ctx context.Context, slug string, o RestoreOpts) error {
	release, err := a.lock(ctx, slug, "restore")
	if err != nil {
		return err
	}
	defer release()
	dep, err := a.Deployment(ctx, slug)
	if err != nil {
		return err
	}
	if dep.Removing != nil {
		_, err := settled(dep)
		return err
	}
	if dep.IsDev() {
		return fmt.Errorf("%s was made from a local package directory (--root-dir): no restore", slug)
	}
	stack, err := a.Stack(dep.Stack)
	if err != nil {
		return err
	}
	mustHold := "" // the unit a set that was not its boxes' own left pending
	if p := dep.Restore; p != nil {
		switch {
		case p.NotItself != "" && !p.Create && o.Set != "" && o.Set != p.Set:
			mustHold = p.NotItself
			// Another set, in place of the one that was not the boxes' own: begun afresh.
			dep.Restore = nil
		case p.Create || p.NotItself != "" || (o.Set != "" && o.Set != p.Set):
			_, err := settled(dep)
			return err
		default:
			o.Set = p.Set // the restore under way
		}
	}
	var set *backup.Set
	switch {
	case o.Set != "":
		set, err = a.set(ctx, slug, o.Set)
	default:
		set, err = a.latestSet(ctx, slug)
		if err == nil && set == nil {
			err = fmt.Errorf("%s has no backup set (stowage-deploy backup %s)", slug, slug)
		}
	}
	if err != nil {
		return err
	}
	partial := o.Partial || (dep.Restore != nil && dep.Restore.Partial)
	r := a.newRun(ctx, dep, stack)
	r.takenUpBy(takeUp(slug, &model.Restore{Set: set.Time, Partial: partial}), o.Unrecorded)
	defer r.close()
	if err := r.kept(); err != nil {
		return err
	}
	r.sealing()
	refs, err := r.refs(false)
	if err != nil {
		return err
	}
	var restored []model.Ref // the units it makes again, those done already left out
	for _, ref := range refs {
		if set.Units[ref.String()] != nil && (dep.Restore == nil || !containsStr(dep.Restore.Done, ref.String())) {
			restored = append(restored, ref)
		}
	}
	if err := r.on(restored...); err != nil {
		return err
	}
	if mustHold != "" {
		// That unit is pending its restore: the set holds its every made box, --partial or not.
		ref, err := model.ParseRef(mustHold)
		if err != nil {
			return err
		}
		cur, _, err := r.boxes(ref)
		if err != nil {
			return err
		}
		su := set.Units[mustHold]
		for _, b := range sortedBoxes(cur) {
			if cur[b].Made && (su == nil || su.Boxes[b] == nil) {
				return fmt.Errorf("%s: set %s holds no backup of %s's box %s, which is pending its restore: name a set holding it", slug, set.Time, mustHold, b)
			}
		}
	}
	// The set against the deployment, before anything changes.
	var missing []string
	for _, ref := range sortedNames(set.Units) {
		u := set.Units[ref]
		found := false
		for _, dr := range refs {
			if dr.String() == ref {
				found = true
				if p := dep.Units[dr.Unit].Product; p != u.Product {
					return fmt.Errorf("%s: unit %s is of %s; set %s holds it of %s", slug, ref, p, set.Time, u.Product)
				}
				cur, _, err := r.boxes(dr)
				if err != nil {
					return err
				}
				uo, err := r.open(dr)
				if err != nil {
					return err
				}
				if !uo.Declares("secrets_export") || !uo.Declares("restore_pending") {
					return fmt.Errorf("%s: unit %s's root takes no secrets_export or restore_pending: it cannot be made again from its exports (contract rules 3 and 7)", slug, ref)
				}
				for _, name := range sortedNames(u.Boxes) {
					if _, ok := cur[name]; !ok {
						return fmt.Errorf("%s: set %s holds box %s of %s, which the unit has no more", slug, set.Time, name, ref)
					}
				}
			}
		}
		if !found {
			return fmt.Errorf("%s: set %s holds unit %s, which the deployment has no more", slug, set.Time, ref)
		}
	}
	for _, ref := range refs {
		cur, _, err := r.boxes(ref)
		if err != nil {
			return err
		}
		for _, name := range sortedBoxes(cur) {
			if !cur[name].Made {
				continue
			}
			if u := set.Units[ref.String()]; u == nil || u.Boxes[name] == nil {
				missing = append(missing, ref.String()+"/"+name)
			}
		}
	}
	if len(missing) > 0 && !partial {
		return fmt.Errorf("%s: set %s holds no backup of %s: a restore would leave them as they are (--partial restores the rest alone)", slug, set.Time, strings.Join(missing, ", "))
	}
	boxes, err := a.setBoxes(ctx, slug, set)
	if err != nil {
		return err
	}
	defer closeSet(boxes)
	if err := r.provable(set, boxes); err != nil {
		return err
	}
	if err := r.preflight(); err != nil {
		return err
	}
	if err := r.givable(restored...); err != nil {
		return err
	}
	// Contract rule 7 checked on every unit's restore plan before anything is lifted or recorded:
	// a plan that would destroy outside its replace list stops the restore with nothing changed.
	for _, ref := range refs {
		su, ok := set.Units[ref.String()]
		if !ok || (dep.Restore != nil && (containsStr(dep.Restore.Done, ref.String()) || containsStr(dep.Restore.Restored, ref.String()))) {
			continue
		}
		if err := r.checkRestore(ref, su, boxes[ref.String()]); err != nil {
			return err
		}
	}
	if dep.Restore == nil {
		dep.Restore = &model.Restore{Set: set.Time, Partial: partial}
		if err := r.put(); err != nil {
			return err
		}
	}
	for _, ref := range refs {
		su, ok := set.Units[ref.String()]
		if !ok {
			continue
		}
		if containsStr(dep.Restore.Done, ref.String()) {
			ui.Say("%s/%s: restored from set %s already", slug, ref, set.Time)
			continue
		}
		if !containsStr(dep.Restore.Restored, ref.String()) {
			if err := r.remakeFromExports(ref, su, boxes[ref.String()]); err != nil {
				return err
			}
		}
		if err := r.finishRestore(ref, su, boxes[ref.String()]); err != nil {
			return err
		}
	}
	dep.Restore = nil
	if err := r.put(); err != nil {
		return err
	}
	a.sealAfter(ctx)
	return nil
}

func containsStr(l []string, s string) bool {
	for _, x := range l {
		if x == s {
			return true
		}
	}
	return false
}

// errNotItself is a box restored that is not the box its set is of.
var errNotItself = errors.New("not as itself")

// setBox is one box of a set, checked: its backup, the backup identity it opens with, and its
// secrets export opened.
type setBox struct {
	archive *spool.File
	id      *operator.BackupKey
	export  string
	// unproven is why the box made from the export will find no proof of the backup, as the set shows
	// it ("": it shows none missing), and vouched the operator's yes to it (provable).
	unproven string
	vouched  bool
}

// closeSet frees the spool files of a set's boxes (setBoxes').
func closeSet(boxes map[string]map[string]*setBox) {
	for _, u := range boxes {
		for _, b := range u {
			if b.archive != nil {
				b.archive.Close()
			}
		}
	}
}

// setBoxes is every box of a set, checked before anything changes: each backup's sha256 and
// objects opened with a backup identity (the current one, or one a recipient's removal retired:
// the first its first object opens with), each export opened with the operator's key and marked an
// export. Each backup is kept in a spool file (closeSet frees them), checked as it comes from the
// store: never whole in memory.
func (a *App) setBoxes(ctx context.Context, slug string, set *backup.Set) (_ map[string]map[string]*setBox, err error) {
	keys := a.keys()
	bids, err := keys.BackupIdentities(ctx)
	if err != nil {
		return nil, err
	}
	ids, err := keys.Identities()
	if err != nil {
		return nil, err
	}
	boxes := map[string]map[string]*setBox{}
	defer func() {
		if err != nil {
			closeSet(boxes)
		}
	}()
	for _, ref := range sortedNames(set.Units) {
		u := set.Units[ref]
		boxes[ref] = map[string]*setBox{}
		for _, name := range sortedNames(u.Boxes) {
			b := u.Boxes[name]
			k := a.Layout.Backup(slug, set.Time, ref, name)
			archive, err := spool.New(spool.Dir(a.Cache))
			if err != nil {
				return nil, err
			}
			boxes[ref][name] = &setBox{archive: archive}
			if err := a.Store.GetTo(ctx, k, archive); err != nil {
				return nil, fmt.Errorf("%s: %w", k, err)
			}
			if archive.SHA256() != b.SHA256 {
				return nil, fmt.Errorf("%s differs from its set's description (sha256)", k)
			}
			id, objects, err := openingIdentity(archive, bids)
			if err != nil {
				return nil, fmt.Errorf("%s: %w", k, err)
			}
			boxes[ref][name].id = id
			sealed, err := a.Store.Get(ctx, a.Layout.Export(slug, set.Time, ref, name))
			if err != nil {
				return nil, fmt.Errorf("%s/%s: box %s's secrets export: %w", slug, ref, name, err)
			}
			plain, err := operator.Open(sealed, ids)
			if err != nil {
				return nil, fmt.Errorf("%s/%s: box %s's secrets export is not for this operator's key: %w", slug, ref, name, err)
			}
			if !backup.IsExport(plain) {
				return nil, fmt.Errorf("%s/%s: box %s's secrets export carries no export: true: restore it by hand", slug, ref, name)
			}
			boxes[ref][name].export = string(plain)
			if _, ok := backup.ExportSecret(plain, backup.Key); !ok {
				boxes[ref][name].unproven = "its secrets export holds no " + backup.Key + ", the key a seal is proven with"
			}
			if !backup.Sealed(objects) {
				boxes[ref][name].unproven = "it has no seal"
			}
		}
	}
	return boxes, nil
}

// openingIdentity is the backup identity of bids that opens archive's every object: the first its
// first object opens with (one backup run encrypts every object to the same identity); and the objects'
// names.
func openingIdentity(archive *spool.File, bids []*operator.BackupKey) (*operator.BackupKey, []string, error) {
	for i, id := range bids {
		objects, err := backup.Objects(archive.Reader(), id)
		var miss *age.NoIdentityMatchError
		if errors.As(err, &miss) && i < len(bids)-1 {
			continue // another identity's: the next tried
		}
		if errors.As(err, &miss) {
			return nil, nil, fmt.Errorf("%w (no backup identity the store keeps opens it: the current one and %d retired)", err, len(bids)-1)
		}
		if err != nil {
			return nil, nil, err
		}
		return id, objects, nil
	}
	return nil, nil, fmt.Errorf("no backup identity")
}

// exportsOf is a unit's secrets_export: each box's export by name.
func exportsOf(boxes map[string]*setBox) map[string]any {
	out := map[string]any{}
	for name, b := range boxes {
		out[name] = b.export
	}
	return out
}

// remakeFromExports is a made unit's boxes made again: its protection lifted
// (liftAlone), then every remake address of the set's boxes replaced at the set's release from their exports, pending the
// restore (recorded first, so a run taken up keeps it so).
func (r *run) remakeFromExports(ref model.Ref, su *backup.Unit, boxes map[string]*setBox) error {
	inst, _ := r.dep.Get(ref)
	o, err := r.open(ref)
	if err != nil {
		return err
	}
	cur, _, err := r.boxes(ref)
	if err != nil {
		return err
	}
	if !(inst.Settings["restore_pending"] == true) {
		if err := r.liftAlone(o); err != nil {
			return err
		}
	}
	var replace []string
	for _, name := range sortedNames(su.Boxes) {
		replace = append(replace, cur[name].Remake...)
	}
	inst.Pin = su.Pin
	inst.Settings["restore_pending"] = true
	// Made again running, a stopped unit's too: its backups reach its boxes over SSH.
	inst.Settings["power"] = "on"
	if err := r.put(); err != nil {
		return err
	}
	if o, err = r.reopen(ref); err != nil {
		return err
	}
	// The secrets its options take from the exports, as the boxes made from them hold them.
	if err := keptByOne(o); err != nil {
		return err
	}
	files, vars, err := r.a.exportFiles(o, boxes)
	if err != nil {
		return err
	}
	for p, c := range files {
		if err := model.WriteFile(p, []byte(c), 0o600); err != nil {
			return fmt.Errorf("an operator file: %w", err)
		}
	}
	if len(vars) > 0 {
		for _, v := range vars {
			o.Instance.Kept = addOnce(o.Instance.Kept, v)
		}
		if err := r.put(); err != nil {
			return err
		}
	}
	in, err := r.inputs(o)
	if err != nil {
		return err
	}
	in["deletion_protection"] = unit.Value{V: false}
	in["secrets_export"] = unit.Value{V: exportsOf(boxes), Secret: true, Required: true}
	in["restore_pending"] = unit.Value{V: true, Required: true}
	if _, err := o.Change(in, unit.PlanOpts{Kind: plan.Restore, Expect: o.Expect(), Replace: replace}, "made again from its exports"); err != nil {
		return fmt.Errorf("%w — run %s again", err, r.again)
	}
	delete(r.state, ref.String())
	return nil
}

// liftAlone lifts a unit's protection by an apply of the whole unit, unrefreshed (a lost box answers
// nothing), that changes the protection and nothing else. It gives the SSH sources recorded at the last
// apply, else .env's: those the state holds when an apply failed after it gave them.
func (r *run) liftAlone(o *Opened) error {
	in, err := r.lifted(o)
	if err != nil {
		return err
	}
	var more error
	opts := unit.PlanOpts{Expect: o.Expect(), NoRefresh: true, Before: func(p *unit.Planned) error {
		more = p.Plan.LiftOnly()
		return more
	}}
	env := in["ssh_sources"]
	if src, ok := o.Instance.Settings["ssh_sources"]; ok && o.Declares("ssh_sources") && !sameJSON(src, env.V) {
		in["ssh_sources"] = unit.Value{V: src}
		if _, err := o.Change(in, opts, "its protection lifted"); err == nil || more == nil {
			return err
		}
		in["ssh_sources"] = env
	}
	_, err = o.Change(in, opts, "its protection lifted")
	return err
}

// finishRestore ends a unit's restore once its boxes are made from their exports: each box given
// its backup and its identity compared with the set's, the unit recorded restored and no longer
// pending, then applied as usual (the run's exports given no more). Taken up after its boxes were
// restored, it runs the last apply alone.
func (r *run) finishRestore(ref model.Ref, su *backup.Unit, boxes map[string]*setBox) error {
	p := r.dep.Restore
	inst, _ := r.dep.Get(ref)
	if !containsStr(p.Restored, ref.String()) {
		o, err := r.open(ref)
		if err != nil {
			return err
		}
		made, _, err := r.boxes(ref)
		if err != nil {
			return err
		}
		for _, name := range sortedNames(su.Boxes) {
			b := made[name]
			if err := r.restoreBox(ref, name, b, boxes[name]); err != nil {
				return err
			}
			got, err := r.identity(o, name, b)
			if err != nil {
				return err
			}
			if want := su.Boxes[name].Identity; want != nil && !sameIdentity(want, got) {
				// A run again would restore it the same: the set is another box's.
				p.NotItself = ref.String() // the set is never restored again: another one is
				if err := r.put(); err != nil {
					return err
				}
				return fmt.Errorf("%s/%s: box %s restored, but %w: its identity is not the set's %s: %s", r.dep.Slug, ref, name, errNotItself, p.Set, takeUp(r.dep.Slug, p))
			}
		}
		p.Restored = addOnce(p.Restored, ref.String())
	}
	inst.Settings["restore_pending"] = false
	if x := r.extra[ref.String()]; x != nil {
		delete(x, "secrets_export")
	}
	if err := r.put(); err != nil {
		return err
	}
	if err := r.apply(ref, "restored"); err != nil {
		return fmt.Errorf("%w — the backups are restored: run %s again", err, r.again)
	}
	p.Done = addOnce(p.Done, ref.String())
	p.Restored = without(p.Restored, ref.String())
	if err := r.put(); err != nil {
		return err
	}
	ui.Ok("%s/%s: restored as itself from set %s", r.dep.Slug, ref, p.Set)
	return nil
}

func without(l []string, s string) []string {
	var out []string
	for _, x := range l {
		if x != s {
			out = append(out, x)
		}
	}
	return out
}

// checkRestore plans ref's restore as the restore will (at the set's release, from the exports,
// its remake addresses replaced) and checks it, applying nothing and recording nothing: the
// instance's pin is the set's for this plan alone.
func (r *run) checkRestore(ref model.Ref, su *backup.Unit, boxes map[string]*setBox) error {
	inst, err := r.dep.Get(ref)
	if err != nil {
		return err
	}
	cur, _, err := r.boxes(ref)
	if err != nil {
		return err
	}
	var replace []string
	for _, name := range sortedNames(su.Boxes) {
		replace = append(replace, cur[name].Remake...)
	}
	pin := inst.Pin
	inst.Pin = su.Pin
	defer func() {
		inst.Pin = pin
		delete(r.opened, ref.String())
		delete(r.state, ref.String())
	}()
	o, err := r.reopen(ref)
	if err != nil {
		return fmt.Errorf("%w — nothing was changed", err)
	}
	// What remakeFromExports refuses at the set's release, refused before anything changes.
	if err := keptByOne(o); err != nil {
		return fmt.Errorf("%w — nothing was changed", err)
	}
	if _, _, err := r.a.exportFiles(o, boxes); err != nil {
		return fmt.Errorf("%w — nothing was changed", err)
	}
	in, err := r.inputs(o)
	if err != nil {
		return fmt.Errorf("%w — nothing was changed", err)
	}
	in["deletion_protection"] = unit.Value{V: false}
	in["power"] = unit.Value{V: "on"} // as the restore applies it (remakeFromExports)
	in["secrets_export"] = unit.Value{V: exportsOf(boxes), Secret: true, Required: true}
	in["restore_pending"] = unit.Value{V: true, Required: true}
	p, err := o.Plan(in, unit.PlanOpts{Kind: plan.Restore, Expect: o.Expect(), Replace: replace})
	if err != nil {
		return fmt.Errorf("%w — nothing was changed", err)
	}
	p.Discard()
	return nil
}

// reopen opens ref again (its pin moved: another release's root).
func (r *run) reopen(ref model.Ref) (*Opened, error) {
	delete(r.opened, ref.String())
	delete(r.state, ref.String())
	return r.open(ref)
}

// restoreBox gives a box its backup, its proof required (the seal, which a box made from its export
// reads). Only a backup the box says nothing proves (unprovenWhy) is given again unchecked
// (--unrecorded), once the operator vouched for it: before anything changed when the set showed it
// (provable), by the run's --unrecorded, else asked now, of what only the box knows (another key's
// seal). Any other failure is reported as it is.
func (r *run) restoreBox(ref model.Ref, name string, b plan.Box, sb *setBox) error {
	ui.Say("%s/%s: restoring box %s", r.dep.Slug, ref, name)
	res, err := r.giveBackup(b, sb.id, sb.archive, false)
	if err != nil {
		return err
	}
	if why := unprovenWhy(res.Code, res.Stderr); why != "" {
		if !r.unrecorded && !sb.vouched {
			at := fmt.Sprintf("%s/%s: nothing proves box %s's backup", r.dep.Slug, ref, name)
			if err := r.vouch(at+" ("+why+"): not restored", at+": "+why, r.again+" --unrecorded"); err != nil {
				return err
			}
		}
		ui.Warn("%s/%s: restoring box %s unchecked (--unrecorded): %s", r.dep.Slug, ref, name, why)
		if res, err = r.giveBackup(b, sb.id, sb.archive, true); err != nil {
			return err
		}
	}
	if res.Code != 0 {
		return fmt.Errorf("%s/%s: box %s: restore exited %d: %s", r.dep.Slug, ref, name, res.Code, strings.TrimSpace(res.Stderr))
	}
	return nil
}

// giveBackup runs the box's restore on its backup once: the backup identity on the box for that
// command alone (root-only, removed when it ends however it ends, never on a command line), identity
// and archive in one stream, the key's line first, the archive read from its spool file. The stream is
// stopped when no byte of it moves for StreamIdle, and the box given BoxWork to restore once it is
// sent. unrecorded has it load a backup nothing proves.
func (r *run) giveBackup(b plan.Box, id *operator.BackupKey, archive *spool.File, unrecorded bool) (remote.Result, error) {
	const keyFile = "/run/stowage-deploy-restore.key"
	flag := ""
	if unrecorded {
		flag = " --unrecorded"
	}
	script := fmt.Sprintf(`sudo sh -c 'umask 077; trap "rm -f %[1]s" EXIT HUP INT TERM; IFS= read -r k && printf "%%s\n" "$k" > %[1]s && unset k && %[2]s-stow restore --input - --identity %[1]s --yes%[3]s'`, keyFile, b.ShortName, flag)
	work, idle := positive(r.a.BoxWork), positive(r.a.StreamIdle)
	ctx, g, stop := watchIdle(r.ctx, idle, "no byte of the box's restore moved for "+idle.String())
	defer stop()
	payload := g.Reader(io.MultiReader(strings.NewReader(id.Secret+"\n"), archive.Reader()), work, "the box did not end its restore within "+work.String()+" of its archive")
	res, err := r.a.Remote.Stream(ctx, r.a.target(b), script, payload, nil)
	if err = g.explain(err); err != nil {
		return res, fmt.Errorf("%w — it is made, pending its restore: run %s again once the box answers", err, r.again)
	}
	return res, nil
}

// provable asks, before anything is lifted, replaced or made, whether to restore unchecked the backups
// the set shows no proof of (setBox.unproven), once, naming every box concerned: the run's --unrecorded
// says yes. The units whose backups are restored already are left out. Such a box is a new install, made
// from its export: it holds no record of the backup, so nothing else proves it. The yes is this run's,
// not recorded: a run that takes it up without --unrecorded asks again.
func (r *run) provable(set *backup.Set, boxes map[string]map[string]*setBox) error {
	var found []*setBox
	var names []string
	for _, ref := range sortedNames(boxes) {
		if p := r.dep.Restore; p != nil && (containsStr(p.Done, ref) || containsStr(p.Restored, ref)) {
			continue
		}
		for _, name := range sortedNames(boxes[ref]) {
			if b := boxes[ref][name]; b.unproven != "" {
				found = append(found, b)
				names = append(names, ref+"/"+name+" ("+b.unproven+")")
			}
		}
	}
	if len(found) == 0 || r.unrecorded {
		return nil
	}
	what := fmt.Sprintf("%s: nothing proves these backups of set %s: %s", r.dep.Slug, set.Time, strings.Join(names, ", "))
	way := r.again + " --unrecorded"
	if r.create && !r.resume {
		way = "the same create with --unrecorded" // nothing is recorded: its options are given again
	}
	if err := r.vouch(what+": nothing was changed", what, way); err != nil {
		return err
	}
	for _, b := range found {
		b.vouched = true
	}
	return nil
}

// takenUpBy sets the command that takes the run up (again): with --unrecorded when the operator gave it,
// and never for a yes to a question (vouch), which is of the boxes it named alone.
func (r *run) takenUpBy(cmd string, unrecorded bool) {
	r.again, r.unrecorded = cmd, unrecorded
	if unrecorded {
		r.again += " --unrecorded"
	}
}

// vouch asks whether to restore unchecked what nothing proves: nil on a yes, which is of what was named,
// in this run; else refused, naming way, the command that says yes for every box left. --yes, which
// confirms plans, says nothing of a backup. Not called when --unrecorded was given.
func (r *run) vouch(refused, what, way string) error {
	way = "run " + way + " to restore every box left unchecked, only for backups you made"
	if r.a.Confirm == nil {
		return fmt.Errorf("%s, and no terminal to ask on: %s", refused, way)
	}
	yes, err := r.a.Confirm(what + ". A backup taken, or a secrets export made, by a release built with Stowage before 0.74.0 has no proof; " +
		"neither has another install's, or one whose seal was changed. Restored unchecked, a database dump's statements run with its migrate role's rights, " +
		"and a volume's files are replaced as the archive has them: only for a backup you made. Restore unchecked?")
	if err != nil {
		return fmt.Errorf("%s: %w: %s", refused, err, way)
	}
	if !yes {
		return fmt.Errorf("%s: %s", refused, way)
	}
	return nil
}

// unprovenLine is the whole line a box's restore ends its standard error with when nothing proves the
// backup: no digest recorded, and no seal, another key's, or no key to read one with; the last form is
// that of a release built before Stowage 0.74.0, which knows no seal. A damaged seal is none of them.
// Stowage gives a missing proof no exit status or JSON of its own.
var unprovenLine = regexp.MustCompile(`^error: restore failed: \S+: this install recorded no digest of it, ` +
	`(?:and (the backup has no seal \(\S+\)|its seal \(\S+\) was not made under this install's backup key: another install took it, or the seal was changed|this install has no backup key to read a seal with), so nothing proves it is what one of its backups uploaded` +
	`|so nothing proves it is what one of its backups uploaded \(a backup taken on another machine, or one past the newest \d+ objects\))` +
	`: with restore --unrecorded, .+; give it only for a backup you made: nothing restored$`)

// unprovenWhy is why a box's restore that exited code found nothing to prove the backup, "" when it
// did not end so: the job's failure (exit 1), said on the last line.
func unprovenWhy(code int, stderr string) string {
	if code != 1 {
		return ""
	}
	stderr = strings.TrimRight(stderr, "\r\n")
	m := unprovenLine.FindStringSubmatch(stderr[strings.LastIndexByte(stderr, '\n')+1:])
	switch {
	case m == nil:
		return ""
	case m[1] == "":
		return "the box's release, built before Stowage 0.74.0, recorded no digest of it"
	}
	return m[1]
}

func sortedNames[V any](m map[string]V) []string {
	var out []string
	for k := range m {
		out = append(out, k)
	}
	sort.Strings(out)
	return out
}
