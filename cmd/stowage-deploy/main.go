// stowage-deploy: stacks of Stowage releases on clouds, each unit an OpenTofu root module of its
// product, from one command.
package main

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"

	"github.com/spf13/cobra"

	"github.com/norvexlabs/stowage-deploy/internal/app"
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

// home is the operator's directory: STOWAGE_DEPLOY_HOME, else the first directory from here up
// holding .env or .env.example.
func home() string {
	if h := os.Getenv("STOWAGE_DEPLOY_HOME"); h != "" {
		return h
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

// cache is the operator's cache: STOWAGE_DEPLOY_CACHE, else .cache in the operator's directory.
func cache(h string) string {
	if c := os.Getenv("STOWAGE_DEPLOY_CACHE"); c != "" {
		return c
	}
	return filepath.Join(h, ".cache")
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

func main() {
	if err := run(newRoot()); err != nil {
		ui.Fail("%v", err)
		if errors.Is(err, ui.ErrInterrupted) {
			os.Exit(130)
		}
		os.Exit(1)
	}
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

	root.AddCommand(listCmd(ctx), showCmd(ctx), logsCmd(), tfCmd(ctx), templatesCmd(), versionCmd())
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
			var out [][]string
			offPin, carried := false, false
			for _, r := range rows {
				power := ui.Dim(r.Power)
				if r.Power == "on" {
					power = ui.Green(r.Power)
				}
				units := strings.Join(r.Units, ", ")
				if r.Carried {
					units, carried = units+" ⇢", true
				}
				if r.OffPin {
					units, offPin = units+" ↑", true
				}
				if r.Carried || r.OffPin {
					units = ui.Yellow(units)
				}
				slug := r.Slug
				if r.Dev {
					slug += ui.Dim(" (dev)")
				}
				out = append(out, []string{slug, r.Stack, power, r.Location, units})
			}
			fmt.Println(ui.Table([]string{"SLUG", "STACK", "POWER", "LOCATION", "UNITS"}, out))
			if offPin {
				fmt.Fprintln(os.Stderr, ui.Dim("↑ a unit at another release than its product's pin: upgrade it"))
			}
			if carried {
				fmt.Fprintln(os.Stderr, ui.Dim("⇢ a unit carried from another tool: adopt it"))
			}
			return nil
		},
	}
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
			dev := ""
			if d.IsDev() {
				dev = ui.Yellow(" (made from a local package directory: no upgrade, restore or adopt)")
			}
			fmt.Printf("%s  stack %s, %s %s%s\n", ui.Bold(d.Slug), d.Stack, d.Cloud, d.Location, dev)
			var out [][]string
			for _, r := range rows {
				power := ui.Dim(r.Power)
				if r.Power == "on" {
					power = ui.Green(r.Power)
				}
				out = append(out, []string{r.Ref, r.Product + " " + r.Version, power, r.Box, r.Made, r.Address, strings.Join(r.Names, ", ")})
			}
			fmt.Println(ui.Table([]string{"UNIT", "RELEASE", "POWER", "BOX", "STATE", "ADDRESS", "NAMES"}, out))
			return nil
		},
	}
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
				out = append(out, []string{ui.Accent(r.Name), r.Product + " " + r.Version, r.Options, r.Description})
			}
			fmt.Println(ui.Table([]string{"TEMPLATE", "PRODUCT", "OPTIONS", "DESCRIPTION"}, out))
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
					fmt.Println("  " + ui.Dim(logs[i].Path))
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

func versionCmd() *cobra.Command {
	return &cobra.Command{
		Use: "version", Short: "this stowage-deploy's version", Args: cobra.NoArgs,
		RunE: func(*cobra.Command, []string) error {
			fmt.Println(version)
			return nil
		},
	}
}
