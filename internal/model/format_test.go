package model

import (
	"encoding/json"
	"reflect"
	"strings"
	"testing"
)

const pinJSON = `"pin": {"from": "x/alpha-hub-installer", "version": "1", "revision": 1, "channel": "stable",
  "opentofu": "x/alpha-hub-opentofu@sha256:0123456789abcdef0123456789abcdef0123456789abcdef0123456789abcdef", "signed_by": "sha256:0123456789abcdef0123456789abcdef0123456789abcdef0123456789abcdef",
  "installers": {"hub": "x/alpha-hub-installer@sha256:0123456789abcdef0123456789abcdef0123456789abcdef0123456789abcdef"}}`

// placedDoc is a record of format 4: a unit on one cloud, a repeated one's instances on another, one
// of them carried.
const placedDoc = `{"format": 4, "slug": "acme", "stack": "pair", "units": {
  "hub": {"product": "alpha", "cloud": "onprem", "location": "ds 1", ` + pinJSON + `, "instances": null},
  "relay": {"product": "alpha", "instances": {
    "r1": {"cloud": "faraway", "location": "z1", ` + pinJSON + `},
    "r2": {"cloud": "faraway", "location": "z2", "pin": null, "carried": true}}}}}`

// A record is written in format 4 whoever signed its pins, each instance with its own cloud and
// location, and read back the same.
func TestARecordHoldsEachInstancesCloudAndLocation(t *testing.T) {
	t.Parallel()
	const san = "https://github.com/acme/notes/.github/workflows/release.yml@refs/tags/v{v}"
	d, err := ParseDeployment("d", []byte(placedDoc))
	if err != nil {
		t.Fatal(err)
	}
	for _, signer := range []string{d.Units["hub"].Pin.SignedBy, san} {
		d.Units["hub"].Pin.SignedBy, d.Format = signer, 0 // Marshal's to set
		b, err := d.Marshal()
		if err != nil {
			t.Fatal(err)
		}
		if !strings.Contains(string(b), `"format": 4,`) {
			t.Errorf("signed by %s: %s", signer, b)
		}
		if e, err := ParseDeployment("again", b); err != nil || !reflect.DeepEqual(d, e) {
			t.Errorf("read back: %v\n%s", err, b)
		}
	}
	for what, c := range map[string][2][]string{
		"clouds":    {d.Clouds(), {"faraway", "onprem"}},
		"locations": {d.Locations(), {"ds 1", "z1", "z2"}},
		"places":    {d.Places(), {"faraway z1", "faraway z2", "onprem ds 1"}},
		"none":      {(&Deployment{Units: map[string]*Unit{"relay": {Instances: map[string]*Instance{}}}}).Clouds(), nil},
	} {
		if !reflect.DeepEqual(c[0], c[1]) {
			t.Errorf("%s: %q, want %q", what, c[0], c[1])
		}
	}
}

// A record of format 2 or 3 gives its one cloud and location to every instance, a carried one
// included; what is written next is of format 4, with none at its top.
func TestAnEarlierRecordsCloudAndLocationAreEveryInstances(t *testing.T) {
	t.Parallel()
	for _, format := range []string{"2", "3"} {
		doc := strings.Replace(depDoc, `"format": 2`, `"format": `+format, 1)
		doc = strings.Replace(doc, `"instances": {`, `"instances": { "r0": {"carried": true},`, 1)
		d, err := ParseDeployment("d", []byte(doc))
		if err != nil {
			t.Fatal(err)
		}
		if len(d.Refs()) != 4 {
			t.Fatalf("%v", d.Refs())
		}
		for _, ref := range d.Refs() {
			if i, _ := d.Get(ref); i.Cloud != "testcloud" || i.Location != "z1" {
				t.Errorf("format %s: %s on %q in %q", format, ref, i.Cloud, i.Location)
			}
		}
		b, err := d.Marshal()
		if err != nil {
			t.Fatal(err)
		}
		var top map[string]any
		if err := json.Unmarshal(b, &top); err != nil {
			t.Fatal(err)
		}
		if top["format"] != 4.0 || top["cloud"] != nil || top["location"] != nil {
			t.Errorf("format %s written as %s", format, b)
		}
		if e, err := ParseDeployment("again", b); err != nil || !reflect.DeepEqual(d, e) {
			t.Errorf("read back: %v\n%s", err, b)
		}
	}
}

// Each format's cloud and location are where it holds them, and nowhere else.
func TestACloudOrLocationMissingOrMisplacedIsRefused(t *testing.T) {
	t.Parallel()
	const noUnit = `{"format": 3, "slug": "acme", "stack": "pair", "cloud": "testcloud", "location": "z1", "units": {}}`
	if _, err := ParseDeployment("d", []byte(noUnit)); err != nil {
		t.Fatal(err)
	}
	for _, c := range []struct{ doc, old, new, want string }{
		{depDoc, `"cloud": "testcloud", `, ``, `cloud: ""`},
		{depDoc, `"location": "z1",`, ``, `location: none`},
		{depDoc, `"r1": {`, `"r1": {"cloud": "testcloud", `, `units.relay.instances.r1: a cloud or a location of its own, in a record of format 2`},
		{depDoc, `"gateway": {`, `"gateway": {"location": "z2", `, `units.gateway: a cloud or a location of its own, in a record of format 2`},
		{depDoc, `"gateway": {`, `"nothing": null, "gateway": {`, `units.nothing: no product`},
		{depDoc, `"r1": {`, `"r0": null, "r1": {`, `units.relay.instances.r0: none`},
		{noUnit, `"cloud": "testcloud", `, ``, `d: cloud: ""`},
		{noUnit, `"location": "z1", `, ``, `d: location: none`},
		{placedDoc, `"stack": "pair",`, `"stack": "pair", "cloud": "onprem",`, `unknown field "cloud"`},
		{placedDoc, `"stack": "pair",`, `"stack": "pair", "location": "z1",`, `unknown field "location"`},
		{placedDoc, `"cloud": "onprem", `, ``, `units.hub.cloud: ""`},
		{placedDoc, `"location": "ds 1", `, ``, `units.hub.location: none`},
		{placedDoc, `"cloud": "faraway", "location": "z1"`, `"location": "z1"`, `units.relay.instances.r1.cloud: ""`},
		{placedDoc, `"location": "z2", `, ``, `units.relay.instances.r2.location: none`},
		{placedDoc, `"relay": {`, `"relay": {"cloud": "onprem", "location": "z1", `, `units.relay: its own pin, or instances`},
	} {
		doc := strings.Replace(c.doc, c.old, c.new, 1)
		if doc == c.doc {
			t.Fatalf("%s: the edit %q matches nothing", c.want, c.old)
		}
		if _, err := ParseDeployment("d", []byte(doc)); err == nil || !strings.Contains(err.Error(), c.want) {
			t.Errorf("%s: got %v", c.want, err)
		}
	}
}
