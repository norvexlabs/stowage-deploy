package main

import (
	"context"
	"errors"
	"fmt"

	"github.com/charmbracelet/huh"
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
			Use: "restore <slug> [--set TIME] [--partial]", Short: "from the latest set: remake addresses replaced, backups restored", DisableFlagParsing: true,
			RunE: func(_ *cobra.Command, in []string) error {
				p, err := parseArgs(in, map[string]bool{"partial": true}, nil)
				if err != nil {
					return err
				}
				set, err := p.take("set")
				if err != nil {
					return err
				}
				if len(p.pos) != 1 || len(p.flags) > 0 {
					return fmt.Errorf("usage: stowage-deploy restore <slug> [--set TIME] [--partial]")
				}
				a, err := loadFlows()
				if err != nil {
					return err
				}
				if !yes {
					if !ui.Prompting {
						return fmt.Errorf("no terminal to confirm on: --yes")
					}
					var typed string
					if err := huh.NewInput().Title("Restore " + p.pos[0] + "? Its boxes are made again from their backups.").
						Description("Type its slug to confirm.").Value(&typed).Run(); err != nil {
						return err
					}
					if typed != p.pos[0] {
						return fmt.Errorf("not restored")
					}
				}
				a.Yes = true
				return a.Restore(ctx, p.pos[0], app.RestoreOpts{Set: set, Partial: p.bools["partial"]})
			},
		},
		{
			Use: "release <product> <version> [--from <prefix>/<name>-installer] [--channel C]", Short: "fetch a release's OpenTofu package and pin it with its installers, signatures checked", DisableFlagParsing: true,
			RunE: func(_ *cobra.Command, in []string) error {
				p, err := parseArgs(in, nil, nil)
				if err != nil {
					return err
				}
				var o app.ReleaseOpts
				if o.From, err = p.take("from"); err != nil {
					return err
				}
				if o.Channel, err = p.take("channel"); err != nil {
					return err
				}
				if len(p.pos) != 2 || len(p.flags) > 0 {
					return fmt.Errorf("usage: stowage-deploy release <product> <version> [--from <prefix>/<name>-installer] [--channel C]")
				}
				a, err := loadFlows()
				if err != nil {
					return err
				}
				return a.Release(ctx, p.pos[0], p.pos[1], o)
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
