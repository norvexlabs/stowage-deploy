package plan

import (
	"strings"
	"testing"
)

// box is one complete box of the boxes output, as a plan's JSON spells it.
const box = `{"made": true, "address": "192.0.2.10", "user": "ops", "host_key_line": "192.0.2.10 ssh-ed25519 AAAA",
  "short_name": "alpha", "version": "2026.12.3", "names": ["hub.acme.example"], "ctl_path": "/opt/alpha-stow",
  "server": "module.hub.cloud_server.vm", "remake": ["module.hub.cloud_server.vm", "module.hub.stowage_vm_install.vm", "module.hub.stowage_vm_seed.vm"]}`

func planJSON(resources, boxes, unknown string) []byte {
	return powerPlanJSON("off", resources, boxes, unknown)
}

// powerPlanJSON is planJSON made with the power variable at power (none when empty).
func powerPlanJSON(power, resources, boxes, unknown string) []byte {
	vars := ""
	if power != "" {
		vars = `"variables": {"power": {"value": "` + power + `"}}, `
	}
	return []byte(`{` + vars + `"resource_changes": [` + resources + `],
 "output_changes": {"boxes": {"actions": ["update"], "after": ` + boxes + `, "after_unknown": ` + unknown + `}}}`)
}

func rc(address, typ string, actions ...string) string {
	return `{"mode": "managed", "address": "` + address + `", "type": "` + typ + `", "change": {"actions": ["` + strings.Join(actions, `","`) + `"]}}`
}

func mustParse(t *testing.T, js []byte) *Plan {
	t.Helper()
	p, err := Parse(js)
	if err != nil {
		t.Fatal(err)
	}
	return p
}

func TestAPlanReadsItsManagedChangesAndItsOutputs(t *testing.T) {
	p := mustParse(t, []byte(`{
	 "resource_changes": [
	  {"mode":"managed","address":"a.made","change":{"actions":["create"]}},
	  {"mode":"managed","address":"a.kept","change":{"actions":["no-op"]}},
	  {"mode":"data","address":"data.x","change":{"actions":["read"]}},
	  {"mode":"managed","address":"a.replaced","change":{"actions":["delete","create"]}}
	 ],
	 "output_changes": {"urls":{"actions":["update"]},"slug":{"actions":["no-op"]}}
	}`))
	changes, outputs := p.Changes(), p.ChangedOutputs()
	if len(changes) != 2 || changes[0].Address != "a.made" || changes[1].Action != "delete,create" {
		t.Fatalf("changes %v", changes)
	}
	if len(outputs) != 1 || outputs[0] != "urls" || p.Empty() {
		t.Fatalf("outputs %v", outputs)
	}
	if _, err := Parse([]byte("not json")); err == nil {
		t.Fatal("want an error")
	}
}

// Rule 4: boxes is present and complete; a field unknown until applied is accepted, but a box's
// server and remake are literal addresses, known at plan.
func TestTheBoxesOutputIsPresentAndComplete(t *testing.T) {
	install := rc("module.hub.stowage_vm_install.vm", "stowage_vm_install", "create")
	reserved := `{"made": false, "user": "ops", "host_key_line": null, "short_name": null, "version": null,
	  "names": ["spoke.acme.example"], "ctl_path": null, "server": null, "remake": []}`
	p := mustParse(t, planJSON(install, `{"hub": `+box+`, "spoke": `+reserved+`}`, `{"spoke": {"address": true}}`))
	boxes, err := Check(p, Apply, Expect{Boxes: []string{"hub", "spoke"}, Exact: true})
	if err != nil {
		t.Fatal(err)
	}
	if !boxes["hub"].Made || boxes["hub"].Names[0] != "hub.acme.example" || boxes["spoke"].Made || !boxes["spoke"].Unknown["address"] {
		t.Fatalf("%+v", boxes)
	}
	for want, js := range map[string][]byte{
		"no `boxes` output":                         []byte(`{"resource_changes": [], "output_changes": {}}`),
		"lacks address":                             planJSON("", `{"hub": `+strings.Replace(box, `"address": "192.0.2.10", `, "", 1)+`}`, `{}`),
		"server is unknown":                         planJSON("", `{"hub": `+strings.Replace(box, `"server": "module.hub.cloud_server.vm", `, "", 1)+`}`, `{"hub": {"server": true}}`),
		"unknown until applied":                     planJSON("", `null`, `true`),
		"boxes.hub is unknown":                      planJSON("", `{}`, `{"hub": true}`),
		"its server":                                planJSON("", `{"hub": `+strings.Replace(box, `"server": "module.hub.cloud_server.vm"`, `"server": "module.hub.other.vm"`, 1)+`}`, `{}`),
		"not of the contract's":                     planJSON("", `{"hub": `+strings.Replace(box, `"made": true`, `"made": "yes"`, 1)+`}`, `{}`),
		"remake: not of the":                        planJSON("", `{"hub": `+strings.Replace(box, `"remake": [`, `"remake": [], "x": [`, 1)+`}`, `{}`),
		"in no box's remake":                        planJSON(rc("module.extra.stowage_vm_install.vm", "stowage_vm_install", "create"), `{"hub": `+box+`}`, `{}`),
		"not a map of boxes":                        planJSON("", `["hub"]`, `false`),
		"server: null, for a box made":              planJSON("", `{"hub": `+strings.Replace(box, `"server": "module.hub.cloud_server.vm"`, `"server": null`, 1)+`}`, `{}`),
		"remake: not of the contract's type: empty": planJSON("", `{"hub": `+strings.Replace(box, `"remake": ["module.hub.cloud_server.vm", "module.hub.stowage_vm_install.vm", "module.hub.stowage_vm_seed.vm"]`, `"remake": []`, 1)+`}`, `{}`),
		"made is unknown":                           planJSON("", `{"hub": `+strings.Replace(box, `"made": true, `, "", 1)+`}`, `{"hub": {"made": true}}`),
		"lacks remake":                              planJSON("", `{"hub": `+strings.Replace(box, `, "remake": ["module.hub.cloud_server.vm", "module.hub.stowage_vm_install.vm", "module.hub.stowage_vm_seed.vm"]`, "", 1)+`}`, `{}`),
	} {
		_, err := Check(mustParse(t, js), Apply, Expect{})
		if err == nil || !strings.Contains(err.Error(), want) {
			t.Errorf("%s: got %v", want, err)
		}
	}
	// The product's boxes: none other in the output; every one of them when the root is its only one.
	two := planJSON(install, `{"hub": `+box+`}`, `{}`)
	if _, err := Check(mustParse(t, two), Apply, Expect{Boxes: []string{"hub", "spoke"}}); err != nil {
		t.Fatalf("a root of several: %v", err)
	}
	if _, err := Check(mustParse(t, two), Apply, Expect{Boxes: []string{"hub", "spoke"}, Exact: true}); err == nil || !strings.Contains(err.Error(), "box spoke is missing") {
		t.Fatalf("got %v", err)
	}
	if _, err := Check(mustParse(t, two), Apply, Expect{Boxes: []string{"spoke"}}); err == nil || !strings.Contains(err.Error(), "box hub is none of the product's") {
		t.Fatalf("got %v", err)
	}
	// A destroy plan has no boxes to check.
	if _, err := Check(mustParse(t, []byte(`{"resource_changes": [], "output_changes": {}}`)), Destroy, Expect{}); err != nil {
		t.Fatal(err)
	}
}

// Rule 5: a power plan changes the boxes' servers alone, in place (and the sealed resources).
func TestAPowerPlanChangesOnlyItsServers(t *testing.T) {
	server := rc("module.hub.cloud_server.vm", "cloud_server", "update")
	sealed := rc("terraform_data.admin_password", "terraform_data", "update")
	kept := rc("module.hub.stowage_vm_install.vm", "stowage_vm_install", "no-op")
	if _, err := Check(mustParse(t, planJSON(server+","+sealed+","+kept, `{"hub": `+box+`}`, `{}`)), Power, Expect{Sealed: []string{"terraform_data.admin_password"}}); err != nil {
		t.Fatal(err)
	}
	for want, res := range map[string]string{
		"update module.hub.firewall":        server + "," + rc("module.hub.firewall", "cloud_firewall", "update"),
		"delete,create module.hub.cloud_se": rc("module.hub.cloud_server.vm", "cloud_server", "delete", "create"),
		"update terraform_data.admin":       server + "," + sealed,
	} {
		_, err := Check(mustParse(t, planJSON(res, `{"hub": `+box+`}`, `{}`)), Power, Expect{})
		if err == nil || !strings.Contains(err.Error(), want) || !strings.Contains(err.Error(), "rule 5") {
			t.Errorf("%s: got %v", want, err)
		}
	}
}

// installChange is a stowage_vm_install's change at address, with its before, after and
// after_unknown.
func installChange(address, action, before, after, unknown string) string {
	return `{"mode": "managed", "address": "` + address + `", "type": "stowage_vm_install", "change": {"actions": ["` + action +
		`"], "before": ` + before + `, "after": ` + after + `, "after_unknown": ` + unknown + `}}`
}

// Rule 5: a box's install may record the power in the same plan — updated in place, its power
// alone changed, nothing unknown — and nothing else of it.
func TestAPowerPlanMayChangeAnInstallsPowerAlone(t *testing.T) {
	server := rc("module.hub.cloud_server.vm", "cloud_server", "update")
	inst := "module.hub.stowage_vm_install.vm"
	on := `{"host": "192.0.2.10", "power": "on", "vm": {"user": "ops"}}`
	off := `{"vm": {"user":"ops"}, "power": "off", "host": "192.0.2.10"}`
	if _, err := Check(mustParse(t, planJSON(server+","+installChange(inst, "update", on, off, `{}`), `{"hub": `+box+`}`, `{}`)), Power, Expect{}); err != nil {
		t.Fatal(err)
	}
	if _, err := Check(mustParse(t, powerPlanJSON("on", server+","+installChange(inst, "update", off, on, `{"vm": {"user": false}, "tags": [false]}`), `{"hub": `+box+`}`, `{}`)), Power, Expect{}); err != nil {
		t.Fatalf("on again, false leaves in after_unknown: %v", err)
	}
	// The install records the power the plan was made with, none other.
	for _, power := range []string{"on", ""} {
		if _, err := Check(mustParse(t, powerPlanJSON(power, server+","+installChange(inst, "update", on, off, `{}`), `{"hub": `+box+`}`, `{}`)), Power, Expect{}); err == nil || !strings.Contains(err.Error(), "rule 5") {
			t.Errorf("power %q planned, off recorded: got %v", power, err)
		}
	}
	for name, change := range map[string]string{
		"another attribute":    installChange(inst, "update", on, `{"host": "192.0.2.11", "power": "off", "vm": {"user": "ops"}}`, `{}`),
		"a nested attribute":   installChange(inst, "update", on, `{"host": "192.0.2.10", "power": "off", "vm": {"user": "root"}}`, `{}`),
		"an attribute added":   installChange(inst, "update", on, `{"host": "192.0.2.10", "power": "off", "vm": {"user": "ops"}, "tls": "internal"}`, `{}`),
		"an unknown":           installChange(inst, "update", on, off, `{"status": true}`),
		"no power change":      installChange(inst, "update", on, on, `{}`),
		"a nested unknown":     installChange(inst, "update", on, off, `{"vm": {"user": true}}`),
		"an unknown in a list": installChange(inst, "update", on, off, `{"tags": [false, true]}`),
		"a large number":       installChange(inst, "update", `{"power": "on", "size": 9007199254740993}`, `{"power": "off", "size": 9007199254740992}`, `{}`),
		"a replace":            installChange(inst, "delete\",\"create", on, off, `{}`),
		"no before":            installChange(inst, "update", `null`, `{"power": "off"}`, `{}`),
	} {
		_, err := Check(mustParse(t, planJSON(server+","+change, `{"hub": `+box+`}`, `{}`)), Power, Expect{})
		if err == nil || !strings.Contains(err.Error(), "rule 5") {
			t.Errorf("%s: got %v", name, err)
		}
	}
	// An install in no box's remake is refused before (rule 4).
	other := installChange("module.other.stowage_vm_install.vm", "update", on, off, `{}`)
	if _, err := Check(mustParse(t, planJSON(server+","+other, `{"hub": `+box+`}`, `{}`)), Power, Expect{}); err == nil || !strings.Contains(err.Error(), "rule 4") {
		t.Errorf("outside remake: got %v", err)
	}
}

// Rule 7: a restore replaces what remake names and destroys nothing else (the reserved address,
// its record).
func TestARestorePlanDestroysNothingOutsideRemake(t *testing.T) {
	replace := rc("module.hub.cloud_server.vm", "cloud_server", "delete", "create") + "," +
		rc("module.hub.stowage_vm_install.vm", "stowage_vm_install", "create", "delete") + "," +
		rc("module.hub.cloud_ip.vm", "cloud_ip", "update")
	if _, err := Check(mustParse(t, planJSON(replace, `{"hub": `+box+`}`, `{}`)), Restore, Expect{Replace: []string{"module.hub.cloud_server.vm", "module.hub.stowage_vm_install.vm"}}); err != nil {
		t.Fatal(err)
	}
	for _, extra := range []string{
		rc("module.hub.cloud_ip.vm", "cloud_ip", "delete", "create"),
		rc("module.hub.dns_record.vm", "dns_record", "delete"),
		rc("module.hub.dns_record.vm", "dns_record", "forget"),
	} {
		_, err := Check(mustParse(t, planJSON(replace+","+extra, `{"hub": `+box+`}`, `{}`)), Restore, Expect{Replace: []string{"module.hub.cloud_server.vm", "module.hub.stowage_vm_install.vm"}})
		if err == nil || !strings.Contains(err.Error(), "rule 7") {
			t.Errorf("%s: got %v", extra, err)
		}
	}
}

// A box's names are read one by one: one unknown until applied, or null, is none yet; an empty
// one is none, and never collides with another unit's empty one.
func TestABoxsNamesAreReadOneByOne(t *testing.T) {
	names := strings.Replace(box, `"names": ["hub.acme.example"]`, `"names": ["hub.acme.example", null, "", null]`, 1)
	p := mustParse(t, planJSON("", `{"hub": `+names+`}`, `{"hub": {"names": [false, true, false, false]}}`))
	boxes, err := Check(p, Apply, Expect{})
	if err != nil {
		t.Fatal(err)
	}
	if got := boxes["hub"].Names; len(got) != 1 || got[0] != "hub.acme.example" {
		t.Fatalf("%q", got)
	}
	if err := Disjoint(map[string]map[string]Box{"a": {"x": {Names: []string{""}}}, "b": {"y": {Names: []string{""}}}}, nil); err != nil {
		t.Fatalf("empty names collided: %v", err)
	}
	bad := strings.Replace(box, `"names": ["hub.acme.example"]`, `"names": ["a", 3]`, 1)
	if _, err := Check(mustParse(t, planJSON("", `{"hub": `+bad+`}`, `{}`)), Apply, Expect{}); err == nil {
		t.Fatal("a name that is not text taken")
	}
}

// Rule 10: different units' boxes never share a name, nor their cloud resources of one type.
func TestUnitsNamesAreDisjoint(t *testing.T) {
	a := map[string]Box{"hub": {Names: []string{"hub.acme.example", "hub2.acme.example"}}, "spoke": {Names: []string{"hub2.acme.example"}}}
	b := map[string]Box{"ai": {Names: []string{"ai.acme.example"}}}
	if err := Disjoint(map[string]map[string]Box{"base": a, "ai": b}, nil); err != nil {
		t.Fatalf("a unit's own boxes may share a name: %v", err)
	}
	c := map[string]Box{"edge": {Names: []string{"hub.acme.example"}}}
	err := Disjoint(map[string]map[string]Box{"base": a, "relay.r1": c}, nil)
	if err == nil || !strings.Contains(err.Error(), "hub.acme.example") || !strings.Contains(err.Error(), "relay.r1") {
		t.Fatalf("got %v", err)
	}
	p := mustParse(t, []byte(`{"resource_changes": [
	  {"mode":"managed","type":"cloud_server","address":"module.vm.cloud_server.vm","change":{"actions":["create"],"after":{"name":"acme"}}},
	  {"mode":"managed","type":"cloud_ip","address":"module.vm.cloud_ip.vm","change":{"actions":["create"],"after":{"name":"acme"}}},
	  {"mode":"managed","type":"cloud_server","address":"module.old.cloud_server.vm","change":{"actions":["delete"],"after":null}}
	]}`))
	q := mustParse(t, []byte(`{"resource_changes": [
	  {"mode":"managed","type":"cloud_server","address":"module.vm.cloud_server.vm","change":{"actions":["create"],"after":{"name":"acme-ai"}}},
	  {"mode":"managed","type":"cloud_ip","address":"module.vm.cloud_ip.vm","change":{"actions":["create"],"after":{"name":"acme"}}}
	]}`))
	if n := p.Names(); len(n) != 2 {
		t.Fatalf("%v", n)
	}
	err = Disjoint(nil, map[string]map[[2]string]string{"gateway": p.Names(), "ai": q.Names()})
	if err == nil || !strings.Contains(err.Error(), `cloud_ip "acme"`) || strings.Contains(err.Error(), "cloud_server") {
		t.Fatalf("got %v", err)
	}
}

// Rule 7 at a restore: the plan destroys what its -replace list names, and nothing else, even an
// address another box's remake holds.
func TestARestoreDestroysItsReplaceListAlone(t *testing.T) {
	two := `{"hub": ` + box + `, "edge": ` + strings.NewReplacer("module.hub", "module.edge", "192.0.2.10", "192.0.2.11", "hub.acme", "edge.acme").Replace(box) + `}`
	res := rc("module.hub.cloud_server.vm", "cloud_server", "delete", "create") + "," + rc("module.edge.cloud_server.vm", "cloud_server", "delete", "create")
	_, err := Check(mustParse(t, planJSON(res, two, `{}`)), Restore, Expect{Replace: []string{"module.hub.cloud_server.vm"}})
	if err == nil || !strings.Contains(err.Error(), "module.edge.cloud_server.vm") {
		t.Fatalf("got %v", err)
	}
	if _, err := Check(mustParse(t, planJSON(res, two, `{}`)), Restore, Expect{Replace: []string{"module.hub.cloud_server.vm", "module.edge.cloud_server.vm"}}); err != nil {
		t.Fatal(err)
	}
}

func upd(addr, before, after string) string {
	return `{"mode": "managed", "address": "` + addr + `", "type": "t", "change": {"actions": ["update"], "before": ` + before + `, "after": ` + after + `, "after_unknown": {}}}`
}

// A protection lift changes protections from true to false, in place, and nothing else.
func TestALiftChangesTheProtectionAlone(t *testing.T) {
	ok := mustParse(t, []byte(`{"resource_changes": [`+upd("a.install", `{"input": {"protected": true, "v": "1"}}`, `{"input": {"protected": false, "v": "1"}}`)+`]}`))
	if err := ok.LiftOnly(); err != nil {
		t.Fatal(err)
	}
	// A value the provider computes again (absent from after, unknown until applied) is no change
	// of the operator's.
	computed := `{"mode": "managed", "address": "a.install", "type": "t", "change": {"actions": ["update"],
	  "before": {"input": {"protected": true}, "output": {"protected": true}}, "after": {"input": {"protected": false}},
	  "after_unknown": {"output": true}}}`
	if err := mustParse(t, []byte(`{"resource_changes": [`+computed+`]}`)).LiftOnly(); err != nil {
		t.Fatal(err)
	}
	notMarked := strings.Replace(computed, `"after_unknown": {"output": true}`, `"after_unknown": {}`, 1)
	if err := mustParse(t, []byte(`{"resource_changes": [`+notMarked+`]}`)).LiftOnly(); err == nil {
		t.Fatal("a value dropped, not unknown, taken")
	}
	for want, res := range map[string]string{
		"input.v":                upd("a.install", `{"input": {"protected": true, "v": "1"}}`, `{"input": {"protected": false, "v": "2"}}`),
		"input.protected":        upd("a.install", `{"input": {"protected": false}}`, `{"input": {"protected": true}}`),
		"delete,create a.server": rc("a.server", "t", "delete", "create"),
		"create a.new":           rc("a.new", "t", "create"),
	} {
		err := mustParse(t, []byte(`{"resource_changes": [`+res+`]}`)).LiftOnly()
		if err == nil || !strings.Contains(err.Error(), want) {
			t.Errorf("%s: got %v", want, err)
		}
	}
}

// Rule 10: a unit's cloud resource names as its state holds them, child modules included.
func TestAStatesResourceNames(t *testing.T) {
	n, err := StateNames([]byte(`{"values": {"root_module": {"resources": [
	  {"address": "a.x", "mode": "managed", "type": "cloud_ip", "values": {"name": "acme"}},
	  {"address": "data.d", "mode": "data", "type": "cloud_ip", "values": {"name": "other"}}],
	  "child_modules": [{"resources": [{"address": "module.m.b", "mode": "managed", "type": "cloud_server", "values": {"name": "acme"}}]}]}}}`))
	if err != nil || len(n) != 2 || n[[2]string{"cloud_server", "acme"}] != "module.m.b" {
		t.Fatalf("%v %v", n, err)
	}
	if n, err := StateNames(nil); err != nil || len(n) != 0 {
		t.Fatalf("an empty state: %v %v", n, err)
	}
}

// What adopting keeps: an input the state gives that the plan takes away, gives another value, or
// knows only at the apply (a key, or the whole map) is named, key alone; a new one passes; another
// resource or action is not looked at.
func TestInputsKept(t *testing.T) {
	rc := func(addr, typ, action, before, after, unknown string) string {
		return `{"address":"` + addr + `","mode":"managed","type":"` + typ + `","change":{"actions":["` + action + `"],` +
			`"before":` + before + `,"after":` + after + `,"after_unknown":` + unknown + `}}`
	}
	in := func(kv string) string { return `{"power":"on","inputs":{` + kv + `}}` }
	p, err := Parse([]byte(`{"format_version":"1.2","resource_changes":[` + strings.Join([]string{
		rc("m.vm", "stowage_vm_install", "update", in(`"KEEP":"1","GONE":"x","EMPTY":"","BLANK":"","NONE":null,"LATER":"l","NULLED":"v"`), in(`"KEEP":"1","ADDED":"n","BLANK":"x","NONE":"y","NULLED":null`), `{"inputs":{"LATER":true}}`),
		rc("m.docker", "stowage_docker_install", "update", in(`"MAIL":"a@x"`), in(`"MAIL":"b@x"`), `{}`),
		rc("m.k8s", "stowage_kubernetes_install", "update", in(`"ALL":"v"`), `{"power":"on"}`, `{"inputs":true}`),
		rc("m.data", "terraform_data", "update", in(`"GONE":"x"`), in(``), `{}`),
		rc("m.made", "stowage_vm_install", "create", `null`, in(`"X":"1"`), `{}`),
	}, ",") + `]}`))
	if err != nil {
		t.Fatal(err)
	}
	taken, changed, later, err := p.InputsKept()
	if err != nil {
		t.Fatal(err)
	}
	str := func(l []Input) string {
		var s []string
		for _, i := range l {
			s = append(s, i.String())
		}
		return strings.Join(s, ",")
	}
	if str(taken) != "m.vm: GONE,m.vm: NULLED" || str(changed) != "m.docker: MAIL" || str(later) != "m.k8s: ALL,m.vm: LATER" {
		t.Fatalf("taken %v changed %v later %v", taken, changed, later)
	}
}
