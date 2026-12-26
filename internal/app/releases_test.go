package app

import (
	"cmp"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"testing"

	"github.com/norvexlabs/stowage-deploy/internal/stowagecli"
)

// registryPrefix is the test registry's prefix: every release of the fake products is under it.
const registryPrefix = "registry.example/p"

// signedBy is the fake releases' signing key.
var signedBy = "sha256:" + strings.Repeat("b", 64)

// releases is the registry's signed releases for the tests, as stowage resolve and fetch give
// them: a product's package is its directory under products, published at the versions given; its
// digest is a hash of the product and the version; each installer is at the tests' one digest
// unless installers says otherwise.
type releases struct {
	products string

	mu         sync.Mutex
	published  map[string]bool   // "<product> <version>"
	installers map[string]string // "<repository>:<version>" → sha256:…
	// packages is what an installer's release names as its package, "<repository>:<version>" →
	// reference (default: its product's package when it is the product's own installer).
	packages map[string]string
	// resolved is every resolve, "<repository> <version> r<revision> <channel>".
	resolved []string
	// revision is the revision a fetch takes (default 1).
	revision int
	// fetched is every fetch, "<repository> <version> r<revision> <channel>".
	fetched []string
	// signer is the key every release is signed by (default signedBy).
	signer string
	// refuse, set, is the refusal stowage answers every resolve and fetch with (exit 3).
	refuse string
	// down, set, is what every resolve and fetch fails with, no refusal.
	down error
	// judge, set, answers a resolve in place of the rest: the installer's digest, its revision.
	judge func(w stowagecli.Want) (digest string, revision int, err error)
	// yanked and changelog are each version's, as After and Resolve give them.
	yanked    map[string]bool
	changelog map[string]string
}

func newReleases(products string, versions ...string) *releases {
	r := &releases{products: products, published: map[string]bool{}, installers: map[string]string{}, packages: map[string]string{}}
	for _, p := range []string{"alpha", "beta", "gamma"} {
		for _, v := range versions {
			r.published[p+" "+v] = true
		}
	}
	return r
}

func (r *releases) publish(product, version string) {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.published[product+" "+version] = true
}

func fromOf(product string) string { return registryPrefix + "/" + product + "-installer" }

func packageOf(product, version string) string {
	sum := sha256.Sum256([]byte(product + " " + version))
	return registryPrefix + "/" + product + "-opentofu@sha256:" + hex.EncodeToString(sum[:])
}

func (r *releases) release(w stowagecli.Want, product string) (*stowagecli.Release, error) {
	if r.down != nil {
		return nil, r.down
	}
	if r.refuse != "" {
		return nil, &stowagecli.Refused{Msg: "stowage resolve " + w.Repo + " " + w.Version + " refused it: " + r.refuse}
	}
	if w.Version == stowagecli.Latest { // the product's last version published, in string order
		for k := range r.published {
			if p, v, _ := strings.Cut(k, " "); p == product && (w.Version == stowagecli.Latest || v > w.Version) {
				w.Version = v
			}
		}
	}
	if !r.published[product+" "+w.Version] {
		return nil, &stowagecli.Refused{Msg: fmt.Sprintf("stowage fetch %s %s refused it: no such version", w.Repo, w.Version)}
	}
	rel := &stowagecli.Release{Name: product, Channel: "stable", SignedBy: cmp.Or(r.signer, signedBy), Changelog: r.changelog[w.Version]}
	rel.Release.Version, rel.Release.Revision = w.Version, 1
	if w.Revision > 0 {
		rel.Release.Revision = w.Revision
	} else if r.revision > 0 {
		rel.Release.Revision = r.revision
	}
	return rel, nil
}

func (r *releases) Fetch(_ context.Context, w stowagecli.Want, dir string) (*stowagecli.Release, error) {
	r.mu.Lock()
	defer r.mu.Unlock()
	product, _, _ := strings.Cut(strings.TrimPrefix(w.Repo, registryPrefix+"/"), "-")
	rel, err := r.release(w, product)
	if err != nil {
		return nil, err
	}
	if _, err := os.Stat(dir); err == nil {
		return nil, fmt.Errorf("%s exists", dir)
	}
	if err := os.CopyFS(dir, os.DirFS(filepath.Join(r.products, product))); err != nil {
		return nil, err
	}
	r.fetched = append(r.fetched, fmt.Sprintf("%s %s r%d %s", w.Repo, w.Version, w.Revision, w.Channel))
	rel.OpenTofu = packageOf(product, w.Version)
	return rel, nil
}

func (r *releases) Resolve(_ context.Context, w stowagecli.Want) (*stowagecli.Release, error) {
	r.mu.Lock()
	defer r.mu.Unlock()
	name := strings.TrimPrefix(w.Repo, registryPrefix+"/")
	product, _, _ := strings.Cut(name, "-")
	rel, err := r.release(w, product)
	if err != nil {
		return nil, err
	}
	if r.judge != nil {
		d, rev, err := r.judge(w)
		if err != nil {
			return nil, err
		}
		if d != "" {
			rel.Installer, rel.Release.Revision = w.Repo+"@"+d, rev
			return rel, nil
		}
	}
	d, ok := r.installers[w.Repo+":"+w.Version]
	if !ok {
		d = strings.TrimPrefix(digest, "@")
	}
	rel.Installer = w.Repo + "@" + d
	if w.Repo == fromOf(product) {
		rel.OpenTofu = packageOf(product, w.Version)
	}
	if p, ok := r.packages[w.Repo+":"+w.Version]; ok {
		rel.OpenTofu = p
	}
	r.resolved = append(r.resolved, fmt.Sprintf("%s %s r%d %s", w.Repo, w.Version, w.Revision, w.Channel))
	return rel, nil
}

// load is the operator's App with the fake releases of products.
func load(t *testing.T, home string, rel *releases) *App {
	t.Helper()
	a, err := Load(home, filepath.Join(home, ".cache"))
	if err != nil {
		t.Fatal(err)
	}
	a.Releases = rel
	return a
}

// After is the published versions of the product after version, in the order the tests publish
// them (a version string sorts so: the fake orders what Stowage's scheme orders), on stable.
func (r *releases) After(_ context.Context, repo, channel, version string) (*stowagecli.List, error) {
	r.mu.Lock()
	defer r.mu.Unlock()
	product, _, _ := strings.Cut(strings.TrimPrefix(repo, registryPrefix+"/"), "-")
	l := &stowagecli.List{Name: product, Channel: channel, After: version, Releases: []stowagecli.Listed{}}
	var vs []string
	for k := range r.published {
		if p, v, _ := strings.Cut(k, " "); p == product && v > version {
			vs = append(vs, v)
		}
	}
	slices.Sort(vs)
	for _, v := range vs {
		l.Releases = append(l.Releases, stowagecli.Listed{Version: v, Revision: 1, Yanked: r.yanked[v], Changelog: r.changelog[v]})
	}
	return l, nil
}

// needsRefusal is what Stowage (0.65.0 or later) says on standard error, exit 3, of a release
// needing a feature it does not read: its reason, then the fix naming the Stowage that reads it.
const (
	needsFix     = "stowage: to go on: read it with Stowage 0.70.0 or later: its stowage command, or the release's own installer"
	needsRefusal = "stowage: the release needs vex-reader, which this Stowage does not read (Stowage 0.70.0 published it)\n" + needsFix
)

// A release this stowage is too old for is refused by pin and by a run, each showing stowage's
// refusal whole, the Stowage to upgrade to included: stowage-deploy relays it, never judges it.
func TestAReleaseThisStowageCannotReadIsRefusedNamingTheStowageToUse(t *testing.T) {
	t.Parallel()
	fl := newFlows(t)
	ctx := context.Background()
	fl.rel.publish("alpha", "2026.12.4")
	fl.rel.refuse = needsRefusal
	if err := fl.a.Pin(ctx, "alpha", "2026.12.4", PinOpts{}); err == nil || !strings.Contains(err.Error(), needsFix) {
		t.Errorf("pin: %v", err)
	}
	if err := fl.a.Create(ctx, "acme", CreateOpts{Stack: "pair", With: []string{"app"}, Options: Given{"size": {"small"}}}); err == nil || !strings.Contains(err.Error(), needsFix) {
		t.Errorf("a run: %v", err)
	}
}
