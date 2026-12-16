package ui

import (
	"errors"
	"fmt"
	"io"
	"os"
	"os/signal"
	"strings"
	"syscall"

	"github.com/charmbracelet/huh"
	"golang.org/x/term"
)

// ErrAborted is a question the operator left: Ctrl-C, Ctrl-D, a termination.
var ErrAborted = errors.New("aborted")

// form runs one field as a huh form drawn on standard error (styled).
func form(f huh.Field) error {
	return huh.NewForm(huh.NewGroup(f)).WithShowHelp(false).WithOutput(os.Stderr).Run()
}

// Ask asks for a value titled title, not echoed when secret: a huh form when standard error is
// styled, else a plain line. Only when Prompting.
func Ask(title string, secret bool) (string, error) {
	if !Err.on {
		return plainAsk(title+" ", "", secret)
	}
	var v string
	in := huh.NewInput().Title(title).Value(&v)
	if secret {
		in = in.EchoMode(huh.EchoModePassword)
	}
	err := form(in)
	return v, err
}

// Typed asks the operator to type want to confirm question: whether they did. Only when Prompting.
func Typed(question, description, want string) (bool, error) {
	var typed string
	var err error
	if !Err.on {
		typed, err = plainAsk(question+" ", description, false)
	} else {
		err = form(huh.NewInput().Title(question).Description(description).Value(&typed))
	}
	return err == nil && typed == want, err
}

// Confirm asks a yes/no question on the terminal: yes with --yes (assumeYes), an error without a
// terminal to ask on.
func Confirm(question string, assumeYes bool) (bool, error) {
	if assumeYes {
		return true, nil
	}
	if !Prompting {
		return false, fmt.Errorf("no terminal to confirm on: --yes")
	}
	if !Err.on {
		a, err := plainAsk(question+" [y/N] ", "", false)
		if err != nil {
			return false, err
		}
		a = strings.TrimSpace(a)
		return a == "y" || a == "Y" || a == "yes", nil
	}
	var yes bool
	err := form(huh.NewConfirm().Title(question).Affirmative("Yes").Negative("No").Value(&yes))
	return yes, err
}

// questionSignals end a plain question (ErrAborted), caught so that its terminal is given back.
var questionSignals = []os.Signal{os.Interrupt, syscall.SIGTERM, syscall.SIGQUIT, syscall.SIGHUP}

// plainAsk is a question as plain lines, its description first, written where the operator sees
// it (questionOut) and read from standard input; an interrupt, a quit, a hang-up or a termination
// aborts it, even one that comes with the answer.
func plainAsk(prompt, description string, secret bool) (string, error) {
	sig := make(chan os.Signal, 8)
	signal.Notify(sig, append(questionSignals, syscall.SIGCONT)...)
	w, done := questionOut()
	defer done()
	if description != "" {
		fmt.Fprintln(w, description)
	}
	v, err := readLine(os.Stdin, w, prompt, secret, sig)
	signal.Stop(sig)
	return settle(sig, v, err)
}

// settle is an answer read, unless a signal that ends a question is waiting in sig: then
// ErrAborted, the signal never lost.
func settle(sig <-chan os.Signal, v string, err error) (string, error) {
	for {
		select {
		case s := <-sig:
			if s != syscall.SIGCONT {
				return "", ErrAborted
			}
		default:
			return v, err
		}
	}
}

// questionOut is where a plain question is written: standard error when it is a terminal, else
// the controlling terminal the answer is typed on (standard error redirected to a file), else
// standard error.
func questionOut() (io.Writer, func()) {
	if term.IsTerminal(int(os.Stderr.Fd())) {
		return os.Stderr, func() {}
	}
	if f, err := os.OpenFile("/dev/tty", os.O_WRONLY, 0); err == nil {
		return f, func() { f.Close() }
	}
	return os.Stderr, func() {}
}

// readLine writes prompt to w and reads one line from in, its echo turned off first when secret
// (again after a SIGCONT on sig: a job stopped and resumed) and given back however the read ends.
// Any other signal on sig, or the input's end before a whole line (Ctrl-D), is ErrAborted: the
// operator left the question, they did not answer it empty.
func readLine(in *os.File, w io.Writer, prompt string, secret bool, sig <-chan os.Signal) (string, error) {
	again := func() {}
	if secret {
		restore, off, err := echoOff(int(in.Fd()))
		if err != nil {
			return "", fmt.Errorf("no terminal to read a secret on: %w", err)
		}
		defer restore()
		again = off
	}
	fmt.Fprint(w, prompt)
	type read struct {
		line string
		err  error
	}
	got := make(chan read, 1)
	go func() {
		var b []byte
		one := make([]byte, 1)
		for {
			n, err := in.Read(one)
			if n == 1 {
				if one[0] == '\n' {
					got <- read{strings.TrimSuffix(string(b), "\r"), nil}
					return
				}
				b = append(b, one[0])
			}
			if err != nil {
				got <- read{"", err}
				return
			}
		}
	}()
	for {
		select {
		case r := <-got:
			if secret {
				fmt.Fprintln(w)
			}
			if errors.Is(r.err, io.EOF) {
				return "", ErrAborted
			}
			return r.line, r.err
		case s := <-sig:
			if s == syscall.SIGCONT {
				again()
				continue
			}
			fmt.Fprintln(w)
			return "", ErrAborted
		}
	}
}
