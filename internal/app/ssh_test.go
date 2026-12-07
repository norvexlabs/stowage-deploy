package app

import (
	"context"
	"io"
	"strings"
	"testing"

	"github.com/norvexlabs/stowage-deploy/internal/model"
	"github.com/norvexlabs/stowage-deploy/internal/plan"
	"github.com/norvexlabs/stowage-deploy/internal/remote"
)

// shell is a remote.Shell that records each session and answers code.
type shell struct {
	code     int
	sessions []session
}

type session struct {
	t   remote.Target
	tty bool
	cmd []string
}

func (s *shell) Session(_ context.Context, t remote.Target, tty bool, cmd []string, _ io.Reader, _, _ io.Writer) (int, error) {
	s.sessions = append(s.sessions, session{t, tty, cmd})
	return s.code, nil
}

// ssh reaches a deployment's one made box with no box named, the box named otherwise (as check names
// it), with the operator's key and the host key its unit's state pins; the command's status is its
// own; a unit powered off is refused, naming start. Several boxes made and none named, or a box the deployment does not have, is refused naming
// the boxes, and nothing is reached.
func TestSSHReachesTheBoxNamedWithItsPinnedKey(t *testing.T) {
	t.Parallel()
	fl := newFlows(t)
	ctx := context.Background()
	sh := &shell{code: 3}
	fl.a.Shell = sh
	if err := fl.a.Create(ctx, "solo", CreateOpts{Stack: "pair"}); err != nil {
		t.Fatal(err)
	}
	code, err := fl.a.SSH(ctx, "solo", "", true, []string{"uptime"}, nil, io.Discard, io.Discard)
	if err != nil || code != 3 || len(sh.sessions) != 1 {
		t.Fatalf("%d %v %+v", code, err, sh.sessions)
	}
	s := sh.sessions[0]
	if s.t.Address != "192.0.2.10" || s.t.User == "" || s.t.KeyFile != fl.a.SSHKey() || !strings.HasPrefix(s.t.HostKey, "192.0.2.10 ssh-ed25519 AAAA") || !s.tty || strings.Join(s.cmd, " ") != "uptime" {
		t.Fatalf("%+v", s)
	}
	if err := fl.a.Power(ctx, "solo", "off"); err != nil {
		t.Fatal(err)
	}
	for box, want := range map[string]string{
		"":        "solo has no box made and powered on: nothing to reach (its boxes: hub/hub (powered off); stowage-deploy start solo first)",
		"hub/hub": "solo/hub is powered off: stowage-deploy start solo first",
	} {
		if _, err := fl.a.SSH(ctx, "solo", box, true, nil, nil, io.Discard, io.Discard); err == nil || !strings.Contains(err.Error(), want) || len(sh.sessions) != 1 {
			t.Fatalf("%q: a powered-off box reached: %v", box, err)
		}
	}
	// A box named is looked for in its unit's state alone.
	fl.createPair("duo")
	mark := len(fl.units)
	if _, err := fl.a.SSH(ctx, "duo", "hub/hub", false, nil, nil, io.Discard, io.Discard); err != nil || len(sh.sessions) != 2 {
		t.Fatal(err)
	}
	if got := strings.Join(fl.openedSince(mark), ","); got != "hub" {
		t.Fatalf("units opened for hub/hub: %s", got)
	}
	sh.sessions = sh.sessions[:1]
	// A box named in a unit never made whole is refused at once: no unit's state is read.
	d := fl.dep("duo")
	d.Units["app"].Applied = false
	if err := fl.a.PutDeployment(ctx, d); err != nil {
		t.Fatal(err)
	}
	mark = len(fl.units)
	if _, err := fl.a.SSH(ctx, "duo", "app/app", false, nil, nil, io.Discard, io.Discard); err == nil || !strings.Contains(err.Error(), "duo/app was never made whole") || len(sh.sessions) != 1 {
		t.Fatalf("%v %+v", err, sh.sessions)
	}
	if got := fl.openedSince(mark); len(got) != 0 {
		t.Fatalf("units opened for a unit never made whole: %v", got)
	}
	if err := fl.createStaged("acme", nil); err != nil {
		t.Fatal(err)
	}
	for box, want := range map[string]string{
		"":          "acme has 2 boxes made and powered on: name one, stowage-deploy ssh acme <unit>[.<name>]/<box>: base/edge, base/hub",
		"base/nope": "acme has no box base/nope: name one as <unit>[.<name>]/<box>: base/edge, base/hub",
		"hub":       "acme has no box hub",
	} {
		if _, err := fl.a.SSH(ctx, "acme", box, false, nil, nil, io.Discard, io.Discard); err == nil || !strings.Contains(err.Error(), want) {
			t.Errorf("%q: %v, want %q", box, err, want)
		}
	}
	if len(sh.sessions) != 1 {
		t.Fatalf("a box reached after a refusal: %+v", sh.sessions[1:])
	}
	if _, err := fl.a.SSH(ctx, "acme", "base/hub", false, nil, nil, io.Discard, io.Discard); err != nil || len(sh.sessions) != 2 || sh.sessions[1].t.Address != "192.0.2.50" || sh.sessions[1].tty || sh.sessions[1].cmd != nil {
		t.Fatalf("%v %+v", err, sh.sessions)
	}
}

// A box chosen that cannot be reached is refused, naming why: reserved, its unit powered off, its
// root giving no address, user or host key that can be pinned; with no box named, the one
// box made and powered on is reached, and none is refused, naming the boxes.
func TestSSHRefusesABoxItCannotReach(t *testing.T) {
	t.Parallel()
	ok := plan.Box{Made: true, Address: "192.0.2.10", User: "ops", HostKeyLine: "192.0.2.10 ssh-ed25519 AAAA"}
	noKey := ok
	noKey.HostKeyLine = ""
	noAddr := ok
	noAddr.Address = ""
	noUser := ok
	noUser.User = ""
	badKey := ok
	badKey.HostKeyLine = "192.0.2.10 ssh-ed25519 AA,AA"
	all := []sshBox{
		{name: "hub/hub", box: ok},
		{name: "edge/edge", box: plan.Box{Address: "192.0.2.11"}},
		{name: "app/app", box: ok, off: true},
		{name: "keyless/k", box: noKey},
		{name: "addressless/a", box: noAddr},
		{name: "userless.x/u", box: noUser},
		{name: "badkey/b", box: badKey},
	}
	if b, err := pickBox("acme", "hub/hub", all); err != nil || b.name != "hub/hub" {
		t.Fatalf("%+v %v", b, err)
	}
	for box, want := range map[string]string{
		"edge/edge":     "acme/edge/edge is reserved, not made",
		"app/app":       "acme/app is powered off: stowage-deploy start acme first",
		"keyless/k":     "acme/keyless/k: its unit's root gives this made box no address, user or host key",
		"addressless/a": "acme/addressless/a: its unit's root gives this made box no address, user or host key",
		"userless.x/u":  "acme/userless.x/u: its unit's root gives this made box no address, user or host key (one known_hosts line) in its `boxes` output, which contract rule 4 requires: the product's root is to fix (stowage-deploy tf acme userless x output boxes shows what it gives)",
		"badkey/b":      "acme/badkey/b: its unit's root gives this made box no address, user or host key (one known_hosts line)",
	} {
		if _, err := pickBox("acme", box, all); err == nil || !strings.Contains(err.Error(), want) {
			t.Errorf("%s: %v, want %q", box, err, want)
		}
	}
	if _, err := pickBox("acme", "", all[1:2]); err == nil || !strings.Contains(err.Error(), "acme has no box made: nothing to reach (its boxes: edge/edge (reserved))") {
		t.Fatalf("got %v", err)
	}
	if b, err := pickBox("acme", "", all[:3]); err != nil || b.name != "hub/hub" {
		t.Fatalf("the one box made and on beside a reserved and a powered-off one: %+v %v", b, err)
	}
	if _, err := pickBox("acme", "", all[1:3]); err == nil || !strings.Contains(err.Error(), "acme has no box made and powered on: nothing to reach (its boxes: edge/edge (reserved), app/app (powered off); stowage-deploy start acme first)") {
		t.Fatalf("got %v", err)
	}
}

// A unit never made whole is refused naming the run that takes it up and its remove: an instance's
// add, an optional unit's create or add, any other unit's create.
func TestSSHNamesTheRunThatTakesAUnitUp(t *testing.T) {
	t.Parallel()
	st := &model.Stack{Units: map[string]model.StackUnit{"hub": {}, "app": {Optional: true}, "node": {Repeated: true}}}
	for ref, want := range map[model.Ref]string{
		{Unit: "hub"}:              "acme/hub was never made whole: it has no box to reach (the same stowage-deploy create acme run again takes it up; or stowage-deploy remove acme)",
		{Unit: "app"}:              "acme/app was never made whole: it has no box to reach (the same stowage-deploy create acme run again (or the same add acme app, for a unit added after) takes it up; or stowage-deploy remove acme app)",
		{Unit: "node", Name: "n1"}: "acme/node.n1 was never made whole: it has no box to reach (the same stowage-deploy add acme node n1 run again takes it up; or stowage-deploy remove acme node n1)",
	} {
		if err := neverWhole("acme", st, ref); err == nil || err.Error() != want {
			t.Errorf("%s: %v\nwant %s", ref, err, want)
		}
	}
}
