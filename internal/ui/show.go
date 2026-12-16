package ui

import (
	"fmt"
	"io"
	"os"
	"regexp"
	"strings"

	"github.com/charmbracelet/lipgloss"
	"github.com/charmbracelet/lipgloss/table"
)

var ansi = regexp.MustCompile(`\x1b\[[0-9;]*m`)

// StripANSI is s without its colour codes.
func StripANSI(s string) string { return ansi.ReplaceAllString(s, "") }

// ErrorBlocks are the errors and warnings OpenTofu wrote to a run's log, each block as written,
// without its box (OpenTofu draws one in colour mode: ╷ │ ╵). None when it wrote none.
func ErrorBlocks(log string) []string {
	var blocks []string
	var cur []string
	on := false
	for _, l := range strings.Split(StripANSI(log), "\n") {
		t := strings.TrimPrefix(strings.TrimPrefix(l, "│"), " ")
		switch {
		case strings.HasPrefix(strings.TrimLeft(l, "│╷╵ "), "Error: "), strings.HasPrefix(strings.TrimLeft(l, "│╷╵ "), "Warning: "):
			if on && len(cur) > 0 {
				blocks = append(blocks, strings.TrimRight(strings.Join(cur, "\n"), "\n "))
			}
			on, cur = true, []string{strings.TrimLeft(l, "│╷╵ ")}
		case on && strings.HasPrefix(l, "╵"):
			blocks = append(blocks, strings.TrimRight(strings.Join(cur, "\n"), "\n "))
			on, cur = false, nil
		case on:
			cur = append(cur, t)
		}
	}
	if on && len(cur) > 0 {
		blocks = append(blocks, strings.TrimRight(strings.Join(cur, "\n"), "\n "))
	}
	return blocks
}

// ShowErrors prints a failed run's errors (a red box each; warnings yellow), else its last lines,
// then where the whole run is.
func ShowErrors(logPath string) {
	data, _ := os.ReadFile(logPath)
	blocks := ErrorBlocks(string(data))
	if len(blocks) == 0 {
		lines := strings.Split(strings.TrimRight(StripANSI(string(data)), "\n"), "\n")
		if len(lines) > 20 {
			lines = lines[len(lines)-20:]
		}
		blocks = []string{strings.Join(lines, "\n")}
	}
	for _, b := range blocks {
		c := colRed
		if strings.HasPrefix(b, "Warning: ") {
			c = colYellow
		}
		fmt.Fprintln(os.Stderr, Err.box(b, c))
	}
	fmt.Fprintln(os.Stderr, Err.Dim("  the whole run: "+logPath))
}

// box is s in a rounded border of colour c (plain, indented, when p is plain).
func (p Printer) box(s string, c lipgloss.TerminalColor) string {
	if !p.on {
		return "  " + strings.ReplaceAll(s, "\n", "\n  ")
	}
	return p.r.NewStyle().Border(lipgloss.RoundedBorder()).BorderForeground(c).Padding(0, 1).Render(s)
}

// Change is one resource a plan changes.
type Change struct {
	Action  string // create, update, delete, or a replacement ("delete,create", "create,delete")
	Address string
}

// ShowPlan prints a plan's changes by action — + made, ~ changed, ± replaced, - destroyed, ⊘
// forgotten (out of the state, kept in the cloud) — and their counts; outputs alone, when nothing
// else changes.
func ShowPlan(changes []Change, outputs []string) { Err.showPlan(os.Stderr, changes, outputs) }

func (p Printer) showPlan(w io.Writer, changes []Change, outputs []string) {
	var add, chg, rep, del, fgt int
	for _, c := range changes {
		switch c.Action {
		case "create":
			add++
			fmt.Fprintln(w, "  "+p.Green("+ "+c.Address))
		case "update":
			chg++
			fmt.Fprintln(w, "  "+p.Yellow("~ "+c.Address))
		case "delete":
			del++
			fmt.Fprintln(w, "  "+p.Red("- "+c.Address))
		case "forget":
			fgt++
			fmt.Fprintln(w, "  "+p.Yellow("⊘ "+c.Address)+p.Dim(" (forgotten: kept in the cloud)"))
		default:
			rep++
			fmt.Fprintln(w, "  "+p.Red("± "+c.Address)+p.Dim(" (replaced)"))
		}
	}
	if len(changes) == 0 && len(outputs) > 0 {
		fmt.Fprintln(w, "  "+p.Yellow("~ outputs: "+strings.Join(outputs, ", ")))
		return
	}
	summary := fmt.Sprintf("%d to add, %d to change, %d to replace, %d to destroy", add, chg, rep, del)
	if fgt > 0 {
		summary += fmt.Sprintf(", %d to forget", fgt)
	}
	fmt.Fprintln(w, "  "+p.Bold(summary))
}

// Table renders rows under headers for p's stream: a rounded table when styled, aligned columns
// otherwise.
func (p Printer) Table(headers []string, rows [][]string) string {
	if !p.on {
		w := make([]int, len(headers))
		for i, h := range headers {
			w[i] = len(h)
		}
		for _, r := range rows {
			for i, c := range r {
				if n := lipgloss.Width(c); n > w[i] {
					w[i] = n
				}
			}
		}
		var b strings.Builder
		write := func(r []string) {
			for i, c := range r {
				if i == len(r)-1 {
					b.WriteString(c)
				} else {
					b.WriteString(c + strings.Repeat(" ", w[i]-lipgloss.Width(c)+2))
				}
			}
			b.WriteString("\n")
		}
		write(headers)
		for _, r := range rows {
			write(r)
		}
		return strings.TrimRight(b.String(), "\n")
	}
	return table.New().
		Border(lipgloss.RoundedBorder()).
		BorderStyle(p.r.NewStyle().Foreground(colDim)).
		Headers(headers...).
		Rows(rows...).
		StyleFunc(func(row, _ int) lipgloss.Style {
			s := p.r.NewStyle().Padding(0, 1)
			if row == table.HeaderRow {
				return s.Bold(true).Foreground(colAccent)
			}
			return s
		}).String()
}
