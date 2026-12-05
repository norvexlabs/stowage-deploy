// Package ui is stowage-deploy's terminal: styled step lines, tables, confirmations, the plan's changes,
// OpenTofu's errors, and a live progress line while a run goes on. On a terminal it is styled
// (lipgloss, bubbletea, huh); on a pipe or with NO_COLOR set it is plain lines.
package ui

import (
	"fmt"
	"os"

	"github.com/charmbracelet/lipgloss"
	"golang.org/x/term"
)

var (
	stdinTTY  = term.IsTerminal(int(os.Stdin.Fd()))
	stderrTTY = term.IsTerminal(int(os.Stderr.Fd())) && os.Getenv("TERM") != "dumb"
)

// Prompting is whether the operator can be asked: stdin a terminal (a run piped to tee still
// asks).
var Prompting = stdinTTY

// Interactive is whether the live progress line runs: keys read from stdin, drawn on stderr.
var Interactive = stdinTTY && stderrTTY

// Styled is whether output is coloured: stderr a terminal, never with NO_COLOR.
var Styled = stderrTTY && os.Getenv("NO_COLOR") == ""

var (
	colBlue   = lipgloss.AdaptiveColor{Light: "#1d4ed8", Dark: "#60a5fa"}
	colGreen  = lipgloss.AdaptiveColor{Light: "#15803d", Dark: "#4ade80"}
	colYellow = lipgloss.AdaptiveColor{Light: "#a16207", Dark: "#facc15"}
	colRed    = lipgloss.AdaptiveColor{Light: "#b91c1c", Dark: "#f87171"}
	colDim    = lipgloss.AdaptiveColor{Light: "#6b7280", Dark: "#9ca3af"}
	colAccent = lipgloss.AdaptiveColor{Light: "#7c3aed", Dark: "#c4b5fd"}
)

func style(c lipgloss.TerminalColor) lipgloss.Style {
	if !Styled {
		return lipgloss.NewStyle()
	}
	return lipgloss.NewStyle().Foreground(c)
}

// Styles, applied only when Styled.
var (
	Bold   = func(s string) string { return styleBold().Render(s) }
	Dim    = func(s string) string { return style(colDim).Render(s) }
	Green  = func(s string) string { return style(colGreen).Render(s) }
	Yellow = func(s string) string { return style(colYellow).Render(s) }
	Red    = func(s string) string { return style(colRed).Render(s) }
	Accent = func(s string) string { return style(colAccent).Render(s) }
)

func styleBold() lipgloss.Style {
	if !Styled {
		return lipgloss.NewStyle()
	}
	return lipgloss.NewStyle().Bold(true)
}

func line(mark string, c lipgloss.TerminalColor, msg string) {
	fmt.Fprintf(os.Stderr, "%s %s\n", style(c).Bold(Styled).Render(mark), msg)
}

// Say is a step.
func Say(f string, a ...any) { line("▸", colBlue, fmt.Sprintf(f, a...)) }

// Ok is a step done.
func Ok(f string, a ...any) { line("✔", colGreen, fmt.Sprintf(f, a...)) }

// Warn is a warning.
func Warn(f string, a ...any) { line("!", colYellow, Yellow(fmt.Sprintf(f, a...))) }

// Fail is a failure the command reports and may go on from.
func Fail(f string, a ...any) { line("✖", colRed, Red(fmt.Sprintf(f, a...))) }
