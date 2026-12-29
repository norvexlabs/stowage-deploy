package app

import (
	"bytes"
	"context"
	"errors"
	"maps"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"filippo.io/age"

	"github.com/norvexlabs/stowage-deploy/internal/model"
	"github.com/norvexlabs/stowage-deploy/internal/remote/fake"
)

// restores is the restore commands box addr was given, in order.
func (fl *flows) restores(addr string) []string {
	var out []string
	for _, c := range fl.f.Commands(addr) {
		if strings.Contains(c, "-stow restore ") {
			out = append(out, c)
		}
	}
	return out
}

// stored is every object of slug's in the store, by key: its record, its states, its sets.
func (fl *flows) stored(slug string) map[string]string {
	fl.t.Helper()
	ctx := context.Background()
	keys, err := fl.a.Store.List(ctx, strings.TrimSuffix(fl.a.Layout.Deployment(slug), "deployment.json"))
	must(fl.t, err)
	out := map[string]string{}
	for _, k := range keys {
		b, err := fl.a.Store.Get(ctx, k)
		must(fl.t, err)
		out[k] = string(b)
	}
	return out
}

// answer has the operator answer every question a: each question asked is kept.
func (fl *flows) answer(a bool) *[]string {
	asked := &[]string{}
	fl.a.Confirm = func(q string) (bool, error) { *asked = append(*asked, q); return a, nil }
	return asked
}

// A backup without its proof is restored only on the operator's word (a question, or --unrecorded),
// each tried with its proof first. What the set shows (no seal in the archive, no backup key in the
// export) is asked before anything changes: refused, nothing was lifted, replaced or recorded. What only
// the box knows is asked once it refused. Any other failure is reported as it is: neither asked about nor
// run again.
func TestARestoreTakesAnUnprovenBackupOnlyOnTheOperatorsWord(t *testing.T) {
	t.Parallel()
	const changed = "/usr/local/x/.stowage-restore-input/x.pgdump.age is not the object this install's backup uploaded (its SHA-256 is aa, the backup recorded bb): whoever can write the destination changed it: nothing restored"
	yes, no := true, false
	for name, c := range map[string]struct {
		noSeal, noKey bool   // the set's
		unproven, err string // the hub's
		answer        *bool  // the questions' (nil: no terminal)
		flag          bool
		asked         int
		runs          int // of restore on the hub
		want          string
	}{
		"proven":                       {answer: &no, runs: 1},
		"proven, --unrecorded given":   {flag: true, runs: 1},
		"no seal, yes":                 {noSeal: true, unproven: fake.WhyNoSeal, answer: &yes, asked: 1, runs: 2},
		"an older release, yes":        {noSeal: true, noKey: true, unproven: fake.WhyOld, answer: &yes, asked: 1, runs: 2},
		"an older export, yes":         {noKey: true, unproven: fake.WhyForeign, answer: &yes, asked: 1, runs: 2},
		"no seal, no":                  {noSeal: true, unproven: fake.WhyNoSeal, answer: &no, asked: 1, want: "nothing was changed"},
		"no seal, no terminal":         {noSeal: true, unproven: fake.WhyNoSeal, want: "no terminal to ask on"},
		"an older export, no terminal": {noKey: true, unproven: fake.WhyForeign, want: "no terminal to ask on"},
		"no seal, --unrecorded given":  {noSeal: true, unproven: fake.WhyNoSeal, flag: true, runs: 2},
		"another key, yes":             {unproven: fake.WhyForeign, answer: &yes, asked: 1, runs: 2},
		"no key on the box, yes":       {unproven: fake.WhyNoKey, answer: &yes, asked: 1, runs: 2},
		"another key, no":              {unproven: fake.WhyForeign, answer: &no, asked: 1, runs: 1, want: "not restored"},
		"another key, no terminal":     {unproven: fake.WhyForeign, runs: 1, want: "no terminal to ask on"},
		"changed":                      {err: changed, answer: &yes, runs: 1, want: "is not the object this install's backup uploaded"},
		"changed, --unrecorded given":  {err: changed, flag: true, runs: 1, want: "is not the object this install's backup uploaded"},
		"changed, no seal, yes":        {noSeal: true, err: changed, answer: &yes, asked: 1, runs: 1, want: "is not the object this install's backup uploaded"},
		"a damaged seal":               {unproven: fake.WhyDamaged, answer: &yes, runs: 1, want: "does not decrypt whole"},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			fl := newFlows(t)
			ctx := context.Background()
			must(t, fl.createStaged("acme", nil))
			fl.armBackupsAs(!c.noSeal, !c.noKey)
			must(t, fl.a.Backup(ctx, []string{"acme"}, BackupOpts{}))
			set, err := fl.a.latestSet(ctx, "acme")
			must(t, err)
			hub := fl.f.Box("192.0.2.50")
			hub.Unproven, hub.RestoreError = c.unproven, c.err
			asked := &[]string{}
			if c.answer != nil {
				asked = fl.answer(*c.answer)
			}
			before := fl.stored("acme")
			err = fl.a.Restore(ctx, "acme", RestoreOpts{Unrecorded: c.flag})
			if len(*asked) != c.asked {
				t.Fatalf("asked %q", *asked)
			}
			early := c.noSeal || c.noKey
			for _, q := range *asked {
				// Before anything changes, once for every box; on the box, for that one.
				if !strings.Contains(q, "hub") || strings.Contains(q, "edge") != early || !strings.Contains(q, "unchecked") || !strings.Contains(q, "before 0.74.0") {
					t.Fatalf("asked %q", q)
				}
			}
			runs := fl.restores("192.0.2.50")
			if len(runs) != c.runs {
				t.Fatalf("restored with %q", runs)
			}
			// The key's handling is one, both runs: only the flag differs.
			for i, r := range runs {
				if got := strings.Contains(r, " --unrecorded"); got != (i == 1) || strings.Replace(r, " --unrecorded", "", 1) != runs[0] {
					t.Fatalf("run %d: %s", i, r)
				}
			}
			if c.want == "" {
				must(t, err)
				if len(hub.Restored) != 1 || !bytes.HasSuffix(hub.Restored[0], hub.Archive) {
					t.Fatalf("restored %d", len(hub.Restored))
				}
				return
			}
			if err == nil || !strings.Contains(err.Error(), c.want) || len(hub.Restored) != 0 {
				t.Fatalf("restored %d: %v", len(hub.Restored), err)
			}
			if early && c.err == "" {
				if after := fl.stored("acme"); !maps.Equal(before, after) {
					t.Fatalf("changed before the question: %v", err)
				}
				if !strings.Contains(err.Error(), "base/edge") || !strings.Contains(err.Error(), "base/hub") {
					t.Fatalf("not every box named: %v", err)
				}
			} else if fl.dep("acme").Restore == nil {
				t.Fatal("not recorded under way")
			}
			way := "run restore acme --set " + set.Time + " --unrecorded "
			if names := strings.Contains(err.Error(), way); names != (c.err == "" && c.unproven != fake.WhyDamaged) {
				t.Fatalf("the way on, %q: %v", way, err)
			}
		})
	}
}

// A question the operator leaves restores nothing and says how the run is taken up; a box whose set
// shows its proof is not named beside one whose set shows none.
func TestAnUnprovenBackupsQuestionLeft(t *testing.T) {
	t.Parallel()
	fl := newFlows(t)
	ctx := context.Background()
	must(t, fl.createStaged("acme", nil))
	fl.armBackupsAs(false, true)
	unsealed := fl.f.Box("192.0.2.51").Archive
	fl.armBackups()
	fl.f.Box("192.0.2.51").Archive = unsealed // the edge's
	must(t, fl.a.Backup(ctx, []string{"acme"}, BackupOpts{}))
	left, asked := errors.New("aborted"), ""
	fl.a.Confirm = func(q string) (bool, error) { asked = q; return true, left }
	before := fl.stored("acme")
	if err := fl.a.Restore(ctx, "acme", RestoreOpts{}); !errors.Is(err, left) || !strings.Contains(err.Error(), "run restore acme --set ") || !maps.Equal(before, fl.stored("acme")) {
		t.Fatalf("%v", err)
	}
	if !strings.Contains(asked, "base/edge") || strings.Contains(asked, "hub") {
		t.Fatalf("asked %q", asked)
	}
}

// The command a stopped restore names holds --unrecorded when the run was given it, and then works with
// no terminal; never for a yes, which is of the boxes the question named and of that run: one taken up
// asks again, for the boxes not restored yet alone.
func TestTheCommandAStoppedRestoreNamesHoldsTheFlagGivenAlone(t *testing.T) {
	t.Parallel()
	for name, c := range map[string]struct {
		seal, flag, yes bool
		why             string
	}{
		"given":                {flag: true, why: fake.WhyNoSeal},
		"yes before":           {yes: true, why: fake.WhyNoSeal},
		"yes once it refused":  {seal: true, yes: true, why: fake.WhyForeign},
		"proven, neither said": {seal: true},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			fl := newFlows(t)
			ctx := context.Background()
			must(t, fl.createStaged("acme", nil))
			fl.armBackupsAs(c.seal, true)
			must(t, fl.a.Backup(ctx, []string{"acme"}, BackupOpts{}))
			set, err := fl.a.latestSet(ctx, "acme")
			must(t, err)
			hub := fl.f.Box("192.0.2.50")
			hub.Unproven, hub.RestoreHangs = c.why, true
			work := fl.a.BoxWork
			fl.a.BoxWork = 200 * time.Millisecond
			if c.yes {
				fl.answer(true)
			}
			way := "run restore acme --set " + set.Time + " again"
			if c.flag {
				way = "run restore acme --set " + set.Time + " --unrecorded again"
			}
			if err := fl.a.Restore(ctx, "acme", RestoreOpts{Unrecorded: c.flag}); err == nil || !strings.Contains(err.Error(), way) || strings.Contains(err.Error(), "--unrecorded") != c.flag {
				t.Fatalf("want %q: %v", way, err)
			}
			hub.RestoreHangs, fl.a.BoxWork, fl.a.Confirm = false, work, nil
			if !c.seal {
				before := fl.stored("acme")
				if err := fl.a.Restore(ctx, "acme", RestoreOpts{}); err == nil || !strings.Contains(err.Error(), "--set "+set.Time+" --unrecorded to") || !maps.Equal(before, fl.stored("acme")) {
					t.Fatalf("taken up without the flag: %v", err)
				}
			}
			must(t, fl.a.Restore(ctx, "acme", RestoreOpts{Set: set.Time, Unrecorded: c.flag || c.yes}))
			if len(hub.Restored) != 1 {
				t.Fatalf("restored %d", len(hub.Restored))
			}
			// Every backup restored, the last apply alone left: nothing to ask.
			d := fl.dep("acme")
			d.Restore = &model.Restore{Set: set.Time, Restored: []string{"base"}}
			b, err := d.Marshal()
			must(t, err)
			must(t, fl.a.Store.Put(ctx, fl.a.Layout.Deployment("acme"), b))
			must(t, fl.a.Restore(ctx, "acme", RestoreOpts{}))
		})
	}
}

// A yes for the box a question named is no yes for another: the run stopped after it names a command
// without --unrecorded, and the one that takes it up asks about the box whose seal is another key's once
// that box refuses its backup. The refusal's own hint says that the flag is for every box left.
func TestAYesForABoxIsNoneForAnother(t *testing.T) {
	t.Parallel()
	fl := newFlows(t)
	ctx := context.Background()
	must(t, fl.createStaged("acme", nil))
	fl.armBackupsAs(false, true)
	unsealed := fl.f.Box("192.0.2.51").Archive
	fl.armBackups()
	hub, edge := fl.f.Box("192.0.2.50"), fl.f.Box("192.0.2.51")
	edge.Archive, edge.Unproven = unsealed, fake.WhyNoSeal
	must(t, fl.a.Backup(ctx, []string{"acme"}, BackupOpts{}))
	set, err := fl.a.latestSet(ctx, "acme")
	must(t, err)
	var asked []string
	fl.a.Confirm = func(q string) (bool, error) { asked = append(asked, q); return !strings.Contains(q, "hub"), nil }
	work := fl.a.BoxWork
	hub.RestoreHangs, fl.a.BoxWork = true, 200*time.Millisecond
	plain := "run restore acme --set " + set.Time + " again"
	if err := fl.a.Restore(ctx, "acme", RestoreOpts{}); err == nil || !strings.Contains(err.Error(), plain) || strings.Contains(err.Error(), "--unrecorded") || len(asked) != 1 {
		t.Fatalf("asked %q: %v", asked, err)
	}
	hub.RestoreHangs, fl.a.BoxWork, hub.Unproven = false, work, fake.WhyForeign
	asked = nil
	err = fl.a.Restore(ctx, "acme", RestoreOpts{Set: set.Time})
	if len(asked) != 2 || !strings.Contains(asked[0], "base/edge") || strings.Contains(asked[0], "hub") || !strings.Contains(asked[1], "box hub") {
		t.Fatalf("asked %q", asked)
	}
	if err == nil || !strings.Contains(err.Error(), "--set "+set.Time+" --unrecorded to restore every box left unchecked") || len(hub.Restored) != 0 {
		t.Fatalf("restored %d: %v", len(hub.Restored), err)
	}
}

// The way out, without --unrecorded, of a backup a made box refuses for another key's seal, as
// docs/operations.md says it: another set does not take the place of the one under way; the deployment is
// removed, its sets kept, and made again from another one.
func TestTheWaysOutOfABackupTheBoxRefuses(t *testing.T) {
	t.Parallel()
	for _, create := range []bool{false, true} {
		fl := newFlows(t)
		ctx := context.Background()
		must(t, fl.createStaged("acme", nil))
		fl.armBackups()
		must(t, fl.a.Backup(ctx, []string{"acme"}, BackupOpts{}))
		good := fl.backdate("acme")
		must(t, fl.a.Backup(ctx, []string{"acme"}, BackupOpts{}))
		bad, err := fl.a.latestSet(ctx, "acme")
		must(t, err)
		from := func(tm string) error {
			return fl.a.Create(ctx, "acme", CreateOpts{Stack: "staged", FromSet: tm, Options: Given{"join-key": {"jk-1234"}}})
		}
		hub := fl.f.Box("192.0.2.50")
		hub.Unproven = fake.WhyForeign
		if create {
			must(t, fl.a.Remove(ctx, "acme", "", ""))
			err = from(bad.Time)
		} else {
			err = fl.a.Restore(ctx, "acme", RestoreOpts{})
		}
		if err == nil || !strings.Contains(err.Error(), "another install took it") {
			t.Fatalf("not refused: %v", err)
		}
		if create {
			err = from(good.Time)
		} else {
			err = fl.a.Restore(ctx, "acme", RestoreOpts{Set: good.Time})
		}
		if err == nil || !strings.Contains(err.Error(), "under way") {
			t.Fatalf("another set: %v", err)
		}
		must(t, fl.a.Remove(ctx, "acme", "", ""))
		hub.Unproven = ""
		must(t, from(good.Time))
		if len(hub.Restored) != 1 {
			t.Fatalf("restored %d", len(hub.Restored))
		}
	}
}

// A create from a set whose backups show no proof makes and records nothing before the operator's word;
// given --unrecorded, each command it names to take it up keeps it.
func TestACreateFromAnUnprovenSetIsRefusedBeforeAnythingIsMade(t *testing.T) {
	t.Parallel()
	fl := newFlows(t)
	ctx := context.Background()
	fl.armBackups()
	dir := t.TempDir()
	old, _ := age.GenerateX25519Identity()
	idf := filepath.Join(dir, "old.txt")
	writeFile(t, idf, old.String()+"\n")
	var boxes []ImportBox
	for _, b := range []string{"hub", "edge"} {
		archive, exp := oldBackup(t, dir, b, "2026.12.3-r1", old.Recipient(), "export: true\nsecrets:\n  KEY: x\n  ADMIN: "+setAdmin+"\n", true)
		boxes = append(boxes, ImportBox{Ref: model.Ref{Unit: "base"}, Box: b, Archive: archive, Export: exp})
	}
	tm, err := fl.a.Import(ctx, "acme", ImportOpts{Stack: "staged", Identity: idf, Boxes: boxes})
	must(t, err)
	hub, edge := fl.f.Box("192.0.2.50"), fl.f.Box("192.0.2.51")
	hub.Unproven, edge.Unproven = fake.WhyOld, fake.WhyOld
	first := CreateOpts{Stack: "staged", FromSet: tm, Options: Given{"join-key": {"jk-1234"}}}
	before, calls := fl.stored("acme"), len(fl.f.Calls)
	refused := func(what string) {
		t.Helper()
		err := fl.a.Create(ctx, "acme", first)
		if err == nil || !strings.Contains(err.Error(), "base/edge") || !strings.Contains(err.Error(), "base/hub") || !strings.Contains(err.Error(), "run the same create with --unrecorded") {
			t.Fatalf("%s: %v", what, err)
		}
		if !maps.Equal(before, fl.stored("acme")) || len(fl.f.Calls) != calls {
			t.Fatalf("%s: something was made", what)
		}
		if _, err := os.Stat(filepath.Join(fl.home, "secrets", "acme.admin")); err == nil {
			t.Fatalf("%s: an operator file written", what)
		}
	}
	refused("no terminal")
	asked := fl.answer(false)
	refused("no")
	if len(*asked) != 1 {
		t.Fatalf("asked %q", *asked)
	}
	// Yes, then a failure of its own: the command named does not say yes for the next run.
	fl.answer(true)
	edge.RestoreFails = 1
	way := "run create acme --from-set " + tm + " --unrecorded again"
	if err := fl.a.Create(ctx, "acme", first); err == nil || !strings.Contains(err.Error(), "run create acme --from-set "+tm+" again") || strings.Contains(err.Error(), "--unrecorded") {
		t.Fatalf("after a yes: %v", err)
	}
	fl.a.Confirm = nil
	edge.RestoreFails = 1
	if err := fl.a.Create(ctx, "acme", CreateOpts{FromSet: tm, Unrecorded: true}); err == nil || !strings.Contains(err.Error(), way) {
		t.Fatalf("given: %v", err)
	}
	if err := fl.a.Create(ctx, "acme", CreateOpts{FromSet: tm}); err == nil || !strings.Contains(err.Error(), "run create acme --from-set "+tm+" --unrecorded to") {
		t.Fatalf("taken up without it: %v", err)
	}
	must(t, fl.a.Create(ctx, "acme", CreateOpts{FromSet: tm, Unrecorded: true}))
	if len(hub.Restored) != 1 || len(edge.Restored) != 1 {
		t.Fatalf("restored %d and %d", len(hub.Restored), len(edge.Restored))
	}
}

// What a box's restore says is taken for a missing proof only whole, on the last line, with the
// status of a failure.
func TestOnlyStowagesOwnRefusalIsAMissingProof(t *testing.T) {
	t.Parallel()
	whole := "error: restore failed: /d/x.age: this install recorded no digest of it, " + fake.WhyNoSeal + ": with restore --unrecorded, it is read unchecked; give it only for a backup you made: nothing restored"
	if why := unprovenWhy(1, "  a log line\n"+whole+"\n"); !strings.HasPrefix(why, "the backup has no seal") {
		t.Fatalf("%q", why)
	}
	for name, c := range map[string]struct {
		code   int
		stderr string
	}{
		"refused, not failed": {3, whole},
		"not the last line":   {1, whole + "\nerror: restore failed: the disk is full"},
		"a log line":          {1, "  " + whole},
		"cut short":           {1, strings.TrimSuffix(whole, ": nothing restored")},
		"a seal not given":    {1, "error: restore failed: the backup's seal, /d/x.seal.age, does not read: EIO (restore again once it does; with restore --unrecorded, the backup loads unchecked: only for a backup you made): nothing restored"},
		"another identity":    {1, "error: restore failed: decrypting the backup's seal, /d/x.seal.age: no identity matched any of the recipients (is the identity one of the backup's recipients?): nothing restored"},
		"not in the seal":     {1, "error: restore failed: /d/x.age is no part of the backup: its seal (/d/x.seal.age) does not name it, so whoever can write the destination put it there: nothing restored"},
		"nothing said":        {1, ""},
	} {
		if why := unprovenWhy(c.code, c.stderr); why != "" {
			t.Errorf("%s: %q", name, why)
		}
	}
}
