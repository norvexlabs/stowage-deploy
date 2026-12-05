package mirror

import (
	"github.com/norvexlabs/stowage-deploy/internal/testutil"

	"context"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"

	"github.com/norvexlabs/stowage-deploy/internal/mirror/mirrortest"
)

const repo, version = mirrortest.Repo, mirrortest.Version

func fakeRelease(t *testing.T, home string, key []byte, m *Mirror) *mirrortest.Release {
	return mirrortest.FakeRelease(t, home, key, KeyPath, m.OS, m.Arch)
}

const rootTF = `terraform {
  backend "local" {}
  required_providers {
    stowage = { source = "norvexlabs/stowage", version = "0.10.0" }
  }
}
`

// A release checked as the provider's README says is installed into the mirror: one key, of the
// pinned fingerprint; its SHA256SUMS signed by it (gpgv, that key alone); the zip's sum the one
// the list names. Any step that does not pass installs nothing.
func TestAProviderIsMirroredOnlyAsItsReleaseKeySigned(t *testing.T) {
	home, fpr, key := mirrortest.GPGHome(t, "Release <r@example.invalid>")
	defer func(f string) { Fingerprint = f }(Fingerprint)
	Fingerprint = fpr
	root := t.TempDir()
	os.WriteFile(filepath.Join(root, "versions.tf"), []byte(rootTF), 0o644)
	m := New(t.TempDir())
	m.Fetch = fakeRelease(t, home, key, m)
	if err := m.Ensure(context.Background(), root); err != nil {
		t.Fatal(err)
	}
	bin := filepath.Join(m.dir("norvexlabs/stowage", version), "terraform-provider-stowage_v"+version)
	if st, err := os.Stat(bin); err != nil || st.Mode().Perm()&0o100 == 0 {
		t.Fatalf("not installed: %v", err)
	}

	// Installed again when what is there is not what was verified: a binary changed since, or a
	// directory with no record (a write cut off).
	testutil.WriteExecutable(bin, []byte("tampered"))
	if err := m.Ensure(context.Background(), root); err != nil {
		t.Fatal(err)
	}
	if b, _ := os.ReadFile(bin); string(b) == "tampered" {
		t.Fatal("a changed provider trusted")
	}
	os.Remove(m.dir("norvexlabs/stowage", version) + ".verified")
	testutil.WriteExecutable(bin, []byte("tampered"))
	if err := m.Ensure(context.Background(), root); err != nil {
		t.Fatal(err)
	}
	if b, _ := os.ReadFile(bin); string(b) == "tampered" {
		t.Fatal("a directory with no record trusted")
	}
	if left, _ := filepath.Glob(filepath.Join(filepath.Dir(m.dir("norvexlabs/stowage", version)), ".*")); len(left) != 0 {
		t.Fatalf("left beside: %v", left)
	}

	otherHome, _, otherKey := mirrortest.GPGHome(t, "Other <o@example.invalid>")
	base := repo + "/v" + version + "/terraform-provider-stowage_" + version
	for want, change := range map[string]func(r *mirrortest.Release){
		", not " + fpr + ": refused": func(r *mirrortest.Release) { r.Key = otherKey },
		"holds 2 keys":               func(r *mirrortest.Release) { r.Key = append(append([]byte{}, key...), otherKey...) },
		"not signed": func(r *mirrortest.Release) {
			r.Files[base+"_SHA256SUMS.sig"] = mirrortest.Sign(t, otherHome, r.Files[base+"_SHA256SUMS"])
		},
		"its sum is not": func(r *mirrortest.Release) {
			r.Files[base+"_"+m.OS+"_"+m.Arch+".zip"] = mirrortest.Zip(t, map[string]string{"x": "y"})
		},
		"signed list does not name": func(r *mirrortest.Release) {
			r.Files[base+"_SHA256SUMS"] = []byte("00  other.zip\n")
			r.Files[base+"_SHA256SUMS.sig"] = mirrortest.Sign(t, home, r.Files[base+"_SHA256SUMS"])
		},
	} {
		m2 := New(t.TempDir())
		r := fakeRelease(t, home, key, m2)
		change(r)
		m2.Fetch = r
		err := m2.Install(context.Background(), "norvexlabs/stowage", version)
		if err == nil || !strings.Contains(err.Error(), want) {
			t.Errorf("%s: got %v", want, err)
		}
		if entries, _ := os.ReadDir(m2.Dir); len(entries) != 0 {
			t.Errorf("%s: installed something: %v", want, entries)
		}
	}
}

// OpenTofu takes the mirrored provider from the mirror alone, through the CLI configuration the
// tool writes: an init with no network finds it there.
func TestOpenTofuTakesTheProviderFromTheMirror(t *testing.T) {
	testutil.NeedTofu(t)
	home, fpr, key := mirrortest.GPGHome(t, "Release <r@example.invalid>")
	defer func(f string) { Fingerprint = f }(Fingerprint)
	Fingerprint = fpr
	root := t.TempDir()
	os.WriteFile(filepath.Join(root, "versions.tf"), []byte(rootTF), 0o644)
	m := New(t.TempDir())
	m.Fetch = fakeRelease(t, home, key, m)
	if err := m.Ensure(context.Background(), root); err != nil {
		t.Fatal(err)
	}
	rc := filepath.Join(t.TempDir(), "cli.tfrc")
	os.WriteFile(rc, []byte(CLIConfig(m.Dir)), 0o600)
	data := filepath.Join(t.TempDir(), "d")
	c := exec.Command("tofu", "-chdir="+root, "init", "-input=false", "-backend=false")
	c.Env = append(os.Environ(), "TF_CLI_CONFIG_FILE="+rc, "TF_DATA_DIR="+data, "HOME="+t.TempDir(), "TF_PLUGIN_CACHE_DIR=")
	if out, err := c.CombinedOutput(); err != nil {
		t.Fatalf("%v\n%s", err, out)
	}
	lock, _ := os.ReadFile(filepath.Join(root, ".terraform.lock.hcl"))
	if !strings.Contains(string(lock), `provider "registry.opentofu.org/norvexlabs/stowage"`) {
		t.Fatalf("lock %s", lock)
	}
	// The provider installed is the fake release's, never a registry's.
	got, err := filepath.Glob(filepath.Join(data, "providers", "registry.opentofu.org", "norvexlabs", "stowage", version, "*", "terraform-provider-stowage_v"+version))
	if err != nil || len(got) != 1 {
		t.Fatalf("installed %v %v", got, err)
	}
	if b, err := os.ReadFile(got[0]); err != nil || string(b) != mirrortest.Provider {
		t.Fatalf("installed %q %v", b, err)
	}
}

func TestAMirroredProviderIsPinnedToOneVersion(t *testing.T) {
	root := t.TempDir()
	os.WriteFile(filepath.Join(root, "versions.tf"), []byte(strings.Replace(rootTF, `"0.10.0"`, `">= 0.10.0"`, 1)), 0o644)
	if _, err := Required(root); err == nil {
		t.Fatal("a range taken")
	}
	os.WriteFile(filepath.Join(root, "versions.tf"), []byte(`terraform {
  required_providers {
    scaleway = { source = "scaleway/scaleway", version = ">= 2" }
  }
}`), 0o644)
	if got, err := Required(root); err != nil || len(got) != 0 {
		t.Fatalf("a registry's provider taken for a mirrored one: %v %v", got, err)
	}
}
