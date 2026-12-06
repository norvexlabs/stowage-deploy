package unit

import (
	"bytes"
	"fmt"
	"strings"

	"github.com/norvexlabs/stowage-deploy/internal/tofu"
)

// Rekeyed is what Rekey found a state to be.
type Rekeyed int

const (
	// NoState: the unit has no state.
	NoState Rekeyed = iota
	// Already: the state opens with the new passphrase under the contract's name.
	Already
	// Done: the state is written again with the new passphrase.
	Done
)

// nextName is the name the new passphrase takes while a state is written again: a state written
// with the old one names the contract's, under which the new one cannot open it.
const nextName = "state_next"

// Rekey writes the state of u (Prepare'd with the new passphrase) again with it, those written with
// old read with old, in two passes, each `state pull` piped in memory into `state push` (the state
// in clear never reaches a file): the first writes it under nextName (the old passphrase, under the
// contract's name, reading it), the second under the contract's name (the new one, under nextName,
// reading it). A state the first pass left is read by the next run's first pass under nextName, its
// primary, so a run stopped anywhere is taken up by the next. Each encryption is initialised as
// the unit's own init (its working copy, its providers from the mirror): OpenTofu's init reads the
// state and installs the providers it names. beforeWrite runs once the state is known to need
// writing, before the first write. Nothing is planned or applied.
func (u *Unit) Rekey(passphrase, old string, beforeWrite func() error) (Rekeyed, error) {
	if len(passphrase) < MinPassphrase || old == "" || old == passphrase {
		return 0, fmt.Errorf("a new STATE_PASSPHRASE of %d characters at least and STATE_PASSPHRASE_OLD, different", MinPassphrase)
	}
	// The unit's own runner, its TF_ENCRYPTION the last of its environment (the one a process
	// takes), so Ran lists every rekey run too.
	runner := func(enc string) *tofu.Runner {
		return u.runner([]string{"TF_ENCRYPTION=" + enc}, []string{passphrase, old})
	}
	// pull initialises r's encryption on the state, then reads it: an encryption that does not open
	// the state fails either.
	pull := func(r *tofu.Runner) ([]byte, error) {
		if _, err := r.Output(u.initArgs...); err != nil {
			return nil, err
		}
		return r.Output("state", "pull")
	}
	newKey := key{contractName, passphrase}
	settled := runner(encryption(newKey, nil))
	st, settledErr := pull(settled)
	if settledErr == nil {
		if len(bytes.TrimSpace(st)) == 0 {
			return NoState, nil
		}
		return Already, nil
	}
	first := runner(encryption(key{nextName, passphrase}, &key{contractName, old}))
	st, err := pull(first)
	if err != nil {
		return 0, notRead(u.Name(), settledErr, err)
	}
	if len(bytes.TrimSpace(st)) == 0 {
		return 0, fmt.Errorf("%s: its state reads empty with STATE_PASSPHRASE_OLD, or STATE_PASSPHRASE under %s", u.Name(), nextName)
	}
	if err := beforeWrite(); err != nil {
		return 0, err
	}
	if _, err := first.Feed(st, "state", "push", "-"); err != nil {
		return 0, fmt.Errorf("%s: its state written again under %s (state push): %w", u.Name(), nextName, err)
	}
	second := runner(encryption(newKey, &key{nextName, passphrase}))
	if st, err = pull(second); err != nil {
		return 0, fmt.Errorf("%s: its state, written under %s, read again: %w", u.Name(), nextName, err)
	}
	// A state read through the fallback is always written, even unchanged: OpenTofu marks it to
	// migrate.
	if _, err := second.Feed(st, "state", "push", "-"); err != nil {
		return 0, fmt.Errorf("%s: its state written again under %s (state push): %w", u.Name(), contractName, err)
	}
	st, err = pull(settled)
	switch {
	case err != nil:
		return 0, fmt.Errorf("%s: written again, it does not open with STATE_PASSPHRASE alone: %w", u.Name(), err)
	case len(bytes.TrimSpace(st)) == 0:
		return 0, fmt.Errorf("%s: written again, it reads empty with STATE_PASSPHRASE alone", u.Name())
	}
	return Done, nil
}

// notRead is why a state did not open: with STATE_PASSPHRASE (settled) and with the first pass's
// keys (first), both named. Only when both are OpenTofu's refusal to decrypt does it name the
// passphrases' way on; otherwise the cause is elsewhere (the store, the mirror, the root).
func notRead(name string, settled, first error) error {
	if decryption(settled) && decryption(first) {
		return fmt.Errorf("%s: its state was read neither with STATE_PASSPHRASE (%v) nor with STATE_PASSPHRASE_OLD, or STATE_PASSPHRASE "+
			"under %s (%w); a state a stopped rekey wrote once opens only with the STATE_PASSPHRASE that run had: give that one back", name, settled, nextName, first)
	}
	return fmt.Errorf("%s: its state not read: with STATE_PASSPHRASE: %v; with STATE_PASSPHRASE_OLD, or STATE_PASSPHRASE under %s: %w", name, settled, nextName, first)
}

// decryption is whether err is OpenTofu's refusal to decrypt the state with the keys it was given.
func decryption(err error) bool {
	return err != nil && strings.Contains(err.Error(), "decryption failed for all provided methods")
}
