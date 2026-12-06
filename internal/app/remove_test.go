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
// Created as acme, with issuer, its kit taken. gamma's root, in the products' copy, records in
// <proof>/lift.kits the edge_kits of each apply that lifts its protection (one line each), and
// refuses its destroy while <proof>/fail.destroy exists, before destroying anything else; alpha's
// refuses its protection-lifting apply while <proof>/fail.lift exists. It returns the proof
// directory.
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
	// lift_seen is destroyed before destroy_gate, which is destroyed before every other resource:
	// a destroy the gate refuses leaves the rest made, and the next lift makes lift_seen again.
	editFile(t, filepath.Join(products, "gamma", "local", "main.tf"), "\noutput \"boxes\" {", `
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
	// alpha's root fails its protection-lifting apply while <proof>/fail.lift exists: the issuer's
	// lift, the first of a whole remove.
	editFile(t, filepath.Join(products, "alpha", "local", "main.tf"), "\noutput \"boxes\" {", `
resource "terraform_data" "lift_gate" {
  triggers_replace = [var.deletion_protection]
  provisioner "local-exec" {
    command     = "if test \"$PROTECTED\" != true && test -e \"$P/fail.lift\"; then echo 'issuer: lift refused once' >&2; exit 1; fi"
    environment = { P = "`+proof+`", PROTECTED = tostring(var.deletion_protection) }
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

// A deployment whose install handoff's target unit comes before its issuer (gamma's edge, reserved
// until alpha's hub, in a later unit, issues its kit) is removed whole: every unit's protection is
// lifted while the record still names the kit the edge took, so the site's lift keeps the edge
// made (edge_kits = {edge = ""}) and lifts its install's protection, and its destroy then succeeds.
// Lifted after the issuer is gone, the site's root would plan the edge reserved and its protected
// install's destroy-time provisioner would refuse: the remove stopped half-way.
func TestARemoveLiftsATargetBeforeItsIssuerIsGone(t *testing.T) {
	t.Parallel()
	fl, proof := splitFlows(t, false)
	ctx := context.Background()
	if err := fl.a.Remove(ctx, "acme", "", ""); err != nil {
		t.Fatal(err)
	}
	if got, _ := os.ReadFile(filepath.Join(proof, "lift.kits")); string(got) != `{"edge":""}`+"\n" {
		t.Fatalf("the site's protection-lifted apply was given edge_kits %q, not the taken edge named", got)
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
	// unit and may plan the edge's install destroyed: its protection is lifted already, so the
	// retry goes through (the fake install refuses a destroy while protected).
	got, _ := os.ReadFile(filepath.Join(proof, "lift.kits"))
	if lines := strings.Split(strings.TrimSuffix(string(got), "\n"), "\n"); len(lines) != 2 || lines[0] != `{"edge":""}` {
		t.Fatalf("the lifts gave edge_kits %q: the first run's lift does not name the taken edge", got)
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
	if _, err := os.Stat(filepath.Join(proof, "lift.kits")); err == nil {
		t.Fatal("the site was lifted after the issuer's lift failed")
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
