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
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"testing"

	"filippo.io/age"

	"github.com/norvexlabs/stowage-deploy/internal/operator"
	"github.com/norvexlabs/stowage-deploy/internal/store"
	"github.com/norvexlabs/stowage-deploy/internal/testutil"
)

// doctor passes each check on a complete directory, and names each failure with its fix: a stowage
// without release-discovery, a pin signed by a key not held, a product key missing, this machine
// outside SSH_SOURCES, an identity opening nothing.
func TestDoctor(t *testing.T) {
	fl := newFlows(t)
	ctx := context.Background()
	priv, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	der, _ := x509.MarshalPKIXPublicKey(&priv.PublicKey)
	sum := sha256.Sum256(der)
	fp := "sha256:" + hex.EncodeToString(sum[:])
	fl.rel.signer = fp
	writeFile(t, filepath.Join(fl.home, "keys", "release.pub"), string(pem.EncodeToMemory(&pem.Block{Type: "PUBLIC KEY", Bytes: der})))
	for _, p := range []string{"alpha", "beta", "gamma"} {
		f := filepath.Join(fl.home, "pins", p+".env")
		b, _ := os.ReadFile(f)
		writeFile(t, f, strings.Replace(string(b), "SIGNED_BY="+signedBy, "SIGNED_BY="+fp, 1))
	}
	bin := filepath.Join(t.TempDir(), "stowage")
	if err := testutil.WriteExecutable(bin, []byte("#!/bin/sh\nprintf '%s' \"$FAKE_CAPS\"\n")); err != nil {
		t.Fatal(err)
	}
	t.Setenv("FAKE_CAPS", `{"format":1,"stowage_version":"0.62.0","capabilities":["release-discovery"]}`)
	b, _ := os.ReadFile(filepath.Join(fl.home, ".env"))
	base := string(b) + "STOWAGE=" + bin + "\nRELEASE_PUBLIC_KEY_FILES=keys/release.pub\n"
	writeFile(t, filepath.Join(fl.home, ".env"), base)
	load := func(string, string) (*App, error) {
		a := load(t, fl.home, fl.rel)
		a.UserHome, a.Here = fl.user, fl.a.Here
		return a, nil
	}
	pins, releases := true, true
	run := func() map[string]Check {
		out := map[string]Check{}
		for _, c := range Doctor(ctx, fl.home, fl.a.Cache, load, DoctorOpts{Releases: releases, Pins: pins, Clouds: true}) {
			out[c.Name] = c
		}
		return out
	}
	got := run()
	for name, c := range got {
		if c.Err != nil {
			t.Errorf("%s: %v", name, c.Err)
		}
	}
	for _, name := range []string{"stowage", "opentofu", ".env", "release keys", "release alpha", "release beta", "release gamma", "deployed releases", "store", "SSH_SOURCES", "age"} {
		if _, ok := got[name]; !ok {
			t.Errorf("no %s check: %v", name, got)
		}
	}
	if got["release keys"].Detail != fp {
		t.Errorf("fingerprint %q, want %q", got["release keys"].Detail, fp)
	}
	// create's doctor leaves the pins out: it checks the products it opens.
	pins = false
	if got := run(); got["release alpha"].Name != "" || got["store"].Err != nil {
		t.Errorf("without pins: %v", got)
	}
	pins = true
	// A release stowage now reports signed by another trusted key (a rotation) still passes.
	fl.rel.signer = "sha256:" + strings.Repeat("c", 64)
	if c := run()["release alpha"]; c.Err != nil {
		t.Errorf("another trusted signer: %+v", c)
	}
	fl.rel.signer = fp
	// A release needing a feature this stowage lacks: its refusal, the Stowage to read it with
	// included, is the pin's check's failure.
	fl.rel.refuse = needsRefusal
	if c := run()["release alpha"]; c.Err == nil || !strings.Contains(c.Err.Error(), needsFix) {
		t.Errorf("a release this stowage cannot read: %+v", c)
	}
	fl.rel.refuse = ""
	// A development run takes no release: neither stowage nor the release keys are checked.
	releases = false
	if got := run(); got["stowage"].Name != "" || got["release keys"].Name != "" || got["store"].Err != nil {
		t.Errorf("without releases: %v", got)
	}
	releases = true
	// A key file that cannot be read fails its own check, not the pins' signers; a leading block
	// that is no key is passed over.
	writeFile(t, filepath.Join(fl.home, "keys", "bad.pub"), "not a key")
	writeFile(t, filepath.Join(fl.home, "keys", "lead.pub"), "-----BEGIN CERTIFICATE-----\nAAAA\n-----END CERTIFICATE-----\n"+mustRead(t, filepath.Join(fl.home, "keys", "release.pub")))
	writeFile(t, filepath.Join(fl.home, ".env"), strings.Replace(base, "RELEASE_PUBLIC_KEY_FILES=keys/release.pub", "RELEASE_PUBLIC_KEY_FILES=keys/lead.pub", 1))
	if c := run()["release keys"]; c.Err == nil || !strings.Contains(c.Err.Error(), "its first PEM block is CERTIFICATE") {
		t.Errorf("a key after another block, which Stowage refuses: %+v", c)
	}
	priv2, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	der2, _ := x509.MarshalPKIXPublicKey(&priv2.PublicKey)
	writeFile(t, filepath.Join(fl.home, "keys", "other.pub"), string(pem.EncodeToMemory(&pem.Block{Type: "PUBLIC KEY", Bytes: der2})))
	// other.pub read, bad.pub failing, release.pub (the pins' signer) after it: a partial list.
	writeFile(t, filepath.Join(fl.home, ".env"), strings.Replace(base, "RELEASE_PUBLIC_KEY_FILES=keys/release.pub", "RELEASE_PUBLIC_KEY_FILES=keys/other.pub,keys/bad.pub,keys/release.pub", 1))
	got = run()
	if c := got["release keys"]; c.Err == nil || !strings.Contains(c.Err.Error(), "bad.pub: no PEM block") {
		t.Errorf("bad key: %+v", c)
	}
	if c := got["release alpha"]; c.Err != nil {
		t.Errorf("a pin judged against a partial list: %v", c.Err)
	}
	// A workflow's identity beside the key: named as a pin's SIGNED_BY names it, which a pin it signed
	// is judged by; an identity cut short fails the keys' check.
	const san = "https://github.com/acme/notes/.github/workflows/release.yml@refs/tags/v{v}"
	workflow := `{"kind":"github-workflow","issuer":"https://token.actions.githubusercontent.com","repository":"acme/notes","repository_id":12,"owner_id":3,"workflow":"release.yml","tag":"v{v}"}`
	writeFile(t, filepath.Join(fl.home, "keys", "workflow.json"), workflow)
	writeFile(t, filepath.Join(fl.home, ".env"), strings.Replace(base, "keys/release.pub", "keys/release.pub,keys/workflow.json", 1))
	t.Setenv("FAKE_CAPS", `{"format":2,"capabilities":["keyless-identity","release-discovery"]}`)
	alpha := filepath.Join(fl.home, "pins", "alpha.env")
	pinned := mustRead(t, alpha)
	writeFile(t, alpha, strings.Replace(pinned, "SIGNED_BY="+fp, "SIGNED_BY="+san, 1))
	got = run()
	if c := got["release keys"]; c.Err != nil || !strings.Contains(c.Detail, san) {
		t.Errorf("identity: %+v", c)
	}
	if c := got["release alpha"]; c.Err != nil {
		t.Errorf("a pin the workflow signed: %v", c.Err)
	}
	writeFile(t, filepath.Join(fl.home, ".env"), base)
	if c := run()["release alpha"]; c.Err != nil {
		t.Errorf("a pin whose release another key listed signs too: %+v", c)
	}
	writeFile(t, alpha, pinned)
	writeFile(t, filepath.Join(fl.home, "keys", "workflow.json"), `{"kind":"github-workflow"}`)
	writeFile(t, filepath.Join(fl.home, ".env"), strings.Replace(base, "keys/release.pub", "keys/release.pub,keys/workflow.json", 1))
	if c := run()["release keys"]; c.Err == nil || !strings.Contains(c.Err.Error(), "workflow.json: not a release workflow's identity") {
		t.Errorf("an incomplete identity: %+v", c)
	}
	t.Setenv("FAKE_CAPS", `{"format":1,"stowage_version":"0.62.0","capabilities":["release-discovery"]}`)
	writeFile(t, filepath.Join(fl.home, ".env"), base)
	// AGE_RECIPIENTS unset: nothing is sealed, said, not failed.
	writeFile(t, filepath.Join(fl.home, ".env"), strings.Replace(base, "AGE_RECIPIENTS=", "#AGE_RECIPIENTS=", 1))
	if c := run()["age"]; c.Err != nil || !strings.Contains(c.Detail, "nothing is sealed") {
		t.Errorf("age unset: %+v", c)
	}
	writeFile(t, filepath.Join(fl.home, ".env"), base)
	// A post-quantum AGE_RECIPIENTS has no warning; a classic one alone is warned of.
	if c := run()["age"]; c.Warn != "" {
		t.Errorf("a post-quantum key warned of: %+v", c)
	}
	classic, err := age.GenerateX25519Identity()
	if err != nil {
		t.Fatal(err)
	}
	writeFile(t, filepath.Join(fl.home, ".env"), regexp.MustCompile(`(?m)^AGE_RECIPIENTS=.*$`).ReplaceAllString(base, "AGE_RECIPIENTS="+classic.Recipient().String()))
	if c := run()["age"]; !strings.Contains(c.Warn, "AGE_RECIPIENTS holds classic age keys alone") {
		t.Errorf("a classic key alone not warned of: %+v", c)
	}
	// create's doctor leaves it to the seal after it, which warns once.
	for _, c := range Doctor(ctx, fl.home, fl.a.Cache, load, DoctorOpts{Releases: true, SealsAfter: true}) {
		if c.Name == "age" && c.Warn != "" {
			t.Errorf("create's doctor warned of classic keys: %+v", c)
		}
	}
	writeFile(t, filepath.Join(fl.home, ".env"), base)
	t.Setenv("FAKE_CAPS", `{"format":1,"capabilities":[]}`)
	id, err := age.GenerateHybridIdentity() // another operator's: opens nothing sealed for this one
	if err != nil {
		t.Fatal(err)
	}
	other := filepath.Join(t.TempDir(), "other.txt")
	writeFile(t, other, id.String()+"\n")
	writeFile(t, filepath.Join(fl.home, ".env"), strings.Replace(base, "SSH_SOURCES=192.0.2.0/24", "SSH_SOURCES=198.51.100.0/24", 1)+"AGE_IDENTITY_FILE="+other+"\n")
	writeFile(t, filepath.Join(fl.home, ".env"), strings.Replace(mustRead(t, filepath.Join(fl.home, ".env")), "ALPHA_TOKEN=tok-app-test-1\n", "", 1))
	got = run()
	for name, want := range map[string]string{
		"stowage":       "names no release-discovery capability",
		"release alpha": ".env lacks ALPHA_TOKEN (product alpha)",
		"SSH_SOURCES":   "which SSH_SOURCES (198.51.100.0/24) does not admit",
		"age":           "AGE_IDENTITY_FILE opens nothing sealed for AGE_RECIPIENTS",
	} {
		if c := got[name]; c.Err == nil || !strings.Contains(c.Err.Error(), want) {
			t.Errorf("%s: %v, want %q", name, c.Err, want)
		}
	}
	if c := got["release gamma"]; c.Err != nil {
		t.Errorf("release gamma: %v", c.Err)
	}
	os.Remove(filepath.Join(fl.home, ".env"))
	if got := run(); got[".env"].Err == nil || !strings.Contains(got[".env"].Err.Error(), "`stowage-deploy init` writes one") {
		t.Errorf("no .env: %v", got)
	}
}

// recPurge is a store recording each key purged.
type recPurge struct {
	store.Store
	purged []string
}

func (r *recPurge) Purge(ctx context.Context, key string) error {
	r.purged = append(r.purged, key)
	return r.Store.Purge(ctx, key)
}

// noCond is a store whose PutNew never refuses a key taken: one without conditional writes.
type noCond struct{ *recPurge }

func (n noCond) PutNew(ctx context.Context, key string, data []byte) error {
	return n.Store.Put(ctx, key, data)
}

// A store that does not honour conditional writes fails the probe; the probe, under the reserved
// operator/, is purged either way.
func TestConditionalWriteProbe(t *testing.T) {
	fl := newFlows(t)
	ctx := context.Background()
	bad, good := &recPurge{Store: fl.a.Store}, &recPurge{Store: fl.a.Store}
	if err := conditionalWrite(ctx, noCond{bad}, "p"); err == nil || !strings.Contains(err.Error(), "does not honour conditional writes") {
		t.Errorf("no conditional writes: %v", err)
	}
	if err := conditionalWrite(ctx, good, "p"); err != nil {
		t.Errorf("conditional writes: %v", err)
	}
	if len(bad.purged) != 1 || len(good.purged) != 1 {
		t.Fatalf("purged %v %v", bad.purged, good.purged)
	}
	if err := conditionalWrite(ctx, failSecond{fl.a.Store, new(bool)}, "p"); err == nil || !strings.Contains(err.Error(), "a second write to") || strings.Contains(err.Error(), "conditional") {
		t.Errorf("a second write failing: %v", err)
	}
	if err := conditionalWrite(ctx, failPurge{fl.a.Store}, "p"); err == nil || !strings.Contains(err.Error(), "could not be removed") {
		t.Errorf("purge failed: %v", err)
	}
	for _, k := range append(bad.purged, good.purged...) {
		if !strings.HasPrefix(k, "p/operator/doctor-") {
			t.Errorf("probe at %s", k)
		}
		if _, err := fl.a.Store.Get(ctx, k); err == nil {
			t.Errorf("%s left", k)
		}
	}
}

// failPurge is a store whose Purge fails: a key without the right to delete object versions.
type failPurge struct{ store.Store }

func (failPurge) Purge(context.Context, string) error { return errors.New("AccessDenied") }

// failSecond is a store whose second PutNew fails as a store down would.
type failSecond struct {
	store.Store
	once *bool
}

func (f failSecond) PutNew(ctx context.Context, key string, data []byte) error {
	if *f.once {
		return errors.New("503 Service Unavailable")
	}
	*f.once = true
	return f.Store.PutNew(ctx, key, data)
}

// failGet is a store whose Get of one key fails as a store down would.
type failGet struct {
	store.Store
	key string
}

func (f failGet) Get(ctx context.Context, key string) ([]byte, error) {
	if key == f.key {
		return nil, errors.New("503 Service Unavailable")
	}
	return f.Store.Get(ctx, key)
}

// doctor's recipients check compares AGE_RECIPIENTS with the keys the store records, as every seal
// does: a match passes; a key added, one missing or both fail with the refusal's keys and fix; no
// keys recorded passes, with a note when a backup identity is there; a store error fails it.
func TestDoctorRecipients(t *testing.T) {
	fl := newFlows(t)
	ctx := context.Background()
	op := fl.a.Env.Get("AGE_RECIPIENTS")
	other, err := age.GenerateHybridIdentity()
	if err != nil {
		t.Fatal(err)
	}
	k2 := other.Recipient().String()
	recips, failKey := op, ""
	run := func() Check {
		t.Helper()
		load := func(string, string) (*App, error) {
			a := load(t, fl.home, fl.rel)
			a.UserHome, a.Here = fl.user, fl.a.Here
			a.Env["AGE_RECIPIENTS"] = recips
			if failKey != "" {
				a.Store = failGet{a.Store, failKey}
			}
			return a, nil
		}
		for _, c := range Doctor(ctx, fl.home, fl.a.Cache, load, DoctorOpts{}) {
			if c.Name == "recipients" {
				return c
			}
		}
		return Check{}
	}
	record := func(keys ...string) {
		t.Helper()
		if err := fl.a.Store.Put(ctx, fl.a.Layout.SealedFor(), []byte(strings.Join(keys, "\n")+"\n")); err != nil {
			t.Fatal(err)
		}
	}
	// No backup identity yet: nothing recorded, nothing to make again.
	if c := run(); c.Err != nil || c.Warn != "" || !strings.Contains(c.Detail, "no backup identity in the store yet") {
		t.Errorf("no backup identity: %+v", c)
	}
	// A backup identity whose keys are not recorded: a note, not a failure.
	if err := fl.a.Store.Put(ctx, fl.a.Layout.BackupIdentity(), []byte("sealed")); err != nil {
		t.Fatal(err)
	}
	if c := run(); c.Err != nil || !strings.Contains(c.Detail, "not recorded") || !strings.Contains(c.Warn, "recipients would make a new backup identity on its first run") {
		t.Errorf("none recorded: %+v", c)
	}
	record(op)
	if c := run(); c.Err != nil || c.Warn != "" || !strings.Contains(c.Detail, "the 1 key(s) the store's sealed objects are sealed for") {
		t.Errorf("match: %+v", c)
	}
	for _, tc := range []struct {
		name, now    string
		rec          []string
		want, unwant string
	}{
		{"added", op + "," + k2, []string{op}, "; it adds " + k2 + ":", "lacks"},
		{"missing", op, []string{op, k2}, "; it lacks " + k2 + ":", "adds"},
		{"both", k2, []string{op}, "; it adds " + k2 + "; it lacks " + op + ":", ""},
	} {
		recips = tc.now
		record(tc.rec...)
		c := run()
		if c.Err == nil || !strings.Contains(c.Err.Error(), tc.want) || !strings.Contains(c.Err.Error(), "stowage-deploy recipients seals them for it") || (tc.unwant != "" && strings.Contains(c.Err.Error(), tc.unwant)) {
			t.Errorf("%s: %+v", tc.name, c)
		}
		// The refusal every backup and seal gives, word for word.
		if want := (&operator.Keys{Store: fl.a.Store, Layout: fl.a.Layout, Recipients: tc.now}).CheckSealedFor(ctx); c.Err == nil || want == nil || c.Err.Error() != want.Error() {
			t.Errorf("%s: doctor %v, a seal %v", tc.name, c.Err, want)
		}
	}
	recips = op
	// A store that cannot be read fails the check, whichever object it reads.
	for _, key := range []string{fl.a.Layout.SealedFor(), fl.a.Layout.BackupIdentity()} {
		failKey = key
		if err := fl.a.Store.Delete(ctx, fl.a.Layout.SealedFor()); err != nil {
			t.Fatal(err)
		}
		if c := run(); c.Err == nil || !strings.Contains(c.Err.Error(), "503 Service Unavailable") {
			t.Errorf("%s unreadable: %+v", key, c)
		}
	}
	failKey = ""
	// AGE_RECIPIENTS unset: nothing is sealed, nothing compared.
	recips = ""
	if c := run(); c.Name != "" {
		t.Errorf("AGE_RECIPIENTS unset: %+v", c)
	}
}
