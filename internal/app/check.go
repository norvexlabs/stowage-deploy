package app

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net"
	"strconv"
	"strings"
	"syscall"
	"time"

	"github.com/norvexlabs/stowage-deploy/internal/stowagecli"
	"github.com/norvexlabs/stowage-deploy/internal/tofu"
	"github.com/norvexlabs/stowage-deploy/internal/ui"
)

// ErrCheckFailed is a check with a failed item: each named as it ran.
var ErrCheckFailed = errors.New("the check failed")

// Dial is a TCP connection attempt from this machine (a test fakes it).
type Dial func(host string, port int) error

// DialTCP is Dial over the network, 6 s.
func DialTCP(host string, port int) error {
	c, err := net.DialTimeout("tcp", net.JoinHostPort(host, strconv.Itoa(port)), 6*time.Second)
	if err == nil {
		c.Close()
	}
	return err
}

// control is TEST-NET-1 (RFC 5737), which answers nothing anywhere: a network that connects to it
// takes every outbound connection on that port itself (a transparent proxy).
const control = "192.0.2.1"

// CheckLine is one item a check judged.
type CheckLine struct {
	Verdict string // ok, FAIL, SKIPPED
	What    string
}

// statusDoc is what stowage-deploy reads of `status --json`.
type statusDoc struct {
	Format    int `json:"format"`
	Installed *struct {
		Version string `json:"version"`
	} `json:"installed"`
}

// Check checks a deployment, per made box: `status --json`, the descriptor's check (KEY=VALUE,
// every *_ok "yes"), its closed_ports probed from this machine (SKIPPED, never passed, where this
// network answers for anything on the port), and `kit check` for every handoff taken that can be
// checked.
func (a *App) Check(ctx context.Context, slug string) ([]CheckLine, error) {
	dep, err := a.Deployment(ctx, slug)
	if err != nil {
		return nil, err
	}
	stack, err := a.Stack(dep.Stack)
	if err != nil {
		return nil, err
	}
	if err := tofu.Look(); err != nil {
		return nil, err
	}
	r := a.newRun(ctx, dep, stack)
	defer r.close()
	refs, err := r.refs(false)
	if err != nil {
		return nil, err
	}
	var lines []CheckLine
	proven, alike := map[string]bool{}, map[int]string{} // of the kits recorded from two units, by the box's entry, by line
	add := func(v, f string, args ...any) { lines = append(lines, CheckLine{v, fmt.Sprintf(f, args...)}) }
	dial := a.Dial
	if dial == nil {
		dial = DialTCP
	}
	for _, ref := range refs {
		inst, _ := dep.Get(ref)
		if !inst.Applied {
			add("FAIL", "%s: never made whole", ref)
			continue
		}
		if p, _ := inst.Settings["power"].(string); p == "off" {
			add("SKIPPED", "%s: powered off", ref)
			continue
		}
		o, err := r.open(ref)
		if err != nil {
			return nil, err
		}
		boxes, _, err := r.boxes(ref)
		if err != nil {
			return nil, err
		}
		for _, name := range sortedBoxes(boxes) {
			b := boxes[name]
			at := fmt.Sprintf("%s/%s", ref, name)
			if !b.Made {
				add("SKIPPED", "%s: reserved (%s), not made", at, b.Address)
				continue
			}
			res, err := a.Remote.Run(ctx, a.target(b), "sudo "+b.ShortName+"-stow status --json", nil)
			var st statusDoc
			switch {
			case err != nil:
				add("FAIL", "%s: status: %v", at, err)
			case res.Code != 0 || json.Unmarshal(res.Stdout, &st) != nil:
				add("FAIL", "%s: status --json exited %d: %s", at, res.Code, strings.TrimSpace(res.Stderr))
			case !stowagecli.ReadsFormat(st.Format):
				add("FAIL", "%s: status --json: format %d, this stowage-deploy reads %s (a newer Stowage: upgrade stowage-deploy)", at, st.Format, stowagecli.FormatsText())
			case st.Installed == nil:
				add("FAIL", "%s: status: nothing installed", at)
			case b.Version != "" && st.Installed.Version != b.Version:
				add("FAIL", "%s: status: runs %s, its unit says %s", at, st.Installed.Version, b.Version)
			default:
				add("ok", "%s: %s-stow status: %s installed", at, b.ShortName, st.Installed.Version)
			}
			if cmd, ok := o.Descriptor.Checks[name]; ok {
				kv, err := a.onBox(ctx, b, cmd)
				if err != nil {
					add("FAIL", "%s: its check: %v", at, err)
				}
				for _, k := range sortedNames(kv) {
					if !strings.HasSuffix(k, "_ok") {
						continue
					}
					if kv[k] == "yes" {
						add("ok", "%s: %s", at, k)
					} else {
						add("FAIL", "%s: %s=%s", at, k, kv[k])
					}
				}
			}
			for _, port := range o.Descriptor.ClosedPorts[name] {
				if dial(control, port) == nil {
					add("SKIPPED", "%s: %s:%d not judged — this network takes every outbound :%d connection itself (a transparent proxy); probe from elsewhere", at, b.Address, port, port)
					continue
				}
				err := dial(b.Address, port)
				var ne net.Error
				switch {
				case err == nil:
					add("FAIL", "%s: %s:%d answers from here", at, b.Address, port)
				case errors.As(err, &ne) && ne.Timeout(), errors.Is(err, syscall.ECONNREFUSED):
					add("ok", "%s: %s:%d closed from here", at, b.Address, port)
				default:
					add("SKIPPED", "%s: %s:%d not probed (%v)", at, b.Address, port, err)
				}
			}
		}
		for _, hname := range sortedNames(o.Descriptor.Handoffs) {
			h := o.Descriptor.Handoffs[hname]
			if !dep.IsTaken(ref, hname) {
				continue
			}
			// Recorded with another unit's for one entry (before 0.11.0), whichever gave it: that one
			// may be the kit the box took.
			shared := ""
			if to, err := r.targetOf(o, h); err == nil && h.Mode == "install" {
				other, err := r.issuer(to, ref, hname, h)
				if err == nil && other != nil {
					shared = to.String() + " " + h.KitVar + " " + instanceOf(hname, h)
				}
			}
			fb := boxes[h.From]
			d, err := r.describeOf(fb)
			if err != nil {
				add("FAIL", "%s: kit %s: describe: %v", ref, hname, err)
				continue
			}
			checkable := false
			for _, dh := range d.Handoffs {
				if dh.Name == hname {
					checkable = dh.Check
				}
			}
			if !checkable {
				continue
			}
			inst := instanceOf(hname, h)
			res, err := a.Remote.Run(ctx, a.target(fb), "sudo "+fb.ShortName+"-stow kit check "+hname+" "+inst, nil)
			switch {
			case err != nil:
				add("SKIPPED", "%s: kit %s %s: unknown (%v)", ref, hname, inst, err)
			case res.Code == 0:
				add("ok", "%s: kit %s %s: proven", ref, hname, inst)
				proven[shared] = true
			case res.Code == 1 && shared != "":
				add("FAIL", "%s: kit %s %s: not proven", ref, hname, inst)
				alike[len(lines)-1] = shared
			case res.Code == 1:
				add("FAIL", "%s: kit %s %s: not proven", ref, hname, inst)
			default:
				add("SKIPPED", "%s: kit %s %s: unknown (exit %d)", ref, hname, inst, res.Code)
			}
		}
	}
	for i, entry := range alike {
		if proven[entry] {
			lines[i].Verdict = "SKIPPED"
			lines[i].What += ", and another unit's is: the record gives both, whichever the box took"
		}
	}
	for _, l := range lines {
		if l.Verdict == "FAIL" {
			return lines, ErrCheckFailed
		}
	}
	return lines, nil
}

// PrintCheck prints a check's lines.
func PrintCheck(lines []CheckLine) {
	for _, l := range lines {
		mark := map[string]string{"ok": ui.Out.Green("✔ ok     "), "FAIL": ui.Out.Red("✖ FAIL   "), "SKIPPED": ui.Out.Yellow("- SKIPPED")}[l.Verdict]
		fmt.Printf("%s %s\n", mark, l.What)
	}
}
