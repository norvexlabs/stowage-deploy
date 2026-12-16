package app

import (
	"context"
	"crypto/rand"
	"crypto/sha256"
	"crypto/x509"
	"encoding/hex"
	"encoding/pem"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"

	"github.com/norvexlabs/stowage-deploy/internal/env"
	"github.com/norvexlabs/stowage-deploy/internal/model"
	"github.com/norvexlabs/stowage-deploy/internal/operator"
	"github.com/norvexlabs/stowage-deploy/internal/roots"
	"github.com/norvexlabs/stowage-deploy/internal/store"
	"github.com/norvexlabs/stowage-deploy/internal/stowagecli"
	"github.com/norvexlabs/stowage-deploy/internal/tofu"
)

// DoctorOpts is which checks run beside the directory's own.
type DoctorOpts struct {
	// Releases checks stowage and the release keys (a development run takes no release).
	Releases bool
	// Pins checks each pinned product (create leaves them out: it checks the products it opens).
	Pins bool
	// SealsAfter is a run that seals for AGE_RECIPIENTS after the checks (create): its seal warns
	// of classic keys alone, so the age check does not.
	SealsAfter bool
}

// Check is one doctor check: what it looked at, what it found, and its failure (nil: passed).
type Check struct {
	Name, Detail string
	Err          error
	// Warn is what the check warns of, whether it passed or failed.
	Warn string
}

// Doctor checks the operator's directory home before anything is made, each check on its own:
// the stowage and OpenTofu found, .env complete (the tool's keys, the cloud's, each pinned
// product's), each pin's release still signed by a release key, the store reachable and honouring
// conditional writes, this machine within SSH_SOURCES, the age identity opening what is sealed
// for AGE_RECIPIENTS (unset: nothing is sealed, said), and AGE_RECIPIENTS the keys the store
// records its sealed objects sealed for. load opens the directory as every command does (Load);
// nil: Load.
func Doctor(ctx context.Context, home, cache string, load func(home, cache string) (*App, error), o DoctorOpts) []Check {
	if load == nil {
		load = Load
	}
	var out []Check
	add := func(name, detail string, err error) { out = append(out, Check{Name: name, Detail: detail, Err: err}) }
	vals, err := env.Read(filepath.Join(home, ".env"))
	if err != nil {
		add(".env", "", fmt.Errorf("%w: `stowage-deploy init` writes one", err))
		return out
	}
	raw := &App{Home: home, Cache: cache, UserHome: os.Getenv("HOME"), Env: vals}
	if !o.Releases {
		// no release taken: neither stowage nor the release keys are needed
	} else if cli, err := raw.releases(); err != nil {
		add("stowage", "", err)
	} else if err := cli.Capabilities(ctx); err != nil {
		add("stowage", "", err)
	} else {
		add("stowage", fmt.Sprintf("%s names %s", cli.Bin, stowagecli.Capability), nil)
	}
	if v, err := exec.CommandContext(ctx, tofu.Binary, "version").Output(); err != nil {
		add("opentofu", "", fmt.Errorf("%s version: %v: install OpenTofu", tofu.Binary, err))
	} else {
		add("opentofu", strings.SplitN(strings.TrimSpace(string(v)), "\n", 2)[0], nil)
	}
	a, err := load(home, cache)
	if err != nil {
		add(".env", "", err)
		return out
	}
	add(".env", "the tool's and "+a.P.Name()+"'s keys", nil)
	if o.Releases {
		fps, err := keyFingerprints(a)
		add("release keys", strings.Join(fps, ", "), err)
		if err != nil {
			fps = nil // the pins' signers are not judged against a partial list
		}
		for _, product := range pinnedProducts(home) {
			if !o.Pins {
				break
			}
			add("release "+product, "", nil)
			out[len(out)-1].Detail, out[len(out)-1].Err = a.doctorPin(ctx, product, fps)
		}
	}
	add("store", a.Store.Describe(), conditionalWrite(ctx, a.Store, a.Layout.Prefix))
	if err := a.preflight(ctx); err != nil {
		add("SSH_SOURCES", "", err)
	} else {
		add("SSH_SOURCES", "this machine admitted ("+a.Env.Or("PUBLIC_ADDRESS", "unset")+")", nil)
	}
	if a.Env.Get("AGE_RECIPIENTS") == "" {
		add("age", "AGE_RECIPIENTS unset: nothing is sealed (no backup of the operator's files, no backup settings)", nil)
	} else {
		add("age", a.identityFile(), opensSealed(a.keys()))
		if !o.SealsAfter {
			out[len(out)-1].Warn = operator.ClassicWarning(a.Env.Get("AGE_RECIPIENTS"))
		}
		add("recipients", "", nil)
		c := &out[len(out)-1]
		c.Detail, c.Warn, c.Err = recordedKeys(ctx, a.keys())
	}
	return out
}

// recordedKeys checks AGE_RECIPIENTS against the keys the store's sealed objects are sealed for,
// with the comparison and the refusal every backup and seal gives (operator.Keys.CompareSealedFor).
// A store whose backup identity's keys are not recorded passes with a note: recipients would make
// a new backup identity, as it cannot tell a key added from one removed.
func recordedKeys(ctx context.Context, k *operator.Keys) (detail, warn string, err error) {
	rec, err := k.CompareSealedFor(ctx)
	if err != nil {
		return "", "", err
	}
	if rec != nil {
		return fmt.Sprintf("AGE_RECIPIENTS are the %d key(s) the store's sealed objects are sealed for", len(rec)), "", nil
	}
	has, err := k.HasBackupIdentity(ctx)
	if err != nil {
		return "", "", err
	}
	if !has {
		return "no backup identity in the store yet: the first create, reconfigure, backup or backup import makes it and records AGE_RECIPIENTS", "", nil
	}
	return "the keys the store's sealed objects are sealed for are not recorded (a store made before stowage-deploy 0.9.0)",
		"stowage-deploy recipients would make a new backup identity on its first run, as it cannot tell a key added from one removed; nothing is refused until it records them", nil
}

// doctorPin checks product's pin: its release still signed by a release key (stowage resolve
// verified it; the pin's signer among fps, fps nil: not judged, the keys' own check failed), and
// its .env keys as every run checks them.
func (a *App) doctorPin(ctx context.Context, product string, fps []string) (string, error) {
	p, err := model.ReadPin(a.Home, product)
	if err != nil {
		return "", err
	}
	r, err := a.Releases.Resolve(ctx, stowagecli.Want{Repo: p.From, Version: p.Version, Channel: p.Channel, Revision: p.Revision, AllowYanked: true})
	if err != nil {
		return "", err
	}
	detail := fmt.Sprintf("%s (revision %d) on %s", p.Version, p.Revision, p.Channel)
	if r.Yanked {
		detail += ", yanked since it was pinned"
	}
	if fps != nil && !slices.Contains(fps, p.SignedBy) {
		return detail, fmt.Errorf("pinned as signed by %s, which RELEASE_PUBLIC_KEY_FILES does not hold: add that key, or pin the product again", p.SignedBy)
	}
	dir, err := roots.Ensure(ctx, a.Releases, a.Cache, p)
	if err != nil {
		return detail, err
	}
	d, err := Descriptor(dir, product)
	if err != nil {
		return detail, err
	}
	if _, err := a.envInputs(d); err != nil {
		return detail, err // the rule every run applies: required keys, with: pairs, file keys
	}
	return detail, nil
}

// keyFingerprints is each release key's sha256 of its DER public key, as a pin's SIGNED_BY names
// it (Stowage's signed_by).
func keyFingerprints(a *App) ([]string, error) {
	files, err := a.releaseKeys()
	if err != nil {
		return nil, err
	}
	if len(files) == 0 {
		return nil, errors.New("RELEASE_PUBLIC_KEY_FILES names no key: the release keys are the only trust")
	}
	var out []string
	for _, f := range files {
		b, err := os.ReadFile(f)
		if err != nil {
			return out, fmt.Errorf("RELEASE_PUBLIC_KEY_FILES: %w", err)
		}
		pub, err := publicKey(b)
		if err != nil {
			return out, fmt.Errorf("RELEASE_PUBLIC_KEY_FILES: %s: %v", f, err)
		}
		der, err := x509.MarshalPKIXPublicKey(pub) // re-marshalled, as Stowage's signed_by hashes it
		if err != nil {
			return out, fmt.Errorf("RELEASE_PUBLIC_KEY_FILES: %s: %v", f, err)
		}
		sum := sha256.Sum256(der)
		out = append(out, "sha256:"+hex.EncodeToString(sum[:]))
	}
	return out, nil
}

// publicKey is a PEM file's public key as Stowage reads a release key: its first block, a PUBLIC
// KEY (PKIX) or an RSA PUBLIC KEY (PKCS#1); any other first block is refused.
func publicKey(b []byte) (any, error) {
	blk, _ := pem.Decode(b)
	switch {
	case blk == nil:
		return nil, errors.New("no PEM block: not a public key")
	case blk.Type == "PUBLIC KEY":
		return x509.ParsePKIXPublicKey(blk.Bytes)
	case blk.Type == "RSA PUBLIC KEY":
		return x509.ParsePKCS1PublicKey(blk.Bytes)
	}
	return nil, fmt.Errorf("its first PEM block is %s, not PUBLIC KEY: Stowage reads the first block alone; keep the key alone in the file", blk.Type)
}

// pinnedProducts is the products pins/ holds, sorted.
func pinnedProducts(home string) []string {
	files, _ := filepath.Glob(filepath.Join(home, "pins", "*.env"))
	var out []string
	for _, f := range files {
		out = append(out, strings.TrimSuffix(filepath.Base(f), ".env"))
	}
	slices.Sort(out)
	return out
}

// conditionalWrite writes a probe object under prefix's reserved operator/ twice with PutNew, the
// second refused as the state lock and the backup identity need, then purges it (every version).
func conditionalWrite(ctx context.Context, s store.Store, prefix string) (err error) {
	b := make([]byte, 8)
	_, _ = rand.Read(b)
	key := prefix + "/operator/doctor-" + hex.EncodeToString(b)
	if err := s.PutNew(ctx, key, []byte("probe")); err != nil {
		return fmt.Errorf("a write to %s: %w", s.Describe(), err)
	}
	defer func() {
		if perr := s.Purge(context.WithoutCancel(ctx), key); perr != nil && err == nil {
			err = fmt.Errorf("the probe %s could not be removed (%v): delete it, and give the store's key the right to delete object versions", key, perr)
		}
	}()
	switch err := s.PutNew(ctx, key, []byte("probe")); {
	case errors.Is(err, store.ErrExists):
		return nil
	case err != nil:
		return fmt.Errorf("a second write to %s: %w", s.Describe(), err)
	default:
		return fmt.Errorf("%s does not honour conditional writes (If-None-Match: a second create of one key was not refused): the state lock and the backup identity need them; use a store that does", s.Describe())
	}
}

// opensSealed seals a probe for AGE_RECIPIENTS and opens it with AGE_IDENTITY_FILE: what bootstrap
// and restore do with the operator's files.
func opensSealed(k *operator.Keys) error {
	to, err := k.Operators()
	if err != nil {
		return err
	}
	sealed, err := operator.Seal([]byte("probe"), to)
	if err != nil {
		return err
	}
	ids, err := k.Identities()
	if err != nil {
		return err
	}
	if _, err := operator.Open(sealed, ids); err != nil {
		return fmt.Errorf("AGE_IDENTITY_FILE opens nothing sealed for AGE_RECIPIENTS (%v): give the identity of one of the recipients", err)
	}
	return nil
}
