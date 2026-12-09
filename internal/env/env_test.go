package env

import (
	"bufio"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"
)

func TestAValueIsReadAsWrittenNeverExpanded(t *testing.T) {
	home, _ := os.UserHomeDir()
	in := "# a comment\n\nA=plain\nB=\"quoted $HOME `x`\"\r\nC='single'\nexport D=exported\nE=~/rel\nF=a=b\n"
	got, err := parse("t", bufio.NewScanner(strings.NewReader(in)), home)
	if err != nil {
		t.Fatal(err)
	}
	want := map[string]string{
		"A": "plain", "B": "quoted $HOME `x`", "C": "single", "D": "exported",
		"E": filepath.Join(home, "rel"), "F": "a=b",
	}
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("got %v, want %v", got, want)
	}
}

func TestALineThatIsNotKeyValueIsRefusedByItsNumber(t *testing.T) {
	_, err := parse("t", bufio.NewScanner(strings.NewReader("A=1\nnot a pair\n")), "")
	if err == nil || !strings.Contains(err.Error(), "t:2") {
		t.Fatalf("want an error naming line 2, got %v", err)
	}
}

func TestOnlyAMatchingPairOfQuotesIsTakenOff(t *testing.T) {
	for in, want := range map[string]string{`"a"`: "a", `'a'`: "a", `"a'`: `"a'`, `"`: `"`, ``: ``, `a"`: `a"`} {
		if got := Unquote(in); got != want {
			t.Errorf("Unquote(%q) = %q, want %q", in, got, want)
		}
	}
}

func TestRequireNamesEveryMissingKey(t *testing.T) {
	err := Values{"A": "1", "B": ""}.Require("A", "B", "C")
	if err == nil || err.Error() != ".env lacks B C" {
		t.Fatalf("got %v", err)
	}
}

func TestAListIsTrimmedAndEmptyItemsDropped(t *testing.T) {
	if got := List(" a, b ,,c "); !reflect.DeepEqual(got, []string{"a", "b", "c"}) {
		t.Fatalf("got %v", got)
	}
	if got := List(""); got != nil {
		t.Fatalf("got %v", got)
	}
}

func TestARawValueKeepsItsTildeAsWritten(t *testing.T) {
	got, err := Raw("t", []byte("K=~/.ssh/id\nP=secrets/bf.p12\n"))
	if err != nil || got["K"] != "~/.ssh/id" || got["P"] != "secrets/bf.p12" {
		t.Fatalf("%v %v", got, err)
	}
}

// Without takes a key's every line out, however it is written (export, spaces, CRLF), and keeps
// every other byte, the file's mode, and a link to it.
func TestWithoutTakesAKeysLinesOutAndKeepsTheRest(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()
	real := filepath.Join(dir, "real.env")
	in := "# kept\nA=1\nOLD=x\r\n  export OLD='y'\nOLDER=z\n\nB=\"2\"\nOLD=last"
	if err := os.WriteFile(real, []byte(in), 0o640); err != nil {
		t.Fatal(err)
	}
	link := filepath.Join(dir, ".env")
	if err := os.Symlink(real, link); err != nil {
		t.Fatal(err)
	}
	if err := Without(link, "OLD"); err != nil {
		t.Fatal(err)
	}
	b, err := os.ReadFile(real)
	if want := "# kept\nA=1\nOLDER=z\n\nB=\"2\"\n"; err != nil || string(b) != want {
		t.Fatalf("%q %v, want %q", b, err, want)
	}
	if fi, err := os.Lstat(link); err != nil || fi.Mode()&os.ModeSymlink == 0 {
		t.Fatalf("the link replaced: %v", err)
	}
	if fi, _ := os.Stat(real); fi.Mode().Perm() != 0o640 {
		t.Fatalf("mode %v", fi.Mode())
	}
	if left, _ := filepath.Glob(filepath.Join(dir, ".env-*")); len(left) > 0 {
		t.Fatalf("left %v", left)
	}
}

// Without on a dotenv that is not there, or a link to none, fails and writes nothing.
func TestWithoutFailsOnNoFile(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()
	if err := Without(filepath.Join(dir, ".env"), "OLD"); err == nil {
		t.Fatal("no file: no error")
	}
	link := filepath.Join(dir, "link.env")
	if err := os.Symlink(filepath.Join(dir, "gone"), link); err != nil {
		t.Fatal(err)
	}
	if err := Without(link, "OLD"); err == nil {
		t.Fatal("a dangling link: no error")
	}
	if left, _ := os.ReadDir(dir); len(left) != 1 {
		t.Fatalf("left %v", left)
	}
}

// Home takes a leading ~/ alone as the home directory: any other path is as it is.
func TestHomeTakesALeadingTildeSlashAlone(t *testing.T) {
	home := t.TempDir()
	t.Setenv("HOME", home)
	for in, want := range map[string]string{
		"~/k/a.pub": filepath.Join(home, "k", "a.pub"), "keys/a.pub": "keys/a.pub", "/k/a.pub": "/k/a.pub",
		"~k/a.pub": "~k/a.pub", "~": "~", "a/~/b": "a/~/b", "": "",
	} {
		if got := Home(in); got != want {
			t.Errorf("%q: %q, want %q", in, got, want)
		}
	}
	t.Setenv("HOME", "") // no home known: kept as written
	if got := Home("~/k/a.pub"); got != "~/k/a.pub" {
		t.Errorf("no home: %q", got)
	}
}

// Tilde writes an absolute path under home as ~/…, anything else as it is: home itself, a sibling
// sharing home's prefix, a path outside, a relative one, and no home known.
func TestTildeWritesAPathUnderTheHomeAsTildeSlash(t *testing.T) {
	t.Parallel()
	home := filepath.Join(string(filepath.Separator), "home", "al")
	for in, want := range map[string]string{
		filepath.Join(home, "ops", ".cache", "disks"): "~/ops/.cache/disks",
		filepath.Join(home, "d"):                      "~/d",
		home:                                          home,
		home + "ice/d":                                home + "ice/d",
		"/srv/cache/disks":                            "/srv/cache/disks",
		"ops/.cache":                                  "ops/.cache",
	} {
		if got := Tilde(in, home); got != want {
			t.Errorf("%q: %q, want %q", in, got, want)
		}
	}
	if got := Tilde(filepath.Join(home, "d"), ""); got != filepath.Join(home, "d") {
		t.Errorf("no home: %q", got)
	}
	if got := HomeOf("~/d", home); got != filepath.Join(home, "d") {
		t.Errorf("HomeOf: %q", got)
	}
	if got := HomeOf("~/d", ""); got != "~/d" {
		t.Errorf("HomeOf, no home: %q", got)
	}
}
