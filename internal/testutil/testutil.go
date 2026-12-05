// Package testutil is what the tests share.
package testutil

import (
	"bytes"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"reflect"
	"sort"
	"strings"
)

// WriteExecutable writes a program a test runs, through a child that writes it: a child another
// parallel test forks holds every descriptor of the process until it execs, and a program held open
// for writing by this process cannot run (ETXTBSY).
func WriteExecutable(path string, data []byte) error {
	cmd := exec.Command("/bin/sh", "-c", `/bin/cat >"$1" && /bin/chmod 755 "$1"`, "sh", path) // absolute: a test may set its own PATH
	cmd.Stdin = bytes.NewReader(data)
	if out, err := cmd.CombinedOutput(); err != nil {
		return fmt.Errorf("write %s: %w: %s", path, err, out)
	}
	return nil
}

// Machine is Stowage's machine object name as Stowage prints it, every field set: the copy of its
// internal/install/testdata/machine/<name>.json in testdata/machine (test/stack-sync.sh compares
// them).
func Machine(name string) ([]byte, error) {
	root, err := ModuleRoot()
	if err != nil {
		return nil, err
	}
	return os.ReadFile(filepath.Join(root, "testdata", "machine", name+".json"))
}

// ModuleRoot is the directory holding go.mod, from the test's working directory (its package's)
// up: the source path built into the binary is no file path under -trimpath.
func ModuleRoot() (string, error) {
	d, err := os.Getwd()
	if err != nil {
		return "", err
	}
	for {
		if _, err := os.Stat(filepath.Join(d, "go.mod")); err == nil {
			return d, nil
		}
		up := filepath.Dir(d)
		if up == d {
			return "", fmt.Errorf("no go.mod above the working directory")
		}
		d = up
	}
}

// Unprinted is the keys (.a.b; a list's elements as one) type t reads from JSON that doc, decoded
// into any, does not hold.
func Unprinted(t reflect.Type, doc any) []string {
	var out []string
	unprinted(t, doc, "", &out)
	sort.Strings(out)
	return out
}

func unprinted(t reflect.Type, doc any, at string, out *[]string) {
	for t.Kind() == reflect.Pointer {
		t = t.Elem()
	}
	switch t.Kind() {
	case reflect.Struct:
		m, _ := doc.(map[string]any)
		for i := 0; i < t.NumField(); i++ {
			f := t.Field(i)
			name, _, _ := strings.Cut(f.Tag.Get("json"), ",")
			if name == "" || name == "-" {
				continue
			}
			v, ok := m[name]
			if !ok {
				*out = append(*out, at+"."+name)
				continue
			}
			unprinted(f.Type, v, at+"."+name, out)
		}
	case reflect.Slice:
		if l, _ := doc.([]any); len(l) > 0 {
			unprinted(t.Elem(), l[0], at+"[]", out)
		}
	case reflect.Map:
		if m, _ := doc.(map[string]any); len(m) > 0 {
			for _, k := range sortedKeys(m) {
				unprinted(t.Elem(), m[k], at+".*", out)
				break
			}
		}
	}
}

// Extra is the keys a fake's object doc prints that Stowage's object golden does not, or prints
// as another kind of JSON value (a fake answers nothing Stowage would not).
func Extra(doc, golden any) []string {
	var out []string
	extra(doc, golden, "", &out)
	sort.Strings(out)
	return out
}

func extra(doc, golden any, at string, out *[]string) {
	switch d := doc.(type) {
	case map[string]any:
		g, ok := golden.(map[string]any)
		if !ok {
			*out = append(*out, at+" (an object)")
			return
		}
		for _, k := range sortedKeys(d) {
			gv, ok := g[k]
			if !ok {
				*out = append(*out, at+"."+k)
				continue
			}
			extra(d[k], gv, at+"."+k, out)
		}
	case []any:
		g, ok := golden.([]any)
		if !ok {
			*out = append(*out, at+" (a list)")
			return
		}
		for _, e := range d {
			if len(g) > 0 {
				extra(e, g[0], at+"[]", out)
			}
		}
	default:
		if golden != nil && doc != nil && reflect.TypeOf(doc) != reflect.TypeOf(golden) {
			*out = append(*out, fmt.Sprintf("%s (%T, Stowage prints %T)", at, doc, golden))
		}
	}
}

func sortedKeys(m map[string]any) []string {
	var k []string
	for x := range m {
		k = append(k, x)
	}
	sort.Strings(k)
	return k
}

// NeedTofu skips a test that runs OpenTofu when no tofu is on the path; with
// STOWAGE_DEPLOY_REQUIRE_TOFU set (make check), it fails instead: a skipped flow test is no pass.
func NeedTofu(t interface {
	Helper()
	Skip(...any)
	Fatal(...any)
}) {
	t.Helper()
	if _, err := exec.LookPath("tofu"); err != nil {
		if os.Getenv("STOWAGE_DEPLOY_REQUIRE_TOFU") != "" {
			t.Fatal("tofu is not on PATH, and STOWAGE_DEPLOY_REQUIRE_TOFU is set")
		}
		t.Skip("tofu is not on PATH")
	}
}
