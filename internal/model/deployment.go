package model

import (
	"encoding/json"
	"fmt"
	"path/filepath"
	"slices"
	"sort"
	"strings"
)

// deploymentFormat is the format a deployment's record is written in: every instance holds its own
// cloud and location. Formats 2 and 3 (topFormats) hold one of each, at the record's top, for all of
// its instances.
const deploymentFormat = 4

var topFormats = []int{2, 3}

// Deployment is a deployment's record, <prefix>/<slug>/deployment.json: its stack, its units
// (a repeated unit's instances by name), each one's product, cloud, location, pin and settings.
// Nothing secret is ever in it.
type Deployment struct {
	// Format is Marshal's to set; a record read is of the format written, whatever it was stored in.
	Format int              `json:"format"`
	Slug   string           `json:"slug"`
	Stack  string           `json:"stack"`
	Units  map[string]*Unit `json:"units"`
	// Taken is the handoffs whose kit was taken, each <unit>[.<name>]:<handoff> of the issuing
	// box's unit: a resumed create issues the others again (contract rule 9). Never a kit or code.
	Taken []string `json:"taken,omitempty"`
	// Unproven is the handoffs taken whose kit check said not proven (exit 1), or that a run cut off
	// before its check: a run taken up checks them again.
	Unproven []string `json:"unproven,omitempty"`
	// Restore is a restore under way: the set it restores from, and the units restored already.
	Restore *Restore `json:"restore,omitempty"`
	// Removing is a remove under way: what it removes, and the handoffs it forgets once every unit
	// it removes is destroyed.
	Removing *Removing `json:"removing,omitempty"`
}

// Removing is a remove under way, written before its first lift: every other command that applies
// or backs the deployment up is refused until a remove takes it up.
type Removing struct {
	// Unit and Name are the unit and instance removed; Unit "" is the whole deployment.
	Unit string `json:"unit,omitempty"`
	Name string `json:"name,omitempty"`
	// Forget is the handoffs (<unit>[.<name>]:<handoff>) the removed units issued or whose target
	// box they held, found while their states were whole.
	Forget []string `json:"forget,omitempty"`
}

// Command is the remove that takes r up.
func (r *Removing) Command(slug string) string {
	return strings.TrimSpace(strings.Join([]string{"remove", slug, r.Unit, r.Name}, " "))
}

// ForgetKey forgets a handoff by its key (<unit>[.<name>]:<handoff>): taken, and unproven.
func (d *Deployment) ForgetKey(key string) {
	drop := func(l []string) []string {
		var out []string
		for _, x := range l {
			if x != key {
				out = append(out, x)
			}
		}
		return out
	}
	d.Taken, d.Unproven = drop(d.Taken), drop(d.Unproven)
}

// Restore is a restore under way: from its set, by restore or by a create from the set.
type Restore struct {
	Set string `json:"set"`
	// Create is a create from the set (create --from-set takes it up, never restore).
	Create bool `json:"create,omitempty"`
	// Partial is a restore begun with --partial (taken up as one).
	Partial bool `json:"partial,omitempty"`
	// NotItself is the unit whose box, restored from Set, was not the set's own: Set is never
	// restored again (a restore takes up another set holding that unit whole; a create is removed).
	NotItself string `json:"not_itself,omitempty"`
	// Restored is the units whose boxes have their backups back, their last apply still to run.
	Restored []string `json:"restored,omitempty"`
	Done     []string `json:"done,omitempty"`
}

// IsUnproven is whether a handoff of ref's is taken and not proven.
func (d *Deployment) IsUnproven(ref Ref, handoff string) bool {
	return contains(d.Unproven, ref.String()+":"+handoff)
}

// SetUnproven records a handoff of ref's proven (false) or not (true).
func (d *Deployment) SetUnproven(ref Ref, handoff string, unproven bool) {
	key := ref.String() + ":" + handoff
	var out []string
	for _, u := range d.Unproven {
		if u != key {
			out = append(out, u)
		}
	}
	if unproven {
		out = append(out, key)
		sort.Strings(out)
	}
	d.Unproven = out
}

// Forget drops the record of a handoff of ref's: taken, and proven or not.
func (d *Deployment) Forget(ref Ref, handoff string) { d.ForgetKey(ref.String() + ":" + handoff) }

func contains(l []string, s string) bool {
	for _, x := range l {
		if x == s {
			return true
		}
	}
	return false
}

// IsTaken is whether a handoff of ref's was taken.
func (d *Deployment) IsTaken(ref Ref, handoff string) bool {
	for _, t := range d.Taken {
		if t == ref.String()+":"+handoff {
			return true
		}
	}
	return false
}

// MarkTaken records a handoff of ref's taken.
func (d *Deployment) MarkTaken(ref Ref, handoff string) {
	if !d.IsTaken(ref, handoff) {
		d.Taken = append(d.Taken, ref.String()+":"+handoff)
		sort.Strings(d.Taken)
	}
}

// Unit is one unit of a deployment: its own instance, or (repeated) its instances by name.
type Unit struct {
	Product string `json:"product"`
	// Instance is the unit's own (a unit that is not repeated).
	*Instance
	// Instances is a repeated unit's, by name: never omitted, since a repeated unit with no
	// instance yet ({}) is not a unit of its own (null).
	Instances map[string]*Instance `json:"instances"`
}

// Instance is one state of a unit: the cloud and location it is made in, the pin it runs, its
// settings (the root variables it was given that are kept: never a secret), the later variables
// given it, whether it was applied whole, and the development override it was made with.
type Instance struct {
	// Cloud and Location are always written, a carried unit's too.
	Cloud    string         `json:"cloud"`
	Location string         `json:"location"`
	Pin      *Pin           `json:"pin"`
	Settings map[string]any `json:"settings,omitempty"`
	// Given is the stack's later variables given by reconfigure: a marker alone. A non-secret
	// value is in Settings; a secret one is in its option's operator file, never here.
	Given []string `json:"given,omitempty"`
	// Kept is the variables of the secret create options (not later) kept in operator files that
	// the unit was given: a marker alone, so a file lost is refused, never taken for one not given.
	Kept    []string `json:"kept,omitempty"`
	Applied bool     `json:"applied,omitempty"`
	Dev     *Dev     `json:"dev,omitempty"`
	// Carried marks a unit whose state another tool made, in a record written by hand: it has no
	// pin, and adopt alone runs it (to its product's pin, which it then records).
	Carried bool `json:"carried,omitempty"`
}

// Dev marks an instance run from a local package directory (--root-dir), not its pin's package:
// its upgrade, restore and adopt are refused.
type Dev struct {
	RootDir string `json:"root_dir"`
}

// ParseDeployment reads and checks a deployment's record, one of an earlier format given each
// instance's cloud and location (placed).
func ParseDeployment(name string, data []byte) (*Deployment, error) {
	format, err := CheckFormat(name, data, append(slices.Clone(topFormats), deploymentFormat)...)
	if err != nil {
		return nil, err
	}
	var d *Deployment
	if format == deploymentFormat {
		d = &Deployment{}
		err = decodeJSON(name, data, d)
	} else {
		d, err = placed(name, data)
	}
	if err != nil {
		return nil, err
	}
	if err := d.Validate(); err != nil {
		return nil, fmt.Errorf("%s: %w", name, err)
	}
	return d, nil
}

// placed reads a record of topFormats: its one cloud and location, required, are every instance's,
// none of which gives its own.
func placed(name string, data []byte) (*Deployment, error) {
	var top struct {
		Deployment
		Cloud    string `json:"cloud"`
		Location string `json:"location"`
	}
	if err := decodeJSON(name, data, &top); err != nil {
		return nil, err
	}
	d := &top.Deployment
	var errs []string
	if !productRe.MatchString(top.Cloud) {
		errs = append(errs, fmt.Sprintf("cloud: %q", top.Cloud))
	}
	if top.Location == "" {
		errs = append(errs, "location: none")
	}
	d.each(func(where string, i *Instance) {
		if i.Cloud != "" || i.Location != "" {
			errs = append(errs, fmt.Sprintf("%s: a cloud or a location of its own, in a record of format %d, which gives them once, at its top", where, d.Format))
		}
		i.Cloud, i.Location = top.Cloud, top.Location
	})
	if len(errs) > 0 {
		sort.Strings(errs)
		return nil, fmt.Errorf("%s: %s", name, strings.Join(errs, "; "))
	}
	d.Format = deploymentFormat
	return d, nil
}

// each gives f every instance there is, with where the record holds it (units.<unit>, or
// units.<unit>.instances.<name>); a record not validated yet may hold null ones, passed over.
func (d *Deployment) each(f func(where string, i *Instance)) {
	for name, u := range d.Units {
		if u == nil {
			continue
		}
		if u.Instance != nil {
			f("units."+name, u.Instance)
		}
		for n, i := range u.Instances {
			if i != nil {
				f("units."+name+".instances."+n, i)
			}
		}
	}
}

// Clouds is the clouds the deployment's instances are on, each once, sorted: none for a deployment
// with no instance.
func (d *Deployment) Clouds() []string {
	return d.distinct(func(i *Instance) string { return i.Cloud })
}

// Locations is the locations of the deployment's instances, as Clouds gives their clouds.
func (d *Deployment) Locations() []string {
	return d.distinct(func(i *Instance) string { return i.Location })
}

// Places is where the deployment's instances are, each "<cloud> <location>", as Clouds gives their
// clouds.
func (d *Deployment) Places() []string {
	return d.distinct(func(i *Instance) string { return i.Cloud + " " + i.Location })
}

// LocationsOn is the locations of the deployment's instances on a cloud, each once, sorted.
func (d *Deployment) LocationsOn(cloud string) []string {
	var out []string
	d.each(func(_ string, i *Instance) {
		if i.Cloud == cloud {
			out = append(out, i.Location)
		}
	})
	slices.Sort(out)
	return slices.Compact(out)
}

func (d *Deployment) distinct(of func(*Instance) string) []string {
	var out []string
	d.each(func(_ string, i *Instance) { out = append(out, of(i)) })
	slices.Sort(out)
	return slices.Compact(out)
}

// Marshal is the record as stored.
func (d *Deployment) Marshal() ([]byte, error) {
	d.Format = deploymentFormat
	if err := d.Validate(); err != nil {
		return nil, err
	}
	return json.MarshalIndent(d, "", "  ")
}

// Validate checks a record's fields.
func (d *Deployment) Validate() error {
	var errs []string
	bad := func(f string, a ...any) { errs = append(errs, fmt.Sprintf(f, a...)) }
	if d.Format != deploymentFormat {
		bad("format: %d, this stowage-deploy writes format %d", d.Format, deploymentFormat)
	}
	if err := ValidSlug(d.Slug); err != nil {
		bad("%v", err)
	}
	if !productRe.MatchString(d.Stack) {
		bad("stack: %q", d.Stack)
	}
	for name, u := range d.Units {
		if err := ValidName("unit", name); err != nil {
			bad("units: %v", err)
		}
		if u == nil || !productRe.MatchString(u.Product) {
			bad("units.%s: no product", name)
			continue
		}
		if (u.Instance == nil) == (u.Instances == nil) {
			bad("units.%s: its own pin, or instances (a repeated unit), one of the two", name)
		}
		check := func(where string, i *Instance) {
			if i == nil {
				bad("%s: none", where)
				return
			}
			if !productRe.MatchString(i.Cloud) {
				bad("%s.cloud: %q", where, i.Cloud)
			}
			if i.Location == "" {
				bad("%s.location: none", where)
			}
			if i.Settings == nil {
				i.Settings = map[string]any{} // a record carried by hand may hold none
			}
			switch {
			case i.Carried && (i.Pin != nil || i.Dev != nil || i.Applied):
				bad("%s: carried from another tool: no pin, dev or applied (adopt records them)", where)
			case !i.Carried && i.Pin == nil:
				bad("%s: no pin", where)
			case i.Pin != nil:
				i.Pin.Product = u.Product
				if err := i.Pin.Validate(); err != nil {
					bad("%s.pin: %v", where, err)
				}
			}
			if i.Dev != nil && !filepath.IsAbs(i.Dev.RootDir) {
				bad("%s.dev.root_dir: %q is not an absolute path", where, i.Dev.RootDir)
			}
			for _, g := range i.Given {
				if !varRe.MatchString(g) {
					bad("%s.given: %q is not a variable name", where, g)
				}
			}
			for _, g := range i.Kept {
				if !varRe.MatchString(g) {
					bad("%s.kept: %q is not a variable name", where, g)
				}
			}
		}
		if u.Instance != nil {
			check("units."+name, u.Instance)
		}
		for n, i := range u.Instances {
			if err := ValidName("instance", n); err != nil {
				bad("units.%s.instances: %v", name, err)
			}
			check("units."+name+".instances."+n, i)
		}
	}
	if len(errs) > 0 {
		sort.Strings(errs)
		return fmt.Errorf("%s", strings.Join(errs, "; "))
	}
	return nil
}

// Ref is one state of a deployment: a unit, and the instance's name for a repeated one.
type Ref struct {
	Unit, Name string
}

// String is the ref as the store's keys and the logs spell it: <unit>[.<name>].
func (r Ref) String() string {
	if r.Name == "" {
		return r.Unit
	}
	return r.Unit + "." + r.Name
}

// ParseRef reads <unit>[.<name>], each a valid name.
func ParseRef(s string) (Ref, error) {
	u, n, dotted := strings.Cut(s, ".")
	if err := ValidName("unit", u); err != nil {
		return Ref{}, err
	}
	if dotted {
		if err := ValidName("instance", n); err != nil {
			return Ref{}, err
		}
	}
	return Ref{Unit: u, Name: n}, nil
}

// Refs is every state of the deployment, by unit then name.
func (d *Deployment) Refs() []Ref {
	var units []string
	for u := range d.Units {
		units = append(units, u)
	}
	sort.Strings(units)
	var out []Ref
	for _, u := range units {
		if d.Units[u].Instance != nil {
			out = append(out, Ref{Unit: u})
			continue
		}
		var names []string
		for n := range d.Units[u].Instances {
			names = append(names, n)
		}
		sort.Strings(names)
		for _, n := range names {
			out = append(out, Ref{Unit: u, Name: n})
		}
	}
	return out
}

// Get is the instance a ref names.
func (d *Deployment) Get(r Ref) (*Instance, error) {
	u, ok := d.Units[r.Unit]
	if !ok {
		return nil, fmt.Errorf("%s has no unit %s", d.Slug, r.Unit)
	}
	if r.Name == "" {
		if u.Instance == nil {
			return nil, fmt.Errorf("%s: unit %s is repeated: name one of its instances", d.Slug, r.Unit)
		}
		return u.Instance, nil
	}
	i, ok := u.Instances[r.Name]
	if !ok {
		return nil, fmt.Errorf("%s: unit %s has no instance %s", d.Slug, r.Unit, r.Name)
	}
	return i, nil
}

// IsDev is whether any instance of the deployment was made by a development override.
func (d *Deployment) IsDev() bool {
	for _, r := range d.Refs() {
		if i, _ := d.Get(r); i != nil && i.Dev != nil {
			return true
		}
	}
	return false
}

// Carried is the deployment's units carried from another tool, which adopt alone runs.
func (d *Deployment) Carried() []Ref {
	var out []Ref
	for _, r := range d.Refs() {
		if i, _ := d.Get(r); i != nil && i.Carried {
			out = append(out, r)
		}
	}
	return out
}
