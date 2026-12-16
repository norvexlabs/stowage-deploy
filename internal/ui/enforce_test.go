package ui

import (
	"bytes"
	"go/parser"
	"go/token"
	"io"
	"io/fs"
	"os"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"
	"testing"

	"github.com/charmbracelet/lipgloss"
	"github.com/muesli/termenv"
)

// uiDir is this package, relative to the module's root: the one place that styles, draws or asks.
const uiDir = "internal/ui"

// goFiles calls f with each Go file of the module, by its path relative to the module's root.
func goFiles(t *testing.T, f func(rel, path string)) {
	t.Helper()
	root := filepath.Join("..", "..")
	err := filepath.WalkDir(root, func(p string, e fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		if e.IsDir() {
			if n := e.Name(); p != root && (strings.HasPrefix(n, ".") || n == "dist" || n == "bin") {
				return filepath.SkipDir
			}
			return nil
		}
		if strings.HasSuffix(p, ".go") {
			rel, err := filepath.Rel(root, p)
			if err != nil {
				return err
			}
			f(filepath.ToSlash(rel), p)
		}
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
}

func inUI(rel string) bool { return strings.HasPrefix(rel, uiDir+"/") }

// charm is a Charm package (lipgloss, bubbles, bubbletea, huh and theirs, under either module
// path) or termenv, the styles under lipgloss.
func charm(path string) bool {
	for _, p := range []string{"github.com/charmbracelet/", "charm.land/", "github.com/muesli/termenv"} {
		if strings.HasPrefix(path, p) {
			return true
		}
	}
	return false
}

// Only internal/ui imports Charm's packages (and termenv): every other package prints, draws and asks through it.
func TestOnlyTheUIPackageImportsCharm(t *testing.T) {
	t.Parallel()
	n := 0
	goFiles(t, func(rel, path string) {
		n++
		f, err := parser.ParseFile(token.NewFileSet(), path, nil, parser.ImportsOnly)
		if err != nil {
			t.Errorf("%s: %v", rel, err)
			return
		}
		for _, im := range f.Imports {
			p, _ := strconv.Unquote(im.Path.Value)
			if charm(p) && !inUI(rel) {
				t.Errorf("%s imports %s: print, draw and ask through %s (Out, Err, Say, Table, Ask, Confirm, Progress…)", rel, p, uiDir)
			}
		}
	})
	if n < 20 {
		t.Fatalf("%d Go files walked: the walk missed the module", n)
	}
}

// escape is an ESC written in Go source: \x1b, \033, \u001b, \U0000001b, any case.
var escape = regexp.MustCompile(`(?i)\\(x1b|033|u001b|u0000001b)`)

// No Go source outside internal/ui writes a terminal escape (a colour, a cursor move): styles are
// internal/ui's, and plain output never holds one. A test elsewhere may feed escapes to what strips
// them.
func TestNoEscapeOutsideTheUIPackage(t *testing.T) {
	t.Parallel()
	goFiles(t, func(rel, path string) {
		if inUI(rel) || strings.HasSuffix(rel, "_test.go") {
			return
		}
		b, err := os.ReadFile(path)
		if err != nil {
			t.Error(err)
			return
		}
		for i, l := range bytes.Split(b, []byte("\n")) {
			if escape.Match(l) || bytes.IndexByte(l, 0x1b) >= 0 {
				t.Errorf("%s:%d writes a terminal escape: style through %s (Out, Err)", rel, i+1, uiDir)
			}
		}
	})
}

// The rule styles a terminal alone, never in accessible mode or with NO_COLOR, each on both sides;
// a live display needs a terminal out of accessible mode, NO_COLOR or not.
func TestStyledAndLiveFollowTheOneRule(t *testing.T) {
	t.Parallel()
	type lookup func(string) (string, bool)
	env := func(kv ...string) lookup {
		return func(k string) (string, bool) {
			for i := 0; i < len(kv); i += 2 {
				if kv[i] == k {
					return kv[i+1], true
				}
			}
			return "", false
		}
	}
	for _, c := range []struct {
		terminal bool
		name     string
		env      lookup
		styled   bool
		live     bool
	}{
		{true, "a terminal", env("TERM", "xterm-256color"), true, true},
		{false, "a pipe", env("TERM", "xterm-256color"), false, false},
		{true, "ACCESSIBLE empty", env("ACCESSIBLE", ""), true, true},
		{true, "ACCESSIBLE=1", env("ACCESSIBLE", "1"), false, false},
		{true, "TERM=dumb", env("TERM", "dumb"), false, false},
		{true, "NO_COLOR empty", env("NO_COLOR", ""), false, true},
		{true, "NO_COLOR=1", env("NO_COLOR", "1"), false, true},
	} {
		if got := Styled(c.terminal, c.env); got != c.styled {
			t.Errorf("%s: styled %t, want %t", c.name, got, c.styled)
		}
		if got := Live(c.terminal, c.env); got != c.live {
			t.Errorf("%s: live %t, want %t", c.name, got, c.live)
		}
	}
}

// A styled printer colours on its own stream's renderer; a plain one writes the text alone.
func TestAStyledPrinterColoursAndAPlainOneDoesNot(t *testing.T) {
	t.Parallel()
	r := lipgloss.NewRenderer(io.Discard)
	r.SetColorProfile(termenv.TrueColor)
	r.SetHasDarkBackground(true)
	on, off := Printer{on: true, r: r}, Printer{r: r}
	if got := on.Red("x"); !strings.Contains(got, "\x1b[") {
		t.Errorf("styled: %q", got)
	}
	for _, got := range []string{off.Red("x"), off.Bold("x"), off.Table([]string{"A"}, [][]string{{"x"}})} {
		if strings.Contains(got, "\x1b") {
			t.Errorf("plain: %q", got)
		}
	}
}
