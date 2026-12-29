package app

import (
	"context"
	"errors"
	"fmt"
	"maps"
	"net/netip"
	"path/filepath"
	"regexp"
	"slices"
	"strings"

	"github.com/norvexlabs/stowage-deploy/internal/env"
	"github.com/norvexlabs/stowage-deploy/internal/model"
	"github.com/norvexlabs/stowage-deploy/internal/provider"
	"github.com/norvexlabs/stowage-deploy/internal/ui"
)

// Each unit runs on its own cloud: the one it is recorded on. A run configures the clouds of the
// units it applies (run.on), before it changes anything, and reads every other unit on its state
// alone, so a command asks for no key of a cloud it changes nothing on.

// cloud is the cloud name, configured from .env on its first use and kept.
func (a *App) cloud(name string) (provider.Provider, error) {
	a.cloudsMu.Lock()
	defer a.cloudsMu.Unlock()
	if p := a.clouds[name]; p != nil {
		return p, nil
	}
	p, err := provider.Open(name, a.Env)
	if err != nil {
		return nil, err
	}
	if a.clouds == nil {
		a.clouds = map[string]provider.Provider{}
	}
	a.clouds[name] = p
	return p, nil
}

// cloudSecrets is the secrets of every cloud configured so far (KEY=VALUE), kept out of every unit's
// logs.
func (a *App) cloudSecrets() []string {
	a.cloudsMu.Lock()
	defer a.cloudsMu.Unlock()
	var out []string
	for _, name := range slices.Sorted(maps.Keys(a.clouds)) {
		out = append(out, a.clouds[name].TFEnv()...)
	}
	return out
}

// on has the run apply refs, each on the cloud it is recorded on (onClouds).
func (r *run) on(refs ...model.Ref) error {
	by := map[string][]string{}
	for _, ref := range refs {
		inst, err := r.dep.Get(ref)
		if err != nil {
			return err
		}
		by[inst.Cloud] = append(by[inst.Cloud], r.dep.Slug+"/"+ref.String())
	}
	return r.onClouds(by)
}

// onClouds has the run apply units on clouds (by: each cloud's units, named), configuring each cloud:
// every key missing for every one is refused at once, naming its units.
func (r *run) onClouds(by map[string][]string) error {
	var errs []error
	for _, c := range sortedNames(by) {
		if _, err := r.a.cloud(c); err != nil {
			slices.Sort(by[c])
			errs = append(errs, fmt.Errorf("%s: %w", strings.Join(by[c], ", "), err))
			continue
		}
		r.clouds[c] = true
	}
	return errors.Join(errs...)
}

// converges is the units converge applies: each one not applied, each one a create from a set has
// not done restoring, and each applied one a handoff still gives a kit to (an install applies it
// again, a take refreshes it). A box not made may be made by the run when its unit is one of them, and
// only then.
func (r *run) converges() ([]model.Ref, error) {
	in := map[model.Ref]bool{}
	refs := r.dep.Refs()
	for _, ref := range refs {
		inst, _ := r.dep.Get(ref)
		restoring := r.fromSet != nil && r.fromSet.Units[ref.String()] != nil && !containsStr(r.dep.Restore.Done, ref.String())
		if !inst.Applied || restoring {
			in[ref] = true
		}
	}
	for grew := true; grew; {
		grew = false
		for _, from := range refs {
			o, err := r.open(from)
			if err != nil {
				return nil, err
			}
			boxes, _, err := r.boxes(from)
			if err != nil {
				return nil, err
			}
			for _, name := range sortedNames(o.Descriptor.Handoffs) {
				h := o.Descriptor.Handoffs[name]
				if r.dep.IsTaken(from, name) || !in[from] && !boxes[h.From].Made {
					continue
				}
				to, err := r.targetOf(o, h)
				if errors.Is(err, errNoTarget) {
					continue
				}
				if err != nil {
					return nil, fmt.Errorf("%s: handoff %s: %w", o.Name(), name, err)
				}
				if in[to] {
					continue
				}
				tb, _, err := r.boxes(to)
				if err != nil {
					return nil, err
				}
				if made := tb[h.To].Made; h.Mode == "install" && !made || h.Mode == "take" && made {
					in[to], grew = true, true
				}
			}
		}
	}
	var out []model.Ref
	for _, ref := range refs {
		if in[ref] {
			out = append(out, ref)
		}
	}
	return out, nil
}

// ── Places ──────────────────────────────────────────────────────────────────────────────────────

// place is a cloud and a location on it.
type place struct{ cloud, location string }

// newPlaces is where the run makes each of refs the record does not hold: on the stack's cloud, else
// PROVIDER's; in the stack's location, else (on PROVIDER's cloud) the one given (--location), else
// the one the deployment's units on that cloud are in, else the cloud's default. Before any is
// placed, every cloud the run applies on (theirs, and those of the units recorded and not applied)
// is configured.
func (r *run) newPlaces(refs []model.Ref, given string) (map[model.Ref]place, error) {
	a, slug := r.a, r.dep.Slug
	file := "stacks/" + r.stack.Stack + ".yaml"
	out := map[model.Ref]place{}
	by := map[string][]string{}
	for _, ref := range r.dep.Refs() {
		if inst, _ := r.dep.Get(ref); !inst.Applied && !slices.Contains(refs, ref) {
			by[inst.Cloud] = append(by[inst.Cloud], slug+"/"+ref.String())
		}
	}
	taken := false      // --location, by a unit made now or, the same run again, one it made
	var elsewhere error // one it made elsewhere, refused when no unit made now takes it
	for _, ref := range refs {
		su := r.stack.Units[ref.Unit]
		inst, _ := r.dep.Get(ref)
		if inst != nil && inst.Applied {
			if given == "" || su.Location != "" || inst.Cloud != a.Provider {
				continue
			}
			if inst.Location != given {
				elsewhere = fmt.Errorf("--location %s: %s/%s was made in %s: a unit stays where it is made; leave --location out (to make it again there: %s)", given, slug, ref, inst.Location, remakeDoc)
				continue
			}
			taken = true
			continue
		}
		p := place{su.Cloud, su.Location}
		if inst != nil { // begun, never made whole (follow)
			p = place{inst.Cloud, inst.Location}
			if given != "" && su.Location == "" && p.cloud == a.Provider && given != inst.Location {
				empty, err := r.begunEmpty(ref, inst)
				if err != nil {
					return nil, err
				}
				if !empty {
					return nil, fmt.Errorf("--location %s: a run that stopped made part of %s/%s in %s: give that one (to make it again there: %s)", given, slug, ref, inst.Location, remakeDoc)
				}
				p.location = given
			}
			taken = taken || p.location == given
		}
		if p.cloud == "" {
			p.cloud = a.Provider
		}
		if p.location == "" && p.cloud == a.Provider && given != "" {
			p.location, taken = given, true
		}
		out[ref] = p
		by[p.cloud] = append(by[p.cloud], slug+"/"+ref.String())
	}
	if !taken && elsewhere != nil {
		return nil, elsewhere
	}
	if given != "" && !taken {
		return nil, fmt.Errorf("--location %s: no unit made by this run takes it: it is for a new unit on PROVIDER's cloud, %s, that %s gives no location; leave it out (the stack's units.<unit>.location places one elsewhere)", given, a.Provider, file)
	}
	if err := r.onClouds(by); err != nil {
		return nil, err
	}
	var errs []error
	for _, ref := range r.dep.Refs() { // begun by another command, made by this one (follow)
		if inst, _ := r.dep.Get(ref); !inst.Applied && !slices.Contains(refs, ref) {
			c, err := a.cloud(inst.Cloud)
			if err == nil {
				err = c.CheckLocation(inst.Location)
			}
			if err != nil {
				errs = append(errs, fmt.Errorf("%s/%s, on %s: %w", slug, ref, inst.Cloud, err))
			}
		}
	}
	for _, ref := range refs {
		p, ok := out[ref]
		if !ok {
			continue
		}
		c, err := a.cloud(p.cloud)
		if err != nil {
			return nil, err
		}
		if p.location == "" {
			switch at := r.dep.LocationsOn(p.cloud); len(at) {
			case 0:
				p.location = c.DefaultLocation()
			case 1:
				p.location = at[0]
			default:
				say := fmt.Sprintf("units.%s.location in %s", ref.Unit, file)
				if p.cloud == a.Provider {
					say = "--location, or " + say
				}
				errs = append(errs, fmt.Errorf("%s/%s: the deployment has units in several locations of %s (%s): say which one with %s", slug, ref, p.cloud, strings.Join(at, ", "), say))
				continue
			}
			out[ref] = p
		}
		if err := c.CheckLocation(p.location); err != nil {
			errs = append(errs, fmt.Errorf("%s/%s, on %s: %w", slug, ref, p.cloud, err))
		}
	}
	return out, errors.Join(errs...)
}

// follow gives every unit begun and never made whole, which the run makes or checks, the location the
// stack says now, while nothing of them is made (begunEmpty); the rest is placeKept's to refuse. Their
// cloud stays: what a cut run left on it, in no state, is cleaned by a remove there.
func (r *run) follow() error {
	for _, ref := range r.dep.Refs() {
		inst, _ := r.dep.Get(ref)
		su, ok := r.stack.Units[ref.Unit]
		if inst == nil || !ok || su.Location == "" || su.Location == inst.Location || su.Cloud != "" && su.Cloud != inst.Cloud {
			continue
		}
		empty, err := r.begunEmpty(ref, inst)
		if err != nil {
			return err
		}
		if empty {
			inst.Location = su.Location
		}
	}
	return nil
}

// dataSource matches the address of a data source, in any module: it is read, never made.
var dataSource = regexp.MustCompile(`^(module\.[^.\[]+(\[("[^"]*"|[0-9]+)\])?\.)*data\.`)

// nothingMade is whether a state's addresses are data sources alone, or none.
func nothingMade(addrs []string) bool {
	return !slices.ContainsFunc(addrs, func(addr string) bool { return !dataSource.MatchString(addr) })
}

// begunEmpty is whether ref was begun, never made whole, and its state holds nothing made.
func (r *run) begunEmpty(ref model.Ref, inst *model.Instance) (bool, error) {
	if inst.Applied || inst.Carried {
		return false, nil
	}
	o, err := r.open(ref)
	if err != nil {
		return false, err
	}
	addrs, err := o.StateList()
	if err != nil {
		return false, fmt.Errorf("%s: its state: %w", o.Name(), err)
	}
	return nothingMade(addrs), nil
}

// remakeDoc is where a refusal sends for making a unit again: its commands destroy boxes and their data,
// and whether every one would run to its end is more than a refusal checks, so none prints them.
const remakeDoc = "docs/stack.md, To make a unit again"

// placeKept refuses an instance the stack places elsewhere than it is recorded, naming both. A stack
// that names no cloud, or no location, says nothing of it, whatever PROVIDER is.
func (a *App) placeKept(dep *model.Deployment, stack *model.Stack, ref model.Ref, inst *model.Instance) error {
	su := stack.Units[ref.Unit]
	var says, back []string
	for _, k := range [][3]string{{"cloud", su.Cloud, inst.Cloud}, {"location", su.Location, inst.Location}} {
		if k[1] != "" && k[1] != k[2] {
			says = append(says, k[0]+" "+k[1])
			back = append(back, k[0]+" back to "+k[2])
		}
	}
	if len(says) == 0 {
		return nil
	}
	if !inst.Applied && !inst.Carried && (su.Cloud == "" || su.Cloud == inst.Cloud) {
		return fmt.Errorf("%s/%s: units.%s in stacks/%s.yaml says %s, and a run that stopped began the unit on %s in %s: the same create or add moves it only while nothing of it is made; set its location back to %s and run that again (to make it again there: %s)",
			dep.Slug, ref, ref.Unit, stack.Stack, says[0], inst.Cloud, inst.Location, inst.Location, remakeDoc)
	}
	return fmt.Errorf("%s/%s: units.%s in stacks/%s.yaml says %s, and the unit is on %s in %s: a unit stays where it is made; set its %s or take the key out of the stack (to make it again there: %s)",
		dep.Slug, ref, ref.Unit, stack.Stack, strings.Join(says, ", "), inst.Cloud, inst.Location, strings.Join(back, " and its "), remakeDoc)
}

// kept is what the stack may not change of a unit made: its place, and its stack_ipv6.
func (a *App) kept(dep *model.Deployment, stack *model.Stack, ref model.Ref, inst *model.Instance) error {
	if err := a.placeKept(dep, stack, ref, inst); err != nil {
		return err
	}
	return a.stackIPv6Kept(dep, stack, ref, inst)
}

// kept is kept for every instance of the run's deployment, before the run plans or changes
// anything: a run applying one unit and refusing the next would leave it half done.
func (r *run) kept() error {
	for _, ref := range r.dep.Refs() {
		if _, ok := r.stack.Units[ref.Unit]; !ok {
			continue // the stack's own check names a unit it lacks
		}
		inst, err := r.dep.Get(ref)
		if err != nil {
			return err
		}
		if err := r.a.kept(r.dep, r.stack, ref, inst); err != nil {
			return err
		}
	}
	return nil
}

// cloudsOf is the clouds product (any: "") may run on here: PROVIDER's (none in a directory init
// makes), those the operator's stacks name for it, and those its recorded units are on. What could
// not be read is in the error, the clouds of the rest returned all the same.
func (a *App) cloudsOf(ctx context.Context, product string) ([]string, error) {
	if a.Provider == "" {
		return nil, nil
	}
	in := map[string]bool{a.Provider: true}
	var errs []error
	named, err := a.cloudsNamed(product)
	if err != nil {
		errs = append(errs, err)
	}
	for c := range named {
		in[c] = true
	}
	used, err := a.cloudsUsed(ctx, product)
	if err != nil {
		errs = append(errs, err)
	}
	for c := range used {
		in[c] = true
	}
	return slices.Sorted(maps.Keys(in)), errors.Join(errs...)
}

// cloudsNamed is the operator's stacks (their files' names in stacks/) that give a unit of product
// (any: "") a cloud, by cloud; a stack that does not read is in the error.
func (a *App) cloudsNamed(product string) (map[string][]string, error) {
	files, err := filepath.Glob(filepath.Join(a.Home, "stacks", "*.yaml"))
	if err != nil {
		return nil, err
	}
	out := map[string][]string{}
	var errs []error
	for _, f := range files {
		s, err := model.ReadStack(f)
		if err != nil {
			errs = append(errs, err)
			continue
		}
		for _, su := range s.Units {
			if su.Cloud != "" && (product == "" || su.Product == product) {
				out[su.Cloud] = addOnce(out[su.Cloud], "stacks/"+filepath.Base(f))
			}
		}
	}
	return out, errors.Join(errs...)
}

// cloudsUsed is the deployments (slugs) with a unit of product (any: "") on each cloud, by cloud; a
// record that does not read is in the error.
func (a *App) cloudsUsed(ctx context.Context, product string) (map[string][]string, error) {
	slugs, err := a.Slugs(ctx)
	if err != nil {
		return nil, err
	}
	out := map[string][]string{}
	var errs []error
	for _, slug := range slugs {
		d, err := a.Record(ctx, slug)
		if err != nil {
			errs = append(errs, err)
			continue
		}
		for _, ref := range d.Refs() {
			inst, _ := d.Get(ref)
			if product == "" || d.Units[ref.Unit].Product == product {
				out[inst.Cloud] = addOnce(out[inst.Cloud], slug)
			}
		}
	}
	return out, errors.Join(errs...)
}

// ── SSH sources and this machine's address, per cloud ───────────────────────────────────────────

const (
	sourcesKey = "SSH_SOURCES"
	addressKey = "PUBLIC_ADDRESS"
)

// ofCloud is a key's name for one cloud: <KEY>_<CLOUD>, the cloud's name in upper case.
func ofCloud(key, cloud string) string {
	return key + "_" + strings.ToUpper(strings.ReplaceAll(cloud, "-", "_"))
}

// cloudKey is the .env key that gives key's value for a cloud: its own when set, else the plain one.
func (a *App) cloudKey(key, cloud string) string {
	if own := ofCloud(key, cloud); a.Env.Get(own) != "" {
		return own
	}
	return key
}

// sshSources is the CIDRs the boxes of a cloud admit SSH from (none: .env gives none).
func (a *App) sshSources(cloud string) []string {
	return env.List(a.Env.Get(a.cloudKey(sourcesKey, cloud)))
}

// recordSources records the SSH sources an apply gave o, a power change's to give back.
func (a *App) recordSources(o *Opened) {
	src := a.sshSources(o.Instance.Cloud)
	if len(src) == 0 {
		return
	}
	if o.Instance.Settings == nil {
		o.Instance.Settings = map[string]any{}
	}
	o.Instance.Settings["ssh_sources"] = toAny(src)
}

// validAccess refuses .env's SSH sources and public addresses no run could use, the plain keys' and
// each cloud's, and one for a cloud there is not.
func validAccess(v env.Values) error {
	for _, c := range []struct {
		key   string
		valid func(key, v string) error
	}{
		{sourcesKey, func(key, v string) error {
			if v == "" {
				return nil
			}
			return ValidSSHSources(key, env.List(v))
		}},
		{addressKey, validPublicAddress},
	} {
		known := []string{c.key}
		for _, name := range provider.Names() {
			known = append(known, ofCloud(c.key, name))
		}
		for _, k := range slices.Sorted(maps.Keys(v)) {
			if k != c.key && !strings.HasPrefix(k, c.key+"_") {
				continue
			}
			if !slices.Contains(known, k) {
				return fmt.Errorf(".env: %s names no cloud there is: %s", k, strings.Join(known[1:], ", "))
			}
			if err := c.valid(k, v.Get(k)); err != nil {
				return err
			}
		}
	}
	return nil
}

// preflight is one command's check that the boxes it applies will still admit this machine: each
// pair of keys (cloudKey) checked once, this machine's address looked up once.
type preflight struct {
	a    *App
	here *string
	done map[[2]string]bool
	told map[string]bool // clouds warned of, by name
}

func (a *App) newPreflight() *preflight {
	return &preflight{a: a, done: map[[2]string]bool{}, told: map[string]bool{}}
}

// check refuses an apply on a cloud from an address the cloud's SSH sources do not admit: this
// machine's, as the cloud's PUBLIC_ADDRESS gives it. Unset, it is refused (an apply could shut this
// machine out unseen); none checks nothing; a lookup that finds nothing is warned of.
func (p *preflight) check(ctx context.Context, cloud string) error {
	keys := [2]string{p.a.cloudKey(sourcesKey, cloud), p.a.cloudKey(addressKey, cloud)}
	src := p.a.sshSources(cloud)
	if cloud != p.a.Provider && keys[0] == sourcesKey && len(src) > 0 && !p.told[cloud] {
		p.told[cloud] = true
		warnf("the boxes on %s admit %s (%s): %s gives them their own, and %s this machine's address as they see it", cloud, sourcesKey, strings.Join(src, ", "), ofCloud(sourcesKey, cloud), ofCloud(addressKey, cloud))
	}
	if p.done[keys] {
		return nil
	}
	if err := ValidSSHSources(keys[0], src); err != nil {
		return err
	}
	here, why, err := p.address(ctx, keys[1])
	if err != nil {
		return err
	}
	if here == "" {
		ui.Warn("%s: %s not checked against this machine's address", why, keys[0])
	} else if !Admitted(here, src) {
		return p.notAdmitted(cloud, keys, here, src)
	}
	p.done[keys] = true
	return nil
}

// notAdmitted is the refusal of an apply on cloud from here, this machine's address by keys' second,
// which src, the sources of its first, do not admit: every apply keeps them on the boxes and the cloud's
// firewall, so it would shut this machine out. The fix is the address when that is what is wrong (a
// lookup beside private sources alone; one written for another cloud's boxes beside the cloud's own
// sources), else the sources. A cloud with one key of its own is told to set its own of the other, never
// the plain one, which other clouds' boxes are given.
func (p *preflight) notAdmitted(cloud string, keys [2]string, here string, src []string) error {
	fix, boxes := keys, "the boxes"
	if keys != [2]string{sourcesKey, addressKey} {
		fix, boxes = [2]string{ofCloud(sourcesKey, cloud), ofCloud(addressKey, cloud)}, "the boxes on "+cloud
	}
	lookup := p.a.Env.Get(keys[1]) == "lookup"
	by := keys[1]
	if lookup {
		by += "=lookup"
	}
	host := here
	if a, err := netip.ParseAddr(here); err == nil {
		host = netip.PrefixFrom(a, a.BitLen()).String()
	}
	if lookup && provider.OnPremise(cloud) && privateAlone(src) {
		// Its own key: another cloud given the plain one sees this machine at its public address.
		fix[1], boxes = ofCloud(addressKey, cloud), "the boxes on "+cloud
	}
	add := host + " to " + fix[0] + " in .env (beside the address the boxes admit now: stowage-deploy reconfigure <slug> from a machine they admit gives it them)"
	if fix[0] != keys[0] {
		add = host + " to " + fix[0] + " in .env, with those of " + keys[0] + " " + boxes + " are to admit: it takes its place there"
	}
	set := "Set " + fix[1] + " in .env to this machine's address as " + boxes + " see it"
	switch {
	case lookup && provider.OnPremise(cloud) && privateAlone(src):
		add = set + ": " + keys[0] + " admits private addresses alone, and a lookup gives the site's public one. If they do see it at " + here + ", add " + add
	case !lookup && fix[1] != keys[1]:
		add = set
		if !provider.OnPremise(cloud) {
			add += ", or to lookup"
		}
	default:
		add = "Add " + add
	}
	return fmt.Errorf("this machine is at %s (%s), which %s (%s) does not admit: an apply from here would shut this machine out of the boxes. %s", here, by, keys[0], strings.Join(src, ", "), add)
}

// address is this machine's address as .env's key gives it: the address written, or with lookup the
// one asked of the Internet; "" and why when it is not checked (none, or a lookup that found
// nothing). Unset is refused, naming the three.
func (p *preflight) address(ctx context.Context, key string) (string, string, error) {
	switch v := p.a.Env.Get(key); v {
	case "":
		return "", "", fmt.Errorf("PUBLIC_ADDRESS is not set in .env: an apply gives SSH_SOURCES to the boxes and could shut this machine out of them. Set it to this machine's address as the boxes see it (203.0.113.4), to lookup (its public address, asked of https://1.1.1.1/cdn-cgi/trace at each apply: not what boxes on its own network see), or to none (not checked)")
	case "none":
		return "", key + "=none", nil
	case "lookup":
		if p.here == nil {
			h := ""
			if p.a.Here != nil {
				h = p.a.Here(ctx)
			}
			p.here = &h
		}
		if *p.here == "" {
			return "", "this machine's address could not be looked up (" + key + "=lookup)", nil
		}
		return *p.here, "", nil
	default:
		return v, "", nil
	}
}

// preflight checks every cloud the run applies on.
func (r *run) preflight() error {
	for _, c := range slices.Sorted(maps.Keys(r.clouds)) {
		if err := r.pre.check(r.ctx, c); err != nil {
			return err
		}
	}
	return nil
}
