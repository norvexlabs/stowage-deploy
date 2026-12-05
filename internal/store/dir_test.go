package store

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
)

// A directory store keeps each key as a 0600 file in 0700 directories, lists its keys alone (never
// a temporary or dot file), refuses a key that leaves it, and creates a PutNew key for one writer.
func TestADirectoryStore(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	d := &Dir{Root: filepath.Join(t.TempDir(), "state")}
	if keys, err := d.List(ctx, ""); err != nil || len(keys) != 0 {
		t.Fatalf("an empty store: %v %v", keys, err)
	}
	if _, err := d.Get(ctx, "p/acme/deployment.json"); !errors.Is(err, ErrNotFound) {
		t.Fatalf("got %v", err)
	}
	if err := d.Put(ctx, "p/acme/deployment.json", []byte("v1")); err != nil {
		t.Fatal(err)
	}
	if err := d.Put(ctx, "p/acme/deployment.json", []byte("v2")); err != nil {
		t.Fatal(err)
	}
	if b, err := d.Get(ctx, "p/acme/deployment.json"); err != nil || string(b) != "v2" {
		t.Fatalf("%s %v", b, err)
	}
	fi, _ := os.Stat(filepath.Join(d.Root, "p", "acme", "deployment.json"))
	di, _ := os.Stat(filepath.Join(d.Root, "p", "acme"))
	if fi.Mode().Perm() != 0o600 || di.Mode().Perm() != 0o700 {
		t.Fatalf("%v %v", fi.Mode(), di.Mode())
	}
	os.WriteFile(filepath.Join(d.Root, "p", "acme", ".hub.tfstate.lock.info"), nil, 0o600)
	if err := d.PutNew(ctx, "p/acme/lock", []byte("a")); err != nil {
		t.Fatal(err)
	}
	if err := d.PutNew(ctx, "p/acme/lock", []byte("b")); !errors.Is(err, ErrExists) {
		t.Fatalf("got %v", err)
	}
	if b, _ := d.Get(ctx, "p/acme/lock"); string(b) != "a" {
		t.Fatalf("a second writer took it: %s", b)
	}
	if keys, err := d.List(ctx, "p/"); err != nil || strings.Join(keys, ",") != "p/acme/deployment.json,p/acme/lock" {
		t.Fatalf("%v %v", keys, err)
	}
	for _, k := range []string{"", "../x", "/abs", "p/../x", "p//x", "p/.x", "p/x/"} {
		if err := d.Put(ctx, k, nil); err == nil || !strings.Contains(err.Error(), "not a key") {
			t.Errorf("%q: %v", k, err)
		}
	}
	if err := d.Delete(ctx, "p/acme/lock"); err != nil {
		t.Fatal(err)
	}
	if err := d.Purge(ctx, "p/acme/lock"); err != nil {
		t.Fatal("a missing key's delete failed")
	}
	if _, err := d.Get(ctx, "p/acme/lock"); !errors.Is(err, ErrNotFound) {
		t.Fatalf("got %v", err)
	}
}

// Of many writers creating one key at once, one wins.
func TestADirectoryStoresPutNewHasOneWinner(t *testing.T) {
	t.Parallel()
	d := &Dir{Root: t.TempDir()}
	var wg sync.WaitGroup
	var mu sync.Mutex
	won := 0
	for range 16 {
		wg.Add(1)
		go func() {
			defer wg.Done()
			if err := d.PutNew(context.Background(), "k/lock", []byte("x")); err == nil {
				mu.Lock()
				won++
				mu.Unlock()
			} else if !errors.Is(err, ErrExists) {
				t.Error(err)
			}
		}()
	}
	wg.Wait()
	if won != 1 {
		t.Fatalf("%d writers won", won)
	}
}
