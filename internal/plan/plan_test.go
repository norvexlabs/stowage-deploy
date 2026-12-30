package plan

import (
	"errors"
	"fmt"
	"slices"
	"strconv"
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

// Rule 5: a power plan changes the boxes' servers alone, in place.
func TestAPowerPlanChangesOnlyItsServers(t *testing.T) {
	server := rc("module.hub.cloud_server.vm", "cloud_server", "update")
	other := rc("terraform_data.admin_password", "terraform_data", "update")
	kept := rc("module.hub.stowage_vm_install.vm", "stowage_vm_install", "no-op")
	if _, err := Check(mustParse(t, planJSON(server+","+kept, `{"hub": `+box+`}`, `{}`)), Power, Expect{}); err != nil {
		t.Fatal(err)
	}
	for want, res := range map[string]string{
		"update module.hub.firewall":        server + "," + rc("module.hub.firewall", "cloud_firewall", "update"),
		"delete,create module.hub.cloud_se": rc("module.hub.cloud_server.vm", "cloud_server", "delete", "create"),
		"update terraform_data.admin":       server + "," + other,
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

// Rule 5: a seed may change its ctl_path alone in a power plan (the planning machine's installer),
// nothing else of it and nothing unknown; the same change of any other resource is refused.
func TestAPowerPlanMayMoveASeedsCtlPathAlone(t *testing.T) {
	server := rc("module.hub.cloud_server.vm", "cloud_server", "update")
	seed := func(typ, before, after, unknown string) string {
		return `{"mode": "managed", "address": "module.hub.module.core[0].` + typ + `.vm", "type": "` + typ + `", "change": {"actions": ["update"], "before": ` + before + `, "after": ` + after + `, "after_unknown": ` + unknown + `}}`
	}
	a := `{"ctl_path": "/home/a/.cache/x/notes-stow", "user": "ops"}`
	b := `{"user": "ops", "ctl_path": "/home/b/.cache/x/notes-stow"}`
	if _, err := Check(mustParse(t, planJSON(server+","+seed("stowage_vm_seed", a, b, `{}`), `{"hub": `+box+`}`, `{}`)), Power, Expect{}); err != nil {
		t.Fatal(err)
	}
	for name, change := range map[string]string{
		"another attribute":  seed("stowage_vm_seed", a, `{"user": "root", "ctl_path": "/home/b/.cache/x/notes-stow"}`, `{}`),
		"an unknown":         seed("stowage_vm_seed", a, b, `{"user_data": true}`),
		"no ctl_path change": seed("stowage_vm_seed", a, a, `{}`),
		"another type":       seed("terraform_data", a, b, `{}`),
	} {
		_, err := Check(mustParse(t, planJSON(server+","+change, `{"hub": `+box+`}`, `{}`)), Power, Expect{})
		if err == nil || !strings.Contains(err.Error(), "rule 5") {
			t.Errorf("%s: got %v", name, err)
		}
	}
}

// Rule 5: the paths of the planning machine a state keeps move in a power plan, each to the plan's
// own variable, nothing else with them: the install's private_key_file (with its power or alone),
// and the disk directory's terraform_data input (its output unknown until applied) when a box's
// remake names it. Another value, another attribute, a key taken away, an unknown elsewhere, a
// plan without the variable, or a terraform_data outside the boxes' remake is refused.
func TestAPowerPlanMayMoveThePlanningMachinesPaths(t *testing.T) {
	server := rc("module.hub.cloud_server.vm", "cloud_server", "update")
	inst := "module.hub.stowage_vm_install.vm"
	disk := "module.hub.module.core[0].terraform_data.disk_dir[0]"
	vars := `"variables": {"power": {"value": "off"}, "ssh_key_file": {"value": "~/.ssh/k"}, "disk_dir": {"value": "~/ops/.cache/disks"}}, `
	noKey := `"variables": {"power": {"value": "off"}, "disk_dir": {"value": "~/ops/.cache/disks"}}, `
	boxWith := strings.Replace(box, `"module.hub.stowage_vm_seed.vm"]`, `"module.hub.stowage_vm_seed.vm", "`+disk+`"]`, 1)
	plan := func(vars, change string) []byte {
		return []byte(`{` + vars + `"resource_changes": [` + server + "," + change + `], "output_changes": {"boxes": {"actions": ["update"], "after": {"hub": ` + boxWith + `}, "after_unknown": {}}}}`)
	}
	data := func(address, before, after, unknown string) string {
		return `{"mode": "managed", "address": "` + address + `", "type": "terraform_data", "change": {"actions": ["update"], "before": ` + before + `, "after": ` + after + `, "after_unknown": ` + unknown + `}}`
	}
	// The provider's flattened VM install: power and private_key_file at the top, beside host and user.
	old := `{"host": "192.0.2.10", "user": "ops", "power": "on", "private_key_file": "/home/alice/.ssh/k"}`
	moved := `{"host": "192.0.2.10", "user": "ops", "power": "off", "private_key_file": "~/.ssh/k"}`
	dirOld := `{"input": "/home/alice/ops/.cache/disks", "output": "/home/alice/ops/.cache/disks", "id": "x"}`
	dirNew := `{"input": "~/ops/.cache/disks", "id": "x"}`
	for name, change := range map[string]string{
		"key and power": installChange(inst, "update", old, moved, `{}`),
		"key alone":     installChange(inst, "update", strings.Replace(old, `"on"`, `"off"`, 1), moved, `{}`),
		"key to null":   installChange(inst, "update", old, `{"host": "192.0.2.10", "user": "ops", "power": "off", "private_key_file": null}`, `{}`),
		"disk_dir":      data(disk, dirOld, dirNew, `{"output": true}`),
	} {
		if _, err := Check(mustParse(t, plan(vars, change)), Power, Expect{}); err != nil {
			t.Errorf("%s: %v", name, err)
		}
	}
	for name, c := range map[string][2]string{
		"another key":           {vars, installChange(inst, "update", old, strings.Replace(moved, "~/.ssh/k", "~/.ssh/other", 1), `{}`)},
		"key and user":          {vars, installChange(inst, "update", old, strings.Replace(moved, `"ops"`, `"root"`, 1), `{}`)},
		"key, a new unknown":    {vars, installChange(inst, "update", old, moved, `{"status": true}`)},
		"key to null and user":  {vars, installChange(inst, "update", old, `{"host": "192.0.2.10", "user": "root", "power": "off", "private_key_file": null}`, `{}`)},
		"key taken away":        {vars, installChange(inst, "update", old, `{"host": "192.0.2.10", "user": "ops", "power": "off"}`, `{}`)},
		"key to null, no var":   {noKey, installChange(inst, "update", old, `{"host": "192.0.2.10", "user": "ops", "power": "off", "private_key_file": null}`, `{}`)},
		"key to null, null var": {`"variables": {"power": {"value": "off"}, "ssh_key_file": {"value": null}}, `, installChange(inst, "update", old, `{"host": "192.0.2.10", "user": "ops", "power": "off", "private_key_file": null}`, `{}`)},
		"dir to null, null var": {`"variables": {"power": {"value": "off"}, "disk_dir": {"value": null}}, `, data(disk, dirOld, `{"input": null, "id": "x"}`, `{"output": true}`)},
		"no ssh_key_file var":   {noKey, installChange(inst, "update", old, moved, `{}`)},
		"another dir":           {vars, data(disk, dirOld, `{"input": "~/elsewhere", "id": "x"}`, `{"output": true}`)},
		"dir and id":            {vars, data(disk, dirOld, `{"input": "~/ops/.cache/disks", "id": "y"}`, `{"output": true}`)},
		"dir, id unknown":       {vars, data(disk, dirOld, `{"input": "~/ops/.cache/disks"}`, `{"output": true, "id": true}`)},
		"no disk_dir var":       {`"variables": {"power": {"value": "off"}}, `, data(disk, dirOld, dirNew, `{"output": true}`)},
		"output alone":          {vars, data(disk, dirOld, `{"input": "/home/alice/ops/.cache/disks", "id": "x"}`, `{"output": true}`)},
		"not a box's":           {vars, data("terraform_data.marker", dirOld, dirNew, `{"output": true}`)},
	} {
		if _, err := Check(mustParse(t, plan(c[0], c[1])), Power, Expect{}); err == nil || !strings.Contains(err.Error(), "rule 5") {
			t.Errorf("%s: got %v", name, err)
		}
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
	ok := mustParse(t, []byte(`{"resource_changes": [`+upd("a.install", `{"input": {"deletion_protection": true, "v": "1"}}`, `{"input": {"deletion_protection": false, "v": "1"}}`)+`]}`))
	if err := ok.LiftOnly(); err != nil {
		t.Fatal(err)
	}
	// A value the provider computes again (absent from after, unknown until applied) is no change
	// of the operator's.
	computed := `{"mode": "managed", "address": "a.install", "type": "t", "change": {"actions": ["update"],
	  "before": {"input": {"deletion_protection": true}, "output": {"deletion_protection": true}}, "after": {"input": {"deletion_protection": false}},
	  "after_unknown": {"output": true}}}`
	if err := mustParse(t, []byte(`{"resource_changes": [`+computed+`]}`)).LiftOnly(); err != nil {
		t.Fatal(err)
	}
	notMarked := strings.Replace(computed, `"after_unknown": {"output": true}`, `"after_unknown": {}`, 1)
	if err := mustParse(t, []byte(`{"resource_changes": [`+notMarked+`]}`)).LiftOnly(); err == nil {
		t.Fatal("a value dropped, not unknown, taken")
	}
	for want, res := range map[string]string{
		"input.v":                   upd("a.install", `{"input": {"deletion_protection": true, "v": "1"}}`, `{"input": {"deletion_protection": false, "v": "2"}}`),
		"input.deletion_protection": upd("a.install", `{"input": {"deletion_protection": false}}`, `{"input": {"deletion_protection": true}}`),
		"input.protected":           upd("a.install", `{"input": {"protected": true}}`, `{"input": {"protected": false}}`),
		"triggers[0]":               upd("a.probe", `{"triggers": [true]}`, `{"triggers": [false]}`),
		"delete,create a.server":    rc("a.server", "t", "delete", "create"),
		"create a.new":              rc("a.new", "t", "create"),
	} {
		err := mustParse(t, []byte(`{"resource_changes": [`+res+`]}`)).LiftOnly()
		if err == nil || !strings.Contains(err.Error(), want) {
			t.Errorf("%s: got %v", want, err)
		}
	}
}

// change is a resource change of actions from before to after, its reason given (none when empty).
func change(address, reason, before, after string, actions ...string) string {
	return `{"mode": "managed", "address": "` + address + `", "type": "t", "action_reason": "` + reason + `", "change": {"actions": ["` +
		strings.Join(actions, `","`) + `"], "before": ` + before + `, "after": ` + after + `}}`
}

// What a remove's lift reads of its plan: Beyond is every change but an update turning
// deletion_protection off, each with its address; Protected the resources the state holds
// protected (a deletion_protection true at any depth) that the plan destroys or replaces, tainted
// or not, a deposed object's delete included (never taken for tainted), never one unprotected
// (another boolean, in an object or a list), nor one updated; Lifts the updates turning a
// deletion_protection off, never another boolean, nor a replacement.
func TestALiftReadsWhatItLiftsAndWhatItWouldDestroy(t *testing.T) {
	t.Parallel()
	on, off := `{"input": {"deletion_protection": true}}`, `{"input": {"deletion_protection": false}}`
	p := mustParse(t, []byte(`{"resource_changes": [`+strings.Join([]string{
		change("t.install", "", on, off, "update"),
		change("t.listed", "", `{"l": [{"deletion_protection": true}]}`, `{"l": [{"deletion_protection": false}]}`, "update"),
		change("t.other", "", `{"protected": true}`, `{"protected": false}`, "update"),
		change("t.tainted", "replace_because_tainted", on, off, "delete", "create"),
		change("t.replaced", "replace_because_cannot_update", on, off, "create", "delete"),
		change("t.orphan", "", on, `null`, "delete"),
		change("t.free", "", `{"triggers": [true]}`, `{"triggers": [false]}`, "delete", "create"),
		change("t.flag", "", `{"enabled": true}`, `{"enabled": false}`, "delete", "create"),
		`{"mode": "managed", "address": "t.install", "deposed": "0001", "type": "t", "change": {"actions": ["delete"], "before": ` + on + `, "after": null}}`,
		rc("t.new", "t", "create"),
	}, ",")+`]}`))
	var beyond []string
	for _, e := range p.Beyond() {
		beyond = append(beyond, e.Address)
	}
	if got := strings.Join(beyond, " "); got != "t.flag t.free t.install t.new t.orphan t.other t.replaced t.tainted" {
		t.Errorf("beyond %s", got)
	}
	var held []string
	for _, h := range p.Protected() {
		held = append(held, fmt.Sprintf("%s:%v:%s", h.Address, h.Tainted, h.What))
	}
	if got := strings.Join(held, " "); got != "t.install:false:delete t.install (deposed 0001) t.orphan:false:delete t.orphan t.replaced:false:create,delete t.replaced t.tainted:true:delete,create t.tainted" {
		t.Errorf("protected %s", got)
	}
	if got := strings.Join(p.Lifts(), " "); got != "t.install t.listed" {
		t.Errorf("lifts %s", got)
	}
}

// Makes is what a remove's targeted lift must not do, sorted by address: a create, a replacement
// either way round, a destroy, a forget (named as never destroyed); never an update in place, a
// no-op, a data source's read, nor a deposed object's delete. Beyond names a deposed object by its
// key; Protected takes a forget for no destroy, and a protected deposed object's delete for one.
func TestMakesIsWhatATargetedLiftMustNotDo(t *testing.T) {
	t.Parallel()
	on := `{"deletion_protection": true}`
	p := mustParse(t, []byte(`{"resource_changes": [`+strings.Join([]string{
		rc("t.new", "t", "create"), rc("t.cbd", "t", "create", "delete"), rc("t.repl", "t", "delete", "create"), rc("t.gone", "t", "delete"),
		rc("t.drift", "t", "update"), rc("t.same", "t", "no-op"),
		change("t.out", "", on, `null`, "forget"),
		`{"mode": "data", "address": "data.t.x", "type": "t", "change": {"actions": ["read"]}}`,
		`{"mode": "managed", "address": "t.drift", "deposed": "0001", "type": "t", "change": {"actions": ["delete"], "before": ` + on + `, "after": null}}`,
	}, ",")+`]}`))
	var makes []string
	for _, e := range p.Makes() {
		makes = append(makes, e.What)
	}
	if got := strings.Join(makes, "; "); got != "create,delete t.cbd; delete t.gone; create t.new; forget t.out (out of the state, never destroyed: delete by hand what it made); delete,create t.repl" {
		t.Errorf("makes %s", got)
	}
	var beyond []string
	for _, e := range p.Beyond() {
		beyond = append(beyond, e.What)
	}
	if !slices.Contains(beyond, "delete t.drift (deposed 0001)") {
		t.Errorf("beyond %v: the deposed object not named by its key", beyond)
	}
	if held := p.Protected(); len(held) != 1 || held[0].Address != "t.drift" || held[0].Deposed != "0001" || held[0].Tainted {
		t.Errorf("protected %v: a forget taken for a destroy, or the deposed object protected not taken", held)
	}
}

// A lift's other change is named by its first path in sorted order, whatever the map's order.
func TestALiftNamesItsFirstOtherChangeInOrder(t *testing.T) {
	t.Parallel()
	for range 50 {
		err := mustParse(t, []byte(`{"resource_changes": [`+upd("a.x", `{"a": 1, "b": 1, "c": 1, "d": 1}`, `{"a": 2, "b": 2, "c": 2, "d": 2}`)+`]}`)).LiftOnly()
		if err == nil || !strings.Contains(err.Error(), "update a.x (.a)") {
			t.Fatalf("got %v", err)
		}
	}
}

// Needing is the targets whose lift needs one of the extra changes: a target that is one, or whose
// prior state's depends_on names one by its address without instance keys (a quoted key may hold
// brackets), child modules included; none found, none.
func TestNeedingIsTheTargetsWhoseLiftNeedsTheExtra(t *testing.T) {
	t.Parallel()
	res := func(address string, deps ...string) string {
		d := `[]`
		if len(deps) > 0 {
			d = `["` + strings.Join(deps, `","`) + `"]`
		}
		return `{"address": "` + address + `", "mode": "managed", "type": "t", "depends_on": ` + d + `}`
	}
	p := mustParse(t, []byte(`{"resource_changes": [], "prior_state": {"values": {"root_module": {"resources": [`+strings.Join([]string{
		res("t.agent", "module.vm.t.server"), res("t.edge", "t.gate"), res("t.self"), res("t.other", "module.vm.t.server"),
	}, ",")+`], "child_modules": [{"resources": [`+res(`module.vm[\"a]b\"].t.install[0]`, "module.vm.t.server")+`]}]}}}}`))
	targets := []string{`module.vm["a]b"].t.install[0]`, "t.agent", "t.edge", "t.self"}
	extra := []Extra{{Address: `module.vm["a]b"].t.server[0]`}, {Address: "t.self"}}
	if got := strings.Join(p.Needing(targets, extra), " "); got != `module.vm["a]b"].t.install[0] t.agent t.self` {
		t.Fatalf("needing %s", got)
	}
	if got := p.Needing([]string{"t.edge"}, []Extra{{Address: "t.unknown"}}); len(got) != 0 {
		t.Fatalf("needing, none found: %v", got)
	}
	for addr, want := range map[string]string{
		`module.vm["a]b"].t.server[0]`: "module.vm.t.server",
		`t.x["q\"]"]`:                  "t.x",
		"t.plain":                      "t.plain",
	} {
		if got := configAddress(addr); got != want {
			t.Errorf("configAddress(%s) = %s, want %s", addr, got, want)
		}
	}
}

// A lift's plan may plan its boxes output unknown, or (planned again with -target) leave it out:
// no refusal, and no boxes, when it is targeted or does more than turn protections off; otherwise
// refused as an ordinary plan's. One it reads is checked as an ordinary plan's.
func TestALiftChecksTheBoxesItReads(t *testing.T) {
	t.Parallel()
	none := mustParse(t, []byte(`{"resource_changes": []}`))
	if boxes, err := Check(none, Lift, Expect{Target: []string{"a.x"}}); err != nil || boxes != nil {
		t.Fatalf("a targeted lift without its boxes output: %v, %v", boxes, err)
	}
	if _, err := Check(none, Lift, Expect{}); err == nil {
		t.Fatal("a lift doing nothing beyond the protection taken without its boxes output")
	}
	unknown := func(res string) *Plan { return mustParse(t, planJSON(res, `{"hub": {}}`, `{"hub": {"made": true}}`)) }
	if boxes, err := Check(unknown(rc("a.x", "t", "create")), Lift, Expect{}); err != nil || boxes != nil {
		t.Fatalf("a lift doing more, its box's made unknown: %v, %v", boxes, err)
	}
	if _, err := Check(unknown(upd("a.x", `{"deletion_protection": true}`, `{"deletion_protection": false}`)), Lift, Expect{}); err == nil || !strings.Contains(err.Error(), "boxes.hub.made is unknown until applied") {
		t.Fatalf("a lift doing nothing more, its box's made unknown: %v", err)
	}
	read := planJSON(rc("module.hub.stowage_vm_install.vm", "stowage_vm_install", "update"), `{"hub": `+box+`}`, `{}`)
	if boxes, err := Check(mustParse(t, read), Lift, Expect{Boxes: []string{"hub"}}); err != nil || len(boxes) != 1 {
		t.Fatalf("a lift whose boxes are read: %v, %v", boxes, err)
	}
	if _, err := Check(mustParse(t, read), Lift, Expect{Boxes: []string{"app"}}); err == nil || !strings.Contains(err.Error(), "box hub is none of the product's") {
		t.Fatalf("a lift's box none of the product's: %v", err)
	}
	stray := planJSON(rc("module.edge.stowage_vm_install.vm", "stowage_vm_install", "update"), `{"hub": `+box+`}`, `{}`)
	if _, err := Check(mustParse(t, stray), Lift, Expect{}); err == nil || !strings.Contains(err.Error(), "in no box's remake") {
		t.Fatalf("a lift's stray install: %v", err)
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

// step is a resource change of a step type in module mod (none when empty), named name.
func step(mod, typ, name, index string, actions ...string) string {
	addr := typ + "." + name + index
	if mod != "" {
		addr = mod + "." + addr
	}
	return `{"mode": "managed", "address": ` + fmt.Sprintf("%q", addr) + `, "module_address": ` + fmt.Sprintf("%q", mod) + `, "type": "` + typ + `", "name": "` + name +
		`", "change": {"actions": ["` + strings.Join(actions, `","`) + `"]}}`
}

// vmConfig is a root calling module vm, which declares terraform_data.keep and null_resource.ok,
// and declaring terraform_data.top itself.
const vmConfig = `"configuration": {"root_module": {"resources": [{"mode": "managed", "type": "terraform_data", "name": "top"}],
  "module_calls": {"vm": {"module": {"resources": [{"mode": "managed", "type": "terraform_data", "name": "keep"},
    {"mode": "managed", "type": "null_resource", "name": "ok"}, {"mode": "data", "type": "terraform_data", "name": "gone"}]}}}}}`

func undeclaredPlan(resources string) []byte {
	return []byte(`{` + vmConfig + `, "resource_changes": [` + resources + `], "output_changes": {"boxes": {"actions": ["update"], "after": {"hub": ` + box + `}, "after_unknown": {}}}}`)
}

// A destroy plan is refused when it destroys a step-type object whose resource the root no longer
// declares (a destroy-time step it may hold would not run); an ordinary apply drops it, and a
// restore's or a lift's plan is checked by their own rules.
func TestAPlanThatDropsADestroyStepIsRefused(t *testing.T) {
	const mod = `module.vm["a.b]"]`
	declared := step(mod, "terraform_data", "keep", "", "delete") + "," + step(mod, "null_resource", "ok", "[0]", "delete", "create") + "," +
		step("", "terraform_data", "top", "", "delete") + "," + rc("module.hub.cloud_server.vm", "cloud_server", "delete")
	if _, err := Check(mustParse(t, undeclaredPlan(declared)), Destroy, Expect{}); err != nil {
		t.Fatal(err)
	}
	{
		kind, e := Destroy, Expect{}
		for want, res := range map[string]string{
			mod + ".terraform_data.stop[0]":          step(mod, "terraform_data", "stop", "[0]", "delete"),
			mod + ".null_resource.gone":              step(mod, "null_resource", "gone", "", "delete"),
			"terraform_data.stop":                    step("", "terraform_data", "stop", "", "delete"),
			`module.old[1].terraform_data.keep`:      step("module.old[1]", "terraform_data", "keep", "", "delete"),
			`module.vm.module.x.terraform_data.keep`: step("module.vm.module.x", "terraform_data", "keep", "", "delete"),
			mod + ".terraform_data.gone":             step(mod, "terraform_data", "gone", "", "delete"),
		} {
			_, err := Check(mustParse(t, undeclaredPlan(declared+","+res)), kind, e)
			var und *Undeclared
			if !errors.As(err, &und) || !slices.Equal(und.Addresses, []string{want}) || !strings.Contains(err.Error(), want) {
				t.Errorf("%d %s: got %v", kind, want, err)
			}
		}
	}
	gone := step(mod, "terraform_data", "stop", "[0]", "delete")
	for _, kind := range []Kind{Apply, Lift, Restore} {
		var und *Undeclared
		if _, err := Check(mustParse(t, undeclaredPlan(gone)), kind, Expect{}); errors.As(err, &und) {
			t.Fatalf("%d: %v", kind, err)
		}
	}
	if _, err := Check(mustParse(t, undeclaredPlan(rc("module.vm.cloud_server.old", "cloud_server", "delete"))), Destroy, Expect{}); err != nil {
		t.Fatalf("a provider's own delete runs undeclared: %v", err)
	}
}

func TestModuleCallsReadsAModuleInstancesAddress(t *testing.T) {
	for addr, want := range map[string][]string{
		"":                              nil,
		"module.a":                      {"a"},
		`module.a["k.x]"].module.b[10]`: {"a", "b"},
		`module.a["q\"]."].module.b`:    {"a", "b"},
		"module.a-b_1.module.c":         {"a-b_1", "c"},
	} {
		if got, ok := moduleCalls(addr); !ok || !slices.Equal(got, want) {
			t.Errorf("%s: %q %v", addr, got, ok)
		}
	}
	for _, bad := range []string{"a", "module.", "module.a.", "module.a[]", "module.a[x]", `module.a["k]`, `module.a["k"`, "module.a[1", "module.a[1]x", "module.a..module.b", "module.[0]"} {
		if got, ok := moduleCalls(bad); ok {
			t.Errorf("%s: read as %q", bad, got)
		}
	}
}

// moduleCalls reads any address a module instance's names and keys spell, and never panics.
func FuzzModuleCalls(f *testing.F) {
	f.Add("a", "k", 0, true)
	f.Add("b", `q"]`, 3, false)
	f.Fuzz(func(t *testing.T, name, key string, n int, str bool) {
		moduleCalls(name + key) // no panic on any text
		if name == "" || strings.ContainsAny(name, ".[") {
			return
		}
		k := fmt.Sprintf("[%d]", n&0xffff)
		if str {
			k = "[" + strconv.Quote(key) + "]"
		}
		got, ok := moduleCalls("module." + name + k + ".module." + name)
		if !ok || !slices.Equal(got, []string{name, name}) {
			t.Fatalf("%q %q: %q %v", name, k, got, ok)
		}
	})
}
