// Package ui is stowage-deploy's terminal: styled step lines, tables, confirmations and prompts,
// the plan's changes, OpenTofu's errors, and a live progress line while a run goes on. It is the
// only package that styles output, draws or asks (lipgloss, bubbles, bubbletea, huh): every other
// one prints through it.
//
// One rule decides styled or plain, for each stream on its own (Styled): styled only on a
// terminal, never in accessible mode (ACCESSIBLE set to a non-empty value, or TERM=dumb) and never
// with NO_COLOR set (to any value, even empty). The live progress line needs a terminal out of
// accessible mode alone (Live): NO_COLOR takes its colours. Plain output is the text scripts read:
// each helper here prints it unchanged whatever the styles do.
package ui

import (
	"fmt"
	"os"

	"github.com/charmbracelet/lipgloss"
	"golang.org/x/term"
)

// Accessible is whether the environment asks for plain, line-by-line output and prompts:
// ACCESSIBLE set to a non-empty value, or TERM=dumb. lookupEnv is os.LookupEnv but in tests.
func Accessible(lookupEnv func(string) (string, bool)) bool {
	a, _ := lookupEnv("ACCESSIBLE")
	t, _ := lookupEnv("TERM")
	return a != "" || t == "dumb"
}

// Styled is whether a stream gets styled output: it is a terminal, the environment does not ask
// for accessible mode (Accessible) and NO_COLOR is unset (https://no-color.org; set even empty, it
// turns styles off).
func Styled(terminal bool, lookupEnv func(string) (string, bool)) bool {
	if !terminal || Accessible(lookupEnv) {
		return false
	}
	_, noColor := lookupEnv("NO_COLOR")
	return !noColor
}

// Live is whether a stream gets a live display (a spinner, a progress line): it is a terminal and
// the environment does not ask for accessible mode. NO_COLOR takes its colours alone.
func Live(terminal bool, lookupEnv func(string) (string, bool)) bool {
	return terminal && !Accessible(lookupEnv)
}

// Printer styles text for one stream, when that stream is Styled.
type Printer struct {
	on, live bool
	r        *lipgloss.Renderer
}

func printer(f *os.File) Printer {
	tty := term.IsTerminal(int(f.Fd()))
	return Printer{on: Styled(tty, os.LookupEnv), live: Live(tty, os.LookupEnv), r: lipgloss.NewRenderer(f)}
}

var (
	// Out styles what is printed on standard output: listings, a check's lines, a changelog.
	Out = printer(os.Stdout)
	// Err styles what is printed on standard error: steps, warnings, plans, errors, the help, the
	// live progress line and the prompts.
	Err = printer(os.Stderr)
)

// On is whether p styles its text.
func (p Printer) On() bool { return p.on }

var stdinTTY = term.IsTerminal(int(os.Stdin.Fd()))

// Prompting is whether the operator can be asked: stdin a terminal (a run piped to tee still
// asks).
var Prompting = stdinTTY

// Interactive is whether the live progress line runs: keys read from stdin, drawn on stderr
// (Live), coloured when stderr is Styled.
var Interactive = stdinTTY && Err.live

var (
	colBlue   = lipgloss.AdaptiveColor{Light: "#1d4ed8", Dark: "#60a5fa"}
	colGreen  = lipgloss.AdaptiveColor{Light: "#15803d", Dark: "#4ade80"}
	colYellow = lipgloss.AdaptiveColor{Light: "#a16207", Dark: "#facc15"}
	colRed    = lipgloss.AdaptiveColor{Light: "#b91c1c", Dark: "#f87171"}
	colDim    = lipgloss.AdaptiveColor{Light: "#6b7280", Dark: "#9ca3af"}
	colAccent = lipgloss.AdaptiveColor{Light: "#7c3aed", Dark: "#c4b5fd"}
)

// style is colour c on p's stream; with p plain, a style that adds nothing (the spinner's).
func (p Printer) style(c lipgloss.TerminalColor) lipgloss.Style {
	if !p.on {
		return lipgloss.NewStyle()
	}
	return p.r.NewStyle().Foreground(c)
}

// paint is s in colour c, bold too when bold; s itself, as written, when p is plain.
func (p Printer) paint(c lipgloss.TerminalColor, bold bool, s string) string {
	if !p.on {
		return s
	}
	st := p.r.NewStyle().Bold(bold)
	if c != nil {
		st = st.Foreground(c)
	}
	return st.Render(s)
}

// Bold is s in bold.
func (p Printer) Bold(s string) string { return p.paint(nil, true, s) }

// Dim is s dimmed.
func (p Printer) Dim(s string) string { return p.paint(colDim, false, s) }

// Green is s in green: done, on.
func (p Printer) Green(s string) string { return p.paint(colGreen, false, s) }

// Yellow is s in yellow: a warning.
func (p Printer) Yellow(s string) string { return p.paint(colYellow, false, s) }

// Red is s in red: a failure.
func (p Printer) Red(s string) string { return p.paint(colRed, false, s) }

// Accent is s in the accent colour: a name, a heading.
func (p Printer) Accent(s string) string { return p.paint(colAccent, false, s) }

func line(mark string, c lipgloss.TerminalColor, msg string) {
	fmt.Fprintf(os.Stderr, "%s %s\n", Err.paint(c, true, mark), msg)
}

// Say is a step.
func Say(f string, a ...any) { line("▸", colBlue, fmt.Sprintf(f, a...)) }

// Ok is a step done.
func Ok(f string, a ...any) { line("✔", colGreen, fmt.Sprintf(f, a...)) }

// Warn is a warning.
func Warn(f string, a ...any) { line("!", colYellow, Err.Yellow(fmt.Sprintf(f, a...))) }

// Fail is a failure the command reports and may go on from.
func Fail(f string, a ...any) { line("✖", colRed, Err.Red(fmt.Sprintf(f, a...))) }
