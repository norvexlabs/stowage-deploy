package operator

import (
	"context"
	"errors"
	"fmt"
	"sort"
	"strings"

	"filippo.io/age"

	"github.com/norvexlabs/stowage-deploy/internal/env"
	"github.com/norvexlabs/stowage-deploy/internal/store"
)

// SealedFor is the AGE_RECIPIENTS the store's sealed objects (the backup identities, the operator's
// files) are sealed for, as recorded beside them; nil when none is recorded (a store whose backup
// identity was made before the record was kept, or none made yet).
func (k *Keys) SealedFor(ctx context.Context) ([]string, error) {
	key := k.Layout.SealedFor()
	b, err := k.Store.Get(ctx, key)
	if errors.Is(err, store.ErrNotFound) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	var out []string
	for _, l := range strings.Split(string(b), "\n") {
		if l = strings.TrimSpace(l); l == "" {
			continue
		}
		if _, err := ParseRecipient(l); err != nil {
			return nil, fmt.Errorf("%s: %q is not an age public key: %w", key, l, err)
		}
		out = append(out, l)
	}
	if len(out) == 0 {
		return nil, fmt.Errorf("%s names no recipient", key)
	}
	return out, nil
}

// putSealedFor records names as the keys the store's sealed objects are sealed for.
func (k *Keys) putSealedFor(ctx context.Context, names []string) error {
	s := dedupSorted(names)
	return k.Store.Put(ctx, k.Layout.SealedFor(), []byte(strings.Join(s, "\n")+"\n"))
}

// CheckSealedFor refuses AGE_RECIPIENTS other than the keys the store's sealed objects are sealed
// for (none recorded: nothing to compare): a backup or a seal for other keys would give a removed
// operator what is made from here on, or leave an added one without the backup identity.
func (k *Keys) CheckSealedFor(ctx context.Context) error {
	_, err := k.CompareSealedFor(ctx)
	return err
}

// CompareSealedFor is the keys the store's sealed objects are sealed for (nil: none recorded,
// nothing compared) and, when AGE_RECIPIENTS differs from them, the refusal every backup and seal
// gives, naming the keys it adds and lacks and the fix. doctor reports it before a run refuses it.
func (k *Keys) CompareSealedFor(ctx context.Context) ([]string, error) {
	rec, err := k.SealedFor(ctx)
	if err != nil || rec == nil {
		return rec, err
	}
	if _, _, err := k.recipients(); err != nil { // what is no public key is refused as such, never listed as added
		return rec, err
	}
	added, removed := diff(rec, env.List(k.Recipients))
	if len(added) == 0 && len(removed) == 0 {
		return rec, nil
	}
	return rec, fmt.Errorf("AGE_RECIPIENTS differs from the keys the store's sealed objects are sealed for (%s)%s: if you changed it, stowage-deploy recipients seals them for it; if another operator did, take their AGE_RECIPIENTS into .env", k.Layout.SealedFor(), changes(added, removed))
}

// HasBackupIdentity is whether the store holds a backup identity (read sealed, never opened).
func (k *Keys) HasBackupIdentity(ctx context.Context) (bool, error) {
	_, err := k.Store.Get(ctx, k.Layout.BackupIdentity())
	if errors.Is(err, store.ErrNotFound) {
		return false, nil
	}
	return err == nil, err
}

// diff is what now adds to rec and what it lacks of it, each sorted.
func diff(rec, now []string) (added, removed []string) {
	in := func(l []string, s string) bool {
		for _, x := range l {
			if x == s {
				return true
			}
		}
		return false
	}
	for _, n := range dedupSorted(now) {
		if !in(rec, n) {
			added = append(added, n)
		}
	}
	for _, r := range dedupSorted(rec) {
		if !in(now, r) {
			removed = append(removed, r)
		}
	}
	return added, removed
}

func changes(added, removed []string) string {
	var s string
	if len(added) > 0 {
		s += "; it adds " + strings.Join(added, ", ")
	}
	if len(removed) > 0 {
		s += "; it lacks " + strings.Join(removed, ", ")
	}
	return s
}

func dedupSorted(l []string) []string {
	s := append([]string(nil), l...)
	sort.Strings(s)
	out := s[:0]
	for i, x := range s {
		if i == 0 || x != s[i-1] {
			out = append(out, x)
		}
	}
	return out
}

// BackupIdentities is every backup identity the store keeps, opened with the operator's key: the
// current one first, then those a recipient's removal retired. A set is restored with the one that
// opens it.
func (k *Keys) BackupIdentities(ctx context.Context) ([]*BackupKey, error) {
	cur, err := k.BackupIdentity(ctx)
	if err != nil {
		return nil, err
	}
	ids, err := k.Identities()
	if err != nil {
		return nil, err
	}
	retired, err := k.retired(ctx, ids)
	if err != nil {
		return nil, err
	}
	return append([]*BackupKey{cur}, retired...), nil
}

// retired is the retired backup identities, opened with ids (none stored: none).
func (k *Keys) retired(ctx context.Context, ids []age.Identity) ([]*BackupKey, error) {
	key := k.Layout.RetiredIdentities()
	b, err := k.Store.Get(ctx, key)
	if errors.Is(err, store.ErrNotFound) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	plain, err := Open(b, ids)
	if err != nil {
		return nil, fmt.Errorf("the retired backup identities (%s): not for this operator's key: %w (an operator they are sealed for runs stowage-deploy recipients)", key, err)
	}
	var out []*BackupKey
	for i, l := range strings.Split(string(plain), "\n") {
		if l = strings.TrimSpace(l); l == "" {
			continue
		}
		id, err := parseBackupKey(l)
		if err != nil {
			return nil, fmt.Errorf("the retired backup identities (%s): line %d is no age identity: %w", key, i+1, err)
		}
		out = append(out, id)
	}
	return out, nil
}

// Resealed is what Reseal did.
type Resealed struct {
	// None is no backup identity in the store yet: the first create, reconfigure, backup or import
	// makes it, sealed for AGE_RECIPIENTS.
	None bool
	// Unrecorded is a store whose backup identity's keys were not recorded: taken as a removal.
	Unrecorded bool
	// Added and Removed are AGE_RECIPIENTS' changes against the keys recorded.
	Added, Removed []string
	// Rotated is a new backup identity made, the one it replaces retired.
	Rotated bool
	// Public is the current backup identity's public key.
	Public string
	// Retired is how many retired identities the store keeps.
	Retired int
}

// Reseal seals the backup identities again for AGE_RECIPIENTS, opened with the operator's key (one
// of theirs: refused otherwise), and records them. A recipient removed (or no keys recorded) makes a new backup identity, of the same
// kind, which the backups from here on are encrypted to; the one it replaces is retired, kept
// sealed with the others for the sets encrypted to them. A recipient added alone keeps the identity.
// Its writes go retired identities first, the current identity next, its public key, the record
// last: a run stopped between two leaves every identity sealed in the store and the record naming
// the keys before, so the next run does it again. The caller holds the operator's lock.
func (k *Keys) Reseal(ctx context.Context) (*Resealed, error) {
	to, names, err := k.recipients()
	if err != nil {
		return nil, err
	}
	// The store's kind first, from the public key in clear: whatever identities the operator holds,
	// keys of the other kind need another store.
	if pub, err := k.Store.Get(ctx, k.Layout.BackupRecipient()); err == nil {
		if err := sameKind(strings.TrimSpace(string(pub)), names[0]); err != nil {
			return nil, err
		}
	} else if !errors.Is(err, store.ErrNotFound) {
		return nil, err
	}
	ids, err := k.Identities()
	if err != nil {
		return nil, err
	}
	// The operator running it is one of AGE_RECIPIENTS: what is sealed for keys no one holds is
	// lost, and the same operator runs it again wherever it stopped (every object it writes, and
	// each one it has not written yet, opens with its identity).
	probe, err := Seal([]byte("probe"), to)
	if err != nil {
		return nil, err
	}
	if _, err := Open(probe, ids); err != nil {
		return nil, fmt.Errorf("AGE_IDENTITY_FILE holds no identity of AGE_RECIPIENTS' keys: the backup identities sealed for them would open with none of this operator's, and sealed for keys no one holds, every backup is lost; give AGE_IDENTITY_FILE an identity of one of them (to replace your own key: the new identity and the one the store is sealed for, both in the file)")
	}
	res := &Resealed{}
	if has, err := k.HasBackupIdentity(ctx); err != nil {
		return nil, err
	} else if !has {
		res.None = true
		return res, nil
	}
	cur, err := k.BackupIdentity(ctx)
	if err != nil {
		return nil, fmt.Errorf("%w (an operator it is sealed for runs stowage-deploy recipients)", err)
	}
	if err := sameKind(cur.Public, names[0]); err != nil {
		return nil, err
	}
	retired, err := k.retired(ctx, ids)
	if err != nil {
		return nil, err
	}
	rec, err := k.SealedFor(ctx)
	if err != nil {
		return nil, err
	}
	res.Unrecorded = rec == nil
	if rec != nil {
		res.Added, res.Removed = diff(rec, names)
	}
	if res.Unrecorded || len(res.Removed) > 0 {
		next, err := newBackupKey(pq(cur.Public))
		if err != nil {
			return nil, err
		}
		retired = addKey(retired, cur)
		cur = next
		res.Rotated = true
	}
	if len(retired) > 0 {
		var b strings.Builder
		for _, r := range retired {
			b.WriteString(r.Secret + "\n")
		}
		sealed, err := Seal([]byte(b.String()), to)
		if err != nil {
			return nil, err
		}
		if err := k.Store.Put(ctx, k.Layout.RetiredIdentities(), sealed); err != nil {
			return nil, err
		}
	}
	sealed, err := Seal([]byte(cur.Secret+"\n"), to)
	if err != nil {
		return nil, err
	}
	if err := k.Store.Put(ctx, k.Layout.BackupIdentity(), sealed); err != nil {
		return nil, err
	}
	// The public key beside it written whenever it is not the identity's (a run stopped before it).
	pub, err := k.Store.Get(ctx, k.Layout.BackupRecipient())
	if err != nil && !errors.Is(err, store.ErrNotFound) {
		return nil, err
	}
	if strings.TrimSpace(string(pub)) != cur.Public {
		if err := k.Store.Put(ctx, k.Layout.BackupRecipient(), []byte(cur.Public+"\n")); err != nil {
			return nil, err
		}
	}
	if err := k.putSealedFor(ctx, names); err != nil {
		return nil, err
	}
	res.Public, res.Retired = cur.Public, len(retired)
	return res, nil
}

// addKey is l with id, unless it holds it already.
func addKey(l []*BackupKey, id *BackupKey) []*BackupKey {
	for _, x := range l {
		if x.Public == id.Public {
			return l
		}
	}
	return append(l, id)
}
