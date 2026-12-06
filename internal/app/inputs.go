package app

import (
	"fmt"
	"sort"
	"strings"

	"github.com/norvexlabs/stowage-deploy/internal/model"
)

// InputFlag is the flag giving a release's inputs: --input [<ref>:]KEY=VALUE, repeated.
const InputFlag = "input"

// inputArg is one --input: the unit it names ("" when bare), the key, the value ("" takes the key
// away).
type inputArg struct {
	ref, key, value string
}

// splitInputs is given without --input, and --input's values read: [<ref>:]KEY=VALUE each, cut
// at the first "=" (the value is never read); a key a letter or _, then letters, digits or _, not
// tls.
func splitInputs(given Given) (Given, []inputArg, error) {
	raw, ok := given[InputFlag]
	if !ok {
		return given, nil, nil
	}
	rest := Given{}
	for k, v := range given {
		if k != InputFlag {
			rest[k] = v
		}
	}
	var out []inputArg
	for _, g := range raw {
		k, v, ok := strings.Cut(g, "=")
		if !ok {
			return nil, nil, fmt.Errorf("--input %s: [<unit>:]KEY=VALUE (KEY= takes the input away)", g)
		}
		ref, key, named := strings.Cut(k, ":")
		if !named {
			ref, key = "", k
		} else if _, err := model.ParseRef(ref); err != nil {
			return nil, nil, fmt.Errorf("--input %s: %w", k, err)
		}
		if !model.ValidInputKey(key) {
			return nil, nil, fmt.Errorf("--input %s: %q is not an input's key (a letter or _, then letters, digits or _; not tls)", k, key)
		}
		out = append(out, inputArg{ref: ref, key: key, value: v})
	}
	return rest, out, nil
}

// giveInputs records the inputs of each unit concerned (opened, of this run) that takes them (its
// root declares `inputs`): the recorded ones, then a template's (tpl, by product: a create's),
// then the --input given, KEY= taking one away. A bare --input goes to the one unit concerned that
// takes inputs, and is refused when there are several; one naming a unit goes to it, refused when
// it is not concerned or takes none; a key given twice for one unit is refused. A unit made already
// (made: a create's, whose changes are reconfigure's) is left as it is: an input given it is
// refused unless it is the one recorded (a create taken up).
func giveInputs(slug string, units []*Opened, made map[string]bool, args []inputArg, tpl func(*Opened) model.Template) error {
	var takers []string
	byRef := map[string]*Opened{}
	for _, un := range units {
		if un.Declares("inputs") {
			takers = append(takers, un.Ref.String())
			byRef[un.Ref.String()] = un
		}
	}
	sort.Strings(takers)
	to := map[string][]inputArg{}
	for _, a := range args {
		switch {
		case a.ref != "":
			if byRef[a.ref] == nil {
				return fmt.Errorf("--input %s:%s: %s is no unit of this run whose root takes inputs (%s)", a.ref, a.key, a.ref, orNone(takers))
			}
			to[a.ref] = append(to[a.ref], a)
		case len(takers) == 1:
			to[takers[0]] = append(to[takers[0]], a)
		case len(takers) == 0:
			return fmt.Errorf("--input %s: no unit of this run takes inputs (its root declares no `inputs`)", a.key)
		default:
			return fmt.Errorf("--input %s: units %s take inputs: name one (--input %s:%s=…)", a.key, strings.Join(takers, ", "), takers[0], a.key)
		}
	}
	for _, ref := range takers {
		seen := map[string]bool{}
		for _, a := range to[ref] {
			if seen[a.key] {
				return fmt.Errorf("--input %s: given twice for %s", a.key, ref)
			}
			seen[a.key] = true
		}
		un := byRef[ref]
		if made[ref] {
			was, _ := un.Instance.Settings["inputs"].(map[string]any)
			for _, a := range to[ref] {
				if v, ok := was[a.key]; (a.value == "" && ok) || (a.value != "" && v != a.value) {
					return fmt.Errorf("--input %s:%s: %s/%s is made already with another value: a change is stowage-deploy reconfigure %s --input %s:%s=…", ref, a.key, slug, ref, slug, ref, a.key)
				}
			}
			continue
		}
		var given map[string]any
		if tpl != nil {
			if e := model.TemplateEntries(tpl(un)["inputs"]); e != nil {
				given = map[string]any{}
				for _, kv := range e {
					k, v, _ := strings.Cut(kv, "=")
					given[k] = v
				}
			}
		}
		if given == nil && len(to[ref]) == 0 {
			continue
		}
		m := map[string]any{}
		if was, ok := un.Instance.Settings["inputs"].(map[string]any); ok {
			for k, v := range was {
				m[k] = v
			}
		}
		for k, v := range given {
			m[k] = v
		}
		for _, a := range to[ref] {
			if a.value == "" {
				delete(m, a.key)
				continue
			}
			m[a.key] = a.value
		}
		un.Instance.Settings["inputs"] = m
	}
	return nil
}

func orNone(l []string) string {
	if len(l) == 0 {
		return "none"
	}
	return strings.Join(l, ", ")
}
