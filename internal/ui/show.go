package ui

import (
	"bufio"
	"fmt"
	"io"
	"os"
	"regexp"
	"strings"

	"github.com/charmbracelet/huh"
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
		fmt.Fprintln(os.Stderr, Box(b, c))
	}
	fmt.Fprintln(os.Stderr, Dim("  the whole run: "+logPath))
}

// Box is s in a rounded border of colour c (plain, indented, when not Styled).
func Box(s string, c lipgloss.TerminalColor) string {
	if !Styled {
		return "  " + strings.ReplaceAll(s, "\n", "\n  ")
	}
	return lipgloss.NewStyle().Border(lipgloss.RoundedBorder()).BorderForeground(c).Padding(0, 1).Render(s)
}

// Change is one resource a plan changes.
type Change struct {
	Action  string // create, update, delete, or a replacement ("delete,create", "create,delete")
	Address string
}

// ShowPlan prints a plan's changes by action — + made, ~ changed, ± replaced, - destroyed, ⊘
// forgotten (out of the state, kept in the cloud) — and their counts; outputs alone, when nothing
// else changes.
func ShowPlan(changes []Change, outputs []string) { showPlan(os.Stderr, changes, outputs) }

func showPlan(w io.Writer, changes []Change, outputs []string) {
	var add, chg, rep, del, fgt int
	for _, c := range changes {
		switch c.Action {
		case "create":
			add++
			fmt.Fprintln(w, "  "+Green("+ "+c.Address))
		case "update":
			chg++
			fmt.Fprintln(w, "  "+Yellow("~ "+c.Address))
		case "delete":
			del++
			fmt.Fprintln(w, "  "+Red("- "+c.Address))
		case "forget":
			fgt++
			fmt.Fprintln(w, "  "+Yellow("⊘ "+c.Address)+Dim(" (forgotten: kept in the cloud)"))
		default:
			rep++
			fmt.Fprintln(w, "  "+Red("± "+c.Address)+Dim(" (replaced)"))
		}
	}
	if len(changes) == 0 && len(outputs) > 0 {
		fmt.Fprintln(w, "  "+Yellow("~ outputs: "+strings.Join(outputs, ", ")))
		return
	}
	summary := fmt.Sprintf("%d to add, %d to change, %d to replace, %d to destroy", add, chg, rep, del)
	if fgt > 0 {
		summary += fmt.Sprintf(", %d to forget", fgt)
	}
	fmt.Fprintln(w, "  "+Bold(summary))
}

// Table renders rows under headers: a rounded table on a terminal, aligned columns otherwise.
func Table(headers []string, rows [][]string) string {
	if !Styled {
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
		BorderStyle(lipgloss.NewStyle().Foreground(colDim)).
		Headers(headers...).
		Rows(rows...).
		StyleFunc(func(row, _ int) lipgloss.Style {
			s := lipgloss.NewStyle().Padding(0, 1)
			if row == table.HeaderRow {
				return s.Bold(true).Foreground(colAccent)
			}
			return s
		}).String()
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
	var yes bool
	if !Styled {
		fmt.Fprintf(os.Stderr, "%s [y/N] ", question)
		a, _ := bufio.NewReader(os.Stdin).ReadString('\n')
		a = strings.TrimSpace(a)
		return a == "y" || a == "Y" || a == "yes", nil
	}
	err := huh.NewConfirm().Title(question).Affirmative("Yes").Negative("No").Value(&yes).Run()
	return yes, err
}
