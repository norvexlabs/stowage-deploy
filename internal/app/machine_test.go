package app

import (
	"context"
	"encoding/json"
	"errors"
	"github.com/norvexlabs/stowage-deploy/internal/model"
	"github.com/norvexlabs/stowage-deploy/internal/plan"
	"path/filepath"
	"reflect"
	"slices"
	"strings"
	"testing"

	"github.com/norvexlabs/stowage-deploy/internal/remote"
	"github.com/norvexlabs/stowage-deploy/internal/remote/fake"
	"github.com/norvexlabs/stowage-deploy/internal/stowagecli"
	"github.com/norvexlabs/stowage-deploy/internal/testutil"
)

// machineFiles are the Stowage machine objects stowage-deploy decodes (testdata/machine: Stowage's
// own, every field set, compared by test/stack-sync.sh), each with the type it reads it into and
// the keys that type reads which the object may lack: resolve's installer, which fetch does not
// print.
var machineFiles = map[string]struct {
	typ    any
	absent []string
}{
	"describe":      {typ: describe{}},
	"status-vm":     {typ: statusDoc{}},
	"kit-create":    {typ: kitAnswer{}},
	"resolve":       {typ: stowagecli.Release{}},
	"fetch":         {typ: stowagecli.Release{}, absent: []string{".installer", ".changelog"}},
	"updates":       {typ: updatesDoc{}},
	"resolve-after": {typ: stowagecli.List{}},
	"capabilities":  {typ: capabilitiesDoc{}},
}

// capabilitiesDoc is what stowagecli reads of `stowage capabilities --json`.
type capabilitiesDoc struct {
	Capabilities []string `json:"capabilities"`
}

// Every key stowage-deploy reads is one Stowage prints, with a value of the type it reads: a key
// renamed or retyped on either side fails here, not on an operator's run.
func TestMachineObjectsAsStowagePrintsThem(t *testing.T) {
	t.Parallel()
	for name, m := range machineFiles {
		b, err := testutil.Machine(name)
		if err != nil {
			t.Fatal(err)
		}
		if err := json.Unmarshal(b, reflect.New(reflect.TypeOf(m.typ)).Interface()); err != nil {
			t.Errorf("%s: %v", name, err)
			continue
		}
		var doc any
		if err := json.Unmarshal(b, &doc); err != nil {
			t.Fatal(err)
		}
		missing := testutil.Unprinted(reflect.TypeOf(m.typ), doc)
		for _, k := range missing {
			if !slices.Contains(m.absent, k) {
				t.Errorf("%s: stowage-deploy reads %s, which Stowage does not print", name, k)
			}
		}
		for _, k := range m.absent {
			if !slices.Contains(missing, k) {
				t.Errorf("%s: %s is listed absent and is printed (or not read): take it out of the list", name, k)
			}
		}
	}
	files, _ := filepath.Glob(filepath.Join("..", "..", "testdata", "machine", "*.json"))
	if len(files) == 0 {
		t.Fatal("no machine object")
	}
	for _, f := range files {
		if _, ok := machineFiles[strings.TrimSuffix(filepath.Base(f), ".json")]; !ok {
			t.Errorf("%s is read by no test: remove it, or name its type in machineFiles", f)
		}
	}
}

// The fake box answers as Stowage does: no key Stowage does not print, none of another kind.
func TestTheFakeBoxAnswersAsStowagePrints(t *testing.T) {
	t.Parallel()
	golden := func(name string) any {
		b, err := testutil.Machine(name)
		if err != nil {
			t.Fatal(err)
		}
		var v any
		if err := json.Unmarshal(b, &v); err != nil {
			t.Fatal(err)
		}
		return v
	}
	answer := func(r remote.Result, err error) any {
		if err != nil || r.Code != 0 {
			t.Fatalf("%+v %v", r, err)
		}
		var v any
		if err := json.Unmarshal(r.Stdout, &v); err != nil {
			t.Fatalf("%s: %v", r.Stdout, err)
		}
		return v
	}
	f := fake.New()
	b := f.Add("192.0.2.10", "alpha")
	b.Describe = fake.Describe("alpha", "alpha", fake.Handoff{Name: "join", For: "spoke", Instance: "name", Ask: []string{"site", "token!"}, Check: true})
	b.Status = fake.Status("2026.12.3")
	tg := remote.Target{Address: "192.0.2.10", HostKey: "x ssh-ed25519 AAAA"}
	ctx := context.Background()
	for name, got := range map[string]any{
		"describe":   answer(f.Run(ctx, tg, "sudo alpha-stow describe --json", nil)),
		"status-vm":  answer(f.Run(ctx, tg, "sudo alpha-stow status --json", nil)),
		"kit-create": answer(f.Run(ctx, tg, "sudo alpha-stow kit create join --json", []byte(`{}`))),
		"updates":    answer(f.Run(ctx, tg, "sudo alpha-stow updates --version 2026.12.4 --channel stable --json", nil)),
	} {
		if x := testutil.Extra(got, golden(name)); len(x) > 0 {
			t.Errorf("%s: the fake prints what Stowage does not: %v", name, x)
		}
	}
	// kit check's verdict lines, as Stowage prints them (its kitcli).
	for code, want := range map[int]string{0: "join r1: proven\n", 1: "join r1: not proven (its check, or starting it, exited 1)\n", 2: "join r1: unknown\n"} {
		b.KitCheck["join"] = code
		r, _ := f.Run(ctx, tg, "sudo alpha-stow kit check join r1", nil)
		if string(r.Stdout) != want || r.Code != code {
			t.Errorf("%d: %+v", code, r)
		}
	}
}

// kit check's verdict counts only with the line it prints for that handoff and instance: sudo or ssh
// failing exit 1 too, which is no answer, never not proven.
func TestAKitCheckVerdictNeedsItsLine(t *testing.T) {
	t.Parallel()
	for _, c := range []struct {
		r    remote.Result
		err  error
		want string
	}{
		{remote.Result{Stdout: []byte("join r1: proven\n")}, nil, "proven"},
		{remote.Result{Code: 1, Stdout: []byte("join r1: not proven (its check, or starting it, exited 4)\n")}, nil, "not proven"},
		{remote.Result{Code: 1, Stderr: "sudo: a password is required"}, nil, "kit check exited 1 without its verdict: sudo: a password is required"},
		{remote.Result{Code: 0}, nil, "kit check exited 0 without its verdict: "},
		{remote.Result{Code: 0, Stdout: []byte("join r2: proven\n")}, nil, "kit check exited 0 without its verdict: "},
		{remote.Result{Code: 1, Stdout: []byte("join r1: proven\n")}, nil, "kit check exited 1 without its verdict: "},
		{remote.Result{Code: 2, Stdout: []byte("join r1: unknown\n")}, nil, "kit check exited 2"},
		{remote.Result{}, remote.ErrUnreachable, remote.ErrUnreachable.Error()},
	} {
		if got := kitVerdict(c.r, c.err, "join", "r1"); got != c.want {
			t.Errorf("%+v %v: %q, want %q", c.r, c.err, got, c.want)
		}
	}
}

// An upgrade's order is the box's installer's: its updates --json answer decides, read with
// Stowage's reason, never "moves back" for another one; a box at the pin's release passes.
func TestTheOrderIsTheInstallersWithItsReason(t *testing.T) {
	t.Parallel()
	f := fake.New()
	box := f.Add("192.0.2.10", "alpha")
	a := &App{Remote: f, Env: map[string]string{}}
	b := plan.Box{Made: true, Address: "192.0.2.10", User: "ops", HostKeyLine: "x ssh-ed25519 AAAA", ShortName: "alpha"}
	const cmd = "sudo alpha-stow updates --version 2.0 --channel stable --json"
	pin := &model.Pin{Version: "2.0", Revision: 2, Channel: "stable"}
	for answer, want := range map[string]string{
		`{"current":{"version":"2.0","revision":2},"target":{"version":"2.0","revision":2},"available":false}`:                         "",
		`{"current":{"version":"2.0","revision":1},"target":{"version":"2.0","revision":2},"available":true}`:                          "",
		`{"current":{"version":"2.0","revision":3},"target":{"version":"2.0","revision":3},"available":false}`:                         "2.0 on stable is no upgrade of 2.0 revision 3",
		`{"current":{"version":"1.0","revision":1},"target":{"version":"2.0","revision":3},"available":true}`:                          "the latest revision of 2.0 on stable is 3, the pin's 2",
		`{"current":{"version":"1.0","revision":1},"target":{"version":"2.0","revision":2},"available":true}`:                          "",
		`{"current":{"version":"3.0","revision":1},"target":{"version":"2.0","revision":2},"available":false}`:                         "2.0 on stable is no upgrade of 3.0 revision 1, the release it runs",
		`{"current":{"version":"1.0","revision":1},"target":{"version":"2.0","revision":2},"available":false,"follows":"beta"}`:        "it follows the channel beta, the pin is on stable: pin the version from beta",
		`{"current":{"version":"1.0","revision":1},"target":{"version":"2.0","revision":2},"available":false,"no_installer":true}`:     "published without the installer",
		`{"current":{"version":"1.0","revision":1},"target":{"version":"2.0","revision":2},"available":false,"left_by_rollback":true}`: "it went back from 2.0 on stable (a rollback)",
		`{"current":{"version":"1.0","revision":1},"target":{"version":"2.1","revision":1},"available":true}`:                          "answered 2.1",
	} {
		box.Commands[cmd] = remote.Result{Stdout: []byte(answer)}
		if err := a.comesAfter(context.Background(), b, pin); (want == "") != (err == nil) || (err != nil && !strings.Contains(err.Error(), want)) {
			t.Errorf("%s: %v", answer, err)
		}
	}
	// The release a VM's install runs, when it is not its OS's, is the one the box runs; a release
	// Stowage cannot order is refused, naming why.
	for answer, want := range map[string]string{
		`{"current":{"version":"2.0","revision":2},"installed":{"version":"3.0","revision":1},"target":{"version":"2.0","revision":2},"available":false}`: "2.0 on stable is no upgrade of 3.0 revision 1",
		`{"current":{"version":"1.0","revision":1},"installed":{"version":"2.0","revision":2},"target":{"version":"2.0","revision":2},"available":false}`: "",
		`{"current":{"version":"1.0","revision":1},"target":{"version":"2.0","revision":2},"available":true,"needs_unordered":true}`:                      "2.0 orders its versions with its own command",
	} {
		box.Commands[cmd] = remote.Result{Stdout: []byte(answer)}
		if err := a.comesAfter(context.Background(), b, pin); (want == "") != (err == nil) || (err != nil && !strings.Contains(err.Error(), want)) {
			t.Errorf("%s: %v", answer, err)
		}
	}
	box.Commands[cmd] = remote.Result{Code: 1, Stderr: "Error: unknown flag: --json"}
	if err := a.comesAfter(context.Background(), b, pin); err == nil || !strings.Contains(err.Error(), "an installer too old for stowage-deploy") {
		t.Errorf("got %v", err)
	}
	box.Commands[cmd] = remote.Result{Stdout: []byte("2.0 comes after 1.0\n")}
	if err := a.comesAfter(context.Background(), b, pin); err == nil || !strings.Contains(err.Error(), "its answer is no updates object") {
		t.Errorf("got %v", err)
	}
	if err := a.comesAfter(context.Background(), plan.Box{Address: "192.0.2.99", HostKeyLine: "x ssh-ed25519 AAAA", ShortName: "alpha"}, pin); !errors.Is(err, remote.ErrUnreachable) {
		t.Errorf("an unreachable box: %v", err)
	}
	box.Commands[cmd] = remote.Result{Code: 1, Stderr: "registry not read"}
	if err := a.comesAfter(context.Background(), b, pin); err == nil || !strings.Contains(err.Error(), "exited 1: registry not read") {
		t.Errorf("got %v", err)
	}
}
