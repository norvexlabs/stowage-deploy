package main

import (
	"fmt"
	"os"
	"strings"

	"github.com/spf13/cobra"

	"github.com/norvexlabs/stowage-deploy/internal/ui"
)

// groups is the help's commands, grouped.
var groups = []struct {
	title string
	cmds  []string
}{
	{"Deployments", []string{"list", "show", "create", "add", "remove", "check", "stop", "start", "reconfigure", "upgrade", "credentials", "rekey"}},
	{"Disaster recovery", []string{"backup", "restore", "adopt", "bootstrap", "recipients"}},
	{"First start", []string{"init", "doctor"}},
	{"Releases and templates", []string{"releases", "changelog", "pin", "templates"}},
	{"Troubleshooting", []string{"logs", "tf", "ssh", "unlock", "version"}},
}

// help is stowage-deploy's help: grouped, styled; a command's own help lists its flags.
func help(c *cobra.Command, _ []string) {
	if c.HasParent() {
		fmt.Fprintf(os.Stderr, "%s\n\n%s %s\n", ui.Err.Bold(c.Short), ui.Err.Accent("Usage:"), "stowage-deploy "+c.Use)
		if c.Long != "" {
			fmt.Fprintf(os.Stderr, "\n%s\n", c.Long)
		}
		if f := c.LocalFlags().FlagUsages(); f != "" {
			fmt.Fprintf(os.Stderr, "\n%s\n%s", ui.Err.Accent("Options:"), f)
		}
		return
	}
	var b strings.Builder
	fmt.Fprintf(&b, "%s — stacks of Stowage releases on clouds\n\n", ui.Err.Bold("stowage-deploy"))
	fmt.Fprintf(&b, "%s stowage-deploy [-v] [-y] <command> [arguments]\n", ui.Err.Accent("Usage:"))
	b.WriteString("  -v, --verbose   stream OpenTofu's whole output (else to .cache/logs/)\n")
	b.WriteString("  -y, --yes       apply without asking\n")
	for _, g := range groups {
		fmt.Fprintf(&b, "\n%s\n", ui.Err.Bold(g.title))
		for _, name := range g.cmds {
			for _, sub := range c.Commands() {
				if sub.Name() == name {
					fmt.Fprintf(&b, "  %s %s\n", ui.Err.Accent(fmt.Sprintf("%-46s", sub.Use)), sub.Short)
				}
			}
		}
	}
	b.WriteString("\n" + ui.Err.Dim("Each change shows its plan's resources (+ made, ~ changed, ± replaced, - destroyed), then asks.") + "\n")
	fmt.Fprint(os.Stderr, b.String())
}
