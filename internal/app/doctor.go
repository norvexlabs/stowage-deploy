package app

import (
	"context"
	"crypto/rand"
	"crypto/sha256"
	"crypto/x509"
	"encoding/hex"
	"encoding/json"
	"encoding/pem"
	"errors"
	"fmt"
	"maps"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"

	"github.com/norvexlabs/stowage-deploy/internal/env"
	"github.com/norvexlabs/stowage-deploy/internal/identity"
	"github.com/norvexlabs/stowage-deploy/internal/model"
	"github.com/norvexlabs/stowage-deploy/internal/operator"
	"github.com/norvexlabs/stowage-deploy/internal/roots"
	"github.com/norvexlabs/stowage-deploy/internal/store"
	"github.com/norvexlabs/stowage-deploy/internal/stowagecli"
	"github.com/norvexlabs/stowage-deploy/internal/tofu"
)

// DoctorOpts is which checks run beside the directory's own.
type DoctorOpts struct {
	// Releases checks stowage and the release keys (a development run takes no release).
	Releases bool
	// Pins checks each pinned product (create leaves them out: it checks the products it opens).
	Pins bool
	// SealsAfter is a run that seals for AGE_RECIPIENTS after the checks (create): its seal warns
	// of classic keys alone, so the age check does not.
	SealsAfter bool
	// Clouds checks each cloud a deployment uses, and each a stack names, beside
	// PROVIDER's. Without it (create) PROVIDER's alone
	// is looked at, and what it lacks is not a failure: create refuses what its own clouds lack.
	Clouds bool
}

// Check is one doctor check: what it looked at, what it found, and its failure (nil: passed).
type Check struct {
	Name, Detail string
	Err          error
	// Warn is what the check warns of, whether it passed or failed.
	Warn string
}

// Doctor checks the operator's directory home before anything is made, each check on its own:
// the stowage and OpenTofu found, .env complete (the tool's keys, the store's, each cloud's, each pinned
// product's), each pin's release still signed by a release key, the store reachable and honouring
// conditional writes, this machine within each cloud's SSH_SOURCES, the age identity opening what is sealed
// for AGE_RECIPIENTS (unset: nothing is sealed, said), and AGE_RECIPIENTS the keys the store
// records its sealed objects sealed for. load opens the directory as every command does (Load);
// nil: Load.
func Doctor(ctx context.Context, home, cache string, load func(home, cache string) (*App, error), o DoctorOpts) []Check {
	if load == nil {
		load = Load
	}
	var out []Check
	add := func(name, detail string, err error) { out = append(out, Check{Name: name, Detail: detail, Err: err}) }
	vals, err := env.Read(filepath.Join(home, ".env"))
	if err != nil {
		add(".env", "", fmt.Errorf("%w: `stowage-deploy init` writes one", err))
		return out
	}
	raw := &App{Home: home, Cache: cache, UserHome: os.Getenv("HOME"), Env: vals}
	if !o.Releases {
		// no release taken: neither stowage nor the release keys are needed
	} else if cli, err := raw.releases(); err != nil {
		add("stowage", "", err)
	} else if err := cli.Capabilities(ctx); err != nil {
		add("stowage", "", err)
	} else {
		add("stowage", fmt.Sprintf("%s names %s", cli.Bin, stowagecli.Capability), nil)
	}
	version := exec.CommandContext(ctx, tofu.Binary, "version")
	version.Env = env.Child("TF_*")
	if v, err := version.Output(); err != nil {
		add("opentofu", "", fmt.Errorf("%s version: %v: install OpenTofu", tofu.Binary, err))
	} else {
		add("opentofu", strings.SplitN(strings.TrimSpace(string(v)), "\n", 2)[0], nil)
	}
	a, err := load(home, cache)
	if err != nil {
		add(".env", "", err)
		return out
	}
	clouds := []checkedCloud{{name: a.Provider, why: "PROVIDER"}}
	if o.Clouds {
		clouds, err = a.checkedClouds(ctx)
	}
	clouds, c := a.cloudKeys(clouds)
	if err != nil { // a stack that does not read may name another
		c.Warn = joinWarn(c.Warn, "not read for the clouds it names: "+err.Error())
	}
	if c.Err != nil && !o.Clouds {
		c = Check{Name: c.Name, Detail: "the tool's and the store's keys"}
	}
	out = append(out, c)
	if o.Releases {
		judged := true
		fps, err := keyFingerprints(a)
		add("release keys", strings.Join(fps, ", "), err)
		if err != nil {
			judged = false // a refusal could be the failed file's, not a key's taken out
		}
		for _, product := range pinnedProducts(home) {
			if !o.Pins {
				break
			}
			add("release "+product, "", nil)
			out[len(out)-1].Detail, out[len(out)-1].Err = a.doctorPin(ctx, product)
		}
		if o.Pins && judged {
			detail, err := a.deployedReleases(ctx)
			add("deployed releases", detail, err)
		}
	}
	add("store", a.Store.Describe(), conditionalWrite(ctx, a.Store, a.Layout.Prefix))
	pre := a.newPreflight()
	shared := a.sharedSources(clouds)
	pairs, on := [][2]string{}, map[[2]string][]checkedCloud{} // the clouds given each pair of keys
	for _, c := range clouds {
		k := [2]string{a.cloudKey(sourcesKey, c.name), a.cloudKey(addressKey, c.name)}
		if on[k] == nil {
			pairs = append(pairs, k)
		}
		on[k] = append(on[k], c)
		pre.told[c.name] = true // shared says it
	}
	for _, k := range pairs {
		var names []string
		planned := true // no cloud of the pair but by a stack
		for _, c := range on[k] {
			names, planned = append(names, c.name), planned && c.planned
		}
		c := Check{Name: k[0], Detail: "on " + strings.Join(names, " and ") + ": "}
		err := pre.check(ctx, names[0])
		switch {
		case err == nil:
			if here, why, _ := pre.address(ctx, k[1]); here == "" {
				c.Detail += "not checked, " + why
			} else {
				c.Detail += "this machine admitted (" + a.Env.Get(k[1]) + ")"
			}
		case !o.Clouds:
			continue
		case planned:
			c.Detail, c.Warn = c.Detail+"no unit there yet", err.Error()
		default:
			c.Detail, c.Err = "", fmt.Errorf("%s%w", c.Detail, err)
		}
		if k[0] == sourcesKey {
			c.Warn, shared = joinWarn(c.Warn, shared), "" // once, whatever the addresses
		}
		out = append(out, c)
	}
	if a.Env.Get("AGE_RECIPIENTS") == "" {
		add("age", "AGE_RECIPIENTS unset: nothing is sealed (no backup of the operator's files, no backup settings)", nil)
	} else {
		add("age", a.identityFile(), opensSealed(a.keys()))
		if !o.SealsAfter {
			out[len(out)-1].Warn = operator.ClassicWarning(a.Env.Get("AGE_RECIPIENTS"))
		}
		add("recipients", "", nil)
		c := &out[len(out)-1]
		c.Detail, c.Warn, c.Err = recordedKeys(ctx, a.keys())
	}
	return out
}

// checkedCloud is a cloud doctor checks, and why: PROVIDER's, one deployments use, or one only the
// operator's stacks name (planned), which no unit is on: what it lacks is warned of, as the stack may
// never be used, and refused by the create that uses it.
type checkedCloud struct {
	name, why string
	planned   bool
}

// checkedClouds is PROVIDER's cloud, those deployments use and those stacks/ names, sorted. A stack that
// does not read is in the error, beside the clouds of the rest; a record that does not is named by the
// deployed releases' check.
func (a *App) checkedClouds(ctx context.Context) ([]checkedCloud, error) {
	named, err := a.cloudsNamed("")
	used, _ := a.cloudsUsed(ctx, "")
	in := map[string]checkedCloud{}
	for c, stacks := range named {
		in[c] = checkedCloud{name: c, why: strings.Join(stacks, ", "), planned: true}
	}
	for c, slugs := range used {
		in[c] = checkedCloud{name: c, why: strings.Join(slugs, ", ")}
	}
	in[a.Provider] = checkedCloud{name: a.Provider, why: "PROVIDER"}
	var out []checkedCloud
	for _, c := range slices.Sorted(maps.Keys(in)) {
		out = append(out, in[c])
	}
	return out, err
}

// joinWarn is two warnings as one, either empty.
func joinWarn(a, b string) string {
	if a == "" || b == "" {
		return a + b
	}
	return a + "; " + b
}

// sharedSources warns when the boxes of several of clouds admit the same SSH sources, SSH_SOURCES: an
// on-premise range in it is admitted on every one.
func (a *App) sharedSources(clouds []checkedCloud) string {
	var on, own []string
	for _, c := range clouds {
		if a.cloudKey(sourcesKey, c.name) == sourcesKey {
			on, own = append(on, c.name), append(own, ofCloud(sourcesKey, c.name))
		}
	}
	if len(on) < 2 {
		return ""
	}
	return fmt.Sprintf("the boxes on %s all admit %s: %s gives one cloud its own (and PUBLIC_ADDRESS_<CLOUD> this machine's address as its boxes see it)", strings.Join(on, " and "), sourcesKey, strings.Join(own, " or "))
}

// cloudKeys is the check that .env has the keys of each of clouds, each named with why it is checked,
// and clouds less the planned ones that lack theirs, which are warned of.
func (a *App) cloudKeys(clouds []checkedCloud) ([]checkedCloud, Check) {
	var errs []error
	var left []checkedCloud
	c := Check{Name: ".env"}
	has := []string{"the tool's", "the store's"}
	for _, cl := range clouds {
		_, err := a.cloud(cl.name)
		if err != nil && cl.planned {
			c.Warn = joinWarn(c.Warn, fmt.Sprintf("%s: %v: a create there is refused", cl.why, err))
			continue
		}
		left = append(left, cl)
		has = append(has, fmt.Sprintf("%s's (%s)", cl.name, cl.why))
		if err != nil && cl.name != a.Provider {
			err = fmt.Errorf("%s: %w", cl.why, err)
		}
		if err != nil {
			errs = append(errs, err)
		}
	}
	if c.Err = errors.Join(errs...); c.Err == nil {
		c.Detail = strings.Join(has[:len(has)-1], ", ") + " and " + has[len(has)-1] + " keys"
	}
	return left, c
}

// recordedKeys checks AGE_RECIPIENTS against the keys the store's sealed objects are sealed for,
// with the comparison and the refusal every backup and seal gives (operator.Keys.CompareSealedFor).
// A store whose backup identity's keys are not recorded passes with a note: recipients would make
// a new backup identity, as it cannot tell a key added from one removed.
func recordedKeys(ctx context.Context, k *operator.Keys) (detail, warn string, err error) {
	rec, err := k.CompareSealedFor(ctx)
	if err != nil {
		return "", "", err
	}
	if rec != nil {
		return fmt.Sprintf("AGE_RECIPIENTS are the %d key(s) the store's sealed objects are sealed for", len(rec)), "", nil
	}
	has, err := k.HasBackupIdentity(ctx)
	if err != nil {
		return "", "", err
	}
	if !has {
		return "no backup identity in the store yet: the first create, reconfigure, backup or backup import makes it and records AGE_RECIPIENTS", "", nil
	}
	return "the keys the store's sealed objects are sealed for are not recorded (a store made before stowage-deploy 0.9.0)",
		"stowage-deploy recipients would make a new backup identity on its first run, as it cannot tell a key added from one removed; nothing is refused until it records them", nil
}

// doctorPin checks product's pin: its release and each box's installer still signed by a release key
// its roots check them with, and its .env keys as every run checks them.
func (a *App) doctorPin(ctx context.Context, product string) (string, error) {
	p, err := model.ReadPin(a.Home, product)
	if err != nil {
		return "", err
	}
	clouds, _ := a.cloudsOf(ctx, product) // of what reads: the deployed releases are checked on their own
	r, d, err := a.checkPin(ctx, product, p, clouds, nil)
	if r == nil {
		return "", err
	}
	detail := fmt.Sprintf("%s (revision %d) on %s", p.Version, p.Revision, p.Channel)
	if r.Yanked {
		detail += ", yanked since it was pinned"
	}
	if err != nil {
		return detail, err
	}
	if _, err := a.envInputs(d); err != nil {
		return detail, err // the rule every run applies: required keys, with: pairs, file keys
	}
	return detail, nil
}

// checkPin checks what a run of a unit at p reads: its package's release signed by a release key, asked
// though the package is in the cache (another machine fetches it), and each box's installer by a key
// its roots on clouds are given (rootKeys; root names a unit's, on its one cloud; nil any). Which key is not compared: a release may carry several signatures.
// It returns the release once it is signed, and the package's descriptor.
func (a *App) checkPin(ctx context.Context, product string, p *model.Pin, clouds []string, root *string) (*stowagecli.Release, *model.Descriptor, error) {
	r, err := a.Releases.Resolve(ctx, stowagecli.Want{Repo: p.From, Version: p.Version, Channel: p.Channel, Revision: p.Revision, AllowYanked: true})
	if err != nil {
		return nil, nil, err
	}
	if r.OpenTofu != "" && r.OpenTofu != p.OpenTofu { // what roots.Ensure refuses once it fetches it
		return r, nil, fmt.Errorf("%s %s (revision %d) now names the package %s, not the pinned %s: pin the product again", p.From, p.Version, p.Revision, r.OpenTofu, p.OpenTofu)
	}
	dir, err := roots.Ensure(ctx, a.Releases, a.Cache, p)
	if err != nil {
		return r, nil, err
	}
	d, err := Descriptor(dir, product)
	if err != nil {
		return r, nil, err
	}
	takes, err := takesKeys(dir, d, clouds, root)
	if err != nil {
		return r, d, err
	}
	if takes {
		if _, err := a.rootKeys(d); err != nil {
			return r, d, err
		}
	}
	for _, box := range slices.Sorted(maps.Keys(p.Installers)) {
		if err := a.checkInstaller(ctx, p, p.Installers[box], takes && !d.WorkflowIdentities); err != nil {
			return r, d, fmt.Errorf("box %s: %w", box, err)
		}
	}
	return r, d, nil
}

// checkInstaller checks that a release signed by a release key (public: a public one) names ref, the
// installer of a box of p. A pin records its package's revision alone: another repository's is looked
// for from the one Stowage answers downwards, then above it (Stowage answers one not yanked first).
func (a *App) checkInstaller(ctx context.Context, p *model.Pin, ref string, public bool) error {
	repo, _, _ := strings.Cut(ref, "@")
	w := stowagecli.Want{Repo: repo, Version: p.Version, Channel: p.Channel, AllowYanked: true, PublicOnly: public}
	if repo == p.From {
		w.Revision = p.Revision
	}
	r, err := a.Releases.Resolve(ctx, w)
	if err != nil || r.Installer == ref {
		return err
	}
	if repo != p.From {
		// at is whether revision rev is signed, and names ref.
		at := func(rev int) (signed, found bool, err error) {
			w.Revision = rev
			r, err := a.Releases.Resolve(ctx, w)
			if errors.As(err, new(*stowagecli.Refused)) {
				return false, false, nil
			}
			return err == nil, err == nil && r.Installer == ref, err
		}
		answered := r.Release.Revision
		for rev := answered - 1; rev > 0; rev-- {
			if _, found, err := at(rev); err != nil || found {
				return err
			}
		}
		for rev, signed := answered+1, true; signed; rev++ {
			var found bool
			if signed, found, err = at(rev); err != nil || found {
				return err
			}
		}
	}
	return &stowagecli.Refused{Msg: fmt.Sprintf("no release of %s %s on %s that a key its roots are given signs names the installer pinned, %s: it is signed by a key left out, or was replaced (pin the product again, then upgrade)", repo, p.Version, p.Channel, ref)}
}

// deployedReleases checks each release a deployment's units are at as doctorPin checks a pin's: their
// next run may fetch it again (another machine, a cleared cache). A key taken out before every unit
// left the releases it alone signed is named here, not by that run.
func (a *App) deployedReleases(ctx context.Context) (string, error) {
	slugs, err := a.Slugs(ctx)
	if err != nil {
		return "", err
	}
	type release struct {
		product string
		cloud   string
		pin     *model.Pin
		root    *string // its units' root; nil: their stack does not say
		units   []string
	}
	at := map[string]*release{}
	released := map[string]bool{} // at's, whatever the cloud
	var errs []error
	for _, slug := range slugs {
		d, err := a.Record(ctx, slug)
		if err != nil {
			errs = append(errs, err)
			continue
		}
		stack, _ := a.Stack(d.Stack) // one that cannot be read is told by a run: any root stands for its units'
		for _, ref := range d.Refs() {
			inst, _ := d.Get(ref)
			if inst.Pin == nil || inst.Dev != nil {
				continue // carried from another tool, or a local package: no release is fetched
			}
			product := d.Units[ref.Unit].Product
			b, err := json.Marshal(inst.Pin)
			if err != nil {
				return "", err
			}
			var root *string
			k := product + " " + string(b)
			if stack != nil {
				if su, ok := stack.Units[ref.Unit]; ok {
					root = &su.Root
					k += " " + su.Root
				}
			}
			released[k] = true
			k += " " + inst.Cloud
			if at[k] == nil {
				at[k] = &release{product: product, cloud: inst.Cloud, pin: inst.Pin, root: root}
			}
			at[k].units = append(at[k].units, slug+"/"+ref.String())
		}
	}
	for _, k := range slices.Sorted(maps.Keys(at)) {
		r := at[k]
		_, _, err := a.checkPin(ctx, r.product, r.pin, []string{r.cloud}, r.root)
		if err == nil {
			continue
		}
		fix := ""
		if errors.As(err, new(*stowagecli.Refused)) {
			fix = " (if a release key was taken out of RELEASE_PUBLIC_KEY_FILES, put it back until every unit is upgraded from this release)"
		}
		errs = append(errs, fmt.Errorf("%s, at %s %s: %w%s", strings.Join(r.units, ", "), r.pin.From, r.pin.Version, err, fix))
	}
	if len(errs) > 0 {
		return "", errors.Join(errs...)
	}
	return fmt.Sprintf("the %d release(s) deployed units are at are signed by a release key", len(released)), nil
}

// keyFingerprints is what each release key is called in a pin's SIGNED_BY (Stowage's signed_by).
func keyFingerprints(a *App) ([]string, error) {
	files, err := a.releaseKeys()
	if err != nil {
		return nil, err
	}
	if len(files) == 0 {
		return nil, errors.New("RELEASE_PUBLIC_KEY_FILES names no key: the release keys are the only trust")
	}
	var out []string
	for _, f := range files {
		b, err := os.ReadFile(f)
		if err != nil {
			return out, fmt.Errorf("RELEASE_PUBLIC_KEY_FILES: %w", err)
		}
		s, err := signer(b)
		if err != nil {
			return out, fmt.Errorf("RELEASE_PUBLIC_KEY_FILES: %s: %v", f, err)
		}
		out = append(out, s)
	}
	return out, nil
}

// signer is what a release key's file is called in a pin's SIGNED_BY: a public key's sha256:, or the
// name of the release workflow whose identity it holds.
func signer(b []byte) (string, error) {
	if identity.Is(b) {
		i, err := identity.Parse(b)
		if err != nil {
			return "", fmt.Errorf("not a release workflow's identity: %w", err)
		}
		return i.String(), nil
	}
	pub, err := publicKey(b)
	if err != nil {
		return "", err
	}
	der, err := x509.MarshalPKIXPublicKey(pub) // re-marshalled, as Stowage's signed_by hashes it
	if err != nil {
		return "", err
	}
	sum := sha256.Sum256(der)
	return "sha256:" + hex.EncodeToString(sum[:]), nil
}

// publicKey is a PEM file's public key as Stowage reads a release key: its first block, a PUBLIC
// KEY (PKIX) or an RSA PUBLIC KEY (PKCS#1); any other first block is refused.
func publicKey(b []byte) (any, error) {
	blk, _ := pem.Decode(b)
	switch {
	case blk == nil:
		return nil, errors.New("no PEM block: not a public key")
	case blk.Type == "PUBLIC KEY":
		return x509.ParsePKIXPublicKey(blk.Bytes)
	case blk.Type == "RSA PUBLIC KEY":
		return x509.ParsePKCS1PublicKey(blk.Bytes)
	}
	return nil, fmt.Errorf("its first PEM block is %s, not PUBLIC KEY: Stowage reads the first block alone; keep the key alone in the file", blk.Type)
}

// pinnedProducts is the products pins/ holds, sorted.
func pinnedProducts(home string) []string {
	files, _ := filepath.Glob(filepath.Join(home, "pins", "*.env"))
	var out []string
	for _, f := range files {
		out = append(out, strings.TrimSuffix(filepath.Base(f), ".env"))
	}
	slices.Sort(out)
	return out
}

// conditionalWrite writes a probe object under prefix's reserved operator/ twice with PutNew, the
// second refused as the state lock and the backup identity need, then purges it (every version).
func conditionalWrite(ctx context.Context, s store.Store, prefix string) (err error) {
	b := make([]byte, 8)
	_, _ = rand.Read(b)
	key := prefix + "/operator/doctor-" + hex.EncodeToString(b)
	if err := s.PutNew(ctx, key, []byte("probe")); err != nil {
		return fmt.Errorf("a write to %s: %w", s.Describe(), err)
	}
	defer func() {
		if perr := s.Purge(context.WithoutCancel(ctx), key); perr != nil && err == nil {
			err = fmt.Errorf("the probe %s could not be removed (%v): delete it, and give the store's key the right to delete object versions", key, perr)
		}
	}()
	switch err := s.PutNew(ctx, key, []byte("probe")); {
	case errors.Is(err, store.ErrExists):
		return nil
	case err != nil:
		return fmt.Errorf("a second write to %s: %w", s.Describe(), err)
	default:
		return fmt.Errorf("%s does not honour conditional writes (If-None-Match: a second create of one key was not refused): the state lock and the backup identity need them; use a store that does", s.Describe())
	}
}

// opensSealed seals a probe for AGE_RECIPIENTS and opens it with AGE_IDENTITY_FILE: what bootstrap
// and restore do with the operator's files.
func opensSealed(k *operator.Keys) error {
	to, err := k.Operators()
	if err != nil {
		return err
	}
	sealed, err := operator.Seal([]byte("probe"), to)
	if err != nil {
		return err
	}
	ids, err := k.Identities()
	if err != nil {
		return err
	}
	if _, err := operator.Open(sealed, ids); err != nil {
		return fmt.Errorf("AGE_IDENTITY_FILE opens nothing sealed for AGE_RECIPIENTS (%v): give the identity of one of the recipients", err)
	}
	return nil
}
