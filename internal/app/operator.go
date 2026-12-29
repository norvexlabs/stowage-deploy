package app

import (
	"context"
	"errors"
	"fmt"
	"maps"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"time"

	"github.com/norvexlabs/stowage-deploy/internal/backend"
	"github.com/norvexlabs/stowage-deploy/internal/env"
	"github.com/norvexlabs/stowage-deploy/internal/model"
	"github.com/norvexlabs/stowage-deploy/internal/operator"
	"github.com/norvexlabs/stowage-deploy/internal/ui"
)

func userHome() string {
	h, _ := os.UserHomeDir()
	return h
}

// OperatorFiles is the names of the operator's files, as sealed: .env, the stacks, the pins, the
// files .env names by the tool's keys (SSH_KEY_FILE and its .pub, RELEASE_PUBLIC_KEY_FILES), and,
// for every deployment, its products' env keys marked operator_file and its options' operator
// files that exist.
func (a *App) OperatorFiles(ctx context.Context) ([]string, error) {
	names, _, err := a.operatorFiles(ctx)
	return names, err
}

// operatorFiles is OperatorFiles and the options' operator file patterns they may be of.
func (a *App) operatorFiles(ctx context.Context) ([]string, []string, error) {
	raw, err := a.rawEnv()
	if err != nil {
		return nil, nil, err
	}
	var names []string
	var bad []error // every name the seal cannot take, each named
	pats := map[string]bool{}
	add := func(what, v string) error {
		n, err := operator.FileName(v)
		if err != nil {
			bad = append(bad, fmt.Errorf("%s=%s: %w", what, v, err))
			return nil
		}
		names = append(names, n)
		return nil
	}
	for _, pat := range []string{"stacks/*.yaml", "pins/*.env"} {
		m, err := filepath.Glob(filepath.Join(a.Home, filepath.FromSlash(pat)))
		if err != nil {
			return nil, nil, err
		}
		for _, f := range m {
			rel, _ := filepath.Rel(a.Home, f)
			names = append(names, filepath.ToSlash(rel))
		}
	}
	// SSH_KEY_FILE as Load takes it (~/… alone), its refusal named as Load names it.
	if key, err := sshKeyFile(raw["SSH_KEY_FILE"], a.UserHome, a.Home); err != nil {
		bad = append(bad, err)
	} else {
		for _, f := range []string{key, key + ".pub"} {
			if err := add("SSH_KEY_FILE", f); err != nil {
				return nil, nil, err
			}
		}
	}
	for _, k := range env.List(raw["RELEASE_PUBLIC_KEY_FILES"]) {
		if err := add("RELEASE_PUBLIC_KEY_FILES", k); err != nil {
			return nil, nil, err
		}
	}
	slugs, err := a.Slugs(ctx)
	if err != nil {
		return nil, nil, err
	}
	for _, slug := range slugs {
		dep, err := a.Record(ctx, slug)
		if err != nil {
			return nil, nil, err
		}
		for _, ref := range dep.Refs() {
			inst, _ := dep.Get(ref)
			if inst.Carried {
				continue // no package yet: its files count once adopt takes it up
			}
			_, d, err := a.productAt(ctx, dep.Units[ref.Unit].Product, inst)
			if err != nil {
				return nil, nil, err
			}
			for _, k := range sortedNames(d.Env) {
				if e := d.Env[k]; e.OperatorFile && raw[k] != "" {
					if err := add(k, raw[k]); err != nil {
						return nil, nil, err
					}
				}
			}
			for _, o := range d.CreateOptions {
				if o.OperatorFile == "" {
					continue
				}
				pats[o.OperatorFile] = true
				rel := strings.ReplaceAll(o.OperatorFile, "{slug}", slug)
				if _, err := os.Stat(a.path(rel)); err == nil {
					if err := add("operator_file", rel); err != nil {
						return nil, nil, err
					}
				}
			}
		}
	}
	if len(bad) > 0 {
		return nil, nil, errors.Join(bad...)
	}
	sort.Strings(names)
	var patterns []string
	for p := range pats {
		patterns = append(patterns, p)
	}
	sort.Strings(patterns)
	return names, patterns, nil
}

// rawEnv is .env's values as written: a leading ~/ kept, as the seal names the files.
func (a *App) rawEnv() (map[string]string, error) {
	data, err := os.ReadFile(filepath.Join(a.Home, ".env"))
	if err != nil {
		return nil, err
	}
	return env.Raw(".env", data)
}

// warnf says a warning; a test replaces it to read them.
var warnf = ui.Warn

// sealing makes r a run whose operator's files are sealed after it (create, add, reconfigure,
// restore, remove): with AGE_RECIPIENTS set, what the seal after it would refuse is warned of
// before the run changes anything — the seal's own list (operatorFiles: the tool's keys, every
// recorded deployment's products), and a product a create opens before it is recorded, as its
// unit is opened — so the seal's warning after the run is never the first. Nothing is refused for
// it.
func (r *run) sealing() {
	if r.a.Env.Get("AGE_RECIPIENTS") == "" {
		return
	}
	r.a.warnClassic()
	raw, err := r.a.rawEnv()
	if err != nil {
		warnf("the operator's files: %v", err)
		return
	}
	r.sealRaw, r.sealWarned = raw, map[string]bool{}
	if _, _, err := r.a.operatorFiles(r.ctx); err != nil {
		var each []string
		if j, ok := err.(interface{ Unwrap() []error }); ok {
			for _, e := range j.Unwrap() {
				each = append(each, e.Error())
			}
		} else {
			each = []string{err.Error()}
		}
		r.warnSeal(each)
	}
}

// sealableProduct warns, when r seals, of d's operator_file keys the seal could not take.
func (r *run) sealableProduct(d *model.Descriptor) {
	if r.sealRaw != nil {
		r.warnSeal(sealProblems(r.sealRaw, d))
	}
}

func (r *run) warnSeal(problems []string) {
	for _, p := range problems {
		if !r.sealWarned[p] {
			r.sealWarned[p] = true
			warnf("the operator's files will not be sealed after this run: %s", p)
		}
	}
}

// sealProblems is each operator_file key of d whose file raw (.env as written) names so the seal
// could not take it: "KEY=value: why", as operatorFiles refuses it.
func sealProblems(raw map[string]string, d *model.Descriptor) []string {
	var out []string
	for _, k := range sortedNames(d.Env) {
		if v := raw[k]; d.Env[k].OperatorFile && v != "" {
			if _, err := operator.FileName(v); err != nil {
				out = append(out, fmt.Sprintf("%s=%s: %v", k, v, err))
			}
		}
	}
	return out
}

// warnClassic warns of AGE_RECIPIENTS holding classic keys alone, once a run: before what is
// sealed for them (the operator's files, the backup identity, a backup) is written.
func (a *App) warnClassic() {
	a.classic.Do(func() {
		if w := operator.ClassicWarning(a.Env.Get("AGE_RECIPIENTS")); w != "" {
			warnf("%s", w)
		}
	})
}

// sealLockWait is how long a seal waits for the operator's lock another run holds; tests shorten it.
var sealLockWait = 30 * time.Second

// SealOperator seals the operator's files, with their manifest, for AGE_RECIPIENTS in the store,
// under the operator's lock: never for keys other than those the store's sealed objects are sealed
// for (recipients changes them).
func (a *App) SealOperator(ctx context.Context) error {
	a.warnClassic()
	release, err := a.lockOperator(ctx, "seal", sealLockWait)
	if err != nil {
		return err
	}
	defer release()
	return a.sealOperatorLocked(ctx)
}

// sealOperatorLocked is SealOperator by a run holding the operator's lock.
func (a *App) sealOperatorLocked(ctx context.Context) error {
	names, patterns, err := a.operatorFiles(ctx)
	if err != nil {
		return fmt.Errorf("the operator's files: %w", err)
	}
	k := a.keys()
	if err := k.CheckSealedFor(ctx); err != nil {
		return err
	}
	f := &operator.Files{Dir: a.Home, UserHome: a.UserHome, Keys: k}
	return f.Seal(ctx, names, patterns)
}

// Bootstrap makes home an operator's directory again from the store: given the store's keys
// (STATE_*) and the operator's age identity (AGE_IDENTITY_FILE) in v, the environment. It needs no
// .env, cloud, descriptor or pin: the archive's manifest names its files. A ~/ file is written under
// user, the user's home directory when "", and a path v names is read there (a quoted ~/ reaches the
// environment as written: it is read as .env's would be).
func Bootstrap(ctx context.Context, home, user string, v env.Values) error {
	if user == "" {
		user = userHome()
	}
	v = maps.Clone(v)
	for _, k := range []string{"STATE_DIR", "AGE_IDENTITY_FILE"} {
		p := env.HomeOf(v.Get(k), user)
		if strings.HasPrefix(p, "~/") {
			return fmt.Errorf("%s=%s: no home directory is known for its ~/ (HOME unset): set HOME", k, p)
		}
		if p != "" {
			v[k] = p
		}
	}
	b, err := backend.Open(home, v)
	if m := (*env.Missing)(nil); errors.As(err, &m) {
		return fmt.Errorf("the environment lacks %s: bootstrap has no .env yet and reads the state store's keys there (%sor STATE_STORE=local and STATE_DIR); it needs no cloud's", strings.Join(m.Keys, " "), backend.RegionNote(v))
	}
	if err != nil {
		return err
	}
	layout, err := layoutOf(v)
	if err != nil {
		return err
	}
	a := &App{Home: home, Env: v, Backend: b, Store: b.Objects(), Layout: layout}
	f := &operator.Files{Dir: home, UserHome: user, Keys: a.keys()}
	return f.Bootstrap(ctx)
}
