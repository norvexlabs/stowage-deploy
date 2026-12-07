package app

import (
	"context"
	"os"
	"path/filepath"
	"reflect"
	"slices"
	"sort"
	"strings"
	"testing"

	"github.com/norvexlabs/stowage-deploy/internal/model"
	"github.com/norvexlabs/stowage-deploy/internal/plan"
	"github.com/norvexlabs/stowage-deploy/internal/remote/fake"
)

// editFile replaces old, which must occur exactly once in path, with new.
func editFile(t *testing.T, path, old, new string) {
	t.Helper()
	b, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	if n := strings.Count(string(b), old); n != 1 {
		t.Fatalf("%s: %q occurs %d times", path, old, n)
	}
	writeFile(t, path, strings.Replace(string(b), old, new, 1))
}

// splitFlows is flows with stack split: unit site (gamma), whose edge is reserved until unit issuer
// (alpha), after it, issues the edge's kit (install handoff edge-kit); issuer optional when asked.
// Created as acme, with issuer, its kit taken. gamma's root, in the products' copy, has lift_seen,
// unprotected, made again whenever deletion_protection changes, which records in <proof>/lift.kits
// the edge_kits of each apply that makes it unprotected (a lift that applied more than the
// protection), and refuses its destroy while <proof>/fail.destroy exists, before destroying
// anything else; its hub has a second install, hub_agent (after the hub's server, nothing
// depending on it but agent_user, protected as an install is), whose make fails while
// <proof>/fail.install exists, replaced create-before-destroy once <proof>/replace.agent exists
// (agent_user, unprotected, made again with it, fails while <proof>/fail.user exists: the old
// hub_agent is then left deposed), and while unprotected the hub's made reads it, unknown until
// applied when it is absent.
// alpha's root refuses the plan of its protection lift while <proof>/fail.lift exists. It returns
// the proof directory.
func splitFlows(t *testing.T, optionalIssuer bool) (*flows, string) {
	t.Helper()
	fl := newFlows(t)
	products := fl.rel.products
	// gamma issues no kit of its own: its edge's is alpha's.
	gamma := filepath.Join(products, "gamma", "stowage-deploy.yaml")
	b, err := os.ReadFile(gamma)
	if err != nil {
		t.Fatal(err)
	}
	i := strings.Index(string(b), "\nhandoffs:\n")
	if i < 0 {
		t.Fatal("gamma's descriptor has no handoffs: the fixture changed")
	}
	writeFile(t, gamma, string(b[:i+1]))
	editFile(t, filepath.Join(products, "gamma", "local", "main.tf"), "      made          = true\n", "      made          = var.deletion_protection ? true : terraform_data.hub_agent.id != \"\"\n")
	// lift_seen is destroyed before destroy_gate, which is destroyed before every other resource:
	// a destroy the gate refuses leaves the rest made (hub_agent aside), and lift_seen absent.
	editFile(t, filepath.Join(products, "gamma", "local", "main.tf"), "\noutput \"boxes\" {", `
resource "terraform_data" "hub_agent" {
  input            = { deletion_protection = var.deletion_protection }
  triggers_replace = fileexists("${local.proof}/replace.agent")
  depends_on       = [terraform_data.hub_server]
  lifecycle {
    create_before_destroy = true
  }
  provisioner "local-exec" {
    command = "if test -e \"${local.proof}/fail.install\"; then echo 'hub agent: install failed' >&2; exit 1; fi"
  }
  provisioner "local-exec" {
    when    = destroy
    command = self.input.deletion_protection ? "echo 'hub agent: deletion protection is on' >&2; exit 1" : "true"
  }
}

resource "terraform_data" "agent_user" {
  triggers_replace = terraform_data.hub_agent.id
  provisioner "local-exec" {
    command = "if test -e \"${local.proof}/fail.user\"; then echo 'agent user: make failed' >&2; exit 1; fi"
  }
}

resource "terraform_data" "destroy_gate" {
  input      = local.proof
  depends_on = [terraform_data.hub_server, terraform_data.hub_install, terraform_data.hub_record, terraform_data.edge_server, terraform_data.edge_install]
  provisioner "local-exec" {
    when    = destroy
    command = "if test -e \"${self.input}/fail.destroy\"; then echo 'site: destroy refused once' >&2; exit 1; fi"
  }
}

resource "terraform_data" "lift_seen" {
  triggers_replace = [var.deletion_protection]
  depends_on       = [terraform_data.destroy_gate]
  provisioner "local-exec" {
    command     = "test -z \"$P\" || test \"$PROTECTED\" = true || printf '%s\\n' \"$KITS\" >> \"$P/lift.kits\""
    environment = { KITS = jsonencode(var.edge_kits), P = local.proof, PROTECTED = tostring(var.deletion_protection) }
  }
}

output "boxes" {`)
	editFile(t, filepath.Join(products, "alpha", "stowage-deploy.yaml"), `  app-kit:
    from: hub
    to: app
    mode: install
    kit_var: app_kits
    code_var: app_codes
    instance: app
    answers:
      SIZE: { option: size }`, `  edge-kit:
    from: hub
    to: edge
    mode: install
    kit_var: edge_kits
    code_var: edge_codes
    instance: edge
    answers:
      HUB_ADDRESS: { output: boxes.hub.address }`)
	proof := filepath.Join(fl.world, "proof")
	// alpha's root fails the plan of its protection lift while <proof>/fail.lift exists: the
	// issuer's lift, the first of a whole remove.
	editFile(t, filepath.Join(products, "alpha", "local", "main.tf"), "\noutput \"boxes\" {", `
resource "terraform_data" "lift_gate" {
  input = "gate"
  lifecycle {
    precondition {
      condition     = var.deletion_protection || !fileexists("`+proof+`/fail.lift")
      error_message = "issuer: lift refused once"
    }
  }
}

output "boxes" {`)
	fl.f.Add("192.0.2.10", "alpha").Describe = fake.Describe("alpha", "alpha", fake.Handoff{Name: "edge-kit", For: "gamma", Ask: []string{"HUB_ADDRESS"}})
	fl.f.Add("192.0.2.50", "gamma").Describe = fake.Describe("gamma", "gamma")
	fl.f.Add("192.0.2.51", "gamma").Describe = fake.Describe("gamma", "gamma")
	issuer := "{ product: alpha, after: [site] }"
	var with []string
	if optionalIssuer {
		issuer = "{ product: alpha, after: [site], optional: true }"
		with = []string{"issuer"}
	}
	writeFile(t, filepath.Join(fl.home, "stacks", "split.yaml"), "format: 1\nstack: split\nunits:\n  site:   { product: gamma }\n  issuer: "+issuer+"\n")
	if err := os.MkdirAll(proof, 0o700); err != nil {
		t.Fatal(err)
	}
	key := filepath.Join(t.TempDir(), "join.key")
	writeFile(t, key, "jk-the-join-key-0123\n")
	opts := CreateOpts{Stack: "split", With: with, Options: Given{"proof-dir": {proof}, "join-key": {"@" + key}}}
	if err := fl.a.Create(context.Background(), "acme", opts); err != nil {
		t.Fatal(err)
	}
	if d := fl.dep("acme"); strings.Join(d.Taken, ",") != "issuer:edge-kit" {
		t.Fatalf("taken %v", d.Taken)
	}
	if !fl.made("acme", model.Ref{Unit: "site"}, "edge") {
		t.Fatal("the edge was not made by the issuer's kit")
	}
	if _, err := os.Stat(filepath.Join(proof, "lift.kits")); err == nil {
		t.Fatal("a protected apply recorded as a lift: the probe proves nothing")
	}
	return fl, proof
}

// unitNames is the deployment's units, sorted.
func unitNames(d *model.Deployment) []string {
	var out []string
	for u := range d.Units {
		out = append(out, u)
	}
	sort.Strings(out)
	return out
}

// liftPlans is, for each unit opened since mark, the -target arguments of each lift or apply plan it
// ran (a destroy's left out): one entry per plan, "" for a plan of the whole unit.
func (fl *flows) liftPlans(mark int) map[string][]string {
	fl.mu.Lock()
	since := append([]*Opened(nil), fl.units[mark:]...)
	fl.mu.Unlock()
	out := map[string][]string{}
	for _, o := range since {
		for _, argv := range o.Ran() {
			if !slices.Contains(argv, "plan") || slices.Contains(argv, "-destroy") {
				continue
			}
			var targets []string
			for _, a := range argv {
				if t, ok := strings.CutPrefix(a, "-target="); ok {
					targets = append(targets, t)
				}
			}
			out[o.Ref.String()] = append(out[o.Ref.String()], strings.Join(targets, " "))
		}
	}
	return out
}

// A deployment whose install handoff's target unit comes before its issuer (gamma's edge, reserved
// until alpha's hub, in a later unit, issues its kit) is removed whole: every unit's protection is
// lifted while the record still names the kit the edge took, so the site's lift keeps the edge
// made (edge_kits = {edge = ""}) and lifts its install's protection, and its destroy then succeeds.
// Lifted after the issuer is gone, the site's root would plan the edge reserved: its protected
// install destroyed, which the lift refuses. The issuer's lift plan turns protection off alone: it
// is applied whole. The site's also makes lift_seen again (unprotected, its trigger a boolean that
// flips): not refused, it is planned again with -target of the installs it lifts, and lift_seen is
// never made again (lift.kits stays absent).
func TestARemoveLiftsATargetBeforeItsIssuerIsGone(t *testing.T) {
	t.Parallel()
	fl, proof := splitFlows(t, false)
	ctx := context.Background()
	fl.mu.Lock()
	mark := len(fl.units)
	fl.mu.Unlock()
	if err := fl.a.Remove(ctx, "acme", "", ""); err != nil {
		t.Fatal(err)
	}
	plans := fl.liftPlans(mark)
	if !slices.Equal(plans["issuer"], []string{""}) ||
		!slices.Equal(plans["site"], []string{"", "terraform_data.edge_install[0] terraform_data.hub_agent terraform_data.hub_install"}) {
		t.Fatalf("the lifts' plans: %v", plans)
	}
	if _, err := os.Stat(filepath.Join(proof, "lift.kits")); err == nil {
		t.Fatal("the site's lift made lift_seen again: it applied more than the protection")
	}
	if _, err := fl.a.Deployment(ctx, "acme"); err == nil {
		t.Fatal("its record is left")
	}
}

// A remove stopped half-way (the site's destroy refused once, after the issuer was destroyed)
// leaves the record whole: both units, and the kit the site took. Its next run lifts the site with
// that kit named again (edge_kits = {edge = ""}), so the edge stays made until its destroy, which
// then succeeds, and the record goes.
func TestARemoveStoppedHalfWayIsTakenUpWithTheKitNamed(t *testing.T) {
	t.Parallel()
	fl, proof := splitFlows(t, true)
	ctx := context.Background()
	fail := filepath.Join(proof, "fail.destroy")
	writeFile(t, fail, "")
	err := fl.a.Remove(ctx, "acme", "", "")
	if err == nil || !strings.Contains(err.Error(), "acme/site") || !strings.Contains(err.Error(), "remove it again once that is fixed") {
		t.Fatalf("the first remove: %v", err)
	}
	d := fl.dep("acme")
	if strings.Join(d.Taken, ",") != "issuer:edge-kit" || !reflect.DeepEqual(unitNames(d), []string{"issuer", "site"}) {
		t.Fatalf("the record after a remove stopped half-way: taken %v, units %v", d.Taken, unitNames(d))
	}
	if out := fl.outputs("acme", model.Ref{Unit: "issuer"}); len(out) != 0 {
		t.Fatalf("the issuer was not destroyed before the site's destroy failed: the fixture proves nothing (%v)", out)
	}
	// The remove is recorded as under way, with the handoff it forgets found while the states were
	// whole (the site's outputs are gone now): every command that applies is refused, naming it.
	if p := fl.dep("acme").Removing; p == nil || p.Unit != "" || !slices.Equal(p.Forget, []string{"issuer:edge-kit"}) {
		t.Fatalf("the remove under way: %+v", p)
	}
	if _, err := fl.a.Settled(ctx, "acme"); err == nil || !strings.Contains(err.Error(), "a remove is under way") || !strings.Contains(err.Error(), ": remove acme takes it up") {
		t.Fatalf("a command applying while the remove is under way: %v", err)
	}
	if err := fl.a.Remove(ctx, "acme", "issuer", ""); err == nil || !strings.Contains(err.Error(), "remove acme takes it up") {
		t.Fatalf("another remove while one is under way: %v", err)
	}
	if err := fl.a.Restore(ctx, "acme", RestoreOpts{}); err == nil || !strings.Contains(err.Error(), "a remove is under way") || !strings.Contains(err.Error(), "remove acme takes it up") {
		t.Fatalf("a restore while the remove is under way: %v", err)
	}
	if err := fl.a.Create(ctx, "acme", CreateOpts{Stack: "split"}); err == nil || !strings.Contains(err.Error(), "a remove is under way") || !strings.Contains(err.Error(), "remove acme takes it up") {
		t.Fatalf("a create taking it up while the remove is under way: %v", err)
	}
	// A create from a set stopped half-way, then this remove: create --from-set, which takes up a
	// create from that set, is refused too.
	d = fl.dep("acme")
	d.Restore = &model.Restore{Set: "20261205-000000", Create: true}
	if err := fl.a.PutDeployment(ctx, d); err != nil {
		t.Fatal(err)
	}
	if err := fl.a.Create(ctx, "acme", CreateOpts{FromSet: "20261205-000000"}); err == nil || !strings.Contains(err.Error(), "a remove is under way") || !strings.Contains(err.Error(), "remove acme takes it up") {
		t.Fatalf("a create from a set taking it up while the remove is under way: %v", err)
	}
	d.Restore = nil
	if err := fl.a.PutDeployment(ctx, d); err != nil {
		t.Fatal(err)
	}
	if p := fl.dep("acme").Removing; p == nil || p.Unit != "" {
		t.Fatalf("the refusals changed the remove under way: %+v", p)
	}
	if err := os.Remove(fail); err != nil {
		t.Fatal(err)
	}
	if err := fl.a.Remove(ctx, "acme", "", ""); err != nil {
		t.Fatalf("the retry: %v", err)
	}
	// The first run's lift named the taken edge, so every protection was lifted before any destroy.
	// The failed destroy emptied the site's outputs, so the retried lift no longer finds the edge's
	// unit and may plan the edge's install destroyed: its protection is lifted already, so that is
	// no refusal, and the retry goes through (the fake install refuses a destroy while protected).
	// The failed destroy destroyed lift_seen: neither lift makes it again.
	if _, err := os.Stat(filepath.Join(proof, "lift.kits")); err == nil {
		t.Fatal("a lift made lift_seen again: it applied more than the protection")
	}
	if _, err := fl.a.Deployment(ctx, "acme"); err == nil {
		t.Fatal("its record is left")
	}
}

// An optional unit is not removed alone while a unit that stays (the site, made by create) took a
// kit it issued: the site's inputs name that kit only while its issuer is recorded. The refusal
// names the whole deployment's remove, never the site's (create makes it), and comes before any
// run: nothing applied or destroyed, the record unchanged.
func TestAnIssuerWhoseKitAStayingUnitTookIsNotRemovedAlone(t *testing.T) {
	t.Parallel()
	fl, _ := splitFlows(t, true)
	ctx := context.Background()
	before := fl.dep("acme")
	fl.mu.Lock()
	opened := len(fl.units)
	fl.mu.Unlock()
	err := fl.a.Remove(ctx, "acme", "issuer", "")
	if err == nil {
		t.Fatal("an issuer removed alone while the site keeps the box its kit installed")
	}
	msg := err.Error()
	if !strings.Contains(msg, "site took the kit issuer issued (edge-kit)") || !strings.Contains(msg, "remove the whole deployment (remove acme)") ||
		strings.Contains(msg, "remove site first") {
		t.Fatalf("refusal %q", msg)
	}
	fl.mu.Lock()
	since := append([]*Opened(nil), fl.units[opened:]...)
	fl.mu.Unlock()
	for _, o := range since {
		for _, argv := range o.Ran() {
			if slices.Contains(argv, "apply") || slices.Contains(argv, "destroy") || slices.Contains(argv, "-destroy") {
				t.Fatalf("%s ran %v before the refusal", o.Ref, argv)
			}
		}
	}
	after := fl.dep("acme")
	if !reflect.DeepEqual(after.Taken, before.Taken) || !reflect.DeepEqual(unitNames(after), unitNames(before)) {
		t.Fatalf("the record changed: taken %v → %v, units %v → %v", before.Taken, after.Taken, unitNames(before), unitNames(after))
	}
	if !fl.made("acme", model.Ref{Unit: "site"}, "edge") || len(fl.outputs("acme", model.Ref{Unit: "issuer"})) == 0 {
		t.Fatal("a unit's state changed")
	}
}

// A remove whose first lift (the issuer's) fails has destroyed nothing and lifted no unit whole:
// no remove is left under way, so the deployment is settled again (its next ordinary apply
// protects again what the failed lift may have lifted), and the next remove goes through.
func TestARemoveWhoseFirstLiftFailsLeavesNoRemoveUnderWay(t *testing.T) {
	t.Parallel()
	fl, proof := splitFlows(t, false)
	ctx := context.Background()
	fail := filepath.Join(proof, "fail.lift")
	writeFile(t, fail, "")
	err := fl.a.Remove(ctx, "acme", "", "")
	if err == nil || !strings.Contains(err.Error(), "acme/issuer") || !strings.Contains(err.Error(), "remove it again once that is fixed") {
		t.Fatalf("the first remove: %v", err)
	}
	d := fl.dep("acme")
	if d.Removing != nil {
		t.Fatalf("a remove left under way though its first lift failed: %+v", d.Removing)
	}
	if strings.Join(d.Taken, ",") != "issuer:edge-kit" || !reflect.DeepEqual(unitNames(d), []string{"issuer", "site"}) {
		t.Fatalf("the record after a failed first lift: taken %v, units %v", d.Taken, unitNames(d))
	}
	if _, err := fl.a.Settled(ctx, "acme"); err != nil {
		t.Fatalf("not settled after a failed first lift: %v", err)
	}
	if p := fl.outputs("acme", model.Ref{Unit: "site"})["protected"]; p != true {
		t.Fatalf("the site was lifted after the issuer's lift failed (protected %v)", p)
	}
	if err := os.Remove(fail); err != nil {
		t.Fatal(err)
	}
	if err := fl.a.Remove(ctx, "acme", "", ""); err != nil {
		t.Fatalf("the second remove: %v", err)
	}
	if _, err := fl.a.Deployment(ctx, "acme"); err == nil {
		t.Fatal("its record is left")
	}
}

// Boxes whose installs failed being made again (a restore stopped mid-way) are tainted in their
// unit's state, and making one once more fails the same way. The remove's lift would replace them,
// protected: it is refused before anything of the site is applied (the issuer, after it in the
// stack, is lifted first and named as lifted), naming each untaint, and refused
// the same while the state is unchanged. Untainted as named, the lift updates them in place, their
// protection lifted (their destroy refuses while protected), and the remove goes through.
func TestARemoveRefusesATaintedInstallNamingTheUntaint(t *testing.T) {
	t.Parallel()
	fl, proof := splitFlows(t, false)
	ctx := context.Background()
	writeFile(t, filepath.Join(proof, "fail.install"), "")
	for _, a := range []string{"terraform_data.hub_agent", "terraform_data.hub_install"} {
		if err := fl.a.Tofu(ctx, "acme", []string{"site", "taint", a}); err != nil {
			t.Fatal(err)
		}
	}
	for range 2 {
		err := fl.a.Remove(ctx, "acme", "", "")
		if err == nil || !strings.Contains(err.Error(), "acme/site: its lift would create,delete terraform_data.hub_agent, delete,create terraform_data.hub_install, which its state holds protected: "+
			"untaint what its state holds tainted first (stowage-deploy tf acme site untaint 'terraform_data.hub_agent'; stowage-deploy tf acme site untaint 'terraform_data.hub_install'): the lift then updates them in place") ||
			strings.Contains(err.Error(), "state rm") || !strings.HasSuffix(err.Error(), "(issuer: protection lifted already; remove it again once that is fixed)") {
			t.Fatalf("a remove with the site's installs tainted (the issuer, after it, lifted first, named): %v", err)
		}
		if p := fl.outputs("acme", model.Ref{Unit: "site"})["protected"]; p != true {
			t.Fatalf("the site was applied before the refusal (protected %v)", p)
		}
	}
	for _, a := range []string{"terraform_data.hub_agent", "terraform_data.hub_install"} {
		if err := fl.a.Tofu(ctx, "acme", []string{"site", "untaint", a}); err != nil {
			t.Fatal(err)
		}
	}
	if err := fl.a.Remove(ctx, "acme", "", ""); err != nil {
		t.Fatalf("the remove once untainted: %v", err)
	}
	if _, err := fl.a.Deployment(ctx, "acme"); err == nil {
		t.Fatal("its record is left")
	}
}

// A box whose install failed at its first make is absent from its unit's state, and making it
// fails the same way. The remove's lift does not make it: planned again with -target of what it
// lifts, it lifts the rest (the hub's and the edge's installs, whose destroy refuses while
// protected), and both units are removed. The hub's made, read from the absent install while
// unprotected, plans unknown: no refusal (rule 4) for a lift planned again.
func TestARemoveLeavesOutAnInstallNeverMade(t *testing.T) {
	t.Parallel()
	fl, proof := splitFlows(t, false)
	ctx := context.Background()
	writeFile(t, filepath.Join(proof, "fail.install"), "")
	if err := fl.a.Tofu(ctx, "acme", []string{"site", "state", "rm", "terraform_data.hub_agent"}); err != nil {
		t.Fatal(err)
	}
	fl.mu.Lock()
	mark := len(fl.units)
	fl.mu.Unlock()
	if err := fl.a.Remove(ctx, "acme", "", ""); err != nil {
		t.Fatalf("a remove with the site's install absent: %v", err)
	}
	if got := fl.liftPlans(mark)["site"]; !slices.Equal(got, []string{"", "terraform_data.edge_install[0] terraform_data.hub_install"}) {
		t.Fatalf("the site's lift plans: %v", got)
	}
	if _, err := fl.a.Deployment(ctx, "acme"); err == nil {
		t.Fatal("its record is left")
	}
}

// A protected resource whose lift needs one the state lacks (an install whose server was deleted
// outside the tool: -target makes its dependency again) is refused before anything of the site is
// applied, naming it, the state rm that clears it, and that what it forgets is the operator's to
// delete. Run as named, the remove goes through.
func TestARemoveRefusesALiftThatNeedsAnAbsentResourceNamingTheStateRm(t *testing.T) {
	t.Parallel()
	fl, _ := splitFlows(t, false)
	ctx := context.Background()
	if err := fl.a.Tofu(ctx, "acme", []string{"site", "state", "rm", "terraform_data.hub_server"}); err != nil {
		t.Fatal(err)
	}
	err := fl.a.Remove(ctx, "acme", "", "")
	if err == nil || !strings.Contains(err.Error(), "acme/site: lifting the protection of terraform_data.hub_agent alone would also create terraform_data.hub_server: "+
		"apply it first (stowage-deploy tf acme site apply -target='terraform_data.hub_server'); or, when that cannot be done, take it out of the state first (stowage-deploy tf acme site state rm 'terraform_data.hub_agent'): OpenTofu then forgets it, and the remove destroys nothing of it, so delete by hand what terraform_data.hub_agent made") {
		t.Fatalf("a remove with the hub's server absent: %v", err)
	}
	if p := fl.outputs("acme", model.Ref{Unit: "site"})["protected"]; p != true {
		t.Fatalf("the site was applied before the refusal (protected %v)", p)
	}
	if err := fl.a.Tofu(ctx, "acme", []string{"site", "state", "rm", "terraform_data.hub_agent"}); err != nil {
		t.Fatal(err)
	}
	if err := fl.a.Remove(ctx, "acme", "", ""); err != nil {
		t.Fatalf("the remove once it is out of the state: %v", err)
	}
	if _, err := fl.a.Deployment(ctx, "acme"); err == nil {
		t.Fatal("its record is left")
	}
}

// A lift that would destroy a resource its state holds protected (the edge's install, once the
// record no longer names the kit that made it) is refused before anything of the site is applied,
// naming the state rm that clears it. Run as named, the remove goes through: the edge's server,
// unprotected, is the destroy's.
func TestARemoveRefusesALiftThatDestroysAProtectedResource(t *testing.T) {
	t.Parallel()
	fl, _ := splitFlows(t, false)
	ctx := context.Background()
	d := fl.dep("acme")
	d.Taken = nil
	if err := fl.a.PutDeployment(ctx, d); err != nil {
		t.Fatal(err)
	}
	err := fl.a.Remove(ctx, "acme", "", "")
	if err == nil || !strings.Contains(err.Error(), "acme/site: its lift would delete terraform_data.edge_install[0], which its state holds protected: "+
		"take it out of the state first (stowage-deploy tf acme site state rm 'terraform_data.edge_install[0]'): OpenTofu then forgets it") ||
		strings.Contains(err.Error(), "edge_server") {
		t.Fatalf("a remove whose lift destroys the edge's install: %v", err)
	}
	if p := fl.outputs("acme", model.Ref{Unit: "site"})["protected"]; p != true {
		t.Fatalf("the site was applied before the refusal (protected %v)", p)
	}
	if err := fl.a.Tofu(ctx, "acme", []string{"site", "state", "rm", "terraform_data.edge_install[0]"}); err != nil {
		t.Fatal(err)
	}
	if err := fl.a.Remove(ctx, "acme", "", ""); err != nil {
		t.Fatalf("the remove once it is out of the state: %v", err)
	}
	if _, err := fl.a.Deployment(ctx, "acme"); err == nil {
		t.Fatal("its record is left")
	}
}

// A protected install whose state differs in place from what its root plans now (an input changed
// since its last apply: here its release version) does more than lift its protection: planned
// again with -target of it, the update in place goes with the lift, shown in its plan, and the
// remove goes through rather than refusing a live box.
func TestARemoveAppliesAnInPlaceDriftWithItsTargetedLift(t *testing.T) {
	t.Parallel()
	fl, _ := splitFlows(t, false)
	ctx := context.Background()
	if err := fl.a.Tofu(ctx, "acme", []string{"issuer", "apply", "-var=release_version=1999.1.1"}); err != nil {
		t.Fatal(err)
	}
	fl.mu.Lock()
	mark := len(fl.units)
	fl.mu.Unlock()
	if err := fl.a.Remove(ctx, "acme", "", ""); err != nil {
		t.Fatalf("a remove with the issuer's install drifted: %v", err)
	}
	if got := fl.liftPlans(mark)["issuer"]; !slices.Equal(got, []string{"", "terraform_data.install"}) {
		t.Fatalf("the issuer's lift plans: %v", got)
	}
	if _, err := fl.a.Deployment(ctx, "acme"); err == nil {
		t.Fatal("its record is left")
	}
}

// A protected install replaced create-before-destroy whose old object's delete did not run (the
// apply stopped after the new one was made) leaves that object deposed, still protected: no apply
// lifts a deposed object, so its delete in the lift or the destroy would be refused on every run.
// The lift is refused before anything of the site is applied, naming the state rm that forgets the
// install, its deposed object with it. Run as named, the remove goes through.
func TestARemoveRefusesAProtectedDeposedObjectNamingTheStateRm(t *testing.T) {
	t.Parallel()
	fl, proof := splitFlows(t, false)
	ctx := context.Background()
	writeFile(t, filepath.Join(proof, "replace.agent"), "")
	writeFile(t, filepath.Join(proof, "fail.user"), "")
	if err := fl.a.Tofu(ctx, "acme", []string{"site", "apply"}); err == nil {
		t.Fatal("the agent user's make did not fail: no deposed object, the fixture proves nothing")
	}
	err := fl.a.Remove(ctx, "acme", "", "")
	if err == nil || !strings.Contains(err.Error(), "acme/site: its lift would delete terraform_data.hub_agent (deposed ") ||
		!strings.Contains(err.Error(), "which its state holds protected: take it out of the state first (stowage-deploy tf acme site state rm 'terraform_data.hub_agent'): "+
			"OpenTofu then forgets it (the deposed objects with the current ones), and the remove destroys nothing of it, so delete by hand what terraform_data.hub_agent made") {
		t.Fatalf("a remove with the agent's old object deposed: %v", err)
	}
	if p := fl.outputs("acme", model.Ref{Unit: "site"})["protected"]; p != true {
		t.Fatalf("the site was applied before the refusal (protected %v)", p)
	}
	if err := fl.a.Tofu(ctx, "acme", []string{"site", "state", "rm", "terraform_data.hub_agent"}); err != nil {
		t.Fatal(err)
	}
	if err := fl.a.Remove(ctx, "acme", "", ""); err != nil {
		t.Fatalf("the remove once it is out of the state: %v", err)
	}
	if _, err := fl.a.Deployment(ctx, "acme"); err == nil {
		t.Fatal("its record is left")
	}
}

// The way out of a lift whose targeted plan needs what the state lacks, other than forgetting a
// box: what it needs applied alone, as the refusal names it (tf … apply -target, which a remove
// under way does not refuse), and the next remove goes through.
func TestARemoveRefusedForAnAbsentDependencyGoesThroughOnceTheUnitIsApplied(t *testing.T) {
	t.Parallel()
	fl, _ := splitFlows(t, false)
	ctx := context.Background()
	if err := fl.a.Tofu(ctx, "acme", []string{"site", "state", "rm", "terraform_data.hub_server"}); err != nil {
		t.Fatal(err)
	}
	if err := fl.a.Remove(ctx, "acme", "", ""); err == nil || !strings.Contains(err.Error(), "would also create terraform_data.hub_server") {
		t.Fatalf("a remove with the hub's server absent: %v", err)
	}
	if fl.dep("acme").Removing == nil {
		t.Fatal("no remove under way: the issuer lifted first should keep it so, the test proves less")
	}
	if err := fl.a.Tofu(ctx, "acme", []string{"site", "apply", "-target=terraform_data.hub_server"}); err != nil {
		t.Fatalf("the hub's server applied while the remove is under way: %v", err)
	}
	if err := fl.a.Remove(ctx, "acme", "", ""); err != nil {
		t.Fatalf("the remove once the unit is applied: %v", err)
	}
	if _, err := fl.a.Deployment(ctx, "acme"); err == nil {
		t.Fatal("its record is left")
	}
}

// A unit whose plan does more than turn protections off but lifts none (its protection off
// already, an input changed since: here the issuer's) applies nothing: no targeted plan, and it is
// not named lifted when a later unit's lift is refused.
func TestARemoveAppliesNothingForAUnitWithNoProtectionToLift(t *testing.T) {
	t.Parallel()
	fl, _ := splitFlows(t, false)
	ctx := context.Background()
	if err := fl.a.Tofu(ctx, "acme", []string{"issuer", "apply", "-var=deletion_protection=false", "-var=release_version=1999.1.1"}); err != nil {
		t.Fatal(err)
	}
	if err := fl.a.Tofu(ctx, "acme", []string{"site", "taint", "terraform_data.hub_install"}); err != nil {
		t.Fatal(err)
	}
	fl.mu.Lock()
	mark := len(fl.units)
	fl.mu.Unlock()
	err := fl.a.Remove(ctx, "acme", "", "")
	if err == nil || !strings.Contains(err.Error(), "acme/site: its lift would") || strings.Contains(err.Error(), "issuer: protection lifted already") ||
		!strings.HasSuffix(err.Error(), "(remove it again once that is fixed)") {
		t.Fatalf("a remove whose issuer has no protection to lift: %v", err)
	}
	if got := fl.liftPlans(mark)["issuer"]; !slices.Equal(got, []string{""}) {
		t.Fatalf("the issuer's lift plans: %v", got)
	}
	if fl.dep("acme").Removing != nil {
		t.Fatal("a remove left under way though no unit was lifted")
	}
}

// A targeted lift's refusal names applying first only what is not a target (tf gives a target
// deletion_protection = true: its own replacement would be refused), each address once, and
// forgetting the targets that need it; with only targets' own changes, forgetting alone.
func TestATargetedLiftsHintAppliesFirstWhatIsNoTarget(t *testing.T) {
	t.Parallel()
	tf := "stowage-deploy tf acme site"
	makes := []plan.Extra{{Address: "t.server", What: "create t.server"}, {Address: "t.server", What: "forget t.server"}, {Address: "t.install", What: "delete,create t.install"}}
	what := []string{"create t.server", "forget t.server", "delete,create t.install"}
	got := targetedHint(tf, what, makes, []string{"t.install"}, []string{"t.install"})
	if !strings.Contains(got, "apply it first (stowage-deploy tf acme site apply -target='t.server'); or, when that cannot be done, take it out of the state first (stowage-deploy tf acme site state rm 't.install')") {
		t.Fatalf("hint %q", got)
	}
	got = targetedHint(tf, what[2:], makes[2:], []string{"t.install"}, []string{"t.install"})
	if strings.Contains(got, "apply") || !strings.Contains(got, ": take it out of the state first (stowage-deploy tf acme site state rm 't.install')") {
		t.Fatalf("hint for a target's own change %q", got)
	}
	got = targetedHint(tf, what[:1], makes[:1], []string{"t.install"}, nil)
	if !strings.Contains(got, "(its cause is not in the state): apply it first (stowage-deploy tf acme site apply -target='t.server')") || strings.Contains(got, "state rm") {
		t.Fatalf("hint with no target recorded as needing it %q", got)
	}
}

// A unit's tf is given what a run gives it, the kits its record names taken included: with the
// hub's server out of the state and a remove under way, the site's whole tf apply makes the server
// again and keeps the edge its kit made (given no kit, it planned the edge reserved, its protected
// install destroyed, and failed), and the next remove goes through.
func TestTfGivesTheKitsTheRecordNamesTaken(t *testing.T) {
	t.Parallel()
	fl, _ := splitFlows(t, false)
	ctx := context.Background()
	if err := fl.a.Tofu(ctx, "acme", []string{"site", "state", "rm", "terraform_data.hub_server"}); err != nil {
		t.Fatal(err)
	}
	if err := fl.a.Remove(ctx, "acme", "", ""); err == nil || fl.dep("acme").Removing == nil {
		t.Fatalf("the first remove: %v, or no remove left under way", err)
	}
	if err := fl.a.Tofu(ctx, "acme", []string{"site", "apply"}); err != nil {
		t.Fatalf("the site's whole apply: %v", err)
	}
	if !fl.made("acme", model.Ref{Unit: "site"}, "edge") {
		t.Fatal("the site's apply did not keep the edge its kit made")
	}
	if err := fl.a.Remove(ctx, "acme", "", ""); err != nil {
		t.Fatalf("the remove once the site is applied: %v", err)
	}
	if _, err := fl.a.Deployment(ctx, "acme"); err == nil {
		t.Fatal("its record is left")
	}
}

// A tainted current object whose address also holds a protected deposed object: forgetting the
// address is the one way out, so the refusal names its state rm alone, never an untaint.
func TestARemoveRefusesATaintedAndDeposedAddressNamingTheStateRmAlone(t *testing.T) {
	t.Parallel()
	fl, proof := splitFlows(t, false)
	ctx := context.Background()
	writeFile(t, filepath.Join(proof, "replace.agent"), "")
	writeFile(t, filepath.Join(proof, "fail.user"), "")
	if err := fl.a.Tofu(ctx, "acme", []string{"site", "apply"}); err == nil {
		t.Fatal("the agent user's make did not fail: no deposed object, the fixture proves nothing")
	}
	if err := fl.a.Tofu(ctx, "acme", []string{"site", "taint", "terraform_data.hub_agent"}); err != nil {
		t.Fatal(err)
	}
	err := fl.a.Remove(ctx, "acme", "", "")
	if err == nil || !strings.Contains(err.Error(), "acme/site: its lift would create,delete terraform_data.hub_agent, delete terraform_data.hub_agent (deposed ") ||
		!strings.Contains(err.Error(), "take it out of the state first (stowage-deploy tf acme site state rm 'terraform_data.hub_agent')") || strings.Contains(err.Error(), "untaint") {
		t.Fatalf("a remove with the agent tainted and its old object deposed: %v", err)
	}
	if err := fl.a.Tofu(ctx, "acme", []string{"site", "state", "rm", "terraform_data.hub_agent"}); err != nil {
		t.Fatal(err)
	}
	if err := fl.a.Remove(ctx, "acme", "", ""); err != nil {
		t.Fatalf("the remove once it is out of the state: %v", err)
	}
}
