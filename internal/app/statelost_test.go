package app

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/norvexlabs/stowage-deploy/internal/model"
	"github.com/norvexlabs/stowage-deploy/internal/store"
)

// A unit recorded as applied whose state is not in the store (moved, or another store's) is never
// planned again from nothing: every command that opens it is refused, a remove and rekey too,
// naming the state, and the old passphrase is kept. tf alone opens it. Put back, it is the unit's.
func TestAnAppliedUnitWhoseStateIsLostIsRefused(t *testing.T) {
	t.Parallel()
	fl := newFlows(t)
	ctx := context.Background()
	fl.createPair("acme")
	key := fl.a.Layout.State("acme", "hub")
	state, err := fl.a.Store.Get(ctx, key)
	if err != nil {
		t.Fatal(err)
	}
	if err := fl.a.Store.Delete(ctx, key); err != nil {
		t.Fatal(err)
	}
	refused := func(name string, err error) {
		t.Helper()
		if err == nil || !strings.Contains(err.Error(), "acme/hub: applied, but its state is not in the store read") || !strings.Contains(err.Error(), key) {
			t.Errorf("%s: %v", name, err)
		}
		if _, err := fl.a.Store.Get(ctx, key); !errors.Is(err, store.ErrNotFound) {
			t.Fatalf("%s: a state made (%v)", name, err)
		}
		if d := fl.dep("acme"); d.Removing != nil || d.Units["hub"] == nil || d.Units["app"] == nil {
			t.Fatalf("%s: the record changed: %+v", name, d)
		}
	}
	refused("reconfigure", fl.a.Reconfigure(ctx, "acme", Given{}))
	_, err = fl.a.Check(ctx, "acme")
	refused("check", err)
	refused("remove", fl.a.Remove(ctx, "acme", "", ""))
	// A unit wired from it alone opened: its inputs read the lost state.
	refused("remove app", fl.a.Remove(ctx, "acme", "app", ""))
	if err := fl.a.Tofu(ctx, "acme", []string{"hub", "output", "-json"}); err != nil {
		t.Errorf("tf: %v", err)
	}

	envFile := filepath.Join(fl.home, ".env")
	kept := mustRead(t, envFile)
	old := fl.a.Env.Get("STATE_PASSPHRASE")
	writeFile(t, envFile, kept+"STATE_PASSPHRASE_OLD="+old+"\n")
	fl.a.Env["STATE_PASSPHRASE"], fl.a.Env["STATE_PASSPHRASE_OLD"] = "a-new-state-passphrase-4567", old
	refused("rekey", fl.a.Rekey(ctx, nil, true))
	if !strings.Contains(mustRead(t, envFile), "STATE_PASSPHRASE_OLD="+old) {
		t.Error("the old passphrase not kept")
	}
	// Put back as it was, the rotation goes on and the unit is the deployment's again.
	if err := fl.a.Store.Put(ctx, key, state); err != nil {
		t.Fatal(err)
	}
	if err := fl.a.Rekey(ctx, nil, true); err != nil {
		t.Fatal(err)
	}
	if err := fl.a.Reconfigure(ctx, "acme", Given{}); err != nil {
		t.Fatal(err)
	}
	if out := fl.outputs("acme", model.Ref{Unit: "hub"}); out["boxes"] == nil {
		t.Errorf("%v", out)
	}
}

// A state lost for good is said by an empty file at its key: rekey passes over it, and a remove
// drops the deployment, the unit wired from it destroyed first, warning that nothing of it is.
// Not parallel: it reads the warnings.
func TestAnEmptyFileSaysAStateIsLostForGood(t *testing.T) {
	fl := newFlows(t)
	ctx := context.Background()
	fl.createPair("acme")
	if err := fl.a.Store.Put(ctx, fl.a.Layout.State("acme", "hub"), nil); err != nil {
		t.Fatal(err)
	}
	envFile := filepath.Join(fl.home, ".env")
	old := fl.a.Env.Get("STATE_PASSPHRASE")
	writeFile(t, envFile, mustRead(t, envFile)+"STATE_PASSPHRASE_OLD="+old+"\n")
	fl.a.Env["STATE_PASSPHRASE"], fl.a.Env["STATE_PASSPHRASE_OLD"] = "a-new-state-passphrase-4567", old
	if err := fl.a.Rekey(ctx, nil, true); err != nil {
		t.Fatal(err)
	}
	var said []string
	warned := warnf
	warnf = func(f string, a ...any) {
		said = append(said, strings.ReplaceAll(f, "%s", "acme/hub"))
		warned(f, a...)
	}
	defer func() { warnf = warned }()
	if err := fl.a.Remove(ctx, "acme", "", ""); err != nil {
		t.Fatal(err)
	}
	if n := strings.Count(strings.Join(said, "\n"), "its state holds nothing"); n != 1 {
		t.Errorf("warned %d times: %q", n, said)
	}
	if _, err := fl.a.Deployment(ctx, "acme"); err == nil {
		t.Error("its record is left")
	}
}

// A unit wired from one whose state is lost, by a variable its root requires, is destroyed with the
// value given by hand to tf, as the reference says; the remove then ends.
func TestAValueWiredFromALostStateIsGivenByHand(t *testing.T) {
	t.Parallel()
	fl := newFlows(t)
	ctx := context.Background()
	editFile(t, filepath.Join(fl.rel.products, "beta", "local", "main.tf"), "variable \"endpoint\" {\n  type    = string\n  default = null\n", "variable \"endpoint\" {\n  type    = string\n")
	pair := filepath.Join(fl.home, "stacks", "pair.yaml")
	text := mustRead(t, pair)
	writeFile(t, pair, text[:strings.Index(text, "later:")]) // it holds the value back at create
	fl.createPair("acme")
	if err := fl.a.Store.Put(ctx, fl.a.Layout.State("acme", "hub"), nil); err != nil {
		t.Fatal(err)
	}
	if err := fl.a.Remove(ctx, "acme", "", ""); err == nil {
		t.Fatal("removed with no value for a required variable: the case is no longer one")
	}
	for _, verb := range []string{"apply", "destroy"} {
		if err := fl.a.Tofu(ctx, "acme", []string{"app", verb, "-var", "endpoint=https://hub.example"}); err != nil {
			t.Fatalf("%s: %v", verb, err)
		}
	}
	if err := fl.a.Remove(ctx, "acme", "", ""); err != nil {
		t.Fatal(err)
	}
	if _, err := fl.a.Deployment(ctx, "acme"); err == nil {
		t.Error("its record is left")
	}
}

// The issuer's state lost for good, the unit that took its kit is removed whole: the kit is still
// named, so its lift destroys nothing.
func TestAnIssuerWhoseStateIsLostLeavesItsKitNamed(t *testing.T) {
	t.Parallel()
	fl, _ := splitFlows(t, true)
	ctx := context.Background()
	writeFile(t, filepath.Join(fl.home, "stacks", "split.yaml"), "format: 1\nstack: split\nunits:\n  issuer: { product: alpha, optional: true }\n  site:   { product: gamma }\n"+
		"wiring:\n  site:\n    size: { from: issuer, output: endpoint }\n")
	if err := fl.a.Store.Put(ctx, fl.a.Layout.State("acme", "issuer"), nil); err != nil {
		t.Fatal(err)
	}
	if err := fl.a.Remove(ctx, "acme", "", ""); err != nil {
		t.Fatal(err)
	}
}

// The unit that took a kit, its state lost for good, is still the kit's: found by its descriptor,
// so its remove forgets the kit (a unit made again takes it again) and its issuer is not removed
// from under it.
func TestAKitsTargetWhoseStateIsLostIsFoundByItsDescriptor(t *testing.T) {
	t.Parallel()
	fl, _ := splitFlows(t, true)
	ctx := context.Background()
	if err := fl.a.Store.Put(ctx, fl.a.Layout.State("acme", "site"), nil); err != nil {
		t.Fatal(err)
	}
	d := fl.dep("acme")
	s, err := fl.a.Stack(d.Stack)
	if err != nil {
		t.Fatal(err)
	}
	r := fl.a.newRun(ctx, d, s)
	defer r.close()
	if got, err := r.targeting(model.Ref{Unit: "site"}); err != nil || len(got) != 1 || got[0] != [2]string{"issuer", "edge-kit"} {
		t.Errorf("%v %v", got, err)
	}
	if err := r.keptByKit(model.Ref{Unit: "issuer"}); err == nil || !strings.Contains(err.Error(), "site took the kit issuer issued") {
		t.Errorf("%v", err)
	}
}

// A remove stopped once it deleted a unit's state is taken up: the unit was recorded as not applied
// before. A state directory that is a link holds its states.
func TestARemoveStoppedAfterAStateIsDeletedIsTakenUp(t *testing.T) {
	t.Parallel()
	fl := newFlows(t)
	ctx := context.Background()
	fl.createPair("acme")
	dir := fl.a.Store.(*store.Dir)
	link := filepath.Join(t.TempDir(), "link")
	if err := os.Symlink(dir.Root, link); err != nil {
		t.Fatal(err)
	}
	stop := &stopDelete{Store: &store.Dir{Root: link}, at: fl.a.Layout.State("acme", "app")}
	fl.a.Store = stop
	if err := fl.a.Remove(ctx, "acme", "", ""); !errors.Is(err, errStopped) {
		t.Fatal(err)
	}
	if d := fl.dep("acme"); d.Removing == nil || d.Units["app"].Instance.Applied || !d.Units["hub"].Instance.Applied {
		t.Fatalf("%+v", d)
	}
	if err := fl.a.Remove(ctx, "acme", "", ""); err != nil {
		t.Fatal(err)
	}
	if _, err := fl.a.Deployment(ctx, "acme"); err == nil {
		t.Error("its record is left")
	}
}

var errStopped = errors.New("stopped")

// stopDelete is a store whose run stops once, right after it deleted at.
type stopDelete struct {
	store.Store
	at   string
	done bool
}

func (s *stopDelete) Delete(ctx context.Context, key string) error {
	err := s.Store.Delete(ctx, key)
	if err == nil && key == s.at && !s.done {
		s.done = true
		return errStopped
	}
	return err
}
