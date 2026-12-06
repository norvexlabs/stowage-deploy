package app

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/norvexlabs/stowage-deploy/internal/model"
)

func (fl *flows) createPair(slug string) {
	fl.t.Helper()
	if err := fl.a.Create(context.Background(), slug, CreateOpts{Stack: "pair", With: []string{"app"}, Options: Given{"size": {"small"}}}); err != nil {
		fl.t.Fatal(err)
	}
}

// opened is the units opened since mark, in order, each once.
func (fl *flows) openedSince(mark int) []string {
	fl.mu.Lock()
	defer fl.mu.Unlock()
	seen := map[string]bool{}
	var out []string
	for _, o := range fl.units[mark:] {
		if r := o.Ref.String(); !seen[r] {
			seen[r] = true
			out = append(out, r)
		}
	}
	return out
}

// stop goes in the reverse order, start in order; each power change gives the boxes the SSH
// sources they were last given (.env's moved on since), so it changes their servers alone; a
// start is done when every made box answers ready.
func TestStopAndStartGoUnitByUnit(t *testing.T) {
	t.Parallel()
	fl := newFlows(t)
	ctx := context.Background()
	fl.createPair("acme")
	fl.a.Env["SSH_SOURCES"] = "192.0.2.0/25"
	mark := len(fl.units)
	if err := fl.a.Power(ctx, "acme", "off"); err != nil {
		t.Fatal(err)
	}
	if got := fl.openedSince(mark); strings.Join(got, ",") != "app,hub" {
		t.Fatalf("stopped in the order %v", got)
	}
	d := fl.dep("acme")
	if d.Units["hub"].Settings["power"] != "off" || d.Units["app"].Settings["power"] != "off" {
		t.Fatalf("%v %v", d.Units["hub"].Settings, d.Units["app"].Settings)
	}
	fl.f.Box("192.0.2.10").Unready = 2
	mark = len(fl.units)
	if err := fl.a.Power(ctx, "acme", "on"); err != nil {
		t.Fatal(err)
	}
	if got := fl.openedSince(mark); strings.Join(got, ",") != "hub,app" {
		t.Fatalf("started in the order %v", got)
	}
	n := 0
	for _, c := range fl.f.Commands("192.0.2.10") {
		if c == "sudo alpha-stow health" {
			n++
		}
	}
	if n != 3 || fl.f.Box("192.0.2.10").Unready != 0 {
		t.Fatalf("health probed %d times", n)
	}
	if err := fl.a.Power(ctx, "acme", "on"); err != nil {
		t.Fatalf("on already: %v", err)
	}
}

// reconfigure gives a later secret: kept in its option's operator file (0600), marked given in the
// record (never its value), sealed with the operator's files; the unit applied with it, and the
// wired variable it held back given with it. .env's SSH sources are given and recorded.
func TestReconfigureGivesALaterSecretAndTheSSHSources(t *testing.T) {
	t.Parallel()
	fl := newFlows(t)
	ctx := context.Background()
	fl.createPair("acme")
	if v := fl.outputs("acme", model.Ref{Unit: "app"})["endpoint_taken"]; v != nil {
		t.Fatalf("the endpoint given before its key: %v", v)
	}
	key := filepath.Join(t.TempDir(), "k")
	writeFile(t, key, "ak-later-secret-0123\n")
	fl.a.Env["SSH_SOURCES"] = "192.0.2.0/25"
	if err := fl.a.Reconfigure(ctx, "acme", Given{"analyzer-key": {"@" + key}}); err != nil {
		t.Fatal(err)
	}
	d := fl.dep("acme")
	if strings.Join(d.Units["app"].Given, ",") != "analyzer_key" {
		t.Fatalf("given %v", d.Units["app"].Given)
	}
	if v := fl.outputs("acme", model.Ref{Unit: "app"})["endpoint_taken"]; v != "https://hub.acme.example/analyze" {
		t.Fatalf("endpoint %v", v)
	}
	if st, err := os.Stat(filepath.Join(fl.home, "secrets", "acme.analyzer-key")); err != nil || st.Mode().Perm() != 0o600 {
		t.Fatalf("its operator file: %v", err)
	}
	raw, _ := fl.a.Store.Get(ctx, fl.a.Layout.Deployment("acme"))
	if strings.Contains(string(raw), "ak-later-secret") {
		t.Fatal("the secret is in the record")
	}
	if src, _ := d.Units["hub"].Settings["ssh_sources"].([]any); len(src) != 1 || src[0] != "192.0.2.0/25" {
		t.Fatalf("sources %v", d.Units["hub"].Settings["ssh_sources"])
	}
	names, _ := fl.a.OperatorFiles(ctx)
	if !strings.Contains(strings.Join(names, ","), "secrets/acme.analyzer-key") {
		t.Fatalf("not among the sealed files: %v", names)
	}
}

// credentials raises secret_inputs_version, which the root's credentials depend on, on a unit
// powered off too (started for it, powered off again); a unit whose root takes none is left.
func TestCredentialsAreGivenAgain(t *testing.T) {
	t.Parallel()
	fl := newFlows(t)
	ctx := context.Background()
	fl.createPair("acme")
	before := fl.outputs("acme", model.Ref{Unit: "hub"})["credentials_id"]
	if err := fl.a.Power(ctx, "acme", "off"); err != nil {
		t.Fatal(err)
	}
	if err := fl.a.Credentials(ctx, nil, true); err != nil {
		t.Fatal(err)
	}
	d := fl.dep("acme")
	if v, _ := d.Units["hub"].Settings["secret_inputs_version"].(float64); v != 2 {
		t.Fatalf("version %v", d.Units["hub"].Settings["secret_inputs_version"])
	}
	if d.Units["hub"].Settings["power"] != "off" {
		t.Fatal("left powered on")
	}
	if after := fl.outputs("acme", model.Ref{Unit: "hub"})["credentials_id"]; after == before || after == nil {
		t.Fatalf("the credentials were not replaced: %v %v", before, after)
	}
	if _, ok := d.Units["app"].Settings["secret_inputs_version"]; ok {
		t.Fatal("a unit whose root takes no credential given them")
	}
}
