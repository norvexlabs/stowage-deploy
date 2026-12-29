package app

import (
	"cmp"
	"context"
	"encoding/base64"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"testing"

	"github.com/norvexlabs/stowage-deploy/internal/env"
	"github.com/norvexlabs/stowage-deploy/internal/mirror"
	"github.com/norvexlabs/stowage-deploy/internal/mirror/mirrortest"
	"github.com/norvexlabs/stowage-deploy/internal/model"
	"github.com/norvexlabs/stowage-deploy/internal/provider/localtest"
	"github.com/norvexlabs/stowage-deploy/internal/remote/fake"
	"github.com/norvexlabs/stowage-deploy/internal/rootmod"
	"github.com/norvexlabs/stowage-deploy/internal/roots"
	"github.com/norvexlabs/stowage-deploy/internal/stowagecli"
	"github.com/norvexlabs/stowage-deploy/internal/testutil"
	"github.com/norvexlabs/stowage-deploy/internal/unit"
)

const digest = "@sha256:0123456789abcdef0123456789abcdef0123456789abcdef0123456789abcdef"

// operatorDir is an operator's directory on the test cloud: its .env, the pair stack, each fake
// product's release 2026.12.3 published and pinned there.
func operatorDir(t *testing.T) (home string, rel *releases) {
	t.Helper()
	testutil.NeedTofu(t)
	dir := t.TempDir()
	if err := os.CopyFS(filepath.Join(dir, "testdata"), os.DirFS("../../testdata")); err != nil {
		t.Fatal(err)
	}
	home = filepath.Join(dir, "testdata", "operator")
	rel = newReleases(filepath.Join(dir, "testdata", "products"), "2026.12.3")
	for _, p := range []string{"alpha", "beta", "gamma"} {
		pin := "PRODUCT=" + p + "\nFROM=" + fromOf(p) + "\nVERSION=2026.12.3\nREVISION=1\nCHANNEL=stable\n" +
			"OPENTOFU=" + packageOf(p, "2026.12.3") + "\nSIGNED_BY=" + signedBy + "\n"
		for _, box := range map[string][]string{"alpha": {"hub"}, "beta": {"app"}, "gamma": {"hub", "edge"}}[p] {
			pin += "INSTALLER_" + box + "=" + registryPrefix + "/" + p + "-" + box + "-installer" + digest + "\n"
		}
		writeFile(t, filepath.Join(home, "pins", p+".env"), pin)
	}
	writeFile(t, filepath.Join(home, ".env"), "PROVIDER="+localtest.Name+"\nSTATE_STORE=local\nSTATE_DIR="+filepath.Join(dir, "store")+
		"\nSTATE_PASSPHRASE=correct-horse-battery-staple-0123\nSSH_SOURCES=192.0.2.0/24\nALPHA_TOKEN=tok-app-test-1\n")
	return home, rel
}

func writeFile(t *testing.T, path, s string) {
	t.Helper()
	if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, []byte(s), 0o600); err != nil {
		t.Fatal(err)
	}
}

func deployment(t *testing.T, a *App, dev *model.Dev) *model.Deployment {
	t.Helper()
	alpha, err := model.ReadPin(a.Home, "alpha")
	if err != nil {
		t.Fatal(err)
	}
	beta, err := model.ReadPin(a.Home, "beta")
	if err != nil {
		t.Fatal(err)
	}
	d := &model.Deployment{Format: model.RecordFormat, Slug: "acme", Stack: "pair", Cloud: localtest.Name, Location: "here", Units: map[string]*model.Unit{
		"hub": {Product: "alpha", Instance: &model.Instance{Pin: alpha, Settings: map[string]any{"size": "large"}, Dev: dev}},
		"app": {Product: "beta", Instance: &model.Instance{Pin: beta}},
	}}
	if err := a.PutDeployment(context.Background(), d); err != nil {
		t.Fatal(err)
	}
	return d
}

// A unit whose root needs a provider in no registry is opened with it from the mirror: the
// release installed, checked, into the mirror, and OpenTofu's init given the CLI configuration
// that takes it from there alone (no implicit plugin directory of the operator's: HOME is empty).
func TestAUnitTakesAMirroredProviderFromTheMirror(t *testing.T) {
	home, rel := operatorDir(t)
	gpgHome, fpr, key := mirrortest.GPGHome(t, "Release <r@example.invalid>")
	defer func(f string) { mirror.Fingerprint = f }(mirror.Fingerprint)
	mirror.Fingerprint = fpr
	t.Setenv("HOME", t.TempDir())
	t.Setenv("TF_PLUGIN_CACHE_DIR", "")
	t.Setenv("TF_CLI_CONFIG_FILE", "")
	a := load(t, home, rel)
	a.Yes = true
	a.Mirror.Fetch = mirrortest.FakeRelease(t, gpgHome, key, mirror.KeyPath, a.Mirror.OS, a.Mirror.Arch)
	dir := filepath.Join(t.TempDir(), "alpha")
	if err := os.CopyFS(dir, os.DirFS(filepath.Join(rel.products, "alpha"))); err != nil {
		t.Fatal(err)
	}
	writeFile(t, filepath.Join(dir, "local", "stowage.tf"), `terraform {
  required_providers {
    stowage = { source = "norvexlabs/stowage", version = "`+mirrortest.Version+`" }
  }
}
`)
	d := deployment(t, a, &model.Dev{RootDir: dir})
	s, err := a.Stack("pair")
	if err != nil {
		t.Fatal(err)
	}
	hub, err := a.Open(context.Background(), d, s, model.Ref{Unit: "hub"})
	if err != nil {
		t.Fatal(err)
	}
	lock, err := os.ReadFile(filepath.Join(hub.Root, ".terraform.lock.hcl"))
	if err != nil || !strings.Contains(string(lock), `provider "registry.opentofu.org/norvexlabs/stowage"`) || !strings.Contains(string(lock), `version     = "`+mirrortest.Version+`"`) {
		t.Fatalf("lock %s %v", lock, err)
	}
	// The provider OpenTofu installed is the fake release's, never a registry's.
	got, err := filepath.Glob(filepath.Join(a.Cache, "tofu", "acme", "hub.d", "providers", "registry.opentofu.org", "norvexlabs", "stowage", mirrortest.Version, "*", "terraform-provider-stowage_v"+mirrortest.Version))
	if err != nil || len(got) != 1 {
		t.Fatalf("installed %v %v", got, err)
	}
	if b, err := os.ReadFile(got[0]); err != nil || string(b) != mirrortest.Provider {
		t.Fatalf("installed %q %v", b, err)
	}
	// A rekey initialises the unit as its own init does: the provider from the mirror alone.
	a.Env["STATE_PASSPHRASE_OLD"] = "an-old-state-passphrase-01"
	if err := a.Rekey(context.Background(), []string{"acme"}, false); err != nil {
		t.Fatal(err)
	}
	delete(a.Env, "STATE_PASSPHRASE_OLD")
	// A published package's lock file is taken as it is: one that lacks a provider its root needs
	// fails init, never completed.
	writeFile(t, filepath.Join(rel.products, "alpha", "local", "stowage.tf"), mustRead(t, filepath.Join(dir, "local", "stowage.tf")))
	d.Units["hub"].Dev = nil
	_, err = a.Open(context.Background(), d, s, model.Ref{Unit: "hub"})
	if err == nil || !strings.Contains(err.Error(), "OpenTofu's init failed") {
		t.Fatalf("a package's lock completed: %v", err)
	}
	if logs, _ := filepath.Glob(filepath.Join(a.Cache, "logs", "*-acme-hub-init.log")); len(logs) == 0 || !strings.Contains(mustRead(t, logs[len(logs)-1]), "-lockfile=readonly") {
		t.Fatalf("no readonly lock in %v", logs)
	}
}

// A deployment of two wired products, each unit opened at its product's pinned tag: the hub's
// variables are the contract's, its location, its settings and its product's .env keys; the app
// is wired from the hub once the hub is applied; list, show and templates read it all back.
func TestADeploymentsUnitsAreOpenedAtTheirPinsAndGivenTheirVariables(t *testing.T) {
	t.Parallel()
	home, rel := operatorDir(t)
	onS3(t, home) // the working copy as made, no backend override in it
	a := load(t, home, rel)
	a.Yes = true
	ctx := context.Background()
	d := deployment(t, a, nil)
	s, err := a.Stack("pair")
	if err != nil {
		t.Fatal(err)
	}
	hub, err := a.Open(context.Background(), d, s, model.Ref{Unit: "hub"})
	if err != nil {
		t.Fatal(err)
	}
	if hub.Root != filepath.Join(a.Cache, "work", hub.Instance.Pin.Digest(), "local") {
		t.Fatalf("opened at %s", hub.Root)
	}
	if got := strings.Join(rel.fetched, ","); got != fromOf("alpha")+" 2026.12.3 r1 stable" {
		t.Fatalf("fetched %s", got)
	}
	a.Env["RELEASE_PUBLIC_KEY_FILES"] = "~/k/a.pub,~/k/b.pub,keys/c.pub" // each item ~/… the home's
	in, err := a.Inputs(hub, nil)
	if err != nil {
		t.Fatal(err)
	}
	userHome, err := os.UserHomeDir()
	if err != nil {
		t.Fatal(err)
	}
	want := []any{filepath.Join(userHome, "k", "a.pub"), filepath.Join(userHome, "k", "b.pub"), filepath.Join(home, "keys", "c.pub")}
	if got, _ := in["release_public_key_files"].V.([]any); !slices.Equal(got, want) {
		t.Errorf("release_public_key_files: %v, want %v", got, want)
	}
	// A workflow's identity reaches the roots of a product whose descriptor says they take one alone;
	// a list of identities alone is refused for another.
	pub, _ := releaseKey(t)
	writeFile(t, filepath.Join(home, "keys", "c.pub"), pub)
	writeFile(t, filepath.Join(home, "keys", "w.json"), `{"kind":"github-workflow"}`)
	a.Env["RELEASE_PUBLIC_KEY_FILES"] = "keys/w.json,keys/c.pub"
	if in, err := a.Inputs(hub, nil); err != nil || !slices.Equal(in["release_public_key_files"].V.([]any), []any{filepath.Join(home, "keys", "c.pub")}) {
		t.Errorf("an identity given to a root that takes none: %v, %v", in["release_public_key_files"].V, err)
	}
	hub.Descriptor.WorkflowIdentities = true
	if in, err := a.Inputs(hub, nil); err != nil || len(in["release_public_key_files"].V.([]any)) != 2 {
		t.Errorf("a root that takes identities: %v, %v", in["release_public_key_files"].V, err)
	}
	hub.Descriptor.WorkflowIdentities = false
	a.Env["RELEASE_PUBLIC_KEY_FILES"] = "keys/w.json"
	if _, err := a.Inputs(hub, nil); err != nil {
		t.Errorf("identities alone, for a root that declares no keys: %v", err)
	}
	hub.Module.Variables[keysVariable] = &rootmod.Variable{Name: keysVariable}
	if _, err := a.Inputs(hub, nil); err == nil || !strings.Contains(err.Error(), "alpha's package does not say its roots take one") || !strings.Contains(err.Error(), "workflow_identities: true") {
		t.Errorf("identities alone: %v", err)
	}
	delete(hub.Module.Variables, keysVariable)
	a.Env["RELEASE_PUBLIC_KEY_FILES"] = "keys/c.pub"
	for k, want := range map[string]any{"slug": "acme", "zone": "here", "size": "large", "release_version": "2026.12.3", "power": "on", "bucket": "local-disks"} {
		if in[k].V != want {
			t.Errorf("%s: %v, want %v", k, in[k].V, want)
		}
	}
	if v := in["alpha_token"]; v.V != "tok-app-test-1" || !v.Secret {
		t.Errorf("alpha_token: %+v", v)
	}
	if _, ok := in["unit_name"]; ok {
		t.Error("unit_name given to a unit that is not repeated")
	}
	if _, err := hub.Change(in, unit.PlanOpts{Expect: hub.Expect()}, "make it"); err != nil {
		t.Fatal(err)
	}
	d.Units["hub"].Applied = true
	app, err := a.Open(context.Background(), d, s, model.Ref{Unit: "app"})
	if err != nil {
		t.Fatal(err)
	}
	wired, err := a.Wired(context.Background(), app, false, false)
	if err != nil || wired["endpoint"].V != "https://hub.acme.example/analyze" {
		t.Fatalf("%v %v", wired, err)
	}
	// Its producer not applied: refused, a command as typed too; a remove leaves it out.
	d.Units["hub"].Applied = false
	for _, typed := range []bool{false, true} {
		if _, err := a.Wired(context.Background(), app, false, typed); err == nil || !strings.Contains(err.Error(), "not applied yet") {
			t.Errorf("typed %v: %v", typed, err)
		}
	}
	if w, err := a.Wired(context.Background(), app, true, false); err != nil || len(w) != 0 {
		t.Errorf("a remove: %v %v", w, err)
	}
	d.Units["hub"].Applied = true
	// The endpoint is wired and held back by the later analyzer key: left out until it is given.
	in, err = a.Inputs(app, wired)
	if err != nil {
		t.Fatal(err)
	}
	if _, ok := in["endpoint"]; ok {
		t.Fatal("a wired variable held back by a later one given before it")
	}
	if _, err := app.Change(in, unit.PlanOpts{Expect: app.Expect()}, "make it"); err != nil {
		t.Fatal(err)
	}
	// Given: its key is read from its operator file, the record holding a marker alone.
	writeFile(t, filepath.Join(home, "secrets", "acme.analyzer-key"), "ak-secret-1234\n")
	app.Instance.Given = []string{"analyzer_key"}
	in, err = a.Inputs(app, wired)
	if err != nil || !in["endpoint"].Required || in["analyzer_key"].V != "ak-secret-1234" || !in["analyzer_key"].Secret {
		t.Fatalf("%v %v", in, err)
	}
	if _, err := app.Change(in, unit.PlanOpts{Expect: app.Expect()}, "make it"); err != nil {
		t.Fatal(err)
	}
	d.Units["app"].Applied = true
	if err := a.PutDeployment(ctx, d); err != nil {
		t.Fatal(err)
	}
	rows, err := a.List(ctx)
	if err != nil || len(rows) != 1 || rows[0].Slug != "acme" || rows[0].Power != "on" || len(rows[0].Units) != 2 || rows[0].OffPin || rows[0].Carried {
		t.Fatalf("%+v %v", rows, err)
	}
	_, boxes, err := a.Show(ctx, "acme")
	if err != nil || len(boxes) != 2 || boxes[0].Ref != "app" || boxes[1].Box != "hub" || boxes[1].Address != "192.0.2.10" || boxes[1].Names[0] != "hub.acme.example" {
		t.Fatalf("%+v %v", boxes, err)
	}
	tpl, err := a.Templates(ctx)
	if err != nil || len(tpl) != 2 || tpl[0].Product != "alpha" || tpl[1].Product != "gamma" || tpl[0].Name != "big" || tpl[0].Options != "--size large" {
		t.Fatalf("%+v %v", tpl, err)
	}
	if err := a.Tofu(ctx, "acme", []string{"hub", "state", "list"}); err != nil {
		t.Fatal(err)
	}
	// A pin moved on (or back: the install's release scheme orders them): the deployment is off it.
	writeFile(t, filepath.Join(home, "pins", "alpha.env"), strings.Replace(mustRead(t, filepath.Join(home, "pins", "alpha.env")), "VERSION=2026.12.3", "VERSION=2026.12.2", 1))
	if rows, _ := a.List(ctx); !rows[0].OffPin {
		t.Fatal("not off its pin")
	}
}

func mustRead(t *testing.T, p string) string {
	t.Helper()
	b, err := os.ReadFile(p)
	if err != nil {
		t.Fatal(err)
	}
	return string(b)
}

// A unit made from a local package directory (--root-dir) runs in a copy of it, nothing fetched:
// the copy takes neither an operator's OpenTofu data nor an override, and the directory is left as
// it was. Its deployment is marked.
func TestADevelopmentUnitRunsInACopyOfItsLocalDirectory(t *testing.T) {
	t.Parallel()
	home, rel := operatorDir(t)
	onS3(t, home) // the working copy as made, no backend override in it
	a := load(t, home, rel)
	dir := filepath.Join(rel.products, "alpha")
	writeFile(t, filepath.Join(dir, "local", ".terraform", "x"), "an operator's")
	writeFile(t, filepath.Join(dir, "local", "terraform.tfstate"), "an operator's")
	if err := os.Symlink("../stowage-deploy.yaml", filepath.Join(dir, "local", "linked.yaml")); err != nil {
		t.Fatal(err)
	}
	link := filepath.Join(t.TempDir(), "pkg") // a --root-dir given as a link to the directory
	if err := os.Symlink(dir, link); err != nil {
		t.Fatal(err)
	}
	d := deployment(t, a, &model.Dev{RootDir: link})
	s, _ := a.Stack("pair")
	o, err := a.Open(context.Background(), d, s, model.Ref{Unit: "hub"})
	if err != nil {
		t.Fatal(err)
	}
	key, err := roots.Key(filepath.Dir(o.Root))
	if err != nil {
		t.Fatal(err)
	}
	if o.Root != filepath.Join(a.Cache, "work", "dev-"+key, "local") || !d.IsDev() {
		t.Fatalf("%s", o.Root)
	}
	for _, f := range []string{".terraform", "terraform.tfstate"} {
		if _, err := os.Stat(filepath.Join(o.Root, f)); err == nil {
			t.Errorf("%s copied", f)
		}
	}
	if fi, err := os.Lstat(filepath.Join(o.Root, "linked.yaml")); err != nil || !fi.Mode().IsRegular() {
		t.Errorf("a link not copied as its file: %v %v", fi, err)
	}
	if len(rel.fetched) != 0 {
		t.Fatalf("fetched %v", rel.fetched)
	}
	// Its product's pin moved on: a dev unit is never shown off its pin (upgrade refuses it).
	writeFile(t, model.PinPath(home, "alpha"), strings.Replace(mustRead(t, model.PinPath(home, "alpha")), "VERSION=2026.12.3", "VERSION=2026.12.2", 1))
	if rows, err := a.List(context.Background()); err != nil || len(rows) != 1 || rows[0].OffPin || !rows[0].Dev {
		t.Fatalf("%+v %v", rows, err)
	}
	if left, _ := filepath.Glob(filepath.Join(dir, "local", "*")); len(left) != 4 {
		t.Fatalf("the directory changed: %v", left)
	}
	// Edited, it runs in a copy of its new content; an override file in it breaks the contract.
	writeFile(t, filepath.Join(dir, "local", "notes.tf"), "# edited\n")
	if o2, err := a.Open(context.Background(), d, s, model.Ref{Unit: "hub"}); err != nil || o2.Root == o.Root {
		t.Fatalf("%v %v", o2, err)
	}
	writeFile(t, filepath.Join(dir, "local", "x_override.tf"), "# an operator's\n")
	if _, err := a.Open(context.Background(), d, s, model.Ref{Unit: "hub"}); err == nil || !strings.Contains(err.Error(), "an override file (x_override.tf): the root contract allows none") {
		t.Fatalf("got %v", err)
	}
}

// A unit's package is fetched once into the cache, read-only, and fetched again (its pin's
// revision and channel) when the cache lost it; a release that names another package than the
// pin's is refused.
func TestAPackageIsFetchedAgainWhenTheCacheLostIt(t *testing.T) {
	t.Parallel()
	home, rel := operatorDir(t)
	a := load(t, home, rel)
	d := deployment(t, a, nil)
	s, _ := a.Stack("pair")
	for range 2 {
		if _, err := a.Open(context.Background(), d, s, model.Ref{Unit: "hub"}); err != nil {
			t.Fatal(err)
		}
	}
	pin := d.Units["hub"].Pin
	cached := roots.Dir(a.Cache, pin.Digest())
	if len(rel.fetched) != 1 {
		t.Fatalf("fetched %v", rel.fetched)
	}
	if fi, err := os.Stat(filepath.Join(cached, model.DescriptorFile)); err != nil || fi.Mode().Perm()&0o222 != 0 { // its mode: root writes past it
		t.Fatalf("the cached package is writable: %v %v", fi, err)
	}
	if left, _ := filepath.Glob(filepath.Join(a.Cache, "roots", ".*")); len(left) != 0 {
		t.Fatalf("left in the cache: %v", left)
	}
	if err := os.RemoveAll(cached); err != nil {
		t.Fatal(err)
	}
	if _, err := a.Open(context.Background(), d, s, model.Ref{Unit: "hub"}); err != nil {
		t.Fatal(err)
	}
	if got := rel.fetched[len(rel.fetched)-1]; len(rel.fetched) != 2 || got != fromOf("alpha")+" 2026.12.3 r1 stable" {
		t.Fatalf("fetched %v", rel.fetched)
	}
	pin.OpenTofu = packageOf("alpha", "2026.12.9")
	if _, err := a.Open(context.Background(), d, s, model.Ref{Unit: "hub"}); err == nil || !strings.Contains(err.Error(), "now names the package "+packageOf("alpha", "2026.12.3")+", not the pinned") {
		t.Fatalf("got %v", err)
	}
	if _, err := os.Stat(roots.Dir(a.Cache, pin.Digest())); err == nil {
		t.Fatal("another package cached under the pin's digest")
	}
	// A published package holding a state is refused, never run without it.
	pin.OpenTofu = packageOf("alpha", "2026.12.3")
	writeFile(t, filepath.Join(rel.products, "alpha", "local", "terraform.tfstate"), "{}")
	for _, d := range []string{roots.Dir(a.Cache, pin.Digest()), filepath.Join(a.Cache, "work")} {
		if err := os.RemoveAll(d); err != nil {
			t.Fatal(err)
		}
	}
	if _, err := a.Open(context.Background(), d, s, model.Ref{Unit: "hub"}); err == nil || !strings.Contains(err.Error(), "which a working copy would leave out: refused") {
		t.Fatalf("got %v", err)
	}
	if err := a.Pin(context.Background(), "alpha", "2026.12.3", PinOpts{}); err == nil || !strings.Contains(err.Error(), "which a working copy would leave out: refused") {
		t.Fatalf("a package holding a state pinned: %v", err)
	}
}

// The descriptor's .env keys: a missing one named, a file given as its content base64, keys
// `with` one another together or not at all.
func TestTheDescriptorsEnvKeysBecomeVariables(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()
	writeFile(t, filepath.Join(dir, "secrets", "cert.p12"), "PKCS12-bytes")
	d, err := model.ParseDescriptor("d", []byte(`format: 1
product: alpha
location_var: zone
roots: { local: r }
installers: { hub: alpha-hub-installer }
env:
  CERT: { var: cert, secret: true, file: base64, with: [CERT_PASSWORD] }
  CERT_PASSWORD: { var: cert_password, secret: true }
  NOTE: { var: note, optional: true }
`))
	if err != nil {
		t.Fatal(err)
	}
	a := &App{Home: dir, Env: env.Values{"CERT": "secrets/cert.p12", "CERT_PASSWORD": "pw-1234"}}
	in, err := a.envInputs(d)
	if err != nil {
		t.Fatal(err)
	}
	if in["cert"].V != base64.StdEncoding.EncodeToString([]byte("PKCS12-bytes")) || !in["cert"].Secret || in["cert_password"].V != "pw-1234" {
		t.Fatalf("%+v", in)
	}
	if _, ok := in["note"]; ok {
		t.Fatal("an empty optional key given")
	}
	a.Env = env.Values{"CERT": "secrets/cert.p12"}
	if _, err := a.envInputs(d); err == nil || !strings.Contains(err.Error(), "go together") {
		t.Fatalf("got %v", err)
	}
	a.Env = env.Values{}
	if _, err := a.envInputs(d); err == nil || !strings.Contains(err.Error(), ".env lacks CERT CERT_PASSWORD") {
		t.Fatalf("got %v", err)
	}
}

func TestAUnitIsNamedByItsNameAndARepeatedOneByItsInstance(t *testing.T) {
	t.Parallel()
	d := &model.Deployment{Slug: "acme", Units: map[string]*model.Unit{
		"base":  {Product: "alpha", Instance: &model.Instance{}},
		"relay": {Product: "alpha", Instances: map[string]*model.Instance{"r1": {}}},
	}}
	if r, rest, err := ParseRef(d, []string{"base", "plan"}); err != nil || r.String() != "base" || rest[0] != "plan" {
		t.Fatalf("%v %v %v", r, rest, err)
	}
	if r, rest, err := ParseRef(d, []string{"relay", "r1", "plan"}); err != nil || r.String() != "relay.r1" || rest[0] != "plan" {
		t.Fatalf("%v %v %v", r, rest, err)
	}
	for _, args := range [][]string{{"relay", "plan"}, {"relay"}, {"nope", "plan"}, {}} {
		if _, _, err := ParseRef(d, args); err == nil {
			t.Errorf("%v taken", args)
		}
	}
}

// SSH_SOURCES is refused as the VM module refuses it: each a CIDR written masked, one at least.
func TestSSHSourcesAreMaskedCIDRs(t *testing.T) {
	t.Parallel()
	for _, ok := range [][]string{{"203.0.113.4/32"}, {"192.0.2.0/24", "2001:db8::/32"}} {
		if err := ValidSSHSources(ok); err != nil {
			t.Fatalf("%v: %v", ok, err)
		}
	}
	for _, bad := range [][]string{nil, {"192.0.2.7/24"}, {"203.0.113.4"}, {"2001:db8::1/32"}, {"10.0.0.0/7"}} {
		if err := ValidSSHSources(bad); err == nil {
			t.Fatalf("%v taken", bad)
		}
	}
}

func TestAnAddressIsAdmittedByAnyOfItsSources(t *testing.T) {
	t.Parallel()
	src := env.List("203.0.113.7/32, 198.51.100.0/24")
	for addr, ok := range map[string]bool{"203.0.113.7": true, "198.51.100.200": true, "203.0.113.8": false, "": false, "nonsense": false} {
		if Admitted(addr, src) != ok {
			t.Errorf("%q", addr)
		}
	}
	if err := SSHPreflight("203.0.113.8", src); err == nil || !strings.Contains(err.Error(), "Add 203.0.113.8/32 to SSH_SOURCES") {
		t.Fatalf("got %v", err)
	}
	if err := SSHPreflight("2001:db8::1", []string{"2001:db8:1::/48"}); err == nil || !strings.Contains(err.Error(), "Add 2001:db8::1/128 to SSH_SOURCES") {
		t.Fatalf("got %v", err)
	}
}

// This machine's address is looked up only when PUBLIC_ADDRESS says lookup; given, it is taken as
// it is; unset, nothing is asked and the preflight is skipped; anything else is refused at load.
func TestThePublicAddressIsLookedUpOnlyWhenAskedFor(t *testing.T) {
	home, rel := operatorDir(t)
	a := load(t, home, rel)
	ctx := context.Background()
	asked := 0
	a.Here = func(context.Context) string { asked++; return "203.0.113.9" }
	for v, want := range map[string]string{"": "PUBLIC_ADDRESS is not set in .env", "none": "", "192.0.2.7": "", "203.0.113.9": "does not admit", "lookup": "does not admit"} {
		a.Env["PUBLIC_ADDRESS"] = v
		if err := a.preflight(ctx); (want == "") != (err == nil) || (err != nil && !strings.Contains(err.Error(), want)) {
			t.Errorf("%q: %v", v, err)
		}
	}
	if asked != 1 {
		t.Fatalf("looked up %d times", asked)
	}
	for v, want := range map[string][2]string{"none": {"", "PUBLIC_ADDRESS=none"}, "192.0.2.7": {"192.0.2.7", ""}, "lookup": {"203.0.113.9", ""}} {
		a.Env["PUBLIC_ADDRESS"] = v
		if h, why, err := a.publicAddress(ctx); err != nil || h != want[0] || why != want[1] {
			t.Errorf("%q: %q %q %v", v, h, why, err)
		}
	}
	a.Here = func(context.Context) string { return "" }
	a.Env["PUBLIC_ADDRESS"] = "lookup"
	if h, why, err := a.publicAddress(ctx); err != nil || h != "" || !strings.Contains(why, "could not be looked up") {
		t.Errorf("a failed lookup: %q %q %v", h, why, err)
	}
	b, _ := os.ReadFile(filepath.Join(home, ".env"))
	writeFile(t, filepath.Join(home, ".env"), string(b)+"PUBLIC_ADDRESS=my-laptop\n")
	if _, err := Load(home, ""); err == nil || !strings.Contains(err.Error(), `PUBLIC_ADDRESS: "my-laptop" is not an address`) {
		t.Fatalf("got %v", err)
	}
}

// lookup takes an IPv4 address alone from the answer.
func TestALookupTakesAnIPv4AddressAlone(t *testing.T) {
	answer := ""
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) { io.WriteString(w, answer) }))
	defer srv.Close()
	old := traceURL
	traceURL = srv.URL
	defer func() { traceURL = old }()
	for a, want := range map[string]string{"fl=1\nip=203.0.113.9\nts=2\n": "203.0.113.9", "ip=2001:db8::1\n": "", "ip=<html>\n": "", "nothing\n": ""} {
		answer = a
		if got := PublicAddress(context.Background()); got != want {
			t.Errorf("%q: %q", a, got)
		}
	}
}

// A deployment with no record is none; a record of another slug is refused; a passphrase too
// short is refused at load.
func TestARecordIsTheSlugsOwn(t *testing.T) {
	t.Parallel()
	home, rel := operatorDir(t)
	a := load(t, home, rel)
	ctx := context.Background()
	if _, err := a.Deployment(ctx, "acme"); err == nil || !strings.Contains(err.Error(), "no deployment acme") {
		t.Fatalf("got %v", err)
	}
	d := deployment(t, a, nil)
	b, _ := d.Marshal()
	if err := a.Store.Put(ctx, a.Layout.Deployment("other"), b); err != nil {
		t.Fatal(err)
	}
	if _, err := a.Deployment(ctx, "other"); err == nil || !strings.Contains(err.Error(), "its slug is acme") {
		t.Fatalf("got %v", err)
	}
	writeFile(t, filepath.Join(home, ".env"), "PROVIDER=local\nSTATE_STORE=local\nSTATE_PASSPHRASE=short\n")
	if _, err := Load(home, ""); err == nil || !strings.Contains(err.Error(), "STATE_PASSPHRASE") {
		t.Fatalf("got %v", err)
	}
}

// A unit carried from another tool is never opened: adopt gives it its pin first.
func TestACarriedUnitIsNeverOpened(t *testing.T) {
	t.Parallel()
	home, rel := operatorDir(t)
	a := load(t, home, rel)
	d := deployment(t, a, nil)
	d.Units["hub"].Pin, d.Units["hub"].Carried = nil, true
	s, _ := a.Stack("pair")
	if _, err := a.Open(context.Background(), d, s, model.Ref{Unit: "hub"}); err == nil || !strings.Contains(err.Error(), "acme/hub: carried from another tool: stowage-deploy adopt acme first") {
		t.Fatalf("got %v", err)
	}
}

// A secret later value is never in the record: given (the record's marker), it is read from its
// operator file, which must be there; one found among the settings is refused.
func TestASecretLaterValueIsReadFromItsOperatorFileAlone(t *testing.T) {
	t.Parallel()
	home, rel := operatorDir(t)
	a := load(t, home, rel)
	d := deployment(t, a, nil)
	s, _ := a.Stack("pair")
	o, err := a.Open(context.Background(), d, s, model.Ref{Unit: "app"})
	if err != nil {
		t.Fatal(err)
	}
	wired := map[string]model.WiredValue{"endpoint": {V: "https://x"}}
	o.Instance.Given = []string{"analyzer_key"}
	if _, err := a.Inputs(o, wired); err == nil || !strings.Contains(err.Error(), "acme.analyzer-key") {
		t.Fatalf("no operator file: %v", err)
	}
	o.Instance.Settings = map[string]any{"analyzer_key": "in-the-record"}
	if _, err := a.Inputs(o, wired); err == nil || !strings.Contains(err.Error(), "a secret") {
		t.Fatalf("a secret in the settings: %v", err)
	}
	// The tool's own variables are never given again by a wiring.
	o.Instance.Settings, o.Instance.Given = nil, nil
	if _, err := a.Inputs(o, map[string]model.WiredValue{"zone": {V: "elsewhere"}}); err == nil || !strings.Contains(err.Error(), "gives it itself") {
		t.Fatalf("got %v", err)
	}
}

// With STATE_STORE=local, the records and the states are kept under STATE_DIR (default
// <home>/.state); STATE_DIR without it, or another STATE_STORE, is refused.
func TestALocalStateKeepsEverythingUnderStateDir(t *testing.T) {
	t.Parallel()
	home, rel := operatorDir(t)
	dotenv := regexp.MustCompile(`(?m)^STATE_(STORE|DIR)=.*\n`).ReplaceAllString(mustRead(t, filepath.Join(home, ".env")), "")
	writeFile(t, filepath.Join(home, ".env"), dotenv+"STATE_STORE=local\n")
	a := load(t, home, rel)
	a.Yes = true
	d := deployment(t, a, nil)
	s, _ := a.Stack("pair")
	hub, err := a.Open(context.Background(), d, s, model.Ref{Unit: "hub"})
	if err != nil {
		t.Fatal(err)
	}
	in, err := a.Inputs(hub, nil)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := hub.Change(in, unit.PlanOpts{Expect: hub.Expect()}, "make it"); err != nil {
		t.Fatal(err)
	}
	for _, k := range []string{a.Layout.Deployment("acme"), a.Layout.State("acme", "hub")} {
		if _, err := os.Stat(filepath.Join(home, ".state", filepath.FromSlash(k))); err != nil {
			t.Errorf("%s: %v", k, err)
		}
	}
	if _, err := os.Stat(filepath.Join(hub.Root, unit.OverrideFile)); err != nil {
		t.Fatalf("no override: %v", err)
	}
	// Its working copy, holding the override, is never the one a run on a bucket takes.
	if want := filepath.Join(a.Cache, "work", hub.Instance.Pin.Digest()+"-local", "local"); hub.Root != want {
		t.Errorf("opened at %s, want %s", hub.Root, want)
	}
	for extra, want := range map[string]string{
		"STATE_DIR=/x\n":     "STATE_DIR is STATE_STORE=local's",
		"STATE_STORE=disk\n": `STATE_STORE "disk": s3`,
	} {
		writeFile(t, filepath.Join(home, ".env"), dotenv+extra)
		if _, err := Load(home, a.Cache); err == nil || !strings.Contains(err.Error(), want) {
			t.Errorf("%s: %v", extra, err)
		}
	}
}

// A unit's stack_ipv6 is recorded from the stack before its first plan (true, false, or null for
// left out) and given from the record: left out, the variable is not given. A root that declares
// none is refused: before anything is recorded, naming the stack's key; once recorded (a new pin's
// root), naming the pin.
func TestTheStacksStackIPv6IsRecordedAndReachesTheRoot(t *testing.T) {
	t.Parallel()
	home, rel := operatorDir(t)
	a := load(t, home, rel)
	a.Yes = true
	d := deployment(t, a, nil)
	s, err := a.Stack("pair")
	if err != nil {
		t.Fatal(err)
	}
	hub, err := a.Open(context.Background(), d, s, model.Ref{Unit: "hub"})
	if err != nil {
		t.Fatal(err)
	}
	setUnit := func(name string, v *bool) {
		u := s.Units[name]
		u.StackIPv6 = v
		s.Units[name] = u
	}
	in, err := a.Inputs(hub, nil)
	if err != nil {
		t.Fatal(err)
	}
	if v, ok := in["stack_ipv6"]; ok {
		t.Fatalf("stack_ipv6 given with nothing recorded: %+v", v)
	}
	for _, want := range []bool{true, false} {
		delete(hub.Instance.Settings, "stack_ipv6")
		setUnit("hub", &want)
		if rec, err := recordStackIPv6(hub); err != nil || !rec || hub.Instance.Settings["stack_ipv6"] != want {
			t.Fatalf("recorded %v %v: %v", rec, err, hub.Instance.Settings["stack_ipv6"])
		}
		in, err := a.Inputs(hub, nil)
		if err != nil {
			t.Fatal(err)
		}
		if in["stack_ipv6"].V != want {
			t.Fatalf("stack_ipv6: %v, want %v", in["stack_ipv6"].V, want)
		}
		p, err := hub.Plan(in, unit.PlanOpts{Expect: hub.Expect()})
		if err != nil {
			t.Fatal(err)
		}
		got := string(p.Plan.Variables["stack_ipv6"].Value)
		p.Discard()
		if got != fmt.Sprint(want) {
			t.Fatalf("the plan's stack_ipv6: %s, want %v", got, want)
		}
	}
	// Recorded already: the stack's value is not taken again.
	setUnit("hub", nil)
	if rec, err := recordStackIPv6(hub); err != nil || rec || hub.Instance.Settings["stack_ipv6"] != false {
		t.Fatalf("recorded again: %v %v %v", rec, err, hub.Instance.Settings["stack_ipv6"])
	}
	// Left out: recorded null, not given.
	delete(hub.Instance.Settings, "stack_ipv6")
	if rec, err := recordStackIPv6(hub); err != nil || !rec {
		t.Fatalf("%v %v", rec, err)
	}
	if v, ok := hub.Instance.Settings["stack_ipv6"]; !ok || v != nil {
		t.Fatalf("left out recorded as %v %v", v, ok)
	}
	if in, err := a.Inputs(hub, nil); err != nil || in["stack_ipv6"].V != nil {
		t.Fatalf("left out given: %v %v", in["stack_ipv6"], err)
	} else if _, ok := in["stack_ipv6"]; ok {
		t.Fatal("left out given as null")
	}
	app, err := a.Open(context.Background(), d, s, model.Ref{Unit: "app"})
	if err != nil {
		t.Fatal(err)
	}
	on := true
	setUnit("app", &on)
	_, err = recordStackIPv6(app)
	if err == nil || !strings.Contains(err.Error(), "acme/app: stacks/pair.yaml gives units.app.stack_ipv6, and the root of beta on "+localtest.Name+" declares no stack_ipv6 (its release cannot take it): take the key out of the stack, or pin a release whose root declares it") {
		t.Fatalf("a root without stack_ipv6 given it: %v", err)
	}
	if _, ok := app.Instance.Settings["stack_ipv6"]; ok {
		t.Fatal("recorded though refused")
	}
	app.Instance.Settings["stack_ipv6"] = true
	if in, err := a.Inputs(app, nil); err != nil || in["stack_ipv6"].V != true {
		t.Fatalf("a recorded stack_ipv6 not given (the root's declarations filter it): %v %v", in["stack_ipv6"], err)
	}
	if err = stackIPv6Root(app); err == nil || !strings.Contains(err.Error(), "acme/app: its boxes were made with stack_ipv6 true (units.app.stack_ipv6 of stacks/pair.yaml), and the root of beta on "+localtest.Name+" declares no stack_ipv6 (its release cannot take it): pin a release whose root declares it") {
		t.Fatalf("a recorded stack_ipv6 for a root without it: %v", err)
	}
	// A development run's local package: the fix is its root's.
	app.Instance.Dev = &model.Dev{RootDir: "/src/beta"}
	if err = stackIPv6Root(app); err == nil || !strings.Contains(err.Error(), "declares no stack_ipv6 (its local package cannot take it): declare a stack_ipv6 variable (bool) in the root of its local package (--root-dir /src/beta)") {
		t.Fatalf("a local package's root without it: %v", err)
	}
	delete(app.Instance.Settings, "stack_ipv6")
	if _, err = recordStackIPv6(app); err == nil || !strings.Contains(err.Error(), "take the key out of the stack, or declare a stack_ipv6 variable (bool) in the root of its local package (--root-dir /src/beta)") {
		t.Fatalf("a local package's root without it, given it: %v", err)
	}
}

// The commands that make a unit's boxes again are the ones remove and add take: a repeated
// instance alone; an optional unit with the units that need it (at any depth) removed first and
// added after; the whole deployment when a unit made by create needs it, or for such a unit.
func TestTheCommandsThatMakeABoxAgainAreTheOnesRemoveTakes(t *testing.T) {
	t.Parallel()
	s, err := model.ParseStack("chain.yaml", []byte(`format: 1
stack: chain
units:
  base: { product: gamma }
  hub:  { product: alpha, optional: true }
  mid:  { product: alpha, optional: true, after: [hub] }
  app:  { product: beta, optional: true }
  relay: { product: alpha, repeated: true, after: [mid] }
  tail: { product: beta, optional: true, after: [app] }
  core: { product: gamma, after: [tail] }
wiring:
  app:
    endpoint: { from: hub, output: endpoint }
`))
	if err != nil {
		t.Fatal(err)
	}
	one := &model.Instance{}
	d := &model.Deployment{Slug: "acme", Units: map[string]*model.Unit{
		"base":  {Product: "gamma", Instance: one},
		"hub":   {Product: "alpha", Instance: one},
		"mid":   {Product: "alpha", Instance: one},
		"relay": {Product: "alpha", Instances: map[string]*model.Instance{"r2": one, "r1": one}},
	}}
	for ref, want := range map[model.Ref]string{
		{Unit: "relay", Name: "r1"}: "stowage-deploy remove acme relay r1, then stowage-deploy add acme relay r1 [options]",
		{Unit: "mid"}:               "stowage-deploy remove acme relay r1, then stowage-deploy remove acme relay r2, then stowage-deploy remove acme mid, then stowage-deploy add acme mid [options], then stowage-deploy add acme relay r1 [options], then stowage-deploy add acme relay r2 [options]",
		{Unit: "hub"}:               "stowage-deploy remove acme relay r1, then stowage-deploy remove acme relay r2, then stowage-deploy remove acme mid, then stowage-deploy remove acme hub, then stowage-deploy add acme hub [options], then stowage-deploy add acme mid [options], then stowage-deploy add acme relay r1 [options], then stowage-deploy add acme relay r2 [options]",
		{Unit: "base"}:              "stowage-deploy remove acme, then stowage-deploy create acme --stack chain [options]",
	} {
		if got := remakeCommands(d, s, ref); got != want {
			t.Errorf("%s:\n got %s\nwant %s", ref, got, want)
		}
	}
	// app and tail present: core, made by create, needs tail, which needs app.
	d.Units["app"] = &model.Unit{Product: "beta", Instance: one}
	d.Units["tail"] = &model.Unit{Product: "beta", Instance: one}
	d.Units["core"] = &model.Unit{Product: "gamma", Instance: one}
	if got, want := remakeCommands(d, s, model.Ref{Unit: "app"}), "stowage-deploy remove acme, then stowage-deploy create acme --stack chain [options]"; got != want {
		t.Errorf("app: %s", got)
	}
	// hub: app (wired from it) now present too, removed before hub, added after.
	delete(d.Units, "core")
	if got, want := remakeCommands(d, s, model.Ref{Unit: "hub"}), "stowage-deploy remove acme tail, then stowage-deploy remove acme relay r1, then stowage-deploy remove acme relay r2, then stowage-deploy remove acme mid, then stowage-deploy remove acme app, then stowage-deploy remove acme hub, then stowage-deploy add acme hub [options], then stowage-deploy add acme app [options], then stowage-deploy add acme mid [options], then stowage-deploy add acme relay r1 [options], then stowage-deploy add acme relay r2 [options], then stowage-deploy add acme tail [options]"; got != want {
		t.Errorf("hub with app and tail:\n got %s\nwant %s", got, want)
	}
}

// The paths OpenTofu's state keeps are given in a form every operator's machine reads alike:
// ssh_key_file as .env writes it (~/…, never expanded), disk_dir as ~/… when the cache lies under
// the home directory (else as it is). SSH_KEY_FILE in another form is refused at load, naming ~/.
func TestTheStatesPathsAreGivenAsEveryOperatorsMachineReadsThem(t *testing.T) {
	t.Parallel()
	home, rel := operatorDir(t)
	dotenv, err := os.ReadFile(filepath.Join(home, ".env"))
	if err != nil {
		t.Fatal(err)
	}
	for _, bad := range []string{"keys/id", filepath.Join(home, "keys", "id"), "~/../id", "~/", "~alice/id"} {
		writeFile(t, filepath.Join(home, ".env"), string(dotenv)+"SSH_KEY_FILE="+bad+"\n")
		if _, err := Load(home, filepath.Join(home, ".cache")); err == nil || !strings.HasPrefix(err.Error(), "SSH_KEY_FILE="+bad+": ") { // the hints: sshKeyFile's cases below
			t.Errorf("%s: %v", bad, err)
		}
	}
	writeFile(t, filepath.Join(home, ".env"), string(dotenv)+"SSH_KEY_FILE=~/.ssh/deploy\n")
	a := load(t, home, rel)
	a.Yes = true
	d := deployment(t, a, nil)
	s, err := a.Stack("pair")
	if err != nil {
		t.Fatal(err)
	}
	hub, err := a.Open(context.Background(), d, s, model.Ref{Unit: "hub"})
	if err != nil {
		t.Fatal(err)
	}
	for user, disks := range map[string]string{
		home:        "~/.cache/disks",                       // the cache under the home: ~/…
		t.TempDir(): filepath.Join(home, ".cache", "disks"), // elsewhere: as it is
	} {
		a.UserHome = user
		in, err := a.Inputs(hub, nil)
		if err != nil {
			t.Fatal(err)
		}
		if in["ssh_key_file"].V != "~/.ssh/deploy" || in["disk_dir"].V != disks {
			t.Errorf("home %s: ssh_key_file %v, disk_dir %v (want %s)", user, in["ssh_key_file"].V, in["disk_dir"].V, disks)
		}
		if a.SSHKey() != filepath.Join(user, ".ssh", "deploy") {
			t.Errorf("home %s: this machine's key %s", user, a.SSHKey())
		}
	}
	// A key already under the home directory is named in its ~/ form; one outside it is to move;
	// ~/.. leaves the home whatever it resolves to.
	for v, want := range map[string]string{
		"/home/al/.ssh/k": "set SSH_KEY_FILE=~/.ssh/k, the same file",
		"keys/k":          "set SSH_KEY_FILE=~/ops/keys/k, the same file",
		"/srv/k":          "move the key and its .pub under the home directory",
		"~/../al/k":       "move the key and its .pub under the home directory",
		"~/.ssh/k.pub":    "the private key the boxes admit, not its .pub: set SSH_KEY_FILE=~/.ssh/k",
		"/home/al/k.pub":  "set SSH_KEY_FILE=~/k, the same file",
	} {
		if _, err := sshKeyFile(v, "/home/al", "/home/al/ops"); err == nil || !strings.Contains(err.Error(), "SSH_KEY_FILE="+v+": "+want) {
			t.Errorf("%s: %v", v, err)
		}
	}
	// A relative operator's directory is taken from the working directory.
	wd, err := os.Getwd()
	if err != nil {
		t.Fatal(err)
	}
	if _, err := sshKeyFile("keys/k", filepath.Dir(wd), "ops"); err == nil || !strings.Contains(err.Error(), "set SSH_KEY_FILE=~/"+filepath.Base(wd)+"/ops/keys/k, the same file") {
		t.Errorf("relative operator's directory: %v", err)
	}
	// No home directory known: SSH_KEY_FILE in any form (the default too) is refused, naming HOME.
	for _, v := range []string{"", "~/.ssh/deploy", "/srv/k", "keys/k"} {
		if _, err := sshKeyFile(v, "", "/ops"); err == nil || !strings.Contains(err.Error(), "(HOME unset): set HOME") {
			t.Errorf("%q, no home: %v", v, err)
		}
		if v != "" && v[0] != '~' {
			continue
		}
		if got, err := sshKeyFile(v, "/home/al", "/ops"); err != nil || got != cmp.Or(v, "~/.ssh/id_ed25519") {
			t.Errorf("%q: %q %v", v, got, err)
		}
	}
	writeFile(t, filepath.Join(home, ".env"), string(dotenv)) // none named: the default, as written
	if a = load(t, home, rel); a.SSHKeyFile != "~/.ssh/id_ed25519" {
		t.Errorf("default %q", a.SSHKeyFile)
	}
}

// STOWAGE is a name looked up on PATH, or a path, relative ones the operator directory's.
func TestStowageIsTheOperatorDirectorys(t *testing.T) {
	t.Parallel()
	home := t.TempDir()
	for val, want := range map[string]string{"": "stowage", "stowage-0.58": "stowage-0.58", "bin/stowage": filepath.Join(home, "bin", "stowage"), "/opt/stowage": "/opt/stowage"} {
		writeFile(t, filepath.Join(home, ".env"), "STOWAGE="+val+"\nRELEASE_PUBLIC_KEY_FILES=keys/r.pub\n")
		a, err := LoadReleases(home, filepath.Join(home, ".cache"))
		if err != nil {
			t.Fatal(err)
		}
		c := a.Releases.(*stowagecli.CLI)
		if c.Bin != want || len(c.Keys) != 1 || c.Keys[0] != filepath.Join(home, "keys", "r.pub") {
			t.Errorf("%q: %+v", val, c)
		}
	}
}

// Every item of RELEASE_PUBLIC_KEY_FILES written ~/… is the home directory's, not only the first
// (the value as a whole begins with it), as docs/operations.md asks of a sealed file.
func TestEachReleaseKeyWrittenWithTildeIsTheHomes(t *testing.T) {
	home, dir := t.TempDir(), t.TempDir()
	t.Setenv("HOME", home)
	writeFile(t, filepath.Join(dir, ".env"), "RELEASE_PUBLIC_KEY_FILES=~/k/a.pub, ~/k/b.pub,keys/c.pub\n")
	a, err := LoadReleases(dir, filepath.Join(dir, ".cache"))
	if err != nil {
		t.Fatal(err)
	}
	want := []string{filepath.Join(home, "k", "a.pub"), filepath.Join(home, "k", "b.pub"), filepath.Join(dir, "keys", "c.pub")}
	if got := a.Releases.(*stowagecli.CLI).Keys; !slices.Equal(got, want) {
		t.Fatalf("got %q, want %q", got, want)
	}
	t.Setenv("HOME", "") // no home known: a ~/ key is refused, not looked for under dir
	if _, err := LoadReleases(dir, filepath.Join(dir, ".cache")); err == nil || !strings.Contains(err.Error(), "~/k/a.pub: no home directory is known for its ~/ (HOME unset)") {
		t.Fatalf("no home: %v", err)
	}
}

// templates reads pins and packages alone: an .env without the cloud's keys serves it.
func TestTemplatesNeedNoCloud(t *testing.T) {
	t.Parallel()
	home, rel := operatorDir(t)
	writeFile(t, filepath.Join(home, ".env"), "PROVIDER=truenas\n")
	a, err := LoadReleases(home, filepath.Join(home, ".cache"))
	if err != nil {
		t.Fatal(err)
	}
	a.Releases = rel
	rows, err := a.Templates(context.Background())
	if err != nil || len(rows) == 0 {
		t.Fatalf("%v %v", rows, err)
	}
	var gamma string
	for _, r := range rows {
		if r.Product == "gamma" {
			gamma = r.Options
		}
	}
	if gamma != "--input MODE=fast --input SITE=lab --labels tier=l-gold,zone=l-a --size large --tags t1" {
		t.Fatalf("a map as entries: %q", gamma)
	}
}

// tf runs OpenTofu in a working copy of its own, removed after: whatever it writes to its root
// never reaches the copy deployments share.
func TestTfRunsInAPrivateCopy(t *testing.T) {
	t.Parallel()
	home, rel := operatorDir(t)
	a := load(t, home, rel)
	d := deployment(t, a, nil)
	s, _ := a.Stack("pair")
	shared, err := a.Open(context.Background(), d, s, model.Ref{Unit: "hub"})
	if err != nil {
		t.Fatal(err)
	}
	var root string
	a.onOpen = func(o *Opened) { root = o.Root }
	if err := a.Tofu(context.Background(), "acme", []string{"hub", "fmt", "-list=false"}); err != nil {
		t.Fatal(err)
	}
	if root == shared.Root || !strings.Contains(root, ".private-") {
		t.Fatalf("ran in %s", root)
	}
	if _, err := os.Stat(root); err == nil {
		t.Fatal("its copy left behind")
	}
}

// A unit's inputs read the handoffs of every unit: one that does not open is an error, never a kit
// left out of the inputs.
func TestAUnitThatDoesNotOpenIsNoKitLeftOut(t *testing.T) {
	t.Parallel()
	home, rel := operatorDir(t)
	a := load(t, home, rel)
	d := deployment(t, a, nil)
	s, _ := a.Stack("pair")
	ctx := context.Background()
	r := a.newRun(ctx, d, s)
	defer r.close()
	if ts, err := r.targets(model.Ref{Unit: "app"}); err != nil || len(ts) != 1 || ts[0].handoff != "app-kit" {
		t.Fatalf("%+v %v", ts, err)
	}
	r = a.newRun(ctx, d, s)
	defer r.close()
	d.Units["hub"].Pin.OpenTofu = packageOf("alpha", "2026.12.9") // gone from the cache, and the release names another
	if _, err := r.targets(model.Ref{Unit: "app"}); err == nil || !strings.Contains(err.Error(), "app: the handoffs hub issues:") {
		t.Fatalf("got %v", err)
	}
	// Removing a unit forgets the handoffs recorded for it: one issued by a unit that does not open
	// is an error, never left recorded.
	d.Taken = []string{"hub:app-kit"}
	if _, err := r.targeting(model.Ref{Unit: "app"}); err == nil || !strings.Contains(err.Error(), "app: the handoffs hub issued:") {
		t.Fatalf("got %v", err)
	}
}

// The order is asked of made boxes alone: a unit never applied has none, and a carried state with
// no boxes output (a root that did not meet the contract) is warned of, not asked; neither runs
// anything on a box.
func TestTheOrderIsAskedOfMadeBoxesAlone(t *testing.T) {
	t.Parallel()
	home, rel := operatorDir(t)
	a := load(t, home, rel)
	f := fake.New()
	a.Remote = f
	d := deployment(t, a, nil)
	s, _ := a.Stack("pair")
	r := a.newRun(context.Background(), d, s)
	defer r.close()
	d.Units["app"].Applied = false
	if skipped, err := a.orderChecked(r, "acme", model.Ref{Unit: "app"}, d.Units["app"].Pin); err != nil || skipped != "" {
		t.Fatal(skipped, err)
	}
	d.Units["hub"].Applied, d.Units["hub"].Carried = false, true // its state is empty: no boxes output
	if skipped, err := a.orderChecked(r, "acme", model.Ref{Unit: "hub"}, d.Units["hub"].Pin); err != nil || !strings.Contains(skipped, "acme/hub: its state has no boxes output") {
		t.Fatal(skipped, err)
	}
	// Powered off: a carried unit is not asked (stowage-deploy cannot start it); another is refused.
	d.Units["hub"].Settings["power"] = "off"
	if skipped, err := a.orderChecked(r, "acme", model.Ref{Unit: "hub"}, d.Units["hub"].Pin); err != nil || !strings.Contains(skipped, "acme/hub: powered off") {
		t.Fatal(skipped, err)
	}
	d.Units["hub"].Carried, d.Units["hub"].Applied = false, true
	if _, err := a.orderChecked(r, "acme", model.Ref{Unit: "hub"}, d.Units["hub"].Pin); err == nil || !strings.Contains(err.Error(), "acme/hub is powered off") || !strings.Contains(err.Error(), "stowage-deploy start acme first") {
		t.Fatalf("got %v", err)
	}
	if len(f.Calls) != 0 {
		t.Fatalf("asked: %v", f.Calls)
	}
	delete(d.Units["hub"].Settings, "power") // applied, yet its state holds no boxes output: the contract broken
	if err := a.Store.Put(context.Background(), a.Layout.State("acme", "hub"), nil); err != nil {
		t.Fatal(err)
	}
	if _, err := a.orderChecked(r, "acme", model.Ref{Unit: "hub"}, d.Units["hub"].Pin); err == nil || !strings.Contains(err.Error(), "contract rule 4") {
		t.Fatalf("got %v", err)
	}
}

// sealProblems: an operator_file key of a descriptor whose file .env writes so the seal could not
// take it (absolute, or leaving the operator's directory) is named; ~/… and a path inside pass; a
// key the descriptor does not mark operator_file never counts.
func TestSealProblemsNameWhatTheSealCouldNotTake(t *testing.T) {
	t.Parallel()
	d, err := model.ParseDescriptor("d", []byte(`format: 1
product: alpha
location_var: zone
roots: { local: r }
installers: { hub: alpha-hub-installer }
env:
  CA: { var: ca, file: base64, operator_file: true }
  KEY: { var: key, file: base64, operator_file: true, optional: true }
  NOTE: { var: note, optional: true }
`))
	if err != nil {
		t.Fatal(err)
	}
	for _, c := range []struct {
		raw  map[string]string
		want []string
	}{
		{map[string]string{"CA": "~/ca.pem", "KEY": "keys/k.pem", "NOTE": "/etc/note"}, nil},
		{map[string]string{"CA": "/etc/ca.pem", "KEY": "../k.pem", "NOTE": "/etc/note"},
			[]string{"CA=/etc/ca.pem: give it relative", "KEY=../k.pem: give it relative"}},
	} {
		got := sealProblems(c.raw, d)
		if len(got) != len(c.want) {
			t.Errorf("%v: got %q, want %q", c.raw, got, c.want)
			continue
		}
		for i := range got {
			if !strings.HasPrefix(got[i], c.want[i]) {
				t.Errorf("%v: got %q, want %q", c.raw, got[i], c.want[i])
			}
		}
	}
}
