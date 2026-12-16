package app

import (
	"bytes"
	"context"
	"encoding/json"
	"path/filepath"
	"reflect"
	"strings"
	"testing"
	"time"

	"filippo.io/age"

	"github.com/norvexlabs/stowage-deploy/internal/backup"
	"github.com/norvexlabs/stowage-deploy/internal/operator"
)

// A second operator added, then removed: the backup identity kept, then a new one for the backups
// after; a set taken before the removal restored with the identity it was encrypted to, one after
// with the new one; a backup or a seal for keys other than those recorded refused until
// recipients; the deployments whose boxes keep backups for other keys named until reconfigured.
func TestRecipientsAddedThenRemoved(t *testing.T) {
	t.Parallel()
	fl := newFlows(t)
	ctx := context.Background()
	if err := fl.createStaged("acme", nil); err != nil {
		t.Fatal(err)
	}
	fl.armBackups()
	if err := fl.a.Backup(ctx, []string{"acme"}, BackupOpts{}); err != nil {
		t.Fatal(err)
	}
	first := fl.backdate("acme")
	old, err := fl.a.keys().BackupIdentity(ctx)
	if err != nil {
		t.Fatal(err)
	}
	me := fl.a.Env.Get("AGE_RECIPIENTS")
	other, _ := age.GenerateHybridIdentity()
	otherFile := filepath.Join(t.TempDir(), "keys.txt")
	writeFile(t, otherFile, other.String()+"\n")

	// Added, before recipients: a backup and a seal are refused.
	fl.a.Env["AGE_RECIPIENTS"] = me + "," + other.Recipient().String()
	if err := fl.a.SealOperator(ctx); err == nil || !strings.Contains(err.Error(), "it adds "+other.Recipient().String()) {
		t.Fatalf("a seal for other keys: %v", err)
	}
	if _, _, err := fl.a.backupOne(ctx, "acme", BackupOpts{}); err == nil || !strings.Contains(err.Error(), "stowage-deploy recipients") {
		t.Fatalf("a backup for other keys: %v", err)
	}
	if err := fl.a.Recipients(ctx); err != nil {
		t.Fatal(err)
	}
	if cur, _ := fl.a.keys().BackupIdentity(ctx); cur.Public != old.Public {
		t.Fatal("an addition made a new backup identity")
	}
	theirs := &operator.Keys{Store: fl.a.Store, Layout: fl.a.Layout, IdentityFile: otherFile}
	if id, err := theirs.BackupIdentity(ctx); err != nil || id.Public != old.Public {
		t.Fatalf("the operator added does not open the backup identity: %v", err)
	}
	if stale, err := fl.a.staleBackupSettings(ctx); err != nil || !reflect.DeepEqual(stale, []string{"acme"}) {
		t.Fatalf("stale %v %v", stale, err)
	}
	if err := fl.a.Reconfigure(ctx, "acme", Given{}); err != nil {
		t.Fatal(err)
	}
	if stale, err := fl.a.staleBackupSettings(ctx); err != nil || stale != nil {
		t.Fatalf("after reconfigure: %v %v", stale, err)
	}

	// Removed: a new identity for the backups after; the operator removed opens neither.
	fl.a.Env["AGE_RECIPIENTS"] = me
	if err := fl.a.Recipients(ctx); err != nil {
		t.Fatal(err)
	}
	cur, err := fl.a.keys().BackupIdentity(ctx)
	if err != nil || cur.Public == old.Public {
		t.Fatalf("no new backup identity: %v", err)
	}
	if _, err := theirs.BackupIdentity(ctx); err == nil {
		t.Fatal("the operator removed opens the backup identity")
	}
	if _, err := theirs.BackupIdentities(ctx); err == nil {
		t.Fatal("the operator removed opens the retired identities")
	}
	if stale, _ := fl.a.staleBackupSettings(ctx); !reflect.DeepEqual(stale, []string{"acme"}) {
		t.Fatalf("stale %v", stale)
	}

	restoredWith := func(id *operator.BackupKey) {
		t.Helper()
		for _, addr := range []string{"192.0.2.50", "192.0.2.51"} {
			b := fl.f.Box(addr)
			last := b.Restored[len(b.Restored)-1]
			if !bytes.HasPrefix(last, []byte(id.Secret+"\n")) {
				t.Fatalf("%s: not restored with the backup identity %s", addr, id.Public)
			}
		}
	}
	// The set before the removal, with the identity it was encrypted to.
	if err := fl.a.Restore(ctx, "acme", RestoreOpts{Set: first.Time}); err != nil {
		t.Fatal(err)
	}
	restoredWith(old)
	// A set after it, with the new one.
	fl.armBackups()
	if err := fl.a.Backup(ctx, []string{"acme"}, BackupOpts{}); err != nil {
		t.Fatal(err)
	}
	if err := fl.a.Restore(ctx, "acme", RestoreOpts{}); err != nil {
		t.Fatal(err)
	}
	restoredWith(cur)
}

// backdate moves slug's latest set to a second no backup takes now: the set's time.
func (fl *flows) backdate(slug string) *backup.Set {
	fl.t.Helper()
	ctx := context.Background()
	set, err := fl.a.latestSet(ctx, slug)
	if err != nil || set == nil {
		fl.t.Fatalf("%v %v", set, err)
	}
	const t = "20000101-000000"
	from := fl.a.Layout.Backups(slug) + set.Time + "/"
	keys, err := fl.a.Store.List(ctx, from)
	if err != nil {
		fl.t.Fatal(err)
	}
	set.Time = t
	for _, k := range keys {
		b, _ := fl.a.Store.Get(ctx, k)
		if strings.HasSuffix(k, "/set.json") {
			b, _ = json.Marshal(set)
		}
		if err := fl.a.Store.Put(ctx, fl.a.Layout.Backups(slug)+t+"/"+strings.TrimPrefix(k, from), b); err != nil {
			fl.t.Fatal(err)
		}
		_ = fl.a.Store.Delete(ctx, k)
	}
	return set
}

// recipients holds the operator's lock: one held refuses it, naming its holder and unlock
// operator, which takes it away; a seal waits for it, then refuses; AGE_RECIPIENTS unset is
// refused.
func TestRecipientsHoldsTheOperatorsLock(t *testing.T) {
	defer func(w, p time.Duration) { sealLockWait, lockPoll = w, p }(sealLockWait, lockPoll)
	sealLockWait, lockPoll = 20*time.Millisecond, time.Millisecond
	fl := newFlows(t)
	ctx := context.Background()
	release, err := fl.a.lockOperator(ctx, "recipients", 0)
	if err != nil {
		t.Fatal(err)
	}
	for what, run := range map[string]func() error{
		"recipients": func() error { return fl.a.Recipients(ctx) },
		"seal":       func() error { return fl.a.SealOperator(ctx) },
	} {
		if err := run(); err == nil || !strings.Contains(err.Error(), "operator is in use: recipients on ") || !strings.Contains(err.Error(), "stowage-deploy unlock operator") {
			t.Errorf("%s: got %v", what, err)
		}
	}
	// A seal waits for a lock released meanwhile.
	sealLockWait = 5 * time.Second
	go func() { time.Sleep(10 * time.Millisecond); release() }()
	if err := fl.a.SealOperator(ctx); err != nil {
		t.Fatalf("a seal did not wait for the lock: %v", err)
	}
	if _, err := fl.a.Store.Get(ctx, fl.a.Layout.OperatorLock()); err == nil {
		t.Fatal("a seal left the operator's lock")
	}
	if _, err := fl.a.lockOperator(ctx, "recipients", 0); err != nil {
		t.Fatal(err)
	}
	if err := fl.a.Unlock(ctx, OperatorLock, nil); err != nil {
		t.Fatal(err)
	}
	if err := fl.a.Recipients(ctx); err != nil {
		t.Fatal(err)
	}
	if _, err := fl.a.Store.Get(ctx, fl.a.Layout.OperatorLock()); err == nil {
		t.Fatal("recipients left the operator's lock")
	}
	delete(fl.a.Env, "AGE_RECIPIENTS")
	if err := fl.a.Recipients(ctx); err == nil || !strings.Contains(err.Error(), "AGE_RECIPIENTS names no one") {
		t.Fatalf("got %v", err)
	}
}

// Each recorded backup setting compared with a backup's keys, in any order.
func TestSameKeys(t *testing.T) {
	t.Parallel()
	for _, c := range []struct {
		a    any
		b    []string
		want bool
	}{
		{[]any{"x", "y"}, []string{"y", "x"}, true},
		{[]string{"x", "y"}, []string{"x", "y"}, true},
		{[]any{"x"}, []string{"x", "y"}, false},
		{[]any{"x", "z"}, []string{"x", "y"}, false},
		{nil, []string{"x"}, false},
	} {
		if got := sameKeys(recipientsOf(c.a), c.b); got != c.want {
			t.Errorf("%v %v: %v", c.a, c.b, got)
		}
	}
}
