// Package remote is everything stowage-deploy runs that reaches a box: a command on the box over
// SSH (Stowage's machine interface, a descriptor's check or identity), the operator's own session
// on a box (Shell: a login shell or one command, ssh's), and `<ctl_path> vm kit take` run on this
// machine. Each is an interface, so the flows run against a fake in tests.
package remote

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"os/signal"
	"path/filepath"
	"regexp"
	"strings"
	"sync"
	"syscall"
	"time"

	"github.com/norvexlabs/stowage-deploy/internal/env"
)

// Target is a box as SSH reaches it: its address, user, the operator's key, and its host key (one
// known_hosts line, from the unit's state: never trusted on first use).
type Target struct {
	Address, User, KeyFile, HostKey string
}

// Result is a command's end on a box: its output, its standard error, its exit status.
type Result struct {
	Stdout []byte
	Stderr string
	Code   int
}

// ErrUnreachable is a command that did not run: the box did not answer, or refused the link.
var ErrUnreachable = errors.New("the box does not answer over SSH")

// Runner runs a command on a box: its stdin given (a request, a secret: never on a command line,
// which sudo writes to the journal). The error is the link's (ErrUnreachable); the command's own
// exit status is in Result.Code.
type Runner interface {
	Run(ctx context.Context, t Target, cmd string, stdin []byte) (Result, error)
	// Stream is Run with the command's standard input read from stdin and its standard output written
	// to stdout as they flow (an archive: never whole in memory); Result.Stdout is empty.
	Stream(ctx context.Context, t Target, cmd string, stdin io.Reader, stdout io.Writer) (Result, error)
}

// Taker gives a kit to a box that already runs, from this machine: `<ctl_path> vm kit take <host> -
// --kit-code-file <fd>`, the kit on standard input, the code on a file descriptor of its own (never
// on a command line or in the environment).
type Taker interface {
	Take(ctx context.Context, ctlPath string, t Target, kit []byte, code string) error
}

// SSH is the system's ssh, trusting the host key the unit's state pins and nothing else: the
// options terraform-provider-stowage and Stowage's own ssh give (no global known_hosts, no
// KnownHostsCommand, no DNS record, no connection another ssh multiplexes, the key file alone).
type SSH struct {
	// Bin is the ssh program ("": ssh on PATH).
	Bin string
}

// HostKeyAlias is the name the pinned key is recorded under in the run's own known_hosts file,
// whatever address reaches the box.
const HostKeyAlias = "stowage-deploy-box"

var (
	keyTypeRe = regexp.MustCompile(`^[a-z0-9@.-]+$`)
	keyB64Re  = regexp.MustCompile(`^[A-Za-z0-9+/]+=*$`)
)

// ParseHostKey reads a state's host key line as <host> <type> <base64 key> [comment], on one line:
// its type and key, ok false for a line that is not one key. It is the one rule of what can be
// pinned.
func ParseHostKey(line string) (keyType, key string, ok bool) {
	f := strings.Fields(line)
	if len(f) < 3 || !keyTypeRe.MatchString(f[1]) || !keyB64Re.MatchString(f[2]) || strings.ContainsAny(line, "\r\n") {
		return "", "", false
	}
	return f[1], f[2], true
}

// hostKey is t's pinned key as its own known_hosts line, under HostKeyAlias (ParseHostKey's).
func hostKey(t Target) (string, error) {
	typ, key, ok := ParseHostKey(t.HostKey)
	if !ok {
		return "", fmt.Errorf("no host key for %s in its unit's state (a known_hosts line: <host> <type> <base64 key>)", t.Address)
	}
	return HostKeyAlias + " " + typ + " " + key + "\n", nil
}

// Argv is the ssh command line running cmd on t, its pinned key read from knownHosts.
func (s SSH) Argv(t Target, knownHosts, cmd string) []string {
	return s.argv(t, knownHosts, false, cmd)
}

// argv is the ssh command line reaching t, its pinned key read from knownHosts: a terminal
// allocated on the box (-t) when tty, none (-T) otherwise; cmd, given, is the remote command (none:
// the user's login shell). Every run on a box, a session included, has these options alone.
func (s SSH) argv(t Target, knownHosts string, tty bool, cmd ...string) []string {
	bin := s.Bin
	if bin == "" {
		bin = "ssh"
	}
	term := "-T"
	if tty {
		term = "-t"
	}
	return append([]string{bin, term,
		"-o", "BatchMode=yes",
		"-o", "StrictHostKeyChecking=yes",
		// Quoted: ssh splits an option's value at white space, into several files.
		"-o", `UserKnownHostsFile="` + knownHosts + `"`,
		"-o", "GlobalKnownHostsFile=/dev/null",
		"-o", "HashKnownHosts=no",
		"-o", "KnownHostsCommand=none",
		"-o", "HostKeyAlias=" + HostKeyAlias,
		"-o", "CheckHostIP=no",
		"-o", "UpdateHostKeys=no",
		"-o", "VerifyHostKeyDNS=no",
		"-o", "ControlMaster=no",
		"-o", "ControlPath=none",
		"-o", "ConnectTimeout=15",
		"-o", "ServerAliveInterval=10",
		"-o", "ServerAliveCountMax=3",
		"-o", "LogLevel=ERROR",
		"-l", t.User,
		"-i", t.KeyFile,
		"-o", "IdentitiesOnly=yes",
		"--", t.Address}, cmd...)
}

// Run runs cmd on t over ssh. ssh's own failure (its exit 255) is ErrUnreachable.
func (s SSH) Run(ctx context.Context, t Target, cmd string, stdin []byte) (Result, error) {
	var in io.Reader
	if stdin != nil {
		in = bytes.NewReader(stdin)
	}
	var out bytes.Buffer
	res, err := s.Stream(ctx, t, cmd, in, &out)
	res.Stdout = out.Bytes()
	return res, err
}

// Stream runs cmd on t over ssh, its standard input read from stdin (nil: none) and its standard
// output written to stdout (nil: discarded) as they flow. ssh's own failure (its exit 255) is ErrUnreachable; a
// failure to read stdin or write stdout here is neither the link's nor the box's: it ends the
// command and is returned as this machine's.
func (s SSH) Stream(ctx context.Context, t Target, cmd string, stdin io.Reader, stdout io.Writer) (Result, error) {
	argv, done, err := s.prepare(ctx, t, false, cmd)
	if err != nil {
		return Result{}, err
	}
	defer done()
	// A local failure ends ssh at once: the box never acts on an input cut short.
	runCtx, stop := context.WithCancel(ctx)
	defer stop()
	if stdout == nil {
		stdout = io.Discard
	}
	var errb bytes.Buffer
	w := &localWriter{w: stdout, stop: stop}
	c := exec.CommandContext(runCtx, argv[0], argv[1:]...)
	c.Env = env.Child()
	c.Stdout, c.Stderr = w, &errb
	var r *localReader
	if stdin != nil {
		r = &localReader{r: stdin, stop: stop}
		c.Stdin = r
	}
	start := time.Now()
	err = c.Run()
	res := Result{Stderr: errb.String()}
	var ee *exec.ExitError
	switch {
	case w.err != nil:
		return res, fmt.Errorf("writing the box's output here: %w", w.err)
	case r != nil && r.err != nil:
		return res, fmt.Errorf("reading what the box is given: %w", r.err)
	case err != nil && errors.Is(ctx.Err(), context.DeadlineExceeded):
		return res, fmt.Errorf("%w: %s@%s: the box did not answer within %s", ErrUnreachable, t.User, t.Address, time.Since(start).Round(time.Second))
	case err != nil && errors.Is(ctx.Err(), context.Canceled):
		return res, fmt.Errorf("%w: %s@%s: interrupted", ErrUnreachable, t.User, t.Address)
	case err == nil:
	case errors.As(err, &ee) && ee.ExitCode() != 255:
		res.Code = ee.ExitCode()
	default:
		return res, fmt.Errorf("%w: %s@%s: %v: %s", ErrUnreachable, t.User, t.Address, err, strings.TrimSpace(errb.String()))
	}
	return res, nil
}

// prepare is the ssh command line reaching t (argv's), its pinned key written to a private
// known_hosts file (0600, in a directory of its own that done removes), its options probed. A
// target with no host key, no user, an address read as an option or a key file ssh would expand is
// refused before anything is written.
func (s SSH) prepare(ctx context.Context, t Target, tty bool, cmd ...string) (argv []string, done func(), err error) {
	line, err := hostKey(t)
	if err != nil {
		return nil, nil, err
	}
	if t.User == "" || keyPathChar(t.KeyFile) >= 0 || strings.HasPrefix(t.Address, "-") || strings.HasPrefix(t.User, "-") {
		return nil, nil, fmt.Errorf("ssh %s@%s with key %s: a user, an address that is no option, and a key file whose path holds no %%, $, \" or \\", t.User, t.Address, t.KeyFile)
	}
	dir, err := os.MkdirTemp("", "stowage-deploy-ssh-")
	if err != nil {
		return nil, nil, err
	}
	done = func() { _ = os.RemoveAll(dir) }
	kh := filepath.Join(dir, "known_hosts")
	if strings.ContainsAny(kh, `%$"\`) {
		done()
		return nil, nil, fmt.Errorf(`the private known_hosts file %s is in the system's temporary directory, whose path holds a ", %%, $ or \, which ssh reads as quoting or expands: set TMPDIR to a directory without one`, kh)
	}
	if err := os.WriteFile(kh, []byte(line), 0o600); err != nil {
		done()
		return nil, nil, err
	}
	if argv, err = s.probe(ctx, t, s.argv(t, kh, tty, cmd...)); err != nil {
		done()
		return nil, nil, err
	}
	return argv, done, nil
}

// Shell is an operator's own session on a box: a login shell, or one command.
type Shell interface {
	// Session runs cmd on t (none: the user's login shell), a terminal allocated on the box when
	// tty, with this process's stdin, stdout and stderr, and returns the remote command's exit
	// status. ssh's own failure (its exit 255) is ErrUnreachable.
	Session(ctx context.Context, t Target, tty bool, cmd []string, stdin io.Reader, stdout, stderr io.Writer) (int, error)
}

// Session runs ssh on t with the options and the pinned key every run has, connected to stdin,
// stdout and stderr as they are (a terminal stays one). ssh joins cmd's words with spaces, and the
// box's shell reads them. An interrupt, a hang-up, a quit or a termination this process receives
// from the moment Session is called is passed to ssh (one while ssh -G reads the options, as ssh
// starts: it ends before it connects), and the
// session ends when ssh does, so the known_hosts file is removed whatever ends it. A session ended
// by a signal, passed on or ssh's own, is 128 + its number (as a shell says it), never the link's
// failure: ssh exits 255 on an interrupt.
func (s SSH) Session(ctx context.Context, t Target, tty bool, cmd []string, stdin io.Reader, stdout, stderr io.Writer) (int, error) {
	sig := make(chan os.Signal, 4)
	signal.Notify(sig, os.Interrupt, syscall.SIGHUP, syscall.SIGQUIT, syscall.SIGTERM)
	defer signal.Stop(sig)
	argv, done, err := s.prepare(ctx, t, tty, cmd...)
	if err != nil {
		select {
		case got := <-sig: // the terminal's interrupt ended ssh -G too
			return signalStatus(got), nil
		default:
		}
		return 0, err
	}
	defer done()
	c := exec.CommandContext(ctx, argv[0], argv[1:]...)
	c.Env = env.Child()
	c.Stdin, c.Stdout, c.Stderr = stdin, stdout, stderr
	if err := c.Start(); err != nil {
		return 0, err
	}
	ended := make(chan error, 1)
	go func() { ended <- c.Wait() }()
	var passed os.Signal
	for {
		select {
		case got := <-sig:
			passed = got
			_ = c.Process.Signal(got)
		case err := <-ended:
			var ee *exec.ExitError
			if !errors.As(err, &ee) {
				if err != nil {
					return 0, fmt.Errorf("ssh %s@%s: %w", t.User, t.Address, err)
				}
				return 0, nil
			}
			if ws, ok := ee.Sys().(syscall.WaitStatus); ok && ws.Signaled() {
				return signalStatus(ws.Signal()), nil
			}
			switch {
			case ee.ExitCode() == 255 && passed != nil:
				return signalStatus(passed), nil
			case ee.ExitCode() == 255:
				return 255, fmt.Errorf("%w: %s@%s: ssh exited 255: the box did not answer, or the command itself exited 255 (ssh's message, if any, above)", ErrUnreachable, t.User, t.Address)
			}
			return ee.ExitCode(), nil
		}
	}
}

// signalStatus is the exit status a shell gives a command a signal ended: 128 + its number.
func signalStatus(s os.Signal) int {
	if n, ok := s.(syscall.Signal); ok {
		return 128 + int(n)
	}
	return 128 + int(syscall.SIGINT)
}

// localWriter is the command's standard output written here: its first failure kept, and the
// command stopped.
type localWriter struct {
	w    io.Writer
	stop func()
	err  error
}

func (l *localWriter) Write(p []byte) (int, error) {
	n, err := l.w.Write(p)
	if err == nil && n < len(p) {
		err = io.ErrShortWrite
	}
	if err != nil && l.err == nil {
		l.err = err
		l.stop()
	}
	return n, err
}

// localReader is the command's standard input read here: its first failure (not io.EOF) kept, and
// the command stopped.
type localReader struct {
	r    io.Reader
	stop func()
	err  error
}

func (l *localReader) Read(p []byte) (int, error) {
	n, err := l.r.Read(p)
	if err != nil && err != io.EOF && l.err == nil {
		l.err = err
		l.stop()
	}
	return n, err
}

// probeKey is what a probe's verdict depends on: the program, and the host's entry in its
// configuration (Host and Match blocks).
type probeKey struct{ bin, address, user, keyFile string }

// probed holds each probeKey's verdict once ssh read its options: whether KnownHostsCommand is left
// out. A refusal is not kept: the next run probes again.
var probed sync.Map

// probe has ssh read argv's options without connecting (ssh -G), once per program and host in the
// process, and returns the command line to run. An ssh that does not know KnownHostsCommand (before
// OpenSSH 8.5) runs none, so the option is left out for it; any other option ssh does not read
// refuses the run here, naming the fix, before a run whose failure would read as the box's.
func (s SSH) probe(ctx context.Context, t Target, argv []string) ([]string, error) {
	key := probeKey{bin: argv[0], address: t.Address, user: t.User, keyFile: t.KeyFile}
	if drop, ok := probed.Load(key); ok {
		if drop.(bool) {
			argv = withoutKnownHostsCommand(argv)
		}
		return argv, nil
	}
	read := func(argv []string) (string, error) {
		var errb bytes.Buffer
		c := exec.CommandContext(ctx, argv[0], append([]string{"-G"}, argv[1:]...)...)
		c.Env = env.Child()
		c.Stderr = &limitedBuffer{b: &errb}
		err := c.Run()
		return strings.TrimSpace(errb.String()), err
	}
	msg, err := read(argv)
	drop := false
	var ee *exec.ExitError
	if errors.As(err, &ee) && strings.Contains(strings.ToLower(msg), "bad configuration option: knownhostscommand") {
		drop, argv = true, withoutKnownHostsCommand(argv)
		msg, err = read(argv)
	}
	switch {
	case err == nil:
		probed.Store(key, drop)
		return argv, nil
	case errors.Is(err, exec.ErrNotFound):
		return nil, fmt.Errorf("ssh is not installed here, and the boxes are reached over SSH: %w", err)
	case errors.As(err, &ee):
		return nil, fmt.Errorf("ssh here does not read the options that make the box's pinned key the only one it trusts (ssh -G exited %d: %s): fix what ssh says — its configuration (~/.ssh/config, /etc/ssh/ssh_config), or an ssh too old for these options — and run again", ee.ExitCode(), msg)
	}
	return nil, fmt.Errorf("ssh -G: %w", err)
}

// withoutKnownHostsCommand is argv without -o KnownHostsCommand=none among ssh's options (before
// "--": the host and the command are kept as they are).
func withoutKnownHostsCommand(argv []string) []string {
	out := make([]string, 0, len(argv))
	for n := 0; n < len(argv); n++ {
		if argv[n] == "--" {
			return append(out, argv[n:]...)
		}
		if argv[n] == "-o" && n+1 < len(argv) && argv[n+1] == "KnownHostsCommand=none" {
			n++
			continue
		}
		out = append(out, argv[n])
	}
	return out
}

// limitedBuffer keeps the first 64 KiB written.
type limitedBuffer struct{ b *bytes.Buffer }

func (l *limitedBuffer) Write(p []byte) (int, error) {
	if room := 64<<10 - l.b.Len(); room > 0 {
		if len(p) > room {
			l.b.Write(p[:room])
		} else {
			l.b.Write(p)
		}
	}
	return len(p), nil
}

// keyPathChar is the index of the first character ssh reads in a key file's path (it expands % and $
// in an option's value, and reads " and \ as quoting), or -1.
func keyPathChar(path string) int { return strings.IndexAny(path, `%$"\`) }

// Ctl is `<ctl_path> vm kit take` run here.
type Ctl struct{}

// TakeArgs is the argument list of a take: the host, the kit on standard input, the code on file
// descriptor 3, the link's settings. No secret is in it. `vm kit take --ssh-key` names the public
// key, and ssh is given the private key beside it (its name without .pub): t.KeyFile is that
// private key.
func TakeArgs(t Target) []string {
	return []string{"vm", "kit", "take", t.Address, "-", "--kit-code-file", "/dev/fd/3",
		"--known-hosts-line", t.HostKey, "--user", t.User, "--ssh-key", t.KeyFile + ".pub", "--no-input"}
}

// Take runs ctlPath with TakeArgs: the kit on its standard input, the code written to a pipe it
// reads as file descriptor 3.
func (Ctl) Take(ctx context.Context, ctlPath string, t Target, kit []byte, code string) error {
	if priv, ok := strings.CutSuffix(t.KeyFile, ".pub"); ok {
		return fmt.Errorf("SSH_KEY_FILE %s: the private key the boxes admit, not its .pub: set SSH_KEY_FILE=%s", t.KeyFile, priv)
	}
	if i := keyPathChar(t.KeyFile); i >= 0 {
		return fmt.Errorf("SSH_KEY_FILE %s: ssh reads %q in a key's path: move the key to a path without %%, $, \" or \\", t.KeyFile, t.KeyFile[i])
	}
	r, w, err := os.Pipe()
	if err != nil {
		return err
	}
	defer r.Close()
	go func() {
		_, _ = w.Write([]byte(code))
		w.Close()
	}()
	var errb bytes.Buffer
	c := exec.CommandContext(ctx, ctlPath, TakeArgs(t)...)
	c.Env = env.Child()
	c.Stdin = bytes.NewReader(kit)
	c.Stdout, c.Stderr = &errb, &errb
	c.ExtraFiles = []*os.File{r}
	if err := c.Run(); err != nil {
		return fmt.Errorf("%s vm kit take %s: %w: %s", ctlPath, t.Address, err, strings.TrimSpace(errb.String()))
	}
	return nil
}
