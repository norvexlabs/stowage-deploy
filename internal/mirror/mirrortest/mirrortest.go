// Package mirrortest is a local fake of a provider's signed GitHub release, for the tests of the
// mirror and of the flows that install through it: a gpg key made in a temporary keyring, a zip,
// its sums signed by that key. Only test files import it.
package mirrortest

import (
	"archive/zip"
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"sort"
	"strings"
	"testing"
)

// Repo and Version are the release FakeRelease makes: norvexlabs/stowage's provider.
const Repo, Version = "norvexlabs/terraform-provider-stowage", "0.10.0"

// Release is a provider's release: its files by "<repo>/<tag>/<name>", its key at KeyPath.
type Release struct {
	Files   map[string][]byte
	Key     []byte
	KeyPath string
}

func (r *Release) Asset(_ context.Context, repo, tag, name string) ([]byte, error) {
	b, ok := r.Files[repo+"/"+tag+"/"+name]
	if !ok {
		return nil, fmt.Errorf("%s: 404", name)
	}
	return b, nil
}

func (r *Release) File(_ context.Context, _, _, path string) ([]byte, error) {
	if path != r.KeyPath {
		return nil, fmt.Errorf("%s: 404", path)
	}
	return r.Key, nil
}

// GPGHome is a keyring made for the test: a signing key, its fingerprint, its armored export. The
// test is skipped without gpg and gpgv.
func GPGHome(t *testing.T, uid string) (home, fpr string, armored []byte) {
	t.Helper()
	for _, tool := range []string{"gpg", "gpgv"} {
		if _, err := exec.LookPath(tool); err != nil {
			t.Skipf("%s is not on PATH", tool)
		}
	}
	home = t.TempDir()
	if err := os.Chmod(home, 0o700); err != nil {
		t.Fatal(err)
	}
	run := func(args ...string) []byte {
		t.Helper()
		out, err := exec.Command("gpg", append([]string{"--batch", "--no-tty", "--homedir", home, "--pinentry-mode", "loopback", "--passphrase", ""}, args...)...).Output()
		if err != nil {
			t.Fatalf("gpg %v: %v", args, err)
		}
		return out
	}
	run("--quick-gen-key", uid, "ed25519", "sign", "never")
	for l := range strings.SplitSeq(string(run("--with-colons", "--list-keys")), "\n") {
		if f := strings.Split(l, ":"); f[0] == "fpr" && fpr == "" {
			fpr = f[9]
		}
	}
	return home, fpr, run("--armor", "--export")
}

// Sign is data's detached signature by home's key.
func Sign(t *testing.T, home string, data []byte) []byte {
	t.Helper()
	in := filepath.Join(t.TempDir(), "SUMS")
	if err := os.WriteFile(in, data, 0o600); err != nil {
		t.Fatal(err)
	}
	out, err := exec.Command("gpg", "--batch", "--no-tty", "--homedir", home, "--pinentry-mode", "loopback", "--passphrase", "", "--detach-sign", "--output", "-", in).Output()
	if err != nil {
		t.Fatal(err)
	}
	return out
}

// Provider is the fake release's provider binary: what OpenTofu installs from it.
const Provider = "#!/bin/sh\nexit 1\n"

// Zip is a zip of files (name → content), its entries in name order: the same bytes every run.
func Zip(t *testing.T, files map[string]string) []byte {
	t.Helper()
	names := make([]string, 0, len(files))
	for n := range files {
		names = append(names, n)
	}
	sort.Strings(names)
	var b bytes.Buffer
	w := zip.NewWriter(&b)
	for _, n := range names {
		f, err := w.Create(n)
		if err == nil {
			_, err = f.Write([]byte(files[n]))
		}
		if err != nil {
			t.Fatal(err)
		}
	}
	if err := w.Close(); err != nil {
		t.Fatal(err)
	}
	return b.Bytes()
}

// FakeRelease is a release of norvexlabs/stowage Version for goos/goarch, signed by home's key,
// its key served at keyPath. Its provider is a script that fails: OpenTofu installs it, never runs
// it.
func FakeRelease(t *testing.T, home string, key []byte, keyPath, goos, goarch string) *Release {
	t.Helper()
	base := "terraform-provider-stowage_" + Version
	z := Zip(t, map[string]string{"terraform-provider-stowage_v" + Version: Provider})
	sum := sha256.Sum256(z)
	sums := []byte(hex.EncodeToString(sum[:]) + "  " + base + "_" + goos + "_" + goarch + ".zip\n")
	p := Repo + "/v" + Version + "/"
	return &Release{Key: key, KeyPath: keyPath, Files: map[string][]byte{
		p + base + "_SHA256SUMS": sums, p + base + "_SHA256SUMS.sig": Sign(t, home, sums),
		p + base + "_" + goos + "_" + goarch + ".zip": z,
	}}
}
