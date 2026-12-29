package app

import (
	"flag"
	"io"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

var updateGolden = flag.Bool("update", false, "rewrite the plain output's golden files")

// A check's lines and a changelog's sections, plain, are the golden's byte for byte.
func TestThePlainCheckAndChangelogAreTheGolden(t *testing.T) {
	var b strings.Builder
	PrintSections(&b, []Section{{Version: "1.2.0", Revision: 2, Text: "### Added\n\n- a thing\n"}, {Version: "1.3.0", Revision: 1, Yanked: true}})
	r, w, err := os.Pipe()
	if err != nil {
		t.Fatal(err)
	}
	stdout := os.Stdout
	os.Stdout = w
	done := make(chan []byte)
	go func() { o, _ := io.ReadAll(r); done <- o }()
	PrintCheck([]CheckLine{{Verdict: "ok", What: "a"}, {Verdict: "FAIL", What: "b"}, {Verdict: "SKIPPED", What: "c"}})
	os.Stdout = stdout
	w.Close()
	b.Write(<-done)
	golden(t, "plain.golden", b.String())
}

// golden compares got with testdata/name, rewritten under -update.
func golden(t *testing.T, name, got string) {
	t.Helper()
	path := filepath.Join("testdata", name)
	if *updateGolden {
		if err := os.WriteFile(path, []byte(got), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	want, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	if got != string(want) {
		t.Fatalf("plain output differs from %s (-update only for a deliberate change):\n%s", path, got)
	}
}
