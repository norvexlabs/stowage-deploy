package unit

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"github.com/norvexlabs/stowage-deploy/internal/testutil"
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
	"github.com/norvexlabs/stowage-deploy/internal/provider/localtest"
	"github.com/norvexlabs/stowage-deploy/internal/store"
)

const passphrase = "correct-horse-battery-staple-0123"

// world is one test's whole tree: the products' checkouts, the cache, the test cloud, and a store
// of its own on this machine.
type world struct {
	t     *testing.T
	dir   string
	p     provider.Provider
	b     *backend.Backend
	cache string
	key   string // Config.KeyFile
}

// localStore is a store on this machine under dir.
func localStore(t *testing.T, dir string) *backend.Backend {
	t.Helper()
	b, err := backend.Open("", env.Values{"STATE_STORE": "local", "STATE_DIR": dir})
	if err != nil {
		t.Fatal(err)
	}
	return b
}

func newWorld(t *testing.T) *world {
	t.Helper()
	testutil.NeedTofu(t)
	dir := t.TempDir()
	if err := os.CopyFS(filepath.Join(dir, "testdata"), os.DirFS("../../testdata")); err != nil {
		t.Fatal(err)
	}
	p, err := provider.For(env.Values{"PROVIDER": localtest.Name, localtest.Key: "local-key-0123"})
	if err != nil {
		t.Fatal(err)
	}
	return &world{t: t, dir: dir, p: p, b: localStore(t, filepath.Join(dir, "store")), cache: filepath.Join(dir, "cache")}
}

// open opens a unit in a working copy of root, as the tool runs one.
func (w *world) open(slug string, ref model.Ref, root string) *Unit {
	w.t.Helper()
	src := filepath.Join(w.dir, "testdata", root)
	work := filepath.Join(w.t.TempDir(), "root")
	if err := os.CopyFS(work, os.DirFS(src)); err != nil {
		w.t.Fatal(err)
	}
	u, err := Open(Config{Slug: slug, Ref: ref, Root: work, Source: src, Cache: w.cache,
		Provider: w.p, Backend: w.b, Layout: store.Layout{Prefix: "sd"}, Passphrase: passphrase, KeyFile: w.key, Yes: true})
	if err != nil {
		w.t.Fatal(err)
	}
	return u
}

const digest = "@sha256:0123456789abcdef0123456789abcdef0123456789abcdef0123456789abcdef"

// alphaInputs is what the tool gives alpha's root: the contract's variables, the descriptor's
// secret, a product option, and an undeclared contract variable (left out).
func alphaInputs(slug string) Inputs {
	return Inputs{
		"slug":            {V: slug},
		"zone":            {V: "here"},
		"power":           {V: "on"},
		"ssh_sources":     {V: []any{"192.0.2.0/24"}},
		"installers":      {V: map[string]any{"hub": "registry.example/p/alpha-hub-installer" + digest}},
		"release_version": {V: "2026.12.3"},
		"size":            {V: "small"},
		"backup":          {V: map[string]any{"keep_local": 7}},
	}
}

const alphaRoot = "products/alpha/local"

// Two units wired: the consumer is planned only once its producer is applied, from its output;
// each unit has its own state key and TF_DATA_DIR, and the shared root holds no working directory.
func TestTwoWiredUnitsTheConsumerAfterItsProducer(t *testing.T) {
	t.Parallel()
	w := newWorld(t)
	s, err := model.ReadStack(filepath.Join(w.dir, "testdata", "operator", "stacks", "pair.yaml"))
	if err != nil {
		t.Fatal(err)
	}
	order, err := s.Order(map[string]bool{"hub": true, "app": true})
	if err != nil || strings.Join(order, ",") != "hub,app" {
		t.Fatalf("order %v %v", order, err)
	}
	present := map[string]bool{"hub": true, "app": true}
	outputs := map[string]map[string]any{}
	if _, err := s.Wired("app", present, outputs, nil); err == nil || !strings.Contains(err.Error(), "not applied yet") {
		t.Fatalf("the consumer planned before its producer: %v", err)
	}
	hub := w.open("acme", model.Ref{Unit: "hub"}, alphaRoot)
	boxes, err := hub.Change(alphaInputs("acme"), PlanOpts{Expect: plan.Expect{Boxes: []string{"hub"}, Exact: true}}, "make it")
	if err != nil {
		t.Fatal(err)
	}
	if b := boxes["hub"]; b.Address != "192.0.2.10" || b.Names[0] != "hub.acme.example" || b.Server != "terraform_data.server" {
		t.Fatalf("%+v", b)
	}
	hubOut, err := hub.Outputs()
	if err != nil {
		t.Fatal(err)
	}
	if !hubOut.Sensitive["api_key"] || hubOut.Sensitive["endpoint"] {
		t.Fatalf("the outputs' sensitivity is lost: %v", hubOut.Sensitive)
	}
	outputs["hub"] = hubOut.Values
	wired, err := s.Wired("app", present, outputs, map[string]map[string]bool{"hub": hubOut.Sensitive})
	if err != nil {
		t.Fatal(err)
	}
	in := Inputs{"slug": {V: "acme"}, "zone": {V: "here"}, "release_version": {V: "2026.12.1"},
		"installers": {V: map[string]any{"app": "registry.example/p/beta-app-installer" + digest}}}
	for k, v := range wired {
		in[k] = Value{V: v.V, Secret: v.Secret, Required: true}
	}
	app := w.open("acme", model.Ref{Unit: "app"}, "products/beta/local")
	if _, err := app.Change(in, PlanOpts{Expect: plan.Expect{Boxes: []string{"app"}, Exact: true}}, "make it"); err != nil {
		t.Fatal(err)
	}
	out, err := app.Outputs()
	if err != nil || out.Values["endpoint_taken"] != "https://hub.acme.example/analyze" {
		t.Fatalf("%v %v", out, err)
	}
	keys, err := w.b.Objects().List(context.Background(), "sd/acme/")
	if err != nil || strings.Join(keys, ",") != "sd/acme/app.tfstate,sd/acme/hub.tfstate" {
		t.Fatalf("%v %v", keys, err)
	}
	for _, ref := range []string{"hub", "app"} {
		if _, err := os.Stat(filepath.Join(w.cache, "tofu", "acme", ref+".d")); err != nil {
			t.Errorf("%s: no TF_DATA_DIR of its own: %v", ref, err)
		}
	}
	for _, root := range []string{alphaRoot, "products/beta/local"} {
		if _, err := os.Stat(filepath.Join(w.dir, "testdata", root, ".terraform")); err == nil {
			t.Errorf("%s: a working directory in the shared checkout", root)
		}
		if m, _ := filepath.Glob(filepath.Join(w.dir, "testdata", root, "*override*")); len(m) > 0 {
			t.Errorf("%s: an override file written: %v", root, m)
		}
	}
	// Rule 2: the state is encrypted, under the contract's fixed names.
	raw, err := w.b.Objects().Get(context.Background(), "sd/acme/hub.tfstate")
	if err != nil {
		t.Fatal(err)
	}
	if !bytes.Contains(raw, []byte(`"key_provider.pbkdf2.state"`)) || !bytes.Contains(raw, []byte(`"encrypted_data"`)) || bytes.Contains(raw, []byte("terraform_data")) {
		t.Fatalf("the state is not encrypted as the contract says: %.200s", raw)
	}
	// A repeated unit's instance is a state of its own beside the unit's.
	r1 := w.open("acme", model.Ref{Unit: "hub", Name: "r1"}, alphaRoot)
	if _, err := r1.Change(alphaInputs("acme"), PlanOpts{}, "make it"); err != nil {
		t.Fatal(err)
	}
	if _, err := w.b.Objects().Get(context.Background(), "sd/acme/hub.r1.tfstate"); err != nil {
		t.Fatal(err)
	}
}

// Rule 4: a box of the product missing from `boxes`, or a box lacking a field, refuses the plan;
// nothing is applied.
func TestABoxMissingFromBoxesIsRefused(t *testing.T) {
	t.Parallel()
	w := newWorld(t)
	d, err := model.ReadDescriptor(filepath.Join(w.dir, "testdata", "products", "alpha", model.DescriptorFile))
	if err != nil {
		t.Fatal(err)
	}
	expect := plan.Expect{Boxes: d.Boxes(), Exact: true}
	for root, want := range map[string]string{"roots/box-missing": "box hub is missing", "roots/field-missing": "boxes.hub lacks ctl_path"} {
		u := w.open("acme", model.Ref{Unit: "hub"}, root)
		_, err := u.Change(Inputs{}, PlanOpts{Expect: expect}, "make it")
		if err == nil || !strings.Contains(err.Error(), want) {
			t.Fatalf("%s: got %v", root, err)
		}
		if addrs, err := u.StateList(); err != nil || len(addrs) != 0 {
			t.Fatalf("%s: applied %v %v", root, addrs, err)
		}
		if left := runFiles(t, u); len(left) > 0 {
			t.Fatalf("%s: the refused plan's files are left: %v", root, left)
		}
	}
}

// Rule 5: a power plan changes only the boxes' servers; one that also changes the firewall (new
// SSH sources) is refused before anything is applied, and one that changes the power alone is
// planned without a refresh and applied.
func TestAPowerPlanWithAnExtraChangeIsRefused(t *testing.T) {
	t.Parallel()
	w := newWorld(t)
	u := w.open("acme", model.Ref{Unit: "hub"}, alphaRoot)
	if _, err := u.Change(alphaInputs("acme"), PlanOpts{}, "make it"); err != nil {
		t.Fatal(err)
	}
	off := alphaInputs("acme")
	off["power"] = Value{V: "off"}
	off["ssh_sources"] = Value{V: []any{"198.51.100.0/24"}}
	_, err := u.Change(off, PlanOpts{Kind: plan.Power}, "power off")
	if err == nil || !strings.Contains(err.Error(), "rule 5") || !strings.Contains(err.Error(), "terraform_data.firewall") {
		t.Fatalf("got %v", err)
	}
	off["ssh_sources"] = alphaInputs("acme")["ssh_sources"]
	if _, err := u.Change(off, PlanOpts{Kind: plan.Power}, "power off"); err != nil {
		t.Fatal(err)
	}
	refreshed := false
	for _, argv := range u.Ran() {
		if len(argv) > 1 && argv[1] == "plan" {
			refreshed = !strings.Contains(strings.Join(argv, " "), "-refresh=false")
		}
	}
	if refreshed {
		t.Fatal("a power plan refreshed")
	}
	out, err := u.Outputs()
	if err != nil || out.Values["endpoint"] == nil {
		t.Fatalf("%v %v", out, err)
	}
}

// Rule 3: a variable the stack wires is refused by a root that does not declare it, and a value of
// an incompatible type is refused before any plan; an undeclared contract variable is left out.
func TestAVariableIsGivenOnlyDeclaredAndOfItsType(t *testing.T) {
	t.Parallel()
	w := newWorld(t)
	u := w.open("acme", model.Ref{Unit: "hub"}, alphaRoot)
	in := alphaInputs("acme")
	in["endpoint"] = Value{V: "x", Required: true}
	if _, err := u.Plan(in, PlanOpts{}); err == nil || !strings.Contains(err.Error(), "declares no such variable") {
		t.Fatalf("got %v", err)
	}
	in = alphaInputs("acme")
	in["ssh_sources"] = Value{V: "192.0.2.0/24"}
	if _, err := u.Plan(in, PlanOpts{}); err == nil || !strings.Contains(err.Error(), "rule 3") {
		t.Fatalf("got %v", err)
	}
	for _, argv := range u.Ran() {
		if argv[1] != "init" {
			t.Fatalf("tofu ran: %v", argv)
		}
	}
	p, err := u.Plan(alphaInputs("acme"), PlanOpts{})
	if err != nil {
		t.Fatal(err)
	}
	vf, err := os.ReadFile(p.varFile)
	if err != nil || bytes.Contains(vf, []byte("backup")) || !bytes.Contains(vf, []byte(`"size": "small"`)) {
		t.Fatalf("%s %v", vf, err)
	}
	if st, _ := os.Stat(p.varFile); st.Mode().Perm() != 0o600 {
		t.Fatalf("var-file mode %v", st.Mode().Perm())
	}
	p.Discard()
	if left := runFiles(t, u); len(left) > 0 {
		t.Fatalf("discarded, left: %v", left)
	}
}

// runFiles is the plan files and var-files left in the unit's working directory.
func runFiles(t *testing.T, u *Unit) []string {
	t.Helper()
	var left []string
	for _, pat := range []string{"*.tfplan", "*.tfvars.json"} {
		m, err := filepath.Glob(filepath.Join(u.dir, pat))
		if err != nil {
			t.Fatal(err)
		}
		left = append(left, m...)
	}
	return left
}

// Each plan has its own plan file and var-file: a second plan of the unit never overwrites the
// first one's, which is applied as it was planned; both are removed after.
func TestTwoPlansOfOneUnitShareNoFile(t *testing.T) {
	t.Parallel()
	w := newWorld(t)
	u := w.open("acme", model.Ref{Unit: "hub"}, alphaRoot)
	large := alphaInputs("acme")
	large["size"] = Value{V: "large"}
	p1, err := u.Plan(large, PlanOpts{})
	if err != nil {
		t.Fatal(err)
	}
	p2, err := u.Plan(alphaInputs("acme"), PlanOpts{})
	if err != nil {
		t.Fatal(err)
	}
	if p1.file == p2.file || p1.varFile == p2.varFile {
		t.Fatalf("shared: %s %s", p1.file, p1.varFile)
	}
	p2.Discard()
	if err := u.Apply(p1, "make it"); err != nil {
		t.Fatal(err)
	}
	st, err := u.runner(nil, nil).Output("show", "-json")
	if err != nil || !bytes.Contains(st, []byte(`"size":"large"`)) {
		t.Fatalf("the first plan was not the one applied: %v", err)
	}
	if left := runFiles(t, u); len(left) > 0 {
		t.Fatalf("left: %v", left)
	}
}

// The leak test: a secret given through the tool's path for secrets (TF_VAR_*), and a code given
// through an ephemeral variable to a local-exec, appear in no tofu argument, no log, no plan
// file, no state, no store object, no file of the tree; the code was taken (its hash proves it),
// at the apply of the saved plan that kept only its name.
func TestASecretOrAnEphemeralValueLeaksNowhere(t *testing.T) {
	t.Parallel()
	w := newWorld(t)
	const token, code = "tok-Zq81-not-for-logs", "code-Kx27-ephemeral"
	proof := filepath.Join(w.dir, "proof")
	if err := os.MkdirAll(proof, 0o700); err != nil {
		t.Fatal(err)
	}
	u := w.open("acme", model.Ref{Unit: "hub"}, alphaRoot)
	in := alphaInputs("acme")
	in["alpha_token"] = Value{V: token, Secret: true}
	in["join_codes"] = Value{V: map[string]any{"hub": code}, Secret: true}
	in["proof_dir"] = Value{V: proof}
	p, err := u.Plan(in, PlanOpts{Expect: plan.Expect{Boxes: []string{"hub"}, Exact: true}})
	if err != nil {
		t.Fatal(err)
	}
	secrets := []string{token, code, passphrase}
	scan := func(when string) {
		t.Helper()
		err := filepath.WalkDir(w.dir, func(path string, d fs.DirEntry, err error) error {
			if err != nil || d.IsDir() {
				return err
			}
			b, err := os.ReadFile(path)
			if err != nil {
				return err
			}
			for _, s := range secrets {
				if bytes.Contains(b, []byte(s)) {
					t.Errorf("%s: %q is in %s", when, s, path)
				}
			}
			return nil
		})
		if err != nil {
			t.Fatal(err)
		}
	}
	if _, err := os.Stat(p.file); err != nil {
		t.Fatalf("no plan file: %v", err)
	}
	scan("planned")
	if err := u.Apply(p, "make it"); err != nil {
		t.Fatal(err)
	}
	scan("applied")
	sum := sha256.Sum256([]byte(code))
	if b, err := os.ReadFile(filepath.Join(proof, "hub.code.sha256")); err != nil || !strings.HasPrefix(string(b), hex.EncodeToString(sum[:])) {
		t.Fatalf("the install did not take its code: %q %v", b, err)
	}
	for _, argv := range u.Ran() {
		for _, a := range argv {
			if a == "-var" || strings.HasPrefix(a, "-var=") {
				t.Errorf("a -var argument: %v", argv)
			}
			for _, s := range secrets {
				if strings.Contains(a, s) {
					t.Errorf("%q in the argument %q", s, a)
				}
			}
		}
	}
	// The log shows the plan with the secret redacted (the root does not mark it sensitive).
	logs, err := Logs(w.cache, "acme")
	if err != nil || len(logs) == 0 {
		t.Fatalf("%v %v", logs, err)
	}
	redacted := false
	for _, l := range logs {
		b, _ := os.ReadFile(l.Path)
		redacted = redacted || bytes.Contains(b, []byte("(redacted)"))
	}
	if !redacted {
		t.Fatal("the plan's secret was never shown redacted: the test does not test the redaction")
	}
	// The state, decrypted, never holds the ephemeral code.
	st, err := u.runner(nil, nil).Output("show", "-json")
	if err != nil {
		t.Fatal(err)
	}
	if bytes.Contains(st, []byte(code)) {
		t.Fatal("the ephemeral code is in the state")
	}
	if keys, _ := w.b.Objects().List(context.Background(), ""); len(keys) == 0 {
		t.Fatal("the store holds nothing: the scan scanned no state")
	}
}

// A run's log is named after its deployment and unit, its header saying which (a slug and a unit
// may both hold dashes).
func TestALogIsFoundByItsDeploymentNeverAnothersSharingAPrefix(t *testing.T) {
	t.Parallel()
	cache := t.TempDir()
	dir := filepath.Join(cache, "logs")
	os.MkdirAll(dir, 0o700)
	write := func(name, slug, ref string) {
		os.WriteFile(filepath.Join(dir, name), []byte(Header(slug, ref, "apply")+"\n…\n"), 0o600)
	}
	write("20261204-100000-acme-eu-gateway-apply.log", "acme", "eu-gateway")
	write("20261204-100001-acme-eu-gateway-apply.log", "acme-eu", "gateway")
	os.WriteFile(filepath.Join(dir, "20261204-100002-acme-x-apply.log"), []byte("no header\n"), 0o600)
	got, err := Logs(cache, "acme")
	if err != nil || len(got) != 1 || got[0].Unit != "eu-gateway" {
		t.Fatalf("%+v %v", got, err)
	}
	if all, _ := Logs(cache, ""); len(all) != 2 {
		t.Fatalf("%+v", all)
	}
}

func TestTheEncryptionIsTheContractsBlockItsPassphraseQuoted(t *testing.T) {
	t.Parallel()
	e := Encryption(`pa"ss${x}word-0123456789`)
	for _, want := range []string{`key_provider "pbkdf2" "state"`, `method "aes_gcm" "state"`, `keys = key_provider.pbkdf2.state`,
		`passphrase = "pa\"ss$${x}word-0123456789"`, "state {\n  method   = method.aes_gcm.state\n  enforced = true", "plan {\n  method   = method.aes_gcm.state\n  enforced = true"} {
		if !strings.Contains(e, want) {
			t.Errorf("missing %q in\n%s", want, e)
		}
	}
	if _, err := Open(Config{Slug: "acme", Ref: model.Ref{Unit: "hub"}, Passphrase: "short"}); err == nil || !strings.Contains(err.Error(), "STATE_PASSPHRASE") {
		t.Fatalf("got %v", err)
	}
}

// With the state kept on this machine (STATE_STORE=local), a root declaring the contract's backend
// runs on OpenTofu's local backend through the deployer's override: its state, encrypted, is the
// state's key under the directory; the contract is checked on the root as its package holds it,
// so the working copy is opened again with its override; a root declaring another backend is still
// refused.
func TestALocalStateReplacesTheRootsBackend(t *testing.T) {
	t.Parallel()
	w := newWorld(t)
	src, root := filepath.Join(t.TempDir(), "local"), filepath.Join(t.TempDir(), "local")
	for _, d := range []string{src, root} {
		if err := os.CopyFS(d, os.DirFS(filepath.Join(w.dir, "testdata", alphaRoot))); err != nil {
			t.Fatal(err)
		}
	}
	states := filepath.Join(t.TempDir(), "state")
	cfg := Config{Slug: "acme", Ref: model.Ref{Unit: "hub"}, Root: root, Source: src, Cache: w.cache, Provider: w.p, Backend: localStore(t, states),
		Layout: store.Layout{Prefix: "sd"}, Passphrase: passphrase, Yes: true}
	u, err := Open(cfg)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := u.Change(alphaInputs("acme"), PlanOpts{Expect: plan.Expect{Boxes: []string{"hub"}, Exact: true}}, "make it"); err != nil {
		t.Fatal(err)
	}
	state, err := os.ReadFile(filepath.Join(states, "sd", "acme", "hub.tfstate"))
	if err != nil || !strings.Contains(string(state), "encrypted_data") || strings.Contains(string(state), "terraform_data") {
		t.Fatalf("the state %.200s %v", state, err)
	}
	if o, err := os.ReadFile(filepath.Join(root, OverrideFile)); err != nil || !strings.Contains(string(o), `backend "local" {}`) {
		t.Fatalf("%s %v", o, err)
	}
	if _, err := Open(cfg); err != nil {
		t.Fatalf("opened again on its working copy: %v", err)
	}
	b, _ := os.ReadFile(filepath.Join(src, "main.tf"))
	other := strings.Replace(string(b), `backend "s3" {}`, `backend "local" {}`, 1)
	if other == string(b) {
		t.Fatal("no backend replaced")
	}
	os.WriteFile(filepath.Join(src, "main.tf"), []byte(other), 0o644)
	if _, err := Open(cfg); err == nil || !strings.Contains(err.Error(), `one empty `+"`"+`backend "s3" {}`+"`") {
		t.Fatalf("a root declaring another backend: %v", err)
	}
}

// An Undeclared refusal names its way out on the unit's own state, an instance's name included,
// each address one shell word; another refusal is named by the unit alone.
func TestAnUndeclaredStepsRefusalNamesTheUnitsWayOut(t *testing.T) {
	t.Parallel()
	u := &Unit{Slug: "acme", Ref: model.Ref{Unit: "relay", Name: "r1"}}
	err := u.explain(fmt.Errorf("wrapped: %w", &plan.Undeclared{Addresses: []string{`module.vm["it's"].terraform_data.stop[0]`, "terraform_data.b"}}))
	for _, want := range []string{
		"acme/relay.r1: wrapped: its destroy would destroy",
		"(stowage-deploy tf acme relay r1 apply:",
		`(stowage-deploy tf acme relay r1 state rm 'module.vm["it'\''s"].terraform_data.stop[0]' 'terraform_data.b')`,
	} {
		if !strings.Contains(err.Error(), want) {
			t.Errorf("%q missing from %v", want, err)
		}
	}
	if err := u.explain(errors.New("rule 7")); err.Error() != "acme/relay.r1: rule 7" {
		t.Fatal(err)
	}
}

// A secret of a cloud configured after the unit was opened is kept out of its next run's log.
func TestASecretKnownLaterIsRedacted(t *testing.T) {
	t.Parallel()
	var held []string
	u := &Unit{secrets: []string{"passphrase"}, redact: func() []string { return held }}
	held = []string{"FAR_TOKEN=far-secret"}
	if got := u.runner(nil, []string{"given"}).Secrets; !slices.Equal(got, []string{"passphrase", "given", "far-secret"}) {
		t.Errorf("redacted: %q", got)
	}
}
