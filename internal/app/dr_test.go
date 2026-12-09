package app

import (
	"archive/tar"
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"net"
	"os"
	"path/filepath"
	"strings"
	"syscall"
	"testing"
	"time"

	"filippo.io/age"

	"github.com/norvexlabs/stowage-deploy/internal/backup"
	"github.com/norvexlabs/stowage-deploy/internal/model"
	"github.com/norvexlabs/stowage-deploy/internal/operator"
	"github.com/norvexlabs/stowage-deploy/internal/plan"
	"github.com/norvexlabs/stowage-deploy/internal/remote"
	"github.com/norvexlabs/stowage-deploy/internal/remote/fake"
	"github.com/norvexlabs/stowage-deploy/internal/roots"
	"github.com/norvexlabs/stowage-deploy/internal/tofu"
)

// armBackups gives every fake box a backup (age objects for the backup identity), a secrets export
// marked an export (for the operators), and gamma's hub its identity and check.
func (fl *flows) armBackups() {
	fl.t.Helper()
	ctx := context.Background()
	bid, err := fl.a.keys().BackupRecipient(ctx)
	if err != nil {
		fl.t.Fatal(err)
	}
	br, _ := operator.ParseRecipient(bid)
	op, _ := operator.ParseRecipient(fl.a.Env.Get("AGE_RECIPIENTS"))
	for addr, b := range fl.f.Boxes {
		var buf bytes.Buffer
		tw := tar.NewWriter(&buf)
		for _, n := range []string{"etc.tar.zst.age", "db.pgdump.age"} {
			sealed, _ := operator.Seal([]byte(addr+n), []age.Recipient{br})
			tw.WriteHeader(&tar.Header{Name: n, Mode: 0o600, Size: int64(len(sealed)), Typeflag: tar.TypeReg})
			tw.Write(sealed)
		}
		tw.Close()
		b.Archive = buf.Bytes()
		b.Export, _ = operator.Seal([]byte("export: true\nsecrets:\n  KEY: "+addr+"\n  ADMIN: "+setAdmin+"\n"), []age.Recipient{op})
		b.Status = fake.Status("2026.12.3")
	}
	hub := fl.f.Box("192.0.2.50")
	hub.Commands["sudo sh -c 'gammactl identity'"] = remote.Result{Stdout: []byte("ca_sha256=aa11\nnode=hub-1\n")}
	hub.Commands["sudo sh -c 'gammactl check'"] = remote.Result{Stdout: []byte("front_ok=yes\nnode_ok=yes\nversion=1\n")}
}

// setAdmin is the ADMIN secret every box's export holds (gamma's admin-password takes it).
const setAdmin = "Adm1nFromTheSet"

// adminGiven is whether gamma's base root was given value as its admin password at its last apply.
func (fl *flows) adminGiven(value string) bool {
	return fl.outputs("acme", model.Ref{Unit: "base"})["admin_sha"] == sha(value)
}

func ids(fl *flows) map[string]any {
	v, _ := fl.outputs("acme", model.Ref{Unit: "base"})["ids"].(map[string]any)
	return v
}

// A backup takes one set: every made box's backup pulled over SSH (its sha256 checked) and stored
// under the layout, its secrets export stored, its identity recorded, set.json last. A restore
// from it, everything checked first, replaces every remake address at the set's release from the
// exports, pending the restore; gives each box its backup with the backup identity on standard
// input; compares the identities; then applies the unit with the restore no longer pending.
func TestABackupSetAndItsRestore(t *testing.T) {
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
	set, err := fl.a.latestSet(ctx, "acme")
	if err != nil || set == nil {
		t.Fatalf("%v %v", set, err)
	}
	u := set.Units["base"]
	if u == nil || len(u.Boxes) != 2 || u.Pin.Version != "2026.12.3" || u.Boxes["hub"].Identity["ca_sha256"] != "aa11" || u.Boxes["edge"].Identity != nil {
		t.Fatalf("set %+v", u)
	}
	for _, box := range []string{"hub", "edge"} {
		if _, err := fl.a.Store.Get(ctx, fl.a.Layout.Backup("acme", set.Time, "base", box)); err != nil {
			t.Fatal(err)
		}
		if _, err := fl.a.Store.Get(ctx, fl.a.Layout.Export("acme", set.Time, "base", box)); err != nil {
			t.Fatal(err)
		}
	}
	if _, err := fl.a.Store.Get(ctx, fl.a.Layout.OperatorFiles()); err != nil {
		t.Fatal("the operator's files not sealed with the backup")
	}
	before := ids(fl)
	if fl.adminGiven(setAdmin) {
		t.Fatal("the set's admin password before the restore")
	}
	if err := fl.a.Restore(ctx, "acme", RestoreOpts{}); err != nil {
		t.Fatal(err)
	}
	if b, _ := os.ReadFile(filepath.Join(fl.home, "secrets", "acme.admin")); string(b) != setAdmin+"\n" || !fl.adminGiven(setAdmin) {
		t.Fatalf("the admin password not the set's after its restore: %q", b)
	}
	after := ids(fl)
	if after["hub_server"] == before["hub_server"] || after["hub_install"] == before["hub_install"] {
		t.Fatalf("the remake addresses were not replaced: %v → %v", before, after)
	}
	bid, _ := fl.a.keys().BackupIdentity(ctx)
	for _, addr := range []string{"192.0.2.50", "192.0.2.51"} {
		b := fl.f.Box(addr)
		if len(b.Restored) != 1 || !bytes.HasPrefix(b.Restored[0], []byte(bid.Secret+"\n")) || !bytes.HasSuffix(b.Restored[0], b.Archive) {
			t.Fatalf("%s: restored %d", addr, len(b.Restored))
		}
		for _, c := range fl.f.Commands(addr) {
			if strings.Contains(c, "AGE-SECRET-KEY") {
				t.Fatalf("the backup identity on a command line: %s", c)
			}
		}
	}
	st, _ := fl.outputs("acme", model.Ref{Unit: "base"})["restore"].(map[string]any)
	if st["pending"] != false {
		t.Fatalf("still pending: %v", st)
	}
	if v := fl.dep("acme").Units["base"].Settings["restore_pending"]; v != false {
		t.Fatalf("recorded pending: %v", v)
	}
	// The identity a box comes back with is the set's, or the restore says so.
	fl.f.Box("192.0.2.50").Commands["sudo sh -c 'gammactl identity'"] = remote.Result{Stdout: []byte("ca_sha256=bb22\nnode=hub-1\n")}
	if err := fl.a.Restore(ctx, "acme", RestoreOpts{Set: set.Time}); err == nil || !strings.Contains(err.Error(), "not as itself") || !strings.Contains(err.Error(), "restore acme --set <another set holding base> (or remove acme)") {
		t.Fatalf("got %v", err)
	}
	if p := fl.dep("acme").Restore; p == nil || p.NotItself != "base" {
		t.Fatalf("recorded %+v", p)
	}
	// Nothing else applies it, and that set is never restored again; another set (of this box)
	// takes its place.
	for what, run := range map[string]func() error{
		"stop":         func() error { return fl.a.Power(ctx, "acme", "off") },
		"backup":       func() error { _, _, err := fl.a.backupOne(ctx, "acme", BackupOpts{}); return err },
		"the same set": func() error { return fl.a.Restore(ctx, "acme", RestoreOpts{Set: set.Time}) },
		"no set named": func() error { return fl.a.Restore(ctx, "acme", RestoreOpts{}) },
	} {
		if err := run(); err == nil || !strings.Contains(err.Error(), "was not the set's own") {
			t.Errorf("%s: %v", what, err)
		}
	}
	// A set without the pending unit's every box cannot take its place, --partial or not.
	lacking := "20991230-000000"
	part := *set
	part.Time = lacking
	part.Units = map[string]*backup.Unit{"base": {Product: set.Units["base"].Product, Pin: set.Units["base"].Pin, Boxes: map[string]*backup.Box{"edge": set.Units["base"].Boxes["edge"]}}}
	js, _ := json.Marshal(&part)
	if err := fl.a.Store.Put(ctx, fl.a.Layout.Set("acme", lacking), js); err != nil {
		t.Fatal(err)
	}
	if err := fl.a.Restore(ctx, "acme", RestoreOpts{Set: lacking, Partial: true}); err == nil || !strings.Contains(err.Error(), "no backup of base's box hub, which is pending its restore") {
		t.Fatalf("a set lacking it: %v", err)
	}
	if err := fl.a.Store.Delete(ctx, fl.a.Layout.Set("acme", lacking)); err != nil {
		t.Fatal(err)
	}
	other := "20991231-000000"
	keys, _ := fl.a.Store.List(ctx, fl.a.Layout.Backups("acme")+set.Time+"/")
	for _, k := range keys {
		b, _ := fl.a.Store.Get(ctx, k)
		if strings.HasSuffix(k, "/set.json") {
			b = []byte(strings.Replace(strings.Replace(string(b), set.Time, other, 1), "aa11", "bb22", 1))
		}
		if err := fl.a.Store.Put(ctx, strings.Replace(k, set.Time, other, 1), b); err != nil {
			t.Fatal(err)
		}
	}
	if err := fl.a.Restore(ctx, "acme", RestoreOpts{Set: other}); err != nil {
		t.Fatalf("another set: %v", err)
	}
	if fl.dep("acme").Restore != nil {
		t.Fatal("still under way")
	}
	if err := fl.a.Store.Delete(ctx, fl.a.Layout.Set("acme", other)); err != nil {
		t.Fatal(err)
	}
	fl.f.Box("192.0.2.50").Commands["sudo sh -c 'gammactl identity'"] = remote.Result{Stdout: []byte("ca_sha256=aa11\nnode=hub-1\n")}
	if err := fl.a.Restore(ctx, "acme", RestoreOpts{Set: set.Time}); err != nil {
		t.Fatal(err)
	}
	// A backup of a box that is no longer itself is refused, unless told it changed on purpose.
	fl.f.Box("192.0.2.50").Commands["sudo sh -c 'gammactl identity'"] = remote.Result{Stdout: []byte("ca_sha256=cc33\nnode=hub-1\n")}
	if err := fl.a.Backup(ctx, []string{"acme"}, BackupOpts{}); err == nil {
		t.Fatal("backed up over its sets")
	}
	if err := fl.a.Backup(ctx, []string{"acme"}, BackupOpts{NewIdentity: true}); err != nil {
		t.Fatal(err)
	}
}

// A restore checks everything before it changes anything: a backup that differs from its set's
// description stops it, nothing replaced; a deployment from a development checkout is refused.
func TestARestoreChecksBeforeItChangesAnything(t *testing.T) {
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
	// A stream cut short at an entry boundary is a well-formed tar: the box's own sha256 tells it.
	hub := fl.f.Box("192.0.2.50")
	hub.Info = []byte(`{"object":"o","sha256":"` + strings.Repeat("0", 64) + `","bytes":1,"release":{"version":"x"}}`)
	if err := fl.a.Backup(ctx, []string{"acme"}, BackupOpts{}); err == nil {
		t.Fatal("a backup that is not what the box wrote stored")
	}
	hub.Info = nil
	set, _ := fl.a.latestSet(ctx, "acme")
	before := ids(fl)
	k := fl.a.Layout.Backup("acme", set.Time, "base", "hub")
	b, _ := fl.a.Store.Get(ctx, k)
	fl.a.Store.Put(ctx, k, append(b, 0))
	if err := fl.a.Restore(ctx, "acme", RestoreOpts{}); err == nil || !strings.Contains(err.Error(), "sha256") {
		t.Fatalf("got %v", err)
	}
	if after := ids(fl); after["hub_install"] != before["hub_install"] {
		t.Fatal("changed before its checks")
	}
	fl.a.Store.Put(ctx, k, b)
	// The protection lift changes the protection alone: a unit whose settings moved since (here its
	// size) is refused at the lift, named, before anything is replaced.
	d := fl.dep("acme")
	d.Units["base"].Settings["size"] = "large"
	fl.a.PutDeployment(ctx, d)
	if err := fl.a.Restore(ctx, "acme", RestoreOpts{}); err == nil || !strings.Contains(err.Error(), "changes more than the protection") || !strings.Contains(err.Error(), "hub_server") {
		t.Fatalf("got %v", err)
	}
	if after := ids(fl); after["hub_install"] != before["hub_install"] {
		t.Fatal("replaced after a refused lift")
	}
	// A latest set that cannot be read stops a backup: never taken for no set.
	fl.a.Store.Put(ctx, fl.a.Layout.Set("acme", "29991231-235959"), []byte("{not json"))
	if err := fl.a.Backup(ctx, []string{"acme"}, BackupOpts{}); err == nil {
		t.Fatal("backed up past a latest set unread")
	}
	d = fl.dep("acme")
	d.Units["base"].Dev = &model.Dev{RootDir: "/x"}
	fl.a.PutDeployment(ctx, d)
	if err := fl.a.Restore(ctx, "acme", RestoreOpts{}); err == nil || !strings.Contains(err.Error(), "made from a local package directory (--root-dir): no restore") {
		t.Fatalf("got %v", err)
	}
}

// Rule 7 on a real plan: a restore whose -replace of the remake addresses would also replace a
// resource outside every remake (the hub's record, replaced with its server) is refused at its
// plan, naming it, and replaces nothing.
func TestARestoreThatWouldDestroyOutsideRemakeIsRefused(t *testing.T) {
	t.Parallel()
	fl := newFlows(t)
	ctx := context.Background()
	if err := fl.createStaged("acme", Given{"hub-record": {"on"}}); err != nil {
		t.Fatal(err)
	}
	fl.armBackups()
	if err := fl.a.Backup(ctx, []string{"acme"}, BackupOpts{}); err != nil {
		t.Fatal(err)
	}
	before := ids(fl)
	rec, _ := fl.a.Store.Get(ctx, fl.a.Layout.Deployment("acme"))
	for range 2 {
		err := fl.a.Restore(ctx, "acme", RestoreOpts{})
		if err == nil || !strings.Contains(err.Error(), "rule 7") || !strings.Contains(err.Error(), "terraform_data.hub_record") || !strings.Contains(err.Error(), "nothing was changed") {
			t.Fatalf("got %v", err)
		}
		if after := ids(fl); after["hub_server"] != before["hub_server"] || after["hub_install"] != before["hub_install"] {
			t.Fatalf("replaced past the refusal: %v → %v", before, after)
		}
		if p := fl.outputs("acme", model.Ref{Unit: "base"})["protected"]; p != true {
			t.Fatalf("its protection lifted before the refusal: %v", p)
		}
		if now, _ := fl.a.Store.Get(ctx, fl.a.Layout.Deployment("acme")); !bytes.Equal(now, rec) {
			t.Fatalf("the deployment's record changed:\n%s\n→\n%s", rec, now)
		}
	}
	for _, b := range []string{"192.0.2.50", "192.0.2.51"} {
		if n := len(fl.f.Box(b).Restored); n != 0 {
			t.Fatalf("%s: given a backup past the refusal", b)
		}
	}
}

type timeout struct{}

func (timeout) Error() string   { return "i/o timeout" }
func (timeout) Timeout() bool   { return true }
func (timeout) Temporary() bool { return true }

var _ net.Error = timeout{}

// check: per box, its status, its descriptor's check (*_ok yes), its closed ports from here (a
// network that answers for anything on the port SKIPPED, never passed), each taken checkable kit.
func TestACheckJudgesEachBox(t *testing.T) {
	t.Parallel()
	fl := newFlows(t)
	ctx := context.Background()
	if err := fl.createStaged("acme", nil); err != nil {
		t.Fatal(err)
	}
	fl.armBackups()
	fl.a.Dial = func(host string, port int) error {
		if host == control {
			return syscall.ECONNREFUSED
		}
		return timeout{}
	}
	lines, err := fl.a.Check(ctx, "acme")
	if err != nil {
		t.Fatalf("%v %v", lines, err)
	}
	text := ""
	for _, l := range lines {
		text += l.Verdict + " " + l.What + "\n"
	}
	for _, want := range []string{"ok base/hub: gamma-stow status: 2026.12.3 installed", "ok base/hub: front_ok", "ok base/hub: node_ok",
		"ok base/hub: 192.0.2.50:8443 closed from here", "ok base: kit edge-kit edge: proven", "ok base: kit hub-kit hub-kit: proven"} {
		if !strings.Contains(text, want) {
			t.Errorf("missing %q in\n%s", want, text)
		}
	}
	fl.a.Dial = func(string, int) error { return nil }
	lines, err = fl.a.Check(ctx, "acme")
	if !errors.Is(err, ErrCheckFailed) && err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(linesText(lines), "SKIPPED base/hub: 192.0.2.50:8443 not judged") {
		t.Fatalf("a network answering for anything taken for a judgement:\n%s", linesText(lines))
	}
	fl.f.Box("192.0.2.50").Status = []byte(`{"format": 2, "installed": {"version": "2026.12.3", "revision": 1}}`)
	fl.f.Box("192.0.2.50").Commands["sudo sh -c 'gammactl check'"] = remote.Result{Stdout: []byte("front_ok=no\n")}
	fl.f.Box("192.0.2.50").KitCheck["edge-kit"] = 1
	lines, err = fl.a.Check(ctx, "acme")
	if !errors.Is(err, ErrCheckFailed) || !strings.Contains(linesText(lines), "FAIL base/hub: front_ok=no") || !strings.Contains(linesText(lines), "FAIL base: kit edge-kit edge: not proven") ||
		!strings.Contains(linesText(lines), "FAIL base/hub: status --json: format 2, this stowage-deploy reads format 1 (a newer Stowage: upgrade stowage-deploy)") {
		t.Fatalf("%v\n%s", err, linesText(lines))
	}
}

func linesText(ls []CheckLine) string {
	s := ""
	for _, l := range ls {
		s += l.Verdict + " " + l.What + "\n"
	}
	return s
}

// release pins a product's release from the registry: its package fetched into the cache by the
// release's signature, each installer resolved by its descriptor's name on the package's channel;
// upgrade moves its units to the pin (a backup set first); another product's units are left, and
// units at their pins already are left alone.
func TestReleaseAndUpgrade(t *testing.T) {
	t.Parallel()
	fl := newFlows(t)
	ctx := context.Background()
	fl.createPair("acme")
	fl.rel.publish("alpha", "2026.12.4")
	d2 := "sha256:" + strings.Repeat("c", 64)
	fl.rel.installers[registryPrefix+"/alpha-hub-installer:2026.12.4"] = d2
	if err := fl.a.Release(ctx, "alpha", "2026.12.5", ReleaseOpts{}); err == nil || !strings.Contains(err.Error(), "no such version") {
		t.Fatalf("a release that is not there pinned: %v", err)
	}
	if err := fl.a.Release(ctx, "beta", "2026.12.4", ReleaseOpts{From: fromOf("alpha")}); err == nil || !strings.Contains(err.Error(), "the descriptor of alpha, not beta") {
		t.Fatalf("another product's package pinned: %v", err)
	}
	if err := fl.a.Release(ctx, "alpha", "2026.12.4", ReleaseOpts{}); err != nil {
		t.Fatal(err)
	}
	pin, err := model.ReadPin(fl.home, "alpha")
	if err != nil || pin.Version != "2026.12.4" || pin.Installers["hub"] != registryPrefix+"/alpha-hub-installer@"+d2 || pin.From != fromOf("alpha") ||
		pin.OpenTofu != packageOf("alpha", "2026.12.4") || pin.Revision != 1 || pin.Channel != "stable" || pin.SignedBy != signedBy {
		t.Fatalf("%+v %v", pin, err)
	}
	if _, err := os.Stat(filepath.Join(roots.Dir(fl.a.Cache, pin.Digest()), model.DescriptorFile)); err != nil {
		t.Fatalf("the package is not in the cache: %v", err)
	}
	// An installer whose release names another package than the one fetched is refused: a pin's
	// package and installers come from one release.
	fl.rel.packages[registryPrefix+"/alpha-hub-installer:2026.12.4"] = packageOf("alpha", "2026.12.9")
	if err := fl.a.Release(ctx, "alpha", "2026.12.4", ReleaseOpts{}); err == nil || !strings.Contains(err.Error(), "box hub: "+registryPrefix+"/alpha-hub-installer 2026.12.4 revision 1 names the package "+packageOf("alpha", "2026.12.9")+", not "+packageOf("alpha", "2026.12.4")) {
		t.Fatalf("got %v", err)
	}
	delete(fl.rel.packages, registryPrefix+"/alpha-hub-installer:2026.12.4")
	// The package's own installer is resolved at the revision fetched, never a later one.
	fl.rel.mu.Lock()
	fl.rel.resolved, fl.rel.revision = nil, 3
	fl.rel.mu.Unlock()
	if err := fl.a.Release(ctx, "alpha", "2026.12.4", ReleaseOpts{From: registryPrefix + "/alpha-hub-installer"}); err != nil {
		t.Fatal(err)
	}
	if got := strings.Join(fl.rel.resolved, ","); got != registryPrefix+"/alpha-hub-installer 2026.12.4 r3 stable" {
		t.Fatalf("resolved %s", got)
	}
	fl.rel.mu.Lock()
	fl.rel.revision = 1
	fl.rel.mu.Unlock()
	if err := fl.a.Release(ctx, "alpha", "2026.12.4", ReleaseOpts{From: fromOf("alpha")}); err != nil {
		t.Fatal(err)
	}
	for o, want := range map[ReleaseOpts]string{
		{}:                                 "a first release names --from <prefix>/<name>-installer",
		{From: "registry.example/p/delta"}: "is not an installer repository",
	} {
		if err := fl.a.Release(ctx, "delta", "2026.12.4", o); err == nil || !strings.Contains(err.Error(), want) {
			t.Fatalf("%+v: %v", o, err)
		}
	}
	fl.armBackups()
	if err := fl.a.Upgrade(ctx, []string{"acme"}, UpgradeOpts{Product: "alpha"}); err != nil {
		t.Fatal(err)
	}
	d := fl.dep("acme")
	if d.Units["hub"].Pin.Version != "2026.12.4" || d.Units["app"].Pin.Version != "2026.12.3" {
		t.Fatalf("%v %v", d.Units["hub"].Pin, d.Units["app"].Pin)
	}
	if b, _ := fl.outputs("acme", model.Ref{Unit: "hub"})["boxes"].(map[string]any)["hub"].(map[string]any)["version"].(string); b != "2026.12.4" {
		t.Fatalf("its box runs %s", b)
	}
	if set, _ := fl.a.latestSet(ctx, "acme"); set == nil || set.Units["hub"].Pin.Version != "2026.12.3" {
		t.Fatalf("no backup set first: %+v", set)
	}
	// A release of the same version again (a new revision: another installer) moves the units too.
	d3 := "sha256:" + strings.Repeat("e", 64)
	writeFile(t, model.PinPath(fl.home, "alpha"), strings.Replace(mustRead(t, model.PinPath(fl.home, "alpha")), d2, d3, 1))
	if err := fl.a.Upgrade(ctx, []string{"acme"}, UpgradeOpts{Product: "alpha", NoBackup: true}); err != nil {
		t.Fatal(err)
	}
	if got := fl.dep("acme").Units["hub"].Pin.Installers["hub"]; got != registryPrefix+"/alpha-hub-installer@"+d3 {
		t.Fatalf("not moved to the release again: %s", got)
	}
	// A pin the boxes' installers say does not come after what they run is refused before
	// anything: no backup, the record left.
	before := mustMarshal(t, fl.dep("acme"))
	sets, _ := fl.a.Store.List(ctx, fl.a.Layout.Backups("acme"))
	for _, b := range fl.f.Boxes {
		b.Older = map[string]bool{"2026.12.2": true}
		b.Status = fake.Status("2026.12.4") // what the upgrade above made it run
	}
	pinNow := mustRead(t, model.PinPath(fl.home, "alpha"))
	writeFile(t, model.PinPath(fl.home, "alpha"), strings.Replace(pinNow, "VERSION=2026.12.4", "VERSION=2026.12.2", 1))
	if err := fl.a.upgradeOne(ctx, "acme", UpgradeOpts{Product: "alpha"}); err == nil || !strings.Contains(err.Error(), "2026.12.2 on stable is no upgrade of 2026.12.4 revision 1, the release it runs") {
		t.Fatalf("got %v", err)
	}
	if after, _ := fl.a.Store.List(ctx, fl.a.Layout.Backups("acme")); len(after) != len(sets) || mustMarshal(t, fl.dep("acme")) != before {
		t.Fatal("a refused upgrade backed up or recorded")
	}
	writeFile(t, model.PinPath(fl.home, "alpha"), pinNow)
	if err := fl.a.Upgrade(ctx, nil, UpgradeOpts{All: true}); err != nil {
		t.Fatal(err)
	}
	if after := mustMarshal(t, fl.dep("acme")); after != before {
		t.Fatalf("a deployment at its pins changed:\n%s\n%s", before, after)
	}
	if set, _ := fl.a.latestSet(ctx, "acme"); set == nil || set.Units["hub"].Pin.Version != "2026.12.3" {
		t.Fatalf("a backup set made for no move: %+v", set)
	}
}

func mustMarshal(t *testing.T, d *model.Deployment) string {
	t.Helper()
	b, err := d.Marshal()
	if err != nil {
		t.Fatal(err)
	}
	return string(b)
}

// adopt takes up a deployment's units carried from another tool: planned at the pin, refused when
// the plan destroys or replaces anything; every other command refuses the deployment until then,
// and list shows it carried.
func TestAdoptRefusesADestroy(t *testing.T) {
	t.Parallel()
	fl := newFlows(t)
	ctx := context.Background()
	if err := fl.createStaged("acme", nil); err != nil {
		t.Fatal(err)
	}
	if err := fl.a.Adopt(ctx, "acme", nil); err == nil || !strings.Contains(err.Error(), "acme holds no unit carried from another tool") {
		t.Fatalf("got %v", err)
	}
	d := fl.dep("acme")
	b := d.Units["base"].Instance
	b.Pin, b.Applied, b.Carried = nil, false, true
	d.Taken = nil // what the carried record lacks: the edge's kit
	if err := fl.a.PutDeployment(ctx, d); err != nil {
		t.Fatal(err)
	}
	if err := fl.a.Power(ctx, "acme", "off"); err == nil || !strings.Contains(err.Error(), "acme: base carried from another tool: stowage-deploy adopt acme first") {
		t.Fatalf("a carried unit run: %v", err)
	}
	if rows, err := fl.a.List(ctx); err != nil || !rows[0].Carried || rows[0].OffPin || !strings.Contains(strings.Join(rows[0].Units, ","), "base gamma (carried)") {
		t.Fatalf("%+v %v", rows, err)
	}
	if slugs, err := fl.a.Targets(ctx, nil, true); err == nil || !strings.Contains(err.Error(), "no deployment but carried ones") || len(slugs) != 0 {
		t.Fatalf("--all took a carried deployment: %v %v", slugs, err)
	}
	// --all leaves the carried one and keeps the others, a record that does not read among them
	// (its own run fails, named).
	if err := fl.a.Store.Put(ctx, fl.a.Layout.Deployment("broken"), []byte("{")); err != nil {
		t.Fatal(err)
	}
	if err := fl.a.Store.Put(ctx, fl.a.Layout.Deployment("zeta"), []byte(`{"format": 2, "slug": "zeta", "stack": "staged", "cloud": "local", "location": "z1", "units": {}}`)); err != nil {
		t.Fatal(err)
	}
	if slugs, err := fl.a.Targets(ctx, nil, true); err != nil || strings.Join(slugs, ",") != "broken,zeta" {
		t.Fatalf("%v %v", slugs, err)
	}
	for _, k := range []string{fl.a.Layout.Deployment("broken"), fl.a.Layout.Deployment("zeta")} {
		if err := fl.a.Store.Delete(ctx, k); err != nil {
			t.Fatal(err)
		}
	}
	if _, err := fl.a.OperatorFiles(ctx); err != nil { // a carried unit has no package to read yet
		t.Fatalf("the operator's files with a carried unit: %v", err)
	}
	err := fl.a.Adopt(ctx, "acme", nil)
	if err == nil || !strings.Contains(err.Error(), "destroys or replaces") || !strings.Contains(err.Error(), "edge_install[0]") {
		t.Fatalf("got %v", err)
	}
	if !fl.made("acme", model.Ref{Unit: "base"}, "edge") {
		t.Fatal("applied the refused plan")
	}
	d, err = fl.a.Record(ctx, "acme")
	if err != nil || !d.Units["base"].Carried || d.Units["base"].Pin != nil {
		t.Fatalf("a refused adopt recorded: %+v %v", d.Units["base"].Instance, err)
	}
	d.Taken = []string{"base:edge-kit", "base:hub-kit"}
	fl.a.PutDeployment(ctx, d)
	if err := fl.a.Adopt(ctx, "acme", nil); err != nil {
		t.Fatal(err)
	}
	if i := fl.dep("acme").Units["base"].Instance; i.Carried || !i.Applied || i.Pin.Version != "2026.12.3" {
		t.Fatalf("adopted as %+v", i)
	}
}

// bootstrap makes an empty directory an operator's again from the store and the age identity
// alone: .env, the stacks, the pins, the files .env names, the options' operator files, with no
// descriptor or pin read first.
func TestBootstrapNeedsTheStoreAndTheIdentityAlone(t *testing.T) {
	t.Parallel()
	fl := newFlows(t)
	ctx := context.Background()
	if err := fl.createStaged("acme", nil); err != nil {
		t.Fatal(err)
	}
	fresh := t.TempDir()
	v := map[string]string{"PROVIDER": "local", "LOCAL_STORE_DIR": fl.a.Env.Get("LOCAL_STORE_DIR"), "AGE_IDENTITY_FILE": fl.a.Env.Get("AGE_IDENTITY_FILE")}
	user := t.TempDir() // the second machine's home directory
	if err := Bootstrap(ctx, fresh, user, v); err != nil {
		t.Fatal(err)
	}
	for _, f := range []string{".env", "stacks/staged.yaml", "stacks/pair.yaml", "pins/alpha.env", "pins/gamma.env", "secrets/acme.join"} {
		want, _ := os.ReadFile(filepath.Join(fl.home, f))
		got, err := os.ReadFile(filepath.Join(fresh, f))
		if err != nil || !bytes.Equal(got, want) {
			t.Errorf("%s: %v", f, err)
		}
	}
	// SSH_KEY_FILE (~/keys/id) and its .pub, under the second machine's home.
	for _, f := range []string{"keys/id", "keys/id.pub"} {
		want, _ := os.ReadFile(filepath.Join(fl.user, f))
		got, err := os.ReadFile(filepath.Join(user, f))
		if err != nil || !bytes.Equal(got, want) {
			t.Errorf("~/%s: %v", f, err)
		}
	}
	if _, err := backup.Parse("x", []byte("{}")); err == nil {
		t.Fatal("an empty set taken")
	}
}

// adopt's plan is refused when it destroys or replaces anything, takes away an input its state
// gives (unless that install's input is dropped) or gives one another value, every one named in one
// refusal, keys never values; one known only at the apply is warned of; an input added passes.
func TestAdoptKeepsEveryInputItsInstallsRunWith(t *testing.T) {
	t.Parallel()
	ref := model.Ref{Unit: "base"}
	const addr = `module.b["x: y"].stowage_vm_install.vm`
	planOf := func(before, after, unknown string) *plan.Plan {
		p, err := plan.Parse([]byte(`{"format_version":"1.2","resource_changes":[{"address":"module.b[\"x: y\"].stowage_vm_install.vm","mode":"managed",` +
			`"type":"stowage_vm_install","change":{"actions":["update"],"before":{"inputs":{` + before + `}},"after":{"inputs":{` + after + `}},"after_unknown":` + unknown + `}},` +
			`{"address":"m.other","mode":"managed","type":"stowage_docker_install","change":{"actions":["update"],"before":{"inputs":{"TOKEN":"o"}},"after":{"inputs":{}},"after_unknown":{}}}]}`))
		if err != nil {
			t.Fatal(err)
		}
		return p
	}
	var unchecked map[string]bool
	keeps := func(p *plan.Plan, drop ...string) (map[string]bool, error) {
		dropped, matched := map[string]bool{}, map[string]bool{}
		unchecked = map[string]bool{}
		for _, d := range drop {
			dropped[d] = true
		}
		return matched, adoptKeeps("acme", ref, p, dropped, matched, unchecked)
	}
	_, err := keeps(planOf(`"A":"1","TOKEN":"s3cret","MAIL":"a"`, `"A":"1","MAIL":"b"`, `{}`))
	if err == nil || !strings.Contains(err.Error(), "acme/base: adopting it takes away (or empties) inputs its installs run with ('base: m.other: TOKEN', 'base: "+addr+": TOKEN'), which the provider would give empty; it gives inputs its installs run with another value ('base: "+addr+": MAIL')") ||
		strings.Contains(err.Error(), "s3cret") {
		t.Fatalf("got %v", err)
	}
	// A drop is one install's input: the other install's TOKEN is still refused.
	matched, err := keeps(planOf(`"A":"1","TOKEN":"s3cret"`, `"A":"1"`, `{}`), "base: "+addr+": TOKEN", "relay.r1: "+addr+": TOKEN")
	if err == nil || !strings.Contains(err.Error(), "('base: m.other: TOKEN')") || !matched["base: "+addr+": TOKEN"] || matched["relay.r1: "+addr+": TOKEN"] {
		t.Fatalf("got %v %v", err, matched)
	}
	if _, err := keeps(planOf(`"A":"1","TOKEN":"s3cret"`, `"A":"1","NEW":"2"`, `{"inputs":{"TOKEN":true}}`), "base: m.other: TOKEN"); err != nil {
		t.Fatalf("an input known at the apply, or added, refused: %v", err)
	}
	if !unchecked["base: "+addr+": TOKEN"] || len(unchecked) != 1 {
		t.Fatalf("not left to warn of: %v", unchecked)
	}
	// Replaced too: one refusal names the replacement and the inputs.
	both, perr := plan.Parse([]byte(`{"format_version":"1.2","resource_changes":[{"address":"m.vm","mode":"managed","type":"stowage_vm_install","change":{"actions":["update"],"before":{"inputs":{"MAIL":"a"}},"after":{"inputs":{"MAIL":"b"}},"after_unknown":{}}},` +
		`{"address":"m.ip","mode":"managed","type":"x_ip","change":{"actions":["delete","create"],"before":{},"after":{},"after_unknown":{}}}]}`))
	if perr != nil {
		t.Fatal(perr)
	}
	if _, err := keeps(both); err == nil || !strings.Contains(err.Error(), "adopting it destroys or replaces m.ip (moved blocks carry the addresses); it gives inputs its installs run with another value ('base: m.vm: MAIL')") ||
		strings.Contains(err.Error(), "--drop") {
		t.Fatalf("got %v", err)
	}
	if a, k, ok := cutLast(addr+": TOKEN", ": "); !ok || a != addr || k != "TOKEN" {
		t.Fatalf("%q %q", a, k)
	}
	if got := unmatchedDrops(map[string]bool{"a: X": true, "b: Y": true}, map[string]bool{"a: X": true}); strings.Join(got, ",") != "b: Y" {
		t.Fatalf("%v", got)
	}
}

// A --drop that does not name one install's input as adopt names it is refused before anything.
func TestAdoptRefusesAMalformedDrop(t *testing.T) {
	t.Parallel()
	a := &App{}
	for _, d := range []string{"TOKEN", "hub.TOKEN", "m.vm: TOKEN", ": m.vm: TOKEN", "base: : TOKEN", "base: m.vm: TO-KEN", "base: m.vm: tls", "a b: m.vm: TOKEN"} {
		if err := a.Adopt(context.Background(), "acme", []string{d}); err == nil || !strings.Contains(err.Error(), "an install's input as adopt names it") {
			t.Errorf("%q: %v", d, err)
		}
	}
}

// A backup takes its set's time for itself before it writes anything: one started in a second
// another backup of the deployment took is refused, and writes nothing into that set.
func TestTwoBackupsNeverShareASet(t *testing.T) {
	t.Parallel()
	fl := newFlows(t)
	ctx := context.Background()
	if err := fl.createStaged("acme", nil); err != nil {
		t.Fatal(err)
	}
	fl.armBackups()
	// A backup that fails gives its second back and removes what it stored (edge's, before hub failed).
	hub := fl.f.Box("192.0.2.50")
	archive := hub.Archive
	hub.Archive = nil
	if _, _, err := fl.a.backupOne(ctx, "acme", BackupOpts{}); err == nil {
		t.Fatal("backed up a box with no backup")
	}
	hub.Archive = archive
	before, _ := fl.a.Store.List(ctx, fl.a.Layout.Backups("acme"))
	if len(before) > 0 {
		t.Fatalf("a failed backup left %v", before)
	}
	left := map[string]bool{}
	for _, k := range before {
		left[k] = true
	}
	now := time.Now().UTC()
	for i := 0; i < 30; i++ { // the seconds this run may start in, taken by another
		ts := now.Add(time.Duration(i) * time.Second).Format(backup.TimeFormat)
		if err := fl.a.Store.PutNew(ctx, fl.a.Layout.Claim("acme", ts), []byte("other")); err != nil {
			t.Fatal(err)
		}
	}
	_, _, err := fl.a.backupOne(ctx, "acme", BackupOpts{})
	if err == nil || !strings.Contains(err.Error(), "another backup of acme started this second") {
		t.Fatalf("got %v", err)
	}
	keys, _ := fl.a.Store.List(ctx, fl.a.Layout.Backups("acme"))
	for _, k := range keys {
		if !strings.HasSuffix(k, "/claimed") && !left[k] {
			t.Fatalf("written into another's set: %s", k)
		}
	}
}

// adopt takes up the carried units alone: a unit taken up already (a run that stopped after it)
// keeps its record, whatever its product's pin says now.
func TestAdoptLeavesTheUnitsNotCarried(t *testing.T) {
	t.Parallel()
	fl := newFlows(t)
	ctx := context.Background()
	fl.createPair("acme")
	d := fl.dep("acme")
	d.Units["hub"].Pin, d.Units["hub"].Applied, d.Units["hub"].Carried = nil, false, true
	d.Units["app"].Pin.Revision = 7 // its own record, not its product's pin
	if err := fl.a.PutDeployment(ctx, d); err != nil {
		t.Fatal(err)
	}
	if err := fl.a.Adopt(ctx, "acme", nil); err != nil {
		t.Fatal(err)
	}
	d = fl.dep("acme")
	if d.Units["app"].Pin.Revision != 7 || d.Units["hub"].Carried || d.Units["hub"].Pin == nil {
		t.Fatalf("hub %+v, app %+v", d.Units["hub"].Instance, d.Units["app"].Pin)
	}
}

// Every carried unit opens at its product's pin from the start: a unit adopted first reads the
// handoffs of a unit still carried, and the record gives each its pin once it is applied.
func TestAdoptTakesUpUnitsCarriedTogether(t *testing.T) {
	t.Parallel()
	fl := newFlows(t)
	ctx := context.Background()
	fl.createPair("acme")
	d := fl.dep("acme")
	for _, u := range []string{"hub", "app"} {
		d.Units[u].Pin, d.Units[u].Applied, d.Units[u].Carried = nil, false, true
	}
	if err := fl.a.PutDeployment(ctx, d); err != nil {
		t.Fatal(err)
	}
	// Never back: a pin the boxes' installers say does not come after what they run is refused
	// before anything is planned, the record left carried.
	for _, b := range fl.f.Boxes {
		b.Older = map[string]bool{"2026.12.3": true}
	}
	if err := fl.a.Adopt(ctx, "acme", nil); err == nil || !strings.Contains(err.Error(), "acme/hub: box hub: 2026.12.3 on stable is no upgrade of") {
		t.Fatalf("got %v", err)
	}
	if rec, _ := fl.a.Record(ctx, "acme"); !rec.Units["hub"].Carried || rec.Units["hub"].Pin != nil {
		t.Fatalf("a refused adopt recorded: %+v", rec.Units["hub"].Instance)
	}
	for _, b := range fl.f.Boxes {
		b.Older = nil
	}
	// A box that does not answer: the hint names the tool that made a carried unit.
	boxes := fl.f.Boxes
	fl.f.Boxes = map[string]*fake.Box{}
	if err := fl.a.Adopt(ctx, "acme", nil); err == nil || !strings.Contains(err.Error(), "start it with the tool that made it") {
		t.Fatalf("got %v", err)
	}
	fl.f.Boxes = boxes
	if err := fl.a.Adopt(ctx, "acme", nil); err != nil {
		t.Fatal(err)
	}
	d = fl.dep("acme")
	for _, u := range []string{"hub", "app"} {
		if i := d.Units[u].Instance; i.Carried || !i.Applied || i.Pin == nil {
			t.Fatalf("%s: %+v", u, i)
		}
	}
}

// upgrade --no-backup needs the new release alone: the boxes are asked at the pin they move to,
// the release they leave never opened (its package gone from the cache, and from the registry).
func TestAnUpgradeNeedsTheNewReleaseAlone(t *testing.T) {
	t.Parallel()
	fl := newFlows(t)
	ctx := context.Background()
	fl.createPair("acme")
	fl.rel.publish("alpha", "2026.12.4")
	if err := fl.a.Release(ctx, "alpha", "2026.12.4", ReleaseOpts{}); err != nil {
		t.Fatal(err)
	}
	old := fl.dep("acme").Units["hub"].Pin
	if err := os.RemoveAll(roots.Dir(fl.a.Cache, old.Digest())); err != nil {
		t.Fatal(err)
	}
	fl.rel.mu.Lock()
	delete(fl.rel.published, "alpha 2026.12.3") // the registry no longer gives it
	fl.rel.mu.Unlock()
	if err := fl.a.upgradeOne(ctx, "acme", UpgradeOpts{Product: "alpha", NoBackup: true}); err != nil {
		t.Fatal(err)
	}
	if v := fl.dep("acme").Units["hub"].Pin.Version; v != "2026.12.4" {
		t.Fatalf("at %s", v)
	}
}

// With no tofu on PATH, a backup is refused before it writes anything to the store — no set time
// claimed — naming the program, the PATH it looked in and why; check too. backup import, which runs
// no OpenTofu, still imports. tofu.Binary is a package variable: not parallel.
func TestACommandRunningOpenTofuIsRefusedWithoutItBeforeItWritesAnything(t *testing.T) {
	fl := newFlows(t)
	ctx := context.Background()
	if err := fl.createStaged("acme", nil); err != nil {
		t.Fatal(err)
	}
	w := &writes{Store: fl.a.Store}
	fl.a.Store = w
	bin := tofu.Binary
	tofu.Binary = "no-such-tofu-here"
	t.Cleanup(func() { tofu.Binary = bin })
	_, _, err := fl.a.backupOne(ctx, "acme", BackupOpts{})
	if err == nil || !strings.Contains(err.Error(), "OpenTofu (no-such-tofu-here) cannot be run from PATH=") || !strings.Contains(err.Error(), "executable file not found") {
		t.Fatalf("got %v", err)
	}
	if n := w.now(); n != 0 {
		t.Fatalf("%d writes to the store before the refusal", n)
	}
	if _, err := fl.a.Check(ctx, "acme"); err == nil || !strings.Contains(err.Error(), "cannot be run from PATH") {
		t.Fatalf("check: %v", err)
	}
	// Refused once, as a whole: not each deployment "not backed up".
	if err := fl.a.Backup(ctx, nil, BackupOpts{All: true}); err == nil || !strings.HasPrefix(err.Error(), "OpenTofu (no-such-tofu-here) cannot be run from PATH") || strings.Contains(err.Error(), "not backed up") {
		t.Fatalf("backup --all: %v", err)
	}
	if n := w.now(); n != 0 {
		t.Fatalf("%d writes to the store before the refusal", n)
	}
	// A path given: named itself, no PATH searched.
	tofu.Binary = filepath.Join(t.TempDir(), "tofu")
	if _, err := fl.a.Check(ctx, "acme"); err == nil || !strings.Contains(err.Error(), "OpenTofu "+tofu.Binary+" cannot be run: ") || strings.Contains(err.Error(), "PATH=") {
		t.Fatalf("a path: %v", err)
	}
	tofu.Binary = "no-such-tofu-here"

	dir := t.TempDir()
	old, _ := age.GenerateX25519Identity()
	idf := filepath.Join(dir, "old.txt")
	writeFile(t, idf, old.String()+"\n")
	fl.armBackups()
	if _, err := fl.a.Import(ctx, "bcme", ImportOpts{Stack: "staged", Identity: idf, Boxes: importBoxes(t, dir, old.Recipient(), "2026.12.3-r1", "hub", "edge")}); err != nil {
		t.Fatalf("backup import without tofu: %v", err)
	}
}
