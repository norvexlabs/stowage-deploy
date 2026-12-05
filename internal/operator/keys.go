// Package operator is what an operator keeps beside the deployments: the backup identity every
// box's backups are encrypted to (its private key sealed for AGE_RECIPIENTS, its public key in
// clear beside), and the operator's files (.env and the files it names) sealed in the store, so that
// a machine given the cloud's key and an operator's age identity is an operator's again (bootstrap).
package operator

import (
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
	bid, err := k.BackupRecipient(ctx)
	if err != nil {
		return nil, err
	}
	_, names, err := k.recipients()
	if err != nil {
		return nil, err
	}
	return map[string]any{"keep_local": KeepLocal, "recipients": append([]string{bid}, names...)}, nil
}

// Identities is the operator's age identities.
func (k *Keys) Identities() ([]age.Identity, error) {
	b, err := os.ReadFile(k.IdentityFile)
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
	for _, n := range names {
		r, err := age.ParseX25519Recipient(n)
		if err != nil {
			return nil, nil, fmt.Errorf("AGE_RECIPIENTS: %q: %w", n, err)
		}
		rs = append(rs, r)
	}
	if len(rs) == 0 {
		return nil, nil, fmt.Errorf("AGE_RECIPIENTS names no recipient")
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
	r, err := age.Decrypt(ageReader(data), ids...)
	if err != nil {
		return nil, err
	}
	return io.ReadAll(r)
}

// ageReader reads an age file, binary or armored (age -a): Stowage writes its secrets export
// armored, and what IsAge accepts is opened the same way wherever it is opened.
func ageReader(data []byte) io.Reader {
	var in io.Reader = bytes.NewReader(data)
	if bytes.HasPrefix(bytes.TrimLeft(data, " \t\r\n"), []byte(armor.Header)) {
		in = armor.NewReader(in)
	}
	return in
}

// IsAge is whether data is an age file (binary or armored): what an export must be before it
// replaces the one stored.
func IsAge(data []byte) bool {
	return bytes.HasPrefix(data, []byte("age-encryption.org/v1\n")) || bytes.HasPrefix(data, []byte("-----BEGIN AGE ENCRYPTED FILE-----"))
}

// BackupRecipient is the backup identity's public key (what backups are encrypted to), made with
// the identity the first time: the private key created conditionally (one writer wins two first
// backups racing), its public key in clear beside.
func (k *Keys) BackupRecipient(ctx context.Context) (string, error) {
	for i := 0; i < 5; i++ {
		b, err := k.Store.Get(ctx, k.Layout.BackupRecipient())
		if err == nil {
			r := strings.TrimSpace(string(b))
			if _, err := age.ParseX25519Recipient(r); err != nil {
				return "", fmt.Errorf("%s: %w", k.Layout.BackupRecipient(), err)
			}
			return r, nil
		}
		if !errors.Is(err, store.ErrNotFound) {
			return "", err
		}
		if _, err := k.Store.Get(ctx, k.Layout.BackupIdentity()); err == nil {
			// Its identity was just made by another run, its public key not yet written.
			time.Sleep(time.Second)
			continue
		} else if !errors.Is(err, store.ErrNotFound) {
			return "", err
		}
		id, err := age.GenerateX25519Identity()
		if err != nil {
			return "", err
		}
		to, _, err := k.recipients()
		if err != nil {
			return "", err
		}
		sealed, err := Seal([]byte(id.String()+"\n"), to)
		if err != nil {
			return "", err
		}
		if err := k.Store.PutNew(ctx, k.Layout.BackupIdentity(), sealed); errors.Is(err, store.ErrExists) {
			continue // another run made it first: its public key is read next
		} else if err != nil {
			return "", err
		}
		if err := k.Store.Put(ctx, k.Layout.BackupRecipient(), []byte(id.Recipient().String()+"\n")); err != nil {
			return "", err
		}
		ui.Ok("a backup identity made (%s), sealed for AGE_RECIPIENTS in the store", id.Recipient())
		return id.Recipient().String(), nil
	}
	// The identity is there, its public key not (a run cut off between the two writes): derived once
	// from the identity, with the operator's key, and written.
	id, err := k.BackupIdentity(ctx)
	if err != nil {
		return "", fmt.Errorf("the backup identity's public key is not beside it (%s), and the identity could not be opened to derive it: %w", k.Layout.BackupRecipient(), err)
	}
	if err := k.Store.Put(ctx, k.Layout.BackupRecipient(), []byte(id.Recipient().String()+"\n")); err != nil {
		return "", err
	}
	return id.Recipient().String(), nil
}

// BackupIdentity is the backup identity's private key, opened with the operator's: a restore's
// alone, and never made here (a restore with no identity has nothing its backups open with).
func (k *Keys) BackupIdentity(ctx context.Context) (*age.X25519Identity, error) {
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
	return age.ParseX25519Identity(strings.TrimSpace(string(plain)))
}
