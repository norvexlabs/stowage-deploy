package model

import (
	"fmt"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"

	"go.yaml.in/yaml/v3"
)

// A fake product: two roots per cloud (a base and a repeated unit), two boxes, a handoff of each
// mode, every section of the format.
const alpha = `format: 1
product: alpha
location_var: zone
roots:
  testcloud/base: base
  testcloud/edge: edge
installers:
  hub: alpha-hub-installer
  spoke: alpha-spoke-installer
env:
  ALPHA_TOKEN: { var: alpha_token, secret: true }
  ALPHA_CERT: { var: alpha_cert, secret: true, file: base64, operator_file: true, with: [ALPHA_CERT_PASSWORD] }
  ALPHA_CERT_PASSWORD: { var: alpha_cert_password, secret: true }
  ALPHA_OPTIONAL: { var: alpha_optional, optional: true }
create_options:
  email: { var: admin_email, ask: true }
  size: { var: size, one_of: [small, large] }
  join-key: { var: join_key, secret: true, ask: true, file_ok: true, prefix: jk-, operator_file: "secrets/{slug}.jk" }
  sources: { var: sources, list: true }
  enroll: { var: enroll_token, secret: true, file_ok: true, unit: edge }
  labels: { var: labels, map: true, prefix: l- }
  admin: { var: admin_password, secret: true, generate: { length: 24, min_upper: 2 }, operator_file: "secrets/{slug}.admin", from_export: ADMIN }
templates:
  big: &big
    description: a large one
    size: large
    sources: [10.0.0.0/8]
    labels: { tier: l-gold }
    inputs: { MODE: fast, PG: 18.10 }
checks:
  hub: hubctl check
identity:
  hub: hubctl identity
closed_ports:
  hub: [8443]
handoffs:
  spoke:
    from: hub
    to: spoke
    mode: install
    kit_var: spoke_kits
    code_var: spoke_codes
    answers:
      HUB_ADDRESS: { output: boxes.hub.address }
      SIZE: { option: size }
  hub:
    from: spoke
    to: hub
    mode: take
    answers:
      MODE: { value: "relay" }
`

func TestAFullDescriptorIsRead(t *testing.T) {
	d, err := ParseDescriptor("alpha.yaml", []byte(alpha))
	if err != nil {
		t.Fatal(err)
	}
	if !reflect.DeepEqual(d.Boxes(), []string{"hub", "spoke"}) || d.Env["ALPHA_CERT"].File != "base64" || *d.Handoffs["hub"].Answers["MODE"].Value != "relay" {
		t.Fatalf("%+v", d)
	}
	if p, err := d.Root("testcloud", "edge"); err != nil || p != "edge" {
		t.Fatalf("%q %v", p, err)
	}
	if _, err := d.Root("testcloud", ""); err == nil || !strings.Contains(err.Error(), "testcloud/base") {
		t.Fatalf("a root not named: %v", err)
	}
	if d.Templates["big"].Description() != "a large one" || len(d.Templates["big"].Options()) != 3 || !reflect.DeepEqual(TemplateEntries(d.Templates["big"]["labels"]), []string{"tier=l-gold"}) || !reflect.DeepEqual(TemplateEntries(d.Templates["big"]["inputs"]), []string{"MODE=fast", "PG=18.10"}) {
		t.Fatalf("%v", d.Templates["big"])
	}
	if d.LocationVar.For("testcloud") != "zone" || d.LocationVar.For("other") != "zone" {
		t.Fatalf("%+v", d.LocationVar)
	}
}

// location_var is one variable for every cloud, or one per cloud: each cloud roots names has one;
// a cloud's is refused where it collides with what stowage-deploy gives on that cloud.
func TestALocationVariablePerCloud(t *testing.T) {
	per := strings.Replace(alpha, "location_var: zone", "location_var: { testcloud: pool, other: zone }", 1)
	d, err := ParseDescriptor("alpha.yaml", []byte(per))
	if err != nil {
		t.Fatal(err)
	}
	if d.LocationVar.For("testcloud") != "pool" || d.LocationVar.For("other") != "zone" || d.LocationVar.For("third") != "" {
		t.Fatalf("%+v", d.LocationVar)
	}
	if err := d.CheckCloud("testcloud", []string{"zone"}); err != nil {
		t.Fatalf("another cloud's location variable refused: %v", err)
	}
	if err := d.CheckCloud("testcloud", []string{"pool"}); err == nil || !strings.Contains(err.Error(), "location_var: pool is a variable stowage-deploy gives itself") {
		t.Fatalf("got %v", err)
	}
	// A product variable named as another cloud's location variable is the product's on this one.
	sized, err := ParseDescriptor("alpha.yaml", []byte(strings.Replace(alpha, "location_var: zone", "location_var: { testcloud: pool, other: size }", 1)))
	if err != nil {
		t.Fatalf("another cloud's location variable refused at parse: %v", err)
	}
	if err := sized.CheckCloud("testcloud", nil); err != nil {
		t.Fatal(err)
	}
	if err := sized.CheckCloud("other", nil); err == nil || !strings.Contains(err.Error(), "create_options.size.var: size is the location variable") {
		t.Fatalf("got %v", err)
	}
	for doc, want := range map[string]string{
		strings.Replace(alpha, "location_var: zone", "location_var: { other: zone }", 1):     "location_var: no variable for testcloud",
		strings.Replace(alpha, "location_var: zone", "location_var: {}", 1):                  "location_var: no cloud named",
		strings.Replace(alpha, "location_var: zone", "location_var: { testcloud: 1x }", 1):   `location_var.testcloud: "1x"`,
		strings.Replace(alpha, "location_var: zone", "location_var: [zone]", 1):              "a variable name, or one per cloud",
		strings.Replace(alpha, "location_var: zone", "location_var: { testcloud: slug }", 1): "location_var: slug is a variable stowage-deploy gives itself",
	} {
		if _, err := ParseDescriptor("alpha.yaml", []byte(doc)); err == nil || !strings.Contains(err.Error(), want) {
			t.Errorf("%s: got %v", want, err)
		}
	}
}

// Strict: an unknown key is refused wherever it is, and so is a second document.
func TestADescriptorsUnknownKeyIsRefused(t *testing.T) {
	for name, doc := range map[string]string{
		"top":       alpha + "colour: blue\n",
		"nested":    strings.Replace(alpha, "{ var: admin_email, ask: true }", "{ var: admin_email, ask: true, colour: x }", 1),
		"handoff":   strings.Replace(alpha, "    mode: take\n", "    mode: take\n    retries: 3\n", 1),
		"answer":    strings.Replace(alpha, "{ value: \"relay\" }", "{ value: \"relay\", why: x }", 1),
		"two docs":  alpha + "---\nformat: 1\n",
		"empty":     "",
		"duplicate": alpha + "product: beta\n",
	} {
		if _, err := ParseDescriptor(name, []byte(doc)); err == nil {
			t.Errorf("%s: taken", name)
		}
	}
}

func TestAnInconsistentDescriptorIsRefusedNamingWhy(t *testing.T) {
	for want, edit := range map[string][2]string{
		"format":                    {"format: 1", "format: 2"},
		"not a box of installers":   {"  hub: hubctl check", "  nobox: hubctl check"},
		"install names its kit_var": {"    kit_var: spoke_kits\n", ""},
		"mode take has no kit_var":  {"    mode: take\n", "    mode: take\n    kit_var: x\n"},
		"PUBLIC_ADDRESS_<CLOUD> is": {"  ALPHA_OPTIONAL: {", "  PUBLIC_ADDRESS_APP: {"},
		"SSH_SOURCES_<CLOUD> is":    {"  ALPHA_OPTIONAL: {", "  SSH_SOURCES_APP: {"},
		"one of output, option":     {"{ option: size }", "{ option: size, value: x }"},
		"not boxes.<box>.<field>":   {"{ output: boxes.hub.address }", "{ output: boxes.hub.colour }"},
		"not a create option":       {"    size: large\n", "    colour: large\n"},
		"one of small, large":       {"    size: large\n", "    size: huge\n"},
		"a secret is never":         {"    size: large\n", "    size: large\n    join-key: jk-x\n"},
		"gives itself":              {"{ var: size, one_of", "{ var: power, one_of"},
		"not a root of the product": {"unit: edge }", "unit: nowhere }"},
		"not another key of env":    {"with: [ALPHA_CERT_PASSWORD]", "with: [NOPE]"},
		"not a root module of the":  {"testcloud/edge: edge", "testcloud/edge: ../edge"},
		"the package: a directory":  {"testcloud/edge: edge", "testcloud/edge: roots/edge"},
		"directly under it, not":    {"testcloud/edge: edge", "testcloud/edge: modules"},
		"field sealed not found":    {"checks:\n", "sealed: []\nchecks:\n"},
		"is not a port":             {"[8443]", "[0]"},
		"location_var: power":       {"location_var: zone", "location_var: power"},
		"kit_var: installers is":    {"kit_var: spoke_kits", "kit_var: installers"},
		"zone is the location":      {"{ var: size, one_of", "{ var: zone, one_of"},
		"all give alpha_token":      {"var: alpha_optional", "var: alpha_token"},
		"a list or a map, not both": {"list: true }", "list: true, map: true }"},
		"inputs is a name stowage":  {"  email: { var: admin_email", "  inputs: { var: admin_email"},
		"input is a name stowage":   {"  email: { var: admin_email", "  input: { var: admin_email"},
		"big.inputs: a mapping":     {"inputs: { MODE: fast, PG: 18.10 }", "inputs: fast"},
		`"tls" is not an input's`:   {"inputs: { MODE: fast, PG: 18.10 }", "inputs: { tls: fast }"},
		"big.inputs.MODE: text":     {"inputs: { MODE: fast, PG: 18.10 }", "inputs: { MODE: [fast] }"},
		"generate: on a secret":     {`, operator_file: "secrets/{slug}.admin", from_export: ADMIN }`, " }"},
		"from_export: on a secret":  {`, operator_file: "secrets/{slug}.admin", from_export: ADMIN }`, ", from_export: ADMIN }"},
		`"admin" is not a secret's`: {"from_export: ADMIN", "from_export: admin"},
		"generate: neither ask":     {"admin_password, secret: true,", "admin_password, secret: true, ask: true,"},
		"length 11: from 12 to":     {"length: 24", "length: 11"},
		"generate: its minimums":    {"min_upper: 2", "min_upper: 25"},
		"a secret is not a map":     {"secret: true, file_ok: true, unit", "secret: true, map: true, file_ok: true, unit"},
		"a mapping, for an option":  {"sources: [10.0.0.0/8]", "sources: { a: b }"},
		"a mapping of text, for a":  {"labels: { tier: l-gold }", "labels: l-gold"},
		"tier: text, for a map":     {"labels: { tier: l-gold }", "labels: { tier: [l-gold] }"},
		"tier: it starts with l-":   {"labels: { tier: l-gold }", "labels: { tier: gold }"},
		`"a,b=l-x" is not <key>=`:   {"labels: { tier: l-gold }", `labels: { "a,b": l-x }`},
	} {
		doc := strings.Replace(alpha, edit[0], edit[1], 1)
		if doc == alpha {
			t.Fatalf("%s: the edit %q matches nothing", want, edit[0])
		}
		_, err := ParseDescriptor("alpha.yaml", []byte(doc))
		if err == nil || !strings.Contains(err.Error(), want) {
			t.Errorf("%s: got %v", want, err)
		}
	}
}

const stackDoc = `format: 1
stack: pair
units:
  gateway: { product: alpha, root: base }
  ai:      { product: beta, optional: true }
  relay:   { product: alpha, root: edge, repeated: true, after: [gateway] }
  extra:   { product: beta, after: [gateway] }
wiring:
  gateway:
    analyzer_endpoint: { from: ai, output: endpoint }
  relay:
    hub_address: { from: gateway, output: boxes.hub.address }
    hub_secret: { from: gateway, output: hub_secret, secret: true }
later:
  gateway:
    analyzer_key: { option: analyzer-key, with: [analyzer_endpoint] }
`

func TestAStackIsReadAndOrderedByWiringAndAfter(t *testing.T) {
	s, err := ParseStack("pair.yaml", []byte(stackDoc))
	if err != nil {
		t.Fatal(err)
	}
	all, err := s.Order(nil)
	if err != nil {
		t.Fatal(err)
	}
	if !reflect.DeepEqual(all, []string{"ai", "gateway", "extra", "relay"}) {
		t.Fatalf("order %v", all)
	}
	// Without the optional producer, the consumer waits on nothing.
	some, err := s.Order(map[string]bool{"gateway": true, "extra": true})
	if err != nil || !reflect.DeepEqual(some, []string{"gateway", "extra"}) {
		t.Fatalf("%v %v", some, err)
	}
	rev, _ := s.Reverse(nil)
	if !reflect.DeepEqual(rev, []string{"relay", "extra", "gateway", "ai"}) {
		t.Fatalf("reverse %v", rev)
	}
	if _, err := s.Order(map[string]bool{"nope": true}); err == nil {
		t.Fatal("an unknown unit ordered")
	}
	if !reflect.DeepEqual(s.LeftOut("gateway", nil), map[string]bool{"analyzer_key": true, "analyzer_endpoint": true}) {
		t.Fatalf("%v", s.LeftOut("gateway", nil))
	}
	if len(s.LeftOut("gateway", map[string]bool{"analyzer_key": true})) != 0 {
		t.Fatal("a later value given is still left out")
	}
}

// A unit's stack_ipv6 is read as written, and left out when the stack leaves it out or gives null.
func TestAStacksStackIPv6IsReadPerUnit(t *testing.T) {
	doc := strings.Replace(stackDoc, "extra:   { product: beta,", "extra:   { product: beta, stack_ipv6: true,", 1)
	doc = strings.Replace(doc, "ai:      { product: beta,", "ai:      { product: beta, stack_ipv6: false,", 1)
	doc = strings.Replace(doc, "gateway: { product: alpha,", "gateway: { product: alpha, stack_ipv6: null,", 1)
	if strings.Count(doc, "stack_ipv6:") != 3 {
		t.Fatalf("an edit matched nothing:\n%s", doc)
	}
	s, err := ParseStack("pair.yaml", []byte(doc))
	if err != nil {
		t.Fatal(err)
	}
	for u, want := range map[string]string{"extra": "true", "ai": "false", "gateway": "<nil>", "relay": "<nil>"} {
		got := "<nil>"
		if v := s.Units[u].StackIPv6; v != nil {
			got = fmt.Sprint(*v)
		}
		if got != want {
			t.Errorf("%s: stack_ipv6 %s, want %s", u, got, want)
		}
	}
}

// A unit's cloud and location are read as written, each alone or both, on any unit, a repeated one
// included; which clouds there are is not the stack's to know.
func TestAStacksCloudAndLocationAreReadPerUnit(t *testing.T) {
	doc := strings.Replace(stackDoc, "extra:   { product: beta,", "extra:   { product: beta, cloud: mars, location: data store 1,", 1)
	doc = strings.Replace(doc, "ai:      { product: beta,", "ai:      { product: beta, cloud: mars,", 1)
	doc = strings.Replace(doc, "relay:   { product: alpha,", "relay:   { product: alpha, location: z2,", 1)
	s, err := ParseStack("pair.yaml", []byte(doc))
	if err != nil {
		t.Fatal(err)
	}
	for u, want := range map[string][2]string{"extra": {"mars", "data store 1"}, "ai": {"mars", ""}, "relay": {"", "z2"}, "gateway": {"", ""}} {
		if got := [2]string{s.Units[u].Cloud, s.Units[u].Location}; got != want {
			t.Errorf("%s: %q, want %q", u, got, want)
		}
	}
}

func TestACycleIsRefusedNamingItsUnits(t *testing.T) {
	doc := strings.Replace(stackDoc, "ai:      { product: beta, optional: true }", "ai:      { product: beta, optional: true, after: [extra] }", 1)
	_, err := ParseStack("pair.yaml", []byte(doc))
	if err == nil || !strings.Contains(err.Error(), "cycle") || !strings.Contains(err.Error(), "ai, extra, gateway") {
		t.Fatalf("got %v", err)
	}
}

func TestAnInconsistentStackIsRefused(t *testing.T) {
	for want, edit := range map[string][2]string{
		"field colour not found": {"format: 1\n", "format: 1\ncolour: x\n"},
		"not another unit":       {"after: [gateway] }\n  extra", "after: [nope] }\n  extra"},
		"which of its instances": {"{ from: ai, output: endpoint }", "{ from: relay, output: endpoint }"},
		"gives itself":           {"analyzer_endpoint: { from", "slug: { from"},
		`units.extra.cloud: "Mars" is not a cloud's name`:                      {"extra:   { product: beta,", "extra:   { product: beta, cloud: Mars,"},
		`units.extra.cloud: "a/b" is not a cloud's name`:                       {"extra:   { product: beta,", "extra:   { product: beta, cloud: a/b,"},
		`units.extra.location: " z1" begins or ends with a space`:              {"extra:   { product: beta,", `extra:   { product: beta, location: " z1",`},
		`units.extra.location: "z\n1" begins or ends with a space, or holds a`: {"extra:   { product: beta,", `extra:   { product: beta, location: "z\n1",`},
		"field locations not found":                                            {"extra:   { product: beta,", "extra:   { product: beta, locations: z1,"},
		"not boxes.<box>.<field>":                                              {"output: boxes.hub.address", "output: boxes.hub"},
		"optional or repeated":                                                 {"optional: true }", "optional: true, repeated: true }"},
		"wired too":                                                            {"analyzer_key: { option", "analyzer_endpoint: { option"},
		"stack_ipv6: a variable stowage-deploy gives itself":                   {"analyzer_endpoint: { from", "stack_ipv6: { from"},
		"cannot unmarshal !!str `v6` into bool":                                {"extra:   { product: beta,", "extra:   { product: beta, stack_ipv6: v6,"},
	} {
		doc := strings.Replace(stackDoc, edit[0], edit[1], 1)
		if doc == stackDoc {
			t.Fatalf("%s: the edit %q matches nothing", want, edit[0])
		}
		_, err := ParseStack("pair.yaml", []byte(doc))
		if err == nil || !strings.Contains(err.Error(), want) {
			t.Errorf("%s: got %v", want, err)
		}
	}
}

func TestAStacksUnitIsCheckedAgainstItsProduct(t *testing.T) {
	s, err := ParseStack("pair.yaml", []byte(stackDoc))
	if err != nil {
		t.Fatal(err)
	}
	a, err := ParseDescriptor("alpha.yaml", []byte(alpha))
	if err != nil {
		t.Fatal(err)
	}
	beta := strings.NewReplacer("product: alpha", "product: beta", "testcloud/base: base\n  testcloud/edge: edge", "testcloud: one", "unit: edge }", "}").Replace(alpha) +
		"" // beta has no create option analyzer-key
	b, err := ParseDescriptor("beta.yaml", []byte(beta))
	if err != nil {
		t.Fatal(err)
	}
	err = s.CheckUnit("gateway", b, "testcloud", nil)
	if err == nil || !strings.Contains(err.Error(), "no create option analyzer-key") {
		t.Fatalf("got %v", err)
	}
	if err := s.CheckUnit("relay", a, "othercloud", nil); err == nil || !strings.Contains(err.Error(), "no root othercloud") {
		t.Fatalf("got %v", err)
	}
}

// A consumer is never planned before its producer is applied; a producer absent from the
// deployment leaves its variables out.
func TestWiringWaitsOnTheProducersApply(t *testing.T) {
	s, err := ParseStack("pair.yaml", []byte(stackDoc))
	if err != nil {
		t.Fatal(err)
	}
	present := map[string]bool{"gateway": true, "relay": true}
	if _, err := s.Wired("relay", present, map[string]map[string]any{}, nil); err == nil || !strings.Contains(err.Error(), "not applied yet") {
		t.Fatalf("got %v", err)
	}
	outs := map[string]map[string]any{"gateway": {
		"boxes":      map[string]any{"hub": map[string]any{"address": "192.0.2.1"}},
		"hub_secret": "s",
	}}
	got, err := s.Wired("relay", present, outs, nil)
	if err != nil {
		t.Fatal(err)
	}
	if got["hub_address"].V != "192.0.2.1" || got["hub_address"].Secret || !got["hub_secret"].Secret {
		t.Fatalf("%v", got)
	}
	if got, err := s.Wired("gateway", present, outs, nil); err != nil || len(got) != 0 {
		t.Fatalf("an absent producer: %v %v", got, err)
	}
	// An output the producer marks sensitive makes a secret of what is wired from it, whatever the
	// wiring says.
	got, err = s.Wired("relay", present, outs, map[string]map[string]bool{"gateway": {"boxes": true}})
	if err != nil || !got["hub_address"].Secret {
		t.Fatalf("a value from a sensitive output is not secret: %v %v", got, err)
	}
	delete(outs["gateway"], "hub_secret")
	if _, err := s.Wired("relay", present, outs, nil); err == nil || !strings.Contains(err.Error(), "no output hub_secret") {
		t.Fatalf("got %v", err)
	}
}

const pinDoc = "PRODUCT=alpha\nFROM=registry.example/p/alpha-hub-installer\nVERSION=2026.12.3\nREVISION=1\nCHANNEL=stable\n" +
	"OPENTOFU=registry.example/p/alpha-hub-opentofu@sha256:aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa\n" +
	"SIGNED_BY=sha256:bbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbb\n" +
	"INSTALLER_hub=registry.example/p/alpha-hub-installer@sha256:" + "0123456789abcdef0123456789abcdef0123456789abcdef0123456789abcdef" + "\n" +
	"INSTALLER_spoke=registry.example/p/alpha-spoke-installer@sha256:" + "fedcba9876543210fedcba9876543210fedcba9876543210fedcba9876543210" + "\n"

func TestAPinRoundTripsAndMatchesItsDescriptor(t *testing.T) {
	home := t.TempDir()
	if err := os.MkdirAll(filepath.Join(home, "pins"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(PinPath(home, "alpha"), []byte(pinDoc), 0o644); err != nil {
		t.Fatal(err)
	}
	p, err := ReadPin(home, "alpha")
	if err != nil {
		t.Fatal(err)
	}
	d, _ := ParseDescriptor("alpha.yaml", []byte(alpha))
	if err := p.Matches(d); err != nil {
		t.Fatal(err)
	}
	if p.Digest() != strings.Repeat("a", 64) {
		t.Fatalf("digest %q", p.Digest())
	}
	was := *p
	p.Version, p.Revision, p.OpenTofu = "2026.12.4", 2, strings.Replace(p.OpenTofu, "aaaa", "cccc", 1)
	if p.Same(&was) {
		t.Fatal("two releases the same")
	}
	if err := p.Write(home); err != nil {
		t.Fatal(err)
	}
	q, err := ReadPin(home, "alpha")
	if err != nil || !reflect.DeepEqual(p, q) || !p.Same(q) {
		t.Fatalf("%+v %v", q, err)
	}
	for name, change := range map[string]func(*Pin){
		"version":   func(x *Pin) { x.Version = "2026.12.5" },
		"package":   func(x *Pin) { x.OpenTofu = was.OpenTofu },
		"installer": func(x *Pin) { x.Installers["hub"] = strings.Replace(x.Installers["hub"], "0123", "4567", 1) },
		"box":       func(x *Pin) { x.Installers["edge"] = x.Installers["hub"] },
		"revision":  func(x *Pin) { x.Revision++ },
		"channel":   func(x *Pin) { x.Channel = "beta" },
		"signer":    func(x *Pin) { x.SignedBy = "sha256:" + strings.Repeat("d", 64) },
	} {
		x := *q
		x.Installers = map[string]string{}
		for k, v := range q.Installers {
			x.Installers[k] = v
		}
		change(&x)
		if q.Same(&x) {
			t.Errorf("%s: the same release", name)
		}
	}
	if left, _ := filepath.Glob(filepath.Join(home, "pins", ".*")); len(left) != 0 {
		t.Fatalf("left beside: %v", left)
	}
	if got, _ := Pins(home); !reflect.DeepEqual(got, []string{"alpha"}) {
		t.Fatalf("%v", got)
	}
	delete(q.Installers, "spoke")
	if err := q.Matches(d); err == nil {
		t.Fatal("a pin lacking a box matched")
	}
}

func TestAPinsUnknownKeyOrBadDigestIsRefused(t *testing.T) {
	for name, doc := range map[string]string{
		"unknown":    pinDoc + "COLOUR=x\n",
		"from":       strings.Replace(pinDoc, "alpha-hub-installer\n", "alpha-hub\n", 1),
		"revision":   strings.Replace(pinDoc, "REVISION=1", "REVISION=0", 1),
		"revision x": strings.Replace(pinDoc, "REVISION=1", "REVISION=01", 1),
		"channel":    strings.Replace(pinDoc, "CHANNEL=stable", "CHANNEL=", 1),
		"opentofu":   strings.Replace(pinDoc, "alpha-hub-opentofu@", "alpha-hub@", 1),
		"signed by":  strings.Replace(pinDoc, "SIGNED_BY=sha256:", "SIGNED_BY=sha1:", 1),
		"digest":     strings.Replace(pinDoc, "@sha256:0123", "@sha256:zz23", 1),
		"version":    strings.Replace(pinDoc, "VERSION=2026.12.3", "VERSION=1/2", 1),
		"product":    strings.Replace(pinDoc, "PRODUCT=alpha", "PRODUCT=beta", 1),
		"no install": strings.Split(pinDoc, "INSTALLER_")[0],
	} {
		home := t.TempDir()
		os.MkdirAll(filepath.Join(home, "pins"), 0o755)
		os.WriteFile(PinPath(home, "alpha"), []byte(doc), 0o644)
		if _, err := ReadPin(home, "alpha"); err == nil {
			t.Errorf("%s: taken", name)
		}
	}
	if _, err := ReadPin(t.TempDir(), "alpha"); err == nil || !strings.Contains(err.Error(), "stowage-deploy pin alpha <version> --from") {
		t.Fatalf("no pin: %v", err)
	}
	home := t.TempDir()
	os.MkdirAll(filepath.Join(home, "pins"), 0o755)
	os.WriteFile(PinPath(home, "alpha"), []byte("PRODUCT=alpha\nREPO=https://example.net/a.git\nREF=v1\n"), 0o644)
	if _, err := ReadPin(home, "alpha"); err == nil || !strings.Contains(err.Error(), "when releases came from git; pin it again") {
		t.Fatalf("a git pin: %v", err)
	}
}

const depDoc = `{
  "format": 2, "slug": "acme", "stack": "pair", "cloud": "testcloud", "location": "z1",
  "units": {
    "gateway": {"product": "alpha", "pin": {"from": "x/alpha-hub-installer", "version": "2026.12.3", "revision": 1, "channel": "stable",
      "opentofu": "x/alpha-hub-opentofu@sha256:0123456789abcdef0123456789abcdef0123456789abcdef0123456789abcdef", "signed_by": "sha256:0123456789abcdef0123456789abcdef0123456789abcdef0123456789abcdef",
      "installers": {"hub": "x/alpha-hub-installer@sha256:0123456789abcdef0123456789abcdef0123456789abcdef0123456789abcdef"}},
      "settings": {"power": "on"}, "applied": true},
    "relay": {"product": "alpha", "instances": {
      "r2": {"pin": {"from": "x/alpha-hub-installer", "version": "2026.12.3", "revision": 1, "channel": "stable",
      "opentofu": "x/alpha-hub-opentofu@sha256:0123456789abcdef0123456789abcdef0123456789abcdef0123456789abcdef", "signed_by": "sha256:0123456789abcdef0123456789abcdef0123456789abcdef0123456789abcdef",
        "installers": {"spoke": "x/alpha-spoke-installer@sha256:0123456789abcdef0123456789abcdef0123456789abcdef0123456789abcdef"}},
        "dev": {"root_dir": "/w/alpha"}},
      "r1": {"pin": {"from": "x/alpha-hub-installer", "version": "2026.12.3", "revision": 1, "channel": "stable",
      "opentofu": "x/alpha-hub-opentofu@sha256:0123456789abcdef0123456789abcdef0123456789abcdef0123456789abcdef", "signed_by": "sha256:0123456789abcdef0123456789abcdef0123456789abcdef0123456789abcdef",
        "installers": {"spoke": "x/alpha-spoke-installer@sha256:0123456789abcdef0123456789abcdef0123456789abcdef0123456789abcdef"}}}
    }}
  }
}`

func TestADeploymentRecordRoundTrips(t *testing.T) {
	d, err := ParseDeployment("deployment.json", []byte(depDoc))
	if err != nil {
		t.Fatal(err)
	}
	refs := d.Refs()
	if len(refs) != 3 || refs[0].String() != "gateway" || refs[1].String() != "relay.r1" || refs[2].String() != "relay.r2" {
		t.Fatalf("%v", refs)
	}
	if !d.IsDev() {
		t.Fatal("a development instance not marked")
	}
	g, err := d.Get(Ref{Unit: "gateway"})
	if err != nil || !g.Applied || g.Settings["power"] != "on" {
		t.Fatalf("%+v %v", g, err)
	}
	if _, err := d.Get(Ref{Unit: "relay"}); err == nil {
		t.Fatal("a repeated unit taken without a name")
	}
	b, err := d.Marshal()
	if err != nil {
		t.Fatal(err)
	}
	e, err := ParseDeployment("again", b)
	if err != nil || !reflect.DeepEqual(d, e) {
		t.Fatalf("%v\n%s", err, b)
	}
}

func TestADeploymentRecordsUnknownKeyOrMixedUnitIsRefused(t *testing.T) {
	for name, doc := range map[string]string{
		"unknown": strings.Replace(depDoc, `"location": "z1",`, `"location": "z1", "colour": "x",`, 1),
		"nested":  strings.Replace(depDoc, `"applied": true`, `"applied": true, "colour": 1`, 1),
		"mixed":   strings.Replace(depDoc, `"relay": {"product": "alpha", "instances"`, `"relay": {"product": "alpha", "applied": true, "instances"`, 1),
		"no pin":  strings.Replace(depDoc, `"r1": {"pin"`, `"r1": {"nopin"`, 1),
		"trailer": depDoc + "{}",
		"slug":    strings.Replace(depDoc, `"slug": "acme"`, `"slug": "Acme"`, 1),
		"dev":     strings.Replace(depDoc, `"root_dir": "/w/alpha"`, `"root_dir": ""`, 1),
		"dev rel": strings.Replace(depDoc, `"root_dir": "/w/alpha"`, `"root_dir": "w/alpha"`, 1),
	} {
		if _, err := ParseDeployment(name, []byte(doc)); err == nil {
			t.Errorf("%s: taken", name)
		}
	}
}

func TestARecordOfAnotherFormatIsNamedForWhatItIs(t *testing.T) {
	for format, want := range map[string]string{
		`"format": 1`: "format 1, recorded when releases came from a git repository",
		`"format": 5`: "newer than this stowage-deploy's 4: upgrade stowage-deploy",
		`"format": 0`: "format 0, this stowage-deploy reads formats 2, 3 and 4",
	} {
		doc := strings.Replace(depDoc, `"format": 2`, format, 1)
		if _, err := ParseDeployment("d", []byte(doc)); err == nil || !strings.Contains(err.Error(), want) {
			t.Errorf("%s: %v", format, err)
		}
	}
}

// A version is any scheme's word (Stowage validates and orders it); what could break an argument
// or a path is refused, on both sides of the length bound.
func TestAVersionIsAnySchemesWordButNoPathOrShellText(t *testing.T) {
	for v, ok := range map[string]bool{"2026.12.0": true, "1.2.3": true, "1.2.3-rc.1+build.5": true, "v2": true, "7": true,
		strings.Repeat("1", 128): true, strings.Repeat("1", 129): false,
		"": false, "-1": false, ".1": false, "1/2": false, "1 2": false, "1;2": false, "1\n": false, "../1": false} {
		if (ValidVersion(v) == nil) != ok {
			t.Errorf("%q: valid %v", v, !ok)
		}
	}
}

func TestASlugIsWhatItsNamesCanCarryAndNoneTheStoreReserves(t *testing.T) {
	for s, ok := range map[string]bool{"acme": true, "acme-eu": true, "a": true, "Acme": false, "1acme": false, "acme-": false,
		strings.Repeat("a", 33): false, "operator": false, "operators": true, "import": false, "imports": true} {
		if (ValidSlug(s) == nil) != ok {
			t.Errorf("%q", s)
		}
	}
}

// A repeated unit none of whose instances is added yet stays repeated through the store.
func TestARepeatedUnitWithNoInstanceRoundTrips(t *testing.T) {
	d, err := ParseDeployment("d", []byte(depDoc))
	if err != nil {
		t.Fatal(err)
	}
	d.Units["relay"].Instances = map[string]*Instance{}
	b, err := d.Marshal()
	if err != nil {
		t.Fatal(err)
	}
	e, err := ParseDeployment("again", b)
	if err != nil {
		t.Fatalf("%v\n%s", err, b)
	}
	if e.Units["relay"].Instances == nil || e.Units["relay"].Instance != nil || len(e.Refs()) != 1 {
		t.Fatalf("%+v", e.Units["relay"])
	}
}

// A product variable that is one of the cloud's account variables is refused on that cloud.
func TestADescriptorVariableIsNoneOfTheClouds(t *testing.T) {
	d, err := ParseDescriptor("alpha.yaml", []byte(alpha))
	if err != nil {
		t.Fatal(err)
	}
	if err := d.CheckCloud("testcloud", []string{"project", "bucket"}); err != nil {
		t.Fatal(err)
	}
	if err := d.CheckCloud("testcloud", []string{"size"}); err == nil || !strings.Contains(err.Error(), "create_options.size.var: size is one of the cloud's account variables") {
		t.Fatalf("got %v", err)
	}
}

// A later variable is its create option's; a secret one is kept in an operator file; a variable
// it holds back may be a wired one (the endpoint held back until its key is given), never one the
// tool gives.
func TestALaterVariableIsItsOptionsAndASecretOneIsKeptAside(t *testing.T) {
	product := func(opt string) *Descriptor {
		d, err := ParseDescriptor("alpha.yaml", []byte(strings.Replace(alpha, "  sources: { var: sources, list: true }\n", "  sources: { var: sources, list: true }\n"+opt, 1)))
		if err != nil {
			t.Fatal(err)
		}
		return d
	}
	s, err := ParseStack("pair.yaml", []byte(stackDoc))
	if err != nil {
		t.Fatal(err)
	}
	ok := product("  analyzer-key: { var: analyzer_key, secret: true, file_ok: true, operator_file: \"secrets/{slug}.analyzer\" }\n")
	if err := s.CheckUnit("gateway", ok, "testcloud", nil); err != nil {
		t.Fatalf("the wired endpoint held back by a later key refused: %v", err)
	}
	for want, opt := range map[string]string{
		"names no operator_file": "  analyzer-key: { var: analyzer_key, secret: true }\n",
		"gives other_key, not":   "  analyzer-key: { var: other_key }\n",
	} {
		if err := s.CheckUnit("gateway", product(opt), "testcloud", nil); err == nil || !strings.Contains(err.Error(), want) {
			t.Errorf("%s: got %v", want, err)
		}
	}
	if err := s.CheckUnit("gateway", ok, "testcloud", []string{"analyzer_endpoint"}); err == nil || !strings.Contains(err.Error(), "gives itself") {
		t.Fatalf("a wired account variable: %v", err)
	}
	doc := strings.Replace(stackDoc, "with: [analyzer_endpoint]", "with: [analyzer_endpoint, release_version]", 1)
	if _, err := ParseStack("pair.yaml", []byte(doc)); err == nil || !strings.Contains(err.Error(), "release_version is a variable stowage-deploy gives itself") {
		t.Fatalf("got %v", err)
	}
}

// A record carried by hand may hold no settings: read as none, never a nil map.
func TestARecordWithNoSettingsReadsAsNone(t *testing.T) {
	doc := strings.Replace(depDoc, `,
      "settings": {"power": "on"}, "applied": true}`, `, "applied": true}`, 1)
	if doc == depDoc {
		t.Fatal("the edit matches nothing")
	}
	d, err := ParseDeployment("d", []byte(doc))
	if err != nil {
		t.Fatal(err)
	}
	g, _ := d.Get(Ref{Unit: "gateway"})
	g.Settings["power"] = "off" // no panic
	r1, _ := d.Get(Ref{Unit: "relay", Name: "r1"})
	if r1.Settings == nil {
		t.Fatal("nil settings")
	}
}

func TestAHandoffIsRecordedTakenAndProvenOrNot(t *testing.T) {
	d := &Deployment{}
	r := Ref{Unit: "base"}
	d.MarkTaken(r, "k")
	d.SetUnproven(r, "k", true)
	if !d.IsTaken(r, "k") || !d.IsUnproven(r, "k") {
		t.Fatal(d)
	}
	d.SetUnproven(r, "k", false)
	if d.IsUnproven(r, "k") || !d.IsTaken(r, "k") {
		t.Fatal(d)
	}
	d.SetUnproven(r, "k", true)
	d.Forget(r, "k")
	if d.IsTaken(r, "k") || d.IsUnproven(r, "k") {
		t.Fatal(d)
	}
}

// A unit carried from another tool has no pin (adopt gives it its product's), and nothing adopt
// records; one that is not carried has a pin.
func TestACarriedUnitHasNoPinAndNothingAdoptRecords(t *testing.T) {
	const pinned = `"pin": {"from": "x/alpha-hub-installer", "version": "1", "revision": 1, "channel": "stable",
      "opentofu": "x/alpha-hub-opentofu@sha256:0123456789abcdef0123456789abcdef0123456789abcdef0123456789abcdef", "signed_by": "sha256:0123456789abcdef0123456789abcdef0123456789abcdef0123456789abcdef",
      "installers": {"hub": "x/alpha-hub-installer@sha256:0123456789abcdef0123456789abcdef0123456789abcdef0123456789abcdef"}}`
	doc := func(inst string) string {
		return `{"format": 2, "slug": "acme", "stack": "pair", "cloud": "testcloud", "location": "z1",
  "units": {"gateway": {"product": "alpha", ` + inst + `}, "relay": {"product": "alpha", "instances": {"r1": {"carried": true}}}}}`
	}
	d, err := ParseDeployment("d", []byte(doc(`"pin": null, "carried": true, "settings": {"power": "on"}`)))
	if err != nil {
		t.Fatal(err)
	}
	if c := d.Carried(); len(c) != 2 || c[0].String() != "gateway" || c[1].String() != "relay.r1" {
		t.Fatalf("%v", c)
	}
	for name, inst := range map[string]string{
		"a pin":     pinned + `, "carried": true`,
		"applied":   `"carried": true, "applied": true`,
		"dev":       `"carried": true, "dev": {"root_dir": "/w"}`,
		"no pin":    `"carried": false`,
		"no marker": `"settings": {}`,
		"given":     `"carried": true, "given": ["bad name"]`,
	} {
		if _, err := ParseDeployment("d", []byte(doc(inst))); err == nil {
			t.Errorf("%s: taken", name)
		}
	}
	d, err = ParseDeployment("d", []byte(doc(pinned+`, "applied": true`)))
	if err != nil {
		t.Fatal(err)
	}
	if c := d.Carried(); len(c) != 1 || c[0].String() != "relay.r1" {
		t.Fatalf("%v", c)
	}
}

// A map option's entries: whatever they are, a value MapValue takes has keys and values neither
// empty nor holding , or =; its entries given again make the same map; a key given twice is refused.
func FuzzMapValue(f *testing.F) {
	for _, s := range []string{"a=b", "a=b\x00c=d", "a=b\x00a=c", "=b", "a=", "a=b=c", "a,b=c", "a"} {
		f.Add(s)
	}
	o := Option{Map: true}
	f.Fuzz(func(t *testing.T, s string) {
		given := strings.Split(s, "\x00")
		m, err := o.MapValue(nil, given)
		if err != nil {
			return
		}
		if len(m) != len(given) {
			t.Fatalf("%q: %d keys of %d entries", s, len(m), len(given))
		}
		var again []string
		for k, v := range m {
			if k == "" || v == "" || strings.ContainsAny(k+v.(string), ",=") {
				t.Fatalf("%q: taken %q=%q", s, k, v)
			}
			again = append(again, k+"="+v.(string))
		}
		if m2, err := o.MapValue(again, nil); err != nil || !reflect.DeepEqual(m, m2) {
			t.Fatalf("%q: given again: %v %v", s, m2, err)
		}
	})
}

// A template's merge key (<<) takes another's options, its own keys winning; a merge of anything
// but mappings is refused.
func TestATemplateMergesAnother(t *testing.T) {
	t.Parallel()
	doc := strings.Replace(alpha, "checks:\n", "  huge:\n    <<: *big\n    description: a huge one\n    sources: [10.1.0.0/16]\ncheck"+"s:\n", 1)
	d, err := ParseDescriptor("alpha.yaml", []byte(doc))
	if err != nil {
		t.Fatal(err)
	}
	h := d.Templates["huge"]
	if h.Description() != "a huge one" || h["size"] != "large" || !reflect.DeepEqual(h["sources"], []any{"10.1.0.0/16"}) || len(h.Options()) != 3 {
		t.Fatalf("%v", h)
	}
	bad := strings.Replace(doc, "<<: *big", "<<: [x]", 1)
	if _, err := ParseDescriptor("alpha.yaml", []byte(bad)); err == nil || !strings.Contains(err.Error(), "<<: a mapping or a list of mappings") {
		t.Fatalf("got %v", err)
	}
}

// An alias inside what it names, and aliases expanding past the bound, are refused: never a stack
// overflow or a template without end.
func TestATemplatesAliasesAreBounded(t *testing.T) {
	t.Parallel()
	var self map[string]Template
	if err := yaml.Unmarshal([]byte("a: &x\n  description: d\n  k: [*x]\n"), &self); err == nil || !strings.Contains(err.Error(), "*x is inside &x itself") {
		t.Fatalf("got %v", err)
	}
	laughs := "a: &a [x, x, x, x, x, x, x, x, x, x]\n"
	prev := "a"
	for _, n := range []string{"b", "c", "d", "e"} {
		laughs += n + ": &" + n + " [*" + prev + ", *" + prev + ", *" + prev + ", *" + prev + ", *" + prev + ", *" + prev + ", *" + prev + ", *" + prev + ", *" + prev + ", *" + prev + "]\n"
		prev = n
	}
	var tpl Template
	if err := yaml.Unmarshal([]byte(laughs), &tpl); err == nil || !strings.Contains(err.Error(), "more than 10000 values") {
		t.Fatalf("got %v", err)
	}
	// The bound, both sides: the mapping, its description, its list and the list's items.
	for items, ok := range map[int]bool{maxTemplateNodes - 3: true, maxTemplateNodes - 2: false} {
		doc := "description: d\nk: [" + strings.TrimSuffix(strings.Repeat("x,", items), ",") + "]\n"
		var tp Template
		if err := yaml.Unmarshal([]byte(doc), &tp); (err == nil) != ok {
			t.Errorf("%d items: %v", items, err)
		}
	}
	// A key is text, an alias of text taken as that text.
	var keyed map[string]Template
	if err := yaml.Unmarshal([]byte("a: { description: &n size }\nt: { description: d, *n: big }\n"), &keyed); err != nil || keyed["t"]["size"] != "big" {
		t.Fatalf("%v %v", keyed, err)
	}
	if err := yaml.Unmarshal([]byte("t: { description: d, ? [x] : y }\n"), &keyed); err == nil || !strings.Contains(err.Error(), "a key is text") {
		t.Fatalf("got %v", err)
	}
}
