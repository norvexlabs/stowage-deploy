package app

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"time"

	"github.com/norvexlabs/stowage-deploy/internal/model"
	"github.com/norvexlabs/stowage-deploy/internal/store"
	"github.com/norvexlabs/stowage-deploy/internal/tofu"
	"github.com/norvexlabs/stowage-deploy/internal/ui"
)

// lockHolder is what a deployment's lock says of the run holding it.
type lockHolder struct {
	Command string `json:"command"`
	Host    string `json:"host"`
	PID     int    `json:"pid"`
	Since   string `json:"since"`
}

func (h lockHolder) String() string {
	return fmt.Sprintf("%s on %s (pid %d) since %s", h.Command, h.Host, h.PID, h.Since)
}

// lock takes slug's lock for command, by a conditional create of its lock object, before the run
// reads its record: one run at a time changes a deployment, from any operator's machine. A lock
// held already is refused, naming its holder. The func returned releases it: the object deleted,
// if it is still this run's. A slug that is none is refused first: it never names a key.
func (a *App) lock(ctx context.Context, slug, command string) (func(), error) {
	if err := model.ValidSlug(slug); err != nil {
		return nil, err
	}
	// Before the lock, and so before anything a run takes (a backup's set time): each command
	// taking it here runs OpenTofu.
	if err := tofu.Look(); err != nil {
		return nil, err
	}
	return a.takeLock(ctx, slug, command)
}

// takeLock is lock for a command that runs no OpenTofu (backup import).
func (a *App) takeLock(ctx context.Context, slug, command string) (func(), error) {
	if err := model.ValidSlug(slug); err != nil {
		return nil, err
	}
	return a.lockKey(ctx, slug, command, 0)
}

// OperatorLock is the name unlock takes for the operator's lock (a slug no deployment takes).
const OperatorLock = "operator"

// lockOperator takes the operator's lock for command: one run at a time seals the operator's
// objects (the backup identities, the operator's files) and records the keys they are sealed for.
// A lock held is waited for up to wait (a seal's is short), then refused, naming its holder.
func (a *App) lockOperator(ctx context.Context, command string, wait time.Duration) (func(), error) {
	return a.lockKey(ctx, OperatorLock, command, wait)
}

// lockKey takes the lock named (a slug, or OperatorLock) by a conditional create of its object,
// trying again every lockPoll up to wait.
func (a *App) lockKey(ctx context.Context, name, command string, wait time.Duration) (func(), error) {
	host, _ := os.Hostname()
	b, err := json.Marshal(lockHolder{Command: command, Host: host, PID: os.Getpid(), Since: time.Now().UTC().Format(time.RFC3339)})
	if err != nil {
		return nil, err
	}
	key := a.lockObject(name)
	deadline := time.Now().Add(wait)
	for {
		err = a.Store.PutNew(ctx, key, b)
		if errors.Is(err, store.ErrExists) {
			// Released between the two: taken again, once.
			if _, herr := a.lockHolder(ctx, name); errors.Is(herr, store.ErrNotFound) {
				err = a.Store.PutNew(ctx, key, b)
			}
		}
		if !errors.Is(err, store.ErrExists) || !time.Now().Before(deadline) {
			break
		}
		select {
		case <-ctx.Done():
			return nil, ctx.Err()
		case <-time.After(lockPoll):
		}
	}
	if errors.Is(err, store.ErrExists) {
		h, herr := a.lockHolder(ctx, name)
		if herr != nil {
			return nil, fmt.Errorf("%s is in use by another run (its lock: %v); once no run is left on it, stowage-deploy unlock %s", name, herr, name)
		}
		return nil, fmt.Errorf("%s is in use: %s; once that run is gone (stopped, its machine lost), stowage-deploy unlock %s", name, h, name)
	} else if err != nil {
		return nil, fmt.Errorf("%s: its lock: %w", name, err)
	}
	return func() {
		// Its own context: a run cancelled still releases it.
		ctx := context.WithoutCancel(ctx)
		now, err := a.Store.Get(ctx, key)
		if err == nil && !bytes.Equal(now, b) {
			return // taken away (unlock), and maybe taken by another run since: not ours to delete
		}
		// The delete is unconditional (the store has no compare-and-delete): another run's lock
		// goes only if an unlock took this run's away while it ran and that run's create landed in
		// the instant between the read and the delete — unlock is for a run gone.
		if err == nil {
			err = a.Store.Delete(ctx, key)
		}
		if err != nil && !errors.Is(err, store.ErrNotFound) {
			ui.Warn("%s: its lock not released: %v (stowage-deploy unlock %s)", name, err, name)
		}
	}, nil
}

// lockPoll is how often a lock held is tried again while a run waits for it; tests shorten it.
var lockPoll = 250 * time.Millisecond

// lockObject is the lock named's key: a deployment's, or the operator's.
func (a *App) lockObject(name string) string {
	if name == OperatorLock {
		return a.Layout.OperatorLock()
	}
	return a.Layout.Lock(name)
}

// lockHolder reads the lock named.
func (a *App) lockHolder(ctx context.Context, name string) (*lockHolder, error) {
	h, _, err := a.readLock(ctx, name)
	return h, err
}

// readLock is the lock named, read, and its bytes (nil when absent).
func (a *App) readLock(ctx context.Context, name string) (*lockHolder, []byte, error) {
	key := a.lockObject(name)
	b, err := a.Store.Get(ctx, key)
	if err != nil {
		return nil, nil, err
	}
	var h lockHolder
	if err := json.Unmarshal(b, &h); err != nil {
		return nil, b, fmt.Errorf("%s does not read: %w", key, err)
	}
	return &h, b, nil
}

// Unlock takes away slug's lock (OperatorLock: the operator's), which a run gone without releasing
// it left: its holder is said, then confirm (nil: none) is asked — a run still holding it would
// share the deployment with the next —, and the lock deleted only if it is still the one shown.
func (a *App) Unlock(ctx context.Context, slug string, confirm func() (bool, error)) error {
	if slug != OperatorLock {
		if err := model.ValidSlug(slug); err != nil {
			return err
		}
	}
	h, shown, err := a.readLock(ctx, slug)
	switch {
	case errors.Is(err, store.ErrNotFound):
		return fmt.Errorf("%s is not locked", slug)
	case shown == nil:
		return fmt.Errorf("%s: its lock: %w", slug, err)
	case err != nil:
		ui.Warn("%s: its lock: %v", slug, err)
	default:
		ui.Say("%s: locked by %s", slug, h)
	}
	if confirm != nil {
		ok, err := confirm()
		if err != nil {
			return err
		}
		if !ok {
			return fmt.Errorf("not unlocked")
		}
	}
	// The lock shown, never one another run took since.
	now, err := a.Store.Get(ctx, a.lockObject(slug))
	if errors.Is(err, store.ErrNotFound) {
		ui.Ok("%s: released meanwhile, not locked", slug)
		return nil
	}
	if err != nil {
		return fmt.Errorf("%s: its lock: %w", slug, err)
	}
	if !bytes.Equal(now, shown) {
		return fmt.Errorf("%s: its lock changed since it was shown (released, or taken by another run): stowage-deploy unlock %s shows it again", slug, slug)
	}
	// The store deletes unconditionally: a lock released and taken again in the instant between
	// that read and this delete would go too. Unlock is for a run gone, never one being released.
	if err := a.Store.Delete(ctx, a.lockObject(slug)); err != nil && !errors.Is(err, store.ErrNotFound) {
		return err
	}
	ui.Ok("%s: unlocked", slug)
	return nil
}
