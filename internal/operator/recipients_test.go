package operator

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"

	"filippo.io/age"

	"github.com/norvexlabs/stowage-deploy/internal/store"
)

// operators is n classic operators' keys, each with its identity file.
func operators(t *testing.T, n int) ([]string, []string) {
	t.Helper()
	var pubs, files []string
	for range n {
		id, err := age.GenerateX25519Identity()
		if err != nil {
			t.Fatal(err)
		}
		f := filepath.Join(t.TempDir(), "keys.txt")
		writeFile(t, f, id.String()+"\n")
		pubs, files = append(pubs, id.Recipient().String()), append(files, f)
	}
	return pubs, files
}

// opens is whether the operator of identity file f opens the store's sealed object key.
func opens(t *testing.T, k *Keys, f, key string) bool {
	t.Helper()
	b, err := k.Store.Get(context.Background(), key)
	if err != nil {
		t.Fatal(err)
	}
	ids, err := (&Keys{IdentityFile: f}).Identities()
	if err != nil {
		t.Fatal(err)
	}
	_, err = Open(b, ids)
	return err == nil
}

func publics(t *testing.T, k *Keys) []string {
	t.Helper()
	l, err := k.BackupIdentities(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	var out []string
	for _, id := range l {
		out = append(out, id.Public)
	}
	return out
}

// An operator added keeps the backup identity, sealed for both: the added one opens it (so every
// set made before), and the keys are recorded.
func TestAnAddedRecipientKeepsTheBackupIdentity(t *testing.T) {
	t.Parallel()
	pubs, files := operators(t, 2)
	ctx := context.Background()
	k := &Keys{Store: store.NewMemory(), Layout: store.Layout{Prefix: "p"}, Recipients: pubs[0], IdentityFile: files[0]}
	bid, err := k.BackupRecipient(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if opens(t, k, files[1], k.Layout.BackupIdentity()) {
		t.Fatal("an operator not yet added opens the backup identity")
	}
	k.Recipients = pubs[1] + "," + pubs[0]
	res, err := k.Reseal(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if res.Rotated || res.Unrecorded || res.Public != bid || !reflect.DeepEqual(res.Added, []string{pubs[1]}) || res.Removed != nil || res.Retired != 0 {
		t.Fatalf("got %+v", res)
	}
	for _, f := range files {
		if !opens(t, k, f, k.Layout.BackupIdentity()) {
			t.Fatalf("%s does not open the backup identity", f)
		}
	}
	if got, _ := k.SealedFor(ctx); !reflect.DeepEqual(got, dedupSorted(pubs)) {
		t.Fatalf("recorded %v", got)
	}
	if _, err := k.Store.Get(ctx, k.Layout.RetiredIdentities()); !errors.Is(err, store.ErrNotFound) {
		t.Fatalf("retired identities written: %v", err)
	}
	// Nothing changed: sealed again, kept.
	if res, err := k.Reseal(ctx); err != nil || res.Rotated || res.Added != nil || res.Removed != nil || res.Public != bid {
		t.Fatalf("again: %+v %v", res, err)
	}
}

// An operator removed makes a new backup identity, of the same kind, for the backups from here on;
// the one before retired, sealed for the operators left with the new one: they open both, the
// removed one neither.
func TestARemovedRecipientMakesANewBackupIdentity(t *testing.T) {
	t.Parallel()
	pubs, files := operators(t, 2)
	ctx := context.Background()
	k := &Keys{Store: store.NewMemory(), Layout: store.Layout{Prefix: "p"}, Recipients: pubs[0] + "," + pubs[1], IdentityFile: files[0]}
	old, err := k.BackupRecipient(ctx)
	if err != nil {
		t.Fatal(err)
	}
	k.Recipients = pubs[0]
	res, err := k.Reseal(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if !res.Rotated || res.Unrecorded || res.Public == old || !strings.HasPrefix(res.Public, "age1") || strings.HasPrefix(res.Public, "age1pq1") || !reflect.DeepEqual(res.Removed, []string{pubs[1]}) || res.Retired != 1 {
		t.Fatalf("got %+v", res)
	}
	if got := publics(t, k); !reflect.DeepEqual(got, []string{res.Public, old}) {
		t.Fatalf("identities %v, want the new one then %s", got, old)
	}
	if pub, _ := k.BackupRecipient(ctx); pub != res.Public {
		t.Fatalf("backups go to %s, not the new identity", pub)
	}
	for _, key := range []string{k.Layout.BackupIdentity(), k.Layout.RetiredIdentities()} {
		if !opens(t, k, files[0], key) || opens(t, k, files[1], key) {
			t.Fatalf("%s: not sealed for the operators left alone", key)
		}
	}
	// Another operator added, then the first removed, by the one added: both earlier identities
	// kept, the removed one opening none.
	pubs2, files2 := operators(t, 1)
	k.Recipients = pubs[0] + "," + pubs2[0]
	if res, err := k.Reseal(ctx); err != nil || res.Rotated {
		t.Fatalf("added: %+v %v", res, err)
	}
	k.Recipients, k.IdentityFile = pubs2[0], files2[0]
	if res2, err := k.Reseal(ctx); err != nil || !res2.Rotated || res2.Retired != 2 {
		t.Fatalf("removed: %+v %v", res2, err)
	}
	if got := publics(t, k); len(got) != 3 || got[1] != old || got[2] != res.Public {
		t.Fatalf("identities %v", got)
	}
	if opens(t, k, files[0], k.Layout.RetiredIdentities()) || opens(t, k, files[0], k.Layout.BackupIdentity()) {
		t.Fatal("the operator removed second still opens the backup identities")
	}
}

// A store whose keys were never recorded (its identity made before they were) cannot tell an
// addition from a removal: a new identity is made. Post-quantum operators get a post-quantum one.
func TestAStoreWithoutItsKeysRecordedMakesANewBackupIdentity(t *testing.T) {
	t.Parallel()
	op, _ := age.GenerateHybridIdentity()
	f := filepath.Join(t.TempDir(), "keys.txt")
	writeFile(t, f, op.String()+"\n")
	ctx := context.Background()
	k := &Keys{Store: store.NewMemory(), Layout: store.Layout{Prefix: "p"}, Recipients: op.Recipient().String(), IdentityFile: f}
	old, err := k.BackupRecipient(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if err := k.Store.Delete(ctx, k.Layout.SealedFor()); err != nil {
		t.Fatal(err)
	}
	// Unrecorded: nothing compared, nothing refused.
	if err := k.CheckSealedFor(ctx); err != nil {
		t.Fatal(err)
	}
	res, err := k.Reseal(ctx)
	if err != nil || !res.Rotated || !res.Unrecorded || res.Public == old || !strings.HasPrefix(res.Public, "age1pq1") {
		t.Fatalf("got %+v %v", res, err)
	}
	if got := publics(t, k); !reflect.DeepEqual(got, []string{res.Public, old}) {
		t.Fatalf("identities %v", got)
	}
	if rec, _ := k.SealedFor(ctx); !reflect.DeepEqual(rec, []string{op.Recipient().String()}) {
		t.Fatalf("recorded %v", rec)
	}
}

// No backup identity yet: nothing to seal, nothing written.
func TestResealWithoutABackupIdentityWritesNothing(t *testing.T) {
	t.Parallel()
	pubs, files := operators(t, 1)
	k := &Keys{Store: store.NewMemory(), Layout: store.Layout{Prefix: "p"}, Recipients: pubs[0], IdentityFile: files[0]}
	res, err := k.Reseal(context.Background())
	if err != nil || !res.None {
		t.Fatalf("got %+v %v", res, err)
	}
	if got, _ := k.Store.List(context.Background(), ""); len(got) != 0 {
		t.Fatalf("wrote %v", got)
	}
}

// Reseal refuses, writing nothing: an operator the identity is not sealed for, AGE_RECIPIENTS of
// the other kind, and retired identities this operator cannot open or that do not read.
func TestResealRefusals(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	pubs, files := operators(t, 2)
	pq, _ := age.GenerateHybridIdentity()
	for name, c := range map[string]struct {
		prep func(k *Keys)
		want string
	}{
		"not sealed for": {func(k *Keys) { k.Recipients, k.IdentityFile = pubs[0]+","+pubs[1], files[1] }, "an operator it is sealed for runs stowage-deploy recipients"},
		// Whatever identities the runner holds: the old kind's, the new kind's, or both.
		"other kind, the old identity": {func(k *Keys) { k.Recipients = pq.Recipient().String() }, "is classic (age1…) and AGE_RECIPIENTS post-quantum"},
		"other kind, the new identity": {func(k *Keys) {
			f := filepath.Join(t.TempDir(), "keys.txt")
			writeFile(t, f, pq.String()+"\n")
			k.Recipients, k.IdentityFile = pq.Recipient().String(), f
		}, "is classic (age1…) and AGE_RECIPIENTS post-quantum"},
		"other kind, both identities": {func(k *Keys) {
			mine, _ := k.Identities()
			both := filepath.Join(t.TempDir(), "keys.txt")
			writeFile(t, both, mine[0].(*age.X25519Identity).String()+"\n"+pq.String()+"\n")
			k.Recipients, k.IdentityFile = pq.Recipient().String(), both
		}, "is classic (age1…) and AGE_RECIPIENTS post-quantum"},
		"retired not ours": {func(k *Keys) {
			s, _ := Seal([]byte("x\n"), []age.Recipient{mustRecipient(t, pubs[1])})
			_ = k.Store.Put(ctx, k.Layout.RetiredIdentities(), s)
		}, "the retired backup identities (p/operator/backup-identity.retired.age): not for this operator's key"},
		"retired unreadable": {func(k *Keys) {
			s, _ := Seal([]byte("not a key\n"), []age.Recipient{mustRecipient(t, pubs[0])})
			_ = k.Store.Put(ctx, k.Layout.RetiredIdentities(), s)
		}, "line 1 is no age identity"},
		"record unreadable": {func(k *Keys) { _ = k.Store.Put(ctx, k.Layout.SealedFor(), []byte("nope\n")) }, `p/operator/recipients: "nope" is not an age public key`},
		"record empty":      {func(k *Keys) { _ = k.Store.Put(ctx, k.Layout.SealedFor(), []byte("\n")) }, "p/operator/recipients names no recipient"},
		"runner not among":  {func(k *Keys) { k.Recipients = pubs[1] }, "AGE_IDENTITY_FILE holds no identity of AGE_RECIPIENTS' keys"},
	} {
		k := &Keys{Store: store.NewMemory(), Layout: store.Layout{Prefix: "p"}, Recipients: pubs[0], IdentityFile: files[0]}
		if _, err := k.BackupRecipient(ctx); err != nil {
			t.Fatal(err)
		}
		c.prep(k)
		before := snapshot(t, k.Store)
		if _, err := k.Reseal(ctx); err == nil || !strings.Contains(err.Error(), c.want) {
			t.Errorf("%s: got %v", name, err)
		}
		if !reflect.DeepEqual(snapshot(t, k.Store), before) {
			t.Errorf("%s: the store changed", name)
		}
	}
}

func mustRecipient(t *testing.T, s string) age.Recipient {
	t.Helper()
	r, err := ParseRecipient(s)
	if err != nil {
		t.Fatal(err)
	}
	return r
}

func snapshot(t *testing.T, s store.Store) map[string]string {
	t.Helper()
	ctx := context.Background()
	keys, err := s.List(ctx, "")
	if err != nil {
		t.Fatal(err)
	}
	out := map[string]string{}
	for _, k := range keys {
		b, _ := s.Get(ctx, k)
		out[k] = string(b)
	}
	return out
}

// With no backup identity yet, an operator not among AGE_RECIPIENTS is refused all the same.
func TestResealWithoutABackupIdentityRefusesAnOperatorNotAmongThem(t *testing.T) {
	t.Parallel()
	pubs, files := operators(t, 2)
	k := &Keys{Store: store.NewMemory(), Layout: store.Layout{Prefix: "p"}, Recipients: pubs[1], IdentityFile: files[0]}
	if _, err := k.Reseal(context.Background()); err == nil || !strings.Contains(err.Error(), "AGE_IDENTITY_FILE holds no identity of AGE_RECIPIENTS' keys") {
		t.Fatalf("got %v", err)
	}
}

// AGE_RECIPIENTS other than the keys recorded refuse a backup (and its settings) until resealed,
// naming what it adds and lacks; the same keys in another order pass; a new store records its keys
// with its backup identity.
func TestABackupForKeysOtherThanThoseRecordedIsRefused(t *testing.T) {
	t.Parallel()
	pubs, files := operators(t, 3)
	ctx := context.Background()
	k := &Keys{Store: store.NewMemory(), Layout: store.Layout{Prefix: "p"}, Recipients: pubs[0] + "," + pubs[1], IdentityFile: files[0]}
	if _, _, err := k.BackupRecipients(ctx); err != nil {
		t.Fatal(err)
	}
	if rec, _ := k.SealedFor(ctx); !reflect.DeepEqual(rec, dedupSorted(pubs[:2])) {
		t.Fatalf("a new store recorded %v", rec)
	}
	k.Recipients = pubs[1] + "," + pubs[0]
	if _, _, err := k.BackupRecipients(ctx); err != nil {
		t.Fatalf("the same keys reordered: %v", err)
	}
	k.Recipients = pubs[0] + "," + pubs[2]
	for _, err := range []error{
		func() error { _, _, err := k.BackupRecipients(ctx); return err }(),
		func() error { _, err := k.BackupSettings(ctx); return err }(),
		k.CheckSealedFor(ctx),
	} {
		if err == nil || !strings.Contains(err.Error(), "AGE_RECIPIENTS differs from the keys the store's sealed objects are sealed for (p/operator/recipients); it adds "+pubs[2]+"; it lacks "+pubs[1]+": if you changed it, stowage-deploy recipients") {
			t.Fatalf("got %v", err)
		}
	}
	if _, err := k.Reseal(ctx); err != nil {
		t.Fatal(err)
	}
	if _, _, err := k.BackupRecipients(ctx); err != nil {
		t.Fatalf("after reseal: %v", err)
	}
}

// failingPut fails the nth Put (counted from 1) of the store, once.
type failingPut struct {
	store.Store
	n, seen int
}

var errPut = errors.New("put failed")

func (s *failingPut) Put(ctx context.Context, key string, data []byte) error {
	s.seen++
	if s.seen == s.n {
		return errPut
	}
	return s.Store.Put(ctx, key, data)
}

// A removal stopped after any of its writes loses no identity: whatever it left, every identity made
// opens with the store's (each set restorable), and the next run by the same operator ends with the
// operators left alone opening them, the keys recorded and the public key the current identity's.
// So for an operator replacing their own key, the old identity and the new in their file.
func TestAResealStoppedAnywhereIsTakenUpByTheNext(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	for _, self := range []bool{false, true} {
		for n := 1; n <= 4; n++ { // retired, identity, public key, record
			pubs, files := operators(t, 2)
			mem := store.NewMemory()
			k := &Keys{Store: mem, Layout: store.Layout{Prefix: "p"}, Recipients: pubs[0] + "," + pubs[1], IdentityFile: files[0]}
			keep, gone := files[0], files[1]
			now := pubs[0]
			if self { // the one operator, pubs[0], replaces its key with pubs[1]
				k.Recipients = pubs[0]
				both := filepath.Join(t.TempDir(), "keys.txt")
				a, _ := (&Keys{IdentityFile: files[0]}).Identities()
				b, _ := (&Keys{IdentityFile: files[1]}).Identities()
				writeFile(t, both, a[0].(*age.X25519Identity).String()+"\n"+b[0].(*age.X25519Identity).String()+"\n")
				k.IdentityFile, keep, gone, now = both, files[1], files[0], pubs[1]
			}
			old, err := k.BackupRecipient(ctx)
			if err != nil {
				t.Fatal(err)
			}
			k.Recipients = now
			k.Store = &failingPut{Store: mem, n: n}
			if _, err := k.Reseal(ctx); !errors.Is(err, errPut) {
				t.Fatalf("self %v, write %d: got %v", self, n, err)
			}
			k.Store = mem
			seen := map[string]bool{}
			for _, p := range publics(t, k) {
				seen[p] = true
			}
			pub, _ := mem.Get(ctx, k.Layout.BackupRecipient())
			if !seen[old] || !seen[strings.TrimSpace(string(pub))] {
				t.Fatalf("self %v, write %d: the identities %v miss %s or the public key's", self, n, seen, old)
			}
			if err := k.CheckSealedFor(ctx); err == nil {
				t.Fatalf("self %v, write %d: the keys recorded before the run ended", self, n)
			}
			res, err := k.Reseal(ctx)
			if err != nil || !res.Rotated {
				t.Fatalf("self %v, write %d: the next run: %+v %v", self, n, res, err)
			}
			got := publics(t, k)
			for p := range seen {
				found := false
				for _, g := range got {
					found = found || g == p
				}
				if !found {
					t.Fatalf("self %v, write %d: identity %s lost", self, n, p)
				}
			}
			if pub, _ := k.BackupRecipient(ctx); pub != got[0] {
				t.Fatalf("self %v, write %d: the public key %s is not the identity's %s", self, n, pub, got[0])
			}
			for _, key := range []string{k.Layout.BackupIdentity(), k.Layout.RetiredIdentities()} {
				if !opens(t, k, keep, key) || opens(t, k, gone, key) {
					t.Fatalf("self %v, write %d: %s not sealed for the key left alone", self, n, key)
				}
			}
			if err := k.CheckSealedFor(ctx); err != nil {
				t.Fatalf("self %v, write %d: %v", self, n, err)
			}
		}
	}
}

// An age identity given among AGE_RECIPIENTS, a private key, is refused and never shown, by what
// reads the keys and by what compares them with those recorded.
func TestAPrivateKeyAmongTheRecipientsIsNeverShown(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	pubs, files := operators(t, 1)
	b, err := os.ReadFile(files[0])
	if err != nil {
		t.Fatal(err)
	}
	own := strings.TrimSpace(string(b))
	k := &Keys{Store: &store.Dir{Root: t.TempDir()}, Layout: store.Layout{Prefix: "p"}, Recipients: pubs[0]}
	if _, err := k.BackupRecipient(ctx); err != nil {
		t.Fatal(err)
	}
	// A part of one, its public prefix not copied: not shown either, its place in the list named.
	part := own[strings.LastIndex(own, "-")+1:]
	for _, bad := range []string{part, pubs[0] + " " + part} {
		k.Recipients = pubs[0] + "," + bad
		if _, err := k.Operators(); err == nil || !strings.Contains(err.Error(), "its value 2 (not shown)") || strings.Contains(err.Error(), part) {
			t.Errorf("%v", err)
		}
	}
	for _, id := range []string{own, strings.ToLower(own), "AGE-PLUGIN-YUBIKEY-1QQQQ", "\"" + own + "\"", pubs[0] + " " + own} {
		k.Recipients = pubs[0] + "," + id
		_, operators := k.Operators()
		_, compared := k.CompareSealedFor(ctx)
		for name, err := range map[string]error{"read": operators, "compared": compared} {
			if err == nil || !strings.Contains(err.Error(), "AGE_RECIPIENTS holds an age identity, a private key (not shown)") || strings.Contains(strings.ToUpper(err.Error()), "KEY-1") {
				t.Errorf("%s: %v", name, err)
			}
		}
	}
}

// An age identity given as AGE_IDENTITY_FILE, where its file's path belongs, is refused without
// being shown; a path that only looks like one is a path.
func TestAnIdentityGivenAsItsFileIsNotShown(t *testing.T) {
	t.Parallel()
	_, files := operators(t, 1)
	b, err := os.ReadFile(files[0])
	if err != nil {
		t.Fatal(err)
	}
	own := strings.TrimSpace(string(b))
	for _, path := range []string{own, filepath.Join(t.TempDir(), own), "AGE-PLUGIN-YUBIKEY-1QQQQ"} {
		k := &Keys{IdentityFile: path}
		_, err := k.Identities()
		if err == nil || !strings.Contains(err.Error(), "AGE_IDENTITY_FILE holds an age identity") || strings.Contains(err.Error(), "KEY-1") {
			t.Errorf("%v", err)
		}
	}
	real := filepath.Join(t.TempDir(), "age-plugin-yubikey.txt")
	writeFile(t, real, own+"\n")
	k := &Keys{IdentityFile: real}
	if ids, err := k.Identities(); err != nil || len(ids) != 1 {
		t.Errorf("%d %v", len(ids), err)
	}
}
