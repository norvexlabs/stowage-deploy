// Package fake is a remote.Runner and remote.Taker for tests: boxes by address, each a scripted
// `<short>-stow` answering the machine interface stowage-deploy uses (describe --json, status
// --json, health, kit create --json, kit check, backup run --output - --json, secrets export,
// restore --input -), and any other command from a table. Every call is recorded.
package fake

import (
	"context"
	"crypto/rand"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"strings"
	"sync"

	"github.com/norvexlabs/stowage-deploy/internal/remote"
)

// Box is one fake box.
type Box struct {
	Short    string
	Describe []byte // describe --json's answer
	Status   []byte // status --json's answer
	// Unready is how many health probes fail before one answers ready.
	Unready int
	// KitCheck is each handoff's kit check exit status (0 when not set).
	KitCheck map[string]int
	// Commands answers any other command, by its whole text.
	Commands map[string]remote.Result
	// Archive is what backup run --output - writes; Info is its --json line (computed when nil).
	Archive []byte
	Info    []byte
	// ArchiveFrom, when set, is what backup run --output - writes to a Stream (each call a new
	// reader, copied as it flows, never held whole), and to a Run when Archive is nil (read whole).
	// Info must be set with it: the fake does not hash a stream. A reader's failure is the backup's
	// (exit 1).
	ArchiveFrom func() io.Reader
	// Export is what secrets export -o - writes.
	Export []byte
	// Older is the versions this box's installer says do not come after the release it runs
	// (updates --json); any other comes after it.
	Older map[string]bool
	// RestoreFails is how many restores fail (exit 1) before one succeeds.
	RestoreFails int
	// Unproven is why nothing proves the archives this box is given (one of the Why constants): a
	// restore without --unrecorded is refused for it, as Stowage's is; with it, it loads.
	Unproven string
	// RestoreError is the restore job's error whatever the flags (a backup that differs from its seal).
	RestoreError string
	// RestoreHangs, set, has a streamed restore read all it is given, then never end: it returns
	// when its context is done, as ssh killed.
	RestoreHangs bool

	// Recorded.
	Kits     []Kit
	Restored [][]byte
}

// Why nothing proves a backup, as Stowage 0.76.1's restore says it (internal/install, readSeal and
// checkDigests), and WhyOld, the text of a release built before Stowage 0.74.0, which knows no seal.
const (
	WhyNoSeal  = "and the backup has no seal (/usr/local/x/.stowage-restore-input/x.seal.age), so nothing proves it is what one of its backups uploaded"
	WhyForeign = "and its seal (/usr/local/x/.stowage-restore-input/x.seal.age) was not made under this install's backup key: another install took it, or the seal was changed, so nothing proves it is what one of its backups uploaded"
	WhyNoKey   = "and this install has no backup key to read a seal with, so nothing proves it is what one of its backups uploaded"
	WhyDamaged = "and its seal (/usr/local/x/.stowage-restore-input/x.seal.age) does not decrypt whole (unexpected EOF), so nothing proves it is what one of its backups uploaded"
	WhyOld     = "so nothing proves it is what one of its backups uploaded (a backup taken on another machine, or one past the newest 4096 objects)"
)

// unproven is the restore job's error for a backup nothing proves, for why.
func unproven(why string) string {
	return "/usr/local/x/.stowage-restore-input/x.pgdump.age: this install recorded no digest of it, " + why +
		": with restore --unrecorded, the dump is loaded unchecked, its statements running with the role x's rights; give it only for a backup you made: nothing restored"
}

// Kit is one kit a box issued: the request it was given, the kit and code it answered.
type Kit struct {
	Handoff   string
	Request   map[string]any
	Kit, Code string
}

// Call is one command run.
type Call struct {
	Address, Cmd string
	Stdin        []byte
}

// Take is one kit taken from this machine.
type Take struct {
	CtlPath string
	Target  remote.Target
	Kit     []byte
	Code    string
}

// Fake is the boxes by address.
type Fake struct {
	mu    sync.Mutex
	Boxes map[string]*Box
	Calls []Call
	Takes []Take
	// TakeErr, when set, fails every take.
	TakeErr error
}

// New is a fake with no box.
func New() *Fake { return &Fake{Boxes: map[string]*Box{}} }

// Add is a new box at address, its <short>-stow short.
func (f *Fake) Add(address, short string) *Box {
	f.mu.Lock()
	defer f.mu.Unlock()
	b := &Box{Short: short, KitCheck: map[string]int{}, Commands: map[string]remote.Result{}}
	f.Boxes[address] = b
	return b
}

// Run answers cmd as the box at t.Address would.
func (f *Fake) Run(_ context.Context, t remote.Target, cmd string, stdin []byte) (remote.Result, error) {
	r, archive, err := f.answer(t, cmd, stdin, false)
	if err != nil || archive == nil {
		return r, err
	}
	b, err := io.ReadAll(archive)
	if err != nil {
		return remote.Result{Code: 1, Stderr: "backup run: " + err.Error()}, nil
	}
	r.Stdout = b
	return r, nil
}

// Stream answers cmd as Run does, stdin read whole first and the answer's output written to
// stdout; an ArchiveFrom archive is copied as it flows.
func (f *Fake) Stream(ctx context.Context, t remote.Target, cmd string, stdin io.Reader, stdout io.Writer) (remote.Result, error) {
	var in []byte
	if stdin != nil {
		var err error
		if in, err = io.ReadAll(stdin); err != nil {
			return remote.Result{}, fmt.Errorf("reading what the box is given: %w", err)
		}
	}
	if stdout == nil {
		stdout = io.Discard
	}
	r, archive, err := f.answer(t, cmd, in, true)
	if err != nil && !errors.Is(err, errHangs) {
		return r, err
	}
	killed := fmt.Errorf("%w: %s: interrupted", remote.ErrUnreachable, t.Address)
	if errors.Is(err, errHangs) {
		<-ctx.Done()
		return remote.Result{}, killed
	}
	if archive != nil {
		// Copied aside, so a stream that stalls is stopped by its context as ssh is.
		src := &failingReader{r: archive}
		out := &cutWriter{w: stdout}
		done := make(chan error, 1)
		go func() { _, err := io.Copy(out, src); done <- err }()
		select {
		case <-ctx.Done():
			out.cut() // as ssh killed: nothing more reaches the caller
			return remote.Result{}, killed
		case err := <-done:
			if err != nil {
				if src.err != nil {
					return remote.Result{Code: 1, Stderr: "backup run: " + src.err.Error()}, nil
				}
				return remote.Result{}, fmt.Errorf("writing the box's output here: %w", err)
			}
		}
		return r, nil
	}
	if len(r.Stdout) > 0 {
		if _, err := stdout.Write(r.Stdout); err != nil {
			return remote.Result{}, fmt.Errorf("writing the box's output here: %w", err)
		}
	}
	r.Stdout = nil
	return r, nil
}

// errHangs is answer's for a streamed restore that never ends: Stream waits for its context.
var errHangs = errors.New("the restore hangs")

// cutWriter is w until cut: a write after it is refused and never reaches w.
type cutWriter struct {
	mu   sync.Mutex
	w    io.Writer
	gone bool
}

func (c *cutWriter) Write(p []byte) (int, error) {
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.gone {
		return 0, io.ErrClosedPipe
	}
	return c.w.Write(p)
}

func (c *cutWriter) cut() {
	c.mu.Lock()
	c.gone = true
	c.mu.Unlock()
}

// failingReader keeps its reader's failure (not io.EOF), told from the writer's in a copy.
type failingReader struct {
	r   io.Reader
	err error
}

func (f *failingReader) Read(p []byte) (int, error) {
	n, err := f.r.Read(p)
	if err != nil && err != io.EOF {
		f.err = err
	}
	return n, err
}

// answer is the box's answer to cmd, recorded; for a backup answered from ArchiveFrom, the archive
// to write as its output (streamed: ArchiveFrom used even with Archive set), copied by the caller
// outside the lock.
func (f *Fake) answer(t remote.Target, cmd string, stdin []byte, streamed bool) (remote.Result, io.Reader, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.Calls = append(f.Calls, Call{Address: t.Address, Cmd: cmd, Stdin: append([]byte(nil), stdin...)})
	b, ok := f.Boxes[t.Address]
	if !ok {
		return remote.Result{}, nil, fmt.Errorf("%w: no box at %s", remote.ErrUnreachable, t.Address)
	}
	if t.HostKey == "" {
		return remote.Result{}, nil, fmt.Errorf("%w: no host key for %s", remote.ErrUnreachable, t.Address)
	}
	if r, ok := b.Commands[cmd]; ok {
		return r, nil, nil
	}
	if strings.Contains(cmd, b.Short+"-stow restore --input -") {
		if b.RestoreFails > 0 {
			b.RestoreFails--
			return remote.Result{Code: 1, Stderr: "restore failed"}, nil, nil
		}
		// A job's failure: exit 1 and the error on the last line, --unrecorded or not.
		failed := b.RestoreError
		if failed == "" && b.Unproven != "" && !strings.Contains(cmd, " --unrecorded") {
			failed = unproven(b.Unproven)
		}
		if failed != "" {
			return remote.Result{Code: 1, Stderr: "  checking the backup\nerror: restore failed: " + failed + "\n"}, nil, nil
		}
		if b.RestoreHangs && streamed { // never ends: not restored
			return remote.Result{}, nil, errHangs
		}
		b.Restored = append(b.Restored, append([]byte(nil), stdin...))
		return remote.Result{}, nil, nil
	}
	verb, ok := strings.CutPrefix(cmd, "sudo "+b.Short+"-stow ")
	if !ok {
		return remote.Result{Code: 127, Stderr: "fake: " + cmd + ": not scripted"}, nil, nil
	}
	args := strings.Fields(verb)
	switch {
	case verb == "describe --json":
		return remote.Result{Stdout: b.Describe}, nil, nil
	case verb == "status --json":
		return remote.Result{Stdout: b.Status}, nil, nil
	case verb == "health":
		if b.Unready > 0 {
			b.Unready--
			return remote.Result{Code: 1, Stderr: "not ready"}, nil, nil
		}
		return remote.Result{Stdout: []byte("ready\n")}, nil, nil
	case len(args) == 4 && args[0] == "kit" && args[1] == "create" && args[3] == "--json":
		var req map[string]any
		if err := json.Unmarshal(stdin, &req); err != nil {
			return remote.Result{Code: 3, Stderr: "--request: " + err.Error()}, nil, nil
		}
		k := Kit{Handoff: args[2], Request: req, Kit: "-----BEGIN STOWAGE KIT-----\n" + args[2] + "-" + random() + "\n-----END STOWAGE KIT-----\n", Code: "kc-" + random()}
		b.Kits = append(b.Kits, k)
		out, _ := json.Marshal(map[string]string{"kit": k.Kit, "code": k.Code, "log": ""})
		return remote.Result{Stdout: out}, nil, nil
	case len(args) == 4 && args[0] == "kit" && args[1] == "check":
		code := b.KitCheck[args[2]]
		verdict := map[int]string{0: "proven", 1: "not proven (its check, or starting it, exited 1)", 2: "unknown"}[code]
		return remote.Result{Code: code, Stdout: []byte(args[2] + " " + args[3] + ": " + verdict + "\n")}, nil, nil
	case strings.HasPrefix(verb, "backup run --output - --json"):
		if b.ArchiveFrom != nil && (streamed || b.Archive == nil) {
			if b.Info == nil {
				return remote.Result{Code: 1, Stderr: "fake: ArchiveFrom without Info: the fake does not hash a stream"}, nil, nil
			}
			return remote.Result{Stderr: "backing up\n" + string(b.Info) + "\n"}, b.ArchiveFrom(), nil
		}
		if b.Archive == nil {
			return remote.Result{Code: 1, Stderr: "no backup configured"}, nil, nil
		}
		info := b.Info
		if info == nil {
			sum := sha256.Sum256(b.Archive)
			info, _ = json.Marshal(map[string]any{"object": b.Short + "-full.age", "sha256": hex.EncodeToString(sum[:]),
				"bytes": len(b.Archive), "release": map[string]any{"version": "x", "revision": 1}})
		}
		return remote.Result{Stdout: b.Archive, Stderr: "backing up\n" + string(info) + "\n"}, nil, nil
	case len(args) == 6 && args[0] == "updates" && args[1] == "--version" && args[3] == "--channel" && args[5] == "--json":
		var st struct {
			Installed struct {
				Version  string `json:"version"`
				Revision int    `json:"revision"`
			} `json:"installed"`
		}
		_ = json.Unmarshal(b.Status, &st)
		cur := map[string]any{"version": st.Installed.Version, "revision": st.Installed.Revision}
		out, _ := json.Marshal(map[string]any{"channel": args[4], "current": cur, "target": map[string]any{"version": args[2], "revision": 1},
			"available": args[2] != st.Installed.Version && !b.Older[args[2]]})
		return remote.Result{Stdout: out}, nil, nil
	case strings.HasPrefix(verb, "secrets export -o -"):
		return remote.Result{Stdout: b.Export}, nil, nil
	}
	return remote.Result{Code: 127, Stderr: "fake: " + cmd + ": not scripted"}, nil, nil
}

// Take records a kit taken.
func (f *Fake) Take(_ context.Context, ctlPath string, t remote.Target, kit []byte, code string) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.TakeErr != nil {
		return f.TakeErr
	}
	f.Takes = append(f.Takes, Take{CtlPath: ctlPath, Target: t, Kit: append([]byte(nil), kit...), Code: code})
	return nil
}

// Box is the box at address.
func (f *Fake) Box(address string) *Box {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.Boxes[address]
}

// Commands is every command run on address, in order.
func (f *Fake) Commands(address string) []string {
	f.mu.Lock()
	defer f.mu.Unlock()
	var out []string
	for _, c := range f.Calls {
		if c.Address == address {
			out = append(out, c.Cmd)
		}
	}
	return out
}

func random() string {
	b := make([]byte, 10)
	_, _ = rand.Read(b)
	return hex.EncodeToString(b)
}

// Describe is a describe --json answer: format 2, the short name, the handoffs (name → for,
// instance question, ask keys (a key ending in "!" is secret), checkable).
func Describe(name, short string, handoffs ...Handoff) []byte {
	var hs []map[string]any
	for _, h := range handoffs {
		var ask []map[string]any
		for _, k := range h.Ask {
			secret := strings.HasSuffix(k, "!")
			ask = append(ask, map[string]any{"key": strings.TrimSuffix(k, "!"), "prompt": k, "secret": secret})
		}
		if ask == nil {
			ask = []map[string]any{}
		}
		hs = append(hs, map[string]any{"name": h.Name, "for": h.For, "instance": h.Instance, "ask": ask, "gives": []string{}, "check": h.Check})
	}
	if hs == nil {
		hs = []map[string]any{}
	}
	b, _ := json.Marshal(map[string]any{"format": 2, "name": name, "short_name": short, "release": map[string]any{"version": "x", "revision": 1},
		"handoffs": hs, "inputs": []any{}, "secrets": []any{}})
	return b
}

// Status is a status --json answer: format 2, the release installed.
func Status(version string) []byte {
	b, _ := json.Marshal(map[string]any{"format": 2, "name": "x", "installed": map[string]any{"version": version, "revision": 1}})
	return b
}

// Handoff is one handoff a fake describe lists.
type Handoff struct {
	Name, For, Instance string
	Ask                 []string
	Check               bool
}
