package app

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/norvexlabs/stowage-deploy/internal/env"
	"github.com/norvexlabs/stowage-deploy/internal/model"
	"github.com/norvexlabs/stowage-deploy/internal/store"
)

// A rotation of the state passphrase: with the new one as STATE_PASSPHRASE and the old as
// STATE_PASSPHRASE_OLD, every command that runs OpenTofu is refused, naming rekey; rekey --all
// writes every state of every deployment again (a state's backup left by OpenTofu, written with the
// old passphrase, deleted), takes STATE_PASSPHRASE_OLD out of .env and seals the operator's files
// again; every state then opens with the new passphrase alone, and no more with the old.
func TestARotatedStatePassphraseIsTakenByRekey(t *testing.T) {
	t.Parallel()
	fl := newFlows(t)
	ctx := context.Background()
	if err := fl.createStaged("acme", nil); err != nil {
		t.Fatal(err)
	}
	if err := fl.a.Add(ctx, "acme", "relay", "r1", CreateOpts{}); err != nil {
		t.Fatal(err)
	}
	if err := fl.a.Rekey(ctx, nil, true); err == nil || !strings.Contains(err.Error(), "STATE_PASSPHRASE_OLD is not set") {
		t.Fatalf("got %v", err)
	}
	backup := fl.a.Layout.State("acme", "base") + ".backup"
	if err := fl.a.Store.Put(ctx, backup, []byte("the state before, with the old passphrase")); err != nil {
		t.Fatal(err)
	}
	old := fl.a.Env.Get("STATE_PASSPHRASE")
	const next = "a-new-state-passphrase-4567"
	fl.a.Env["STATE_PASSPHRASE"], fl.a.Env["STATE_PASSPHRASE_OLD"] = next, old
	envFile := filepath.Join(fl.home, ".env")
	b, err := os.ReadFile(envFile)
	if err != nil {
		t.Fatal(err)
	}
	writeFile(t, envFile, strings.Replace(string(b), "STATE_PASSPHRASE="+old, "STATE_PASSPHRASE="+next+"\nSTATE_PASSPHRASE_OLD="+old, 1))
	sealed, err := fl.a.Store.Get(ctx, fl.a.Layout.OperatorFiles())
	if err != nil {
		t.Fatal(err)
	}
	for name, run := range map[string]func() error{
		"credentials": func() error { return fl.a.Credentials(ctx, []string{"acme"}, false) },
		"tf":          func() error { return fl.a.Tofu(ctx, "acme", []string{"base", "state", "list"}) },
		"check":       func() error { _, err := fl.a.Check(ctx, "acme"); return err },
	} {
		if err := run(); err == nil || !strings.Contains(err.Error(), "rekey --all") {
			t.Fatalf("%s: got %v", name, err)
		}
	}
	before, err := fl.a.Store.List(ctx, "")
	if err != nil {
		t.Fatal(err)
	}
	home := listDir(t, fl.home)
	if err := fl.createStaged("other", nil); err == nil || !strings.Contains(err.Error(), "rekey --all") {
		t.Fatalf("got %v", err)
	}
	if after := listDir(t, fl.home); strings.Join(after, " ") != strings.Join(home, " ") {
		t.Fatalf("a create refused wrote %v (was %v)", after, home)
	}
	if after, _ := fl.a.Store.List(ctx, ""); strings.Join(after, " ") != strings.Join(before, " ") {
		t.Fatalf("a create refused wrote %v (was %v)", after, before)
	}
	if err := fl.a.Rekey(ctx, []string{"acme"}, true); err == nil || !strings.Contains(err.Error(), "not both") {
		t.Fatalf("got %v", err)
	}
	// A deployment recorded while the run goes (another operator's create) is rekeyed too; one
	// removed since it was listed (another operator's remove) is skipped.
	gone := fl.dep("acme")
	gone.Slug = "zz-gone"
	gb, _ := gone.Marshal()
	if err := fl.a.Store.Put(ctx, fl.a.Layout.Deployment("zz-gone"), gb); err != nil {
		t.Fatal(err)
	}
	opened, late := fl.a.onOpen, false
	fl.a.onOpen = func(o *Opened) {
		opened(o)
		if o.Deployment.Slug == "late" {
			late = true
		}
		if o.Deployment.Slug == "zz-gone" {
			t.Error("a deployment removed since it was listed opened")
		}
		if o.Deployment.Slug == "acme" {
			_ = fl.a.Store.Delete(ctx, fl.a.Layout.Deployment("zz-gone"))
		}
		if o.Deployment.Slug == "acme" && !late {
			d := fl.dep("acme")
			d.Slug = "late"
			b, _ := d.Marshal()
			if _, err := fl.a.Store.Get(ctx, fl.a.Layout.Deployment("late")); errors.Is(err, store.ErrNotFound) {
				for _, ref := range d.Refs() { // its states, as a create writes them: with the old passphrase
					st, err := fl.a.Store.Get(ctx, fl.a.Layout.State("acme", ref.String()))
					if err == nil {
						err = fl.a.Store.Put(ctx, fl.a.Layout.State("late", ref.String()), st)
					}
					if err != nil {
						t.Error(err)
					}
				}
				if err := fl.a.Store.Put(ctx, fl.a.Layout.Deployment("late"), b); err != nil {
					t.Error(err)
				}
			}
		}
	}
	if err := fl.a.Rekey(ctx, nil, true); err != nil {
		t.Fatal(err)
	}
	fl.a.onOpen = opened
	if !late {
		t.Fatal("a deployment recorded during the run was not rekeyed")
	}
	if _, err := fl.a.Store.Get(ctx, backup); !errors.Is(err, store.ErrNotFound) {
		t.Fatalf("the old backup is left: %v", err)
	}
	if now, err := fl.a.Store.Get(ctx, fl.a.Layout.OperatorFiles()); err != nil || string(now) == string(sealed) {
		t.Fatalf("the operator's files not sealed again: %v", err)
	}
	if b, err := os.ReadFile(envFile); err != nil || strings.Contains(string(b), "STATE_PASSPHRASE_OLD") || !strings.Contains(string(b), "STATE_PASSPHRASE="+next) {
		t.Fatalf("the rotation not ended in .env: %v", err)
	}
	// The sealed .env, as a bootstrap gives it back, holds the new passphrase, and not the old.
	again := t.TempDir()
	if err := Bootstrap(ctx, again, t.TempDir(), env.Values{"STATE_STORE": "local", "STATE_DIR": fl.a.Env.Get("STATE_DIR"),
		"AGE_IDENTITY_FILE": fl.a.Env.Get("AGE_IDENTITY_FILE")}); err != nil {
		t.Fatal(err)
	}
	if b, err := os.ReadFile(filepath.Join(again, ".env")); err != nil || strings.Contains(string(b), old) || !strings.Contains(string(b), "STATE_PASSPHRASE="+next) {
		t.Fatalf("the sealed .env: %v", err)
	}
	if err := fl.a.Rekey(ctx, []string{"acme"}, false); err == nil || !strings.Contains(err.Error(), "STATE_PASSPHRASE_OLD is not set") {
		t.Fatalf("got %v", err)
	}
	for _, ref := range fl.dep("acme").Refs() {
		if out := fl.outputs("acme", ref); out["boxes"] == nil {
			t.Fatalf("%s: %v", ref, out)
		}
	}
	if n, _ := fl.outputs("acme", model.Ref{Unit: "relay", Name: "r1"})["boxes"].(map[string]any)["hub"].(map[string]any)["names"].([]any); len(n) == 0 || n[0] != "r1.acme.example" {
		t.Fatalf("names %v", n)
	}
	fl.a.Env["STATE_PASSPHRASE"] = old
	if _, err := fl.a.Check(ctx, "acme"); err == nil {
		t.Fatal("a state opens with the old passphrase")
	}
}

// .env's STATE_PASSPHRASE_OLD equal to STATE_PASSPHRASE is refused at load: the rotation would
// write nothing again.
func TestAnOldStatePassphraseThatIsTheNewOneIsRefused(t *testing.T) {
	t.Parallel()
	home, _ := operatorDir(t)
	b, err := os.ReadFile(filepath.Join(home, ".env"))
	if err != nil {
		t.Fatal(err)
	}
	writeFile(t, filepath.Join(home, ".env"), string(b)+"STATE_PASSPHRASE_OLD=correct-horse-battery-staple-0123\n")
	if _, err := Load(home, ""); err == nil || !strings.Contains(err.Error(), "STATE_PASSPHRASE_OLD is STATE_PASSPHRASE") {
		t.Fatalf("got %v", err)
	}
}

// listDir is the files under dir, its cache aside.
func listDir(t *testing.T, dir string) []string {
	t.Helper()
	var out []string
	_ = filepath.WalkDir(dir, func(p string, d os.DirEntry, err error) error {
		if err == nil && !d.IsDir() && !strings.Contains(p, "/.cache/") {
			out = append(out, p)
		}
		return nil
	})
	return out
}

// A store listing no deployment (a STATE_PREFIX mistyped looks the same) ends no rotation: refused,
// naming what was read, STATE_PASSPHRASE_OLD kept.
func TestARekeyWithNoDeploymentKeepsTheOldPassphrase(t *testing.T) {
	t.Parallel()
	home, rel := operatorDir(t)
	envFile := filepath.Join(home, ".env")
	b, err := os.ReadFile(envFile)
	if err != nil {
		t.Fatal(err)
	}
	writeFile(t, envFile, strings.Replace(string(b), "STATE_PASSPHRASE=correct-horse-battery-staple-0123", "STATE_PASSPHRASE=a-new-state-passphrase-4567\nSTATE_PASSPHRASE_OLD=correct-horse-battery-staple-0123", 1))
	a := load(t, home, rel)
	err = a.Rekey(context.Background(), nil, true)
	if err == nil || !strings.Contains(err.Error(), a.Store.Describe()+" under STATE_PREFIX "+a.Layout.Prefix) {
		t.Fatalf("%v", err)
	}
	if b, _ := os.ReadFile(envFile); !strings.Contains(string(b), "STATE_PASSPHRASE_OLD=correct-horse-battery-staple-0123\n") {
		t.Fatalf("the old passphrase not kept:\n%s", b)
	}
}

// .env not edited, rekey --all names the way on (by hand, then a seal) and seals nothing: the
// sealed .env would hold the old passphrase. Not parallel: it sets envWithout.
func TestARekeyThatCannotEditTheEnvSealsNothing(t *testing.T) {
	fl := newFlows(t)
	ctx := context.Background()
	if err := fl.createStaged("acme", nil); err != nil {
		t.Fatal(err)
	}
	sealed, err := fl.a.Store.Get(ctx, fl.a.Layout.OperatorFiles())
	if err != nil {
		t.Fatal(err)
	}
	defer func(w func(string, string) error) { envWithout = w }(envWithout)
	envWithout = func(string, string) error { return errors.New("read-only file system") }
	fl.a.Env["STATE_PASSPHRASE"], fl.a.Env["STATE_PASSPHRASE_OLD"] = "a-new-state-passphrase-4567", fl.a.Env.Get("STATE_PASSPHRASE")
	err = fl.a.Rekey(ctx, nil, true)
	if err == nil || !strings.Contains(err.Error(), "take it out by hand, then seal the operator's files again") || !strings.Contains(err.Error(), "read-only file system") {
		t.Fatalf("got %v", err)
	}
	if fl.a.Env.Get("STATE_PASSPHRASE_OLD") == "" {
		t.Fatal("STATE_PASSPHRASE_OLD forgotten")
	}
	if now, _ := fl.a.Store.Get(ctx, fl.a.Layout.OperatorFiles()); string(now) != string(sealed) {
		t.Fatal("sealed with STATE_PASSPHRASE_OLD in .env")
	}
}

// rekey needs the store's keys alone: deployments on two clouds, neither the one PROVIDER names and
// no cloud's key in .env, are rekeyed by one run, which ends the rotation. What plans is refused by
// such an .env, as before.
func TestRekeyRunsOverDeploymentsOfSeveralClouds(t *testing.T) {
	t.Parallel()
	fl := newFlows(t)
	ctx := context.Background()
	desc := filepath.Join(fl.rel.products, "gamma", model.DescriptorFile)
	writeFile(t, desc, strings.Replace(mustRead(t, desc), "roots:\n", "roots:\n  vsphere: local\n", 1))
	for _, slug := range []string{"acme", "other"} {
		if err := fl.createStaged(slug, nil); err != nil {
			t.Fatal(err)
		}
	}
	on := func(cloud string) {
		d := fl.dep("other")
		for _, ref := range d.Refs() {
			inst, _ := d.Get(ref)
			inst.Cloud = cloud
		}
		if err := fl.a.PutDeployment(ctx, d); err != nil {
			t.Fatal(err)
		}
	}
	was := fl.dep("other").Clouds()[0]
	on("vsphere")
	envFile, old := filepath.Join(fl.home, ".env"), fl.a.Env.Get("STATE_PASSPHRASE")
	const next = "a-new-state-passphrase-4567"
	kept := mustRead(t, envFile)
	rotating := strings.Replace(kept, "STATE_PASSPHRASE="+old, "STATE_PASSPHRASE="+next+"\nSTATE_PASSPHRASE_OLD="+old, 1)
	writeFile(t, envFile, strings.Replace(rotating, "PROVIDER="+was, "PROVIDER=scaleway", 1))
	b, err := Load(fl.home, fl.a.Cache)
	if err != nil {
		t.Fatal(err)
	}
	if err := b.Reconfigure(ctx, "other", nil); err == nil || !strings.Contains(err.Error(), "other/base: .env lacks VSPHERE_") || !strings.Contains(err.Error(), "(cloud vsphere)") {
		t.Fatalf("applied with no cloud's key: %v", err)
	}
	a, err := LoadStore(fl.home, fl.a.Cache)
	if err != nil {
		t.Fatal(err)
	}
	a.Releases, a.UserHome = fl.rel, fl.user
	if err := a.Rekey(ctx, nil, true); err != nil {
		t.Fatal(err)
	}
	if s := mustRead(t, envFile); strings.Contains(s, "STATE_PASSPHRASE_OLD") {
		t.Errorf("the rotation not ended:\n%s", s)
	}
	on(was)
	fl.a.Env["STATE_PASSPHRASE"] = next
	for _, slug := range []string{"acme", "other"} {
		if out := fl.outputs(slug, model.Ref{Unit: "base"}); out["boxes"] == nil {
			t.Errorf("%s: %v", slug, out)
		}
	}
}
