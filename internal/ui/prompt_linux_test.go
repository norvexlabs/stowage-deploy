//go:build linux

package ui

import (
	"errors"
	"os"
	"strconv"
	"strings"
	"syscall"
	"testing"
	"time"

	"golang.org/x/sys/unix"
)

// pty is a pseudo-terminal: its controlling side, and the terminal a reader reads.
func pty(t *testing.T) (ctl, tty *os.File) {
	t.Helper()
	ctl, err := os.OpenFile("/dev/ptmx", os.O_RDWR, 0)
	if err != nil {
		t.Skipf("no pseudo-terminal: %v", err)
	}
	t.Cleanup(func() { ctl.Close() })
	if err := unix.IoctlSetPointerInt(int(ctl.Fd()), unix.TIOCSPTLCK, 0); err != nil {
		t.Fatal(err)
	}
	n, err := unix.IoctlGetInt(int(ctl.Fd()), unix.TIOCGPTN)
	if err != nil {
		t.Fatal(err)
	}
	tty, err = os.OpenFile("/dev/pts/"+strconv.Itoa(n), os.O_RDWR|unix.O_NOCTTY, 0)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { tty.Close() })
	return ctl, tty
}

func echoing(t *testing.T, tty *os.File) bool {
	t.Helper()
	st, err := unix.IoctlGetTermios(int(tty.Fd()), unix.TCGETS)
	if err != nil {
		t.Fatal(err)
	}
	return st.Lflag&unix.ECHO != 0
}

// waitEcho waits until the terminal's echo is on (want) or off.
func waitEcho(t *testing.T, tty *os.File, want bool) {
	t.Helper()
	for i := 0; echoing(t, tty) != want; i++ {
		if i > 2000 {
			t.Fatalf("echo never %t", want)
		}
		time.Sleep(time.Millisecond)
	}
}

type answer struct {
	v   string
	err error
}

// A secret is read with echo off, and the echo is back once it is read; a plain line keeps it.
func TestASecretIsReadWithoutEcho(t *testing.T) {
	t.Parallel()
	for _, secret := range []bool{true, false} {
		ctl, tty := pty(t)
		var w strings.Builder
		done := make(chan answer, 1)
		go func() { v, err := readLine(tty, &w, "--pw ", secret, make(chan os.Signal)); done <- answer{v, err} }()
		if secret {
			waitEcho(t, tty, false)
		}
		if _, err := ctl.Write([]byte("s3cret\n")); err != nil {
			t.Fatal(err)
		}
		r := <-done
		if r.err != nil || r.v != "s3cret" {
			t.Fatalf("secret %t: %q %v", secret, r.v, r.err)
		}
		want := "--pw "
		if secret {
			want += "\n"
		}
		if !echoing(t, tty) || w.String() != want {
			t.Fatalf("secret %t: echo %t, prompt %q", secret, echoing(t, tty), w.String())
		}
	}
}

// An interrupt, even one already there when the question starts, gives the terminal its echo
// back and aborts the question.
func TestAnInterruptedSecretGivesTheEchoBack(t *testing.T) {
	t.Parallel()
	_, tty := pty(t)
	sig := make(chan os.Signal, 1)
	sig <- os.Interrupt
	if _, err := readLine(tty, &strings.Builder{}, "--pw ", true, sig); !errors.Is(err, ErrAborted) {
		t.Fatalf("got %v, want ErrAborted", err)
	}
	if !echoing(t, tty) {
		t.Fatal("the terminal is left without echo")
	}
}

// Ctrl-D on an empty line aborts the question: never an empty answer.
func TestTheInputsEndAbortsTheQuestion(t *testing.T) {
	t.Parallel()
	for _, secret := range []bool{true, false} {
		ctl, tty := pty(t)
		done := make(chan answer, 1)
		go func() {
			v, err := readLine(tty, &strings.Builder{}, "--domain ", secret, make(chan os.Signal))
			done <- answer{v, err}
		}()
		if secret {
			waitEcho(t, tty, false)
		}
		if _, err := ctl.Write([]byte{4}); err != nil { // VEOF
			t.Fatal(err)
		}
		if r := <-done; !errors.Is(r.err, ErrAborted) {
			t.Fatalf("secret %t: got %q %v, want ErrAborted", secret, r.v, r.err)
		}
		if !echoing(t, tty) {
			t.Fatalf("secret %t: the terminal is left without echo", secret)
		}
	}
}

// asking runs f with standard input and error the terminal tty, plain and able to prompt; it
// swaps process-wide state, so its tests are never parallel.
func asking(t *testing.T, tty *os.File, f func()) {
	t.Helper()
	stdin, stderr, e, prompting := os.Stdin, os.Stderr, Err, Prompting
	os.Stdin, os.Stderr, Err, Prompting = tty, tty, Printer{}, true
	defer func() { os.Stdin, os.Stderr, Err, Prompting = stdin, stderr, e, prompting }()
	f()
}

// A plain confirmation reads its answer; Ctrl-D ends it, aborted, never a "no".
func TestAPlainConfirmationIsAnsweredOrAborted(t *testing.T) {
	for _, c := range []struct {
		in   []byte
		yes  bool
		fail error
	}{{[]byte("y\n"), true, nil}, {[]byte("n\n"), false, nil}, {[]byte{4}, false, ErrAborted}} {
		ctl, tty := pty(t)
		if _, err := ctl.Write(c.in); err != nil {
			t.Fatal(err)
		}
		asking(t, tty, func() {
			yes, err := Confirm("apply?", false)
			if yes != c.yes || !errors.Is(err, c.fail) {
				t.Errorf("%q: %t %v, want %t %v", c.in, yes, err, c.yes, c.fail)
			}
		})
	}
}

// A quit (Ctrl-\) or a hang-up at a secret question aborts it and gives the echo back: never
// the default action, which ends the process with the terminal silent.
func TestAQuitOrAHangUpAtASecretGivesTheEchoBack(t *testing.T) {
	for _, s := range []syscall.Signal{syscall.SIGQUIT, syscall.SIGHUP, syscall.SIGINT, syscall.SIGTERM} {
		_, tty := pty(t)
		asking(t, tty, func() {
			done := make(chan error, 1)
			go func() { _, err := Ask("--pw", true); done <- err }()
			waitEcho(t, tty, false)
			// plainAsk registers its handler before it turns echo off: the signal is caught.
			if err := syscall.Kill(os.Getpid(), s); err != nil {
				t.Fatal(err)
			}
			if err := <-done; !errors.Is(err, ErrAborted) {
				t.Errorf("%v: got %v, want ErrAborted", s, err)
			}
			if !echoing(t, tty) {
				t.Errorf("%v: the terminal is left without echo", s)
			}
		})
	}
}

// A secret's echo, turned on while the job was stopped, is off again once it resumes (SIGCONT).
func TestAResumedSecretTurnsItsEchoOffAgain(t *testing.T) {
	t.Parallel()
	ctl, tty := pty(t)
	sig := make(chan os.Signal, 1)
	done := make(chan answer, 1)
	go func() { v, err := readLine(tty, &strings.Builder{}, "--pw ", true, sig); done <- answer{v, err} }()
	waitEcho(t, tty, false)
	st, err := unix.IoctlGetTermios(int(tty.Fd()), unix.TCGETS)
	if err != nil {
		t.Fatal(err)
	}
	st.Lflag |= unix.ECHO // the shell's modes while the job was stopped
	if err := unix.IoctlSetTermios(int(tty.Fd()), unix.TCSETS, st); err != nil {
		t.Fatal(err)
	}
	sig <- syscall.SIGCONT
	waitEcho(t, tty, false)
	if _, err := ctl.Write([]byte("s3cret\n")); err != nil {
		t.Fatal(err)
	}
	if r := <-done; r.err != nil || r.v != "s3cret" {
		t.Fatalf("%q %v", r.v, r.err)
	}
	if !echoing(t, tty) {
		t.Fatal("the terminal is left without echo")
	}
}

// A signal that ends a question, waiting when the answer came, aborts it: never lost. A resume
// alone does not.
func TestASignalWaitingWithTheAnswerAbortsIt(t *testing.T) {
	t.Parallel()
	for _, c := range []struct {
		sigs []os.Signal
		want error
	}{{nil, nil}, {[]os.Signal{syscall.SIGCONT}, nil}, {[]os.Signal{syscall.SIGTERM}, ErrAborted}, {[]os.Signal{syscall.SIGCONT, syscall.SIGHUP}, ErrAborted}} {
		sig := make(chan os.Signal, 2)
		for _, s := range c.sigs {
			sig <- s
		}
		v, err := settle(sig, "y", nil)
		if !errors.Is(err, c.want) || (c.want == nil && v != "y") {
			t.Errorf("%v: %q %v, want %v", c.sigs, v, err, c.want)
		}
	}
}
