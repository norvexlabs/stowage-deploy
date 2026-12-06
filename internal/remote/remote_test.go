package remote

import (
	"github.com/norvexlabs/stowage-deploy/internal/testutil"

	"bytes"
	"context"
	"errors"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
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
