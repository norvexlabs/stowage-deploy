package app

import (
	"bytes"
	"context"
	"path/filepath"
	"strings"
	"testing"
)

// discoverApp is an operator's directory holding alpha's pin at 2026.12.3 revision pinRev, and the
// fake releases 2026.12.3 to 2026.12.6 (2026.12.5 yanked, 2026.12.4 and 2026.12.6 with a changelog).
func discoverApp(t *testing.T, pinRev string) (*App, *releases) {
	t.Helper()
	home := t.TempDir()
	writeFile(t, filepath.Join(home, "pins", "alpha.env"), "PRODUCT=alpha\nFROM="+fromOf("alpha")+"\nVERSION=2026.12.3\nREVISION="+pinRev+"\nCHANNEL=stable\n"+
		"OPENTOFU="+packageOf("alpha", "2026.12.3")+"\nSIGNED_BY="+signedBy+"\nINSTALLER_hub="+registryPrefix+"/alpha-hub-installer"+digest+"\n")
	rel := newReleases(t.TempDir(), "2026.12.3", "2026.12.4", "2026.12.5", "2026.12.6")
	rel.yanked = map[string]bool{"2026.12.5": true}
	rel.changelog = map[string]string{"2026.12.4": "### Fixed\n- four\n", "2026.12.6": "### Added\n- six\n"}
	return &App{Home: home, Releases: rel}, rel
}

// releases lists what is after the pin, a yanked one marked, and the pinned version's later
// revision; a pin at its version's latest revision names none.
func TestNewerListsAfterThePin(t *testing.T) {
	a, rel := discoverApp(t, "1")
	n, err := a.Newer(context.Background(), "alpha")
	if err != nil {
		t.Fatal(err)
	}
	var got []string
	for _, r := range n.Releases {
		got = append(got, r.Version+map[bool]string{true: " yanked"}[r.Yanked])
	}
	if strings.Join(got, ",") != "2026.12.4,2026.12.5 yanked,2026.12.6" || n.Revision != 0 || n.Pin.Version != "2026.12.3" {
		t.Fatalf("%v revision %d", got, n.Revision)
	}
	rel.revision = 2 // the pinned version rebuilt since
	if n, err := a.Newer(context.Background(), "alpha"); err != nil || n.Revision != 2 {
		t.Fatalf("%+v %v", n, err)
	}
	if _, err := a.Newer(context.Background(), "beta"); err == nil || !strings.Contains(err.Error(), "stowage-deploy pin beta <version> --from") {
		t.Errorf("no pin: %v", err)
	}
}

// changelog is the sections from the pin to the latest, to --to, or one version's; --to a version
// not after the pin is refused naming releases, and a version with --to too.
func TestChangelogFromThePin(t *testing.T) {
	a, _ := discoverApp(t, "1")
	ctx := context.Background()
	versions := func(s []Section) string {
		var out []string
		for _, x := range s {
			out = append(out, x.Version)
		}
		return strings.Join(out, ",")
	}
	if s, err := a.Changelog(ctx, "alpha", "", ""); err != nil || versions(s) != "2026.12.4,2026.12.5,2026.12.6" || s[0].Text != "### Fixed\n- four\n" || !s[1].Yanked {
		t.Fatalf("%+v %v", s, err)
	}
	if s, err := a.Changelog(ctx, "alpha", "", "2026.12.5"); err != nil || versions(s) != "2026.12.4,2026.12.5" {
		t.Fatalf("--to: %+v %v", s, err)
	}
	if s, err := a.Changelog(ctx, "alpha", "2026.12.6", ""); err != nil || versions(s) != "2026.12.6" || s[0].Text != "### Added\n- six\n" {
		t.Fatalf("one version: %+v %v", s, err)
	}
	for _, c := range []struct{ version, to, want string }{
		{"", "2026.12.3", "2026.12.3 is not after the pin 2026.12.3 on stable: `stowage-deploy releases alpha` lists those that are"},
		{"", "2026.12.9", "2026.12.9 is not after the pin"},
		{"2026.12.4", "2026.12.6", "give a version or --to, not both"},
		{"2026.12.9", "", "no such version"},
	} {
		if _, err := a.Changelog(ctx, "alpha", c.version, c.to); err == nil || !strings.Contains(err.Error(), c.want) {
			t.Errorf("%+v: %v", c, err)
		}
	}
	var b bytes.Buffer
	s, _ := a.Changelog(ctx, "alpha", "", "2026.12.5")
	PrintSections(&b, s)
	if out := b.String(); !strings.Contains(out, "## 2026.12.4 (revision 1)") || !strings.Contains(out, "- four") || !strings.Contains(out, "(no changelog in its release)") || !strings.Contains(out, "yanked") {
		t.Errorf("%q", out)
	}
}

// pin prints the changelog from the current pin to a later version; one before it, another
// channel or repository, or a first pin prints none.
func TestPinPrintsTheChangelogFromThePin(t *testing.T) {
	a, _ := discoverApp(t, "1")
	var b bytes.Buffer
	prev := stdout
	stdout = &b
	t.Cleanup(func() { stdout = prev })
	ctx := context.Background()
	if err := a.pinChangelog(ctx, "alpha", fromOf("alpha"), "", "2026.12.6"); err != nil {
		t.Fatal(err)
	}
	if out := b.String(); !strings.Contains(out, "## 2026.12.4") || !strings.Contains(out, "## 2026.12.6") || !strings.Contains(out, "- six") {
		t.Fatalf("%q", out)
	}
	for _, c := range []struct{ product, from, channel, version string }{
		{"alpha", fromOf("alpha"), "", "2026.12.2"}, // back: warned, no changelog
		{"alpha", fromOf("alpha"), "beta", "2026.12.6"},
		{"alpha", fromOf("beta"), "", "2026.12.6"},
		{"alpha", fromOf("alpha"), "", "2026.12.3"},
		{"beta", fromOf("beta"), "", "2026.12.6"}, // a first pin
	} {
		b.Reset()
		if err := a.pinChangelog(ctx, c.product, c.from, c.channel, c.version); err != nil || b.Len() != 0 {
			t.Errorf("%+v: %v %q", c, err, b.String())
		}
	}
}
