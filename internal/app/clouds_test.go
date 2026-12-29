package app

import (
	"context"
	"errors"
	"fmt"
	"io/fs"
	"maps"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/norvexlabs/stowage-deploy/internal/env"
	"github.com/norvexlabs/stowage-deploy/internal/model"
	"github.com/norvexlabs/stowage-deploy/internal/provider/fartest"
	"github.com/norvexlabs/stowage-deploy/internal/provider/localtest"
	"github.com/norvexlabs/stowage-deploy/internal/remote/fake"
	"github.com/norvexlabs/stowage-deploy/internal/ui"
	"github.com/norvexlabs/stowage-deploy/internal/unit"
)

// The two clouds' keys, each a value found nowhere else.
const (
	localKey = "local-key-0123"
	farKey   = "far-key-4567"
)

var (
	hubRef   = model.Ref{Unit: "hub"}
	appRef   = model.Ref{Unit: "app"}
	relayRef = model.Ref{Unit: "relay", Name: "r1"}
)

// newSplit is flows with both test clouds' keys: PROVIDER's (local) is seen from 192.0.2.7, the far one
// from 198.51.100.7, each its own SSH sources.
func newSplit(t *testing.T) *flows {
	t.Helper()
	fl := newFlows(t)
	path := filepath.Join(fl.home, ".env")
	writeFile(t, path, mustRead(t, path)+fartest.Key+"="+farKey+"\nSSH_SOURCES_FAR=198.51.100.0/24\nPUBLIC_ADDRESS_FAR=198.51.100.7\n")
	fl.with(nil)
	return fl
}

// with gives the next commands .env's values changed so ("": the key left out), each cloud opened
// again by the first that needs it.
func (fl *flows) with(change env.Values) *App {
	fl.t.Helper()
	v, err := env.Read(filepath.Join(fl.home, ".env"))
	if err != nil {
		fl.t.Fatal(err)
	}
	maps.Copy(v, change)
	maps.DeleteFunc(v, func(_, s string) bool { return s == "" })
	if err := validAccess(v); err != nil {
		fl.t.Fatal(err)
	}
	fl.a.Env, fl.a.Provider, fl.a.clouds = v, env.Values(v).Get("PROVIDER"), nil
	return fl.a
}

func (fl *flows) noLocal() *App { return fl.with(env.Values{localtest.Key: ""}) }
func (fl *flows) noFar() *App   { return fl.with(env.Values{fartest.Key: ""}) }

func (fl *flows) noKey() *App {
	return fl.with(env.Values{localtest.Key: "", fartest.Key: ""})
}

// keys checks which cloud's keys each unit's OpenTofu was given since the last call: want is
// "<ref>=<cloud>" for one opened on its cloud (one the run applies on), "<ref>=" for one read on its
// state alone; a unit left out ran no OpenTofu. A run given two clouds' keys, or the other's token, never matches.
func (fl *flows) keys(what, slug string, want ...string) {
	fl.t.Helper()
	token := map[string]string{"": "", localtest.Name: localKey, fartest.Name: farKey}
	dir := filepath.Join(fl.a.Cache, "given")
	files, _ := filepath.Glob(filepath.Join(dir, slug+"-*.d"))
	var got []string
	for _, f := range files {
		on := ""
		for _, l := range strings.Split(strings.TrimSuffix(mustRead(fl.t, f), "\n"), "\n") {
			cloud, tok, _ := strings.Cut(l, " ")
			if v, ok := token[cloud]; !ok || v != tok {
				fl.t.Errorf("%s: %s: given the keys of %q, the token %q", what, filepath.Base(f), cloud, tok)
			}
			if on != "" && cloud != "" && cloud != on {
				fl.t.Errorf("%s: %s: run on %s and %s", what, filepath.Base(f), on, cloud)
			}
			on = max(on, cloud)
		}
		got = append(got, strings.TrimSuffix(strings.TrimPrefix(filepath.Base(f), slug+"-"), ".d")+"="+on)
		os.Remove(f)
	}
	slices.Sort(got)
	slices.Sort(want)
	if !slices.Equal(got, want) {
		fl.t.Errorf("%s: OpenTofu was given %q, want %q", what, got, want)
	}
}

// given is what a unit's root was given by its cloud, as its state holds it.
func (fl *flows) givenTo(slug string, ref model.Ref) map[string]any {
	fl.t.Helper()
	g, _ := fl.outputs(slug, ref)["given"].(map[string]any)
	return g
}

func (fl *flows) createSplit(slug string) error {
	return fl.a.Create(context.Background(), slug, CreateOpts{Stack: "split", With: []string{"app"}, Options: Given{"size": {"small"}}})
}

func must(t *testing.T, err error) {
	t.Helper()
	if err != nil {
		t.Fatal(err)
	}
}

func refused(t *testing.T, what string, err error, want ...string) {
	t.Helper()
	for _, w := range want {
		if err == nil || !strings.Contains(err.Error(), w) {
			t.Errorf("%s: %v, want %q", what, err, w)
		}
	}
}

// places checks what the hub's and the app's roots were given by their clouds, and what is recorded
// of their SSH sources; appIn is the app's location.
func (fl *flows) places(what, appIn, hubFrom, appFrom string) {
	t := fl.t
	t.Helper()
	d := fl.dep("acme")
	for ref, want := range map[model.Ref]map[string]any{
		hubRef: {"bucket": "local-disks", "location": "here", "sources": []any{hubFrom}},
		appRef: {"bucket": "far-disks", "account": "far-account", "location": appIn, "sources": []any{appFrom}},
	} {
		if got := fl.givenTo("acme", ref); !sameJSON(got, want) {
			t.Errorf("%s: %s was given %v, want %v", what, ref, got, want)
		}
		if i, _ := d.Get(ref); !sameJSON(i.Settings["ssh_sources"], want["sources"]) {
			t.Errorf("%s: %s recorded with %v", what, ref, i.Settings["ssh_sources"])
		}
	}
	fl.keys(what+", read", "acme", "hub=", "app=")
}

// noKeyLeft checks that neither cloud's key is in a file the runs left, .env and the shim's record
// aside, nor in an argument of OpenTofu.
func (fl *flows) noKeyLeft() {
	t, path := fl.t, filepath.Join(fl.home, ".env")
	t.Helper()
	must(t, filepath.WalkDir(fl.world, func(p string, e fs.DirEntry, err error) error {
		if err != nil || e.IsDir() || p == path || filepath.Base(filepath.Dir(p)) == "given" {
			return err
		}
		if b := mustRead(t, p); strings.Contains(b, localKey) || strings.Contains(b, farKey) {
			t.Errorf("a cloud's key is in %s", p)
		}
		return nil
	}))
	for _, o := range fl.units {
		for _, argv := range o.Ran() {
			if s := strings.Join(argv, " "); strings.Contains(s, localKey) || strings.Contains(s, farKey) {
				t.Errorf("a cloud's key in %q", s)
			}
		}
	}
}

// The use case: one component on PROVIDER's cloud (hub, at the operator's), one on another (app), in
// one deployment and one store. Every command runs each unit's OpenTofu with its own cloud's keys,
// gives it and records its own cloud's SSH sources and account variables, and asks for no key of a
// cloud it applies nothing on: it is run without it.
func TestADeploymentOnTwoClouds(t *testing.T) {
	t.Parallel()
	fl := newSplit(t)
	ctx := context.Background()

	must(t, fl.createSplit("acme"))
	fl.keys("create", "acme", "hub=local", "app=far")
	d := fl.dep("acme")
	for ref, want := range map[model.Ref][2]string{hubRef: {"local", "here"}, appRef: {"far", "yonder"}} {
		if i, _ := d.Get(ref); i.Cloud != want[0] || i.Location != want[1] {
			t.Errorf("%s recorded on %s in %s", ref, i.Cloud, i.Location)
		}
	}

	fl.places("create", "yonder", "192.0.2.0/24", "198.51.100.0/24")
	// Wired from one cloud to the other, and the hub's kit taken there.
	out := fl.outputs("acme", appRef)
	if out["endpoint_taken"] != "https://hub.acme.example/analyze" || !sameJSON(out["kits"], []string{"app"}) || strings.Join(d.Taken, ",") != "hub:app-kit" || len(fl.f.Box("192.0.2.10").Kits) != 1 {
		t.Errorf("the app was given %v, taken %v", out, d.Taken)
	}

	// Reading, and reaching the boxes: no cloud's key.
	fl.armBackups()
	fl.keys("", "acme", "app=")
	fl.noKey()
	fl.a.Dial = func(string, int) error { return timeout{} }
	if _, rows, err := fl.a.Show(ctx, "acme"); err != nil || len(rows) != 2 ||
		rows[0].Ref != "app" || rows[0].Cloud != "far" || rows[0].Location != "yonder" || rows[1].Cloud != "local" || rows[1].Location != "here" {
		t.Errorf("show: %+v %v", rows, err)
	}
	if rows, err := fl.a.List(ctx); err != nil || len(rows) != 1 || rows[0].Location != "far yonder, local here" {
		t.Errorf("list: %+v %v", rows, err)
	}
	if lines, err := fl.a.Check(ctx, "acme"); err != nil {
		t.Errorf("check: %v %v", lines, err)
	}
	fl.keys("show and check", "acme", "hub=", "app=")
	refused(t, "a reconfigure with neither cloud's key", fl.a.Reconfigure(ctx, "acme", nil),
		"acme/hub: .env lacks LOCAL_KEY (PROVIDER=local)", "acme/app: .env lacks FAR_KEY (cloud far)")

	// A reconfigure gives each its own cloud's sources, moved since.
	fl.with(env.Values{"SSH_SOURCES": "192.0.2.0/25", "SSH_SOURCES_FAR": "198.51.100.0/25"})
	must(t, fl.a.Reconfigure(ctx, "acme", nil))
	fl.keys("reconfigure", "acme", "hub=local", "app=far")
	fl.places("reconfigure", "yonder", "192.0.2.0/25", "198.51.100.0/25")

	// tf: the unit's own.
	fl.noLocal()
	must(t, fl.a.Tofu(ctx, "acme", []string{"app", "plan", "-detailed-exitcode", "-var=ssh_sources=[\"198.51.100.0/25\"]"}))
	fl.keys("tf", "acme", "hub=", "app=far")
	refused(t, "tf on the other", fl.a.Tofu(ctx, "acme", []string{"hub", "plan"}), "acme/hub: .env lacks LOCAL_KEY")

	// Power: the units it changes. One that is off already is not run.
	fl.with(nil)
	must(t, fl.a.Power(ctx, "acme", "off"))
	fl.keys("stop", "acme", "hub=local", "app=far")
	must(t, fl.noKey().Power(ctx, "acme", "off"))
	fl.keys("stopped already", "acme")
	refused(t, "a start with one cloud's key", fl.noFar().Power(ctx, "acme", "on"), "acme/app: .env lacks FAR_KEY (cloud far)")
	fl.keys("a start refused", "acme")
	if p := fl.dep("acme").Units["hub"].Settings["power"]; p != "off" {
		t.Errorf("the hub started before the app was refused: %v", p)
	}
	fl.with(nil)
	must(t, fl.a.Power(ctx, "acme", "on"))
	fl.keys("start", "acme", "hub=local", "app=far")

	// An instance added on the far cloud, with no key of PROVIDER's.
	must(t, fl.noLocal().Add(ctx, "acme", "relay", "r1", CreateOpts{Options: Given{"size": {"small"}}}))
	fl.keys("add", "acme", "hub=", "app=far", "relay.r1=far")
	if i, _ := fl.dep("acme").Get(relayRef); i.Cloud != "far" || i.Location != "beyond" || fl.givenTo("acme", relayRef)["location"] != "beyond" {
		t.Errorf("the relay is on %s in %s", i.Cloud, i.Location)
	}

	// credentials: the clouds of the roots that take them.
	was := map[model.Ref]any{hubRef: fl.outputs("acme", hubRef)["credentials_id"], appRef: fl.outputs("acme", appRef)["credentials_id"]}
	fl.keys("", "acme", "hub=", "app=", "relay.r1=")
	fl.with(nil)
	must(t, fl.a.Credentials(ctx, nil, true))
	fl.keys("credentials", "acme", "hub=local", "app=far", "relay.r1=far")
	for ref, id := range was {
		if now := fl.outputs("acme", ref)["credentials_id"]; now == nil || now == id {
			t.Errorf("%s: its credentials not given again", ref)
		}
	}
	fl.keys("", "acme", "hub=", "app=")
	fl.noKeyLeft()
}

// The same deployment backed up, restored, upgraded and its states written again with a new
// passphrase: a backup and a rekey need no cloud's key.
func TestTwoCloudsAreBackedUpRestoredAndUpgraded(t *testing.T) {
	t.Parallel()
	fl := newSplit(t)
	ctx := context.Background()
	must(t, fl.createSplit("acme"))
	must(t, fl.a.Add(ctx, "acme", "relay", "r1", CreateOpts{Options: Given{"size": {"small"}}}))
	fl.armBackups()
	fl.keys("made", "acme", "hub=local", "app=far", "relay.r1=far")

	// A backup set of every unit, with no cloud's key; a restore of them on their clouds.
	must(t, fl.noKey().Backup(ctx, nil, BackupOpts{All: true}))
	fl.keys("backup", "acme", "hub=", "app=", "relay.r1=")
	set, err := fl.a.latestSet(ctx, "acme")
	if err != nil || len(set.Units) != 3 {
		t.Fatalf("%v %v", set, err)
	}
	refused(t, "a restore with one cloud's key", fl.noFar().Restore(ctx, "acme", RestoreOpts{}), "acme/app, acme/relay.r1: .env lacks FAR_KEY (cloud far)")
	fl.keys("a restore refused", "acme")
	made := fl.outputs("acme", appRef)["install_id"]
	fl.with(nil)
	must(t, fl.a.Restore(ctx, "acme", RestoreOpts{}))
	fl.keys("restore", "acme", "hub=local", "app=far", "relay.r1=far")
	if now := fl.outputs("acme", appRef)["install_id"]; now == made {
		t.Error("the app was not made again")
	}

	// An upgrade of one product: its units' clouds alone, the backup first with none.
	fl.rel.publish("beta", "2026.12.4")
	must(t, fl.noLocal().Pin(ctx, "beta", "2026.12.4", PinOpts{}))
	fl.keys("", "acme", "app=")
	must(t, fl.a.Upgrade(ctx, nil, UpgradeOpts{All: true}))
	fl.keys("upgrade", "acme", "hub=", "app=far", "relay.r1=far")
	if v := fl.dep("acme").Units["app"].Pin.Version; v != "2026.12.4" {
		t.Errorf("the app is at %s", v)
	}

	// Every state written again with a new passphrase: no cloud's key.
	const next = "a-new-state-passphrase-4567"
	old := fl.a.Env.Get("STATE_PASSPHRASE")
	path := filepath.Join(fl.home, ".env")
	writeFile(t, path, strings.Replace(mustRead(t, path), "STATE_PASSPHRASE="+old, "STATE_PASSPHRASE="+next+"\nSTATE_PASSPHRASE_OLD="+old, 1))
	must(t, fl.noKey().Rekey(ctx, nil, true))
	fl.keys("rekey", "acme", "hub=", "app=", "relay.r1=")
	fl.noKeyLeft()
}

// The same deployment adopted from another tool's record, a unit removed and added again, the whole
// removed and made again from its set.
func TestTwoCloudsAreAdoptedRemovedAndMadeAgain(t *testing.T) {
	t.Parallel()
	fl := newSplit(t)
	ctx := context.Background()
	must(t, fl.createSplit("acme"))
	must(t, fl.a.Add(ctx, "acme", "relay", "r1", CreateOpts{Options: Given{"size": {"small"}}}))
	fl.armBackups()
	fl.keys("made", "acme", "hub=local", "app=far", "relay.r1=far")

	must(t, fl.noKey().Backup(ctx, []string{"acme"}, BackupOpts{}))
	set, err := fl.a.latestSet(ctx, "acme")
	must(t, err)
	fl.keys("backup", "acme", "hub=", "app=", "relay.r1=")

	// Two units recorded as carried from another tool, adopted, each on its cloud.
	carry := func(refs ...model.Ref) {
		t.Helper()
		d, err := fl.a.Record(ctx, "acme")
		must(t, err)
		for _, ref := range refs {
			i, _ := d.Get(ref)
			i.Pin, i.Applied, i.Carried = nil, false, true
			delete(i.Settings, "ssh_sources")
		}
		must(t, fl.a.PutDeployment(ctx, d))
	}
	carry(appRef)
	must(t, fl.noLocal().Adopt(ctx, "acme", nil))
	fl.keys("adopt the app", "acme", "hub=", "app=far", "relay.r1=far")
	carry(hubRef, appRef)
	refused(t, "an adopt with one cloud's key", fl.noFar().Adopt(ctx, "acme", nil), "acme/app: .env lacks FAR_KEY")
	fl.with(nil)
	must(t, fl.a.Adopt(ctx, "acme", nil))
	fl.keys("adopt", "acme", "hub=local", "app=far", "relay.r1=far")
	fl.places("adopt", "yonder", "192.0.2.0/24", "198.51.100.0/24")

	// The app removed and added again, its hub never planned: no key of the hub's cloud.
	must(t, fl.noLocal().Remove(ctx, "acme", "app", ""))
	fl.keys("remove the app", "acme", "hub=", "app=far", "relay.r1=far")
	if got := fl.a.clouds["far"].(*fartest.Far).Cleaned; !slices.Equal(got, []string{"acme-app"}) {
		t.Errorf("cleaned on far: %q", got)
	}
	kits := len(fl.f.Box("192.0.2.10").Kits)
	must(t, fl.a.Add(ctx, "acme", "app", "", CreateOpts{}))
	fl.keys("add the app", "acme", "hub=", "app=far", "relay.r1=far")
	if out := fl.outputs("acme", appRef); !sameJSON(out["kits"], []string{"app"}) || len(fl.f.Box("192.0.2.10").Kits) != kits+1 {
		t.Errorf("the app added took no kit: %v, %d, was %d, taken %q", out["kits"], len(fl.f.Box("192.0.2.10").Kits), kits, fl.dep("acme").Taken)
	}

	// The whole deployment removed, then made again from its set, whose places are the stack's.
	fl.keys("", "acme", "app=")
	refused(t, "a remove with one cloud's key", fl.noLocal().Remove(ctx, "acme", "", ""), "acme/hub: .env lacks LOCAL_KEY")
	fl.with(nil)
	must(t, fl.a.Remove(ctx, "acme", "", ""))
	fl.keys("remove", "acme", "hub=local", "app=far", "relay.r1=far")
	if l, f := fl.a.clouds["local"].(*localtest.Local).Cleaned, fl.a.clouds["far"].(*fartest.Far).Cleaned; !slices.Equal(l, []string{"acme"}) || len(f) != 2 {
		t.Errorf("cleaned on local %q, on far %q", l, f)
	}
	again := CreateOpts{Stack: "split", FromSet: set.Time, Options: Given{"size": {"small"}}}
	refused(t, "from the set with one cloud's key", fl.noFar().Create(ctx, "acme", again), "acme/app, acme/relay.r1: .env lacks FAR_KEY")
	if s, err := fl.a.Slugs(ctx); err != nil || len(s) != 0 {
		t.Errorf("recorded: %v %v", s, err)
	}
	fl.with(nil)
	must(t, fl.a.Create(ctx, "acme", again))
	fl.keys("create from the set", "acme", "hub=local", "app=far", "relay.r1=far")
	fl.places("create from the set", "yonder", "192.0.2.0/24", "198.51.100.0/24")
	fl.noKeyLeft()
}

// Every configured cloud's secrets are kept from a unit's logs, its own cloud's or not, and its own
// alone are in its environment, in no file.
func TestEveryCloudsSecretsAreRedacted(t *testing.T) {
	t.Parallel()
	fl := newSplit(t)
	dir := filepath.Join(fl.rel.products, "alpha", "local", "main.tf")
	writeFile(t, dir, mustRead(t, dir)+"\nresource \"terraform_data\" \"says\" {\n  provisioner \"local-exec\" {\n    command = \"echo saw "+farKey+" and $CLOUD_TOKEN\"\n  }\n}\n")
	must(t, fl.createSplit("acme"))
	logs, _ := filepath.Glob(filepath.Join(fl.a.Cache, "logs", "*-acme-hub-*.log"))
	said := ""
	for _, l := range logs {
		said += mustRead(t, l)
	}
	if !strings.Contains(said, "saw (redacted) and (redacted)") || strings.Contains(said, farKey) || strings.Contains(said, localKey) {
		t.Errorf("the hub's logs: %s", said)
	}
}

// What a create or an add needs is checked before anything is made or recorded: every key missing
// on every cloud, named with its units; a location a cloud does not serve; a root the product has
// not on the cloud; a cloud there is not.
func TestACreateIsRefusedWholeBeforeAnythingIsMade(t *testing.T) {
	t.Parallel()
	fl := newSplit(t)
	ctx := context.Background()
	stack := filepath.Join(fl.home, "stacks", "split.yaml")
	split := mustRead(t, stack)
	kept, err := fl.a.Store.List(ctx, "")
	must(t, err)
	empty := func(what string) {
		t.Helper()
		fl.keys(what, "acme")
		if now, err := fl.a.Store.List(ctx, ""); err != nil || !slices.Equal(now, kept) {
			t.Errorf("%s: the store holds %q", what, now)
		}
		if _, err := os.Stat(filepath.Join(fl.home, "secrets")); err == nil {
			t.Errorf("%s: an operator file written", what)
		}
	}
	fl.noKey()
	refused(t, "no key", fl.createSplit("acme"), "acme/hub: .env lacks LOCAL_KEY (PROVIDER=local)", "acme/app: .env lacks FAR_KEY (cloud far)")
	fl.noFar()
	refused(t, "no far key", fl.createSplit("acme"), "acme/app: .env lacks FAR_KEY (cloud far)")
	empty("a key missing")
	for name, c := range map[string]struct{ from, to, want string }{
		"location": {"optional: true, cloud: far", "optional: true, cloud: far, location: here", "acme/app, on far: location here: far serves yonder and beyond"},
		"root":     {"product: alpha }", "product: gamma, cloud: far }", "acme/hub, on far: product gamma has no root far (roots: local)"},
		"cloud":    {"optional: true, cloud: far", "optional: true, cloud: mars", "acme/app: cloud mars: no such provider (far, local, scaleway, truenas, vsphere)"},
	} {
		writeFile(t, stack, strings.Replace(split, c.from, c.to, 1))
		fl.with(nil)
		refused(t, name, fl.createSplit("acme"), c.want)
		empty(name)
	}
	writeFile(t, stack, split)
	fl.with(env.Values{"PUBLIC_ADDRESS_FAR": "203.0.113.9"})
	refused(t, "not admitted by the far cloud", fl.createSplit("acme"), "this machine is at 203.0.113.9 (PUBLIC_ADDRESS_FAR), which SSH_SOURCES_FAR (198.51.100.0/24) does not admit", "Add 203.0.113.9/32 to SSH_SOURCES_FAR in .env")
	fl.with(env.Values{"SSH_SOURCES": "203.0.113.0/24"})
	refused(t, "not admitted at PROVIDER's", fl.createSplit("acme"), "this machine is at 192.0.2.7 (PUBLIC_ADDRESS=lookup), which SSH_SOURCES (203.0.113.0/24) does not admit")
	empty("not admitted")
	// The plain keys stand for a cloud given none, and a cloud not applied on is not checked.
	fl.with(env.Values{"SSH_SOURCES": "198.51.100.0/24", "SSH_SOURCES_FAR": "", "PUBLIC_ADDRESS": "", "PUBLIC_ADDRESS_FAR": ""})
	refused(t, "no address", fl.createSplit("acme"), "PUBLIC_ADDRESS is not set in .env")
	fl.with(env.Values{"SSH_SOURCES": "", "PUBLIC_ADDRESS": ""})
	r := fl.a.newRun(ctx, &model.Deployment{Slug: "acme"}, &model.Stack{})
	r.clouds["far"] = true
	must(t, r.preflight())
}

// Where a new unit is made: the stack's cloud and location, else PROVIDER's cloud; --location for a
// new unit there the stack gives none, refused when none takes it; else where the deployment's
// units on that cloud are, several refused; else the cloud's default. The same create again passes.
func TestWhereANewUnitIsMade(t *testing.T) {
	t.Parallel()
	home, rel := operatorDir(t)
	a := load(t, home, rel)
	a.Env[fartest.Key] = farKey
	ctx := context.Background()
	stack, err := model.ParseStack("s", []byte(`format: 1
stack: s
units:
  plain:  { product: alpha }
  second: { product: alpha }
  far:    { product: alpha, cloud: far }
  placed: { product: alpha, location: rack2 }
`))
	must(t, err)
	at := func(cloud, loc string) *model.Unit {
		return &model.Unit{Product: "alpha", Instance: &model.Instance{Cloud: cloud, Location: loc, Applied: true}}
	}
	for _, c := range []struct {
		name  string
		has   map[string]*model.Unit
		makes string
		given string
		want  string // its place, or the refusal
	}{
		{"the default", nil, "plain", "", "local here"},
		{"--location", nil, "plain", "there", "local there"},
		{"the stack's cloud", nil, "far", "", "far yonder"},
		{"the stack's location", nil, "placed", "", "local rack2"},
		{"where its units are", map[string]*model.Unit{"second": at("local", "there"), "far": at("far", "beyond")}, "plain", "", "local there"},
		{"where its far units are", map[string]*model.Unit{"second": at("local", "there"), "plain": at("far", "beyond")}, "far", "", "far beyond"},
		{"--location beside them", map[string]*model.Unit{"second": at("local", "there")}, "plain", "here", "local here"},
		{"in several", map[string]*model.Unit{"second": at("local", "there"), "placed": at("local", "rack2")}, "plain", "",
			"acme/plain: the deployment has units in several locations of local (rack2, there): say which one with --location, or units.plain.location in stacks/s.yaml"},
		{"in several, said", map[string]*model.Unit{"second": at("local", "there"), "placed": at("local", "rack2")}, "plain", "there", "local there"},
		{"in several far", map[string]*model.Unit{"second": at("far", "yonder"), "placed": at("far", "beyond")}, "far", "",
			"several locations of far (beyond, yonder): say which one with units.far.location in stacks/s.yaml"},
		{"--location over the stack's", nil, "placed", "there", "--location there: no unit made by this run takes it"},
		{"--location on another cloud", nil, "far", "beyond", "--location beyond: no unit made by this run takes it"},
		{"again", map[string]*model.Unit{"plain": at("local", "there")}, "plain", "there", ""},
		{"again elsewhere", map[string]*model.Unit{"plain": at("local", "there")}, "plain", "here",
			"--location here: acme/plain was made in there: a unit stays where it is made; leave --location out (to make it again there: docs/stack.md, To make a unit again)"},
	} {
		d := &model.Deployment{Slug: "acme", Stack: "s", Units: c.has}
		got, err := a.newRun(ctx, d, stack).newPlaces([]model.Ref{{Unit: c.makes}}, c.given)
		p, placed := got[model.Ref{Unit: c.makes}]
		if err == nil && (!placed && c.want == "" || p.cloud+" "+p.location == c.want) {
			continue
		}
		if err == nil || c.want == "" || !strings.Contains(err.Error(), c.want) {
			t.Errorf("%s: %+v, %v, want %q", c.name, p, err, c.want)
		}
	}
}

// --location through create and add: it places PROVIDER's units and is recorded; a run cut between
// the two units is taken up by the same command, the far one not made yet, with the key it needs
// alone; an add takes the deployment's location, and another when told.
func TestARunCutBetweenTwoCloudsIsTakenUp(t *testing.T) {
	t.Parallel()
	fl := newSplit(t)
	ctx := context.Background()
	root := filepath.Join(fl.rel.products, "beta", "far", "main.tf")
	good := mustRead(t, root)
	writeFile(t, root, good+"\nresource \"terraform_data\" \"cut\" {\n  provisioner \"local-exec\" {\n    command = \"test -e "+filepath.Join(fl.world, "mended")+"\"\n  }\n}\n")
	create := func() error {
		return fl.a.Create(ctx, "acme", CreateOpts{Stack: "split", With: []string{"app"}, Location: "there", Options: Given{"size": {"small"}}})
	}
	refused(t, "cut", create(), "run the same create again")
	fl.keys("cut", "acme", "hub=local", "app=far")
	if d := fl.dep("acme"); !d.Units["hub"].Applied || d.Units["app"].Applied || d.Units["hub"].Location != "there" || d.Units["app"].Location != "yonder" {
		t.Fatalf("recorded %+v %+v", d.Units["hub"].Instance, d.Units["app"].Instance)
	}
	refused(t, "a stop of it", fl.a.Power(ctx, "acme", "off"), "acme/app was never made whole")
	fl.keys("a stop of it", "acme")
	refused(t, "taken up without the key", func() error { fl.noFar(); return create() }(), "acme/app: .env lacks FAR_KEY (cloud far)")
	writeFile(t, filepath.Join(fl.world, "mended"), "")
	fl.with(env.Values{localtest.Key: "", "ALPHA_TOKEN": ""}) // nor a key of the hub's product
	must(t, create())
	fl.keys("taken up", "acme", "hub=", "app=far")
	// Whole: the same again needs no cloud.
	fl.noKey()
	must(t, create())
	fl.keys("again", "acme", "hub=", "app=")
	fl.with(nil)
	refused(t, "elsewhere", fl.a.Create(ctx, "acme", CreateOpts{Location: "here"}), "acme/hub was made in there: a unit stays where it is made")
	for _, o := range []CreateOpts{{Stack: "pair"}, {With: []string{"relay"}}, {FromSet: "20261204-120000"}} {
		refused(t, "add", fl.a.Add(ctx, "acme", "relay", "r1", o), "are create's")
	}
	refused(t, "add with a location not its", fl.a.Add(ctx, "acme", "relay", "r1", CreateOpts{Location: "here"}), "--location here: no unit made by this run takes it", "PROVIDER's cloud, local, that stacks/split.yaml gives no location")
}

// A unit begun and never made is placed again by the same create where the corrected stack, or
// --location, says: on another cloud while the store holds no state of its. One a cut apply left a
// state of stays on its cloud, and one made stays where it is, whatever --location a new unit takes.
func TestAUnitNeverMadeFollowsTheStack(t *testing.T) {
	t.Parallel()
	fl := newSplit(t)
	ctx := context.Background()
	stack := filepath.Join(fl.home, "stacks", "split.yaml")
	split := mustRead(t, stack)
	root := filepath.Join(fl.rel.products, "beta", "far", "main.tf")
	good := mustRead(t, root)
	// The plan of the app fails in yonder.
	writeFile(t, root, good+"\nresource \"terraform_data\" \"pool\" {\n  lifecycle {\n    precondition {\n      condition     = var.zone != \"yonder\"\n      error_message = \"no pool yonder\"\n    }\n  }\n}\n")
	refused(t, "yonder", fl.createSplit("acme"), "its plan failed")
	hub := fl.outputs("acme", hubRef)["install_id"]
	writeFile(t, stack, strings.Replace(split, "optional: true, cloud: far", "optional: true, cloud: far, location: beyond", 1))
	refused(t, "a reconfigure before it is made", fl.a.Reconfigure(ctx, "acme", nil), "says location beyond, and a run that stopped began the unit on far in yonder")
	must(t, fl.createSplit("acme"))
	if i, _ := fl.dep("acme").Get(appRef); i.Location != "beyond" || !i.Applied || fl.givenTo("acme", appRef)["location"] != "beyond" {
		t.Errorf("the app is in %s", i.Location)
	}
	if fl.outputs("acme", hubRef)["install_id"] != hub {
		t.Error("the hub was made again")
	}

	// Its cloud stays: a remove cleans there what the cut run left. A refused create records nothing.
	writeFile(t, stack, split)
	refused(t, "yonder again", fl.createSplit("other"), "its plan failed")
	fl.keys("", "other", "hub=local", "app=far")
	writeFile(t, stack, strings.Replace(split, "optional: true, cloud: far", "optional: true, cloud: local, location: there", 1))
	refused(t, "another cloud", fl.createSplit("other"), "says cloud local, location there, and the unit is on far in yonder")
	writeFile(t, stack, strings.Replace(split, "optional: true, cloud: far", "optional: true, cloud: far, location: beyond", 1))
	refused(t, "no key", func() error { fl.noKey(); return fl.createSplit("other") }(), "other/app: .env lacks FAR_KEY")
	if i, _ := fl.dep("other").Get(appRef); i.Cloud != "far" || i.Location != "yonder" {
		t.Errorf("a refused create recorded %s %s", i.Cloud, i.Location)
	}
}

// A unit a cut apply made part of is not moved, protected or not: the create is refused before its
// record or its box changes, naming where it was begun. Taking the key out takes it up; a remove
// and an add make it there.
func TestABoxACutApplyMadeIsNotMoved(t *testing.T) {
	t.Parallel()
	fl := newSplit(t)
	ctx := context.Background()
	stack := filepath.Join(fl.home, "stacks", "split.yaml")
	split := mustRead(t, stack)
	root := filepath.Join(fl.rel.products, "beta", "far", "main.tf")
	mended := filepath.Join(fl.world, "mended")
	writeFile(t, root, mustRead(t, root)+"\nresource \"terraform_data\" \"part\" {\n  triggers_replace = var.zone\n}\nresource \"terraform_data\" \"cut\" {\n  depends_on = [terraform_data.part]\n  provisioner \"local-exec\" {\n    command = \"test -e "+mended+"\"\n  }\n}\n")
	begun := func(slug string) {
		t.Helper()
		if i, _ := fl.dep(slug).Get(appRef); i.Location != "yonder" || i.Applied {
			t.Errorf("%s recorded in %s, applied %v", slug, i.Location, i.Applied)
		}
	}
	beyond := strings.Replace(split, "optional: true, cloud: far", "optional: true, cloud: far, location: beyond", 1)
	refused(t, "cut", fl.createSplit("acme"), "run the same create again")
	refused(t, "cut", fl.createSplit("other"), "run the same create again")
	writeFile(t, mended, "")
	writeFile(t, stack, beyond)
	refused(t, "moved", fl.createSplit("acme"), "acme/app: units.app in stacks/split.yaml says location beyond, and a run that stopped began the unit on far in yonder", "set its location back to yonder", "run that again (to make it again there: docs/stack.md, To make a unit again)")
	begun("acme")
	writeFile(t, stack, split)
	must(t, fl.createSplit("acme"))
	// The other way: docs/stack.md, To make a unit again.
	begun("other")
	writeFile(t, stack, beyond)
	must(t, fl.a.Remove(ctx, "other", "app", ""))
	must(t, fl.a.Add(ctx, "other", "app", "", CreateOpts{}))
	if i, _ := fl.dep("other").Get(appRef); i.Location != "beyond" || !i.Applied {
		t.Errorf("not moved once its part was destroyed: %s", i.Location)
	}
}

// The same for --location, PROVIDER's cloud.
func TestALocationGivenDoesNotMoveAPart(t *testing.T) {
	t.Parallel()
	fl := newSplit(t)
	root := filepath.Join(fl.rel.products, "alpha", "local", "main.tf")
	good := mustRead(t, root)
	create := func(slug, location string) error {
		return fl.a.Create(context.Background(), slug, CreateOpts{Stack: "split", Location: location, Options: Given{"size": {"small"}}})
	}
	mended := filepath.Join(fl.world, "mended")
	writeFile(t, root, good+"\nresource \"terraform_data\" \"cut\" {\n  provisioner \"local-exec\" {\n    command = \"test -e "+mended+"\"\n  }\n}\n")
	refused(t, "cut", create("acme", "there"), "run the same create again")
	refused(t, "elsewhere", create("acme", "rack2"), "--location rack2: a run that stopped made part of acme/hub in there: give that one (to make it again there: docs/stack.md, To make a unit again)")
	writeFile(t, mended, "")
	must(t, create("acme", "there"))
}

// A create from a set gives the kit two units could have issued to the first in the stack's order,
// whatever their names.
func TestACreateFromASetNamesTheFirstIssuer(t *testing.T) {
	t.Parallel()
	fl := newSplit(t)
	ctx := context.Background()
	stack := filepath.Join(fl.home, "stacks", "split.yaml")
	writeFile(t, stack, strings.ReplaceAll(strings.ReplaceAll(mustRead(t, stack), "hub", "zhub"), "# One", "# one"))
	must(t, fl.createSplit("acme"))
	must(t, fl.a.Add(ctx, "acme", "relay", "r1", CreateOpts{Options: Given{"size": {"small"}}}))
	fl.armBackups()
	must(t, fl.a.Backup(ctx, []string{"acme"}, BackupOpts{}))
	set, err := fl.a.latestSet(ctx, "acme")
	must(t, err)
	must(t, fl.a.Remove(ctx, "acme", "", ""))
	must(t, fl.a.Create(ctx, "acme", CreateOpts{Stack: "split", FromSet: set.Time}))
	if d := fl.dep("acme"); strings.Join(d.Taken, ",") != "zhub:app-kit" {
		t.Errorf("taken %v", d.Taken)
	}
}

// Of two units of one product that would issue the kit a box took, the one that did holds the box:
// the other is recorded with none, removed alone, and checked for none, a record that says otherwise
// (an earlier version's) included.
func TestAUnitThatGaveNoKitIsRemovedAlone(t *testing.T) {
	t.Parallel()
	fl := newSplit(t)
	ctx := context.Background()
	far := filepath.Join(fl.rel.products, "alpha", "far", "main.tf")
	writeFile(t, far, strings.ReplaceAll(mustRead(t, far), "192.0.2.10", "192.0.2.30"))
	for _, address := range []string{"192.0.2.10", "192.0.2.30"} { // the hub's box, the relay's
		fl.f.Add(address, "alpha").Describe = fake.Describe("alpha", "alpha", fake.Handoff{Name: "app-kit", For: "beta", Ask: []string{"SIZE"}, Check: true})
	}
	must(t, fl.createSplit("acme"))
	add := func() { must(t, fl.a.Add(ctx, "acme", "relay", "r1", CreateOpts{Options: Given{"size": {"small"}}})) }
	add()
	d := fl.dep("acme")
	if strings.Join(d.Taken, ",") != "hub:app-kit" {
		t.Errorf("taken %v", d.Taken)
	}
	app := fl.outputs("acme", appRef)["install_id"]
	d.MarkTaken(relayRef, "app-kit")
	must(t, fl.a.PutDeployment(ctx, d))
	fl.a.Dial = func(string, int) error { return timeout{} }
	for _, c := range []struct {
		hub, relay int // each one's kit check
		want       string
	}{{0, 1, "ok SKIPPED"}, {1, 0, "SKIPPED ok"}, {1, 1, "FAIL FAIL"}} {
		fl.f.Box("192.0.2.10").KitCheck, fl.f.Box("192.0.2.30").KitCheck = map[string]int{"app-kit": c.hub}, map[string]int{"app-kit": c.relay}
		lines, _ := fl.a.Check(ctx, "acme")
		var got []string
		for _, l := range lines {
			if strings.Contains(l.What, ": kit app-kit") {
				got = append(got, l.Verdict)
			}
		}
		if strings.Join(got, " ") != c.want {
			t.Errorf("hub %d, relay %d: %v", c.hub, c.relay, lines)
		}
	}
	must(t, fl.a.Remove(ctx, "acme", "relay", "r1"))
	add()
	must(t, fl.a.Remove(ctx, "acme", "relay", "r1"))
	must(t, fl.a.Reconfigure(ctx, "acme", nil))
	if fl.outputs("acme", appRef)["install_id"] != app {
		t.Error("the app was made again")
	}
}

// SSH sources changed since the last apply: a restore still lifts and makes every box again, on the
// new ones.
func TestARestoreAfterTheSSHSourcesChanged(t *testing.T) {
	t.Parallel()
	fl := newSplit(t)
	ctx := context.Background()
	must(t, fl.createSplit("acme"))
	fl.armBackups()
	must(t, fl.a.Backup(ctx, []string{"acme"}, BackupOpts{}))
	fl.keys("", "acme", "hub=local", "app=far")
	fl.with(env.Values{"SSH_SOURCES": "192.0.2.0/25", "SSH_SOURCES_FAR": "198.51.100.0/25"})
	must(t, fl.a.Restore(ctx, "acme", RestoreOpts{}))
	fl.keys("restore", "acme", "hub=local", "app=far")
	fl.places("restored", "yonder", "192.0.2.0/25", "198.51.100.0/25")
	// Those the state holds and the record does not: an apply that failed after giving them.
	d := fl.dep("acme")
	d.Units["app"].Settings["ssh_sources"] = []any{"203.0.113.0/24"}
	must(t, fl.a.PutDeployment(ctx, d))
	must(t, fl.a.Restore(ctx, "acme", RestoreOpts{}))
	fl.keys("restore again", "acme", "hub=local", "app=far")
	fl.places("restored again", "yonder", "192.0.2.0/25", "198.51.100.0/25")
}

// A key a later unit's product needs of .env is asked for before the first unit is made or changed.
func TestAProductsMissingKeyIsRefusedBeforeTheFirstUnit(t *testing.T) {
	t.Parallel()
	fl := newSplit(t)
	ctx := context.Background()
	must(t, fl.createSplit("acme"))
	fl.armBackups()
	desc := filepath.Join(fl.rel.products, "beta", "stowage-deploy.yaml")
	writeFile(t, desc, mustRead(t, desc)+"\nenv:\n  BETA_TOKEN: { var: beta_token, secret: true, description: a token }\n")
	for _, p := range []string{"alpha", "beta"} {
		fl.rel.publish(p, "2026.12.4")
		must(t, fl.a.Pin(ctx, p, "2026.12.4", PinOpts{}))
	}
	want := "/app: .env lacks BETA_TOKEN (product beta)"
	unchanged := func(what string) {
		t.Helper()
		if d := fl.dep("acme"); d.Units["hub"].Settings["power"] == "off" || d.Restore != nil || d.Units["hub"].Settings["secret_inputs_version"] != nil {
			t.Errorf("%s: the hub changed before the refusal: %+v", what, d.Units["hub"].Instance)
		}
	}
	refused(t, "create", fl.createSplit("other"), want)
	if _, err := fl.a.Deployment(ctx, "other"); err == nil {
		t.Error("a refused create is recorded")
	}
	refused(t, "upgrade", fl.a.Upgrade(ctx, []string{"acme"}, UpgradeOpts{NoBackup: true}), want)
	if v := fl.dep("acme").Units["hub"].Pin.Version; v == "2026.12.4" {
		t.Error("the hub upgraded before the refusal")
	}
	fl.with(env.Values{"BETA_TOKEN": "bt-1234567890"})
	must(t, fl.a.Upgrade(ctx, []string{"acme"}, UpgradeOpts{NoBackup: true}))
	must(t, fl.a.Backup(ctx, []string{"acme"}, BackupOpts{}))
	fl.with(nil)
	before := len(fl.units)
	for name, run := range map[string]func() error{
		"reconfigure": func() error { return fl.a.Reconfigure(ctx, "acme", nil) },
		"stop":        func() error { return fl.a.Power(ctx, "acme", "off") },
		"credentials": func() error { return fl.a.Credentials(ctx, []string{"acme"}, false) },
		"restore":     func() error { return fl.a.Restore(ctx, "acme", RestoreOpts{}) },
	} {
		refused(t, name, run(), want)
		unchanged(name)
	}
	d := fl.dep("acme")
	for _, ref := range []model.Ref{hubRef, appRef} {
		i, _ := d.Get(ref)
		i.Pin, i.Applied, i.Carried = nil, false, true
	}
	must(t, fl.a.PutDeployment(ctx, d))
	refused(t, "adopt", fl.a.Adopt(ctx, "acme", nil), want)
	for _, o := range fl.units[before:] {
		for _, argv := range o.Ran() {
			if len(argv) > 0 && (argv[0] == "plan" || argv[0] == "apply") {
				t.Errorf("%s: %v before the refusal", o.Name(), argv)
			}
		}
	}
}

// Units begun by separate commands in one wrong location are corrected together: neither add is
// refused for the other's.
func TestTwoUnitsBegunInOneWrongPlaceAreMovedTogether(t *testing.T) {
	t.Parallel()
	fl := newSplit(t)
	ctx := context.Background()
	stack := filepath.Join(fl.home, "stacks", "split.yaml")
	split := mustRead(t, stack)
	at := func(location string) {
		t.Helper()
		writeFile(t, stack, strings.Replace(split, "far, location: beyond", "far, location: "+location, 1))
	}
	root := filepath.Join(fl.rel.products, "alpha", "far", "main.tf")
	writeFile(t, root, mustRead(t, root)+"\nresource \"terraform_data\" \"pool\" {\n  lifecycle {\n    precondition {\n      condition     = var.region != \"yonder\"\n      error_message = \"no pool yonder\"\n    }\n  }\n}\n")
	must(t, fl.createSplit("acme"))
	add := func(name string) error {
		return fl.a.Add(ctx, "acme", "relay", name, CreateOpts{Options: Given{"size": {"small"}}})
	}
	at("yonder")
	refused(t, "r1", add("r1"), "its plan failed")
	refused(t, "r2", add("r2"), "its plan failed")
	at("bejond")
	refused(t, "a location there is not", add("r2"), "acme/relay.r1, on far: location bejond")
	at("beyond")
	must(t, add("r2"))
	for _, n := range []string{"r1", "r2"} {
		if i, _ := fl.dep("acme").Get(model.Ref{Unit: "relay", Name: n}); i == nil || i.Location != "beyond" || !i.Applied {
			t.Errorf("%s: %+v", n, i)
		}
	}
}

// A state that holds data sources alone holds nothing made.
func TestADataSourceIsNothingMade(t *testing.T) {
	t.Parallel()
	for addr, want := range map[string]bool{
		"data.a.b": true, "module.m.data.a.b": true, `module.m["x.y]"].module.data[0].data.a.b[0]`: true,
		"a.data": false, "module.data.a.b": false, `module.m["data.x"].a.b`: false, "a.b": false,
	} {
		if got := nothingMade([]string{"data.z.z", addr}); got != want {
			t.Errorf("%s: %v", addr, got)
		}
	}
	if !nothingMade(nil) {
		t.Error("no address")
	}
}

// A cloud's own SSH sources beside another cloud's address: the address key is the fix, never the
// address added to the sources.
func TestACloudsSourcesAreCheckedAgainstTheAddressItSees(t *testing.T) {
	t.Parallel()
	fl := newSplit(t)
	fl.with(env.Values{"PUBLIC_ADDRESS": "192.0.2.7", "PUBLIC_ADDRESS_FAR": ""})
	err := fl.createSplit("acme")
	refused(t, "a fixed address", err, "this machine is at 192.0.2.7 (PUBLIC_ADDRESS), which SSH_SOURCES_FAR", "Set PUBLIC_ADDRESS_FAR in .env")
	if strings.Contains(err.Error(), "Add 192.0.2.7") {
		t.Errorf("its address to be added: %v", err)
	}
	fl.with(env.Values{"PUBLIC_ADDRESS": "lookup", "PUBLIC_ADDRESS_FAR": ""})
	refused(t, "looked up", fl.createSplit("acme"), "Add 192.0.2.7/32 to SSH_SOURCES_FAR in .env")
}

// The refusal of an address the sources do not admit names the keys in use, and as its fix the address
// or the sources, by the key that changes this cloud's boxes alone once the cloud has one of its own.
func TestTheRefusalOfAnAddressNamesTheRightKey(t *testing.T) {
	t.Parallel()
	home, rel := operatorDir(t)
	a := load(t, home, rel)
	a.Here = func(context.Context) string { return "203.0.113.9" }
	const set, seen = " in .env to this machine's address as the boxes", "If they do see it at 203.0.113.9, add 203.0.113.9/32 to "
	for _, c := range []struct {
		what, cloud string
		env         env.Values
		want        []string
		not         string
	}{
		{"plain, private sources, looked up", "local", env.Values{"SSH_SOURCES": "10.0.0.0/8,fd00::/16", "PUBLIC_ADDRESS": "lookup"},
			[]string{"203.0.113.9 (PUBLIC_ADDRESS=lookup), which SSH_SOURCES (", ". Set PUBLIC_ADDRESS_LOCAL" + set + " on local see it: SSH_SOURCES admits private addresses alone", seen + "SSH_SOURCES in .env (beside"}, "Add 203"},
		{"an overlay's sources, looked up", "local", env.Values{"SSH_SOURCES": "100.64.0.0/10", "PUBLIC_ADDRESS": "lookup"}, []string{". Set PUBLIC_ADDRESS_LOCAL" + set}, "Add 203"},
		{"a public one among them, looked up", "local", env.Values{"SSH_SOURCES": "10.0.0.0/8,198.51.100.0/24", "PUBLIC_ADDRESS": "lookup"}, []string{". Add 203.0.113.9/32 to SSH_SOURCES in .env (beside"}, "Set"},
		{"plain, private sources, written", "local", env.Values{"SSH_SOURCES": "10.0.0.0/8", "PUBLIC_ADDRESS": "192.168.1.2"}, []string{"192.168.1.2 (PUBLIC_ADDRESS), which", ". Add 192.168.1.2/32 to SSH_SOURCES in .env"}, "Set"},
		{"IPv6, written", "local", env.Values{"SSH_SOURCES": "2001:db8:1::/48", "PUBLIC_ADDRESS": "2001:db8::1"}, []string{". Add 2001:db8::1/128 to SSH_SOURCES in .env"}, "Set"},
		{"own sources, private, the plain lookup", "far", env.Values{"SSH_SOURCES_FAR": "10.0.0.0/8", "PUBLIC_ADDRESS": "lookup"},
			[]string{"(PUBLIC_ADDRESS=lookup), which SSH_SOURCES_FAR (", ". Add 203.0.113.9/32 to SSH_SOURCES_FAR in .env"}, "Set"}, // it sees the public one
		{"own sources, public, the plain lookup", "far", env.Values{"SSH_SOURCES_FAR": "198.51.100.0/24", "PUBLIC_ADDRESS": "lookup"}, []string{". Add 203.0.113.9/32 to SSH_SOURCES_FAR in .env (beside"}, "Set"},
		{"own sources, the plain address written", "far", env.Values{"SSH_SOURCES_FAR": "198.51.100.0/24", "PUBLIC_ADDRESS": "10.0.0.7"}, []string{"10.0.0.7 (PUBLIC_ADDRESS), which SSH_SOURCES_FAR", ". Set PUBLIC_ADDRESS_FAR" + set + " on far see it, or to lookup"}, "dd 10.0.0.7"},
		{"the same, on premise", "local", env.Values{"SSH_SOURCES_LOCAL": "10.1.0.0/16", "PUBLIC_ADDRESS": "198.51.100.7"}, []string{". Set PUBLIC_ADDRESS_LOCAL" + set + " on local see it"}, "or to lookup"},
		{"the plain sources, own address", "far", env.Values{"SSH_SOURCES": "192.0.2.0/24", "PUBLIC_ADDRESS": "192.0.2.7", "PUBLIC_ADDRESS_FAR": "198.51.100.7"},
			[]string{"198.51.100.7 (PUBLIC_ADDRESS_FAR), which SSH_SOURCES (", ". Add 198.51.100.7/32 to SSH_SOURCES_FAR in .env, with those of SSH_SOURCES the boxes on far are to admit"}, "Set"},
		{"the plain sources, private, own lookup", "far", env.Values{"SSH_SOURCES": "10.0.0.0/8", "PUBLIC_ADDRESS": "10.0.0.7", "PUBLIC_ADDRESS_FAR": "lookup"},
			[]string{"(PUBLIC_ADDRESS_FAR=lookup), which SSH_SOURCES (", ". Add 203.0.113.9/32 to SSH_SOURCES_FAR in .env, with those of SSH_SOURCES"}, "Set"},
		{"both its own", "far", env.Values{"SSH_SOURCES_FAR": "198.51.100.0/24", "PUBLIC_ADDRESS_FAR": "198.18.0.1"}, []string{"198.18.0.1 (PUBLIC_ADDRESS_FAR), which SSH_SOURCES_FAR", ". Add 198.18.0.1/32 to SSH_SOURCES_FAR in .env (beside"}, "Set"},
	} {
		a.Env = c.env
		err := a.newPreflight().check(context.Background(), c.cloud)
		refused(t, c.what, err, c.want...)
		if err != nil && strings.Contains(err.Error(), c.not) {
			t.Errorf("%s: %v, with %q", c.what, err, c.not)
		}
	}
}

// Boxes on another cloud than PROVIDER's given the plain SSH sources: said once a command, whichever
// cloud was checked first; not when the cloud has its own. warnf is this package's: not parallel.
func TestThePlainSourcesOnAnotherCloudAreSaid(t *testing.T) {
	fl := newSplit(t)
	var said []string
	warnf = func(f string, a ...any) { said = append(said, fmt.Sprintf(f, a...)) }
	t.Cleanup(func() { warnf = ui.Warn })
	check := func(change env.Values) []string {
		said = nil
		p := fl.with(change).newPreflight()
		for _, c := range []string{"local", "far", "far"} {
			must(t, p.check(context.Background(), c))
		}
		return said
	}
	if got := check(nil); len(got) != 0 {
		t.Errorf("its own sources: %v", got)
	}
	got := check(env.Values{"SSH_SOURCES_FAR": "", "PUBLIC_ADDRESS_FAR": ""})
	if len(got) != 1 || !strings.Contains(got[0], "the boxes on far admit SSH_SOURCES (192.0.2.0/24): SSH_SOURCES_FAR gives them their own") {
		t.Errorf("the plain sources: %v", got)
	}
}

// PROVIDER changed after a create: each unit stays on the cloud it is recorded on, the stack saying
// nothing of the hub's; a new unit the stack gives no cloud goes on the new one.
func TestPROVIDERChangedAfterACreate(t *testing.T) {
	t.Parallel()
	fl := newSplit(t)
	ctx := context.Background()
	must(t, fl.createSplit("acme"))
	fl.keys("create", "acme", "hub=local", "app=far")
	moved := env.Values{"PROVIDER": fartest.Name}
	must(t, fl.with(moved).Reconfigure(ctx, "acme", nil))
	fl.keys("reconfigure", "acme", "hub=local", "app=far")
	if i, _ := fl.dep("acme").Get(hubRef); i.Cloud != "local" || !sameJSON(i.Settings["ssh_sources"], []string{"192.0.2.0/24"}) {
		t.Errorf("the hub is on %s with %v", i.Cloud, i.Settings["ssh_sources"])
	}
	stack := filepath.Join(fl.home, "stacks", "split.yaml")
	writeFile(t, stack, strings.Replace(mustRead(t, stack), "repeated: true, cloud: far, location: beyond", "repeated: true", 1))
	moved[localtest.Key] = ""
	must(t, fl.with(moved).Add(ctx, "acme", "relay", "r1", CreateOpts{Location: "beyond", Options: Given{"size": {"small"}}}))
	if i, _ := fl.dep("acme").Get(relayRef); i.Cloud != "far" || i.Location != "beyond" {
		t.Errorf("the relay is on %s in %s", i.Cloud, i.Location)
	}
	refused(t, "a reconfigure without the hub's key", fl.a.Reconfigure(ctx, "acme", nil), "acme/hub: .env lacks LOCAL_KEY (cloud local)")
}

// A stack that places a unit elsewhere than it is recorded is refused by every command that applies
// the deployment, before any unit is planned, naming both places and the commands that move it; a
// remove takes the record's place, so those commands do move it.
func TestAStackThatMovesAUnitIsRefused(t *testing.T) {
	t.Parallel()
	fl := newSplit(t)
	ctx := context.Background()
	must(t, fl.createSplit("acme"))
	fl.keys("create", "acme", "hub=local", "app=far")
	stack := filepath.Join(fl.home, "stacks", "split.yaml")
	split := mustRead(t, stack)
	writeFile(t, stack, strings.Replace(split, "optional: true, cloud: far", "optional: true, cloud: local, location: there", 1))
	want := "acme/app: units.app in stacks/split.yaml says cloud local, location there, and the unit is on far in yonder: a unit stays where it is made; " +
		"set its cloud back to far and its location back to yonder or take the key out of the stack (to make it again there: docs/stack.md, To make a unit again)"
	fl.rel.publish("alpha", "2026.12.4")
	must(t, fl.a.Pin(ctx, "alpha", "2026.12.4", PinOpts{}))
	for name, run := range map[string]func() error{
		"create":      func() error { return fl.createSplit("acme") },
		"add":         func() error { return fl.a.Add(ctx, "acme", "relay", "r1", CreateOpts{}) },
		"reconfigure": func() error { return fl.a.Reconfigure(ctx, "acme", nil) },
		"stop":        func() error { return fl.a.Power(ctx, "acme", "off") },
		"credentials": func() error { return fl.a.Credentials(ctx, []string{"acme"}, false) },
		"upgrade":     func() error { return fl.a.Upgrade(ctx, []string{"acme"}, UpgradeOpts{NoBackup: true}) },
	} {
		refused(t, name, run(), want)
		fl.keys(name, "acme") // nothing run
	}
	refused(t, "tf", fl.a.Tofu(ctx, "acme", []string{"app", "plan"}), want)
	fl.keys("tf", "acme", "app=far")
	fl.armBackups()
	must(t, fl.a.Backup(ctx, []string{"acme"}, BackupOpts{}))
	fl.keys("backup", "acme", "hub=", "app=")
	refused(t, "restore", fl.a.Restore(ctx, "acme", RestoreOpts{}), want)
	fl.keys("restore", "acme")
	// The hint, as it is written.
	must(t, fl.noLocal().Remove(ctx, "acme", "app", ""))
	fl.keys("the hint's remove", "acme", "hub=", "app=far")
	must(t, fl.noFar().Add(ctx, "acme", "app", "", CreateOpts{}))
	if i, _ := fl.dep("acme").Get(appRef); i.Cloud != "local" || i.Location != "there" {
		t.Errorf("moved to %s in %s", i.Cloud, i.Location)
	}
	// The stack naming the record's place, or nothing, conflicts with nothing.
	fl.keys("moved", "acme", "hub=local", "app=local")
	writeFile(t, stack, strings.Replace(split, "optional: true, cloud: far", "optional: true", 1))
	must(t, fl.noFar().Reconfigure(ctx, "acme", nil))
	fl.keys("a stack that says nothing", "acme", "hub=local", "app=local")
}

// --all finishes over deployments of several clouds, each with its own keys.
func TestAllRunsOverDeploymentsOfSeveralClouds(t *testing.T) {
	t.Parallel()
	fl := newSplit(t)
	ctx := context.Background()
	must(t, fl.a.Create(ctx, "home", CreateOpts{Stack: "split", Options: Given{"size": {"small"}}}))
	must(t, fl.with(env.Values{"PROVIDER": fartest.Name}).Create(ctx, "away", CreateOpts{Stack: "split", Options: Given{"size": {"small"}}}))
	fl.keys("create", "home", "hub=local")
	fl.keys("create", "away", "hub=far")
	fl.with(nil)
	fl.armBackups()
	must(t, fl.noKey().Backup(ctx, nil, BackupOpts{All: true}))
	fl.keys("backup", "home", "hub=")
	fl.keys("backup", "away", "hub=")
	fl.rel.publish("alpha", "2026.12.4")
	must(t, fl.a.Pin(ctx, "alpha", "2026.12.4", PinOpts{}))
	fl.with(nil)
	must(t, fl.a.Upgrade(ctx, nil, UpgradeOpts{All: true, NoBackup: true}))
	must(t, fl.a.Credentials(ctx, nil, true))
	fl.keys("upgrade, credentials", "home", "hub=local")
	fl.keys("upgrade, credentials", "away", "hub=far")
	for slug, from := range map[string]string{"home": "192.0.2.0/24", "away": "198.51.100.0/24"} {
		if i, _ := fl.dep(slug).Get(hubRef); i.Pin.Version != "2026.12.4" || !sameJSON(i.Settings["ssh_sources"], []string{from}) {
			t.Errorf("%s: at %s with %v", slug, i.Pin.Version, i.Settings["ssh_sources"])
		}
	}
}

// A record of an earlier format, one cloud for the deployment, is run as before.
func TestARecordOfOneCloudRunsAsBefore(t *testing.T) {
	t.Parallel()
	fl := newFlows(t) // neither the far cloud's key nor its sources
	ctx := context.Background()
	fl.createPair("acme")
	for _, format := range []string{"2", "3"} {
		raw, err := fl.a.Store.Get(ctx, fl.a.Layout.Deployment("acme"))
		must(t, err)
		s := strings.Replace(string(raw), `"format": 4,`, `"format": `+format+`, "cloud": "local", "location": "here",`, 1)
		for _, k := range []string{"      \"cloud\": \"local\",\n", "      \"location\": \"here\",\n"} {
			s = strings.ReplaceAll(s, k, "")
		}
		if strings.Count(s, `"cloud"`) != 1 {
			t.Fatalf("not a record of format %s:\n%s", format, s)
		}
		must(t, fl.a.Store.Put(ctx, fl.a.Layout.Deployment("acme"), []byte(s)))
		must(t, fl.a.Power(ctx, "acme", "off"))
		must(t, fl.a.Power(ctx, "acme", "on"))
	}
	fl.keys("run", "acme", "hub=local", "app=local")
}

// .env's sources and addresses for one cloud: validated at load as the plain ones, each named by
// its own key; a cloud there is not is refused, naming those there are.
func TestTheKeysOfOneCloudAreCheckedAtLoad(t *testing.T) {
	t.Parallel()
	home, _ := operatorDir(t)
	path := filepath.Join(home, ".env")
	base := mustRead(t, path)
	for line, want := range map[string]string{
		"SSH_SOURCES_FAR=192.0.2.0/24,10.0.0.1/8": "SSH_SOURCES_FAR: 10.0.0.1/8 is not written masked",
		"SSH_SOURCES_FAR=192.0.2.0/24":            "",
		"SSH_SOURCES_FAR=":                        "",
		"PUBLIC_ADDRESS_VSPHERE=here":             `PUBLIC_ADDRESS_VSPHERE: "here" is not an address`,
		"PUBLIC_ADDRESS_VSPHERE=192.0.2.7":        "",
		"SSH_SOURCES_MARS=192.0.2.0/24":           ".env: SSH_SOURCES_MARS names no cloud there is: SSH_SOURCES_FAR, SSH_SOURCES_LOCAL, SSH_SOURCES_SCALEWAY, SSH_SOURCES_TRUENAS, SSH_SOURCES_VSPHERE",
		"PUBLIC_ADDRESS_far=192.0.2.7":            ".env: PUBLIC_ADDRESS_far names no cloud there is: PUBLIC_ADDRESS_FAR, ",
		"SSH_SOURCES_=192.0.2.0/24":               ".env: SSH_SOURCES_ names no cloud",
	} {
		writeFile(t, path, base+line+"\n")
		if _, err := Load(home, ""); want == "" && err != nil || want != "" && (err == nil || !strings.Contains(err.Error(), want)) {
			t.Errorf("%s: %v, want %q", line, err, want)
		}
	}
}

// doctor checks the keys and the access of PROVIDER's cloud and of each a deployment uses, and
// names the deployments one is for; create's leaves what a cloud lacks to the create.
func TestDoctorChecksEachCloudInUse(t *testing.T) {
	t.Parallel()
	fl := newSplit(t)
	ctx := context.Background()
	run := func(o DoctorOpts) map[string]Check {
		out := map[string]Check{}
		for _, c := range Doctor(ctx, fl.home, fl.a.Cache, func(string, string) (*App, error) { return fl.a, nil }, o) {
			c.Warn = out[c.Name].Warn + c.Warn // SSH_SOURCES is checked once per address
			out[c.Name] = c
		}
		return out
	}
	in := DoctorOpts{Clouds: true}
	// far is named by a stack alone: checked, and what it lacks is a warning.
	if got := run(in); got[".env"].Detail != "the tool's, the store's, far's (stacks/split.yaml) and local's (PROVIDER) keys" || got[".env"].Warn != "" || got["SSH_SOURCES_FAR"].Detail != "on far: this machine admitted (198.51.100.7)" {
		t.Errorf("a stack on far: %+v", got)
	}
	fl.with(env.Values{"PUBLIC_ADDRESS_FAR": "203.0.113.9"})
	if c := run(in)["SSH_SOURCES_FAR"]; c.Err != nil || c.Detail != "on far: no unit there yet" || !strings.Contains(c.Warn, "Add 203.0.113.9/32 to SSH_SOURCES_FAR") {
		t.Errorf("a stack on far, this machine not admitted: %+v", c)
	}
	fl.noFar()
	if got := run(in); got[".env"].Err != nil || got[".env"].Detail != "the tool's, the store's and local's (PROVIDER) keys" || got["SSH_SOURCES_FAR"].Name != "" ||
		got[".env"].Warn != "stacks/split.yaml: .env lacks FAR_KEY (cloud far): a create there is refused" {
		t.Errorf("a stack on far, its key missing: %+v", got)
	}
	bad := filepath.Join(fl.home, "stacks", "bad.yaml")
	writeFile(t, bad, "format: 9\n")
	if c := run(in)[".env"]; c.Err != nil || !strings.Contains(c.Warn, "; not read for the clouds it names: ") || !strings.Contains(c.Warn, "bad.yaml") {
		t.Errorf("a stack that does not read: %+v", c)
	}
	must(t, os.Remove(bad))
	fl.with(nil)
	d := deployment(t, fl.a, nil)
	d.Units["app"].Cloud = "far"
	must(t, fl.a.PutDeployment(ctx, d))
	got := run(in)
	if got[".env"].Detail != "the tool's, the store's, far's (acme) and local's (PROVIDER) keys" || got["SSH_SOURCES"].Detail != "on local: this machine admitted (lookup)" || got["SSH_SOURCES_FAR"].Detail != "on far: this machine admitted (198.51.100.7)" {
		t.Errorf("both: %+v", got)
	}
	if w := got["SSH_SOURCES"].Warn; w != "" {
		t.Errorf("warned with far's own sources: %s", w)
	}
	own := fl.a.Env.Get("SSH_SOURCES_FAR")
	fl.with(env.Values{"SSH_SOURCES_FAR": "", "SSH_SOURCES": "192.0.2.0/24,198.51.100.0/24"})
	if w := run(in)["SSH_SOURCES"].Warn; w != "the boxes on far and local all admit SSH_SOURCES: SSH_SOURCES_FAR or SSH_SOURCES_LOCAL gives one cloud its own (and PUBLIC_ADDRESS_<CLOUD> this machine's address as its boxes see it)" {
		t.Errorf("far falling back to the plain sources: %q", w)
	}
	// Every unit on far, none on PROVIDER's cloud: SSH_SOURCES is PROVIDER's all the same.
	d.Units["hub"].Cloud = "far"
	must(t, fl.a.PutDeployment(ctx, d))
	if w := run(in)["SSH_SOURCES"].Warn; !strings.HasPrefix(w, "the boxes on far and local all admit SSH_SOURCES") {
		t.Errorf("units on far alone falling back to the plain sources: %q", w)
	}
	d.Units["hub"].Cloud = "local"
	must(t, fl.a.PutDeployment(ctx, d))
	fl.with(env.Values{"SSH_SOURCES_FAR": "", "PUBLIC_ADDRESS_FAR": ""})
	if d := run(in)["SSH_SOURCES"].Detail; d != "on far and local: this machine admitted (lookup)" {
		t.Errorf("one pair of keys for both: %q", d)
	}
	fl.with(env.Values{"PUBLIC_ADDRESS_FAR": "none"})
	if d := run(in)["SSH_SOURCES_FAR"].Detail; d != "on far: not checked, PUBLIC_ADDRESS_FAR=none" {
		t.Errorf("an address not checked: %q", d)
	}
	fl.with(env.Values{"SSH_SOURCES_FAR": own})
	fl.with(env.Values{localtest.Key: "", fartest.Key: "", "PUBLIC_ADDRESS_FAR": "203.0.113.9", "SSH_SOURCES": "203.0.113.0/24"})
	got = run(in)
	refused(t, "keys", got[".env"].Err, ".env lacks LOCAL_KEY (PROVIDER=local)", "acme: .env lacks FAR_KEY (cloud far)")
	refused(t, "far's sources", got["SSH_SOURCES_FAR"].Err, "on far: this machine is at", "Add 203.0.113.9/32 to SSH_SOURCES_FAR")
	refused(t, "PROVIDER's sources", got["SSH_SOURCES"].Err, "on local: this machine is at", "Add 192.0.2.7/32 to SSH_SOURCES in .env")
	if got["store"].Name == "" {
		t.Error("the other checks not run")
	}
	got = run(DoctorOpts{})
	if c := got[".env"]; c.Err != nil || c.Detail != "the tool's and the store's keys" || got["SSH_SOURCES"].Name != "" {
		t.Errorf("a create's: %+v", got)
	}
}

// pin mirrors the providers of every cloud the product may run on here: PROVIDER's, those the
// stacks name for it, those its recorded units are on; none in a directory init makes.
func TestTheCloudsAProductMayRunOn(t *testing.T) {
	t.Parallel()
	home, rel := operatorDir(t)
	a := load(t, home, rel)
	ctx := context.Background()
	for product, want := range map[string]string{"alpha": "far,local", "beta": "far,local", "gamma": "local", "": "far,local"} {
		if got, err := a.cloudsOf(ctx, product); err != nil || strings.Join(got, ",") != want {
			t.Errorf("%q: %q %v, want %s", product, got, err, want)
		}
	}
	must(t, os.Remove(filepath.Join(home, "stacks", "split.yaml")))
	d := deployment(t, a, nil)
	d.Units["app"].Cloud = "far"
	must(t, a.PutDeployment(ctx, d))
	for product, want := range map[string]string{"alpha": "local", "beta": "far,local"} {
		if got, err := a.cloudsOf(ctx, product); err != nil || strings.Join(got, ",") != want {
			t.Errorf("%s, by its records: %q %v, want %s", product, got, err, want)
		}
	}
	writeFile(t, filepath.Join(home, "stacks", "bad.yaml"), "format: 9\n")
	if got, err := a.cloudsOf(ctx, "beta"); err == nil || strings.Join(got, ",") != "far,local" {
		t.Errorf("a stack that does not read: %q %v", got, err)
	}
	a.Provider = ""
	if got, err := a.cloudsOf(ctx, "beta"); err != nil || len(got) != 0 {
		t.Errorf("in a new directory: %q %v", got, err)
	}
}

// noMirror is a release page that answers nothing.
type noMirror struct{}

func (noMirror) Asset(ctx context.Context, repo, tag, name string) ([]byte, error) {
	return nil, errors.New("asked of the mirror")
}
func (noMirror) File(ctx context.Context, repo, tag, path string) ([]byte, error) {
	return nil, errors.New("asked of the mirror")
}

// pin mirrors for each of those clouds: the providers of a far root are fetched while a stack puts
// the product there, and not once none does.
func TestAPinMirrorsForEveryCloudItsProductRunsOn(t *testing.T) {
	t.Parallel()
	home, rel := operatorDir(t)
	root := filepath.Join(rel.products, "alpha", "far", "main.tf")
	writeFile(t, root, mustRead(t, root)+"\nterraform {\n  required_providers {\n    stowage = { source = \"norvexlabs/stowage\", version = \"0.22.0\" }\n  }\n}\n")
	rel.publish("alpha", "2026.12.4")
	a := load(t, home, rel)
	a.Mirror.Fetch = noMirror{}
	ctx, pin := context.Background(), mustRead(t, model.PinPath(home, "alpha"))
	refused(t, "a stack on far", a.Pin(ctx, "alpha", "2026.12.4", PinOpts{}), "asked of the mirror")
	if mustRead(t, model.PinPath(home, "alpha")) != pin {
		t.Error("pinned without its providers")
	}
	must(t, os.Remove(filepath.Join(home, "stacks", "split.yaml")))
	must(t, a.Pin(ctx, "alpha", "2026.12.4", PinOpts{}))
}

// A unit's cloud is given the account variables of its own name: one both clouds have is each
// one's own, one the other alone has is not given.
func TestAUnitIsGivenItsOwnCloudsVariablesAlone(t *testing.T) {
	t.Parallel()
	home, rel := operatorDir(t)
	a := load(t, home, rel)
	a.Env[fartest.Key], a.Env["SSH_SOURCES_FAR"] = farKey, "198.51.100.0/24"
	ctx := context.Background()
	d := deployment(t, a, nil)
	d.Units["app"].Cloud, d.Units["app"].Location = "far", "beyond"
	s, err := a.Stack("pair")
	must(t, err)
	want := map[string]map[string]any{
		"hub": {"bucket": "local-disks", "far_account": nil, "zone": "here", "ssh_sources": []string{"192.0.2.0/24"}},
		"app": {"bucket": "far-disks", "far_account": "far-account", "zone": "beyond", "ssh_sources": []string{"198.51.100.0/24"}},
	}
	for u, vars := range want {
		o, err := a.Open(ctx, d, s, model.Ref{Unit: u})
		must(t, err)
		in, err := a.Inputs(o, map[string]model.WiredValue{})
		must(t, err)
		for k, v := range vars {
			if !sameJSON(in[k].V, v) {
				t.Errorf("%s: %s is %v, want %v", u, k, in[k].V, v)
			}
		}
	}
	// Opened on its state alone, a unit plans nothing.
	o, err := a.openFor(ctx, d, s, appRef, opening{stateOnly: true})
	must(t, err)
	if _, err := o.Plan(unit.Inputs{}, unit.PlanOpts{}); err == nil || !strings.Contains(err.Error(), "opened on its state alone") {
		t.Errorf("planned: %v", err)
	}
}
