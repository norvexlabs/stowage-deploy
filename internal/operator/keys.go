// Package operator is what an operator keeps beside the deployments: the backup identity every
// box's backups are encrypted to (its private key sealed for AGE_RECIPIENTS, its public key in
// clear beside), and the operator's files (.env and the files it names) sealed in the store, so that
// a machine given the store's keys and an operator's age identity is an operator's again (bootstrap).
package operator

import (
	"bufio"
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"strings"
	"time"

	"filippo.io/age"
	"filippo.io/age/armor"

	"github.com/norvexlabs/stowage-deploy/internal/env"
	"github.com/norvexlabs/stowage-deploy/internal/store"
	"github.com/norvexlabs/stowage-deploy/internal/ui"
)

// Keys is the operator's keys and the store their sealed objects are in.
type Keys struct {
	Store  store.Store
	Layout store.Layout
	// Recipients is AGE_RECIPIENTS: the operators' age public keys.
	Recipients string
	// IdentityFile is the operator's age identity (AGE_IDENTITY_FILE): what opens a sealed object,
	// at a restore or a bootstrap alone.
	IdentityFile string
}

// KeepLocal is how many of its latest backups a box keeps, there for a backup to pull.
const KeepLocal = 7

// BackupSettings is the root's `backup` variable: kept on the box, encrypted to the backup identity
// and the operators' keys — never a destination, so no box holds a storage credential.
func (k *Keys) BackupSettings(ctx context.Context) (map[string]any, error) {
	_, names, err := k.BackupRecipients(ctx)
	if err != nil {
		return nil, err
	}
	return map[string]any{"keep_local": KeepLocal, "recipients": names}, nil
}

// BackupRecipients is what a backup is encrypted to: the backup identity's public key, then
// AGE_RECIPIENTS', all of one kind.
func (k *Keys) BackupRecipients(ctx context.Context) ([]age.Recipient, []string, error) {
	bid, err := k.BackupRecipient(ctx)
	if err != nil {
		return nil, nil, err
	}
	rs, names, err := k.recipients()
	if err != nil {
		return nil, nil, err
	}
	if err := sameKind(bid, names[0]); err != nil {
		return nil, nil, err
	}
	if err := k.CheckSealedFor(ctx); err != nil {
		return nil, nil, err
	}
	br, err := ParseRecipient(bid)
	if err != nil {
		return nil, nil, fmt.Errorf("%s: %w", k.Layout.BackupRecipient(), err)
	}
	return append([]age.Recipient{br}, rs...), append([]string{bid}, names...), nil
}

// sameKind refuses AGE_RECIPIENTS (one of them: recipient) of another kind than the backup
// identity's public key bid.
func sameKind(bid, recipient string) error {
	if pq(bid) != pq(recipient) {
		return fmt.Errorf("the backup identity (%s) is %s and AGE_RECIPIENTS %s: a file is encrypted to one kind alone, and a store's backup identity keeps the kind it was made with, as its backups need it: give AGE_RECIPIENTS of its kind, or keys of the new kind to a new store (another STATE_PREFIX, its deployments made from sets this store imports: backup import, create --from-set)", bid, kind(bid), kind(recipient))
	}
	return nil
}

// MaxRecipients is how many age keys a box's backup, secrets export and backup settings take
// (Stowage's limit).
const MaxRecipients = 16

// pqPrefix starts a post-quantum (ML-KEM-768 + X25519) age public key; a classic one is age1….
const pqPrefix = "age1pq1"

func pq(recipient string) bool { return strings.HasPrefix(recipient, pqPrefix) }

func kind(recipient string) string {
	if pq(recipient) {
		return "post-quantum (age1pq1…)"
	}
	return "classic (age1…)"
}

// ClassicWarning is the warning a list of classic age keys alone gets (empty for none, or one
// holding a post-quantum key or a value that is no key): warned of, never refused, as Stowage does on a box.
func ClassicWarning(recipients string) string {
	names := env.List(recipients)
	if len(names) == 0 {
		return ""
	}
	for _, n := range names {
		// A post-quantum key, or one that is no key (refused where it is read), is not warned of.
		if _, err := age.ParseX25519Recipient(n); err != nil {
			return ""
		}
	}
	return "AGE_RECIPIENTS holds classic age keys alone (age1…): what is sealed for them, the operator's files, the backup identity and every backup, opens to a quantum computer later; post-quantum keys (age-keygen -pq makes one) go to a new store, as a store's backup identity keeps its kind (another STATE_PREFIX, its deployments made from sets this store imports: backup import, create --from-set)"
}

// private is whether s holds an age identity (AGE-SECRET-KEY-…, a plugin's AGE-PLUGIN-…, any case),
// beside other text too (a space for a comma, a quote): never shown.
func private(s string) bool {
	s = strings.ToUpper(s)
	return strings.Contains(s, "AGE-SECRET-KEY-") || strings.Contains(s, "AGE-PLUGIN-")
}

// ParseRecipient is one age public key: classic X25519 (age1…) or post-quantum (age1pq1…).
func ParseRecipient(s string) (age.Recipient, error) {
	if pq(s) {
		return age.ParseHybridRecipient(s)
	}
	return age.ParseX25519Recipient(s)
}

// Identities is the operator's age identities.
func (k *Keys) Identities() ([]age.Identity, error) {
	b, err := os.ReadFile(k.IdentityFile)
	if err != nil && private(k.IdentityFile) { // the error would show the path
		return nil, fmt.Errorf("AGE_IDENTITY_FILE holds an age identity, a private key (not shown), or names a file that cannot be read: give the path of the file that holds the identity")
	}
	if err != nil {
		return nil, fmt.Errorf("the operator's age identity (AGE_IDENTITY_FILE): %w", err)
	}
	ids, err := age.ParseIdentities(bytes.NewReader(b))
	if err != nil {
		return nil, fmt.Errorf("%s: %w", k.IdentityFile, err)
	}
	return ids, nil
}

// Operators is AGE_RECIPIENTS' keys: what an export and the operator's files are sealed for.
func (k *Keys) Operators() ([]age.Recipient, error) {
	rs, _, err := k.recipients()
	return rs, err
}

func (k *Keys) recipients() ([]age.Recipient, []string, error) {
	var rs []age.Recipient
	names := env.List(k.Recipients)
	var classic []string
	for i, n := range names {
		r, err := ParseRecipient(n)
		if err != nil && private(n) {
			return nil, nil, fmt.Errorf("AGE_RECIPIENTS holds an age identity, a private key (not shown): give its public key (age-keygen -y prints it), and keep the identity in AGE_IDENTITY_FILE's file")
		}
		if err != nil { // never shown: it may hold a part of a private key
			return nil, nil, fmt.Errorf("AGE_RECIPIENTS: its value %d (not shown) is not an age public key (age1…, or post-quantum age1pq1…)", i+1)
		}
		rs = append(rs, r)
		if !pq(n) {
			classic = append(classic, n)
		}
	}
	if len(rs) == 0 {
		return nil, nil, fmt.Errorf("AGE_RECIPIENTS names no recipient")
	}
	// A box's backup takes at most MaxRecipients keys, the backup identity's among them.
	if len(rs) > MaxRecipients-1 {
		return nil, nil, fmt.Errorf("AGE_RECIPIENTS names %d keys: at most %d (a box encrypts its backup to at most %d, the backup identity's included)", len(rs), MaxRecipients-1, MaxRecipients)
	}
	// age refuses to encrypt one file to both kinds: the classic keys would open it to a quantum
	// computer.
	if len(classic) > 0 && len(classic) < len(names) {
		return nil, nil, fmt.Errorf("AGE_RECIPIENTS: post-quantum keys (age1pq1…) and classic ones cannot encrypt one file together, or it would be open to a quantum computer: replace %s with post-quantum keys (age-keygen -pq makes one), or give classic keys alone", strings.Join(classic, ", "))
	}
	return rs, names, nil
}

// Seal encrypts data to the recipients.
func Seal(data []byte, to []age.Recipient) ([]byte, error) {
	var b bytes.Buffer
	w, err := age.Encrypt(&b, to...)
	if err != nil {
		return nil, err
	}
	if _, err := w.Write(data); err != nil {
		return nil, err
	}
	if err := w.Close(); err != nil {
		return nil, err
	}
	return b.Bytes(), nil
}

// Open decrypts an age file, binary or armored, with ids.
func Open(data []byte, ids []age.Identity) ([]byte, error) {
	r, err := Decrypt(bytes.NewReader(data), ids)
	if err != nil {
		return nil, err
	}
	return io.ReadAll(r)
}

// Decrypt is an age stream, binary or armored (age -a: Stowage writes its secrets export
// armored), opened with ids: its plaintext as it is read, never whole in memory. A stream cut
// short or altered fails a Read.
func Decrypt(r io.Reader, ids []age.Identity) (io.Reader, error) {
	br := bufio.NewReader(r)
	var in io.Reader = br
	if armored(br) {
		in = armor.NewReader(br)
	}
	return age.Decrypt(in, ids...)
}

// armored is whether br starts, past white space, with the armor's header (what is peeked stays).
func armored(br *bufio.Reader) bool {
	for n := len(armor.Header); n <= 4096; n *= 2 {
		b, err := br.Peek(n)
		t := bytes.TrimLeft(b, " \t\r\n")
		if len(t) >= len(armor.Header) || err != nil {
			return bytes.HasPrefix(t, []byte(armor.Header))
		}
	}
	return false
}

// IsAge is whether data is an age file (binary or armored): what an export must be before it
// replaces the one stored.
func IsAge(data []byte) bool {
	return bytes.HasPrefix(data, []byte(ageHeader)) || bytes.HasPrefix(data, []byte(armor.Header))
}

// IsAgeStream is IsAge on br's start, peeked (what is peeked stays).
func IsAgeStream(br *bufio.Reader) bool {
	b, _ := br.Peek(len(armor.Header))
	return IsAge(b)
}

const ageHeader = "age-encryption.org/v1\n"

// publicKeyWait is how long a run waits for the public key another run is writing beside the
// identity it made; tests shorten it.
var publicKeyWait = time.Second

// BackupRecipient is the backup identity's public key (what backups are encrypted to), made with
// the identity the first time: the private key created conditionally (one writer wins two first
// backups racing), its public key in clear beside.
func (k *Keys) BackupRecipient(ctx context.Context) (string, error) {
	for i := 0; i < 5; i++ {
		b, err := k.Store.Get(ctx, k.Layout.BackupRecipient())
		if err == nil {
			r := strings.TrimSpace(string(b))
			if _, err := ParseRecipient(r); err != nil {
				return "", fmt.Errorf("%s: %w", k.Layout.BackupRecipient(), err)
			}
			return r, nil
		}
		if !errors.Is(err, store.ErrNotFound) {
			return "", err
		}
		if _, err := k.Store.Get(ctx, k.Layout.BackupIdentity()); err == nil {
			// Its identity was just made by another run, its public key not yet written.
			time.Sleep(publicKeyWait)
			continue
		} else if !errors.Is(err, store.ErrNotFound) {
			return "", err
		}
		to, names, err := k.recipients()
		if err != nil {
			return "", err
		}
		// Of the operators' kind: a backup is encrypted to the identity and to them together.
		id, err := newBackupKey(pq(names[0]))
		if err != nil {
			return "", err
		}
		sealed, err := Seal([]byte(id.Secret+"\n"), to)
		if err != nil {
			return "", err
		}
		if err := k.Store.PutNew(ctx, k.Layout.BackupIdentity(), sealed); errors.Is(err, store.ErrExists) {
			continue // another run made it first: its public key is read next
		} else if err != nil {
			return "", err
		}
		if err := k.Store.Put(ctx, k.Layout.BackupRecipient(), []byte(id.Public+"\n")); err != nil {
			return "", err
		}
		if err := k.putSealedFor(ctx, names); err != nil {
			return "", err
		}
		ui.Ok("a backup identity made (%s), sealed for AGE_RECIPIENTS in the store", id.Public)
		return id.Public, nil
	}
	// The identity is there, its public key not (a run cut off between the two writes): derived once
	// from the identity, with the operator's key, and written.
	id, err := k.BackupIdentity(ctx)
	if err != nil {
		return "", fmt.Errorf("the backup identity's public key is not beside it (%s), and the identity could not be opened to derive it: %w", k.Layout.BackupRecipient(), err)
	}
	if err := k.Store.Put(ctx, k.Layout.BackupRecipient(), []byte(id.Public+"\n")); err != nil {
		return "", err
	}
	return id.Public, nil
}

// BackupKey is the backup identity: what opens a backup, its private key's text (what a restore
// gives a box) and its public key.
type BackupKey struct {
	age.Identity
	Secret, Public string
}

func newBackupKey(postQuantum bool) (*BackupKey, error) {
	if postQuantum {
		id, err := age.GenerateHybridIdentity()
		if err != nil {
			return nil, err
		}
		return &BackupKey{Identity: id, Secret: id.String(), Public: id.Recipient().String()}, nil
	}
	id, err := age.GenerateX25519Identity()
	if err != nil {
		return nil, err
	}
	return &BackupKey{Identity: id, Secret: id.String(), Public: id.Recipient().String()}, nil
}

// parseBackupKey reads a backup identity of either kind.
func parseBackupKey(s string) (*BackupKey, error) {
	if strings.HasPrefix(s, "AGE-SECRET-KEY-PQ-1") {
		id, err := age.ParseHybridIdentity(s)
		if err != nil {
			return nil, err
		}
		return &BackupKey{Identity: id, Secret: id.String(), Public: id.Recipient().String()}, nil
	}
	id, err := age.ParseX25519Identity(s)
	if err != nil {
		return nil, err
	}
	return &BackupKey{Identity: id, Secret: id.String(), Public: id.Recipient().String()}, nil
}

// BackupIdentity is the backup identity's private key, opened with the operator's: a restore's
// alone, and never made here (a restore with no identity has nothing its backups open with).
func (k *Keys) BackupIdentity(ctx context.Context) (*BackupKey, error) {
	b, err := k.Store.Get(ctx, k.Layout.BackupIdentity())
	if errors.Is(err, store.ErrNotFound) {
		return nil, fmt.Errorf("no backup identity in the store (%s): no backup can be opened", k.Layout.BackupIdentity())
	}
	if err != nil {
		return nil, err
	}
	ids, err := k.Identities()
	if err != nil {
		return nil, err
	}
	plain, err := Open(b, ids)
	if err != nil {
		return nil, fmt.Errorf("the backup identity (%s): not for this operator's key: %w", k.Layout.BackupIdentity(), err)
	}
	return parseBackupKey(strings.TrimSpace(string(plain)))
}
