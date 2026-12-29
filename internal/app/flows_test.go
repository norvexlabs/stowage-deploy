package app

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"filippo.io/age"

	"github.com/norvexlabs/stowage-deploy/internal/model"
	"github.com/norvexlabs/stowage-deploy/internal/plan"
	"github.com/norvexlabs/stowage-deploy/internal/remote/fake"
	"github.com/norvexlabs/stowage-deploy/internal/store"
	"github.com/norvexlabs/stowage-deploy/internal/ui"
	"github.com/norvexlabs/stowage-deploy/internal/unit"
)

// flows is an operator's directory with its boxes faked: gamma's hub and edge, alpha's hub, beta's
// app, each a scripted <short>-stow; this machine admitted by SSH_SOURCES.
type flows struct {
	t     *testing.T
	a     *App
	f     *fake.Fake
	rel   *releases
	home  string
	user  string // the operator's home directory
	world string
	mu    sync.Mutex
	units []*Opened
}

func newFlows(t *testing.T) *flows {
	t.Helper()
	home, rel := operatorDir(t)
	// Post-quantum, as an operator's key should be: every flow runs with one (the classic kind is
	// the operator package's tests').
	op, err := age.GenerateHybridIdentity()
	if err != nil {
		t.Fatal(err)
	}
	b, _ := os.ReadFile(filepath.Join(home, ".env"))
	idf := filepath.Join(t.TempDir(), "keys.txt")
	writeFile(t, idf, op.String()+"\n")
	writeFile(t, filepath.Join(home, ".env"), string(b)+"AGE_RECIPIENTS="+op.Recipient().String()+"\nAGE_IDENTITY_FILE="+idf+"\nSSH_KEY_FILE=~/keys/id\nPUBLIC_ADDRESS=lookup\n")
	user := t.TempDir() // the operator's home directory: SSH_KEY_FILE's ~/
	writeFile(t, filepath.Join(user, "keys", "id"), "private")
	writeFile(t, filepath.Join(user, "keys", "id.pub"), "public")
	a := load(t, home, rel)
	a.UserHome = user
	a.Yes = true
	f := fake.New()
	a.Remote, a.Taker = f, f
	a.Here = func(context.Context) string { return "192.0.2.7" }
	a.ReadyEvery, a.ReadyTimeout = time.Millisecond, 5*time.Second
	a.TempDir = t.TempDir()
	f.Add("192.0.2.50", "gamma").Describe = fake.Describe("gamma", "gamma",
		fake.Handoff{Name: "edge-kit", For: "gamma", Ask: []string{"HUB_ADDRESS", "JOIN!", "MODE"}, Check: true})
	f.Add("192.0.2.51", "gamma").Describe = fake.Describe("gamma", "gamma",
		fake.Handoff{Name: "hub-kit", For: "gamma", Ask: []string{"EDGE_ADDRESS"}, Check: true})
	f.Add("192.0.2.10", "alpha").Describe = fake.Describe("alpha", "alpha", fake.Handoff{Name: "app-kit", For: "beta", Ask: []string{"SIZE"}})
	f.Add("192.0.2.20", "beta").Describe = fake.Describe("beta", "beta")
	fl := &flows{t: t, a: a, f: f, rel: rel, home: home, user: user, world: filepath.Dir(filepath.Dir(home))}
	a.onOpen = func(o *Opened) { fl.mu.Lock(); fl.units = append(fl.units, o); fl.mu.Unlock() }
	return fl
}

func (fl *flows) dep(slug string) *model.Deployment {
	fl.t.Helper()
	d, err := fl.a.Deployment(context.Background(), slug)
	if err != nil {
		fl.t.Fatal(err)
	}
	return d
}

// state is a unit's outputs as its state holds them.
func (fl *flows) outputs(slug string, ref model.Ref) map[string]any {
	fl.t.Helper()
	d, err := fl.a.Record(context.Background(), slug)
	if err != nil {
		fl.t.Fatal(err)
	}
	s, err := fl.a.Stack(d.Stack)
	if err != nil {
		fl.t.Fatal(err)
	}
	if i, _ := d.Get(ref); i.Carried { // read alone: a carried unit's state, opened at its product's pin
		if i.Pin, err = model.ReadPin(fl.home, d.Units[ref.Unit].Product); err != nil {
			fl.t.Fatal(err)
		}
	}
	o, err := fl.a.openFor(context.Background(), d, s, ref, opening{stateOnly: true})
	if err != nil {
		fl.t.Fatal(err)
	}
	out, err := o.Outputs()
	if err != nil {
		fl.t.Fatal(err)
	}
	return out.Values
}

func (fl *flows) made(slug string, ref model.Ref, box string) bool {
	b, _ := fl.outputs(slug, ref)["boxes"].(map[string]any)
	m, _ := b[box].(map[string]any)
	made, _ := m["made"].(bool)
	return made
}

func sha(s string) string {
	sum := sha256.Sum256([]byte(s))
	return hex.EncodeToString(sum[:])
}

func (fl *flows) createStaged(slug string, extra Given) error {
	proof := filepath.Join(fl.world, "proof")
	_ = os.MkdirAll(proof, 0o700)
	key := filepath.Join(fl.t.TempDir(), "join.key")
	writeFile(fl.t, key, "jk-the-join-key-0123\n")
	given := Given{"proof-dir": {proof}, "join-key": {"@" + key}}
	for k, v := range extra {
		given[k] = v
	}
	return fl.a.Create(context.Background(), slug, CreateOpts{Stack: "staged", Options: given})
}

// A create makes its units in order and runs the handoffs between applies: the hub's kit for the
// reserved edge (mode install) asked as describe --json says, answered from the hub's output, an
// option and a value, given by the unit's next apply (the kit in a 0600 file removed after, the
// code an ephemeral variable), which makes the edge; then the edge's kit given to the running hub
// (mode take) through its ctl_path; each checked. A repeated unit is left out.
func TestACreateMakesItsUnitsWithTheirHandoffs(t *testing.T) {
	t.Parallel()
	fl := newFlows(t)
	if err := fl.createStaged("acme", nil); err != nil {
		t.Fatal(err)
	}
	d := fl.dep("acme")
	if _, ok := d.Units["relay"]; ok {
		t.Fatal("a repeated unit made by create")
	}
	if strings.Join(d.Taken, ",") != "base:edge-kit,base:hub-kit" || !d.Units["base"].Applied {
		t.Fatalf("taken %v", d.Taken)
	}
	if !fl.made("acme", model.Ref{Unit: "base"}, "edge") {
		t.Fatal("the edge was not made by its kit")
	}
	hub, edge := fl.f.Box("192.0.2.50"), fl.f.Box("192.0.2.51")
	if len(hub.Kits) != 1 || len(edge.Kits) != 1 {
		t.Fatalf("kits issued: hub %d, edge %d", len(hub.Kits), len(edge.Kits))
	}
	k := hub.Kits[0]
	ans, _ := k.Request["answers"].(map[string]any)
	if k.Request["instance"] != "edge" || ans["HUB_ADDRESS"] != "192.0.2.50" || ans["JOIN"] != "jk-the-join-key-0123" || ans["MODE"] != "full" {
		t.Fatalf("request %v", k.Request)
	}
	proof := filepath.Join(fl.world, "proof")
	if b, _ := os.ReadFile(filepath.Join(proof, "edge.kit.sha256")); !strings.HasPrefix(string(b), sha(k.Kit)) {
		t.Fatalf("the edge's install did not take its kit: %q", b)
	}
	if b, _ := os.ReadFile(filepath.Join(proof, "edge.code.sha256")); !strings.HasPrefix(string(b), sha(k.Code)) {
		t.Fatalf("the edge's install did not take its code: %q", b)
	}
	if b, _ := os.ReadFile(filepath.Join(proof, "edge.kit.mode")); strings.TrimSpace(string(b)) != "600 700" {
		t.Fatalf("the kit file and its directory, as the install read them: %q", b)
	}
	if len(fl.f.Takes) != 1 {
		t.Fatalf("takes %v", fl.f.Takes)
	}
	tk := fl.f.Takes[0]
	if tk.CtlPath != "/opt/gamma/gamma-stow" || tk.Target.Address != "192.0.2.50" || tk.Code != edge.Kits[0].Code || string(tk.Kit) != edge.Kits[0].Kit ||
		!strings.HasPrefix(tk.Target.HostKey, "192.0.2.50 ssh-ed25519") {
		t.Fatalf("take %+v", tk)
	}
	for addr, want := range map[string]string{"192.0.2.50": "sudo gamma-stow kit check edge-kit edge", "192.0.2.51": "sudo gamma-stow kit check hub-kit hub-kit"} {
		if !strings.Contains(strings.Join(fl.f.Commands(addr), "\n"), want) {
			t.Errorf("%s: no %q in %v", addr, want, fl.f.Commands(addr))
		}
	}
	if m, _ := filepath.Glob(filepath.Join(fl.a.TempDir, "stowage-deploy-kits-*", "*")); len(m) > 0 {
		t.Fatalf("kit files left: %v", m)
	}
	set := d.Units["base"].Settings
	if set["proof_dir"] != proof || set["join_key"] != nil || set["power"] != "on" || set["backup"] == nil || set["ssh_sources"] == nil {
		t.Fatalf("settings %v", set)
	}
	if st, err := os.Stat(filepath.Join(fl.home, "secrets", "acme.join")); err != nil || st.Mode().Perm() != 0o600 {
		t.Fatalf("the join key's operator file: %v", err)
	}
	// Sealed with the operator's files, its manifest naming it.
	if _, err := fl.a.Store.Get(context.Background(), fl.a.Layout.OperatorFiles()); err != nil {
		t.Fatalf("not sealed: %v", err)
	}
	names, err := fl.a.OperatorFiles(context.Background())
	if err != nil || !strings.Contains(strings.Join(names, ","), "secrets/acme.join") || !strings.Contains(strings.Join(names, ","), "stacks/staged.yaml") {
		t.Fatalf("%v %v", names, err)
	}
}

// The leak test: the kits' codes, and a secret option, appear in no log, tofu argument, state,
// plan file, store object or deployment.json (the option is in its own operator file alone).
func TestAKitCodeLeaksNowhere(t *testing.T) {
	t.Parallel()
	fl := newFlows(t)
	if err := fl.createStaged("acme", nil); err != nil {
		t.Fatal(err)
	}
	secrets := []string{fl.f.Box("192.0.2.50").Kits[0].Code, fl.f.Box("192.0.2.51").Kits[0].Code, "jk-the-join-key-0123"}
	joinFile := filepath.Join(fl.home, "secrets", "acme.join")
	err := filepath.WalkDir(fl.world, func(p string, d fs.DirEntry, err error) error {
		if err != nil || d.IsDir() || p == joinFile {
			return err
		}
		b, err := os.ReadFile(p)
		if err != nil {
			return err
		}
		for _, s := range secrets {
			if bytes.Contains(b, []byte(s)) {
				t.Errorf("%q is in %s", s, p)
			}
		}
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
	n := 0
	for _, o := range fl.units {
		for _, argv := range o.Ran() {
			n++
			for _, a := range argv {
				for _, s := range secrets {
					if strings.Contains(a, s) || a == "-var" {
						t.Errorf("%q in the argument %q", s, a)
					}
				}
			}
		}
	}
	if n == 0 {
		t.Fatal("no tofu argument seen: the test tests nothing")
	}
	if keys, _ := fl.a.Store.List(context.Background(), ""); len(keys) < 2 {
		t.Fatalf("the store holds %v", keys)
	}
}

// An interrupted create, run again, starts from the last unit applied and the last handoff taken:
// a kit taken is never issued again; one not taken is.
func TestAnInterruptedCreateIsTakenUpWhereItStopped(t *testing.T) {
	t.Parallel()
	fl := newFlows(t)
	fl.f.TakeErr = errors.New("the link went down")
	if err := fl.createStaged("acme", nil); err == nil || !strings.Contains(err.Error(), "run the same create again") {
		t.Fatalf("got %v", err)
	}
	d := fl.dep("acme")
	if strings.Join(d.Taken, ",") != "base:edge-kit" {
		t.Fatalf("taken %v", d.Taken)
	}
	fl.f.TakeErr = nil
	if err := fl.a.Create(context.Background(), "acme", CreateOpts{}); err != nil {
		t.Fatal(err)
	}
	if n := len(fl.f.Box("192.0.2.50").Kits); n != 1 {
		t.Fatalf("the edge's kit, taken, issued %d times", n)
	}
	if n := len(fl.f.Box("192.0.2.51").Kits); n != 2 {
		t.Fatalf("the hub's kit, not taken, issued %d times (want again: 2)", n)
	}
	if strings.Join(fl.dep("acme").Taken, ",") != "base:edge-kit,base:hub-kit" {
		t.Fatalf("taken %v", fl.dep("acme").Taken)
	}
	// A kit whose target is made already was taken (its record cut off): never issued again.
	d = fl.dep("acme")
	d.Taken = []string{"base:hub-kit"}
	if err := fl.a.PutDeployment(context.Background(), d); err != nil {
		t.Fatal(err)
	}
	if err := fl.a.Create(context.Background(), "acme", CreateOpts{}); err != nil {
		t.Fatal(err)
	}
	if n := len(fl.f.Box("192.0.2.50").Kits); n != 1 || strings.Join(fl.dep("acme").Taken, ",") != "base:edge-kit,base:hub-kit" {
		t.Fatalf("issued %d, taken %v", n, fl.dep("acme").Taken)
	}
}

// kit check: 1 (not proven) stops the create; 2 (unknown) is said and the create goes on.
func TestAKitNotProvenStopsTheCreate(t *testing.T) {
	t.Parallel()
	fl := newFlows(t)
	fl.f.Box("192.0.2.50").KitCheck["edge-kit"] = 1
	if err := fl.createStaged("acme", nil); !errors.Is(err, ErrNotProven) {
		t.Fatalf("got %v", err)
	}
	if len(fl.f.Takes) != 0 {
		t.Fatal("went on past a kit not proven")
	}
}

// kit check 2 (unknown) is said, and the create goes on.
func TestAKitUnknownLetsTheCreateGoOn(t *testing.T) {
	t.Parallel()
	fl := newFlows(t)
	fl.f.Box("192.0.2.50").KitCheck["edge-kit"] = 2
	if err := fl.createStaged("acme", nil); err != nil {
		t.Fatalf("an unknown verdict stopped the create: %v", err)
	}
}

// Options: a template's, checked as their option says; an option no unit takes, a later one, and
// an apply from an address SSH_SOURCES does not admit are refused before anything is made.
func TestACreatesOptionsAndPreflight(t *testing.T) {
	t.Parallel()
	fl := newFlows(t)
	ctx := context.Background()
	for want, given := range map[string]Given{
		"--colour: no unit": {"colour": {"x"}},
		"--size huge":       {"size": {"huge"}},
	} {
		if err := fl.createStaged("acme", given); err == nil || !strings.Contains(err.Error(), want) {
			t.Errorf("%s: got %v", want, err)
		}
	}
	if _, err := os.Stat(filepath.Join(fl.home, "secrets", "acme.join")); err == nil {
		t.Fatal("an operator file written by a create refused")
	}
	if err := fl.a.Create(ctx, "acme", CreateOpts{Stack: "staged"}); err == nil || !strings.Contains(err.Error(), "--join-key is needed") {
		t.Fatalf("a secret option missing, no terminal: %v", err)
	}
	if err := fl.a.Create(ctx, "acme", CreateOpts{Stack: "pair", With: []string{"app"}, Options: Given{"analyzer-key": {"k"}}}); err == nil || !strings.Contains(err.Error(), "reconfigure") {
		t.Fatalf("a later option at create: %v", err)
	}
	fl.a.Here = func(context.Context) string { return "203.0.113.9" }
	if err := fl.createStaged("acme", nil); err == nil || !strings.Contains(err.Error(), "does not admit") {
		t.Fatalf("got %v", err)
	}
	if _, err := fl.a.Deployment(ctx, "acme"); err == nil {
		t.Fatal("recorded before its preflight")
	}
	if _, err := os.Stat(filepath.Join(fl.home, "secrets", "acme.join")); err == nil {
		t.Fatal("an operator file written by a create its preflight refused")
	}
	fl.a.Here = func(context.Context) string { return "192.0.2.7" }
	if err := fl.a.Create(ctx, "acme", CreateOpts{Stack: "staged", Template: "big", Options: Given{"join-key": {"jk-1234"}}}); err != nil {
		t.Fatal(err)
	}
	if s := fl.dep("acme").Units["base"].Settings["size"]; s != "large" {
		t.Fatalf("the template's size: %v", s)
	}
}

// A generated secret is made at the unit's first create, kept in its operator file (0600), given
// to its root on every run after (a power change among them), never made again.
func TestAGeneratedSecretIsMadeOnceAndGivenOnEveryRun(t *testing.T) {
	t.Parallel()
	fl := newFlows(t)
	ctx := context.Background()
	if err := fl.createStaged("acme", nil); err != nil {
		t.Fatal(err)
	}
	f := filepath.Join(fl.home, "secrets", "acme.admin")
	b, err := os.ReadFile(f)
	st, _ := os.Stat(f)
	v := strings.TrimSpace(string(b))
	if err != nil || len(v) != 24 || st.Mode().Perm() != 0o600 {
		t.Fatalf("%q %v", v, err)
	}
	if !fl.adminGiven(v) {
		t.Fatal("not given at its create")
	}
	if err := fl.a.Power(ctx, "acme", "off"); err != nil {
		t.Fatal(err)
	}
	if !fl.adminGiven(v) {
		t.Fatal("not given by a power change")
	}
	if err := fl.a.Power(ctx, "acme", "on"); err != nil {
		t.Fatal(err)
	}
	if err := fl.a.Create(ctx, "acme", CreateOpts{}); err != nil {
		t.Fatal(err)
	}
	if again, _ := os.ReadFile(f); string(again) != string(b) || !fl.adminGiven(v) {
		t.Fatalf("made again: %q", again)
	}
	// The file lost (a machine without bootstrap): refused, never planned without it.
	if err := os.Remove(f); err != nil {
		t.Fatal(err)
	}
	if err := fl.a.Power(ctx, "acme", "off"); err == nil || !strings.Contains(err.Error(), "--admin-password is kept in "+f) || !strings.Contains(err.Error(), "bootstrap") {
		t.Fatalf("a kept file lost: %v", err)
	}
	writeFile(t, f, string(b))
	// A repeated unit whose root takes a secret kept in an operator file is refused: its instances
	// would share the deployment's one file. (alpha, the relay's product, from a copy that takes one.)
	// Its instance made from a copy that takes none, then the copy changed: reconfigure refuses too.
	dev := filepath.Join(t.TempDir(), "alpha")
	if err := os.CopyFS(dev, os.DirFS(filepath.Join(fl.rel.products, "alpha"))); err != nil {
		t.Fatal(err)
	}
	takeKey := func(dir string) {
		desc := filepath.Join(dir, "stowage-deploy.yaml")
		db, _ := os.ReadFile(desc)
		writeFile(t, desc, strings.Replace(string(db), "create_options:\n", "create_options:\n  hub-key: { var: hub_key, secret: true, operator_file: \"secrets/{slug}.hub-key\" }\n", 1))
		rb, _ := os.ReadFile(filepath.Join(dir, "local", "main.tf"))
		writeFile(t, filepath.Join(dir, "local", "main.tf"), string(rb)+"\nvariable \"hub_key\" {\n  type      = string\n  sensitive = true\n  default   = null\n}\n")
	}
	refused := "unit relay is repeated, and its root takes --hub-key, a secret kept in one operator file"
	other := filepath.Join(t.TempDir(), "alpha")
	if err := os.CopyFS(other, os.DirFS(dev)); err != nil {
		t.Fatal(err)
	}
	takeKey(other)
	err = fl.a.Add(ctx, "acme", "relay", "r2", CreateOpts{Dev: map[string]*model.Dev{"alpha": {RootDir: other}}})
	if err == nil || !strings.Contains(err.Error(), refused) {
		t.Fatalf("a repeated unit taking a kept secret: %v", err)
	}
	if _, ok := fl.dep("acme").Units["relay"]; ok {
		t.Fatal("recorded")
	}
	if err := fl.a.Add(ctx, "acme", "relay", "r1", CreateOpts{Dev: map[string]*model.Dev{"alpha": {RootDir: dev}}}); err != nil {
		t.Fatal(err)
	}
	takeKey(dev)
	if err := fl.a.Reconfigure(ctx, "acme", Given{}); err == nil || !strings.Contains(err.Error(), refused) {
		t.Fatalf("reconfigure: %v", err)
	}
}

// --input gives a release's inputs to the units whose root takes `inputs`: a bare one to the one
// unit concerned, one naming a unit to it; merged over the template's and the recorded ones, KEY=
// taking one away; recorded, and given on every run. Refused: a key that is not an input's, an
// --input without =, a key given twice, a bare one with several units concerned, a unit not
// concerned, one made already at a create.
func TestReleaseInputsAreRecordedPerUnit(t *testing.T) {
	t.Parallel()
	fl := newFlows(t)
	ctx := context.Background()
	inputs := func(ref model.Ref) map[string]any {
		m, _ := fl.dep("acme").Get(ref)
		v, _ := m.Settings["inputs"].(map[string]any)
		if out := fl.outputs("acme", ref)["inputs"]; !sameJSON(out, v) && !(len(v) == 0 && sameJSON(out, map[string]any{})) {
			t.Fatalf("%s: recorded %v, given %v", ref, v, out)
		}
		return v
	}
	base := model.Ref{Unit: "base"}
	for want, in := range map[string][]string{
		`"1X" is not an input's key`:                    {"1X=a"},
		`"tls" is not an input's key`:                   {"tls=a"},
		"--input SITE: [<unit>:]KEY=VALUE":              {"SITE"},
		"--input SITE: given twice for base":            {"SITE=a", "SITE=b"},
		"SITE: given twice for base":                    {"SITE=a", "base:SITE=b"},
		"relay is no unit of this run whose root takes": {"relay:SITE=a"},
	} {
		if err := fl.createStaged("acme", Given{"input": in}); err == nil || !strings.Contains(err.Error(), want) {
			t.Errorf("%s: got %v", want, err)
		}
	}
	if err := fl.a.Create(ctx, "acme", CreateOpts{Stack: "staged", Template: "big", Options: Given{"join-key": {"jk-1234"}, "input": {"SITE=home", "URL=http://x/?a=b"}}}); err != nil {
		t.Fatal(err)
	}
	if got := inputs(base); !sameJSON(got, map[string]any{"MODE": "fast", "SITE": "home", "URL": "http://x/?a=b"}) {
		t.Fatalf("inputs %v", got)
	}
	if err := fl.a.Create(ctx, "acme", CreateOpts{Options: Given{"input": {"base:SITE=x"}}}); err == nil || !strings.Contains(err.Error(), "acme/base is made already with another value: a change is stowage-deploy reconfigure acme --input base:SITE=…") {
		t.Fatalf("an applied unit's input at a create: %v", err)
	}
	// The same create run again (taken up) gives the inputs it recorded: they pass.
	if err := fl.a.Create(ctx, "acme", CreateOpts{Template: "big", Options: Given{"join-key": {"jk-1234"}, "input": {"SITE=home", "base:URL=http://x/?a=b"}}}); err != nil {
		t.Fatalf("the same create again: %v", err)
	}
	if err := fl.a.Reconfigure(ctx, "acme", Given{"input": {"SITE=", "base:NEW=v"}}); err != nil {
		t.Fatal(err)
	}
	if got := inputs(base); !sameJSON(got, map[string]any{"MODE": "fast", "NEW": "v", "URL": "http://x/?a=b"}) {
		t.Fatalf("reconfigured inputs %v", got)
	}
	if err := fl.a.Add(ctx, "acme", "relay", "r1", CreateOpts{}); err != nil {
		t.Fatal(err)
	}
	if got := inputs(model.Ref{Unit: "relay", Name: "r1"}); len(got) != 0 {
		t.Fatalf("an instance given others' inputs: %v", got)
	}
	if err := fl.a.Reconfigure(ctx, "acme", Given{"input": {"SITE=a"}}); err == nil || !strings.Contains(err.Error(), "--input SITE: units base, relay.r1 take inputs: name one (--input base:SITE=…)") {
		t.Fatalf("a bare input, two units: %v", err)
	}
	if err := fl.a.Reconfigure(ctx, "acme", Given{"input": {"relay.r1:SITE=a"}}); err != nil {
		t.Fatal(err)
	}
	if got := inputs(model.Ref{Unit: "relay", Name: "r1"}); !sameJSON(got, map[string]any{"SITE": "a"}) {
		t.Fatalf("the instance's inputs %v", got)
	}
}

// A map option: k=v entries, repeated or comma-separated, become a JSON object; a template's map
// is merged per key, the given value winning; each value checked; a duplicate key, an entry that
// is not k=v, a value its prefix refuses are refused. A create taken up compares the map; reconfigure
// replaces it whole.
func TestAMapOptionIsAnObjectMergedOverItsTemplate(t *testing.T) {
	t.Parallel()
	fl := newFlows(t)
	ctx := context.Background()
	for want, labels := range map[string][]string{
		"key zone given twice":      {"zone=l-b", "zone=l-c"},
		`"zone" is not <key>=<val`:  {"zone"},
		`"zone=l-b=c" is not <key>`: {"zone=l-b=c"},
		`"=l-b" is not <key>`:       {"=l-b"},
		"zone: it starts with l-":   {"zone=b"},
	} {
		err := fl.a.Create(ctx, "acme", CreateOpts{Stack: "staged", Template: "big", Options: Given{"join-key": {"jk-1234"}, "labels": labels}})
		if err == nil || !strings.Contains(err.Error(), "--labels: "+want) {
			t.Errorf("%s: got %v", want, err)
		}
	}
	if err := fl.a.Create(ctx, "acme", CreateOpts{Stack: "staged", Template: "big", Options: Given{"join-key": {"jk-1234"}, "labels": {"zone=l-b, team=l-x"}, "tags": {"t2"}, "size": {"small"}}}); err != nil {
		t.Fatal(err)
	}
	if got := fl.dep("acme").Units["base"].Settings["size"]; got != "small" {
		t.Fatalf("a single value given over the template's: %v", got)
	}
	if got := fl.dep("acme").Units["base"].Settings["tags"]; !sameJSON(got, []any{"t1", "t2"}) {
		t.Fatalf("tags %v", got)
	}
	want := map[string]any{"tier": "l-gold", "zone": "l-b", "team": "l-x"}
	if got := fl.dep("acme").Units["base"].Settings["labels"]; !sameJSON(got, want) {
		t.Fatalf("labels %v", got)
	}
	if got := fl.outputs("acme", model.Ref{Unit: "base"})["labels"]; !sameJSON(got, want) {
		t.Fatalf("the root's labels %v", got)
	}
	if err := fl.a.Create(ctx, "acme", CreateOpts{Options: Given{"labels": {"zone=l-b"}}}); err == nil || !strings.Contains(err.Error(), "another value") {
		t.Fatalf("another map on a create taken up: %v", err)
	}
	if err := fl.a.Create(ctx, "acme", CreateOpts{Options: Given{"labels": {"team=l-x", "zone=l-b,tier=l-gold"}}}); err != nil {
		t.Fatalf("the same map, in another order: %v", err)
	}
	if err := fl.a.Create(ctx, "acme", CreateOpts{Template: "big", Options: Given{"join-key": {"jk-1234"}, "labels": {"zone=l-b, team=l-x"}, "tags": {"t2"}}}); err != nil {
		t.Fatalf("the same create again, over its template: %v", err)
	}
	if err := fl.a.Reconfigure(ctx, "acme", Given{"labels": {"zone=l-c"}}); err != nil {
		t.Fatal(err)
	}
	if got := fl.dep("acme").Units["base"].Settings["labels"]; !sameJSON(got, map[string]any{"zone": "l-c"}) {
		t.Fatalf("reconfigured labels %v", got)
	}
}

// add makes an instance of a repeated unit, its own state; remove lifts its protection by an
// ordinary apply (its install refuses a destroy until then) and destroys it, its state and
// record gone; removing the deployment goes in the reverse order, its exports and backups kept.
func TestAddAndRemove(t *testing.T) {
	t.Parallel()
	fl := newFlows(t)
	ctx := context.Background()
	if err := fl.createStaged("acme", nil); err != nil {
		t.Fatal(err)
	}
	if err := fl.a.Add(ctx, "acme", "relay", "r1", CreateOpts{}); err != nil {
		t.Fatal(err)
	}
	if err := fl.a.Add(ctx, "acme", "relay", "", CreateOpts{}); err == nil {
		t.Fatal("a repeated unit added with no name")
	}
	if err := fl.a.Add(ctx, "acme", "base", "", CreateOpts{}); err == nil {
		t.Fatal("a unit create makes added")
	}
	if _, err := fl.a.Store.Get(ctx, "stowage-deploy/acme/relay.r1.tfstate"); err != nil {
		t.Fatal(err)
	}
	if n, _ := fl.outputs("acme", model.Ref{Unit: "relay", Name: "r1"})["boxes"].(map[string]any)["hub"].(map[string]any)["names"].([]any); n[0] != "r1.acme.example" {
		t.Fatalf("names %v", n)
	}
	if err := fl.a.Remove(ctx, "acme", "base", ""); err == nil || !strings.Contains(err.Error(), "made by create") {
		t.Fatalf("got %v", err)
	}
	if err := fl.a.Remove(ctx, "acme", "relay", "r1"); err != nil {
		t.Fatal(err)
	}
	if _, err := fl.a.Store.Get(ctx, "stowage-deploy/acme/relay.r1.tfstate"); !errors.Is(err, store.ErrNotFound) {
		t.Fatalf("its state is left: %v", err)
	}
	if d := fl.dep("acme"); len(d.Units["relay"].Instances) != 0 {
		t.Fatalf("its record is left: %+v", d.Units["relay"])
	}
	for _, o := range fl.units {
		for _, argv := range o.Ran() {
			for _, a := range argv {
				if strings.HasPrefix(a, "-target") {
					t.Fatalf("a targeted run: %v", argv)
				}
			}
		}
	}
	export := fl.a.Layout.Export("acme", "20261205-000000", "base", "hub")
	if err := fl.a.Store.Put(ctx, export, []byte("age-encryption.org/v1\n")); err != nil {
		t.Fatal(err)
	}
	if err := fl.a.Remove(ctx, "acme", "", ""); err != nil {
		t.Fatal(err)
	}
	if _, err := fl.a.Deployment(ctx, "acme"); err == nil {
		t.Fatal("its record is left")
	}
	if keys, _ := fl.a.Store.List(ctx, "stowage-deploy/acme/"); len(keys) != 1 || keys[0] != export {
		t.Fatalf("left in the store: %v", keys)
	}
}

// The unit's install refuses a destroy while its protection is on: what remove lifts first.
func TestADestroyWithoutTheProtectionLiftedFails(t *testing.T) {
	t.Parallel()
	fl := newFlows(t)
	if err := fl.createStaged("acme", nil); err != nil {
		t.Fatal(err)
	}
	r := fl.a.newRun(context.Background(), fl.dep("acme"), mustStack(t, fl.a, "staged"))
	o, err := r.open(model.Ref{Unit: "base"})
	if err != nil {
		t.Fatal(err)
	}
	in, err := r.inputs(o)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := o.Change(in, unitDestroy(), "destroyed"); err == nil {
		t.Fatal("destroyed with its protection on: the fixture proves nothing")
	}
}

func mustStack(t *testing.T, a *App, name string) *model.Stack {
	t.Helper()
	s, err := a.Stack(name)
	if err != nil {
		t.Fatal(err)
	}
	return s
}

func unitDestroy() unit.PlanOpts { return unit.PlanOpts{Kind: plan.Destroy} }

// Rule 10: a unit whose boxes would take a name another unit's box has is refused before its
// apply (an instance named core takes core.acme.example, the hub's).
func TestAddInstanceNamesCollide(t *testing.T) {
	t.Parallel()
	fl := newFlows(t)
	ctx := context.Background()
	if err := fl.createStaged("acme", nil); err != nil {
		t.Fatal(err)
	}
	err := fl.a.Add(ctx, "acme", "relay", "core", CreateOpts{})
	if err == nil || !strings.Contains(err.Error(), "core.acme.example") || !strings.Contains(err.Error(), "rule 10") {
		t.Fatalf("got %v", err)
	}
	if i := fl.dep("acme").Units["relay"].Instances["core"]; i == nil || i.Applied {
		t.Fatalf("applied, or not recorded to be removed: %+v", i)
	}
}

// An upgrade to a release whose root, for a repeated unit, takes a secret kept in an operator
// file is refused before any box is asked or backed up.
func TestAnUpgradeMakingARepeatedUnitTakeAKeptSecretIsRefused(t *testing.T) {
	t.Parallel()
	fl := newFlows(t)
	ctx := context.Background()
	if err := fl.createStaged("acme", nil); err != nil {
		t.Fatal(err)
	}
	if err := fl.a.Add(ctx, "acme", "relay", "r1", CreateOpts{}); err != nil {
		t.Fatal(err)
	}
	dir := filepath.Join(fl.rel.products, "alpha")
	db, _ := os.ReadFile(filepath.Join(dir, "stowage-deploy.yaml"))
	writeFile(t, filepath.Join(dir, "stowage-deploy.yaml"), strings.Replace(string(db), "create_options:\n", "create_options:\n  hub-key: { var: hub_key, secret: true, operator_file: \"secrets/{slug}.hub-key\" }\n", 1))
	rb, _ := os.ReadFile(filepath.Join(dir, "local", "main.tf"))
	writeFile(t, filepath.Join(dir, "local", "main.tf"), string(rb)+"\nvariable \"hub_key\" {\n  type      = string\n  sensitive = true\n  default   = null\n}\n")
	fl.rel.publish("alpha", "2026.12.4")
	if err := fl.a.Pin(ctx, "alpha", "2026.12.4", PinOpts{}); err != nil {
		t.Fatal(err)
	}
	if err := fl.a.Upgrade(ctx, []string{"acme"}, UpgradeOpts{}); err == nil || !strings.Contains(err.Error(), "unit relay is repeated, and its root takes --hub-key") {
		t.Fatalf("got %v", err)
	}
	for _, c := range fl.f.Commands("192.0.2.10") {
		if strings.Contains(c, "updates") || strings.Contains(c, "backup") {
			t.Fatalf("asked before the refusal: %s", c)
		}
	}
}

// writes counts a store's writes, its runs' locks aside: what a command changed in it.
type writes struct {
	store.Store
	mu sync.Mutex
	n  int
}

func (w *writes) count(key string) {
	if !strings.HasSuffix(key, "/lock") {
		w.mu.Lock()
		w.n++
		w.mu.Unlock()
	}
}
func (w *writes) now() int { w.mu.Lock(); defer w.mu.Unlock(); return w.n }
func (w *writes) Put(ctx context.Context, k string, b []byte) error {
	w.count(k)
	return w.Store.Put(ctx, k, b)
}
func (w *writes) PutNew(ctx context.Context, k string, b []byte) error {
	w.count(k)
	return w.Store.PutNew(ctx, k, b)
}
func (w *writes) Delete(ctx context.Context, k string) error {
	w.count(k)
	return w.Store.Delete(ctx, k)
}
func (w *writes) PutFrom(ctx context.Context, k string, r io.Reader, n int64) error {
	w.count(k)
	return w.Store.PutFrom(ctx, k, r, n)
}

// With AGE_RECIPIENTS set, what the seal after a run could not take — an SSH_KEY_FILE not ~/…
// (written after the run loaded .env, which refuses one; named as Load names it), an absolute
// operator_file key of a product a create opens before recording it — is warned of by create,
// add, reconfigure, restore and remove before they write anything to the store, each once; none
// is refused; stop, which seals nothing, says nothing. warnf is this package's: not parallel.
func TestTheCommandsThatSealWarnBeforeTheyChangeAnythingOfWhatTheSealCouldNotTake(t *testing.T) {
	fl := newFlows(t)
	ctx := context.Background()
	w := &writes{Store: fl.a.Store}
	fl.a.Store = w
	type warning struct {
		msg    string
		writes int
	}
	var warned []warning
	warnf = func(f string, a ...any) { warned = append(warned, warning{fmt.Sprintf(f, a...), w.now()}) }
	t.Cleanup(func() { warnf = ui.Warn })
	envFile := filepath.Join(fl.a.Home, ".env")
	good, err := os.ReadFile(envFile)
	if err != nil {
		t.Fatal(err)
	}
	alpha := filepath.Join(fl.a.Home, "..", "products", "alpha", "stowage-deploy.yaml")
	d, err := os.ReadFile(alpha)
	if err != nil {
		t.Fatal(err)
	}
	writeFile(t, alpha, strings.Replace(string(d), "env:\n", "env:\n  ALPHA_CA: { var: alpha_ca, file: base64, operator_file: true, optional: true }\n", 1))
	ssh := "SSH_KEY_FILE=" + filepath.Join(fl.user, "keys", "id") + ": set SSH_KEY_FILE=~/keys/id, the same file"
	ca := "ALPHA_CA=/etc/alpha-ca.pem: give it relative"
	all := []string{ssh, ca}
	bad := strings.Replace(string(good), "SSH_KEY_FILE=~/keys/id\n", "SSH_KEY_FILE="+filepath.Join(fl.user, "keys", "id")+"\n", 1) + "ALPHA_CA=/etc/alpha-ca.pem\n"
	for _, c := range []struct {
		name  string
		setup func() error
		run   func() error
		want  []string
	}{
		// alpha's package opened for the first time by this create: its key warned of as its unit opens.
		{"create", nil, func() error {
			return fl.a.Create(ctx, "acme", CreateOpts{Stack: "pair", Options: Given{"size": {"small"}}})
		}, all},
		// acme recorded: its product's key is the seal's own list's, warned of up front.
		{"add", nil, func() error { return fl.a.Add(ctx, "acme", "app", "", CreateOpts{}) }, all},
		{"reconfigure", nil, func() error { return fl.a.Reconfigure(ctx, "acme", Given{}) }, all},
		{"restore", func() error {
			// A backup refuses what it cannot seal: taken with .env as the seal takes it.
			writeFile(t, envFile, string(good))
			fl.armBackups()
			if err := fl.createStaged("ccme", nil); err != nil {
				return err
			}
			return fl.a.Backup(ctx, []string{"ccme"}, BackupOpts{})
		}, func() error { return fl.a.Restore(ctx, "ccme", RestoreOpts{}) }, all},
		{"stop", nil, func() error { return fl.a.Power(ctx, "acme", "off") }, nil},
		{"remove", nil, func() error { return fl.a.Remove(ctx, "ccme", "", "") }, all},
	} {
		if c.setup != nil {
			if err := c.setup(); err != nil {
				t.Fatalf("%s: %v", c.name, err)
			}
		}
		writeFile(t, envFile, bad)
		warned = nil
		start := w.now()
		if err := c.run(); err != nil {
			t.Fatalf("%s: %v", c.name, err)
		}
		if len(warned) != len(c.want) {
			t.Fatalf("%s: warned %+v, want %q", c.name, warned, c.want)
		}
		for i, want := range c.want {
			if !strings.Contains(warned[i].msg, want) || warned[i].writes != start {
				t.Errorf("%s: warning %d %+v, want %q before any write (%d)", c.name, i, warned[i], want, start)
			}
		}
	}
}

// A run warns of a classic AGE_RECIPIENTS alone once, whichever seal comes first (sealing, the
// operator's files), and of a post-quantum one not. warnf is this package's: not parallel.
func TestARunWarnsOfClassicAgeKeysAloneOnce(t *testing.T) {
	var warned []string
	warnf = func(f string, a ...any) { warned = append(warned, fmt.Sprintf(f, a...)) }
	t.Cleanup(func() { warnf = ui.Warn })
	classicWarned := func() int {
		n := 0
		for _, w := range warned {
			if strings.Contains(w, "AGE_RECIPIENTS holds classic age keys alone") {
				n++
			}
		}
		return n
	}
	ctx := context.Background()
	pqRun := newFlows(t)
	(&run{a: pqRun.a, ctx: ctx}).sealing()
	_ = pqRun.a.SealOperator(ctx)
	if n := classicWarned(); n != 0 {
		t.Errorf("a post-quantum key warned of: %q", warned)
	}
	classic, err := age.GenerateX25519Identity()
	if err != nil {
		t.Fatal(err)
	}
	fl := newFlows(t)
	fl.a.Env["AGE_RECIPIENTS"] = classic.Recipient().String()
	_ = fl.a.SealOperator(ctx) // the operator's files sealed alone
	if n := classicWarned(); n != 1 {
		t.Errorf("the operator's files sealed for a classic key alone: warned %d times: %q", n, warned)
	}
	(&run{a: fl.a, ctx: ctx}).sealing()
	if n := classicWarned(); n != 1 {
		t.Errorf("warned again in the same run: %d times: %q", n, warned)
	}
}

// Each other run that seals for a classic AGE_RECIPIENTS alone warns of it once, before it writes
// anything to the store: a backup set (backup, upgrade's backup first), rekey, backup import.
// warnf is this package's: not parallel.
func TestEachSealOfAClassicListWarnsOfItFirst(t *testing.T) {
	ctx := context.Background()
	classic, err := age.GenerateX25519Identity()
	if err != nil {
		t.Fatal(err)
	}
	fl := newFlows(t)
	fl.a.Env["AGE_RECIPIENTS"] = classic.Recipient().String()
	fl.armBackups()
	if err := fl.createStaged("ccme", nil); err != nil {
		t.Fatal(err)
	}
	w := &writes{Store: fl.a.Store}
	fl.a.Store = w
	var at []int // the store's writes when each classic warning was said
	warnf = func(f string, a ...any) {
		if strings.Contains(fmt.Sprintf(f, a...), "AGE_RECIPIENTS holds classic age keys alone") {
			at = append(at, w.now())
		}
	}
	t.Cleanup(func() { warnf = ui.Warn })
	for _, c := range []struct {
		name string
		run  func() error
	}{
		{"a backup set", func() error { _, _, err := fl.a.backupLocked(ctx, "ccme", BackupOpts{}); return err }},
		{"rekey", func() error {
			fl.a.Env["STATE_PASSPHRASE_OLD"] = fl.a.Env["STATE_PASSPHRASE"]
			fl.a.Env["STATE_PASSPHRASE"] = "a new passphrase, rotated"
			return fl.a.Rekey(ctx, []string{"ccme"}, false)
		}},
		{"backup import", func() error {
			dir := t.TempDir()
			old, _ := age.GenerateX25519Identity()
			idf := filepath.Join(dir, "old.txt")
			writeFile(t, idf, old.String()+"\n")
			_, err := fl.a.Import(ctx, "bcme", ImportOpts{Stack: "staged", Identity: idf, Boxes: importBoxes(t, dir, old.Recipient(), "2026.12.3-r1", "hub", "edge")})
			return err
		}},
	} {
		fl.a.classic = sync.Once{} // a run of its own
		at = nil
		start := w.now()
		if err := c.run(); err != nil {
			t.Fatalf("%s: %v", c.name, err)
		}
		if len(at) != 1 || at[0] != start {
			t.Errorf("%s: warned at the store's writes %v, want once at %d (before any)", c.name, at, start)
		}
		if w.now() == start {
			t.Errorf("%s: wrote nothing: the order proves nothing", c.name)
		}
	}
}
