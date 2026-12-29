package app

import (
	"context"
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/x509"
	"encoding/pem"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/norvexlabs/stowage-deploy/internal/env"
	"github.com/norvexlabs/stowage-deploy/internal/model"
	"github.com/norvexlabs/stowage-deploy/internal/provider"
)

// init pins the channel's latest, copies the key, writes .env with every key under its meaning
// (the product's description and secret mark), and the stacks the descriptor offers; a second
// init is refused before anything is written, and a stack file already there is kept.
func TestInitMakesAnOperatorsDirectory(t *testing.T) {
	dir := t.TempDir()
	if err := os.CopyFS(filepath.Join(dir, "testdata"), os.DirFS("../../testdata")); err != nil {
		t.Fatal(err)
	}
	rel := newReleases(filepath.Join(dir, "testdata", "products"), "2026.12.3", "2026.12.4")
	home := filepath.Join(dir, "new")
	key := filepath.Join(dir, "release.pub")
	priv, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	der, _ := x509.MarshalPKIXPublicKey(&priv.PublicKey)
	writeFile(t, key, string(pem.EncodeToMemory(&pem.Block{Type: "PUBLIC KEY", Bytes: der})))
	ctx := context.Background()
	o := InitOpts{From: fromOf("alpha"), Keys: []string{key}, Clouds: []string{"truenas"}}
	t.Setenv("REGISTRY_PULL_USER", "puller") // what reaches the registry before .env exists
	t.Setenv("REGISTRY_CA_FILE", "mirror-ca.pem")
	if err := initWith(ctx, home, filepath.Join(home, ".cache"), t.TempDir(), "alpha", o, rel); err != nil {
		t.Fatal(err)
	}
	pin, err := model.ReadPin(home, "alpha")
	if err != nil || pin.Version != "2026.12.4" || pin.Channel != "stable" {
		t.Fatalf("%+v %v", pin, err)
	}
	b, _ := os.ReadFile(filepath.Join(home, ".env"))
	e := string(b)
	for _, want := range []string{"PROVIDER=truenas\n", "RELEASE_PUBLIC_KEY_FILES=keys/release.pub\n", "# required: 16 characters at least", "STATE_PASSPHRASE=\n",
		"# SSH_USER=ops\n", "REGISTRY_PULL_USER=puller\n", "REGISTRY_CA_FILE=mirror-ca.pem\n", "REGISTRY_PULL_PASSWORD=\n", "TRUENAS_API_KEY=\n", "STATE_S3_ENDPOINT=\n", "# --- alpha ---\n# required: the token alpha's hub joins with (secret)\nALPHA_TOKEN=\n"} {
		if !strings.Contains(e, want) {
			t.Errorf(".env lacks %q:\n%s", want, e)
		}
	}
	vals, err := env.Parse(".env", b)
	if err != nil || vals["PROVIDER"] != "truenas" || vals["SSH_USER"] != "" {
		t.Errorf("the .env written does not read back: %v %v", vals, err)
	}
	if b, err := os.ReadFile(filepath.Join(home, "stacks", "solo.yaml")); err != nil || !strings.Contains(string(b), "stack: solo") {
		t.Errorf("stack: %q %v", b, err)
	}
	if _, err := model.ReadStack(filepath.Join(home, "stacks", "solo.yaml")); err != nil {
		t.Error(err)
	}
	if b, _ := os.ReadFile(filepath.Join(home, "keys", "release.pub")); !strings.Contains(string(b), "BEGIN PUBLIC KEY") {
		t.Errorf("key: %q", b)
	}
	if err := initWith(ctx, home, filepath.Join(home, ".cache"), t.TempDir(), "alpha", o, rel); err == nil || !strings.Contains(err.Error(), ".env exists: init makes a new operator's directory") {
		t.Errorf("again: %v", err)
	}
	// A stack file already there is kept.
	other := filepath.Join(dir, "other")
	writeFile(t, filepath.Join(other, "stacks", "solo.yaml"), "kept")
	if err := initWith(ctx, other, filepath.Join(other, ".cache"), t.TempDir(), "alpha", o, rel); err != nil {
		t.Fatal(err)
	}
	if b, _ := os.ReadFile(filepath.Join(other, "stacks", "solo.yaml")); string(b) != "kept" {
		t.Errorf("stack overwritten: %q", b)
	}
	// A value .env cannot hold as given is refused before anything is written.
	for _, v := range []string{"a\nb", "'quoted'", `"quoted"`} {
		t.Setenv("REGISTRY_PULL_PASSWORD", v)
		h := t.TempDir()
		if err := initWith(ctx, h, t.TempDir(), t.TempDir(), "alpha", o, rel); err == nil || !strings.Contains(err.Error(), "REGISTRY_PULL_PASSWORD: a value with a line break, or within quotes") {
			t.Errorf("%q: %v", v, err)
		}
		if _, err := os.Stat(filepath.Join(h, "keys")); err == nil {
			t.Errorf("%q: written", v)
		}
	}
	t.Setenv("REGISTRY_PULL_PASSWORD", "")
	// .env is written last: a run failing at a stack is run again as is.
	again := filepath.Join(dir, "again")
	writeFile(t, filepath.Join(again, "stacks"), "a file where the directory goes")
	if err := initWith(ctx, again, filepath.Join(again, ".cache"), t.TempDir(), "alpha", o, rel); err == nil {
		t.Fatal("stacks/ a file: written")
	}
	if _, err := os.Stat(filepath.Join(again, ".env")); err == nil {
		t.Error(".env written before the stacks")
	}
	os.Remove(filepath.Join(again, "stacks"))
	if err := initWith(ctx, again, filepath.Join(again, ".cache"), t.TempDir(), "alpha", o, rel); err != nil {
		t.Errorf("run again: %v", err)
	}
	comma := filepath.Join(dir, "release,2026.pub")
	writeFile(t, comma, mustRead(t, key))
	cert := filepath.Join(dir, "cert.pub")
	writeFile(t, cert, "-----BEGIN CERTIFICATE-----\nAAAA\n-----END CERTIFICATE-----\n"+mustRead(t, key))
	for _, c := range []struct {
		o    InitOpts
		want string
	}{
		{InitOpts{From: fromOf("alpha"), Keys: []string{key}, Clouds: []string{"mars"}}, `--cloud "mars": one of scaleway, truenas, vsphere`},
		{InitOpts{From: fromOf("alpha"), Keys: []string{key}, Clouds: []string{"vsphere", "mars"}}, `--cloud "mars": one of scaleway, truenas, vsphere`},
		{InitOpts{From: fromOf("alpha"), Keys: []string{key}, Clouds: []string{"vsphere", ""}}, `--cloud "": one of scaleway, truenas, vsphere`},
		{InitOpts{From: fromOf("alpha"), Keys: []string{key}, Clouds: []string{"vsphere", "scaleway", "vsphere"}}, `--cloud: vsphere twice: each of scaleway, truenas, vsphere once`},
		{InitOpts{From: fromOf("alpha")}, "--key is required"},
		{InitOpts{From: "registry.example/p/alpha", Keys: []string{key}}, "is not an installer repository"},
		{InitOpts{From: fromOf("alpha"), Keys: []string{filepath.Join(dir, "testdata", "operator", "stacks", "pair.yaml")}}, "no PEM block: not a public key"},
		{InitOpts{From: fromOf("alpha"), Keys: []string{comma}}, "a file name with a comma, a line break or a quote"},
		{InitOpts{From: fromOf("alpha"), Keys: []string{cert}}, "its first PEM block is CERTIFICATE"},
		{InitOpts{From: fromOf("alpha"), Keys: []string{key}, Version: "2026.12.9"}, "no such version"},
	} {
		if err := initWith(ctx, t.TempDir(), t.TempDir(), t.TempDir(), "alpha", c.o, rel); err == nil || !strings.Contains(err.Error(), c.want) {
			t.Errorf("%+v: %v", c.o, err)
		}
	}
}

// initAt runs init of alpha for clouds in a new directory, its product's descriptor changed by edit
// (nil: as it is), and gives the directory and what was said on standard error.
func initAt(t *testing.T, edit func(string) string, clouds ...string) (home, said string) {
	t.Helper()
	dir := t.TempDir()
	products := filepath.Join(dir, "products")
	if err := os.CopyFS(products, os.DirFS("../../testdata/products")); err != nil {
		t.Fatal(err)
	}
	if edit != nil {
		path := filepath.Join(products, "alpha", model.DescriptorFile)
		was := mustRead(t, path)
		if edit(was) == was {
			t.Fatal("the descriptor is not changed")
		}
		writeFile(t, path, edit(was))
	}
	pem, _ := releaseKey(t)
	key := filepath.Join(dir, "release.pub")
	writeFile(t, key, pem)
	home = filepath.Join(dir, "home")
	said = stderrOf(t, func() {
		must(t, initWith(context.Background(), home, filepath.Join(dir, "cache"), dir, "alpha", InitOpts{From: fromOf("alpha"), Keys: []string{key}, Clouds: clouds}, newReleases(products, "2026.12.4")))
	})
	return home, said
}

// stderrOf is what f writes on standard error.
func stderrOf(t *testing.T, f func()) string {
	t.Helper()
	path := filepath.Join(t.TempDir(), "stderr")
	w, err := os.Create(path)
	if err != nil {
		t.Fatal(err)
	}
	defer w.Close()
	stderr := os.Stderr
	os.Stderr = w
	defer func() { os.Stderr = stderr }()
	f()
	return mustRead(t, path)
}

// The .env init writes is the golden's byte for byte: for each cloud alone (none named: scaleway), and
// for several, each other cloud than PROVIDER's with its own SSH sources and address in its section.
func TestTheEnvInitWritesIsTheGolden(t *testing.T) {
	var one string
	for _, c := range [][]string{nil, {"truenas"}, {"vsphere"}} {
		home, said := initAt(t, nil, c...)
		one += mustRead(t, filepath.Join(home, ".env"))
		if strings.Contains(said, "units.<unit>.cloud") {
			t.Errorf("%v: %s", c, said)
		}
	}
	golden(t, "init-one.golden", one)
	for c, want := range map[string]string{"scaleway": "\nPUBLIC_ADDRESS=lookup\n", "truenas": "\nPUBLIC_ADDRESS=\n", "vsphere": "\nPUBLIC_ADDRESS=\n"} {
		if e := string(initEnv([]string{c}, env.Values{}, &model.Descriptor{Product: "alpha"})); !strings.Contains(e, want) {
			t.Errorf("%s: no %q in:\n%s", c, want, e)
		}
	}
	home, said := initAt(t, nil, "vsphere", "scaleway", "truenas")
	several := mustRead(t, filepath.Join(home, ".env"))
	golden(t, "init-several.golden", several)
	for _, want := range []string{"its store, vsphere, scaleway, truenas and alpha need", "a unit is made on vsphere, PROVIDER's, unless its stack says another: units.<unit>.cloud: scaleway or truenas in stacks/<stack>.yaml"} {
		if !strings.Contains(said, want) {
			t.Errorf("not said: %q in:\n%s", want, said)
		}
	}
	// It loads once filled, each key written once, and the stack it wrote names no cloud.
	seen := map[string]bool{}
	for _, l := range strings.Split(several, "\n") {
		k, _, ok := strings.Cut(strings.TrimPrefix(l, "# "), "=")
		if ok && !strings.Contains(k, " ") && seen[k] {
			t.Errorf("%s written twice", k)
		}
		seen[k] = true
	}
	v, err := env.Parse(".env", []byte(several))
	must(t, err)
	must(t, validAccess(v))
	st, err := model.ReadStack(filepath.Join(home, "stacks", "solo.yaml"))
	must(t, err)
	if c := st.Units["hub"].Cloud; c != "" {
		t.Errorf("the stack names %s", c)
	}
}

// A stack the product offers on a cloud init was not given is said, with the unit and the fix; on one
// it was given, not.
func TestInitSaysAnOfferedStacksOtherCloud(t *testing.T) {
	on := func(s string) string {
		return strings.Replace(s, "hub: { product: alpha }", "hub: { product: alpha, cloud: truenas }", 1)
	}
	if _, said := initAt(t, on, "vsphere"); !strings.Contains(said, "the stack solo alpha offers makes hub on truenas") || !strings.Contains(said, "units.hub.cloud in stacks/solo.yaml") {
		t.Errorf("not said:\n%s", said)
	}
	if _, said := initAt(t, on, "vsphere", "truenas"); strings.Contains(said, "alpha offers makes") {
		t.Errorf("said of a cloud given:\n%s", said)
	}
}

// Every cloud a stowage-deploy build registers (the tests' own aside) has init's keys.
func TestInitKnowsEveryCloud(t *testing.T) {
	for _, n := range provider.Names() {
		if _, ok := cloudEnv[n]; !ok && n != "local" && n != "far" {
			t.Errorf("init writes no keys for %s", n)
		}
	}
	if !slices.Contains(provider.Names(), "vsphere") {
		t.Error("no cloud registered")
	}
}
