package app

import (
	"context"
	"errors"
	"fmt"
	"path/filepath"

	"github.com/norvexlabs/stowage-deploy/internal/env"
	"github.com/norvexlabs/stowage-deploy/internal/model"
	"github.com/norvexlabs/stowage-deploy/internal/store"
	"github.com/norvexlabs/stowage-deploy/internal/ui"
	"github.com/norvexlabs/stowage-deploy/internal/unit"
)

// envWithout is env.Without (a test makes it fail).
var envWithout = env.Without

// notRekeying refuses a command that opens a unit while STATE_PASSPHRASE_OLD is set: a state may
// open with either passphrase until rekey has written every one again.
func (a *App) notRekeying() error {
	if a.Env.Get("STATE_PASSPHRASE_OLD") != "" {
		return fmt.Errorf("STATE_PASSPHRASE_OLD is set: a rotation of the state passphrase is under way; finish it: stowage-deploy rekey --all (it takes STATE_PASSPHRASE_OLD out of .env); once another operator's has ended it, take the line out of yours")
	}
	return nil
}

// Rekey writes every state of the deployments again with STATE_PASSPHRASE, those written with
// STATE_PASSPHRASE_OLD read with it: each deployment under its lock, each unit and instance it
// records (carried ones and ones a restore holds included: they open with the same passphrase).
// It needs the store alone (LoadStore): the deployments may be on any cloud. A run stopped anywhere is
// taken up by the next. With all, the deployments are listed again once
// those listed are done, until none is new (another operator's create meanwhile); then the rotation
// ends: STATE_PASSPHRASE_OLD out of .env, then the operator's files sealed. A store listing none at
// all ends nothing: another bucket or prefix than the states' looks the same, and the old passphrase
// may be the only one that opens them.
func (a *App) Rekey(ctx context.Context, slugs []string, all bool) error {
	old := a.Env.Get("STATE_PASSPHRASE_OLD")
	if old == "" {
		return fmt.Errorf("STATE_PASSPHRASE_OLD is not set: give the passphrase the states were written with as STATE_PASSPHRASE_OLD, the new one as STATE_PASSPHRASE")
	}
	if err := targetArgs(slugs, all); err != nil {
		return err
	}
	a.warnClassic() // the operator's files are sealed again at its end
	one := func(slug string) error {
		release, err := a.lock(ctx, slug, "rekey")
		if err != nil {
			return err
		}
		defer release()
		// Removed since it was listed (another operator's remove): no state is left to rekey.
		if _, err := a.Store.Get(ctx, a.Layout.Deployment(slug)); errors.Is(err, store.ErrNotFound) {
			ui.Say("%s: removed since it was listed", slug)
			return nil
		}
		dep, err := a.Record(ctx, slug)
		if err != nil {
			return err
		}
		stack, err := a.Stack(dep.Stack)
		if err != nil {
			return err
		}
		for _, ref := range dep.Refs() {
			inst, _ := dep.Get(ref)
			if inst.Carried { // opened at its product's pin, as adopt takes it; the record is not written
				if inst.Pin, err = model.ReadPin(a.Home, dep.Units[ref.Unit].Product); err != nil {
					return fmt.Errorf("%s/%s: carried, opened at its product's pin: %w", slug, ref, err)
				}
			}
			o, err := a.openFor(ctx, dep, stack, ref, opening{stateOnly: true, rekey: true})
			if err != nil {
				return err
			}
			// OpenTofu's local backend keeps the state before its last apply beside it, written with
			// the old passphrase, which a pull and push never replaces: deleted before the state's
			// first write, so a run stopped after it leaves none.
			backup := a.Layout.State(slug, ref.String()) + ".backup"
			got, err := o.Rekey(a.Env.Get("STATE_PASSPHRASE"), old, func() error {
				if err := a.Store.Delete(ctx, backup); err != nil && !errors.Is(err, store.ErrNotFound) {
					return fmt.Errorf("%s/%s: its state's backup, written with the old passphrase: %w", slug, ref, err)
				}
				return nil
			})
			if err != nil {
				return err
			}
			switch got {
			case unit.NoState:
				ui.Say("%s/%s: no state", slug, ref)
			case unit.Already:
				ui.Say("%s/%s: already written with STATE_PASSPHRASE", slug, ref)
			case unit.Done:
				ui.Ok("%s/%s: written again with STATE_PASSPHRASE", slug, ref)
			}
		}
		return nil
	}
	if !all {
		err := each(slugs, "rekeyed", one)
		// The sealed .env holds the new passphrase from here (and still the old): a bootstrap gives
		// both back, and rekey --all ends the rotation.
		a.sealAfter(ctx)
		if err != nil {
			return err
		}
		ui.Say("once every deployment is rekeyed, rekey --all (which takes up those done) takes STATE_PASSPHRASE_OLD out of .env")
		return nil
	}
	done := map[string]bool{}
	for {
		every, err := a.Slugs(ctx)
		if err != nil {
			return err
		}
		var todo []string
		for _, s := range every {
			if !done[s] {
				todo = append(todo, s)
			}
		}
		if len(every) == 0 && len(done) == 0 {
			return fmt.Errorf("no deployment in the store read, %s under STATE_PREFIX %s: STATE_PASSPHRASE_OLD kept in .env, as the states of another store or prefix may still need it; if this is the store, it holds no state: take the line out of .env by hand, then stowage-deploy recipients seals the operator's files without it (with AGE_RECIPIENTS set)", a.Store.Describe(), a.Layout.Prefix)
		}
		if len(todo) == 0 {
			break
		}
		if err := each(todo, "rekeyed", one); err != nil {
			a.sealAfter(ctx)
			return err
		}
		for _, s := range todo {
			done[s] = true
		}
	}
	// Every state opens with the new passphrase alone: the rotation ends, the old one out of .env
	// before the seal, so the sealed .env never holds it; .env not changed, nothing is sealed.
	if err := envWithout(filepath.Join(a.Home, ".env"), "STATE_PASSPHRASE_OLD"); err != nil {
		return fmt.Errorf("every state is rekeyed, but STATE_PASSPHRASE_OLD was not taken out of .env: %w; take it out by hand, "+
			"then seal the operator's files again (stowage-deploy backup --all seals them first)", err)
	}
	delete(a.Env, "STATE_PASSPHRASE_OLD")
	a.sealAfter(ctx)
	ui.Ok("every state opens with STATE_PASSPHRASE alone: STATE_PASSPHRASE_OLD taken out of .env")
	return nil
}
