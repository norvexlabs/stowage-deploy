package app

import (
	"context"
	"fmt"
	"sort"
	"strings"

	"github.com/norvexlabs/stowage-deploy/internal/model"
	"github.com/norvexlabs/stowage-deploy/internal/roots"
)

// Row is a deployment as list shows it.
type Row struct {
	Slug, Stack string
	// Location is where its units are, each location once, with its cloud when they are on several
	// ("" with no unit).
	Location string
	// Units is each state's <unit>[.<name>] product@version, by ref.
	Units []string
	// Power is "on", "off", or "mixed".
	Power string
	// OffPin is whether a unit runs another release than its product's pin (upgrade moves it).
	OffPin bool
	// Carried is whether a unit was carried from another tool (adopt takes it up).
	Carried bool
	// Dev is whether a unit was made from a local package directory (--root-dir).
	Dev bool
}

// List is every deployment, its record read.
func (a *App) List(ctx context.Context) ([]Row, error) {
	slugs, err := a.Slugs(ctx)
	if err != nil {
		return nil, err
	}
	pinned := map[string]*model.Pin{}
	var rows []Row
	for _, slug := range slugs {
		d, err := a.Record(ctx, slug)
		if err != nil {
			return nil, err
		}
		at := d.Locations()
		if len(d.Clouds()) > 1 {
			at = d.Places()
		}
		r := Row{Slug: slug, Stack: d.Stack, Location: strings.Join(at, ", "), Dev: d.IsDev()}
		powers := map[string]bool{}
		for _, ref := range d.Refs() {
			inst, _ := d.Get(ref)
			product := d.Units[ref.Unit].Product
			if inst.Carried {
				r.Units = append(r.Units, fmt.Sprintf("%s %s (carried)", ref, product))
				r.Carried = true
			} else {
				r.Units = append(r.Units, fmt.Sprintf("%s %s@%s", ref, product, inst.Pin.Version))
			}
			p, _ := inst.Settings["power"].(string)
			if p == "" {
				p = "on"
			}
			powers[p] = true
			if _, ok := pinned[product]; !ok {
				pinned[product], _ = model.ReadPin(a.Home, product) // none: nothing to move to
			}
			if p := pinned[product]; p != nil && inst.Pin != nil && inst.Dev == nil && !inst.Pin.Same(p) {
				r.OffPin = true
			}
		}
		switch {
		case len(powers) > 1:
			r.Power = "mixed"
		case powers["off"]:
			r.Power = "off"
		default:
			r.Power = "on"
		}
		rows = append(rows, r)
	}
	return rows, nil
}

// BoxRow is one box of a deployment as show shows it.
type BoxRow struct {
	// Cloud and Location are where the box's unit is.
	Ref, Cloud, Location, Product, Version, Power, Box, Address, Made string
	Names                                                             []string
}

// Show is a deployment's units and their boxes, read from each unit's state.
func (a *App) Show(ctx context.Context, slug string) (*model.Deployment, []BoxRow, error) {
	d, err := a.Deployment(ctx, slug)
	if err != nil {
		return nil, nil, err
	}
	s, err := a.Stack(d.Stack)
	if err != nil {
		return nil, nil, err
	}
	var rows []BoxRow
	for _, ref := range d.Refs() {
		inst, _ := d.Get(ref)
		power, _ := inst.Settings["power"].(string)
		if power == "" {
			power = "on"
		}
		base := BoxRow{Ref: ref.String(), Cloud: inst.Cloud, Location: inst.Location, Product: d.Units[ref.Unit].Product, Version: inst.Pin.Version, Power: power}
		o, err := a.openFor(ctx, d, s, ref, opening{stateOnly: true})
		if err != nil {
			return nil, nil, err
		}
		out, err := o.Outputs()
		if err != nil {
			return nil, nil, err
		}
		boxes, _ := out.Values["boxes"].(map[string]any)
		if len(boxes) == 0 {
			r := base
			r.Box, r.Made = "-", "nothing made"
			rows = append(rows, r)
			continue
		}
		var names []string
		for n := range boxes {
			names = append(names, n)
		}
		sort.Strings(names)
		for _, n := range names {
			b, _ := boxes[n].(map[string]any)
			r := base
			r.Box = n
			r.Address, _ = b["address"].(string)
			if made, _ := b["made"].(bool); made {
				r.Made = "made"
			} else {
				r.Made = "reserved"
			}
			if l, ok := b["names"].([]any); ok {
				for _, x := range l {
					if s, ok := x.(string); ok {
						r.Names = append(r.Names, s)
					}
				}
			}
			rows = append(rows, r)
		}
	}
	return d, rows, nil
}

// TemplateRow is one template of a pinned product's descriptor.
type TemplateRow struct {
	Product, Version, Name, Description, Options string
}

// Templates is the templates of every pinned product's descriptor, in its pin's package (fetched
// again when the cache lost it).
func (a *App) Templates(ctx context.Context) ([]TemplateRow, error) {
	products, err := model.Pins(a.Home)
	if err != nil {
		return nil, err
	}
	var rows []TemplateRow
	for _, product := range products {
		pin, err := model.ReadPin(a.Home, product)
		if err != nil {
			return nil, err
		}
		dir, err := roots.Ensure(ctx, a.Releases, a.Cache, pin)
		if err != nil {
			return nil, err
		}
		d, err := Descriptor(dir, product)
		if err != nil {
			return nil, err
		}
		var names []string
		for n := range d.Templates {
			names = append(names, n)
		}
		sort.Strings(names)
		for _, n := range names {
			t := d.Templates[n]
			var opts []string
			for k, v := range t.Options() {
				if l, ok := v.([]any); ok {
					var s []string
					for _, x := range l {
						s = append(s, fmt.Sprint(x))
					}
					v = strings.Join(s, ",")
				}
				if e := model.TemplateEntries(v); e != nil {
					v = strings.Join(e, ",")
				}
				opts = append(opts, fmt.Sprintf("--%s %v", k, v))
			}
			for _, e := range model.TemplateEntries(t["inputs"]) {
				opts = append(opts, "--input "+e)
			}
			sort.Strings(opts)
			rows = append(rows, TemplateRow{Product: product, Version: pin.Version, Name: n, Description: t.Description(), Options: strings.Join(opts, " ")})
		}
	}
	return rows, nil
}
