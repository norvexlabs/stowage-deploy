// Package roots is a product's OpenTofu package on this machine: unpacked once per digest into
// the cache by `stowage fetch` (its signature checked by Stowage), read-only and shared by every
// deployment; and the working copy of it a unit runs in, which holds the deployer's override.
package roots

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"io"
	"io/fs"
	"os"
	"path/filepath"
	"regexp"
	"strings"

	"github.com/norvexlabs/stowage-deploy/internal/model"
	"github.com/norvexlabs/stowage-deploy/internal/stowagecli"
)

var hexRe = regexp.MustCompile(`^[0-9a-f]{64}$`)

// Dir is where the package of digest hex is unpacked: <cache>/roots/<hex>.
func Dir(cache, hex string) string { return filepath.Join(cache, "roots", hex) }

// Fetch unpacks the release w's package into the cache and returns its directory and what
// Stowage answered. A package already there is kept as it is (one digest, one content).
func Fetch(ctx context.Context, rel stowagecli.Releases, cache string, w stowagecli.Want) (string, *stowagecli.Release, error) {
	base := filepath.Join(cache, "roots")
	if err := os.MkdirAll(base, 0o700); err != nil {
		return "", nil, err
	}
	tmp, err := os.MkdirTemp(base, ".fetch-")
	if err != nil {
		return "", nil, err
	}
	defer os.RemoveAll(tmp)
	r, err := rel.Fetch(ctx, w, filepath.Join(tmp, "p"))
	if err != nil {
		return "", nil, err
	}
	_, hex, _ := strings.Cut(r.OpenTofu, "@sha256:")
	if !hexRe.MatchString(hex) {
		return "", nil, fmt.Errorf("stowage fetch %s %s: %q is no package by digest", w.Repo, w.Version, r.OpenTofu)
	}
	dir := Dir(cache, hex)
	if _, err := os.Stat(dir); err == nil {
		return dir, r, nil
	}
	p := filepath.Join(tmp, "p")
	if err := readOnly(p); err != nil {
		return "", nil, err
	}
	// A rename is whole: another run that unpacked the same digest first leaves its directory,
	// which holds the same content.
	if err := os.Rename(p, dir); err != nil {
		if _, serr := os.Stat(dir); serr == nil {
			return dir, r, nil
		}
		return "", nil, err
	}
	return dir, r, nil
}

// Ensure is a pin's package in the cache: fetched again (the pin's release, its revision and
// channel) when it is not there, and refused unless the release still names the pinned package.
func Ensure(ctx context.Context, rel stowagecli.Releases, cache string, p *model.Pin) (string, error) {
	hex := p.Digest()
	if !hexRe.MatchString(hex) {
		return "", fmt.Errorf("the pin of %s names no package by digest (%q)", p.Product, p.OpenTofu)
	}
	dir := Dir(cache, hex)
	if _, err := os.Stat(dir); err == nil {
		return dir, nil
	}
	if rel == nil {
		return "", fmt.Errorf("%s is not in the cache, and there is no stowage to fetch it with", p.OpenTofu)
	}
	// The pinned release is taken again even if it was yanked since: deployments made at it still run it.
	got, r, err := Fetch(ctx, rel, cache, stowagecli.Want{Repo: p.From, Version: p.Version, Revision: p.Revision, Channel: p.Channel, AllowYanked: true})
	if err != nil {
		return "", err
	}
	if r.OpenTofu != p.OpenTofu {
		return "", fmt.Errorf("%s %s revision %d on %s now names the package %s, not the pinned %s: a published release never changes; ask its publisher", p.From, p.Version, p.Revision, p.Channel, r.OpenTofu, p.OpenTofu)
	}
	return got, nil
}

// skipped is what a working copy never takes from a package directory, what Stowage never packages:
// an operator's own OpenTofu data and CLI configuration, a repository, states, variable values
// (OpenTofu would load a terraform.tfvars over the deployer's variables), backend settings, crash
// logs and override files (the deployer writes its own).
func skipped(name string, dir bool) bool {
	if dir {
		return name == ".terraform" || name == ".terraform.d" || name == ".git"
	}
	switch name {
	case ".terraformrc", "terraform.rc", ".tofurc", "tofu.rc", "crash.log":
		return true
	}
	n := strings.TrimSuffix(name, ".json")
	return n == "override.tf" || n == "override.tofu" || strings.HasSuffix(n, "_override.tf") || strings.HasSuffix(n, "_override.tofu") ||
		strings.HasSuffix(n, ".tfstate") || strings.Contains(n, ".tfstate.") ||
		strings.HasSuffix(n, ".tfvars") || strings.HasSuffix(name, ".tfbackend") ||
		(strings.HasPrefix(name, "crash.") && strings.HasSuffix(name, ".log"))
}

// each calls f for every directory and file of the package directory src a working copy takes,
// in lexical order: rel its path under src, fi what it is (a link: the file it names). With strict
// (a published package, which never holds them), what a copy leaves out is refused instead.
func each(src string, strict bool, f func(rel, path string, fi fs.FileInfo) error) error {
	return filepath.WalkDir(src, func(p string, e fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		rel, err := filepath.Rel(src, p)
		if err != nil {
			return err
		}
		if rel != "." && skipped(e.Name(), e.IsDir()) {
			if strict {
				return fmt.Errorf("%s: a published package holding what Stowage never packages (OpenTofu's data or CLI configuration, a repository, a state, variable values, backend settings, a crash log or an override file), which a working copy would leave out: refused", p)
			}
			if e.IsDir() {
				return fs.SkipDir
			}
			return nil
		}
		fi, err := os.Stat(p) // a link: the file it names
		if err != nil {
			return fmt.Errorf("%s: %w", p, err)
		}
		if !fi.IsDir() && !fi.Mode().IsRegular() {
			return fmt.Errorf("%s: not a regular file (a package holds directories and files alone)", p)
		}
		if fi.IsDir() && !e.IsDir() {
			return fmt.Errorf("%s: a link to a directory (a package's links name files)", p)
		}
		return f(rel, p, fi)
	})
}

// Key is what names a working copy of the package directory src: a digest of every directory and
// file a copy takes, their modes and contents.
func Key(src string) (string, error) {
	h := sha256.New()
	err := each(src, false, func(rel, p string, fi fs.FileInfo) error {
		fmt.Fprintf(h, "%q %o %t\n", filepath.ToSlash(rel), fi.Mode().Perm(), fi.IsDir())
		if fi.IsDir() {
			return nil
		}
		f, err := os.Open(p)
		if err != nil {
			return err
		}
		defer f.Close()
		n, err := io.Copy(h, f)
		fmt.Fprintf(h, "\n%d\n", n)
		return err
	})
	return hex.EncodeToString(h.Sum(nil)), err
}

var keyRe = regexp.MustCompile(`^[a-z0-9-]+$`)

// Work is the working copy named key of the package directory src: <cache>/work/<key>, made once
// whole (a copy beside it, renamed) and never written again but for the deployer's own override,
// so runs of any deployment share it, two at once included. strict: src is a published package
// (Copy).
func Work(cache, src, key string, strict bool) (string, error) {
	if !keyRe.MatchString(key) {
		return "", fmt.Errorf("working copy %q: not a key", key)
	}
	dir := filepath.Join(cache, "work", key)
	if _, err := os.Stat(dir); err == nil {
		return dir, nil
	}
	if err := os.MkdirAll(filepath.Dir(dir), 0o700); err != nil {
		return "", err
	}
	tmp, err := os.MkdirTemp(filepath.Dir(dir), ".copy-")
	if err != nil {
		return "", err
	}
	defer os.RemoveAll(tmp)
	if err := Copy(src, filepath.Join(tmp, "w"), strict); err != nil {
		return "", err
	}
	if err := os.Rename(filepath.Join(tmp, "w"), dir); err != nil {
		if _, serr := os.Stat(dir); serr == nil {
			return dir, nil
		}
		return "", err
	}
	return dir, nil
}

// WorkDev is a working copy of the local package directory src, named by the content of the copy
// itself (<cache>/work/dev-<digest><suffix>), so an edit made while it is copied never leaves a copy
// under another content's name. Old copies are never read again once src changes; they can be
// removed whenever no run is going.
func WorkDev(cache, src, suffix string) (string, error) {
	base := filepath.Join(cache, "work")
	if err := os.MkdirAll(base, 0o700); err != nil {
		return "", err
	}
	tmp, err := os.MkdirTemp(base, ".copy-")
	if err != nil {
		return "", err
	}
	defer os.RemoveAll(tmp)
	w := filepath.Join(tmp, "w")
	if err := Copy(src, w, false); err != nil {
		return "", err
	}
	k, err := Key(w)
	if err != nil {
		return "", err
	}
	dir := filepath.Join(base, "dev-"+k+suffix)
	if _, err := os.Stat(dir); err == nil {
		return dir, nil
	}
	if err := os.Rename(w, dir); err != nil {
		if _, serr := os.Stat(dir); serr == nil {
			return dir, nil
		}
		return "", err
	}
	return dir, nil
}

// Private is a working copy of src of its own (<cache>/work/.private-*/w), for a run that may write
// to it (stowage-deploy tf); the caller removes its parent directory.
func Private(cache, src string, strict bool) (string, error) {
	base := filepath.Join(cache, "work")
	if err := os.MkdirAll(base, 0o700); err != nil {
		return "", err
	}
	tmp, err := os.MkdirTemp(base, ".private-")
	if err != nil {
		return "", err
	}
	w := filepath.Join(tmp, "w")
	if err := Copy(src, w, strict); err != nil {
		os.RemoveAll(tmp)
		return "", err
	}
	return w, nil
}

// Check refuses a published package dir holding what a working copy leaves out.
func Check(dir string) error {
	return each(dir, true, func(string, string, fs.FileInfo) error { return nil })
}

// Copy makes dst, which must not exist, a writable copy of the package directory src: the
// directories and files each takes, a link copied as the file it names. strict: src is a published
// package, refused if it holds what a copy leaves out.
func Copy(src, dst string, strict bool) error {
	return each(src, strict, func(rel, p string, fi fs.FileInfo) error {
		to := filepath.Join(dst, rel)
		if fi.IsDir() {
			if rel == "." {
				return os.Mkdir(to, 0o700)
			}
			return os.MkdirAll(to, 0o700)
		}
		return copyFile(p, to, fi.Mode().Perm()|0o600)
	})
}

func copyFile(from, to string, mode fs.FileMode) error {
	in, err := os.Open(from)
	if err != nil {
		return err
	}
	defer in.Close()
	out, err := os.OpenFile(to, os.O_WRONLY|os.O_CREATE|os.O_EXCL, mode)
	if err != nil {
		return err
	}
	if _, err := io.Copy(out, in); err != nil {
		out.Close()
		return err
	}
	return out.Close()
}

// readOnly takes the write bits off every file under dir: a package in the cache is never
// written to. Its directories stay the owner's to write, so the cache can be removed.
func readOnly(dir string) error {
	return filepath.WalkDir(dir, func(p string, e fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		if e.IsDir() {
			return os.Chmod(p, 0o700)
		}
		fi, err := e.Info()
		if err != nil {
			return err
		}
		return os.Chmod(p, fi.Mode().Perm()&^0o222)
	})
}
