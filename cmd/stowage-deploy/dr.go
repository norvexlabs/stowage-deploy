package main

import (
	"context"
	"errors"
	"fmt"
	"os"
	"strings"

	"github.com/spf13/cobra"

	"github.com/norvexlabs/stowage-deploy/internal/app"
	"github.com/norvexlabs/stowage-deploy/internal/ui"
)

func drCmds(ctx context.Context) []*cobra.Command {
	backup := &cobra.Command{
		Use: "backup <slug>… | --all [--new-identity]", Short: "one set: every made box of every unit", DisableFlagParsing: true,
		Long: "The operator's files sealed in the store; then, per deployment, one set: every made box of every unit\n" +
			"backed up over SSH and pulled into the store, its secrets export stored, its identity recorded.\n" +
			"--all skips a deployment with a unit powered off: run it daily from cron (stowage-deploy -y backup --all).",
		RunE: func(_ *cobra.Command, in []string) error {
			p, err := parseArgs(in, map[string]bool{"all": true, "new-identity": true}, nil)
			if err != nil {
				return err
			}
			if len(p.flags) > 0 {
				return fmt.Errorf("usage: stowage-deploy backup <slug>… | --all [--new-identity]")
			}
			a, err := loadFlows()
			if err != nil {
				return err
			}
			return a.Backup(ctx, p.pos, app.BackupOpts{All: p.bools["all"], NewIdentity: p.bools["new-identity"]})
		},
	}
	backup.AddCommand(&cobra.Command{
		Use: "import <slug> [--stack S] --identity FILE --box <unit>[.<name>]/<box>=<archive>,<export>…", Short: "a set of a deployment to make, from backups taken elsewhere", DisableFlagParsing: true,
		Long: "Each archive (backup run --output -) opened with --identity and encrypted again to the backup\n" +
			"identity and AGE_RECIPIENTS, its release its product's pin; each secrets export opened with it\n" +
			"and sealed for AGE_RECIPIENTS. Then: stowage-deploy create <slug> --from-set <time>.",
		RunE: func(_ *cobra.Command, in []string) error {
			p, err := parseArgs(in, nil, nil)
			if err != nil {
				return err
			}
			var o app.ImportOpts
			if o.Stack, err = p.take("stack"); err != nil {
				return err
			}
			if o.Identity, err = p.take("identity"); err != nil {
				return err
			}
			for _, b := range p.flags["box"] {
				ib, err := app.ParseImportBox(b)
				if err != nil {
					return err
				}
				o.Boxes = append(o.Boxes, ib)
			}
			delete(p.flags, "box")
			if len(p.pos) != 1 || len(p.flags) > 0 || o.Identity == "" || len(o.Boxes) == 0 {
				return fmt.Errorf("usage: stowage-deploy backup import <slug> [--stack S] --identity FILE --box <unit>[.<name>]/<box>=<archive>,<export>…")
			}
			a, err := loadFlows()
			if err != nil {
				return err
			}
			_, err = a.Import(ctx, p.pos[0], o)
			return err
		},
	})
	return []*cobra.Command{
		{
			Use: "check <slug>", Short: "per box: status, the descriptor's check, closed ports, kits", Args: cobra.ExactArgs(1),
			RunE: func(_ *cobra.Command, in []string) error {
				a, err := loadFlows()
				if err != nil {
					return err
				}
				lines, err := a.Check(ctx, in[0])
				app.PrintCheck(lines)
				if errors.Is(err, app.ErrCheckFailed) {
					return fmt.Errorf("%s: %w", in[0], err)
				}
				return err
			},
		},
		backup,
		{
			Use: "restore <slug> [--set TIME] [--partial] [--unrecorded]", Short: "from the latest set: remake addresses replaced, backups restored", DisableFlagParsing: true,
			Long: "A backup nothing proves (of a release built before Stowage 0.74.0) is asked about before it is\n" +
				"restored; --unrecorded restores it unchecked (--yes does not).",
			RunE: func(_ *cobra.Command, in []string) error {
				p, err := parseArgs(in, map[string]bool{"partial": true, "unrecorded": true}, nil)
				if err != nil {
					return err
				}
				set, err := p.take("set")
				if err != nil {
					return err
				}
				if len(p.pos) != 1 || len(p.flags) > 0 {
					return fmt.Errorf("usage: stowage-deploy restore <slug> [--set TIME] [--partial] [--unrecorded]")
				}
				a, err := loadFlows()
				if err != nil {
					return err
				}
				if !yes {
					if !ui.Prompting {
						return fmt.Errorf("no terminal to confirm on: --yes")
					}
					ok, err := ui.Typed("Restore "+p.pos[0]+"? Its boxes are made again from their backups.", "Type its slug to confirm.", p.pos[0])
					if err != nil {
						return err
					}
					if !ok {
						return fmt.Errorf("not restored")
					}
				}
				a.Yes = true
				return a.Restore(ctx, p.pos[0], app.RestoreOpts{Set: set, Partial: p.bools["partial"], Unrecorded: p.bools["unrecorded"]})
			},
		},
		{
			Use: "pin <product> <version> [--from <prefix>/<name>-installer] [--channel C]", Short: "fetch a release's OpenTofu package and pin it with its installers, signatures checked", DisableFlagParsing: true,
			RunE: func(_ *cobra.Command, in []string) error {
				p, err := parseArgs(in, nil, nil)
				if err != nil {
					return err
				}
				var o app.PinOpts
				if o.From, err = p.take("from"); err != nil {
					return err
				}
				if o.Channel, err = p.take("channel"); err != nil {
					return err
				}
				if len(p.pos) != 2 || len(p.flags) > 0 {
					return fmt.Errorf("usage: stowage-deploy pin <product> <version> [--from <prefix>/<name>-installer] [--channel C]")
				}
				a, err := loadFlows()
				if err != nil {
					return err
				}
				return a.Pin(ctx, p.pos[0], p.pos[1], o)
			},
		},
		{
			Use: "init <product> --from <prefix>/<name>-installer --key FILE [--key FILE]… [--channel C] [--version V] [--cloud C[,C]…]", Short: "a new operator's directory: the release keys, the first pin, .env with every key explained, the product's stacks", DisableFlagParsing: true,
			Long: "--cloud: the clouds .env gets the keys of, separated by commas, of scaleway (the default), truenas\n" +
				"and vsphere. The first is PROVIDER, the cloud of a unit whose stack names none; each other one has\n" +
				"its own SSH_SOURCES_<CLOUD> and PUBLIC_ADDRESS_<CLOUD> beside its keys.",
			RunE: func(_ *cobra.Command, in []string) error {
				p, err := parseArgs(in, nil, nil)
				if err != nil {
					return err
				}
				var o app.InitOpts
				if len(p.flags["cloud"]) > 0 {
					v, err := p.take("cloud")
					if err != nil {
						return err
					}
					o.Clouds = strings.Split(v, ",") // an empty name is Init's to refuse
				}
				for _, f := range []struct {
					name string
					to   *string
				}{{"from", &o.From}, {"channel", &o.Channel}, {"version", &o.Version}} {
					if *f.to, err = p.take(f.name); err != nil {
						return err
					}
				}
				o.Keys = p.flags["key"]
				delete(p.flags, "key")
				if len(p.pos) != 1 || len(p.flags) > 0 || o.From == "" {
					return fmt.Errorf("usage: stowage-deploy init <product> --from <prefix>/<name>-installer --key FILE [--key FILE]… [--channel C] [--version V] [--cloud C[,C]…]")
				}
				h := home()
				user, _ := os.UserHomeDir()
				return app.Init(ctx, h, cache(h), user, p.pos[0], o)
			},
		},
		{
			Use: "doctor", Short: "checks the operator's directory before anything is made: each failure with its fix", Args: cobra.NoArgs,
			RunE: func(*cobra.Command, []string) error {
				return doctor(ctx, app.DoctorOpts{Releases: true, Pins: true, Clouds: true}, false)
			},
		},
		{
			Use: "releases <product>", Short: "the releases after the product's pin on its channel, signed, in the release scheme's order", DisableFlagParsing: true,
			RunE: func(_ *cobra.Command, in []string) error {
				p, err := parseArgs(in, nil, nil)
				if err != nil {
					return err
				}
				if len(p.pos) != 1 || len(p.flags) > 0 {
					return fmt.Errorf("usage: stowage-deploy releases <product>")
				}
				h := home()
				a, err := app.LoadReleases(h, cache(h))
				if err != nil {
					return err
				}
				n, err := a.Newer(ctx, p.pos[0])
				if err != nil {
					return err
				}
				fmt.Printf("%s  pinned %s (revision %d) on %s\n", ui.Out.Bold(n.Pin.Product), n.Pin.Version, n.Pin.Revision, n.Pin.Channel)
				if n.Revision != 0 {
					fmt.Printf("  %s (revision %d)  %s\n", n.Pin.Version, n.Revision, ui.Out.Yellow("the pinned version's latest revision: stowage-deploy pin "+n.Pin.Product+" "+n.Pin.Version))
				}
				for _, r := range n.Releases {
					mark := ""
					if r.Yanked {
						mark = "  " + ui.Out.Yellow("yanked")
					}
					fmt.Printf("  %s (revision %d)%s\n", r.Version, r.Revision, mark)
				}
				if len(n.Releases) == 0 {
					fmt.Println(ui.Out.Dim("  nothing after the pin"))
				}
				return nil
			},
		},
		{
			Use: "changelog <product> [<version>] [--to V]", Short: "the changelog from the product's pin to the latest (or to V), or of one version, from its signed releases", DisableFlagParsing: true,
			RunE: func(_ *cobra.Command, in []string) error {
				p, err := parseArgs(in, nil, nil)
				if err != nil {
					return err
				}
				to, err := p.take("to")
				if err != nil {
					return err
				}
				if len(p.pos) < 1 || len(p.pos) > 2 || len(p.flags) > 0 {
					return fmt.Errorf("usage: stowage-deploy changelog <product> [<version>] [--to V]")
				}
				version := ""
				if len(p.pos) == 2 {
					version = p.pos[1]
				}
				h := home()
				a, err := app.LoadReleases(h, cache(h))
				if err != nil {
					return err
				}
				sections, err := a.Changelog(ctx, p.pos[0], version, to)
				if err != nil {
					return err
				}
				if len(sections) == 0 {
					ui.Say("%s: nothing after its pin", p.pos[0])
					return nil
				}
				app.PrintSections(os.Stdout, sections)
				return nil
			},
		},
		{
			Use: "upgrade <slug>… | --all [--product P] [--no-backup]", Short: "a backup set, then each unit of the product to its pin", DisableFlagParsing: true,
			RunE: func(_ *cobra.Command, in []string) error {
				p, err := parseArgs(in, map[string]bool{"all": true, "no-backup": true}, nil)
				if err != nil {
					return err
				}
				o := app.UpgradeOpts{All: p.bools["all"], NoBackup: p.bools["no-backup"]}
				if o.Product, err = p.take("product"); err != nil {
					return err
				}
				if len(p.flags) > 0 {
					return fmt.Errorf("usage: stowage-deploy upgrade <slug>… | --all [--product P] [--no-backup]")
				}
				if err := confirmable(); err != nil {
					return err
				}
				a, err := loadFlows()
				if err != nil {
					return err
				}
				return a.Upgrade(ctx, p.pos, o)
			},
		},
		{
			Use: "adopt <slug> [--drop '<unit>: <address>: <KEY>']…", Short: "a deployment's units carried from another tool, planned at their products' pins", DisableFlagParsing: true,
			RunE: func(_ *cobra.Command, in []string) error {
				p, err := parseArgs(in, nil, nil)
				if err != nil {
					return err
				}
				drop := p.flags["drop"]
				delete(p.flags, "drop")
				if len(p.pos) != 1 || len(p.flags) > 0 {
					return fmt.Errorf("usage: stowage-deploy adopt <slug> [--drop '<unit>: <address>: <KEY>']…")
				}
				if err := confirmable(); err != nil {
					return err
				}
				a, err := loadFlows()
				if err != nil {
					return err
				}
				return a.Adopt(ctx, p.pos[0], drop)
			},
		},
	}
}

// doctor runs app.Doctor on the operator's directory with o's checks (dev: a development run,
// whose stowage and release-key failures are warned of, not failed: a pinned product beside it
// still needs them), printing each check, and fails naming how many failed.
func doctor(ctx context.Context, o app.DoctorOpts, dev bool) error {
	h := home()
	failed := 0
	for _, c := range app.Doctor(ctx, h, cache(h), nil, o) {
		switch {
		case c.Err != nil && dev && (c.Name == "stowage" || c.Name == "release keys"):
			ui.Warn("%s: %v", c.Name, c.Err)
		case c.Err != nil:
			failed++
			ui.Fail("%s: %v", c.Name, c.Err)
		case c.Detail != "":
			ui.Ok("%s: %s", c.Name, c.Detail)
		default:
			ui.Ok("%s", c.Name)
		}
		if c.Warn != "" {
			ui.Warn("%s: %s", c.Name, c.Warn)
		}
	}
	if failed > 0 {
		return fmt.Errorf("doctor: %d check(s) failed: fix each as it says, then run stowage-deploy doctor again", failed)
	}
	return nil
}
