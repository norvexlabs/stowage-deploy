package app

import (
	"context"
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/sha256"
	"crypto/x509"
	"encoding/hex"
	"encoding/pem"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/norvexlabs/stowage-deploy/internal/model"
	"github.com/norvexlabs/stowage-deploy/internal/provider/fartest"
	"github.com/norvexlabs/stowage-deploy/internal/rootmod"
	"github.com/norvexlabs/stowage-deploy/internal/stowagecli"
	"github.com/norvexlabs/stowage-deploy/internal/ui"
)

// releaseKey is a new release key's PEM and its signed_by.
func releaseKey(t *testing.T) (string, string) {
	t.Helper()
	k, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	der, err := x509.MarshalPKIXPublicKey(&k.PublicKey)
	if err != nil {
		t.Fatal(err)
	}
	sum := sha256.Sum256(der)
	return string(pem.EncodeToMemory(&pem.Block{Type: "PUBLIC KEY", Bytes: der})), "sha256:" + hex.EncodeToString(sum[:])
}

// Every release the deployed units are at, each box's installer included, is asked of stowage; one it
// refuses is named with its units and the key's way back, a failure that is no refusal without, and a
// record that cannot be read hides no other.
func TestDoctorChecksTheReleasesDeployed(t *testing.T) {
	t.Parallel()
	home, rel := operatorDir(t)
	a := load(t, home, rel)
	ctx := context.Background()
	deployment(t, a, nil) // hub at alpha, app at beta
	detail, err := a.deployedReleases(ctx)
	if err != nil || !strings.Contains(detail, "the 2 release(s)") {
		t.Errorf("all signed: %q, %v, %q", detail, err, rel.resolved)
	}
	for _, want := range []string{"alpha-installer", "alpha-hub-installer", "beta-installer", "beta-app-installer"} {
		if !strings.Contains(strings.Join(rel.resolved, "\n"), "/"+want+" ") {
			t.Errorf("%s not asked: %q", want, rel.resolved)
		}
	}
	// One with a unit on another cloud: each unit is judged by its own cloud's roots, with no
	// cloud's key; one release on two clouds is counted once.
	other, err := a.Record(ctx, "acme")
	if err != nil {
		t.Fatal(err)
	}
	other.Slug = "both"
	app, _ := other.Get(model.Ref{Unit: "app"})
	app.Cloud = fartest.Name
	if err := a.PutDeployment(ctx, other); err != nil {
		t.Fatal(err)
	}
	if detail, err := a.deployedReleases(ctx); err != nil || detail != "the 2 release(s) deployed units are at are signed by a release key" {
		t.Errorf("one on two clouds: %q, %v", detail, err)
	}
	app.Pin.Version = "2026.12.4"
	if err := a.PutDeployment(ctx, other); err != nil {
		t.Fatal(err)
	}
	if _, err := a.deployedReleases(ctx); err == nil || !strings.Contains(err.Error(), "both/app, at ") || strings.Contains(err.Error(), "both/hub") {
		t.Errorf("a release not there, of the unit on the other cloud: %v", err)
	}
	if err := a.Store.Delete(ctx, a.Layout.Deployment("both")); err != nil {
		t.Fatal(err)
	}
	rel.refuse = "signed by no key given"
	if err := a.Store.Put(ctx, a.Layout.Deployment("older"), []byte(`{"format": 1}`)); err != nil {
		t.Fatal(err)
	}
	_, err = a.deployedReleases(ctx)
	for _, want := range []string{"acme/hub, at " + fromOf("alpha"), "acme/app, at " + fromOf("beta"), "put it back until every unit is upgraded", rel.refuse, "format 1, recorded when"} {
		if err == nil || !strings.Contains(err.Error(), want) {
			t.Errorf("no %q in %v", want, err)
		}
	}
	rel.refuse, rel.down = "", errors.New("the registry does not answer")
	if _, err := a.deployedReleases(ctx); err == nil || !errors.Is(err, rel.down) || strings.Contains(err.Error(), "put it back") {
		t.Errorf("a registry down: %v", err)
	}
}

// An installer of another repository is judged at the revision pinned, not at the latest signed; one no
// signed release names fails.
func TestAnInstallerIsJudgedAtItsPinnedRevision(t *testing.T) {
	t.Parallel()
	home, rel := operatorDir(t)
	a := load(t, home, rel)
	revs := []string{"", "sha256:" + strings.Repeat("1", 64), "sha256:" + strings.Repeat("2", 64), "sha256:" + strings.Repeat("3", 64)}
	refused := &stowagecli.Refused{Msg: "signed by no key given"}
	for name, c := range map[string]struct {
		pinned string
		latest int // the one answered with no revision asked
		signed []int
		ok     bool
	}{
		"the latest":                  {revs[3], 3, []int{1, 2, 3}, true},
		"an earlier one, signed":      {revs[1], 3, []int{1, 3}, true},
		"an earlier one, its key out": {revs[1], 3, []int{2, 3}, false},
		"a later one, yanked":         {revs[3], 2, []int{2, 3}, true},
		"a later one, its key out":    {revs[3], 2, []int{1, 2}, false},
		"one no release names":        {"sha256:" + strings.Repeat("9", 64), 3, []int{1, 2, 3}, false},
	} {
		rel.judge = func(w stowagecli.Want) (string, int, error) {
			rev := w.Revision
			if rev == 0 {
				rev = c.latest
			}
			if !slices.Contains(c.signed, rev) {
				return "", 0, refused
			}
			return revs[rev], rev, nil
		}
		repo := registryPrefix + "/alpha-hub-installer"
		err := a.checkInstaller(context.Background(), &model.Pin{From: fromOf("alpha"), Version: "2026.12.3", Channel: "stable", Revision: 1}, repo+"@"+c.pinned, false)
		if (err == nil) != c.ok {
			t.Errorf("%s: %v", name, err)
		}
	}
}

// A product whose roots take no identity is checked with the public keys alone: one only a workflow's
// identity verifies fails doctor, as its run would, and so does a list of identities alone; a product
// that takes them, or whose roots declare no keys, is checked with all.
func TestDoctorChecksWithTheKeysTheRootsAreGiven(t *testing.T) {
	t.Parallel()
	home, rel := operatorDir(t)
	a := load(t, home, rel)
	ctx := context.Background()
	pub, _ := releaseKey(t)
	writeFile(t, filepath.Join(home, "keys", "other.pub"), pub)
	writeFile(t, filepath.Join(home, "keys", "w.json"), `{"kind":"github-workflow"}`)
	a.Env["RELEASE_PUBLIC_KEY_FILES"] = "keys/w.json,keys/other.pub"
	rel.judge = func(w stowagecli.Want) (string, int, error) {
		if w.PublicOnly {
			return "", 0, &stowagecli.Refused{Msg: "signed by no public key given"}
		}
		return "", 0, nil
	}
	if _, err := a.doctorPin(ctx, "alpha"); err != nil {
		t.Errorf("roots that declare no keys: %v", err)
	}
	// The package is in the cache now: a release naming another is what another machine would meet.
	moved := fromOf("alpha") + ":2026.12.3"
	rel.packages = map[string]string{moved: strings.Split(packageOf("alpha", "2026.12.3"), "@")[0] + "@sha256:" + strings.Repeat("9", 64)}
	if _, err := a.doctorPin(ctx, "alpha"); err == nil || !strings.Contains(err.Error(), "now names the package") {
		t.Errorf("a release naming another package: %v", err)
	}
	delete(rel.packages, moved)
	package1 := func(descriptor string) {
		t.Helper()
		if err := os.RemoveAll(filepath.Join(a.Cache, "roots")); err != nil {
			t.Fatal(err)
		}
		dir := filepath.Join(rel.products, "alpha")
		writeFile(t, filepath.Join(dir, "local", "keys.tf"), `variable "release_public_key_files" { type = list(string) }`+"\n")
		f := filepath.Join(dir, model.DescriptorFile)
		b, err := os.ReadFile(f)
		if err != nil {
			t.Fatal(err)
		}
		writeFile(t, f, string(b)+descriptor)
	}
	package1("")
	if _, err := a.doctorPin(ctx, "alpha"); err == nil || !strings.Contains(err.Error(), "box hub: signed by no public key given") {
		t.Errorf("another product's public key alone left: %v", err)
	}
	a.Env["RELEASE_PUBLIC_KEY_FILES"] = "keys/w.json"
	if _, err := a.doctorPin(ctx, "alpha"); err == nil || !strings.Contains(err.Error(), "workflow_identities: true") {
		t.Errorf("identities alone: %v", err)
	}
	d := deployment(t, a, nil) // its hub: refused before anything of it is asked or made
	s, err := a.Stack("pair")
	if err != nil {
		t.Fatal(err)
	}
	a.Env["PUBLIC_ADDRESS"] = "none"
	run := a.newRun(ctx, d, s)
	defer run.close()
	if _, err := a.prepare(run, []model.Ref{{Unit: "hub"}}, nil, CreateOpts{}, nil); err == nil || !strings.Contains(err.Error(), "workflow_identities: true") {
		t.Errorf("a create's units, asked before the first is made: %v", err)
	}
	package1("\nworkflow_identities: true\n")
	if _, err := a.doctorPin(ctx, "alpha"); err != nil {
		t.Errorf("roots that take identities: %v", err)
	}
}

// A unit at a release a workflow signed, its roots given no identity, is warned of once. warnf is this
// package's: not parallel.
func TestAWorkflowsIdentityNotGivenIsSaid(t *testing.T) {
	home, rel := operatorDir(t)
	a := load(t, home, rel)
	d := deployment(t, a, nil)
	s, err := a.Stack("pair")
	if err != nil {
		t.Fatal(err)
	}
	hub, err := a.Open(context.Background(), d, s, model.Ref{Unit: "hub"})
	if err != nil {
		t.Fatal(err)
	}
	var said []string
	warnf = func(f string, a ...any) { said = append(said, fmt.Sprintf(f, a...)) }
	t.Cleanup(func() { warnf = ui.Warn })
	hub.Module.Variables[keysVariable] = &rootmod.Variable{Name: keysVariable}
	for _, signer := range []string{signedBy, "https://github.com/acme/notes/.github/workflows/release.yml@refs/tags/v{v}", "https://github.com/acme/notes/.github/workflows/release.yml@refs/tags/v{v}"} {
		hub.Instance.Pin.SignedBy = signer
		if _, err := a.Inputs(hub, nil); err != nil {
			t.Fatal(err)
		}
	}
	if len(said) != 1 || !strings.Contains(said[0], "no workflow_identities: true") {
		t.Errorf("said %q", said)
	}
}

// An upgrade to a release whose root takes the keys, the list holding none it can be given, is refused
// before any box is asked or backed up.
func TestAnUpgradeWithNoKeyForItsRootIsRefusedFirst(t *testing.T) {
	t.Parallel()
	fl := newFlows(t)
	ctx := context.Background()
	if err := fl.createStaged("acme", nil); err != nil {
		t.Fatal(err)
	}
	writeFile(t, filepath.Join(fl.rel.products, "gamma", "local", "keys.tf"), "variable \"release_public_key_files\" {\n  type = list(string)\n}\n")
	fl.rel.publish("gamma", "2026.12.4")
	if err := fl.a.Pin(ctx, "gamma", "2026.12.4", PinOpts{}); err != nil {
		t.Fatal(err)
	}
	writeFile(t, filepath.Join(fl.a.Home, "keys", "w.json"), `{"kind":"github-workflow"}`)
	fl.a.Env["RELEASE_PUBLIC_KEY_FILES"] = "keys/w.json"
	before := len(fl.f.Commands("192.0.2.10"))
	err := fl.a.Upgrade(ctx, []string{"acme"}, UpgradeOpts{})
	if err == nil || !strings.Contains(err.Error(), "workflow_identities: true") {
		t.Fatalf("got %v", err)
	}
	if asked := fl.f.Commands("192.0.2.10")[before:]; len(asked) > 0 {
		t.Errorf("asked before the refusal: %q", asked)
	}
}
