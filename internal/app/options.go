package app

import (
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"sort"
	"strings"

	"github.com/norvexlabs/stowage-deploy/internal/backup"
	"github.com/norvexlabs/stowage-deploy/internal/env"
	"github.com/norvexlabs/stowage-deploy/internal/model"
	"github.com/norvexlabs/stowage-deploy/internal/ui"
	"github.com/norvexlabs/stowage-deploy/internal/unit"
)

// Given is the create options an operator gives a command, by name, each as typed: a value,
// @FILE or - (asked on the terminal) where the option takes them; a list option repeated or
// comma-separated.
type Given map[string][]string

// optMode is what options are resolved for.
type optMode int

const (
	// forCreate: create and add. A later option is refused; an option to ask is asked.
	forCreate optMode = iota
	// forReconfigure: changed options and later values.
	forReconfigure
)

// resolved is a unit's options as root variables.
type resolved struct {
	// settings is the plain values, recorded in the deployment's record.
	settings map[string]any
	// secret is the secret values of this run (an operator file keeps one that names it).
	secret unit.Inputs
	// later is the later variables given (reconfigure).
	later map[string]bool
	// values is every option's value by option name (a handoff's answer may name it).
	values map[string]any
	// files is the operator files to write (path → content), once every option is checked.
	files map[string]string
	// kept is the variables of the secret options, not later, kept in operator files this run
	// gives (the instance's Kept).
	kept []string
}

// write writes the operator files of every resolved unit: 0600, whole or not at all.
func writeFiles(rs []*resolved) error {
	for _, r := range rs {
		for p, c := range r.files {
			if err := model.WriteFile(p, []byte(c), 0o600); err != nil {
				return fmt.Errorf("an operator file: %w", err)
			}
		}
	}
	return nil
}

// keptByOne refuses a repeated unit whose root takes a secret option kept in an operator file: the
// file (`{slug}` its one placeholder) holds one value for the deployment, which its instances
// would share and overwrite.
func keptByOne(un *Opened) error {
	if !un.Stack.Units[un.Ref.Unit].Repeated {
		return nil
	}
	for _, name := range sortedNames(un.Descriptor.CreateOptions) {
		if o := un.Descriptor.CreateOptions[name]; o.Secret && o.OperatorFile != "" && takes(un, name, o) {
			return fmt.Errorf("%s: unit %s is repeated, and its root takes --%s, a secret kept in one operator file for the deployment, which its instances would share: a repeated unit's root takes no such option", un.Name(), un.Ref.Unit, name)
		}
	}
	return nil
}

// operatorFile is an option's operator file for a deployment.
func (a *App) operatorFile(o model.Option, slug string) string {
	return a.path(strings.ReplaceAll(o.OperatorFile, "{slug}", slug))
}

// resolveOptions is a unit's options from what the operator gave and a template: those of its
// product's descriptor whose variable its root on this cloud declares. used collects the options
// taken, so one no unit takes is refused by the caller. exports is the unit's boxes in the set a
// create makes it from (nil: none): an option with from_export takes its value from them.
func (a *App) resolveOptions(un *Opened, given Given, tpl model.Template, used map[string]bool, mode optMode, resume bool, exports map[string]*setBox) (*resolved, error) {
	if err := keptByOne(un); err != nil {
		return nil, err
	}
	slug, u, stack, d := un.Deployment.Slug, un.Ref.Unit, un.Stack, un.Descriptor
	r := &resolved{settings: map[string]any{}, secret: unit.Inputs{}, later: map[string]bool{}, values: map[string]any{}, files: map[string]string{}}
	laterOf := map[string]string{} // option → later variable
	for v, l := range stack.Later[u] {
		laterOf[l.Option] = v
	}
	names := make([]string, 0, len(d.CreateOptions))
	for n := range d.CreateOptions {
		names = append(names, n)
	}
	sort.Strings(names)
	for _, name := range names {
		o := d.CreateOptions[name]
		if !takes(un, name, o) {
			continue
		}
		raw, isGiven := given[name]
		laterVar, isLater := laterOf[name]
		if isLater && mode == forCreate {
			if isGiven {
				return nil, fmt.Errorf("--%s: given once the deployment runs (stowage-deploy reconfigure %s --%s …)", name, slug, name)
			}
			continue
		}
		if isGiven {
			used[name] = true
		}
		var items []string
		if tv, ok := tpl[name]; ok && mode == forCreate {
			switch x := tv.(type) {
			case []any:
				for _, e := range x {
					items = append(items, fmt.Sprint(e))
				}
			case map[string]any, model.Template:
				items = model.TemplateEntries(x)
			default:
				items = append(items, fmt.Sprint(x))
			}
		}
		fromTemplate := len(items)
		fromFile := false
		typed, err := a.givenItems(name, o, raw)
		if err != nil {
			return nil, err
		}
		if !o.List && !o.Map && len(typed) > 0 {
			items, fromTemplate = nil, 0 // a single value given replaces the template's
		}
		items = append(items, typed...)
		if o.FromExport != "" && exports != nil && mode == forCreate {
			if len(raw) > 0 {
				return nil, fmt.Errorf("--%s: %s is made from a set, whose export gives it (%s): give it not", name, un.Name(), o.FromExport)
			}
			v, err := exportValue(un.Ref.String(), exports, o.FromExport)
			if err != nil {
				return nil, fmt.Errorf("--%s: %v", name, err)
			}
			f := a.operatorFile(o, slug)
			b, err := os.ReadFile(f)
			switch {
			case err == nil && strings.TrimRight(string(b), "\r\n") != v:
				return nil, fmt.Errorf("--%s: %s holds another value than the set's export gives: move it away (the export's is written there)", name, f)
			case err == nil:
				fromFile = true
			case !errors.Is(err, os.ErrNotExist):
				return nil, err
			}
			items = []string{v}
		} else if len(raw) == 0 && len(items) == 0 {
			switch {
			case o.Secret && o.OperatorFile != "" && mode == forCreate:
				// A create taken up again: what it kept.
				b, err := os.ReadFile(a.operatorFile(o, slug))
				if err == nil && !resume {
					// Not this deployment's: a removed one's of the same slug, or another's.
					return nil, fmt.Errorf("--%s: %s is there already, and %s is a new deployment: give --%s, or move the file away", name, a.operatorFile(o, slug), slug, name)
				}
				if err == nil && strings.TrimSpace(string(b)) != "" {
					items, fromFile = []string{strings.TrimRight(string(b), "\r\n")}, true
					break
				}
				if !errors.Is(err, os.ErrNotExist) && err != nil {
					return nil, err
				}
				fallthrough
			case (o.Ask || o.Generate != nil) && mode == forCreate:
				if o.Generate != nil {
					v, err := o.Generate.New()
					if err != nil {
						return nil, fmt.Errorf("--%s: %v", name, err)
					}
					items = []string{v}
					ui.Say("%s: --%s generated, kept in %s", un.Name(), name, a.operatorFile(o, slug))
					break
				}
				if !o.Ask {
					continue
				}
				if a.Ask == nil {
					return nil, fmt.Errorf("--%s is needed (no terminal to ask it on)", name)
				}
				v, err := a.Ask(name, o.Secret)
				if err != nil {
					return nil, err
				}
				items = splitItems(o, v)
			default:
				continue
			}
		}
		if !o.Map {
			for _, it := range items {
				if err := o.Check(it); err != nil {
					if o.Secret {
						return nil, fmt.Errorf("--%s: %v", name, err)
					}
					return nil, fmt.Errorf("--%s %s: %v", name, it, err)
				}
			}
		}
		var v any
		switch {
		case o.Map:
			m, err := o.MapValue(items[:fromTemplate], items[fromTemplate:])
			if err != nil {
				return nil, fmt.Errorf("--%s: %v", name, err)
			}
			v = m
		case o.List:
			l := make([]any, len(items))
			for i, it := range items {
				l[i] = it
			}
			v = l
		default:
			if len(items) > 1 {
				return nil, fmt.Errorf("--%s: one value", name)
			}
			v = items[0]
		}
		r.values[name] = v
		if isLater {
			r.later[laterVar] = true
		}
		if !o.Secret {
			r.settings[o.Var] = v
			continue
		}
		r.secret[o.Var] = unit.Value{V: v, Secret: true}
		if o.OperatorFile != "" && !isLater {
			r.kept = append(r.kept, o.Var)
		}
		if o.OperatorFile != "" && !fromFile {
			s, _ := v.(string)
			r.files[a.operatorFile(o, slug)] = s + "\n"
		}
	}
	return r, nil
}

// givenItems is an option's values as typed (optionValue's), a list's or a map's split at commas.
func (a *App) givenItems(name string, o model.Option, raw []string) ([]string, error) {
	var items []string
	for _, g := range raw {
		v, err := a.optionValue(name, o, g)
		if err != nil {
			return nil, err
		}
		items = append(items, splitItems(o, v)...)
	}
	return items, nil
}

// splitItems is one value typed or asked: a list's or a map's items at its commas, else itself.
func splitItems(o model.Option, v string) []string {
	if o.List || o.Map {
		return env.List(v)
	}
	return []string{v}
}

// exportValue is key in the secrets exports of a unit's boxes in a set, its trailing line breaks
// left out: the one value the boxes holding it hold.
func exportValue(ref string, boxes map[string]*setBox, key string) (string, error) {
	var val, from string
	for _, name := range sortedNames(boxes) {
		v, ok := backup.ExportSecret([]byte(boxes[name].export), key)
		// As an operator file is read back: a block scalar's last line break is not the secret's.
		if v = strings.TrimRight(v, "\r\n"); !ok || v == "" {
			continue
		}
		if from != "" && v != val {
			return "", fmt.Errorf("the exports of %s's boxes %s and %s hold %s, each another value", ref, from, name, key)
		}
		val, from = v, name
	}
	if from == "" {
		return "", fmt.Errorf("no secrets export of %s's boxes in the set (%s) holds %s", ref, strings.Join(sortedNames(boxes), ", "), key)
	}
	return val, nil
}

// exportFiles is the operator files a restore of a unit writes (path → content): each secret
// option it takes with from_export, from the set's exports of its boxes; and their variables.
func (a *App) exportFiles(o *Opened, boxes map[string]*setBox) (map[string]string, []string, error) {
	out := map[string]string{}
	var vars []string
	for _, name := range sortedNames(o.Descriptor.CreateOptions) {
		opt := o.Descriptor.CreateOptions[name]
		if opt.FromExport == "" || !takes(o, name, opt) {
			continue
		}
		v, err := exportValue(o.Ref.String(), boxes, opt.FromExport)
		if err != nil {
			return nil, nil, fmt.Errorf("%s: --%s: %v", o.Name(), name, err)
		}
		out[a.operatorFile(opt, o.Deployment.Slug)] = v + "\n"
		vars = append(vars, opt.Var)
	}
	return out, vars, nil
}

// takes is whether a unit takes option name: the option is for its root (or any), and its root on
// this cloud declares the option's variable or one of its product's handoffs answers with it.
func takes(un *Opened, name string, o model.Option) bool {
	if o.Unit != "" && o.Unit != un.Stack.Units[un.Ref.Unit].Root {
		return false
	}
	if un.Declares(o.Var) {
		return true
	}
	for _, h := range un.Descriptor.Handoffs {
		for _, a := range h.Answers {
			if a.Option == name {
				return true
			}
		}
	}
	return false
}

// optionValue is one value as typed: @FILE read (from here, then the operator's directory), -
// asked on the terminal, where the option takes them; else the text itself.
func (a *App) optionValue(name string, o model.Option, g string) (string, error) {
	switch {
	case o.FileOK && g == "-":
		if a.Ask == nil {
			return "", fmt.Errorf("--%s -: no terminal to ask it on", name)
		}
		return a.Ask(name, o.Secret)
	case o.FileOK && strings.HasPrefix(g, "@"):
		f := a.argPath(g[1:])
		b, err := os.ReadFile(f)
		if err != nil {
			return "", fmt.Errorf("--%s @FILE: %v", name, err)
		}
		v := strings.TrimRight(string(b), "\r\n")
		if v == "" {
			return "", fmt.Errorf("--%s @FILE: %s is empty", name, f)
		}
		return v, nil
	}
	return g, nil
}

// argPath is a file a command line names: ~/ is the user's home; a relative path is from here, else
// from the operator's directory when it is there (and as typed when it is in neither).
func (a *App) argPath(f string) string {
	if h, err := os.UserHomeDir(); err == nil && strings.HasPrefix(f, "~/") {
		f = filepath.Join(h, f[2:])
	}
	if !filepath.IsAbs(f) {
		if _, err := os.Stat(f); err != nil {
			if _, err := os.Stat(filepath.Join(a.Home, f)); err == nil {
				f = filepath.Join(a.Home, f)
			}
		}
	}
	return f
}

// unknownOptions refuses options given that no unit took.
func unknownOptions(given Given, used map[string]bool) error {
	var bad []string
	for n := range given {
		if !used[n] {
			bad = append(bad, "--"+n)
		}
	}
	if len(bad) > 0 {
		sort.Strings(bad)
		return fmt.Errorf("%s: no unit concerned takes it (stowage-deploy templates lists the products' options)", strings.Join(bad, ", "))
	}
	return nil
}
