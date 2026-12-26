package stowagecli

import (
	"github.com/norvexlabs/stowage-deploy/internal/testutil"

	"context"
	"encoding/base64"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

const sum = "0123456789abcdef0123456789abcdef0123456789abcdef0123456789abcdef"

// fakeStowage is a stowage that records its arguments and Docker configuration under dir, and
// answers what $FAKE_OUT holds with the exit status $FAKE_EXIT (its error on standard error).
func fakeStowage(t *testing.T) (bin, dir string) {
	t.Helper()
	dir = t.TempDir()
	bin = filepath.Join(dir, "stowage")
	script := `#!/bin/sh
if [ "$1" = capabilities ]; then
  echo "$1" >> "` + dir + `/caps"
  case "$FAKE_CAPS" in
    old) echo 'stowage: unknown command "capabilities" for "stowage"' >&2; exit 1 ;;
    broken) echo "cannot read the configuration" >&2; exit 1 ;;
    "") printf '{"format":1,"stowage_version":"0.62.0","capabilities":["release-discovery"]}' ;;
    *) printf '%s' "$FAKE_CAPS" ;;
  esac
  exit 0
fi
printf '%s\n' "$@" > "` + dir + `/args"
if [ -n "$DOCKER_CONFIG" ]; then
  stat -c %a "$DOCKER_CONFIG" > "` + dir + `/mode"
  cat "$DOCKER_CONFIG/config.json" > "` + dir + `/config"
  echo "$DOCKER_CONFIG" > "` + dir + `/configdir"
fi
case "$1" in fetch) { [ "$FAKE_EXIT" = 0 ] || [ -n "$FAKE_MKDIR" ]; } && mkdir "$5" ;; esac
printf '%s' "$FAKE_OUT"
printf '%s\n' "${FAKE_ERR:-the reason; to go on: the fix}" >&2
exit "$FAKE_EXIT"
`
	if err := testutil.WriteExecutable(bin, []byte(script)); err != nil {
		t.Fatal(err)
	}
	return bin, dir
}

func answer(extra string) string {
	return `{"format":1,"name":"notes","release":{"version":"2.0.0","revision":3},"channel":"stable",` +
		`"signed_by":"sha256:` + sum + `","yanked":false` + extra + `}`
}

// resolve and fetch are run with every key, the channel and revision asked, the registry's CA and
// --json; the pull account reaches stowage in a Docker configuration of its own (0700, for the
// registry's host alone), never an argument, and removed after.
func TestStowageIsRunWithTheKeysAndThePullAccountOutOfItsArguments(t *testing.T) {
	bin, dir := fakeStowage(t)
	c := &CLI{Bin: bin, Keys: []string{"/k/a.pub", "/k/b.pub"}, CA: "/k/ca.pem", User: "puller", Pass: "s3cret-pass", TempDir: t.TempDir()}
	t.Setenv("FAKE_EXIT", "0")
	t.Setenv("FAKE_OUT", answer(`,"installer":"r.example/p/notes-installer@sha256:`+sum+`"`))
	r, err := c.Resolve(context.Background(), Want{Repo: "r.example:5000/p/notes-installer", Version: "2.0.0", Channel: "stable", Revision: 3})
	if err != nil || r.Installer != "r.example/p/notes-installer@sha256:"+sum || r.Release.Revision != 3 || r.SignedBy != "sha256:"+sum {
		t.Fatalf("%+v %v", r, err)
	}
	args, _ := os.ReadFile(filepath.Join(dir, "args"))
	want := "resolve\nr.example:5000/p/notes-installer\n2.0.0\n--channel\nstable\n--revision\n3\n--key\n/k/a.pub\n--key\n/k/b.pub\n--registry-ca\n/k/ca.pem\n--json\n"
	if string(args) != want {
		t.Fatalf("args:\n%s", args)
	}
	if strings.Contains(string(args), "s3cret") {
		t.Fatal("the password in the arguments")
	}
	mode, _ := os.ReadFile(filepath.Join(dir, "mode"))
	config, _ := os.ReadFile(filepath.Join(dir, "config"))
	auth := base64.StdEncoding.EncodeToString([]byte("puller:s3cret-pass"))
	if strings.TrimSpace(string(mode)) != "700" || string(config) != `{"auths":{"r.example:5000":{"auth":"`+auth+`"}}}` {
		t.Fatalf("%s %s", mode, config)
	}
	cd, _ := os.ReadFile(filepath.Join(dir, "configdir"))
	if _, err := os.Stat(strings.TrimSpace(string(cd))); err == nil {
		t.Fatal("the Docker configuration left behind")
	}

	t.Setenv("FAKE_OUT", answer(`,"opentofu":"r.example/p/notes-opentofu@sha256:`+sum+`","dir":"x"`))
	c.User = ""
	os.Remove(filepath.Join(dir, "config"))
	out := filepath.Join(t.TempDir(), "pkg")
	r, err = c.Fetch(context.Background(), Want{Repo: "r.example/p/notes-installer", Version: "2.0.0", AllowYanked: true}, out)
	if err != nil || r.OpenTofu != "r.example/p/notes-opentofu@sha256:"+sum {
		t.Fatalf("%+v %v", r, err)
	}
	args, _ = os.ReadFile(filepath.Join(dir, "args"))
	if string(args) != "fetch\nr.example/p/notes-installer\n2.0.0\nopentofu\n"+out+"\n--allow-yanked\n--key\n/k/a.pub\n--key\n/k/b.pub\n--registry-ca\n/k/ca.pem\n--json\n" {
		t.Fatalf("args:\n%s", args)
	}
	if _, err := os.Stat(filepath.Join(dir, "config")); err == nil {
		t.Fatal("a Docker configuration with no pull account")
	}
}

// A refusal (exit 3) is a Refused carrying stowage's reason and fix; a failure, an answer of
// another format, one for another release or without its digest are errors; no key is refused
// before stowage runs.
func TestStowagesRefusalsAndBadAnswers(t *testing.T) {
	bin, _ := fakeStowage(t)
	c := &CLI{Bin: bin, Keys: []string{"/k/a.pub"}}
	w := Want{Repo: "r.example/p/notes-installer", Version: "2.0.0"}
	inst := `,"installer":"r.example/p/notes-installer@sha256:` + sum + `"`
	for name, tc := range map[string]struct{ exit, out, want string }{
		"refused":     {"3", "", "refused it: the reason; to go on: the fix"},
		"failed":      {"1", "", "exit status 1: the reason"},
		"not json":    {"0", "x", "not JSON"},
		"format":      {"0", strings.Replace(answer(inst), `"format":1`, `"format":3`, 1), "answer format 3, this stowage-deploy reads formats 1 and 2"},
		"version":     {"0", strings.Replace(answer(inst), `"2.0.0"`, `"2.0.1"`, 1), "its answer names 2.0.1"},
		"signed by":   {"0", strings.Replace(answer(inst), `"sha256:`+sum+`","yanked"`, `"","yanked"`, 1), `signed by ""`},
		"no digest":   {"0", answer(""), "no installer by digest"},
		"no revision": {"0", strings.Replace(answer(inst), `"revision":3`, `"revision":0`, 1), "revision 0"},
	} {
		t.Setenv("FAKE_EXIT", tc.exit)
		t.Setenv("FAKE_OUT", tc.out)
		_, err := c.Resolve(context.Background(), w)
		if err == nil || !strings.Contains(err.Error(), tc.want) {
			t.Errorf("%s: %v", name, err)
		}
		var r *Refused
		if errors.As(err, &r) != (name == "refused") {
			t.Errorf("%s: refused %v", name, err)
		}
	}
	t.Setenv("FAKE_EXIT", "0")
	t.Setenv("FAKE_OUT", answer(inst))
	for name, w := range map[string]Want{
		"channel":  {Repo: w.Repo, Version: w.Version, Channel: "beta"},
		"revision": {Repo: w.Repo, Version: w.Version, Revision: 2},
	} {
		if _, err := c.Resolve(context.Background(), w); err == nil || !strings.Contains(err.Error(), "it gave revision 3 on stable") {
			t.Errorf("%s: %v", name, err)
		}
	}
	out := filepath.Join(t.TempDir(), "pkg")
	mine := t.TempDir() // a directory the caller holds: never removed
	os.WriteFile(filepath.Join(mine, "keep"), nil, 0o600)
	if _, err := c.Fetch(context.Background(), w, mine); err == nil || !strings.Contains(err.Error(), "no OpenTofu package by digest") {
		t.Fatalf("got %v", err)
	}
	if _, err := os.Stat(filepath.Join(mine, "keep")); err != nil {
		t.Fatal("a directory the fetch did not make was removed")
	}
	if _, err := c.Fetch(context.Background(), w, out); err == nil || !strings.Contains(err.Error(), "no OpenTofu package by digest") {
		t.Fatalf("got %v", err)
	}
	if _, err := os.Stat(out); err == nil {
		t.Fatal("a fetch refused left its directory")
	}
	t.Setenv("FAKE_OUT", strings.Replace(answer(""), `"format":1`, `"format":3`, 1))
	if _, err := c.Fetch(context.Background(), w, out); err == nil || !strings.Contains(err.Error(), "answer format 3") {
		t.Fatalf("got %v", err)
	}
	if _, err := os.Stat(out); err == nil {
		t.Fatal("a fetch whose answer was refused left its directory")
	}
	t.Setenv("FAKE_EXIT", "3")
	t.Setenv("FAKE_MKDIR", "1")
	var refused *Refused
	if _, err := c.Fetch(context.Background(), w, out); !errors.As(err, &refused) {
		t.Fatalf("got %v", err)
	}
	if _, err := os.Stat(out); err == nil {
		t.Fatal("a refused fetch left the directory it began")
	}
	if _, err := (&CLI{Bin: bin}).Resolve(context.Background(), w); !errors.Is(err, errNoKeys) {
		t.Fatalf("got %v", err)
	}
	if _, err := (&CLI{Bin: filepath.Join(t.TempDir(), "nostowage"), Keys: []string{"k"}}).Resolve(context.Background(), w); err == nil || !strings.Contains(err.Error(), "STOWAGE in .env") {
		t.Fatalf("got %v", err)
	}
}

// A workflow's identity among the release keys needs a stowage that takes one, asked before it is run;
// its releases' signed_by is the workflow's name.
func TestAWorkflowsIdentityIsAKey(t *testing.T) {
	bin, dir := fakeStowage(t)
	id := filepath.Join(dir, "workflow.json")
	if err := os.WriteFile(id, []byte(`{"kind":"github-workflow"}`), 0o600); err != nil {
		t.Fatal(err)
	}
	const san = "https://github.com/acme/notes/.github/workflows/release.yml@refs/tags/v{v}"
	signed := func(by string) string {
		return strings.Replace(answer(`,"installer":"r.example/p/notes-installer@sha256:`+sum+`"`), `"signed_by":"sha256:`+sum, `"signed_by":"`+by, 1)
	}
	t.Setenv("FAKE_EXIT", "0")
	t.Setenv("FAKE_OUT", signed(san))
	w := Want{Repo: "r.example/acme/notes-installer", Version: "2.0.0"}
	_, err := (&CLI{Bin: bin, Keys: []string{id}}).Resolve(context.Background(), w)
	if err == nil || !strings.Contains(err.Error(), "names no keyless-identity capability") || !strings.Contains(err.Error(), "0.76.0 or later") {
		t.Errorf("a stowage that takes no identity: %v", err)
	}
	if _, err := os.Stat(filepath.Join(dir, "args")); err == nil {
		t.Error("stowage was run on the release")
	}
	t.Setenv("FAKE_CAPS", `{"format":2,"capabilities":["keyless-identity","release-discovery"]}`)
	r, err := (&CLI{Bin: bin, Keys: []string{id}}).Resolve(context.Background(), w)
	if err != nil || r.SignedBy != san {
		t.Errorf("resolve: %+v, %v", r, err)
	}
	// PublicOnly gives stowage no identity; with none but identities, there is no trust to check with.
	public := w
	public.PublicOnly = true
	pub := filepath.Join(dir, "release.pub")
	if err := os.WriteFile(pub, []byte("a public key"), 0o600); err != nil {
		t.Fatal(err)
	}
	if _, err := (&CLI{Bin: bin, Keys: []string{id, pub}}).Resolve(context.Background(), public); err != nil {
		t.Error(err)
	}
	if args, err := os.ReadFile(filepath.Join(dir, "args")); err != nil || strings.Contains(string(args), id) || !strings.Contains(string(args), pub) {
		t.Errorf("the public keys alone: %q %v", args, err)
	}
	if _, err := (&CLI{Bin: bin, Keys: []string{id}}).Resolve(context.Background(), public); !errors.Is(err, errNoKeys) {
		t.Errorf("identities alone: %v", err)
	}
	t.Setenv("FAKE_OUT", signed(strings.Replace(san, "github.com/acme", "evil.example/acme", 1)))
	if _, err := (&CLI{Bin: bin, Keys: []string{id}}).Resolve(context.Background(), w); err == nil || !strings.Contains(err.Error(), "signed by \"https://evil.example") {
		t.Errorf("a signer that is neither a key nor a workflow: %v", err)
	}
}

// A stowage naming no release-discovery, or without the capabilities command, is refused before it
// is run for a release, naming the Stowage to install; the check runs once per CLI.
func TestAStowageWithoutReleaseDiscoveryIsRefused(t *testing.T) {
	for caps, want := range map[string]string{
		"old": "names no release-discovery capability (stowage capabilities): stowage-deploy needs Stowage 0.62.0 or later",
		`{"format":1,"stowage_version":"0.70.0","capabilities":["other"]}`: "names no release-discovery capability",
		`{"format":3,"capabilities":["release-discovery"]}`:                "answer format 3",
	} {
		bin, dir := fakeStowage(t)
		t.Setenv("FAKE_CAPS", caps)
		t.Setenv("FAKE_EXIT", "0")
		t.Setenv("FAKE_OUT", answer(`,"installer":"r.example/p/notes-installer@sha256:`+sum+`"`))
		c := &CLI{Bin: bin, Keys: []string{"/k/a.pub"}}
		if _, err := c.Resolve(context.Background(), Want{Repo: "r.example/p/notes-installer", Version: "2.0.0"}); err == nil || !strings.Contains(err.Error(), want) {
			t.Errorf("%s: %v", caps, err)
		}
		if _, err := os.Stat(filepath.Join(dir, "args")); err == nil {
			t.Errorf("%s: resolve was run", caps)
		}
	}
	bin, dir := fakeStowage(t)
	t.Setenv("FAKE_CAPS", "")
	c := &CLI{Bin: bin, Keys: []string{"/k/a.pub"}}
	for range 2 {
		if _, err := c.Resolve(context.Background(), Want{Repo: "r.example/p/notes-installer", Version: "2.0.0"}); err != nil {
			t.Fatal(err)
		}
	}
	if b, _ := os.ReadFile(filepath.Join(dir, "caps")); string(b) != "capabilities\n" {
		t.Errorf("capabilities asked %q", b)
	}
	// A run that could not answer is no answer: said as it failed, and asked again next time.
	bin, dir = fakeStowage(t)
	c = &CLI{Bin: bin, Keys: []string{"/k/a.pub"}}
	t.Setenv("FAKE_CAPS", "broken")
	if _, err := c.Resolve(context.Background(), Want{Repo: "r.example/p/notes-installer", Version: "2.0.0"}); err == nil || !strings.Contains(err.Error(), "cannot read the configuration") || strings.Contains(err.Error(), "0.62.0") {
		t.Errorf("broken: %v", err)
	}
	t.Setenv("FAKE_CAPS", "")
	if _, err := c.Resolve(context.Background(), Want{Repo: "r.example/p/notes-installer", Version: "2.0.0"}); err != nil {
		t.Errorf("asked again: %v", err)
	}
	if b, _ := os.ReadFile(filepath.Join(dir, "caps")); string(b) != "capabilities\ncapabilities\n" {
		t.Errorf("capabilities asked %q", b)
	}
}

// After runs resolve --after with the channel, the keys and --json, and reads its list; latest
// takes the version the answer names; the changelog is read.
func TestAfterAndLatest(t *testing.T) {
	bin, dir := fakeStowage(t)
	t.Setenv("FAKE_CAPS", "")
	t.Setenv("FAKE_EXIT", "0")
	c := &CLI{Bin: bin, Keys: []string{"/k/a.pub"}, CA: "/k/ca.pem"}
	t.Setenv("FAKE_OUT", `{"format":1,"name":"notes","channel":"stable","after":"1.0.0","releases":[{"version":"1.2.0","revision":2,"yanked":false,"changelog":"fixed"},{"version":"1.3.0","revision":1,"yanked":true}]}`)
	l, err := c.After(context.Background(), "r.example/p/notes-installer", "stable", "1.0.0")
	if err != nil || len(l.Releases) != 2 || l.Releases[0].Changelog != "fixed" || !l.Releases[1].Yanked || l.Releases[1].Version != "1.3.0" {
		t.Fatalf("%+v %v", l, err)
	}
	args, _ := os.ReadFile(filepath.Join(dir, "args"))
	if want := "resolve\nr.example/p/notes-installer\n--after\n1.0.0\n--channel\nstable\n--key\n/k/a.pub\n--registry-ca\n/k/ca.pem\n--json\n"; string(args) != want {
		t.Errorf("args %q", args)
	}
	for out, want := range map[string]string{
		`{"format":1,"channel":"beta","after":"1.0.0","releases":[]}`:                              "lists beta after",
		`{"format":1,"channel":"stable","after":"1.0.0","releases":[{"version":"","revision":1}]}`: `lists "" revision 1`,
		`{"format":3}`: "answer format 3",
	} {
		t.Setenv("FAKE_OUT", out)
		if _, err := c.After(context.Background(), "r.example/p/notes-installer", "stable", "1.0.0"); err == nil || !strings.Contains(err.Error(), want) {
			t.Errorf("%s: %v", out, err)
		}
	}
	t.Setenv("FAKE_OUT", answer(`,"installer":"r.example/p/notes-installer@sha256:`+sum+`","changelog":"notes"`))
	r, err := c.Resolve(context.Background(), Want{Repo: "r.example/p/notes-installer", Version: Latest, Channel: "stable"})
	if err != nil || r.Release.Version != "2.0.0" || r.Changelog != "notes" {
		t.Fatalf("%+v %v", r, err)
	}
	// Any other version must be the one answered.
	if _, err := c.Resolve(context.Background(), Want{Repo: "r.example/p/notes-installer", Version: "1.0.0", Channel: "stable"}); err == nil {
		t.Error("another version taken")
	}
}

// Stowage's refusal of a release it is too old for (exit 3, two lines on standard error) is
// relayed whole by resolve and fetch: its reason and the Stowage to read the release with.
func TestAReleaseStowageIsTooOldForIsRelayedWhole(t *testing.T) {
	bin, _ := fakeStowage(t)
	t.Setenv("FAKE_EXIT", "3")
	t.Setenv("FAKE_ERR", "stowage: the release needs vex-reader, which this Stowage does not read (Stowage 0.70.0 published it)\nstowage: to go on: read it with Stowage 0.70.0 or later: its stowage command, or the release's own installer")
	c := &CLI{Bin: bin, Keys: []string{"/k/a.pub"}}
	for name, call := range map[string]func() error{
		"resolve": func() error {
			_, err := c.Resolve(context.Background(), Want{Repo: "r.example/p/notes-installer", Version: "2.0.0"})
			return err
		},
		"fetch": func() error {
			_, err := c.Fetch(context.Background(), Want{Repo: "r.example/p/notes-installer", Version: "2.0.0"}, filepath.Join(t.TempDir(), "rel"))
			return err
		},
	} {
		err := call()
		var r *Refused
		if !errors.As(err, &r) || !strings.Contains(err.Error(), "needs vex-reader") || !strings.Contains(err.Error(), "read it with Stowage 0.70.0 or later") {
			t.Errorf("%s: %v", name, err)
		}
	}
}
