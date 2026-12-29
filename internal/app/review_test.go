package app

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/norvexlabs/stowage-deploy/internal/model"
	"github.com/norvexlabs/stowage-deploy/internal/plan"
	"github.com/norvexlabs/stowage-deploy/internal/provider/localtest"
	"github.com/norvexlabs/stowage-deploy/internal/unit"
)

// A handoff taken and not proven is recorded so; the create is not made. Run again, its check
// runs again: proven, the create goes on and is made.
func TestAnUnprovenHandoffIsCheckedAgain(t *testing.T) {
	t.Parallel()
	fl := newFlows(t)
	ctx := context.Background()
	hub := fl.f.Box("192.0.2.50")
	hub.KitCheck["edge-kit"] = 1
	if err := fl.createStaged("acme", nil); !errors.Is(err, ErrNotProven) {
		t.Fatalf("got %v", err)
	}
	d := fl.dep("acme")
	if !d.IsTaken(model.Ref{Unit: "base"}, "edge-kit") || !d.IsUnproven(model.Ref{Unit: "base"}, "edge-kit") {
		t.Fatalf("taken %v, unproven %v", d.Taken, d.Unproven)
	}
	if err := fl.a.Create(ctx, "acme", CreateOpts{}); !errors.Is(err, ErrNotProven) {
		t.Fatalf("made while not proven: %v", err)
	}
	hub.KitCheck["edge-kit"] = 0
	if err := fl.a.Create(ctx, "acme", CreateOpts{}); err != nil {
		t.Fatal(err)
	}
	if d := fl.dep("acme"); len(d.Unproven) != 0 || len(hub.Kits) != 1 {
		t.Fatalf("unproven %v, kits %d", d.Unproven, len(hub.Kits))
	}
}

// A handoff whose target box no unit holds yet waits: the create is made without it. add makes the
// unit, the kit given at its first install, its answer the option another unit was made with.
// remove forgets the kit with the unit, so the unit added again takes a kit again.
func TestAHandoffWaitsForItsUnitAndGoesWithIt(t *testing.T) {
	t.Parallel()
	fl := newFlows(t)
	ctx := context.Background()
	if err := fl.a.Create(ctx, "acme", CreateOpts{Stack: "pair", Options: Given{"size": {"large"}}}); err != nil {
		t.Fatalf("a handoff with no target refused the create: %v", err)
	}
	hub := fl.f.Box("192.0.2.10")
	if len(hub.Kits) != 0 {
		t.Fatal("a kit issued for no unit")
	}
	if err := fl.a.Add(ctx, "acme", "app", "", CreateOpts{}); err != nil {
		t.Fatal(err)
	}
	if len(hub.Kits) != 1 {
		t.Fatalf("kits %d", len(hub.Kits))
	}
	if ans, _ := hub.Kits[0].Request["answers"].(map[string]any); ans["SIZE"] != "large" {
		t.Fatalf("answered from another unit's option: %v", hub.Kits[0].Request)
	}
	if !fl.dep("acme").IsTaken(model.Ref{Unit: "hub"}, "app-kit") {
		t.Fatalf("taken %v", fl.dep("acme").Taken)
	}
	if err := fl.a.Remove(ctx, "acme", "app", ""); err != nil {
		t.Fatal(err)
	}
	if d := fl.dep("acme"); d.IsTaken(model.Ref{Unit: "hub"}, "app-kit") {
		t.Fatalf("the kit of a unit removed still taken: %v", d.Taken)
	}
	if err := fl.a.Add(ctx, "acme", "app", "", CreateOpts{}); err != nil {
		t.Fatal(err)
	}
	if len(hub.Kits) != 2 {
		t.Fatalf("the unit added again took no kit: %d", len(hub.Kits))
	}
}

// A restore records itself under way: cut off, the same restore taken up skips the units done;
// another set is refused while one is under way. A made box the set lacks refuses the restore,
// unless partial.
func TestARestoreIsTakenUpWhereItStopped(t *testing.T) {
	t.Parallel()
	fl := newFlows(t)
	ctx := context.Background()
	if err := fl.createStaged("acme", nil); err != nil {
		t.Fatal(err)
	}
	if err := fl.a.Add(ctx, "acme", "relay", "r1", CreateOpts{}); err != nil {
		t.Fatal(err)
	}
	fl.armBackups()
	if err := fl.a.Backup(ctx, []string{"acme"}, BackupOpts{}); err != nil {
		t.Fatal(err)
	}
	time.Sleep(1100 * time.Millisecond)
	if err := fl.a.Backup(ctx, []string{"acme"}, BackupOpts{}); err != nil {
		t.Fatal(err)
	}
	keys, _ := fl.a.Store.List(ctx, fl.a.Layout.Backups("acme"))
	var times []string
	for _, k := range keys {
		if strings.HasSuffix(k, "/set.json") {
			times = append(times, strings.TrimSuffix(strings.TrimPrefix(k, fl.a.Layout.Backups("acme")), "/set.json"))
		}
	}
	if len(times) != 2 {
		t.Fatalf("sets %v", times)
	}
	relay := fl.f.Box("192.0.2.10")
	relay.RestoreFails = 1
	if err := fl.a.Restore(ctx, "acme", RestoreOpts{}); err == nil {
		t.Fatal("restored with a failing box")
	}
	d := fl.dep("acme")
	if d.Restore == nil || d.Restore.Set != times[1] || strings.Join(d.Restore.Done, ",") != "base" {
		t.Fatalf("under way: %+v", d.Restore)
	}
	if err := fl.a.Restore(ctx, "acme", RestoreOpts{Set: times[0]}); err == nil || !strings.Contains(err.Error(), "under way") {
		t.Fatalf("another set taken while one is under way: %v", err)
	}
	if err := fl.a.Restore(ctx, "acme", RestoreOpts{}); err != nil {
		t.Fatal(err)
	}
	if n := len(fl.f.Box("192.0.2.50").Restored); n != 1 {
		t.Fatalf("a unit done restored again: %d", n)
	}
	if d := fl.dep("acme"); d.Restore != nil {
		t.Fatalf("still under way: %+v", d.Restore)
	}
	if err := fl.a.Add(ctx, "acme", "relay", "r2", CreateOpts{}); err != nil {
		t.Fatal(err)
	}
	if err := fl.a.Restore(ctx, "acme", RestoreOpts{}); err == nil || !strings.Contains(err.Error(), "relay.r2/hub") {
		t.Fatalf("a box the set lacks left as it is: %v", err)
	}
	if err := fl.a.Restore(ctx, "acme", RestoreOpts{Partial: true}); err != nil {
		t.Fatal(err)
	}
}

// create on a deployment made already takes no other value for its units' options (a change is
// reconfigure's); the same one is taken.
func TestACreateTakenUpChangesNoOption(t *testing.T) {
	t.Parallel()
	fl := newFlows(t)
	ctx := context.Background()
	if err := fl.createStaged("acme", Given{"size": {"small"}}); err != nil {
		t.Fatal(err)
	}
	if err := fl.a.Create(ctx, "acme", CreateOpts{Options: Given{"size": {"large"}}}); err == nil || !strings.Contains(err.Error(), "reconfigure") {
		t.Fatalf("got %v", err)
	}
	if err := fl.a.Create(ctx, "acme", CreateOpts{Options: Given{"size": {"small"}}}); err != nil {
		t.Fatal(err)
	}
	if s := fl.dep("acme").Units["base"].Settings["size"]; s != "small" {
		t.Fatalf("size %v", s)
	}
}

// A start on a record already on still waits for every box to be ready.
func TestAStartOnARecordOnWaitsForReady(t *testing.T) {
	t.Parallel()
	fl := newFlows(t)
	fl.createPair("acme")
	box := fl.f.Box("192.0.2.10")
	box.Unready = 1
	before := len(fl.f.Commands("192.0.2.10"))
	if err := fl.a.Power(context.Background(), "acme", "on"); err != nil {
		t.Fatal(err)
	}
	n := 0
	for _, c := range fl.f.Commands("192.0.2.10")[before:] {
		if c == "sudo alpha-stow health" {
			n++
		}
	}
	if n != 2 {
		t.Fatalf("health probed %d times", n)
	}
}

// Rule 10: a plan naming a cloud resource as another unit's state does is refused before it is
// applied.
func TestAResourceNameOfAnotherUnitIsRefused(t *testing.T) {
	t.Parallel()
	fl := newFlows(t)
	if err := fl.createStaged("acme", nil); err != nil {
		t.Fatal(err)
	}
	d := fl.dep("acme")
	d.Units["relay"] = &model.Unit{Product: "alpha", Instances: map[string]*model.Instance{}}
	r := fl.a.newRun(context.Background(), d, mustStack(t, fl.a, "staged"))
	r.names["base"] = map[[2]string]string{{"cloud_ip", "acme"}: "module.vm.cloud_ip.vm"}
	p, err := plan.Parse([]byte(`{"resource_changes": [{"mode": "managed", "type": "cloud_ip", "address": "module.x.cloud_ip.vm",
	  "change": {"actions": ["create"], "after": {"name": "acme"}}}]}`))
	if err != nil {
		t.Fatal(err)
	}
	err = r.disjoint(model.Ref{Unit: "relay", Name: "r1"})(&unit.Planned{Plan: p})
	if err == nil || !strings.Contains(err.Error(), `cloud_ip "acme"`) {
		t.Fatalf("got %v", err)
	}
}

// remove cleans up each unit by its resource name (contract rule 10): the bare slug for the
// stack's first unit create makes, <slug>-<name> for a repeated instance. The deployment's
// operator files go with it: a create of its slug again never takes them.
func TestRemoveCleansByResourceNameAndTakesItsOperatorFiles(t *testing.T) {
	t.Parallel()
	fl := newFlows(t)
	ctx := context.Background()
	if err := fl.createStaged("acme", nil); err != nil {
		t.Fatal(err)
	}
	if err := fl.a.Add(ctx, "acme", "relay", "r1", CreateOpts{}); err != nil {
		t.Fatal(err)
	}
	if err := fl.a.Remove(ctx, "acme", "", ""); err != nil {
		t.Fatal(err)
	}
	if got := strings.Join(fl.a.clouds[localtest.Name].(*localtest.Local).Cleaned, ","); got != "acme-r1,acme" {
		t.Fatalf("cleaned %s", got)
	}
	join := filepath.Join(fl.home, "secrets", "acme.join")
	if _, err := os.Stat(join); err == nil {
		t.Fatal("its operator file is left")
	}
	writeFile(t, join, "jk-left-by-someone\n")
	if err := fl.a.Create(ctx, "acme", CreateOpts{Stack: "staged", Options: Given{"proof-dir": {t.TempDir()}}}); err == nil || !strings.Contains(err.Error(), "is there already") {
		t.Fatalf("a stale operator file taken: %v", err)
	}
}
