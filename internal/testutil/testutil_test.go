package testutil

import (
	"io/fs"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"strings"
	"testing"
)

// A program a test runs is written by WriteExecutable alone (an executable mode given to
// os.WriteFile is the other way).
func TestNoTestWritesAProgramWithWriteFile(t *testing.T) {
	t.Parallel()
	bad := regexp.MustCompile(`os\.WriteFile\([^\n]*0o?7[0-7][0-7]\)`)
	root := filepath.Join("..", "..")
	err := filepath.WalkDir(root, func(p string, e fs.DirEntry, err error) error {
		if err != nil || e.IsDir() || !strings.HasSuffix(p, "_test.go") {
			return err
		}
		b, err := os.ReadFile(p)
		if err != nil {
			return err
		}
		if m := bad.Find(b); m != nil && filepath.Base(p) != "testutil_test.go" {
			t.Errorf("%s: %s: write it with testutil.WriteExecutable", p, m)
		}
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
}

func TestWriteExecutableRuns(t *testing.T) {
	t.Parallel()
	p := filepath.Join(t.TempDir(), "x")
	if err := WriteExecutable(p, []byte("#!/bin/sh\necho ran\n")); err != nil {
		t.Fatal(err)
	}
	if out, err := exec.Command(p).Output(); err != nil || string(out) != "ran\n" {
		t.Fatalf("%q %v", out, err)
	}
}
