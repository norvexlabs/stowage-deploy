// Package env reads dotenv files literally — never run as a script: the operator's configuration
// (.env) and the pins (pins/<product>.env).
package env

import (
	"bufio"
	"bytes"
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"sort"
	"strings"
)

var line = regexp.MustCompile(`^\s*(?:export\s+)?([A-Za-z_][A-Za-z0-9_]*)=(.*)$`)

// Read parses KEY=VALUE lines: the value as written (a pair of quotes around it taken off,
// nothing inside expanded), # comments and blank lines skipped, a trailing CR dropped, a leading
// ~/ the home directory.
func Read(path string) (map[string]string, error) {
	f, err := os.Open(path)
	if err != nil {
		return nil, err
	}
	defer f.Close()
	home, _ := os.UserHomeDir()
	return parse(f.Name(), bufio.NewScanner(f), home)
}

// Parse parses a dotenv's content as Read does, a leading ~/ the home directory's.
func Parse(name string, data []byte) (map[string]string, error) {
	home, _ := os.UserHomeDir()
	return parse(name, bufio.NewScanner(bytes.NewReader(data)), home)
}

// Raw parses a dotenv's content as Read does, a leading ~/ kept as written: what a value says,
// wherever the file is read.
func Raw(name string, data []byte) (map[string]string, error) {
	return parse(name, bufio.NewScanner(bytes.NewReader(data)), "")
}

func parse(name string, sc *bufio.Scanner, home string) (map[string]string, error) {
	out := map[string]string{}
	for n := 1; sc.Scan(); n++ {
		l := strings.TrimSuffix(sc.Text(), "\r")
		t := strings.TrimSpace(l)
		if t == "" || strings.HasPrefix(t, "#") {
			continue
		}
		m := line.FindStringSubmatch(l)
		if m == nil {
			return nil, fmt.Errorf("%s:%d: not KEY=VALUE", name, n)
		}
		v := Unquote(m[2])
		if home != "" {
			v = homes(v, home)
		}
		out[m[1]] = v
	}
	return out, sc.Err()
}

// Unquote takes a pair of matching quotes off a value, nothing else.
func Unquote(v string) string {
	if len(v) >= 2 && (v[0] == '"' && v[len(v)-1] == '"' || v[0] == '\'' && v[len(v)-1] == '\'') {
		return v[1 : len(v)-1]
	}
	return v
}

// Values is a read dotenv, with the checks every command makes of it.
type Values map[string]string

// Get is a value, empty when absent.
func (v Values) Get(k string) string { return v[k] }

// Or is a value, else def.
func (v Values) Or(k, def string) string {
	if s := v[k]; s != "" {
		return s
	}
	return def
}

// Require names every key among keys that is absent or empty.
func (v Values) Require(keys ...string) error {
	var missing []string
	for _, k := range keys {
		if v[k] == "" {
			missing = append(missing, k)
		}
	}
	if len(missing) > 0 {
		sort.Strings(missing)
		return fmt.Errorf(".env lacks %s", strings.Join(missing, " "))
	}
	return nil
}

// Home is path p, a leading ~/ the home directory's (as Read takes a value), else p as it is: each
// item of a list of paths (List) is one, since only the whole value's first is Read's.
func Home(p string) string {
	home, err := os.UserHomeDir()
	if err != nil || home == "" {
		return p
	}
	return homes(p, home)
}

// HomeOf is p, a leading ~/ home's (home non-empty), else p as it is.
func HomeOf(p, home string) string {
	if home == "" {
		return p
	}
	return homes(p, home)
}

func homes(p, home string) string {
	if r, ok := strings.CutPrefix(p, "~/"); ok {
		return filepath.Join(home, r)
	}
	return p
}

// Tilde is p as ~/… when it lies under home (an absolute path, home non-empty), else p as it is:
// the form a path takes where another operator's machine reads it, each expanding ~/ to its own
// home.
func Tilde(p, home string) string {
	if home == "" || !filepath.IsAbs(p) {
		return p
	}
	rel, err := filepath.Rel(home, p)
	if err != nil || rel == "." || !filepath.IsLocal(rel) {
		return p
	}
	return "~/" + filepath.ToSlash(rel)
}

// List is a comma-separated value, each item trimmed, empty ones dropped.
func List(s string) []string {
	var out []string
	for _, p := range strings.Split(s, ",") {
		if p = strings.TrimSpace(p); p != "" {
			out = append(out, p)
		}
	}
	return out
}

// Without takes every line setting key out of the dotenv at path, every other byte kept as
// written: the file replaced at once (a temporary file renamed over it, written as this user, its
// mode kept; the directory synced after, where its filesystem allows), a link followed to the file
// it names.
func Without(path, key string) error {
	real, err := filepath.EvalSymlinks(path)
	if err != nil {
		return err
	}
	fi, err := os.Stat(real)
	if err != nil {
		return err
	}
	b, err := os.ReadFile(real)
	if err != nil {
		return err
	}
	var out []byte
	for _, l := range bytes.SplitAfter(b, []byte("\n")) {
		if m := line.FindSubmatch(bytes.TrimRight(l, "\r\n")); m != nil && string(m[1]) == key {
			continue
		}
		out = append(out, l...)
	}
	f, err := os.CreateTemp(filepath.Dir(real), ".env-*")
	if err != nil {
		return err
	}
	defer os.Remove(f.Name())
	if _, err := f.Write(out); err != nil {
		f.Close()
		return err
	}
	if err := f.Chmod(fi.Mode().Perm()); err != nil {
		f.Close()
		return err
	}
	if err := f.Sync(); err != nil {
		f.Close()
		return err
	}
	if err := f.Close(); err != nil {
		return err
	}
	if err := os.Rename(f.Name(), real); err != nil {
		return err
	}
	// The file is replaced from here: the directory's sync is for durability alone, and a
	// filesystem that refuses it (some network or FUSE mounts) fails nothing.
	if d, err := os.Open(filepath.Dir(real)); err == nil {
		_ = d.Sync()
		d.Close()
	}
	return nil
}
