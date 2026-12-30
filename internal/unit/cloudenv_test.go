package unit

import (
	"bytes"
	"context"
	"io/fs"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/norvexlabs/stowage-deploy/internal/backend"
	"github.com/norvexlabs/stowage-deploy/internal/env"
	"github.com/norvexlabs/stowage-deploy/internal/model"
	"github.com/norvexlabs/stowage-deploy/internal/plan"
	"github.com/norvexlabs/stowage-deploy/internal/provider"
	"github.com/norvexlabs/stowage-deploy/internal/store"
	"github.com/norvexlabs/stowage-deploy/internal/store/storetest"
	"github.com/norvexlabs/stowage-deploy/internal/testutil"
	"github.com/norvexlabs/stowage-deploy/internal/tofu"
)

// A cloud's TFEnv reaches OpenTofu's environment and is redacted from its logs (vCenter's address
// and login included); its TFSettings reach the environment and are not redacted, so a switch's
// "false" never blanks every "false" of a log. Neither is ever an argument.
func TestACloudsKeysAreRedactedAndItsSettingsAreNot(t *testing.T) {
	t.Parallel()
	p, err := provider.For(env.Values{
		"PROVIDER":       "vsphere",
		"VSPHERE_SERVER": "vc.example.com", "VSPHERE_USER": "deploy@vsphere.local", "VSPHERE_PASSWORD": "pa55-word",
		"VSPHERE_DATACENTER": "dc1", "VSPHERE_ESXI_HOST": "esx1", "VSPHERE_DATASTORE": "ds1",
		"VSPHERE_NETWORK": "VM Network", "VSPHERE_GATEWAY": "192.0.2.254", "VSPHERE_DNS": "192.0.2.53",
	})
	if err != nil {
		t.Fatal(err)
	}
	root := filepath.Join(t.TempDir(), "root")
	if err := os.CopyFS(root, os.DirFS(filepath.Join("..", "..", "testdata", alphaRoot))); err != nil {
		t.Fatal(err)
	}
	u, err := Prepare(Config{Slug: "acme", Ref: model.Ref{Unit: "hub"}, Root: root, Cache: filepath.Join(t.TempDir(), "cache"),
		Provider: p, Backend: localStore(t, t.TempDir()), Layout: store.Layout{Prefix: "sd"}, Passphrase: passphrase})
	if err != nil {
		t.Fatal(err)
	}
	r := u.runner(nil, nil)
	for _, kv := range []string{"VSPHERE_SERVER=vc.example.com", "VSPHERE_USER=deploy@vsphere.local", "VSPHERE_PASSWORD=pa55-word", "VSPHERE_ALLOW_UNVERIFIED_SSL=false"} {
		if !slices.Contains(r.Env, kv) {
			t.Errorf("%s not in OpenTofu's environment", kv)
		}
	}
	var log bytes.Buffer
	w := tofu.NewRedactor(&log, r.Secrets)
	w.Write([]byte("Connecting to vc.example.com as deploy@vsphere.local with pa55-word; allow_unverified_ssl = false\n"))
	w.Close()
	got := log.String()
	for _, s := range []string{"vc.example.com", "pa55-word"} {
		if strings.Contains(got, s) {
			t.Errorf("%q in the log: %s", s, got)
		}
	}
	// The user and the switch are no secrets: a user named root would blank every "root".
	if !strings.Contains(got, "as deploy@vsphere.local") || !strings.Contains(got, "allow_unverified_ssl = false") {
		t.Errorf("a setting redacted: %s", got)
	}
	for _, a := range u.initArgs {
		if strings.Contains(a, "pa55-word") || strings.Contains(a, "vc.example.com") {
			t.Errorf("a secret in the argument %q", a)
		}
	}
}

// hostileHome makes the home directory one whose own files change OpenTofu: AWS files whose default
// profile breaks a request, a CLI configuration OpenTofu cannot parse.
func hostileHome(t *testing.T) {
	t.Helper()
	home := t.TempDir()
	for name, s := range map[string]string{
		".aws/config":      "[default]\nuse_fips_endpoint = true\nca_bundle = /nonexistent.pem\nregion = elsewhere-1\n",
		".aws/credentials": "[default]\naws_access_key_id = FILE-AK\naws_secret_access_key = FILE-SK\n",
		".tofurc":          "this is no CLI configuration {{{\n",
	} {
		p := filepath.Join(home, name)
		if err := os.MkdirAll(filepath.Dir(p), 0o700); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(p, []byte(s), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	t.Setenv("HOME", home)
}

// childGets is what a program r starts is given of the clouds', the store's and the tool's variables,
// and of a product's own, sorted: from the shell and from the runner.
func childGets(t *testing.T, r *tofu.Runner) []string {
	t.Helper()
	dir := t.TempDir()
	if err := testutil.WriteExecutable(filepath.Join(dir, "tofu"), []byte("#!/bin/sh\nenv\n")); err != nil {
		t.Fatal(err)
	}
	defer func(b string) { tofu.Binary = b }(tofu.Binary)
	tofu.Binary = filepath.Join(dir, "tofu")
	b, err := r.Output("version")
	if err != nil {
		t.Fatal(err)
	}
	var out []string
	for _, kv := range strings.Split(string(b), "\n") {
		for _, p := range []string{"SCW_", "AWS_", "VSPHERE_", "TRUENAS_", "STATE_", "REGISTRY_", "PRODUCT_", KeyFileVar} {
			if strings.HasPrefix(kv, p) {
				out = append(out, kv)
			}
		}
	}
	slices.Sort(out)
	return out
}

// Every run is given .env's SSH key as the provider reads it, as written; the shell's is never
// passed on, a unit given none included.
func TestEveryRunIsGivenTheKeyOfEnvAlone(t *testing.T) {
	w := newWorld(t)
	t.Setenv(KeyFileVar, "/shell/key")
	aws := []string{"AWS_CONFIG_FILE=/dev/null", "AWS_SHARED_CREDENTIALS_FILE=/dev/null"}
	for key, want := range map[string][]string{"": aws, "~/.ssh/ops": append(slices.Clone(aws), "STOWAGE_PRIVATE_KEY_FILE=~/.ssh/ops")} {
		w.key = key
		u := w.open("acme", model.Ref{Unit: "hub"}, alphaRoot)
		if got := childGets(t, u.runner(nil, nil)); !slices.Equal(got, want) {
			t.Errorf("key %q: %q, want %q", key, got, want)
		}
	}
}

// With the store on this machine too, the home directory's AWS files and CLI configuration are not
// read: OpenTofu runs, given no AWS key and the files' empty ones.
func TestALocalStoresUnitReadsNoFileOfTheHome(t *testing.T) {
	w := newWorld(t)
	hostileHome(t)
	t.Setenv("AWS_PROFILE", "shell")
	u := w.open("acme", model.Ref{Unit: "hub"}, alphaRoot)
	if got, want := childGets(t, u.runner(nil, nil)), []string{"AWS_CONFIG_FILE=/dev/null", "AWS_SHARED_CREDENTIALS_FILE=/dev/null"}; !slices.Equal(got, want) {
		t.Errorf("%q, want %q", got, want)
	}
	// OpenTofu only warns of a CLI configuration it cannot parse, in the run's log.
	logs, _ := filepath.Glob(filepath.Join(w.cache, "logs", "*-init.log"))
	if len(logs) != 1 {
		t.Fatalf("init's logs %q", logs)
	}
	if b, err := os.ReadFile(logs[0]); err != nil || !bytes.Contains(b, []byte("successfully initialized")) || bytes.Contains(b, []byte("CLI configuration")) {
		t.Errorf("init's log: %v\n%s", err, b)
	}
}

// A unit opened with no cloud reads its state, and is refused whatever would need the cloud, before
// OpenTofu is run: no cloud's key, setting or file is among what it is given.
func TestAUnitWithNoCloudIsItsStateAlone(t *testing.T) {
	w := newWorld(t)
	hub := w.open("acme", model.Ref{Unit: "hub"}, alphaRoot)
	if _, err := hub.Change(alphaInputs("acme"), PlanOpts{Expect: plan.Expect{Boxes: []string{"hub"}, Exact: true}}, "make it"); err != nil {
		t.Fatal(err)
	}
	w.p = nil
	u := w.open("acme", model.Ref{Unit: "hub"}, alphaRoot)
	if out, err := u.Outputs(); err != nil || out.Values["boxes"] == nil {
		t.Fatalf("its state: %v %v", out, err)
	}
	ran := len(u.Ran())
	asked := func() (Inputs, error) { t.Error("inputs asked for"); return nil, nil }
	for name, run := range map[string]func() error{
		"plan":     func() error { _, err := u.Plan(alphaInputs("acme"), PlanOpts{}); return err },
		"change":   func() error { _, err := u.Change(alphaInputs("acme"), PlanOpts{}, "x"); return err },
		"refresh":  func() error { return u.Refresh(alphaInputs("acme")) },
		"tf apply": func() error { return u.Tofu(asked, "apply") },
		"tf state": func() error { return u.Tofu(asked, "state", "list") },
	} {
		if err := run(); err == nil || !strings.Contains(err.Error(), "acme/hub: opened on its state alone, with no cloud's key") {
			t.Errorf("%s: %v", name, err)
		}
	}
	if len(u.Ran()) != ran {
		t.Errorf("OpenTofu run: %q", u.Ran()[ran:])
	}
	if got := childGets(t, u.runner(nil, nil)); !slices.Equal(got, []string{"AWS_CONFIG_FILE=/dev/null", "AWS_SHARED_CREDENTIALS_FILE=/dev/null"}) {
		t.Errorf("given %q", got)
	}
}

// The directory a local state's file is in is this user's alone, its parents made with it too.
func TestALocalStatesDirectoryIsTheUsersAlone(t *testing.T) {
	t.Parallel()
	root, store := t.TempDir(), filepath.Join(t.TempDir(), "store")
	if err := localBackend(root, filepath.Join(store, "sd", "acme", "hub.tfstate")); err != nil {
		t.Fatal(err)
	}
	for _, d := range []string{store, filepath.Join(store, "sd"), filepath.Join(store, "sd", "acme")} {
		if fi, err := os.Stat(d); err != nil || fi.Mode().Perm() != 0o700 {
			t.Errorf("%s: %v %v", d, fi.Mode().Perm(), err)
		}
	}
}

// A Scaleway unit runs through OpenTofu on a store that is no cloud's: its state is in the store's
// bucket, every request signed with the store's key, though the shell holds another AWS login. Each
// key is OpenTofu's under its own names, never the other's, both redacted from a log and in no
// argument, backend file or working file.
func TestAScalewayUnitsStateIsInTheStoreByTheStoresKey(t *testing.T) {
	testutil.NeedTofu(t)
	hostileHome(t)
	for k, v := range map[string]string{
		"SCW_API_URL": "http://127.0.0.1:1", "SCW_S3_ENDPOINT": "http://127.0.0.1:1", "SCW_INSECURE": "true", "SCW_PROFILE": "other", "SCW_CONFIG_PATH": "/shell",
		"VSPHERE_PASSWORD": "shell", "TRUENAS_API_KEY": "shell", "STATE_SECRET_KEY": "shell", "REGISTRY_PULL_PASSWORD": "shell", "PRODUCT_TOKEN": "kept",
		"AWS_ACCESS_KEY_ID": "SHELL-AK", "AWS_SECRET_ACCESS_KEY": "SHELL-SK", "AWS_SESSION_TOKEN": "shell-token",
		"AWS_PROFILE": "no-such-profile", "AWS_ENDPOINT_URL_S3": "http://127.0.0.1:1", "AWS_SSE_CUSTOMER_KEY": "not base64",
	} {
		t.Setenv(k, v)
	}
	const cloudAK, cloudSK, storeAK, storeSK = "SCWCLOUDACCESS", "cloud-secret-0123", "SCWSTOREACCESS", "store-secret-4567"
	srv := storetest.NewS3(t, "states", storeAK, storeSK)
	v := env.Values{
		"PROVIDER": "scaleway", "SCW_ACCESS_KEY": cloudAK, "SCW_SECRET_KEY": cloudSK, "SCW_DEFAULT_PROJECT_ID": "p", "DISK_BUCKET": "disks",
		"STATE_S3_ENDPOINT": srv.URL, "STATE_S3_REGION": storetest.Region, "STATE_BUCKET": "states", "STATE_ACCESS_KEY": storeAK, "STATE_SECRET_KEY": storeSK,
	}
	p, err := provider.For(v)
	if err != nil {
		t.Fatal(err)
	}
	b, err := backend.Open("", v)
	if err != nil {
		t.Fatal(err)
	}
	src, root, cache := filepath.Join("..", "..", "testdata", alphaRoot), filepath.Join(t.TempDir(), "root"), filepath.Join(t.TempDir(), "cache")
	if err := os.CopyFS(root, os.DirFS(src)); err != nil {
		t.Fatal(err)
	}
	u, err := Open(Config{Slug: "acme", Ref: model.Ref{Unit: "hub"}, Root: root, Source: src, Cache: cache,
		Provider: p, Backend: b, Layout: store.Layout{Prefix: "sd"}, Passphrase: passphrase, Yes: true})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := u.Change(alphaInputs("acme"), PlanOpts{Expect: plan.Expect{Boxes: []string{"hub"}, Exact: true}}, "make it"); err != nil {
		t.Fatal(err)
	}
	if out, err := u.Outputs(); err != nil || out.Values["boxes"] == nil {
		t.Fatalf("read back: %v %v", out, err)
	}
	// The state, and no lock file left; no request by another key, or to another bucket.
	if keys := srv.Keys(); !slices.Equal(keys, []string{"sd/acme/hub.tfstate"}) {
		t.Errorf("the store holds %q", keys)
	}
	if r := srv.Refused(); len(r) != 0 {
		t.Errorf("requests not the store's key's: %q", r)
	}
	if st, err := b.Objects().Get(context.Background(), "sd/acme/hub.tfstate"); err != nil || !bytes.Contains(st, []byte(`"encrypted_data"`)) {
		t.Errorf("the state: %.200s %v", st, err)
	}
	if _, err := os.Stat(filepath.Join(root, OverrideFile)); err == nil {
		t.Error("the root's backend block overridden on an S3 store")
	}
	r := u.runner(nil, nil)
	empty := filepath.Join(cache, "tofu", "acme", "hub.empty")
	if b, err := os.ReadFile(empty); err != nil || len(b) != 0 {
		t.Errorf("the empty file: %q %v", b, err)
	}
	if got, want := childGets(t, r), []string{"AWS_ACCESS_KEY_ID=" + storeAK, "AWS_CONFIG_FILE=/dev/null", "AWS_SECRET_ACCESS_KEY=" + storeSK, "AWS_SHARED_CREDENTIALS_FILE=/dev/null",
		"PRODUCT_TOKEN=kept", "SCW_ACCESS_KEY=" + cloudAK, "SCW_CONFIG_PATH=" + empty, "SCW_SECRET_KEY=" + cloudSK}; !slices.Equal(got, want) {
		t.Errorf("OpenTofu's keys %q, want %q", got, want)
	}
	var log bytes.Buffer
	w := tofu.NewRedactor(&log, r.Secrets)
	w.Write([]byte(strings.Join([]string{cloudAK, cloudSK, storeAK, storeSK}, " ") + "\n"))
	w.Close()
	if got := log.String(); got != strings.TrimSpace(strings.Repeat("(redacted) ", 4))+"\n" {
		t.Errorf("a key in the log: %s", got)
	}
	secrets := []string{cloudAK, cloudSK, storeAK, storeSK}
	for _, args := range u.Ran() {
		for _, s := range secrets {
			if strings.Contains(strings.Join(args, " "), s) {
				t.Errorf("%s in the arguments %q", s, args)
			}
		}
	}
	files := 0
	for _, dir := range []string{cache, root} {
		err := filepath.WalkDir(dir, func(path string, e fs.DirEntry, err error) error {
			if err != nil || !e.Type().IsRegular() {
				return err
			}
			files++
			got, err := os.ReadFile(path)
			for _, s := range secrets {
				if bytes.Contains(got, []byte(s)) {
					t.Errorf("%s in %s", s, path)
				}
			}
			return err
		})
		if err != nil {
			t.Error(err)
		}
	}
	if files < 4 {
		t.Errorf("%d files scanned", files)
	}
}
