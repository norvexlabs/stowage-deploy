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
		if strings.HasPrefix(v, "~/") && home != "" {
			v = filepath.Join(home, v[2:])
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
