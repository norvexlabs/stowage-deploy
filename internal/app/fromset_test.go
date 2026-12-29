package app

import (
	"archive/tar"
	"bytes"
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"filippo.io/age"

	"github.com/norvexlabs/stowage-deploy/internal/backup"
	"github.com/norvexlabs/stowage-deploy/internal/model"
	"github.com/norvexlabs/stowage-deploy/internal/operator"
	"github.com/norvexlabs/stowage-deploy/internal/plan"
	"github.com/norvexlabs/stowage-deploy/internal/remote"
	"github.com/norvexlabs/stowage-deploy/internal/remote/fake"
	"github.com/norvexlabs/stowage-deploy/internal/store"
	"github.com/norvexlabs/stowage-deploy/internal/unit"
)

// oldBackup is a box's backup and export as another operator's keys left them: the objects and the
// export for old, the dump named at release, sealed unless unsealed.
func oldBackup(t *testing.T, dir, box, release string, old age.Recipient, export string, unsealed ...bool) (string, string) {
	t.Helper()
	var buf bytes.Buffer
	tw := tar.NewWriter(&buf)
	objects := []string{"gw-full-20261201T030000Z-" + release + ".seal.age", "gw-volumes-x.tar.zst.age", "gw-full-20261201T030000Z-" + release + ".pgdump.age"}
	if len(unsealed) > 0 && unsealed[0] {
		objects = objects[1:]
	}
	for _, n := range objects {
		sealed, _ := operator.Seal([]byte(box+n), []age.Recipient{old})
		tw.WriteHeader(&tar.Header{Name: n, Mode: 0o600, Size: int64(len(sealed)), Typeflag: tar.TypeReg})
		tw.Write(sealed)
	}
	tw.Close()
	archive, exp := filepath.Join(dir, box+".tar"), filepath.Join(dir, box+".export.age")
	writeFile(t, archive, buf.String())
	sealed, _ := operator.Seal([]byte(export), []age.Recipient{old})
	writeFile(t, exp, string(sealed))
	return archive, exp
}

func importBoxes(t *testing.T, dir string, old age.Recipient, release string, boxes ...string) []ImportBox {
	var out []ImportBox
	for _, b := range boxes {
		archive, exp := oldBackup(t, dir, b, release, old, "export: true\nsecrets:\n  KEY: "+b+"\n  STOWAGE_BACKUP_KEY: 0123\n  ADMIN: "+setAdmin+"\n")
		out = append(out, ImportBox{Ref: model.Ref{Unit: "base"}, Box: b, Archive: archive, Export: exp})
	}
	return out
}

// A set imported from another operator's backups: each object opened with the identity given and
// encrypted again to the backup identity, the release read from the dump's name and checked against
// the product's pin, the export sealed for the operators. A create from it makes the deployment's
// boxes from their exports at the set's release, runs none of the handoffs to them, gives each its
// backup, then applies the unit as usual with the restore no longer pending.
func TestACreateFromAnImportedSet(t *testing.T) {
	t.Parallel()
	fl := newFlows(t)
	ctx := context.Background()
	fl.armBackups()
	dir := t.TempDir()
	old, _ := age.GenerateX25519Identity()
	idf := filepath.Join(dir, "old.txt")
	writeFile(t, idf, old.String()+"\n")
	boxes := importBoxes(t, dir, old.Recipient(), "2026.12.3-r1", "hub", "edge")
	for want, o := range map[string]ImportOpts{
		"no age file":           {Stack: "staged", Identity: idf, Boxes: []ImportBox{{Ref: model.Ref{Unit: "base"}, Box: "hub", Archive: boxes[0].Archive, Export: boxes[0].Archive}}},
		"has no box":            {Stack: "staged", Identity: idf, Boxes: []ImportBox{{Ref: model.Ref{Unit: "base"}, Box: "nope", Archive: boxes[0].Archive, Export: boxes[0].Export}}},
		"has no unit":           {Stack: "staged", Identity: idf, Boxes: []ImportBox{{Ref: model.Ref{Unit: "nope"}, Box: "hub", Archive: boxes[0].Archive, Export: boxes[0].Export}}},
		"repeated unit alone":   {Stack: "staged", Identity: idf, Boxes: []ImportBox{{Ref: model.Ref{Unit: "relay"}, Box: "hub", Archive: boxes[0].Archive, Export: boxes[0].Export}}},
		"given twice":           {Stack: "staged", Identity: idf, Boxes: []ImportBox{boxes[0], boxes[0]}},
		"taken at 2026.12.2-r1": {Stack: "staged", Identity: idf, Boxes: importBoxes(t, t.TempDir(), old.Recipient(), "2026.12.2-r1", "hub")},
		"taken at 2026.12.3-r2": {Stack: "staged", Identity: idf, Boxes: importBoxes(t, t.TempDir(), old.Recipient(), "2026.12.3-r2", "hub")},
	} {
		if _, err := fl.a.Import(ctx, "acme", o); err == nil || !strings.Contains(err.Error(), want) {
			t.Errorf("%s: got %v", want, err)
		}
	}
	other, _ := age.GenerateX25519Identity()
	otherFile := filepath.Join(dir, "other.txt")
	writeFile(t, otherFile, other.String()+"\n")
	if _, err := fl.a.Import(ctx, "acme", ImportOpts{Stack: "staged", Identity: otherFile, Boxes: boxes}); err == nil || !strings.Contains(err.Error(), "does not open with the identity given") {
		t.Fatalf("another identity: %v", err)
	}
	noExport := filepath.Join(dir, "plain.age")
	sealed, _ := operator.Seal([]byte("secrets:\n  KEY: x\n"), []age.Recipient{old.Recipient()})
	writeFile(t, noExport, string(sealed))
	if _, err := fl.a.Import(ctx, "acme", ImportOpts{Stack: "staged", Identity: idf, Boxes: []ImportBox{{Ref: model.Ref{Unit: "base"}, Box: "hub", Archive: boxes[0].Archive, Export: noExport}}}); err == nil || !strings.Contains(err.Error(), "no export: true") {
		t.Fatalf("a new install's secrets: %v", err)
	}
	if keys, _ := fl.a.Store.List(ctx, fl.a.Layout.Backups("acme")); len(keys) != 0 {
		t.Fatalf("a refused import left %v", keys)
	}
	// One cut off once its time is claimed gives the time back, and removes what it stored, its
	// set.json included, every version of each on a versioned bucket.
	whole := fl.a.Store
	vs := &versioned{Store: whole, kept: map[string]bool{}}
	fl.a.Store = failingSet{vs}
	if _, err := fl.a.Import(ctx, "acme", ImportOpts{Stack: "staged", Identity: idf, Boxes: boxes}); err == nil {
		t.Fatal("imported with no set.json")
	}
	fl.a.Store = whole
	if keys, _ := fl.a.Store.List(ctx, fl.a.Layout.Backups("acme")); len(keys) > 0 {
		t.Fatalf("a failed import left %v", keys)
	}
	if k := vs.keptObjects(); len(k) > 0 {
		t.Fatalf("a failed import left versions of %v", k)
	}
	tm, err := fl.a.Import(ctx, "acme", ImportOpts{Stack: "staged", Identity: idf, Boxes: boxes})
	if err != nil {
		t.Fatal(err)
	}
	set, err := fl.a.set(ctx, "acme", tm)
	if err != nil {
		t.Fatal(err)
	}
	if u := set.Units["base"]; u == nil || u.Pin.Version != "2026.12.3" || u.Boxes["hub"].Release != "2026.12.3" || u.Boxes["hub"].Object != "gw-full-20261201T030000Z-2026.12.3-r1.pgdump.age" {
		t.Fatalf("set %+v", set.Units["base"])
	}
	bid, _ := fl.a.keys().BackupIdentity(ctx)
	stored, _ := fl.a.Store.Get(ctx, fl.a.Layout.Backup("acme", tm, "base", "hub"))
	if _, err := backup.Objects(bytes.NewReader(stored), bid); err != nil {
		t.Fatalf("not for the backup identity: %v", err)
	}
	if _, err := backup.Objects(bytes.NewReader(stored), old); err == nil {
		t.Fatal("still for the old identity")
	}

	// The create from it.
	if err := fl.a.Create(ctx, "acme", CreateOpts{Stack: "staged", FromSet: "20261205-000000"}); err == nil || !strings.Contains(err.Error(), "no set") {
		t.Fatalf("an unknown set: %v", err)
	}
	if _, err := fl.a.Deployment(ctx, "acme"); err == nil {
		t.Fatal("recorded from no set")
	}
	if err := fl.a.Create(ctx, "acme", CreateOpts{Stack: "staged", FromSet: tm, Dev: map[string]*model.Dev{"gamma": {RootDir: dir}}}); err == nil || !strings.Contains(err.Error(), "--root-dir") {
		t.Fatalf("a dev create from a set: %v", err)
	}
	// gamma's admin-password is the set's (from_export): never given, never another file's.
	if err := fl.a.Create(ctx, "acme", CreateOpts{Stack: "staged", FromSet: tm, Options: Given{"join-key": {"jk-1234"}, "admin-password": {"Other1234567"}}}); err == nil || !strings.Contains(err.Error(), "--admin-password: acme/base is made from a set, whose export gives it (ADMIN)") {
		t.Fatalf("a from_export option given: %v", err)
	}
	adminFile := filepath.Join(fl.home, "secrets", "acme.admin")
	writeFile(t, adminFile, "Other1234567\n")
	if err := fl.a.Create(ctx, "acme", CreateOpts{Stack: "staged", FromSet: tm, Options: Given{"join-key": {"jk-1234"}}}); err == nil || !strings.Contains(err.Error(), adminFile+" holds another value than the set's export gives") {
		t.Fatalf("another file there: %v", err)
	}
	writeFile(t, adminFile, setAdmin+"\n") // the same: taken as it is
	fl.f.Box("192.0.2.51").RestoreFails = 1
	if err := fl.a.Create(ctx, "acme", CreateOpts{Stack: "staged", FromSet: tm, Options: Given{"join-key": {"jk-1234"}}}); err == nil || !strings.Contains(err.Error(), "run create acme --from-set "+tm+" again") {
		t.Fatalf("a restore that failed: %v", err)
	}
	if d := fl.dep("acme"); d.Restore == nil || !d.Restore.Create || d.Restore.Set != tm {
		t.Fatalf("not recorded under way: %+v", d.Restore)
	}
	if err := fl.a.Create(ctx, "acme", CreateOpts{}); err == nil || !strings.Contains(err.Error(), "--from-set "+tm+" takes it up") {
		t.Fatalf("taken up without the set: %v", err)
	}
	if err := fl.a.Restore(ctx, "acme", RestoreOpts{}); err == nil || !strings.Contains(err.Error(), "create acme --from-set") {
		t.Fatalf("taken up by restore: %v", err)
	}
	// Nothing else runs on it meanwhile.
	upTake := "create acme --from-set " + tm + " takes it up"
	for what, run := range map[string]func() error{
		"add":         func() error { return fl.a.Add(ctx, "acme", "relay", "r1", CreateOpts{}) },
		"reconfigure": func() error { return fl.a.Reconfigure(ctx, "acme", Given{}) },
		"credentials": func() error { return fl.a.Credentials(ctx, []string{"acme"}, false) },
		"stop":        func() error { return fl.a.Power(ctx, "acme", "off") },
		"upgrade":     func() error { return fl.a.Upgrade(ctx, []string{"acme"}, UpgradeOpts{}) },
		"backup":      func() error { _, _, err := fl.a.backupOne(ctx, "acme", BackupOpts{}); return err },
	} {
		if err := run(); err == nil || !strings.Contains(err.Error(), upTake) {
			t.Errorf("%s: %v", what, err)
		}
	}
	// The edge's backup, which only the box finds unproven: refused naming the way, then taken up with
	// --unrecorded.
	edge := fl.f.Box("192.0.2.51")
	edge.Unproven = fake.WhyForeign
	if err := fl.a.Create(ctx, "acme", CreateOpts{FromSet: tm}); err == nil || !strings.Contains(err.Error(), "run create acme --from-set "+tm+" --unrecorded") || len(edge.Restored) != 0 {
		t.Fatalf("an unproven backup: %v", err)
	}
	if err := fl.a.Create(ctx, "acme", CreateOpts{FromSet: tm, Unrecorded: true}); err != nil {
		t.Fatal(err)
	}
	for _, addr := range []string{"192.0.2.50", "192.0.2.51"} {
		b := fl.f.Box(addr)
		if len(b.Restored) != 1 || !bytes.HasPrefix(b.Restored[0], []byte(bid.Secret+"\n")) {
			t.Fatalf("%s: restored %d", addr, len(b.Restored))
		}
		if len(b.Kits) != 0 {
			t.Fatalf("%s: issued %d kits to boxes made from their exports", addr, len(b.Kits))
		}
	}
	if !fl.made("acme", model.Ref{Unit: "base"}, "edge") {
		t.Fatal("the edge not made from its export")
	}
	if b, _ := os.ReadFile(adminFile); string(b) != setAdmin+"\n" || !fl.adminGiven(setAdmin) {
		t.Fatalf("the admin password not the set's: %q", b)
	}
	st, _ := fl.outputs("acme", model.Ref{Unit: "base"})["restore"].(map[string]any)
	if st["pending"] != false || len(st["exported"].([]any)) != 0 {
		t.Fatalf("restore %v", st)
	}
	d := fl.dep("acme")
	if d.Restore != nil || d.Units["base"].Settings["restore_pending"] != false || strings.Join(d.Taken, ",") != "base:edge-kit,base:hub-kit" {
		t.Fatalf("record: %+v %v %v", d.Restore, d.Units["base"].Settings["restore_pending"], d.Taken)
	}
	if _, err := fl.a.Import(ctx, "acme", ImportOpts{Stack: "staged", Identity: idf, Boxes: boxes}); err == nil || !strings.Contains(err.Error(), "acme exists") {
		t.Fatalf("an import over a deployment: %v", err)
	}
	if err := fl.a.Create(ctx, "acme", CreateOpts{FromSet: tm}); err == nil || !strings.Contains(err.Error(), "acme exists") {
		t.Fatalf("a create from set over a deployment: %v", err)
	}
}

// A create from set refuses, before it applies anything, a set holding a box without the box that
// gave it its kit: the edge, whose kit the hub gave, in a set without the hub.
func TestACreateFromSetHoldsTheBoxesThatGaveItsKits(t *testing.T) {
	t.Parallel()
	fl := newFlows(t)
	ctx := context.Background()
	fl.armBackups()
	dir := t.TempDir()
	old, _ := age.GenerateX25519Identity()
	idf := filepath.Join(dir, "old.txt")
	writeFile(t, idf, old.String()+"\n")
	tm, err := fl.a.Import(ctx, "acme", ImportOpts{Stack: "staged", Identity: idf, Boxes: importBoxes(t, dir, old.Recipient(), "2026.12.3-r1", "edge")})
	if err != nil {
		t.Fatal(err)
	}
	err = fl.a.Create(ctx, "acme", CreateOpts{Stack: "staged", FromSet: tm, Options: Given{"join-key": {"jk-1234"}}})
	if err == nil || !strings.Contains(err.Error(), "holds box edge of base, and not box hub of base, whose kit it took (handoff edge-kit)") {
		t.Fatalf("got %v", err)
	}
	if _, err := os.Stat(filepath.Join(fl.home, "secrets", "acme.join")); err == nil {
		t.Fatal("an operator file written by a create refused")
	}
	if _, err := fl.a.Deployment(ctx, "acme"); err == nil {
		t.Fatal("recorded")
	}
}

// A unit made from a set has its plan refused when the boxes it makes are not the set's.
func TestAPlanFromASetMakesTheSetsBoxes(t *testing.T) {
	t.Parallel()
	ref := model.Ref{Unit: "base"}
	set := &backup.Set{Time: "20261205-000000", Units: map[string]*backup.Unit{"base": {Boxes: map[string]*backup.Box{"hub": {}, "edge": {}}}}}
	dep := &model.Deployment{Slug: "acme", Units: map[string]*model.Unit{"base": {Instance: &model.Instance{Settings: map[string]any{"restore_pending": true}}}}}
	r := &run{dep: dep, fromSet: set}
	for want, boxes := range map[string]map[string]plan.Box{
		"":                                        {"hub": {Made: true}, "edge": {Made: true}},
		"box edge of the set is not made":         {"hub": {Made: true}, "edge": {}},
		"box edge of the set is not made; ":       {"hub": {Made: true}},
		"box gw is made, and the set holds no":    {"hub": {Made: true}, "edge": {Made: true}, "gw": {Made: true}},
		"box edge: whether it is made is unknown": {"hub": {Made: true}, "edge": {Unknown: map[string]bool{"made": true}}},
	} {
		err := r.madeAsTheSet(ref)(&unit.Planned{Boxes: boxes})
		if (want == "") != (err == nil) || (err != nil && !strings.Contains(err.Error(), strings.TrimSuffix(want, "; "))) {
			t.Errorf("%q: %v", want, err)
		}
	}
	dep.Units["base"].Instance.Settings["restore_pending"] = false
	if err := r.madeAsTheSet(ref)(&unit.Planned{Boxes: map[string]plan.Box{"gw": {Made: true}}}); err != nil {
		t.Fatalf("checked once restored: %v", err)
	}
}

// Each set keeps its own exports: a set imported after another leaves the other's as they were.
func TestASetKeepsItsOwnExports(t *testing.T) {
	t.Parallel()
	fl := newFlows(t)
	ctx := context.Background()
	if err := fl.createStaged("acme", nil); err != nil {
		t.Fatal(err)
	}
	fl.armBackups()
	if err := fl.a.Backup(ctx, []string{"acme"}, BackupOpts{}); err != nil {
		t.Fatal(err)
	}
	first, _ := fl.a.latestSet(ctx, "acme")
	key := fl.a.Layout.Export("acme", first.Time, "base", "hub")
	was, err := fl.a.Store.Get(ctx, key)
	if err != nil {
		t.Fatal(err)
	}
	if err := fl.a.Remove(ctx, "acme", "", ""); err != nil {
		t.Fatal(err)
	}
	dir := t.TempDir()
	old, _ := age.GenerateX25519Identity()
	idf := filepath.Join(dir, "old.txt")
	writeFile(t, idf, old.String()+"\n")
	tm, err := fl.a.Import(ctx, "acme", ImportOpts{Stack: "staged", Identity: idf, Boxes: importBoxes(t, dir, old.Recipient(), "2026.12.3-r1", "hub", "edge")})
	if err != nil || tm == first.Time {
		t.Fatalf("%s %v", tm, err)
	}
	if now, _ := fl.a.Store.Get(ctx, key); !bytes.Equal(now, was) {
		t.Fatal("the first set's export replaced")
	}
	if err := fl.a.Create(ctx, "acme", CreateOpts{Stack: "staged", FromSet: first.Time, Options: Given{"join-key": {"jk-1234"}}}); err != nil {
		t.Fatal(err)
	}
}

// A set's root that takes no exports is refused before any option is asked.
func TestACreateFromSetRefusesARootWithoutExportsBeforeAsking(t *testing.T) {
	t.Parallel()
	fl := newFlows(t)
	ctx := context.Background()
	p := filepath.Join(fl.world, "testdata", "products", "gamma", "local", "main.tf")
	tf := mustRead(t, p)
	decl := "variable \"secrets_export\" {\n  type      = map(string)\n  sensitive = true\n  default   = null\n}\n"
	if strings.Count(tf, decl) != 1 {
		t.Fatal("gamma's root changed: its secrets_export declaration")
	}
	tf = strings.Replace(tf, decl, "", 1)
	tf = strings.Replace(tf, "var.secrets_export == null ? [] : sort(keys(var.secrets_export))", "[]", 1)
	if err := os.WriteFile(p, []byte(tf), 0o644); err != nil {
		t.Fatal(err)
	}
	dir := t.TempDir()
	old, _ := age.GenerateX25519Identity()
	idf := filepath.Join(dir, "old.txt")
	writeFile(t, idf, old.String()+"\n")
	fl.armBackups()
	tm, err := fl.a.Import(ctx, "acme", ImportOpts{Stack: "staged", Identity: idf, Boxes: importBoxes(t, dir, old.Recipient(), "2026.12.3-r1", "hub", "edge")})
	if err != nil {
		t.Fatal(err)
	}
	asked := false
	fl.a.Ask = func(string, bool) (string, error) { asked = true; return "jk-1234", nil }
	if err := fl.a.Create(ctx, "acme", CreateOpts{Stack: "staged", FromSet: tm}); err == nil || !strings.Contains(err.Error(), "takes no secrets_export") || asked {
		t.Fatalf("asked %v: %v", asked, err)
	}
}

// An option counts for a unit only when its root on the cloud declares the option's variable, or a
// handoff of its product answers with it: one the root does not declare is neither asked nor taken.
func TestAnOptionIsTheRootsOnlyWhenItDeclaresItsVariable(t *testing.T) {
	t.Parallel()
	fl := newFlows(t)
	gamma := filepath.Join(fl.world, "testdata", "products", "gamma")
	edit := func(file, old, new string) {
		t.Helper()
		p := filepath.Join(gamma, file)
		s := mustRead(t, p)
		if strings.Count(s, old) != 1 {
			t.Fatalf("%s changed: %q", file, old)
		}
		if err := os.WriteFile(p, []byte(strings.Replace(s, old, new, 1)), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	// size asked of every unit whose root takes it; gamma's root takes it no more.
	edit("stowage-deploy.yaml", "size: { var: size, one_of: [small, large] }", "size: { var: size, one_of: [small, large], ask: true }")
	edit("local/main.tf", "variable \"size\" {\n  type    = string\n  default = \"small\"\n}\n", "")
	edit("local/main.tf", "size = var.size", "size = \"small\"")
	edit("local/main.tf", "variable \"join_key\" {\n  type      = string\n  sensitive = true\n  default   = null\n}\n", "")
	if err := fl.createStaged("acme", Given{"size": {"large"}}); err == nil || !strings.Contains(err.Error(), "--size: no unit concerned takes it") {
		t.Fatalf("given: %v", err)
	}
	// Not asked; join-key, which the root takes no more either, still taken: the hub's kit answers with it.
	if err := fl.createStaged("acme", nil); err != nil {
		t.Fatalf("asked of a root without it: %v", err)
	}
	if _, ok := fl.dep("acme").Units["base"].Settings["size"]; ok {
		t.Fatal("size recorded for a root without it")
	}
}

// A restore taken up once its boxes have their backups back (its last apply cut off) runs that apply
// alone: nothing made again, nothing restored again.
func TestARestoreTakenUpAfterItsBackupsRunsItsLastApplyAlone(t *testing.T) {
	t.Parallel()
	fl := newFlows(t)
	ctx := context.Background()
	if err := fl.createStaged("acme", nil); err != nil {
		t.Fatal(err)
	}
	fl.armBackups()
	if err := fl.a.Backup(ctx, []string{"acme"}, BackupOpts{}); err != nil {
		t.Fatal(err)
	}
	set, _ := fl.a.latestSet(ctx, "acme")
	d := fl.dep("acme")
	d.Restore = &model.Restore{Set: set.Time, Restored: []string{"base"}}
	if err := fl.a.PutDeployment(ctx, d); err != nil {
		t.Fatal(err)
	}
	before := ids(fl)
	if err := fl.a.Restore(ctx, "acme", RestoreOpts{}); err != nil {
		t.Fatal(err)
	}
	if after := ids(fl); after["hub_server"] != before["hub_server"] {
		t.Fatal("made again")
	}
	for _, addr := range []string{"192.0.2.50", "192.0.2.51"} {
		if n := len(fl.f.Box(addr).Restored); n != 0 {
			t.Fatalf("%s restored again (%d)", addr, n)
		}
	}
	if fl.dep("acme").Restore != nil {
		t.Fatal("still under way")
	}
}

// failingSet is a store failing the write of a set's description after it stored it (its answer
// lost).
type failingSet struct{ store.Store }

func (f failingSet) Put(ctx context.Context, key string, data []byte) error {
	if strings.HasSuffix(key, "/set.json") {
		_ = f.Store.Put(ctx, key, data)
		return errors.New("the store went away")
	}
	return f.Store.Put(ctx, key, data)
}

func TestAnImportedBoxIsItsStateItsNameAndItsTwoFiles(t *testing.T) {
	t.Parallel()
	if b, err := ParseImportBox("base/hub=/a,b/h.tar,/e.age"); err != nil || b.Archive != "/a,b/h.tar" || b.Export != "/e.age" {
		t.Fatalf("a comma in the archive's path: %+v %v", b, err)
	}
	if b, err := ParseImportBox("relay.r1/hub=/a/b.tar,/a/e.age"); err != nil || b.Ref != (model.Ref{Unit: "relay", Name: "r1"}) || b.Box != "hub" || b.Archive != "/a/b.tar" || b.Export != "/a/e.age" {
		t.Fatalf("%+v %v", b, err)
	}
	for _, bad := range []string{"base/hub=a.tar", "base/hub=,e.age", "base/hub=a.tar,", "hub=a.tar,e.age", "Base/hub=a,e", "base.R/hub=a,e", "base/hub"} {
		if _, err := ParseImportBox(bad); err == nil {
			t.Errorf("%s taken", bad)
		}
	}
}

// A file a command line names is read from here first, then from the operator's directory.
func TestAFileACommandNamesIsReadFromHereFirst(t *testing.T) {
	here, home := t.TempDir(), t.TempDir()
	t.Chdir(here)
	writeFile(t, filepath.Join(here, "a"), "")
	writeFile(t, filepath.Join(home, "b"), "")
	a := &App{Home: home}
	if got := a.argPath("a"); got != "a" {
		t.Fatalf("here: %s", got)
	}
	if got := a.argPath("b"); got != filepath.Join(home, "b") {
		t.Fatalf("the operator's directory: %s", got)
	}
	if got := a.argPath("c"); got != "c" {
		t.Fatalf("in neither: %s", got)
	}
}

// A restore makes a stopped unit's boxes again running (its backups reach them over SSH). One under
// way is taken up alone: a plain create, a start, a unit's remove refuse it; --all leaves it, and
// backup --all fails for it; restore without --set takes up the set under way.
func TestARestoreUnderWayIsTakenUpAlone(t *testing.T) {
	t.Parallel()
	fl := newFlows(t)
	ctx := context.Background()
	if err := fl.createStaged("acme", nil); err != nil {
		t.Fatal(err)
	}
	fl.armBackups()
	if err := fl.a.Backup(ctx, []string{"acme"}, BackupOpts{}); err != nil {
		t.Fatal(err)
	}
	set, _ := fl.a.latestSet(ctx, "acme")
	if err := fl.a.Power(ctx, "acme", "off"); err != nil {
		t.Fatal(err)
	}
	if err := fl.a.Restore(ctx, "acme", RestoreOpts{}); err != nil {
		t.Fatal(err)
	}
	if p := fl.dep("acme").Units["base"].Settings["power"]; p != "on" {
		t.Fatalf("restored %v", p)
	}
	if err := fl.a.Add(ctx, "acme", "relay", "r1", CreateOpts{}); err != nil {
		t.Fatal(err)
	}
	// A later set, then the first one's restore under way.
	later := "20991231-000000"
	keys, _ := fl.a.Store.List(ctx, fl.a.Layout.Backups("acme")+set.Time+"/")
	for _, k := range keys {
		b, _ := fl.a.Store.Get(ctx, k)
		if strings.HasSuffix(k, "/set.json") {
			b = []byte(strings.Replace(string(b), set.Time, later, 1))
		}
		if err := fl.a.Store.Put(ctx, strings.Replace(k, set.Time, later, 1), b); err != nil {
			t.Fatal(err)
		}
	}
	d := fl.dep("acme")
	d.Restore = &model.Restore{Set: set.Time, Partial: true}
	if err := fl.a.PutDeployment(ctx, d); err != nil {
		t.Fatal(err)
	}
	upTake := "restore acme --set " + set.Time + " --partial takes it up"
	if err := fl.a.Create(ctx, "acme", CreateOpts{}); err == nil || !strings.Contains(err.Error(), upTake) {
		t.Fatalf("create: %v", err)
	}
	if _, err := fl.a.Targets(ctx, nil, true); err == nil || !strings.Contains(err.Error(), "ones a restore holds") {
		t.Fatalf("--all: %v", err)
	}
	// Alone, it fails --all, the operator's files sealed all the same.
	if err := fl.a.Store.Delete(ctx, fl.a.Layout.OperatorFiles()); err != nil {
		t.Fatal(err)
	}
	if err := fl.a.Backup(ctx, nil, BackupOpts{All: true}); err == nil || !strings.Contains(err.Error(), "not backed up: acme") {
		t.Fatalf("backup --all, held alone: %v", err)
	}
	if _, err := fl.a.Store.Get(ctx, fl.a.Layout.OperatorFiles()); err != nil {
		t.Fatalf("the operator's files not sealed: %v", err)
	}
	if err := fl.a.Backup(ctx, []string{"acme"}, BackupOpts{All: true}); err == nil || !strings.Contains(err.Error(), "not both") {
		t.Fatalf("--all with a slug: %v", err)
	}
	// Beside a deployment that backs up: --all backs it up, and fails for the one held.
	if err := fl.createStaged("zeta", nil); err != nil {
		t.Fatal(err)
	}
	if err := fl.a.Backup(ctx, nil, BackupOpts{All: true}); err == nil || !strings.Contains(err.Error(), "not backed up: acme") {
		t.Fatalf("backup --all: %v", err)
	}
	if s, _ := fl.a.latestSet(ctx, "zeta"); s == nil {
		t.Fatal("zeta not backed up")
	}
	if err := fl.a.Power(ctx, "acme", "on"); err == nil || !strings.Contains(err.Error(), upTake) {
		t.Fatalf("start: %v", err)
	}
	if err := fl.a.Remove(ctx, "acme", "relay", "r1"); err == nil || !strings.Contains(err.Error(), upTake) {
		t.Fatalf("a unit's remove: %v", err)
	}
	if err := fl.a.Restore(ctx, "acme", RestoreOpts{}); err != nil {
		t.Fatalf("the set under way, not the latest: %v", err)
	}
	if fl.dep("acme").Restore != nil {
		t.Fatal("still under way")
	}
}

// A box a create from a set restores that is not the set's own (its identity) is refused, naming
// the way out: a run again would restore it the same.
func TestACreateFromAnotherBoxsSetNamesItsWayOut(t *testing.T) {
	t.Parallel()
	fl := newFlows(t)
	ctx := context.Background()
	if err := fl.createStaged("acme", nil); err != nil {
		t.Fatal(err)
	}
	fl.armBackups()
	if err := fl.a.Backup(ctx, []string{"acme"}, BackupOpts{}); err != nil {
		t.Fatal(err)
	}
	set, _ := fl.a.latestSet(ctx, "acme")
	if err := fl.a.Remove(ctx, "acme", "", ""); err != nil {
		t.Fatal(err)
	}
	fl.f.Box("192.0.2.50").Commands["sudo sh -c 'gammactl identity'"] = remote.Result{Stdout: []byte("ca_sha256=bb22\nnode=hub-1\n")}
	err := fl.a.Create(ctx, "acme", CreateOpts{Stack: "staged", FromSet: set.Time, Options: Given{"join-key": {"jk-1234"}}})
	if err == nil || !strings.Contains(err.Error(), "not as itself") || !strings.Contains(err.Error(), "remove acme (the set is not of these boxes)") {
		t.Fatalf("got %v", err)
	}
	restored := len(fl.f.Box("192.0.2.50").Restored)
	for _, o := range []CreateOpts{{FromSet: set.Time}, {}} {
		if err := fl.a.Create(ctx, "acme", o); err == nil || !strings.Contains(err.Error(), "remove acme (the set is not of these boxes)") || strings.Contains(err.Error(), "not as itself") {
			t.Fatalf("taken up again (%+v): %v", o, err)
		}
	}
	if n := len(fl.f.Box("192.0.2.50").Restored); n != restored {
		t.Fatalf("restored again: %d, was %d", n, restored)
	}
	if err := fl.a.Remove(ctx, "acme", "", ""); err != nil {
		t.Fatalf("the way out named: %v", err)
	}
}

// A restore's check plans what the restore applies, a stopped unit started: a plan that destroys
// outside the remake addresses once the unit runs is refused before anything changes.
func TestARestoreChecksTheUnitItStarts(t *testing.T) {
	t.Parallel()
	fl := newFlows(t)
	ctx := context.Background()
	p := filepath.Join(fl.world, "testdata", "products", "gamma", "local", "main.tf")
	tf := mustRead(t, p)
	tf += "\n# Made again when a restore starts the unit: outside every remake.\nresource \"terraform_data\" \"started\" {\n  triggers_replace = var.restore_pending && var.power == \"on\" ? \"started\" : \"as it was\"\n}\n"
	if err := os.WriteFile(p, []byte(tf), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := fl.createStaged("acme", nil); err != nil {
		t.Fatal(err)
	}
	fl.armBackups()
	if err := fl.a.Backup(ctx, []string{"acme"}, BackupOpts{}); err != nil {
		t.Fatal(err)
	}
	if err := fl.a.Power(ctx, "acme", "off"); err != nil {
		t.Fatal(err)
	}
	err := fl.a.Restore(ctx, "acme", RestoreOpts{})
	if err == nil || !strings.Contains(err.Error(), "terraform_data.started") || !strings.Contains(err.Error(), "nothing was changed") {
		t.Fatalf("got %v", err)
	}
	if d := fl.dep("acme"); d.Restore != nil || d.Units["base"].Settings["power"] != "off" {
		t.Fatalf("changed: %+v %v", d.Restore, d.Units["base"].Settings["power"])
	}
	if fl.outputs("acme", model.Ref{Unit: "base"})["protected"] != true {
		t.Fatal("its protection lifted")
	}
}

// An option's from_export KEY no export of the unit's boxes holds, or that two of them hold with
// other values, is refused, by a create from the set and by a restore, before anything changes.
func TestAFromExportKeyIsInTheSetsExports(t *testing.T) {
	t.Parallel()
	fl := newFlows(t)
	ctx := context.Background()
	fl.armBackups()
	dir := t.TempDir()
	old, _ := age.GenerateX25519Identity()
	idf := filepath.Join(dir, "old.txt")
	writeFile(t, idf, old.String()+"\n")
	for i, c := range []struct{ want, edge, hub string }{
		{"no secrets export of base's boxes in the set (edge, hub) holds ADMIN", "", ""},
		{"the exports of base's boxes edge and hub hold ADMIN, each another", "  ADMIN: Adm1nOne\n", "  ADMIN: Adm1nTwo\n"},
	} {
		slug, want, exports := fmt.Sprintf("acme%d", i), c.want, []string{c.edge, c.hub}
		var boxes []ImportBox
		for i, b := range []string{"edge", "hub"} {
			d := t.TempDir()
			archive, exp := oldBackup(t, d, b, "2026.12.3-r1", old.Recipient(), "export: true\nsecrets:\n  KEY: "+b+"\n  STOWAGE_BACKUP_KEY: 0123\n"+exports[i])
			boxes = append(boxes, ImportBox{Ref: model.Ref{Unit: "base"}, Box: b, Archive: archive, Export: exp})
		}
		tm, err := fl.a.Import(ctx, slug, ImportOpts{Stack: "staged", Identity: idf, Boxes: boxes})
		if err != nil {
			t.Fatal(err)
		}
		if err := fl.a.Create(ctx, slug, CreateOpts{Stack: "staged", FromSet: tm, Options: Given{"join-key": {"jk-1234"}}}); err == nil || !strings.Contains(err.Error(), "--admin-password: "+want) {
			t.Errorf("%s: got %v", want, err)
		}
		if _, err := fl.a.Deployment(ctx, slug); err == nil {
			t.Fatal("recorded")
		}
	}
	// A restore: the set's exports lack it.
	if err := fl.createStaged("acme", nil); err != nil {
		t.Fatal(err)
	}
	op, _ := operator.ParseRecipient(fl.a.Env.Get("AGE_RECIPIENTS"))
	for _, addr := range []string{"192.0.2.50", "192.0.2.51"} {
		fl.f.Box(addr).Export, _ = operator.Seal([]byte("export: true\nsecrets:\n  KEY: x\n  STOWAGE_BACKUP_KEY: 0123\n"), []age.Recipient{op})
	}
	if err := fl.a.Backup(ctx, []string{"acme"}, BackupOpts{}); err != nil {
		t.Fatal(err)
	}
	before := ids(fl)
	if err := fl.a.Restore(ctx, "acme", RestoreOpts{}); err == nil || !strings.Contains(err.Error(), "acme/base: --admin-password: no secrets export of base's boxes in the set (edge, hub) holds ADMIN") {
		t.Fatalf("got %v", err)
	}
	if d := fl.dep("acme"); d.Restore != nil || !sameJSON(ids(fl), before) {
		t.Fatalf("changed: %+v", d.Restore)
	}
}

// An export's value is the secret as an operator file reads back: a block scalar's line break left out.
func TestAnExportValueKeepsNoLineBreak(t *testing.T) {
	t.Parallel()
	v, err := exportValue("base", map[string]*setBox{"hub": {export: "export: true\nsecrets:\n  ADMIN: |\n    s3cret\n"}}, "ADMIN")
	if err != nil || v != "s3cret" {
		t.Fatalf("%q %v", v, err)
	}
}
