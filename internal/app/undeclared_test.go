package app

import (
	"context"
	"io/fs"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/norvexlabs/stowage-deploy/internal/model"
)

// A unit whose state holds a destroy step its root no longer declares (a terraform_data whose
// destroy-time provisioner stands for a VM's stop before its disks go, dropped by a new release of
// the root): a restore (rule 7) and a remove are refused before anything is applied, the remove
// naming the address and the way out; the step's provisioner never runs, and the unit stays made. The way out followed as
// the refusal spells it (the root applied first, tf … apply) drops the step, and the remove then
// goes on.
func TestADroppedDestroyStepStopsARestoreAndARemove(t *testing.T) {
	t.Parallel()
	fl := newFlows(t)
	ctx := context.Background()
	root := filepath.Join(fl.rel.products, "gamma", "local", "main.tf")
	ran := filepath.Join(fl.world, "proof", "stop.ran")
	step := stopStep(ran, "terraform_data.hub_server")
	editFile(t, root, "\noutput \"boxes\" {", step+"\noutput \"boxes\" {")
	if err := fl.createStaged("acme", nil); err != nil {
		t.Fatal(err)
	}
	fl.armBackups()
	if err := fl.a.Backup(ctx, []string{"acme"}, BackupOpts{}); err != nil {
		t.Fatal(err)
	}
	dropStep(t, fl, step)
	before := ids(fl)
	refused := func(what string, err error, wants ...string) {
		t.Helper()
		for _, want := range wants {
			if err == nil || !strings.Contains(err.Error(), want) {
				t.Fatalf("%s: %q missing from %v", what, want, err)
			}
		}
		if _, err := os.Stat(ran); err == nil {
			t.Fatalf("%s: the dropped step ran", what)
		}
		if after := ids(fl); after["hub_server"] != before["hub_server"] || after["hub_install"] != before["hub_install"] {
			t.Fatalf("%s: replaced past the refusal: %v → %v", what, before, after)
		}
		if p := fl.outputs("acme", model.Ref{Unit: "base"}); p["protected"] != true {
			t.Fatalf("%s: its protection lifted before the refusal: %v", what, p["protected"])
		}
	}
	// A restore's plan destroys nothing outside its remake (rule 7): the step's object either.
	refused("restore", fl.a.Restore(ctx, "acme", RestoreOpts{}), "acme/base", "rule 7", "terraform_data.stop", "nothing was changed")
	refused("remove", fl.a.Remove(ctx, "acme", "", ""), "acme/base", "terraform_data.stop", "no longer declares", "stowage-deploy tf acme base apply", "stowage-deploy tf acme base state rm 'terraform_data.stop'")
	if err := fl.a.Tofu(ctx, "acme", []string{"base", "apply", "-auto-approve"}); err != nil {
		t.Fatal(err)
	}
	if err := fl.a.Remove(ctx, "acme", "", ""); err != nil {
		t.Fatal(err)
	}
	if _, err := fl.a.Deployment(ctx, "acme"); err == nil {
		t.Fatal("its record is left")
	}
}

// stopStep is a terraform_data whose destroy-time provisioner touches ran, after dep.
func stopStep(ran, dep string) string {
	return `
resource "terraform_data" "stop" {
  input      = "` + ran + `"
  depends_on = [` + dep + `]
  provisioner "local-exec" {
    when    = destroy
    command = "touch '${self.input}'"
  }
}
`
}

// dropStep takes step out of the root as the cache holds it, the package and its working copies:
// the root no longer declares it, its states still hold it.
func dropStep(t *testing.T, fl *flows, step string) {
	t.Helper()
	dropped := 0
	if err := filepath.WalkDir(fl.a.Cache, func(p string, e fs.DirEntry, err error) error {
		if err != nil || e.IsDir() || e.Name() != "main.tf" {
			return err
		}
		if b, _ := os.ReadFile(p); strings.Contains(string(b), step) {
			if err := os.Chmod(p, 0o600); err != nil { // the package's copy is kept read-only
				return err
			}
			editFile(t, p, step, "")
			dropped++
		}
		return nil
	}); err != nil || dropped < 2 {
		t.Fatalf("the step dropped from %d copies of the root: %v", dropped, err)
	}
}

// A remove plans and checks every unit's destroy before it lifts or destroys any: a dropped step
// of a unit whose root declares no deletion_protection (nothing to lift) refuses it with nothing
// applied and no remove under way. The state rm way out, followed as the refusal spells it, lets
// the remove go on.
func TestAnUnprotectedUnitsDroppedStepRefusesTheRemoveBeforeAnyDestroy(t *testing.T) {
	t.Parallel()
	fl := newFlows(t)
	ctx := context.Background()
	ran := filepath.Join(fl.world, "proof", "stop.ran")
	step := stopStep(ran, "terraform_data.server")
	editFile(t, filepath.Join(fl.rel.products, "beta", "local", "main.tf"), "\noutput \"boxes\" {", step+"\noutput \"boxes\" {")
	fl.createPair("acme")
	dropStep(t, fl, step)
	applies := func() (n int) {
		fl.mu.Lock()
		defer fl.mu.Unlock()
		for _, o := range fl.units {
			for _, argv := range o.Ran() {
				if len(argv) > 0 && argv[0] == "apply" {
					n++
				}
			}
		}
		return n
	}
	mark := applies()
	err := fl.a.Remove(ctx, "acme", "", "")
	for _, want := range []string{"acme/app", "terraform_data.stop", "no longer declares", "stowage-deploy tf acme app state rm 'terraform_data.stop'"} {
		if err == nil || !strings.Contains(err.Error(), want) {
			t.Fatalf("%q missing from %v", want, err)
		}
	}
	if _, err := os.Stat(ran); err == nil {
		t.Fatal("the dropped step ran")
	}
	if n := applies() - mark; n != 0 {
		t.Fatalf("%d applies before the refusal (a lift, a destroy)", n)
	}
	if d := fl.dep("acme"); d.Removing != nil {
		t.Fatalf("a remove left under way: %+v", d.Removing)
	}
	for _, u := range []string{"hub", "app"} {
		if _, err := fl.a.Store.Get(ctx, "stowage-deploy/acme/"+u+".tfstate"); err != nil {
			t.Fatalf("%s: %v", u, err)
		}
	}
	if err := fl.a.Tofu(ctx, "acme", []string{"app", "state", "rm", "terraform_data.stop"}); err != nil {
		t.Fatal(err)
	}
	if err := fl.a.Remove(ctx, "acme", "", ""); err != nil {
		t.Fatal(err)
	}
}
