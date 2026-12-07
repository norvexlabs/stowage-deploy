package remote

import (
	"github.com/norvexlabs/stowage-deploy/internal/testutil"

	"bytes"
	"context"
	"errors"
	"io"
	"os"
	"os/exec"
	"os/signal"
	"path/filepath"
	"strings"
	"syscall"
	"testing"
	"time"
)

func script(t *testing.T, dir, name, body string) string {
	t.Helper()
	p := filepath.Join(dir, name)
	if err := testutil.WriteExecutable(p, []byte("#!/bin/sh\n"+body)); err != nil {
		t.Fatal(err)
	}
	return p
}

// A take gives the kit on standard input and the code on file descriptor 3: the code is in no
// argument and no environment variable of the process.
func TestATakeGivesTheCodeOnItsOwnDescriptorNeverAnArgument(t *testing.T) {
	dir := t.TempDir()
	ctl := script(t, dir, "alpha-stow", `printf '%s\n' "$@" > "$0.args"; env > "$0.env"; cat > "$0.kit"; cat /dev/fd/3 > "$0.code"`)
	tg := Target{Address: "192.0.2.10", User: "ops", KeyFile: "/k", HostKey: "192.0.2.10 ssh-ed25519 AAAA"}
	const code = "kc-secret-code-0123"
	if err := (Ctl{}).Take(context.Background(), ctl, tg, []byte("THE KIT"), code); err != nil {
		t.Fatal(err)
	}
	read := func(s string) string { b, _ := os.ReadFile(ctl + s); return string(b) }
	if read(".code") != code || read(".kit") != "THE KIT" {
		t.Fatalf("code %q kit %q", read(".code"), read(".kit"))
	}
	for _, s := range []string{".args", ".env"} {
		if strings.Contains(read(s), code) {
			t.Fatalf("the code is in the process's %s", s)
		}
	}
	if !strings.Contains(read(".args"), "--kit-code-file\n/dev/fd/3\n") || !strings.Contains(read(".args"), "--known-hosts-line\n192.0.2.10 ssh-ed25519 AAAA\n") {
		t.Fatalf("args %q", read(".args"))
	}
}

// fakeSSH is an ssh that reads its options as ssh -G does (exit 0; or as $FAKE_G says), and
// otherwise records its arguments, answers and exits as its environment says.
func fakeSSH(t *testing.T, gBody string) SSH {
	t.Helper()
	dir := t.TempDir()
	return SSH{Bin: script(t, dir, "ssh", `if [ "$1" = -G ]; then echo g >> "$0.g"; `+gBody+`; fi
printf '%s\n' "$@" > "$0.args"; cat > /dev/null; echo out; echo err >&2; exit "${FAKE_EXIT:-0}"`)}
}

// A take names the public key beside the private one the boxes admit: `vm kit take --ssh-key`
// takes a public key file and gives ssh the private key beside it, and gives ssh no key at all
// for a path that does not end in .pub.
func TestATakeNamesThePublicKeyBesideThePrivateOne(t *testing.T) {
	t.Parallel()
	args := TakeArgs(Target{Address: "192.0.2.10", User: "ops", KeyFile: "/keys/ops", HostKey: "192.0.2.10 ssh-ed25519 AAAA"})
	for n, a := range args {
		if a == "--ssh-key" {
			if n+1 >= len(args) || args[n+1] != "/keys/ops.pub" {
				t.Fatalf("--ssh-key is not the public key beside /keys/ops: %q", args)
			}
			return
		}
	}
	t.Fatalf("no --ssh-key: %q", args)
}

// A take refuses an SSH_KEY_FILE that is the .pub itself, or a path ssh would expand, before the
// ctl runs: naming the variable, never the .pub.pub the take would give.
func TestATakeRefusesAKeyFileThatIsThePublicKey(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()
	ctl := script(t, dir, "alpha-stow", `touch "$0.ran"`)
	for k, want := range map[string]string{"/keys/ops.pub": "set SSH_KEY_FILE=/keys/ops", "/keys/%h": `reads '%' in a key's path`} {
		err := (Ctl{}).Take(context.Background(), ctl, Target{Address: "192.0.2.10", User: "ops", KeyFile: k, HostKey: "x"}, []byte("K"), "c")
		if err == nil || !strings.Contains(err.Error(), "SSH_KEY_FILE "+k) || !strings.Contains(err.Error(), want) {
			t.Errorf("%s: %v, want %q", k, err, want)
		}
	}
	if _, err := os.Stat(ctl + ".ran"); err == nil {
		t.Fatal("the ctl ran")
	}
}

// ssh's own failure (255) is the link's, never the command's; any other status is the command's.
func TestSSHTellsTheLinkFromTheCommand(t *testing.T) {
	s := fakeSSH(t, "exit 0")
	tg := Target{Address: "192.0.2.10", User: "ops", KeyFile: "/k", HostKey: "x ssh-ed25519 AAAA"}
	t.Setenv("FAKE_EXIT", "3")
	r, err := s.Run(context.Background(), tg, "true", []byte("in"))
	if err != nil || r.Code != 3 || string(r.Stdout) != "out\n" || r.Stderr != "err\n" {
		t.Fatalf("%+v %v", r, err)
	}
	t.Setenv("FAKE_EXIT", "255")
	if _, err := s.Run(context.Background(), tg, "true", nil); !errors.Is(err, ErrUnreachable) {
		t.Fatalf("got %v", err)
	}
}

// The box's key is the only trust: the state's line written under the alias alone, every other
// source of trust turned off, the key file alone offered; a line that is not one key is refused,
// and so is what ssh would read as an option or expand.
func TestSSHTrustsThePinnedKeyAlone(t *testing.T) {
	t.Parallel()
	tg := Target{Address: "192.0.2.10", User: "ops", KeyFile: "/k", HostKey: "192.0.2.10 ssh-ed25519 AAAAC3Nz= a comment"}
	line, err := hostKey(tg)
	if err != nil || line != HostKeyAlias+" ssh-ed25519 AAAAC3Nz=\n" {
		t.Fatalf("%q %v", line, err)
	}
	argv := strings.Join(SSH{}.Argv(tg, "/d/known_hosts", "true"), " ")
	for _, o := range []string{`UserKnownHostsFile="/d/known_hosts"`, "GlobalKnownHostsFile=/dev/null", "KnownHostsCommand=none", "HostKeyAlias=" + HostKeyAlias,
		"StrictHostKeyChecking=yes", "VerifyHostKeyDNS=no", "ControlPath=none", "ControlMaster=no", "UpdateHostKeys=no", "CheckHostIP=no", "-i /k -o IdentitiesOnly=yes", "-- 192.0.2.10 true"} {
		if !strings.Contains(argv, o) {
			t.Errorf("no %s in %s", o, argv)
		}
	}
	for name, c := range map[string]struct {
		t    Target
		want string
	}{
		"no key":        {Target{Address: "a", User: "ops", KeyFile: "/k"}, "no host key for a"},
		"two lines":     {Target{Address: "a", User: "ops", KeyFile: "/k", HostKey: "a ssh-ed25519 AAAA\n@cert-authority * ssh-ed25519 BBBB"}, "no host key for a"},
		"not base64":    {Target{Address: "a", User: "ops", KeyFile: "/k", HostKey: "a ssh-ed25519 AA,AA"}, "no host key for a"},
		"type":          {Target{Address: "a", User: "ops", KeyFile: "/k", HostKey: "a SSH_ED25519 AAAA"}, "no host key for a"},
		"key file %":    {Target{Address: "a", User: "ops", KeyFile: "/k%d", HostKey: "a ssh-ed25519 AAAA"}, "a key file whose path holds no"},
		"address -o":    {Target{Address: "-oProxyCommand=x", User: "ops", KeyFile: "/k", HostKey: "a ssh-ed25519 AAAA"}, "an address that is no option"},
		"no user":       {Target{Address: "a", KeyFile: "/k", HostKey: "a ssh-ed25519 AAAA"}, "a user, an address"},
		"user an -flag": {Target{Address: "a", User: "-v", KeyFile: "/k", HostKey: "a ssh-ed25519 AAAA"}, "a user, an address"},
	} {
		if _, err := (SSH{Bin: "/nonexistent"}).Run(context.Background(), c.t, "true", nil); err == nil || !strings.Contains(err.Error(), c.want) {
			t.Errorf("%s: %v", name, err)
		}
	}
}

// An ssh that does not know KnownHostsCommand (before OpenSSH 8.5) runs without it, probed once
// per host; any other option it does not read refuses the run, naming the fix, as no box's fault.
func TestSSHProbesItsOptionsOnce(t *testing.T) {
	t.Parallel()
	s := fakeSSH(t, `for a in "$@"; do [ "$a" = KnownHostsCommand=none ] && { echo "command-line line 0: Bad configuration option: knownhostscommand" >&2; exit 255; }; done; exit 0`)
	tg := Target{Address: "192.0.2.11", User: "ops", KeyFile: "/k", HostKey: "x ssh-ed25519 AAAA"}
	for i := 0; i < 2; i++ {
		if r, err := s.Run(context.Background(), tg, "true", nil); err != nil || r.Code != 0 {
			t.Fatalf("%+v %v", r, err)
		}
	}
	args, _ := os.ReadFile(s.Bin + ".args")
	g, _ := os.ReadFile(s.Bin + ".g")
	if strings.Contains(string(args), "KnownHostsCommand") || !strings.Contains(string(args), "ControlPath=none") || string(g) != "g\ng\n" {
		t.Fatalf("args %q, probes %q", args, g)
	}
	bad := fakeSSH(t, `echo "/home/o/.ssh/config line 3: Bad configuration option: colour" >&2; exit 255`)
	_, err := bad.Run(context.Background(), tg, "true", nil)
	if err == nil || errors.Is(err, ErrUnreachable) || !strings.Contains(err.Error(), "ssh -G exited 255: /home/o/.ssh/config line 3: Bad configuration option: colour") {
		t.Fatalf("got %v", err)
	}
	if _, err := os.Stat(bad.Bin + ".args"); err == nil {
		t.Fatal("ran after its options were refused")
	}
}

// This machine's ssh reads every option the runner gives (ssh -G reads them without connecting).
func TestTheSystemsSSHReadsTheOptions(t *testing.T) {
	t.Parallel()
	bin, err := exec.LookPath("ssh")
	if err != nil {
		t.Skip("no ssh here")
	}
	argv := SSH{Bin: bin}.Argv(Target{Address: "192.0.2.10", User: "ops", KeyFile: "/k"}, "/d/known_hosts", "true")
	if out, err := exec.Command(argv[0], append([]string{"-G"}, argv[1:]...)...).CombinedOutput(); err != nil {
		if strings.Contains(strings.ToLower(string(out)), "knownhostscommand") {
			t.Skipf("an ssh before 8.5: %s", out)
		}
		t.Fatalf("%v: %s", err, out)
	}
}

// A command that runs past its deadline is the box not answering in time, never an exit status.
func TestACommandPastItsDeadlineIsTheBoxNotAnswering(t *testing.T) {
	t.Parallel()
	s := SSH{Bin: script(t, t.TempDir(), "ssh", `[ "$1" = -G ] && exit 0; exec sleep 5`)}
	ctx, cancel := context.WithTimeout(context.Background(), 200*time.Millisecond)
	defer cancel()
	r, err := s.Run(ctx, Target{Address: "192.0.2.10", User: "ops", KeyFile: "/k", HostKey: "x ssh-ed25519 AAAA"}, "true", nil)
	if !errors.Is(err, ErrUnreachable) || !strings.Contains(err.Error(), "did not answer within") || r.Code != 0 {
		t.Fatalf("%+v %v", r, err)
	}
}

type failWriter struct{}

func (failWriter) Write([]byte) (int, error) { return 0, errors.New("disk full") }

type failReader struct{ n int }

func (f *failReader) Read(p []byte) (int, error) {
	if f.n == 0 {
		return 0, errors.New("source gone")
	}
	f.n--
	return copy(p, "chunk"), nil
}

// A stream flows both ways without the output kept; a failure of this machine's writer or reader is
// this machine's, never the link's nor the box's exit.
func TestAStreamFlowsAndALocalFailureIsThisMachines(t *testing.T) {
	t.Parallel()
	tg := Target{Address: "192.0.2.12", User: "ops", KeyFile: "/k", HostKey: "x ssh-ed25519 AAAA"}
	echo := SSH{Bin: script(t, t.TempDir(), "ssh", `[ "$1" = -G ] && exit 0; exec cat`)}
	in := bytes.Repeat([]byte("0123456789abcdef"), 1<<16)
	var out bytes.Buffer
	r, err := echo.Stream(context.Background(), tg, "true", bytes.NewReader(in), &out)
	if err != nil || r.Code != 0 || r.Stdout != nil || !bytes.Equal(out.Bytes(), in) {
		t.Fatalf("%+v %v: %d bytes out", r, err, out.Len())
	}
	big := SSH{Bin: script(t, t.TempDir(), "ssh", `[ "$1" = -G ] && exit 0; exec head -c 1048576 /dev/zero`)}
	_, err = big.Stream(context.Background(), tg, "true", nil, failWriter{})
	if err == nil || errors.Is(err, ErrUnreachable) || !strings.Contains(err.Error(), "writing the box's output here: disk full") {
		t.Fatalf("got %v", err)
	}
	_, err = echo.Stream(context.Background(), tg, "true", &failReader{n: 3}, io.Discard)
	if err == nil || errors.Is(err, ErrUnreachable) || !strings.Contains(err.Error(), "reading what the box is given: source gone") {
		t.Fatalf("got %v", err)
	}
}

// A session has every option a run has, the pinned key alone in a private known_hosts file (0600,
// removed after), a terminal asked of the box (-t) only when there is one here (-T otherwise), the
// command's words after the address; stdin, stdout and stderr flow through, and the remote
// command's exit status is the session's; ssh's own failure (255) is the link's.
func TestASessionHasTheRunsTrustAndTheCommandsStatus(t *testing.T) {
	s := SSH{Bin: script(t, t.TempDir(), "ssh", `[ "$1" = -G ] && exit 0
printf '%s\n' "$@" > "$0.args"
for a in "$@"; do case "$a" in UserKnownHostsFile=*) f=${a#UserKnownHostsFile=\"}; f=${f%\"}; stat -c %a "$f" > "$0.mode"; cat "$f" > "$0.kh";; esac; done
cat; echo err >&2; exit "${FAKE_EXIT:-0}"`)}
	tg := Target{Address: "192.0.2.13", User: "ops", KeyFile: "/k", HostKey: "192.0.2.13 ssh-ed25519 AAAAC3Nz= c"}
	read := func(ext string) string { b, _ := os.ReadFile(s.Bin + ext); return string(b) }
	for _, tty := range []bool{true, false} {
		var out, errb bytes.Buffer
		t.Setenv("FAKE_EXIT", "0")
		code, err := s.Session(context.Background(), tg, tty, []string{"journalctl", "-u", "x"}, strings.NewReader("typed"), &out, &errb)
		if err != nil || code != 0 || out.String() != "typed" || errb.String() != "err\n" {
			t.Fatalf("tty %v: %d %v %q %q", tty, code, err, out.String(), errb.String())
		}
		args := strings.Split(strings.TrimSuffix(read(".args"), "\n"), "\n")
		if term := map[bool]string{true: "-t", false: "-T"}[tty]; args[0] != term {
			t.Fatalf("tty %v: %s, want %s", tty, args[0], term)
		}
		want := SSH{Bin: s.Bin}.Argv(tg, "KH", "journalctl")[1:] // the program itself is not among its arguments
		want = append(want[:len(want)-1], "journalctl", "-u", "x")
		if tty {
			want[0] = "-t"
		}
		for n := range want {
			if strings.HasPrefix(want[n], "UserKnownHostsFile=") {
				want[n] = args[n]
			}
		}
		if strings.Join(args, " ") != strings.Join(want, " ") {
			t.Fatalf("tty %v:\n got %q\nwant %q", tty, args, want)
		}
		if read(".mode") != "600\n" || read(".kh") != HostKeyAlias+" ssh-ed25519 AAAAC3Nz=\n" {
			t.Fatalf("known_hosts %q, mode %q", read(".kh"), read(".mode"))
		}
		for _, a := range args {
			if f, ok := strings.CutPrefix(a, "UserKnownHostsFile="); ok {
				if _, err := os.Stat(filepath.Dir(strings.Trim(f, `"`))); !os.IsNotExist(err) {
					t.Fatalf("the known_hosts file's directory is left: %v", err)
				}
			}
		}
	}
	t.Setenv("FAKE_EXIT", "7")
	if code, err := s.Session(context.Background(), tg, false, nil, strings.NewReader(""), io.Discard, io.Discard); err != nil || code != 7 {
		t.Fatalf("%d %v", code, err)
	}
	if args := read(".args"); !strings.HasSuffix(args, "--\n192.0.2.13\n") {
		t.Fatalf("a login shell given a command: %q", args)
	}
	t.Setenv("FAKE_EXIT", "255")
	if _, err := s.Session(context.Background(), tg, false, []string{"true"}, strings.NewReader(""), io.Discard, io.Discard); !errors.Is(err, ErrUnreachable) ||
		!strings.Contains(err.Error(), "ssh exited 255: the box did not answer, or the command itself exited 255") {
		t.Fatalf("got %v", err)
	}
	if _, err := s.Session(context.Background(), Target{Address: "192.0.2.13", User: "ops", KeyFile: "/k"}, false, nil, nil, io.Discard, io.Discard); err == nil || !strings.Contains(err.Error(), "no host key for 192.0.2.13") {
		t.Fatalf("a session without a pinned key: %v", err)
	}
}

// An interrupt this process receives during a session is passed to ssh, and the session ends when
// ssh does: this process is not ended by it, so the known_hosts file is removed. ssh exits 255 on an
// interrupt, which is the interrupt's status (130), never the link's failure.
func TestASessionPassesAnInterruptToSSH(t *testing.T) {
	// Not parallel: the interrupt is the process's, and every session running would take it.
	s := SSH{Bin: script(t, t.TempDir(), "ssh", `[ "$1" = -G ] && exit 0
trap 'exit 255' INT; touch "$0.ready"; while :; do sleep 0.01; done`)}
	done := make(chan struct{})
	defer close(done)
	go func() {
		for {
			if _, err := os.Stat(s.Bin + ".ready"); err == nil {
				_ = syscall.Kill(os.Getpid(), syscall.SIGINT)
				return
			}
			select {
			case <-done:
				return
			case <-time.After(5 * time.Millisecond):
			}
		}
	}()
	// Bounded: an interrupt not passed on leaves ssh running until the deadline kills it.
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	code, err := s.Session(ctx, Target{Address: "192.0.2.14", User: "ops", KeyFile: "/k", HostKey: "x ssh-ed25519 AAAA"}, false, nil, nil, io.Discard, io.Discard)
	if err != nil || code != 130 {
		t.Fatalf("%d %v", code, err)
	}
}

// ssh ended by a signal of its own is the session's status 128 + the signal's number, never an
// error of the link.
func TestASessionEndedByASignalIsItsStatus(t *testing.T) {
	t.Parallel()
	s := SSH{Bin: script(t, t.TempDir(), "ssh", `[ "$1" = -G ] && exit 0; kill -TERM $$`)}
	code, err := s.Session(context.Background(), Target{Address: "192.0.2.15", User: "ops", KeyFile: "/k", HostKey: "x ssh-ed25519 AAAA"}, false, nil, nil, io.Discard, io.Discard)
	if err != nil || code != 143 {
		t.Fatalf("%d %v", code, err)
	}
}

// An interrupt that comes while ssh reads its options (ssh -G) is caught and passed to ssh as it
// starts: the session's status is the interrupt's, and the known_hosts file is removed.
func TestAnInterruptWhileSSHReadsItsOptionsEndsTheSession(t *testing.T) {
	// Not parallel: the interrupt is the process's, and every session running would take it.
	// probe is a fake ssh -G that waits, before it ends with exit, for the interrupt to be delivered.
	probe := func(exit string) SSH {
		return SSH{Bin: script(t, t.TempDir(), "ssh", `if [ "$1" = -G ]; then printf '%s\n' "$@" > "$0.g"; touch "$0.probing"
n=0; while [ ! -e "$0.go" ] && [ $n -lt 500 ]; do sleep 0.01; n=$((n+1)); done; exit `+exit+`; fi
trap 'exit 255' INT; while :; do sleep 0.01; done`)}
	}
	// interrupt sends this process an interrupt once s is probing, and lets the probe end once the
	// signal is delivered: the runtime gives it to every channel notified in one pass, the session's
	// among them (registered before its probe).
	interrupt := func(s SSH) {
		seen := make(chan os.Signal, 1)
		signal.Notify(seen, os.Interrupt)
		go func() {
			defer signal.Stop(seen)
			for i := 0; i < 500; i++ {
				if _, err := os.Stat(s.Bin + ".probing"); err == nil {
					_ = syscall.Kill(os.Getpid(), syscall.SIGINT)
					select {
					case <-seen:
					case <-time.After(5 * time.Second):
					}
					_ = os.WriteFile(s.Bin+".go", nil, 0o600)
					return
				}
				time.Sleep(10 * time.Millisecond)
			}
		}()
	}
	// Bounded: a session the interrupt does not reach runs until the deadline kills it.
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	s := probe("0")
	interrupt(s)
	code, err := s.Session(ctx, Target{Address: "192.0.2.16", User: "ops", KeyFile: "/k", HostKey: "x ssh-ed25519 AAAA"}, false, nil, nil, io.Discard, io.Discard)
	if err != nil || code != 130 {
		t.Fatalf("%d %v", code, err)
	}
	g, _ := os.ReadFile(s.Bin + ".g")
	for _, a := range strings.Split(string(g), "\n") {
		if f, ok := strings.CutPrefix(a, "UserKnownHostsFile="); ok {
			if _, err := os.Stat(filepath.Dir(strings.Trim(f, `"`))); !os.IsNotExist(err) {
				t.Fatalf("the known_hosts file's directory is left: %v", err)
			}
		}
	}
	// ssh -G ended by the terminal's interrupt too: the interrupt's status, never ssh -G's refusal.
	s = probe("255")
	interrupt(s)
	code, err = s.Session(context.Background(), Target{Address: "192.0.2.17", User: "ops", KeyFile: "/k", HostKey: "x ssh-ed25519 AAAA"}, false, nil, nil, io.Discard, io.Discard)
	if err != nil || code != 130 {
		t.Fatalf("%d %v", code, err)
	}
}
