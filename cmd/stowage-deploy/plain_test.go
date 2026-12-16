package main

import (
	"flag"
	"io"
	"os"
	"path/filepath"
	"testing"
)

var update = flag.Bool("update", false, "rewrite the plain output's golden files")

// The help's plain text, the top one and a command's, is the golden's byte for byte.
func TestThePlainHelpIsTheGolden(t *testing.T) {
	var all []byte
	for _, args := range [][]string{{"--help"}, {"list", "--help"}, {"pin", "-h"}} {
		root := newRoot()
		root.SetArgs(args)
		r, w, err := os.Pipe()
		if err != nil {
			t.Fatal(err)
		}
		stderr := os.Stderr
		os.Stderr = w
		done := make(chan []byte)
		go func() { b, _ := io.ReadAll(r); done <- b }()
		err = run(root)
		os.Stderr = stderr
		w.Close()
		if err != nil {
			t.Fatalf("%v: %v", args, err)
		}
		all = append(all, <-done...)
	}
	path := filepath.Join("testdata", "help.golden")
	if *update {
		if err := os.WriteFile(path, all, 0o644); err != nil {
			t.Fatal(err)
		}
	}
	want, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	if string(all) != string(want) {
		t.Fatalf("the plain help differs from %s (-update only for a deliberate change):\n%s", path, all)
	}
}
