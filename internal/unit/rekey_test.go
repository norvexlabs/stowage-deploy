package unit

import (
	"encoding/json"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"

	"github.com/norvexlabs/stowage-deploy/internal/env"
	"github.com/norvexlabs/stowage-deploy/internal/model"
	"github.com/norvexlabs/stowage-deploy/internal/provider"
	"github.com/norvexlabs/stowage-deploy/internal/provider/localtest"
	"github.com/norvexlabs/stowage-deploy/internal/store"
	"github.com/norvexlabs/stowage-deploy/internal/testutil"
	"github.com/norvexlabs/stowage-deploy/internal/tofu"
)

const (
	oldPass = "the-old-passphrase-0123"
	newPass = "the-new-passphrase-4567"
)

// rekeyWorld is a store directory, a cache and a unit's state key under the test provider.
type rekeyWorld struct {
	t     *testing.T
	p     provider.Provider
	dir   string
	cache string
	l     store.Layout
	ref   model.Ref
	// writes counts beforeWrite's calls.
	writes int
	// u is the unit the last rekey ran on.
	u *Unit
	// noProvider: the root requires a provider its CLI configuration's one source, an empty mirror,
	// does not hold (its init fails, no passphrase's fault, and nothing is asked of a network).
	noProvider bool
	// block: the root declares the contract's encryption block (TF_ENCRYPTION's blocks override it).
	block bool
}

func newRekeyWorld(t *testing.T) *rekeyWorld {
	t.Helper()
	testutil.NeedTofu(t)
	dir := t.TempDir()
	p, err := provider.For(env.Values{"PROVIDER": localtest.Name, "LOCAL_STORE_DIR": filepath.Join(dir, "store")})
	if err != nil {
		t.Fatal(err)
	}
	return &rekeyWorld{t: t, p: p, dir: dir, cache: filepath.Join(dir, "cache"), l: store.Layout{Prefix: "sd"}, ref: model.Ref{Unit: "hub"}}
}

// rekey prepares the unit on the seed's root with pass, and rekeys it from old.
func (w *rekeyWorld) rekey(pass, old string) (Rekeyed, error) {
	w.t.Helper()
	w.root()
	cli := ""
	if w.noProvider {
		cli = filepath.Join(w.dir, "cli.tfrc")
		empty := filepath.Join(w.dir, "empty-mirror")
		if err := os.MkdirAll(empty, 0o700); err != nil {
			w.t.Fatal(err)
		}
		if err := os.WriteFile(cli, fmt.Appendf(nil, "provider_installation {\n  filesystem_mirror {\n    path = %q\n  }\n}\n", empty), 0o600); err != nil {
			w.t.Fatal(err)
		}
	}
	u, err := Prepare(Config{Slug: "acme", Ref: w.ref, Root: filepath.Join(w.dir, "seed"), Cache: w.cache, Provider: w.p, Layout: w.l, Passphrase: newPass, CLIConfig: cli})
	if err != nil {
		w.t.Fatal(err)
	}
	w.u = u
	return u.Rekey(pass, old, func() error { w.writes++; return nil })
}

// root writes the seed's root: one terraform_data resource on the test provider's backend.
func (w *rekeyWorld) root() string {
	w.t.Helper()
	root := filepath.Join(w.dir, "seed")
	if err := os.MkdirAll(root, 0o700); err != nil {
		w.t.Fatal(err)
	}
	enc := ""
	if w.block {
		enc = "  encryption {\n" + Encryption("a-placeholder-the-env-overrides") + "  }\n"
	}
	if w.noProvider {
		enc += "  required_providers {\n    none = { source = \"example/none\" }\n  }\n"
	}
	tf := "terraform {\n  backend \"local\" {}\n" + enc + "}\nresource \"terraform_data\" \"x\" {\n  input = \"kept\"\n}\n"
	if err := os.WriteFile(filepath.Join(root, "main.tf"), []byte(tf), 0o600); err != nil {
		w.t.Fatal(err)
	}
	return root
}

// path is the state's file: the test provider's local backend.
func (w *rekeyWorld) path() string {
	_, cfg := w.p.Backend(w.l.State("acme", w.ref.String()))
	var path string
	for _, l := range strings.Split(cfg, "\n") {
		if v, ok := strings.CutPrefix(l, "path = "); ok {
			if err := json.Unmarshal([]byte(v), &path); err != nil {
				w.t.Fatal(err)
			}
		}
	}
	return path
}

// tofu is a runner on a root of one terraform_data resource on the state, with enc, initialised
// (init reads the state: an error for one enc does not open).
func (w *rekeyWorld) tofu(enc string) (*tofu.Runner, error) {
	w.t.Helper()
	root := w.root()
	r := &tofu.Runner{Root: root, Env: []string{"TF_DATA_DIR=" + filepath.Join(w.dir, "seed.d"), "TF_IN_AUTOMATION=1", "TF_ENCRYPTION=" + enc}}
	_, err := r.Output("init", "-input=false", "-reconfigure", "-backend-config=path="+w.path())
	return r, err
}

// seed writes the state with enc.
func (w *rekeyWorld) seed(enc string) {
	w.t.Helper()
	r, err := w.tofu(enc)
	if err != nil {
		w.t.Fatal(err)
	}
	if _, err := r.Output("apply", "-input=false", "-auto-approve"); err != nil {
		w.t.Fatal(err)
	}
}

// opens is whether the state opens with enc alone, holding the resource seeded.
func (w *rekeyWorld) opens(enc string) bool {
	w.t.Helper()
	r, err := w.tofu(enc)
	if err != nil {
		return false
	}
	st, err := r.Output("state", "pull")
	return err == nil && strings.Contains(string(st), `"kept"`)
}

// keyName is the key provider the state's file (or its backup) names in its metadata.
func keyName(t *testing.T, path string) string {
	t.Helper()
	b, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	var f struct{ Meta map[string]any }
	if err := json.Unmarshal(b, &f); err != nil {
		t.Fatal(err)
	}
	var names []string
	for k := range f.Meta {
		names = append(names, k)
	}
	return strings.Join(names, ",")
}

// A state written with the old passphrase is written again with the new one under the contract's
// name, its resources kept: it opens with the new passphrase alone, and with the old one no more,
// beforeWrite run once before; a second run finds it done, and writes nothing.
func TestRekeyWritesAStateAgainWithTheNewPassphrase(t *testing.T) {
	t.Parallel()
	w := newRekeyWorld(t)
	w.seed(Encryption(oldPass))
	got, err := w.rekey(newPass, oldPass)
	if err != nil || got != Done {
		t.Fatalf("%v %v", got, err)
	}
	if !w.opens(Encryption(newPass)) || w.opens(Encryption(oldPass)) {
		t.Fatal("the state does not open with the new passphrase alone")
	}
	if n := keyName(t, w.path()); n != "key_provider.pbkdf2.state" {
		t.Fatalf("the state names %s", n)
	}
	pushes := 0
	for _, argv := range w.u.Ran() {
		all := strings.Join(argv, " ")
		if strings.Contains(all, oldPass) || strings.Contains(all, newPass) {
			t.Fatalf("a passphrase in an argument: %v", argv)
		}
		if strings.HasSuffix(all, "state push -") {
			pushes++
		}
	}
	if pushes != 2 {
		t.Fatalf("Ran lists %d pushes: %v", pushes, w.u.Ran())
	}
	if got, err := w.rekey(newPass, oldPass); err != nil || got != Already || w.writes != 1 {
		t.Fatalf("%v %v, beforeWrite run %d times", got, err, w.writes)
	}
}

// A root declaring the contract's encryption block (rule 2) is rekeyed the same: the blocks
// TF_ENCRYPTION gives override its own of the same name.
func TestRekeyOnARootDeclaringTheContractsBlock(t *testing.T) {
	t.Parallel()
	w := newRekeyWorld(t)
	w.block = true
	w.seed(Encryption(oldPass))
	if got, err := w.rekey(newPass, oldPass); err != nil || got != Done {
		t.Fatalf("%v %v", got, err)
	}
	if !w.opens(Encryption(newPass)) || keyName(t, w.path()) != "key_provider.pbkdf2.state" {
		t.Fatal("the state does not open with the new passphrase under the contract's name")
	}
}

// A run stopped after its first pass leaves the state under the rekey's name: the next takes it up
// from there.
func TestRekeyTakesUpAStateItsFirstPassLeft(t *testing.T) {
	t.Parallel()
	w := newRekeyWorld(t)
	w.seed(encryption(key{nextName, newPass}, nil))
	got, err := w.rekey(newPass, oldPass)
	if err != nil || got != Done {
		t.Fatalf("%v %v", got, err)
	}
	if !w.opens(Encryption(newPass)) {
		t.Fatal("the state does not open with the new passphrase")
	}
}

// The passphrases are checked first; no state is none to write; a state that opens with neither
// passphrase is refused, naming both, and left as it was.
func TestRekeyRefusals(t *testing.T) {
	t.Parallel()
	w := newRekeyWorld(t)
	for i, c := range [][2]string{{newPass, ""}, {newPass, newPass}, {"short-0123456", oldPass}} {
		if _, err := w.rekey(c[0], c[1]); err == nil || !strings.Contains(err.Error(), "characters at least and STATE_PASSPHRASE_OLD, different") {
			t.Fatalf("%d: got %v", i, err)
		}
	}
	if got, err := w.rekey(newPass, oldPass); err != nil || got != NoState {
		t.Fatalf("%v %v", got, err)
	}
	w.seed(Encryption("a-third-passphrase-89"))
	_, err := w.rekey(newPass, oldPass)
	if err == nil || !strings.Contains(err.Error(), "STATE_PASSPHRASE_OLD") || strings.Contains(err.Error(), oldPass) || strings.Contains(err.Error(), newPass) {
		t.Fatalf("got %v", err)
	}
	// A failure that is no decryption's (its init's: a provider no source holds) is named as it is,
	// never as a passphrase's.
	w2 := newRekeyWorld(t)
	w2.noProvider = true
	if _, err2 := w2.rekey(newPass, oldPass); err2 == nil || !strings.Contains(err2.Error(), "its state not read") || strings.Contains(err2.Error(), "give that one back") {
		t.Fatalf("got %v", err2)
	}
	if !w.opens(Encryption("a-third-passphrase-89")) || w.writes != 0 {
		t.Fatalf("the state was changed (beforeWrite run %d times)", w.writes)
	}
	if !strings.Contains(err.Error(), "the STATE_PASSPHRASE that run had") || strings.Count(err.Error(), "decryption failed for all provided methods") != 2 {
		t.Fatalf("got %v", err)
	}
}

// The encryption a rekey writes with names its fallback for both the state and the plans, and the
// contract's block is unchanged without one.
func TestTheEncryptionsFallback(t *testing.T) {
	t.Parallel()
	e := encryption(key{nextName, newPass}, &key{contractName, oldPass})
	for _, want := range []string{`key_provider "pbkdf2" "state_next"`, `key_provider "pbkdf2" "state"`,
		"state {\n  method   = method.aes_gcm.state_next\n  enforced = true\n  fallback {\n    method = method.aes_gcm.state\n  }\n}",
		"plan {\n  method   = method.aes_gcm.state_next\n  enforced = true\n  fallback {\n    method = method.aes_gcm.state\n  }\n}"} {
		if !strings.Contains(e, want) {
			t.Errorf("missing %q in\n%s", want, e)
		}
	}
	if strings.Contains(Encryption(newPass), "fallback") {
		t.Fatal(Encryption(newPass))
	}
}

// A second pass OpenTofu did not write (its push dropped by a wrapper) is caught by the check that
// the state opens with the new passphrase alone: never reported done. Not parallel: it sets the
// tofu binary.
func TestRekeyRefusesAStateItsSecondPassDidNotWrite(t *testing.T) {
	w := newRekeyWorld(t)
	w.seed(Encryption(oldPass))
	real, err := exec.LookPath(tofu.Binary)
	if err != nil {
		t.Fatal(err)
	}
	wrapper := filepath.Join(t.TempDir(), "tofu")
	script := "#!/bin/bash\n" +
		"if [ \"$2 $3\" = \"state push\" ] && [[ \"$TF_ENCRYPTION\" == *\"method = method.aes_gcm." + nextName + "\n  }\"* ]] && [[ \"$TF_ENCRYPTION\" == *\"state {\n  method   = method.aes_gcm." + contractName + "\n\"* ]]; then cat >/dev/null; exit 0; fi\n" +
		"exec '" + real + "' \"$@\"\n"
	if err := testutil.WriteExecutable(wrapper, []byte(script)); err != nil {
		t.Fatal(err)
	}
	was := tofu.Binary
	tofu.Binary = wrapper
	defer func() { tofu.Binary = was }()
	if got, err := w.rekey(newPass, oldPass); err == nil || !strings.Contains(err.Error(), "does not open with STATE_PASSPHRASE alone") {
		t.Fatalf("%v %v", got, err)
	}
	tofu.Binary = was
	if got, err := w.rekey(newPass, oldPass); err != nil || got != Done { // taken up from its first pass
		t.Fatalf("%v %v", got, err)
	}
}

// The passphrases' way on is named only when both reads were refused to decrypt; otherwise both
// causes are named, the hint left out.
func TestNotReadNamesThePassphrasesOnlyForTwoDecryptionFailures(t *testing.T) {
	t.Parallel()
	dec := fmt.Errorf("tofu state: exit status 1: decryption failed for all provided methods")
	other := fmt.Errorf("tofu init: exit status 1: S3 timeout")
	for _, c := range []struct {
		settled, first error
		hint           bool
	}{{dec, dec, true}, {dec, other, false}, {other, dec, false}, {other, other, false}} {
		got := notRead("acme/hub", c.settled, c.first).Error()
		if strings.Contains(got, "give that one back") != c.hint || !strings.Contains(got, c.settled.Error()) || !strings.Contains(got, c.first.Error()) {
			t.Errorf("%v / %v: %s", c.settled, c.first, got)
		}
	}
}
