// stowage-deploy: stacks of Stowage releases on clouds, each unit an OpenTofu root module of its
// product, from one command.
package main

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"

	"github.com/spf13/cobra"
	"golang.org/x/term"

	"github.com/norvexlabs/stowage-deploy/internal/app"
	"github.com/norvexlabs/stowage-deploy/internal/env"
	"github.com/norvexlabs/stowage-deploy/internal/model"
	"github.com/norvexlabs/stowage-deploy/internal/tofu"
	"github.com/norvexlabs/stowage-deploy/internal/ui"
	"github.com/norvexlabs/stowage-deploy/internal/unit"
)

var (
	yes     bool
	verbose bool
	// version is the release built (the top CHANGELOG.md entry: the Makefile sets it).
	version = "dev"
)

// home is the operator's directory: STOWAGE_DEPLOY_HOME (a leading ~/ the home directory's, as in
// .env), else the first directory from here up holding .env or .env.example. Absolute, as cache is:
// OpenTofu runs in another directory, and would take a relative path of a state from there.
func home() string {
	if h := os.Getenv("STOWAGE_DEPLOY_HOME"); h != "" {
		return absolute(env.Home(h))
	}
	d, err := os.Getwd()
	if err != nil {
		return "."
	}
	for c := d; c != filepath.Dir(c); c = filepath.Dir(c) {
		for _, f := range []string{".env", ".env.example"} {
			if _, err := os.Stat(filepath.Join(c, f)); err == nil {
				return c
			}
		}
	}
	return d
}

// cache is the operator's cache: STOWAGE_DEPLOY_CACHE (~/ as home's), else .cache in the operator's directory.
func cache(h string) string {
	if c := os.Getenv("STOWAGE_DEPLOY_CACHE"); c != "" {
		return absolute(env.Home(c))
	}
	return filepath.Join(h, ".cache")
}

// absolute is p from the working directory (as it is, should that not be known).
func absolute(p string) string {
	if a, err := filepath.Abs(p); err == nil {
		return a
	}
	return p
}

func load() (*app.App, error) {
	h := home()
	a, err := app.Load(h, cache(h))
	if err != nil {
		return nil, err
	}
	a.Yes = yes
	return a, nil
}

// run executes root; -h or --help to a command that reads its own flags prints that command's help.
func run(root *cobra.Command) error {
	cmd, err := root.ExecuteC()
	if errors.Is(err, errHelp) {
		return cmd.Help()
	}
	return err
}

// exitStatus is a remote command's exit status other than 0, which stowage-deploy exits with: the
// command said what went wrong itself.
type exitStatus int

func (e exitStatus) Error() string { return fmt.Sprintf("the command exited %d", int(e)) }

func main() {
	if err := run(newRoot()); err != nil {
		os.Exit(exit(err))
	}
}

// exit is the process's exit status for a run's error, which it says unless it is a remote
// command's status: that status itself; 130 for an interrupt; 1 otherwise.
func exit(err error) int {
	var st exitStatus
	if errors.As(err, &st) {
		return int(st)
	}
	ui.Fail("%v", err)
	if errors.Is(err, ui.ErrInterrupted) {
		return 130
	}
	return 1
}

// commands is every command of docs/operations.md, in the help's groups.
func newRoot() *cobra.Command {
	root := &cobra.Command{
		Use:           "stowage-deploy",
		Short:         "stacks of Stowage releases on clouds",
		SilenceUsage:  true,
		SilenceErrors: true,
		PersistentPreRun: func(*cobra.Command, []string) {
			tofu.Verbose = verbose
		},
	}
	root.PersistentFlags().BoolVarP(&yes, "yes", "y", false, "apply without asking")
	root.PersistentFlags().BoolVarP(&verbose, "verbose", "v", false, "stream OpenTofu's whole output (else to .cache/logs/)")
	root.SetHelpFunc(help)
	root.CompletionOptions.DisableDefaultCmd = true

	// A run's interrupt is handled where the run is (ui.Progress): never a context cancelled by a
	// signal, which would cut a store call or a run off mid-way.
	ctx := context.Background()

	root.AddCommand(listCmd(ctx), showCmd(ctx), logsCmd(), tfCmd(ctx), sshCmd(ctx), templatesCmd(), versionCmd())
	root.AddCommand(flowCmds(ctx)...)
	root.AddCommand(drCmds(ctx)...)
	return root
}

func listCmd(ctx context.Context) *cobra.Command {
	return &cobra.Command{
		Use: "list", Aliases: []string{"ls"}, Short: "deployments: stack, units and releases, power", Args: cobra.NoArgs,
		RunE: func(*cobra.Command, []string) error {
			a, err := load()
			if err != nil {
				return err
			}
			rows, err := a.List(ctx)
			if err != nil {
				return err
			}
			if len(rows) == 0 {
				ui.Say("no deployment")
				return nil
			}
			table, offPin, carried := listTable(rows)
			fmt.Println(table)
			if offPin {
				fmt.Fprintln(os.Stderr, ui.Err.Dim("↑ a unit at another release than its product's pin: upgrade it"))
			}
			if carried {
				fmt.Fprintln(os.Stderr, ui.Err.Dim("⇢ a unit carried from another tool: adopt it"))
			}
			return nil
		},
	}
}

// listTable is list's table, and whether a row is marked at another release than its pin, or carried.
func listTable(rows []app.Row) (table string, offPin, carried bool) {
	var out [][]string
	for _, r := range rows {
		power := ui.Out.Dim(r.Power)
		if r.Power == "on" {
			power = ui.Out.Green(r.Power)
		}
		units := strings.Join(r.Units, ", ")
		if r.Carried {
			units, carried = units+" ⇢", true
		}
		if r.OffPin {
			units, offPin = units+" ↑", true
		}
		if r.Carried || r.OffPin {
			units = ui.Out.Yellow(units)
		}
		slug := r.Slug
		if r.Dev {
			slug += ui.Out.Dim(" (dev)")
		}
		out = append(out, []string{slug, r.Stack, power, r.Location, units})
	}
	return ui.Out.Table([]string{"SLUG", "STACK", "POWER", "LOCATION", "UNITS"}, out), offPin, carried
}

func showCmd(ctx context.Context) *cobra.Command {
	return &cobra.Command{
		Use: "show <slug>", Short: "a deployment's units, boxes, names, power, releases", Args: cobra.ExactArgs(1),
		RunE: func(_ *cobra.Command, args []string) error {
			a, err := load()
			if err != nil {
				return err
			}
			d, rows, err := a.Show(ctx, args[0])
			if err != nil {
				return err
			}
			fmt.Println(showText(d, rows))
			return nil
		},
	}
}

// showText is show's text: the deployment, where it is, and its boxes, each with its unit's cloud and
// location when the units are not all in one place.
func showText(d *model.Deployment, rows []app.BoxRow) string {
	dev := ""
	if d.IsDev() {
		dev = ui.Out.Yellow(" (made from a local package directory: no upgrade, restore or adopt)")
	}
	places := d.Places()
	headers := []string{"UNIT", "RELEASE", "POWER", "BOX", "STATE", "ADDRESS", "NAMES"}
	if len(places) > 1 {
		headers = slices.Insert(headers, 1, "CLOUD", "LOCATION")
	}
	var out [][]string
	for _, r := range rows {
		power := ui.Out.Dim(r.Power)
		if r.Power == "on" {
			power = ui.Out.Green(r.Power)
		}
		row := []string{r.Ref, r.Product + " " + r.Version, power, r.Box, r.Made, r.Address, strings.Join(r.Names, ", ")}
		if len(places) > 1 {
			row = slices.Insert(row, 1, r.Cloud, r.Location)
		}
		out = append(out, row)
	}
	return fmt.Sprintf("%s  %s%s\n", ui.Out.Bold(d.Slug), strings.Join(append([]string{"stack " + d.Stack}, places...), ", "), dev) + ui.Out.Table(headers, out)
}

func templatesCmd() *cobra.Command {
	return &cobra.Command{
		Use: "templates", Short: "the templates of every pinned product's descriptor", Args: cobra.NoArgs,
		RunE: func(*cobra.Command, []string) error {
			h := home()
			a, err := app.LoadReleases(h, cache(h))
			if err != nil {
				return err
			}
			rows, err := a.Templates(context.Background())
			if err != nil {
				return err
			}
			if len(rows) == 0 {
				ui.Say("no template in the pinned products' descriptors")
				return nil
			}
			var out [][]string
			for _, r := range rows {
				out = append(out, []string{ui.Out.Accent(r.Name), r.Product + " " + r.Version, r.Options, r.Description})
			}
			fmt.Println(ui.Out.Table([]string{"TEMPLATE", "PRODUCT", "OPTIONS", "DESCRIPTION"}, out))
			return nil
		},
	}
}

func logsCmd() *cobra.Command {
	return &cobra.Command{
		Use: "logs [<slug>]", Short: "the latest runs' logs; with a slug, its last run's errors and its log", Args: cobra.MaximumNArgs(1),
		RunE: func(_ *cobra.Command, args []string) error {
			slug := ""
			if len(args) == 1 {
				slug = args[0]
			}
			logs, err := unit.Logs(cache(home()), slug)
			if err != nil {
				return err
			}
			if slug == "" {
				if len(logs) == 0 {
					ui.Say("no run logged yet")
				}
				for i := len(logs) - 1; i >= 0 && i >= len(logs)-15; i-- {
					fmt.Println("  " + ui.Out.Dim(logs[i].Path))
				}
				return nil
			}
			if len(logs) == 0 {
				return fmt.Errorf("no run of %s logged", slug)
			}
			last := logs[len(logs)-1]
			ui.Say("%s/%s, %s: %s", last.Slug, last.Unit, last.Run, last.Path)
			ui.ShowErrors(last.Path)
			return nil
		},
	}
}

func tfCmd(ctx context.Context) *cobra.Command {
	return &cobra.Command{
		Use: "tf <slug> <unit> [<name>] <tofu command…>", Short: "OpenTofu itself on a unit's state",
		// tofu's own flags pass through untouched; stowage-deploy's global ones, which cobra hands
		// here as arguments once flag parsing is off, are taken off the front.
		DisableFlagParsing: true,
		RunE: func(_ *cobra.Command, args []string) error {
			for len(args) > 0 && strings.HasPrefix(args[0], "-") {
				switch args[0] {
				case "-h", "--help":
					return errHelp
				case "-y", "--yes":
					yes = true
				case "-v", "--verbose":
					verbose, tofu.Verbose = true, true
				default:
					return fmt.Errorf("usage: stowage-deploy [-y] [-v] tf <slug> <unit> [<name>] <tofu command> [args…] (%s before the slug)", args[0])
				}
				args = args[1:]
			}
			if len(args) < 3 {
				return fmt.Errorf("usage: stowage-deploy tf <slug> <unit> [<name>] <tofu command> [args…]")
			}
			a, err := load()
			if err != nil {
				return err
			}
			return a.Tofu(ctx, args[0], args[1:])
		},
	}
}

const sshUsage = "usage: stowage-deploy ssh <slug> [<unit>[.<name>]/<box>] [-- <command>…]"

// sshArgs reads ssh's command line: the slug, the box ("": the deployment's one made box), and the
// remote command's words after "--" (none: a login shell). -y and -v before the slug are taken
// as tf takes them (-v streams OpenTofu's whole output as the units' states are read), and refused
// after it; -h or --help anywhere before "--" is errHelp; any other flag before "--" is refused.
func sshArgs(in []string) (slug, box string, cmd []string, err error) {
	for len(in) > 0 && strings.HasPrefix(in[0], "-") && in[0] != "--" {
		switch in[0] {
		case "-h", "--help":
			return "", "", nil, errHelp
		case "-y", "--yes":
			yes = true
		case "-v", "--verbose":
			verbose, tofu.Verbose = true, true
		default:
			return "", "", nil, fmt.Errorf("%s (%s: no such flag)", sshUsage, in[0])
		}
		in = in[1:]
	}
	pos := in
	if i := slices.Index(in, "--"); i >= 0 {
		pos, cmd = in[:i], in[i+1:]
		if len(cmd) == 0 {
			return "", "", nil, fmt.Errorf("%s (nothing after --: leave it out for a login shell)", sshUsage)
		}
	}
	for _, p := range pos {
		switch {
		case p == "-h" || p == "--help":
			return "", "", nil, errHelp
		case p == "-y" || p == "--yes" || p == "-v" || p == "--verbose":
			return "", "", nil, fmt.Errorf("%s (%s goes before the slug)", sshUsage, p)
		case strings.HasPrefix(p, "-"):
			return "", "", nil, fmt.Errorf("%s (%s: a command's words go after --)", sshUsage, p)
		}
	}
	switch len(pos) {
	case 1:
		return pos[0], "", cmd, nil
	case 2:
		return pos[0], pos[1], cmd, nil
	}
	return "", "", nil, fmt.Errorf("%s", sshUsage)
}

func sshCmd(ctx context.Context) *cobra.Command {
	return &cobra.Command{
		Use: "ssh <slug> [<box>] [-- <command>…]", Short: "a shell on a box, or one command there, over the pinned SSH",
		Long: "The box as check names it, <unit>[.<name>]/<box>; left out, the deployment's one box\n" +
			"made and powered on.\n" +
			"SSH_KEY_FILE and the box's host key from its unit's state are the only trust. A terminal\n" +
			"is allocated on the box when standard input and output are one here. The command's exit\n" +
			"status is stowage-deploy's.",
		// The remote command's flags pass through untouched.
		DisableFlagParsing: true,
		RunE: func(_ *cobra.Command, in []string) error {
			slug, box, cmd, err := sshArgs(in)
			if err != nil {
				return err
			}
			a, err := load()
			if err != nil {
				return err
			}
			tty := term.IsTerminal(int(os.Stdin.Fd())) && term.IsTerminal(int(os.Stdout.Fd()))
			code, err := a.SSH(ctx, slug, box, tty, cmd, os.Stdin, os.Stdout, os.Stderr)
			if err != nil {
				return err
			}
			if code != 0 {
				return exitStatus(code)
			}
			return nil
		},
	}
}

func versionCmd() *cobra.Command {
	return &cobra.Command{
		Use: "version", Short: "this stowage-deploy's version", Args: cobra.NoArgs,
		RunE: func(*cobra.Command, []string) error {
			fmt.Println(version)
			return nil
		},
	}
}
