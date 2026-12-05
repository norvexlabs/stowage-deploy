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
