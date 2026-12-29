package operator

import (
	"archive/tar"
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	pathpkg "path"
	"path/filepath"
	"regexp"
	"sort"
	"strings"

	"github.com/norvexlabs/stowage-deploy/internal/env"
	"github.com/norvexlabs/stowage-deploy/internal/model"
	"github.com/norvexlabs/stowage-deploy/internal/store"
	"github.com/norvexlabs/stowage-deploy/internal/ui"
)

// The operator's files are sealed whole for AGE_RECIPIENTS in the store, with a manifest of their
// names: .env, the stacks, the pins, the files .env names, the operator files the deployments'
// options and env keys keep. Each is named relative to the operator's directory, or "~/…" under
// the home directory — written back there on any machine, .env unchanged. Bootstrap reads the
// manifest alone: no descriptor or pin is needed before it.

// maxFile bounds each file sealed: they are keys and settings, never data.
const maxFile = 1 << 20

// ManifestName is the manifest's name in the archive.
const ManifestName = ".stowage-deploy-manifest.json"

// manifest is the archive's list of its files.
type manifest struct {
	Format int      `json:"format"`
	Files  []string `json:"files"`
	// Patterns is the options' operator files ("{slug}" any slug) the files may be of.
	Patterns []string `json:"patterns,omitempty"`
}

// Files is the operator's files on one machine.
type Files struct {
	// Dir is the operator's directory (where .env is).
	Dir string
	// UserHome is the home directory a "~/" name is under.
	UserHome string
	Keys     *Keys
}

// DefaultSSHKey is the operator's SSH key when .env names none.
const DefaultSSHKey = "~/.ssh/id_ed25519"

// allowed is whether bootstrap writes a file of the archive: in the home directory, one the sealed
// .env names (or the key whose .pub it is); in the operator's directory, .env, a stack, a pin, a
// file .env names, an option's operator file — never in a dot-directory (.cache, .git…), nothing
// else, whatever the manifest lists. An archive is sealed for public recipients, not signed: what
// it holds is never taken on its word.
func allowed(name string, named map[string]bool, patterns []*regexp.Regexp) error {
	if strings.HasPrefix(name, "~/") {
		if named[name] || named[strings.TrimSuffix(name, ".pub")] {
			return nil
		}
		return errors.New("in the home directory, and the sealed .env names no such file")
	}
	if name == ".env" {
		return nil
	}
	for _, part := range strings.Split(name, "/") {
		if strings.HasPrefix(part, ".") {
			return errors.New("in a dot-directory or a dot-file")
		}
	}
	dir, base := pathpkg.Split(name)
	switch {
	case dir == "stacks/" && strings.HasSuffix(base, ".yaml"):
		return nil
	case dir == "pins/" && strings.HasSuffix(base, ".env"):
		return nil
	case named[name], named[strings.TrimSuffix(name, ".pub")]:
		return nil
	}
	for _, re := range patterns {
		if re.MatchString(name) {
			return nil
		}
	}
	return errors.New("not a file stowage-deploy seals (.env, stacks/*.yaml, pins/*.env, a file .env names, an option's operator file)")
}

// FileName is a path as .env or a descriptor writes it, as an archive name: "~/…" or relative to
// the operator's directory, cleaned; an absolute path (another machine has none) is refused.
func FileName(v string) (string, error) { return fileName(v) }

// fileName is a .env path as an archive name: "~/…" or relative to the operator's directory,
// cleaned.
func fileName(v string) (string, error) {
	base, rel := "", v
	if r, ok := strings.CutPrefix(v, "~/"); ok {
		base, rel = "~/", r
	}
	rel = filepath.Clean(rel)
	if !filepath.IsLocal(rel) {
		return "", errors.New("give it relative to the operator's directory or as ~/…: it is sealed and written back there on any machine")
	}
	return base + filepath.ToSlash(rel), nil
}

// pathOf is where an archive name is on this machine, refusing one that would leave the operator's
// directory or the home directory.
func pathOf(dir, userHome, name string) (string, error) {
	base, rel := dir, name
	if r, ok := strings.CutPrefix(name, "~/"); ok {
		if userHome == "" {
			return "", fmt.Errorf("%s: no home directory here ($HOME)", name)
		}
		base, rel = userHome, r
	}
	rel = filepath.FromSlash(rel)
	if !filepath.IsLocal(rel) {
		return "", fmt.Errorf("%q: not a path inside the operator's directory or the home directory", name)
	}
	return filepath.Join(base, rel), nil
}

func dedup(sorted []string) []string {
	var out []string
	for i, s := range sorted {
		if i == 0 || s != sorted[i-1] {
			out = append(out, s)
		}
	}
	return out
}

// Seal stores the files named (archive names, FileName's), sealed for AGE_RECIPIENTS with their
// manifest: a new version each time (a versioned bucket keeps the earlier ones).
func (f *Files) Seal(ctx context.Context, names, patterns []string) error {
	names = append([]string{".env"}, names...)
	sort.Strings(names)
	names = dedup(names)
	var b bytes.Buffer
	tw := tar.NewWriter(&b)
	add := func(name string, body []byte) error {
		if err := tw.WriteHeader(&tar.Header{Name: name, Mode: 0o600, Size: int64(len(body)), Typeflag: tar.TypeReg}); err != nil {
			return err
		}
		_, err := tw.Write(body)
		return err
	}
	for _, p := range patterns {
		if _, err := patternRe(p); err != nil {
			return err
		}
	}
	m, _ := json.Marshal(manifest{Format: 1, Files: names, Patterns: patterns})
	if err := add(ManifestName, m); err != nil {
		return err
	}
	for _, name := range names {
		if name == ManifestName {
			return fmt.Errorf("%s: the manifest's own name", name)
		}
		p, err := pathOf(f.Dir, f.UserHome, name)
		if err != nil {
			return err
		}
		body, err := os.ReadFile(p)
		if err != nil {
			return fmt.Errorf("the operator's files: %w", err)
		}
		if len(body) > maxFile {
			return fmt.Errorf("%s: over %d bytes (a key or a setting is never that large)", p, maxFile)
		}
		if err := add(name, body); err != nil {
			return err
		}
	}
	if err := tw.Close(); err != nil {
		return err
	}
	to, _, err := f.Keys.recipients()
	if err != nil {
		return err
	}
	sealed, err := Seal(b.Bytes(), to)
	if err != nil {
		return err
	}
	if err := f.Keys.Store.Put(ctx, f.Keys.Layout.OperatorFiles(), sealed); err != nil {
		return fmt.Errorf("the operator's files: %w", err)
	}
	ui.Ok("the operator's files sealed in the store: %d file(s)", len(names))
	return nil
}

// Bootstrap makes Dir an operator's directory again: the operator's files fetched from the store,
// opened with the operator's age identity and written where they were. The archive is taken for
// what its manifest lists, each file there once, .env among them, and nothing else. A "~/" name
// is taken only when the sealed .env names that file (or the key whose .pub it is): an archive
// anyone can seal for the recipients never writes elsewhere in the home directory. A file already
// there is kept when it holds the same bytes and refuses the whole bootstrap when it differs;
// nothing is written until everything is checked.
func (f *Files) Bootstrap(ctx context.Context) error {
	key := f.Keys.Layout.OperatorFiles()
	sealed, err := f.Keys.Store.Get(ctx, key)
	if errors.Is(err, store.ErrNotFound) {
		return fmt.Errorf("%s: not in the store read, %s (sealed there by create, reconfigure, backup): another store, or another STATE_PREFIX, may hold it", key, f.Keys.Store.Describe())
	}
	if err != nil {
		return err
	}
	ids, err := f.Keys.Identities()
	if err != nil {
		return err
	}
	tarball, err := Open(sealed, ids)
	if err != nil {
		return fmt.Errorf("the operator's files: not for this age identity: %w", err)
	}
	files := map[string][]byte{}
	tr := tar.NewReader(bytes.NewReader(tarball))
	for {
		h, err := tr.Next()
		if err == io.EOF {
			break
		}
		if err != nil {
			return fmt.Errorf("the operator's files: %w", err)
		}
		if _, dup := files[h.Name]; h.Typeflag != tar.TypeReg || h.Size > maxFile || dup {
			return fmt.Errorf("the operator's files: %q is not a sealed file", h.Name)
		}
		data, err := io.ReadAll(tr)
		if err != nil {
			return err
		}
		files[h.Name] = data
	}
	var m manifest
	if err := json.Unmarshal(files[ManifestName], &m); err != nil || m.Format != 1 {
		return errors.New("the operator's files: no manifest of format 1 among them: refused, nothing written")
	}
	delete(files, ManifestName)
	listed := map[string]bool{}
	for _, n := range m.Files {
		listed[n] = true
		if _, ok := files[n]; !ok {
			return fmt.Errorf("the operator's files: %s is in the manifest, not in the archive: refused, nothing written", n)
		}
	}
	dotenv, ok := files[".env"]
	if !ok {
		return errors.New("the operator's files: no .env among them")
	}
	raw, err := env.Raw(".env", dotenv)
	if err != nil {
		return fmt.Errorf("the sealed .env: %w", err)
	}
	named := map[string]bool{}
	for _, v := range raw {
		for _, item := range env.List(v) {
			if n, err := fileName(item); err == nil {
				named[n] = true
			}
		}
	}
	if raw["SSH_KEY_FILE"] == "" {
		named[DefaultSSHKey] = true // the key the tool takes when .env names none
	}
	var patterns []*regexp.Regexp
	for _, p := range m.Patterns {
		re, err := patternRe(p)
		if err != nil {
			return fmt.Errorf("the operator's files: %w: refused, nothing written", err)
		}
		patterns = append(patterns, re)
	}
	type file struct {
		name, path string
		data       []byte
	}
	var write []file
	var kept, differ []string
	names := make([]string, 0, len(files))
	for n := range files {
		names = append(names, n)
	}
	sort.Strings(names)
	for _, name := range names {
		if !listed[name] {
			return fmt.Errorf("the operator's files: %q is not in their manifest: refused, nothing written", name)
		}
		if err := allowed(name, named, patterns); err != nil {
			return fmt.Errorf("the operator's files: %q: %v: refused, nothing written", name, err)
		}
		path, err := pathOf(f.Dir, f.UserHome, name)
		if err != nil {
			return err
		}
		switch have, err := os.ReadFile(path); {
		case err == nil && bytes.Equal(have, files[name]):
			kept = append(kept, name)
		case err == nil:
			differ = append(differ, path)
		case errors.Is(err, os.ErrNotExist):
			write = append(write, file{name, path, files[name]})
		default:
			return err
		}
	}
	if len(differ) > 0 {
		return fmt.Errorf("already here and different (nothing written: move them away to take the sealed ones): %s", strings.Join(differ, ", "))
	}
	var written []string
	for _, w := range write {
		if err := model.WriteFile(w.path, w.data, 0o600); err != nil {
			if len(written) > 0 {
				return fmt.Errorf("%s: %w (written before it: %s; run it again once fixed)", w.path, err, strings.Join(written, ", "))
			}
			return fmt.Errorf("%s: %w", w.path, err)
		}
		written = append(written, w.name)
		ui.Ok("written: %s", w.path)
	}
	if len(kept) > 0 {
		ui.Say("already here, the same: %s", strings.Join(kept, ", "))
	}
	return nil
}

var slugPart = `[a-z](?:[a-z0-9-]{0,30}[a-z0-9])?`

// patternRe is an option's operator file pattern's names: "{slug}" any slug, the rest as written;
// a pattern leaving the operator's directory is refused.
func patternRe(p string) (*regexp.Regexp, error) {
	name, err := fileName(strings.ReplaceAll(p, "{slug}", "x"))
	if err != nil || strings.HasPrefix(name, "~/") {
		return nil, fmt.Errorf("operator file %q: a path inside the operator's directory", p)
	}
	parts := strings.Split(p, "{slug}")
	for i := range parts {
		parts[i] = regexp.QuoteMeta(parts[i])
	}
	return regexp.Compile("^" + strings.Join(parts, slugPart) + "$")
}
