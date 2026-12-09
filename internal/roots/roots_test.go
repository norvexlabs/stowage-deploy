package roots

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"

	"github.com/norvexlabs/stowage-deploy/internal/model"
	"github.com/norvexlabs/stowage-deploy/internal/stowagecli"
)

const hexA = "aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa"

// fake fetches a package of one file, under the digest it is told.
type fake struct {
	mu      sync.Mutex
	digest  string
	err     error
	fetches []stowagecli.Want
}

func (f *fake) Resolve(context.Context, stowagecli.Want) (*stowagecli.Release, error) {
	return nil, errors.New("not here")
}

func (f *fake) Fetch(_ context.Context, w stowagecli.Want, dir string) (*stowagecli.Release, error) {
	f.mu.Lock()
	f.fetches = append(f.fetches, w)
	f.mu.Unlock()
	if f.err != nil {
		return nil, f.err
	}
	if _, err := os.Stat(dir); err == nil {
		return nil, errors.New("dir exists")
	}
	if err := os.MkdirAll(filepath.Join(dir, "local"), 0o755); err != nil {
		return nil, err
	}
	if err := os.WriteFile(filepath.Join(dir, "local", "main.tf"), []byte("# "+w.Version), 0o644); err != nil {
		return nil, err
	}
	return &stowagecli.Release{OpenTofu: "r.example/p/x-opentofu@sha256:" + f.digest}, nil
}

func pin(digest string) *model.Pin {
	return &model.Pin{Product: "x", From: "r.example/p/x-installer", Version: "2026.1.1", Revision: 2, Channel: "beta",
		OpenTofu: "r.example/p/x-opentofu@sha256:" + digest}
}

// A pin's package is fetched once, by its pin's release, revision and channel, into a directory
// named by its digest whose files are read-only; nothing is left beside it, and it can be removed.
func TestAPinsPackageIsFetchedOnceReadOnly(t *testing.T) {
	cache := t.TempDir()
	f := &fake{digest: hexA}
	for range 2 {
		dir, err := Ensure(context.Background(), f, cache, pin(hexA))
		if err != nil || dir != Dir(cache, hexA) {
			t.Fatalf("%s %v", dir, err)
		}
	}
	if len(f.fetches) != 1 || f.fetches[0] != (stowagecli.Want{Repo: "r.example/p/x-installer", Version: "2026.1.1", Revision: 2, Channel: "beta", AllowYanked: true}) {
		t.Fatalf("%+v", f.fetches)
	}
	main := filepath.Join(Dir(cache, hexA), "local", "main.tf")
	if fi, err := os.Stat(main); err != nil || fi.Mode().Perm()&0o222 != 0 { // its mode: root writes past it
		t.Fatalf("a cached file is writable: %v %v", fi, err)
	}
	if left, _ := filepath.Glob(filepath.Join(cache, "roots", ".*")); len(left) != 0 {
		t.Fatalf("left: %v", left)
	}
	if err := os.RemoveAll(Dir(cache, hexA)); err != nil {
		t.Fatalf("the cache cannot be removed: %v", err)
	}
}

// A release that names another package than the pin's is refused, and a failed fetch leaves
// nothing in the cache.
func TestAFetchThatIsNotThePinsIsRefused(t *testing.T) {
	cache := t.TempDir()
	other := strings.Repeat("c", 64)
	_, err := Ensure(context.Background(), &fake{digest: other}, cache, pin(hexA))
	if err == nil || !strings.Contains(err.Error(), "now names the package r.example/p/x-opentofu@sha256:"+other+", not the pinned") {
		t.Fatalf("got %v", err)
	}
	if _, err := os.Stat(Dir(cache, hexA)); err == nil {
		t.Fatal("cached under the pin's digest")
	}
	_, err = Ensure(context.Background(), &fake{err: errors.New("refused")}, cache, pin(strings.Repeat("d", 64)))
	if err == nil || !strings.Contains(err.Error(), "refused") {
		t.Fatalf("got %v", err)
	}
	if left, _ := filepath.Glob(filepath.Join(cache, "roots", "*")); len(left) != 1 {
		t.Fatalf("left: %v", left)
	}
	if left, _ := filepath.Glob(filepath.Join(cache, "roots", ".*")); len(left) != 0 {
		t.Fatalf("left: %v", left)
	}
	if _, err := Ensure(context.Background(), &fake{digest: "x"}, cache, pin("zz")); err == nil || !strings.Contains(err.Error(), "names no package by digest") {
		t.Fatalf("got %v", err)
	}
	if _, err := Ensure(context.Background(), nil, cache, pin(strings.Repeat("e", 64))); err == nil || !strings.Contains(err.Error(), "no stowage to fetch it with") {
		t.Fatalf("got %v", err)
	}
}

// Two runs fetching one digest at once end with one directory, each given it.
func TestTwoFetchesOfOneDigestShareIt(t *testing.T) {
	cache := t.TempDir()
	var wg sync.WaitGroup
	errs := make([]error, 4)
	for i := range errs {
		wg.Add(1)
		go func() {
			defer wg.Done()
			_, errs[i] = Ensure(context.Background(), &fake{digest: hexA}, cache, pin(hexA))
		}()
	}
	wg.Wait()
	for _, err := range errs {
		if err != nil {
			t.Fatal(err)
		}
	}
	if left, _ := filepath.Glob(filepath.Join(cache, "roots", "*")); len(left) != 1 {
		t.Fatalf("%v", left)
	}
}

func tree(t *testing.T, files map[string]string) string {
	t.Helper()
	src := t.TempDir()
	for p, c := range files {
		os.MkdirAll(filepath.Dir(filepath.Join(src, p)), 0o755)
		if err := os.WriteFile(filepath.Join(src, p), []byte(c), 0o444); err != nil {
			t.Fatal(err)
		}
	}
	return src
}

// A working copy holds a package's directories and files, writable, a link as the file it names;
// never an operator's OpenTofu data, a repository, state or an override. A link to a directory or
// to nothing is refused.
func TestACopyTakesThePackageAlone(t *testing.T) {
	src := tree(t, map[string]string{
		"stowage-deploy.yaml": "d", "local/main.tf": "m", "modules/vm/x.tf": "v",
		"local/.terraform/p": "x", ".git/HEAD": "x", "local/a_override.tf": "x", "local/override.tf.json": "x",
		"local/terraform.tfstate": "x", "local/terraform.tfstate.backup": "x", "local/terraform.tfvars": "x",
		"local/x.auto.tfvars.json": "x", "local/s3.tfbackend": "x", "local/.terraformrc": "x", "local/crash.1.log": "x",
		".terraform.d/plugins/p": "x",
	})
	os.Symlink("../stowage-deploy.yaml", filepath.Join(src, "local", "d.yaml"))
	dst := filepath.Join(t.TempDir(), "w")
	if err := Copy(src, dst, false); err != nil {
		t.Fatal(err)
	}
	var got []string
	filepath.WalkDir(dst, func(p string, e os.DirEntry, err error) error {
		if err == nil && !e.IsDir() {
			rel, _ := filepath.Rel(dst, p)
			got = append(got, rel)
			if fi, _ := os.Lstat(p); !fi.Mode().IsRegular() || fi.Mode().Perm()&0o200 == 0 {
				t.Errorf("%s: %v", rel, fi.Mode())
			}
		}
		return err
	})
	if strings.Join(got, ",") != "local/d.yaml,local/main.tf,modules/vm/x.tf,stowage-deploy.yaml" {
		t.Fatalf("%v", got)
	}
	if err := Copy(src, dst, false); err == nil {
		t.Fatal("copied over a directory there")
	}
	// A published package never holds what a copy leaves out: refused, never dropped.
	for _, p := range []string{"local/.terraform/p", ".git/HEAD", "local/a_override.tf", "modules/vm/x_override.tf", "local/terraform.tfstate", "local/terraform.tfvars", "local/crash.log"} {
		pkg := tree(t, map[string]string{"local/main.tf": "m", p: "x"})
		if err := Copy(pkg, filepath.Join(t.TempDir(), "w"), true); err == nil || !strings.Contains(err.Error(), "which a working copy would leave out: refused") {
			t.Errorf("%s: %v", p, err)
		}
	}
	if err := Copy(tree(t, map[string]string{"local/main.tf": "m"}), filepath.Join(t.TempDir(), "w"), true); err != nil {
		t.Fatal(err)
	}
	for name, target := range map[string]string{"gone.tf": "/nowhere", "dir.tf": "../modules"} {
		bad := tree(t, map[string]string{"local/main.tf": "m", "modules/x/x.tf": "x"})
		os.Symlink(target, filepath.Join(bad, "local", name))
		if err := Copy(bad, filepath.Join(t.TempDir(), "w"), false); err == nil || !strings.Contains(err.Error(), name) {
			t.Errorf("%s: %v", name, err)
		}
	}
}

// A package directory's key changes with a file's content, mode or name, and with a directory
// added; never with what a copy does not take.
func TestAKeyIsTheContentACopyTakes(t *testing.T) {
	files := map[string]string{"local/main.tf": "m", "stowage-deploy.yaml": "d"}
	base, err := Key(tree(t, files))
	if err != nil {
		t.Fatal(err)
	}
	if again, _ := Key(tree(t, files)); again != base {
		t.Fatal("one content, two keys")
	}
	same := tree(t, files)
	os.MkdirAll(filepath.Join(same, "local", ".terraform"), 0o755)
	os.WriteFile(filepath.Join(same, "local", ".terraform", "x"), []byte("x"), 0o644)
	os.WriteFile(filepath.Join(same, "local", "terraform.tfstate"), []byte("x"), 0o644)
	if k, _ := Key(same); k != base {
		t.Fatal("a skipped file changed the key")
	}
	for name, change := range map[string]func(string){
		"content": func(d string) {
			os.Chmod(filepath.Join(d, "local", "main.tf"), 0o644)
			os.WriteFile(filepath.Join(d, "local", "main.tf"), []byte("n"), 0o644)
		},
		"mode":  func(d string) { os.Chmod(filepath.Join(d, "local", "main.tf"), 0o555) },
		"name":  func(d string) { os.Rename(filepath.Join(d, "local", "main.tf"), filepath.Join(d, "local", "other.tf")) },
		"dir":   func(d string) { os.Mkdir(filepath.Join(d, "empty"), 0o755) },
		"moved": func(d string) { os.Rename(filepath.Join(d, "local"), filepath.Join(d, "locaL")) },
	} {
		d := tree(t, files)
		change(d)
		if k, err := Key(d); err != nil || k == base {
			t.Errorf("%s: %v", name, err)
		}
	}
}

// A working copy is made once per key, whole, and shared: runs at once all get it, and nothing is
// left beside it.
func TestAWorkingCopyIsMadeOncePerKey(t *testing.T) {
	cache := t.TempDir()
	src := tree(t, map[string]string{"local/main.tf": "m"})
	var wg sync.WaitGroup
	dirs := make([]string, 8)
	errs := make([]error, 8)
	for i := range dirs {
		wg.Add(1)
		go func() { defer wg.Done(); dirs[i], errs[i] = Work(cache, src, "k1-local", true) }()
	}
	wg.Wait()
	for i := range dirs {
		if errs[i] != nil || dirs[i] != filepath.Join(cache, "work", "k1-local") {
			t.Fatalf("%s %v", dirs[i], errs[i])
		}
	}
	os.WriteFile(filepath.Join(dirs[0], "local", "mark"), nil, 0o600)
	if d, err := Work(cache, src, "k1-local", true); err != nil {
		t.Fatal(err)
	} else if _, err := os.Stat(filepath.Join(d, "local", "mark")); err != nil {
		t.Fatal("made again")
	}
	if left, _ := filepath.Glob(filepath.Join(cache, "work", ".*")); len(left) != 0 {
		t.Fatalf("left: %v", left)
	}
	for _, k := range []string{"", "../x", "A", "k/1"} {
		if _, err := Work(cache, src, k, true); err == nil {
			t.Errorf("%q taken", k)
		}
	}
}

// A local directory's working copy is named by the copy's own content: the name always says what
// it holds; another content, another copy. A private copy is a run's own; Check refuses a package
// holding what a copy leaves out.
func TestADevCopyIsNamedByItsOwnContent(t *testing.T) {
	cache := t.TempDir()
	src := tree(t, map[string]string{"local/main.tf": "m"})
	dir, err := WorkDev(cache, src, "-local")
	if err != nil {
		t.Fatal(err)
	}
	k, err := Key(dir)
	if err != nil || dir != filepath.Join(cache, "work", "dev-"+k+"-local") {
		t.Fatalf("%s %s %v", dir, k, err)
	}
	if again, _ := WorkDev(cache, src, "-local"); again != dir {
		t.Fatalf("one content, two copies: %s", again)
	}
	os.Chmod(filepath.Join(src, "local", "main.tf"), 0o644)
	os.WriteFile(filepath.Join(src, "local", "main.tf"), []byte("n"), 0o644)
	if other, _ := WorkDev(cache, src, "-local"); other == dir {
		t.Fatal("an edit ran in the old copy")
	}
	p1, err := Private(cache, src, false)
	if err != nil {
		t.Fatal(err)
	}
	p2, _ := Private(cache, src, false)
	if p1 == p2 || !strings.Contains(p1, ".private-") || filepath.Base(p1) != "w" {
		t.Fatalf("%s %s", p1, p2)
	}
	if err := Check(src); err != nil {
		t.Fatal(err)
	}
	os.WriteFile(filepath.Join(src, "local", "terraform.tfvars"), nil, 0o644)
	if err := Check(src); err == nil {
		t.Fatal("a package holding variable values passed")
	}
	if left, _ := filepath.Glob(filepath.Join(cache, "work", ".copy-*")); len(left) != 0 {
		t.Fatalf("left: %v", left)
	}
}

func (f *fake) After(context.Context, string, string, string) (*stowagecli.List, error) {
	return nil, errors.New("not listed")
}
