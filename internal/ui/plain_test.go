package ui

import (
	"flag"
	"io"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

var update = flag.Bool("update", false, "rewrite the plain output's golden files")

// stderrOf is what f writes to standard error.
func stderrOf(t *testing.T, f func()) string {
	t.Helper()
	r, w, err := os.Pipe()
	if err != nil {
		t.Fatal(err)
	}
	stderr := os.Stderr
	os.Stderr = w
	done := make(chan []byte)
	go func() { b, _ := io.ReadAll(r); done <- b }()
	f()
	os.Stderr = stderr
	w.Close()
	return string(<-done)
}

// golden compares got with testdata/name, rewritten under -update.
func golden(t *testing.T, name, got string) {
	t.Helper()
	path := filepath.Join("testdata", name)
	if *update {
		if err := os.WriteFile(path, []byte(got), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	want, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	if got != string(want) {
		t.Fatalf("plain output differs from %s (the contract scripts read; -update only for a deliberate change):\n%s", path, got)
	}
}

// The plain output of every helper is the golden's, byte for byte: what a script reads.
func TestThePlainOutputIsTheGolden(t *testing.T) {
	Err = Printer{}
	p := Printer{}
	var b strings.Builder
	for _, f := range []func(string) string{p.Bold, p.Dim, p.Green, p.Yellow, p.Red, p.Accent} {
		b.WriteString(f("a\tb  ") + "|\n")
	}
	b.WriteString(p.Table([]string{"SLUG", "POWER", "UNITS"}, [][]string{{"acme", "on", "web ↑"}, {"a-longer-one", "off", ""}}) + "\n")
	b.WriteString(p.box("Error: one\n\ntwo", colRed) + "\n")
	b.WriteString(stderrOf(t, func() {
		Say("a step %d", 1)
		Ok("done")
		Warn("careful")
		Fail("failed")
		ShowPlan([]Change{{"create", "a.x"}, {"update", "a.u"}, {"delete", "a.d"}, {"forget", "a.y"}, {"delete,create", "a.z"}}, nil)
		ShowPlan(nil, []string{"o1", "o2"})
	}))
	log := filepath.Join(t.TempDir(), "run.log")
	if err := os.WriteFile(log, []byte(boxed), 0o600); err != nil {
		t.Fatal(err)
	}
	b.WriteString(strings.ReplaceAll(stderrOf(t, func() { ShowErrors(log) }), log, "<log>"))
	golden(t, "plain.golden", b.String())
}
