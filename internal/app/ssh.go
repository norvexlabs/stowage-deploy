package app

import (
	"context"
	"fmt"
	"io"
	"strings"

	"github.com/norvexlabs/stowage-deploy/internal/model"
	"github.com/norvexlabs/stowage-deploy/internal/plan"
	"github.com/norvexlabs/stowage-deploy/internal/remote"
	"github.com/norvexlabs/stowage-deploy/internal/tofu"
)

// sshBox is one box of a deployment as ssh names it: <unit>[.<name>]/<box>, as check does.
type sshBox struct {
	name string
	box  plan.Box
	off  bool
}

// SSH opens the operator's session on one of a deployment's boxes (box "": its one made box powered on), or
// runs cmd there, with the trust every run has: SSH_KEY_FILE, and the box's host key pinned from its
// unit's state. It returns the remote command's exit status. It reads the states alone, as show and
// check do, so it takes no lock: a session never holds the deployment from another run.
func (a *App) SSH(ctx context.Context, slug, box string, tty bool, cmd []string, stdin io.Reader, stdout, stderr io.Writer) (int, error) {
	dep, err := a.Deployment(ctx, slug)
	if err != nil {
		return 0, err
	}
	stack, err := a.Stack(dep.Stack)
	if err != nil {
		return 0, err
	}
	if err := tofu.Look(); err != nil {
		return 0, err
	}
	r := a.newRun(ctx, dep, stack)
	defer r.close()
	refs, err := r.refs(false)
	if err != nil {
		return 0, err
	}
	gather := func(refs []model.Ref) ([]sshBox, error) {
		var all []sshBox
		for _, ref := range refs {
			inst, _ := dep.Get(ref)
			if !inst.Applied {
				continue // no box to reach
			}
			boxes, _, err := r.boxes(ref)
			if err != nil {
				return nil, err
			}
			off := inst.Settings["power"] == "off"
			for _, n := range sortedBoxes(boxes) {
				all = append(all, sshBox{name: ref.String() + "/" + n, box: boxes[n], off: off})
			}
		}
		return all, nil
	}
	// A box named is looked for in its unit's state alone; every unit's is read only to pick the
	// one box, or to name the boxes in a refusal.
	if unitOf, _, _ := strings.Cut(box, "/"); box != "" {
		for _, ref := range refs {
			if ref.String() != unitOf {
				continue
			}
			if inst, _ := dep.Get(ref); !inst.Applied {
				return 0, neverWhole(slug, stack, ref)
			}
			one, err := gather([]model.Ref{ref})
			if err != nil {
				return 0, err
			}
			for _, b := range one {
				if b.name == box {
					refs = []model.Ref{ref}
				}
			}
		}
	}
	all, err := gather(refs)
	if err != nil {
		return 0, err
	}
	at, err := pickBox(slug, box, all)
	if err != nil {
		return 0, err
	}
	return a.Shell.Session(ctx, a.target(at.box), tty, cmd, stdin, stdout, stderr)
}

// neverWhole refuses ref, a unit never made whole, naming the run that takes it up: the add of an
// instance, the create (or the add of an optional unit), each run again with its options; or its
// remove.
func neverWhole(slug string, stack *model.Stack, ref model.Ref) error {
	run, rm := "the same stowage-deploy create "+slug+" run again", "stowage-deploy remove "+slug
	switch {
	case ref.Name != "":
		run, rm = "the same stowage-deploy add "+slug+" "+ref.Unit+" "+ref.Name+" run again", rm+" "+ref.Unit+" "+ref.Name
	case stack.Units[ref.Unit].Optional:
		run, rm = run+" (or the same add "+slug+" "+ref.Unit+", for a unit added after)", rm+" "+ref.Unit
	}
	return fmt.Errorf("%s/%s was never made whole: it has no box to reach (%s takes it up; or %s)", slug, ref, run, rm)
}

// pickBox is the box ssh reaches among the boxes of a deployment's units made whole (all, in check's
// order): the one named (box), else the one made and powered on. A box ambiguous or unknown is
// refused naming the boxes; one reserved, powered off, or that its unit's root gives no address,
// user or host key that can be pinned is refused naming why.
func pickBox(slug, box string, all []sshBox) (sshBox, error) {
	var at sshBox
	var on []sshBox
	off := false
	for _, b := range all {
		switch {
		case b.box.Made && b.off:
			off = true
		case b.box.Made:
			on = append(on, b)
		}
	}
	switch {
	case box != "":
		found := false
		for _, b := range all {
			if b.name == box {
				at, found = b, true
			}
		}
		if !found {
			return at, fmt.Errorf("%s has no box %s: name one as <unit>[.<name>]/<box>: %s", slug, box, boxList(all))
		}
	case len(on) == 1:
		at = on[0]
	case len(on) == 0 && off:
		return at, fmt.Errorf("%s has no box made and powered on: nothing to reach (its boxes: %s; stowage-deploy start %s first)", slug, boxList(all), slug)
	case len(on) == 0:
		return at, fmt.Errorf("%s has no box made: nothing to reach (its boxes: %s)", slug, boxList(all))
	default:
		return at, fmt.Errorf("%s has %d boxes made and powered on: name one, stowage-deploy ssh %s <unit>[.<name>]/<box>: %s", slug, len(on), slug, boxList(all))
	}
	ref, _, _ := strings.Cut(at.name, "/")
	switch {
	case !at.box.Made:
		return at, fmt.Errorf("%s/%s is reserved, not made: there is no VM to reach yet", slug, at.name)
	case at.off:
		return at, fmt.Errorf("%s/%s is powered off: stowage-deploy start %s first", slug, ref, slug)
	case at.box.Address == "" || !pinnable(at.box.HostKeyLine) || at.box.User == "":
		return at, fmt.Errorf("%s/%s: its unit's root gives this made box no address, user or host key (one known_hosts line) in its `boxes` output, which contract rule 4 requires: the product's root is to fix (stowage-deploy tf %s %s output boxes shows what it gives)", slug, at.name, slug, strings.Replace(ref, ".", " ", 1))
	}
	return at, nil
}

// pinnable is whether a state's host key line is one key ssh can be given (remote's rule).
func pinnable(line string) bool {
	_, _, ok := remote.ParseHostKey(line)
	return ok
}

// boxList is boxes' names, each made one as is, each reserved or powered-off one marked.
func boxList(boxes []sshBox) string {
	if len(boxes) == 0 {
		return "none"
	}
	var l []string
	for _, b := range boxes {
		switch {
		case !b.box.Made:
			l = append(l, b.name+" (reserved)")
		case b.off:
			l = append(l, b.name+" (powered off)")
		default:
			l = append(l, b.name)
		}
	}
	return strings.Join(l, ", ")
}
