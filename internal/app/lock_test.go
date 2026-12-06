package app

import (
	"context"
	"strings"
	"testing"

	"github.com/norvexlabs/stowage-deploy/internal/store"
)

// existsOnce answers its first conditional create "exists" with nothing there: a lock released
// between the create and the read of its holder.
type existsOnce struct {
	store.Store
	done bool
}

func (s *existsOnce) PutNew(ctx context.Context, key string, data []byte) error {
	if !s.done {
		s.done = true
		return store.ErrExists
	}
	return s.Store.PutNew(ctx, key, data)
}

// A lock released between the conditional create that found it and the read of its holder is
// taken again, once.
func TestALockReleasedMeanwhileIsTaken(t *testing.T) {
	t.Parallel()
	fl := newFlows(t)
	fl.a.Store = &existsOnce{Store: fl.a.Store}
	release, err := fl.a.lock(context.Background(), "acme", "backup")
	if err != nil {
		t.Fatal(err)
	}
	release()
}

// A deployment's lock: a run holds it while it changes the deployment, and releases it when it
// ends, failed or not; a lock held refuses every command that changes the deployment, naming its
// holder and unlock; unlock takes it away; a release never deletes a lock another run took since.
func TestOneRunAtATimeChangesADeployment(t *testing.T) {
	t.Parallel()
	fl := newFlows(t)
	ctx := context.Background()
	fl.createPair("acme")
	key := fl.a.Layout.Lock("acme")
	if _, err := fl.a.Store.Get(ctx, key); err == nil {
		t.Fatal("a create left its lock")
	}
	if err := fl.a.Reconfigure(ctx, "acme", Given{"colour": {"x"}}); err == nil {
		t.Fatal("a refused option given")
	}
	if _, err := fl.a.Store.Get(ctx, key); err == nil {
		t.Fatal("a failed run left its lock")
	}
	release, err := fl.a.lock(ctx, "acme", "backup")
	if err != nil {
		t.Fatal(err)
	}
	if _, err := fl.a.lock(ctx, "acme", "backup"); err == nil {
		t.Fatal("a lock taken twice")
	}
	held := "acme is in use: backup on "
	for what, run := range map[string]func() error{
		"create":      func() error { return fl.a.Create(ctx, "acme", CreateOpts{}) },
		"add":         func() error { return fl.a.Add(ctx, "acme", "app", "", CreateOpts{}) },
		"remove":      func() error { return fl.a.Remove(ctx, "acme", "", "") },
		"reconfigure": func() error { return fl.a.Reconfigure(ctx, "acme", Given{}) },
		"credentials": func() error { return fl.a.Credentials(ctx, []string{"acme"}, false) },
		"stop":        func() error { return fl.a.Power(ctx, "acme", "off") },
		"upgrade":     func() error { return fl.a.Upgrade(ctx, []string{"acme"}, UpgradeOpts{}) },
		"backup":      func() error { _, _, err := fl.a.backupOne(ctx, "acme", BackupOpts{}); return err },
		"restore":     func() error { return fl.a.Restore(ctx, "acme", RestoreOpts{}) },
		"adopt":       func() error { return fl.a.Adopt(ctx, "acme", nil) },
		"import":      func() error { _, err := fl.a.Import(ctx, "acme", ImportOpts{}); return err },
		"tf":          func() error { return fl.a.Tofu(ctx, "acme", []string{"hub", "state", "list"}) },
	} {
		if err := run(); err == nil || !strings.Contains(err.Error(), held) || !strings.Contains(err.Error(), "stowage-deploy unlock acme") {
			t.Errorf("%s: got %v", what, err)
		}
	}
	// unlock shows the holder, then asks: declined, or the lock changed meanwhile, it is left.
	if err := fl.a.Unlock(ctx, "acme", func() (bool, error) { return false, nil }); err == nil || !strings.Contains(err.Error(), "not unlocked") {
		t.Fatalf("declined: %v", err)
	}
	swap := func() (bool, error) {
		release()
		var err error
		release, err = fl.a.lock(ctx, "acme", "upgrade")
		return true, err
	}
	if err := fl.a.Unlock(ctx, "acme", swap); err == nil || !strings.Contains(err.Error(), "its lock changed since it was shown") {
		t.Fatalf("another run's lock taken away: %v", err)
	}
	if err := fl.a.Power(ctx, "acme", "off"); err == nil || !strings.Contains(err.Error(), "acme is in use: upgrade on ") {
		t.Fatalf("got %v", err)
	}
	// Released while the operator answered: done, not locked.
	if err := fl.a.Unlock(ctx, "acme", func() (bool, error) { release(); return true, nil }); err != nil {
		t.Fatalf("released meanwhile: %v", err)
	}
	if release, err = fl.a.lock(ctx, "acme", "backup"); err != nil {
		t.Fatal(err)
	}
	// Taken away, then taken by another run: this one's release leaves it.
	if err := fl.a.Unlock(ctx, "acme", nil); err != nil {
		t.Fatal(err)
	}
	other, err := fl.a.lock(ctx, "acme", "restore")
	if err != nil {
		t.Fatal(err)
	}
	release()
	if err := fl.a.Power(ctx, "acme", "off"); err == nil || !strings.Contains(err.Error(), "acme is in use: restore on ") {
		t.Fatalf("the other run's lock released: %v", err)
	}
	other()
	if err := fl.a.Unlock(ctx, "acme", nil); err == nil || !strings.Contains(err.Error(), "acme is not locked") {
		t.Fatalf("got %v", err)
	}
	for _, slug := range []string{"../x", "a/b"} {
		if _, err := fl.a.lock(ctx, slug, "backup"); err == nil {
			t.Fatalf("%s locked", slug)
		}
		if err := fl.a.Unlock(ctx, slug, nil); err == nil || strings.Contains(err.Error(), "not locked") {
			t.Fatalf("%s: %v", slug, err)
		}
	}
	// A lock that does not read is refused too, and taken away.
	if err := fl.a.Store.Put(ctx, key, []byte("{")); err != nil {
		t.Fatal(err)
	}
	if err := fl.a.Power(ctx, "acme", "off"); err == nil || !strings.Contains(err.Error(), "acme is in use by another run") {
		t.Fatalf("got %v", err)
	}
	if err := fl.a.Unlock(ctx, "acme", nil); err != nil {
		t.Fatal(err)
	}
	if err := fl.a.Power(ctx, "acme", "off"); err != nil {
		t.Fatal(err)
	}
}
