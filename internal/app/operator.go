package app

import (
	"context"
	"fmt"
	"os"
	"path/filepath"
	"sort"
	"strings"

	"github.com/norvexlabs/stowage-deploy/internal/env"
	"github.com/norvexlabs/stowage-deploy/internal/operator"
	"github.com/norvexlabs/stowage-deploy/internal/provider"
	"github.com/norvexlabs/stowage-deploy/internal/store"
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
	data, err := os.ReadFile(filepath.Join(a.Home, ".env"))
	if err != nil {
		return nil, nil, err
	}
	raw, err := env.Raw(".env", data)
	if err != nil {
		return nil, nil, err
	}
	var names []string
	pats := map[string]bool{}
	add := func(what, v string) error {
		n, err := operator.FileName(v)
		if err != nil {
			return fmt.Errorf("%s=%s: %w", what, v, err)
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
	key := raw["SSH_KEY_FILE"]
	if key == "" {
		key = operator.DefaultSSHKey
	}
	if err := add("SSH_KEY_FILE", key); err != nil {
		return nil, nil, err
	}
	if err := add("SSH_KEY_FILE", key+".pub"); err != nil {
		return nil, nil, err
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
			for k, e := range d.Env {
				if e.OperatorFile && raw[k] != "" {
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
	sort.Strings(names)
	var patterns []string
	for p := range pats {
		patterns = append(patterns, p)
	}
	sort.Strings(patterns)
	return names, patterns, nil
}

// SealOperator seals the operator's files, with their manifest, for AGE_RECIPIENTS in the store.
func (a *App) SealOperator(ctx context.Context) error {
	names, patterns, err := a.operatorFiles(ctx)
	if err != nil {
		return fmt.Errorf("the operator's files: %w", err)
	}
	f := &operator.Files{Dir: a.Home, UserHome: userHome(), Keys: a.keys()}
	return f.Seal(ctx, names, patterns)
}

// Bootstrap makes home an operator's directory again from the store: given the cloud's keys
// (PROVIDER and its own, STATE_PREFIX) and the operator's age identity (AGE_IDENTITY_FILE) in v,
// the environment. It needs no .env, descriptor or pin: the archive's manifest names its files.
func Bootstrap(ctx context.Context, home string, v env.Values) error {
	p, err := provider.For(v)
	if err != nil {
		return fmt.Errorf("%w — give it in the environment, with the cloud's keys", err)
	}
	st, _, err := stateOf(home, v, p)
	if err != nil {
		return err
	}
	a := &App{Home: home, Env: v, P: p, Store: st, Layout: store.Layout{Prefix: v.Or("STATE_PREFIX", DefaultPrefix)}}
	f := &operator.Files{Dir: home, UserHome: userHome(), Keys: a.keys()}
	return f.Bootstrap(ctx)
}
