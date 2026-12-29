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
	"github.com/norvexlabs/stowage-deploy/internal/env"
	"github.com/norvexlabs/stowage-deploy/internal/model"
	"github.com/norvexlabs/stowage-deploy/internal/tofu"
	"github.com/norvexlabs/stowage-deploy/internal/ui"
)

// args is a command line read by hand: a product's options are its descriptor's, unknown to the
// command until its units are read.
type args struct {
	pos   []string
	flags map[string][]string
	bools map[string]bool
}

// errHelp is -h or --help given to a command that reads its own flags: main prints its help.
var errHelp = errors.New("help asked")

// parseArgs reads --name value, --name=value and -x value; names in bools take no value. -y and
// -v, the global flags, are taken wherever they are; -h and --help are errHelp.
func parseArgs(in []string, bools map[string]bool, short map[string]string) (*args, error) {
	a := &args{flags: map[string][]string{}, bools: map[string]bool{}}
	for i := 0; i < len(in); i++ {
		s := in[i]
		switch s {
		case "-h", "--help":
			return nil, errHelp
		case "-y", "--yes":
			yes = true
			continue
		case "-v", "--verbose":
			verbose, tofu.Verbose = true, true
			continue
		}
		if !strings.HasPrefix(s, "-") || s == "-" {
			a.pos = append(a.pos, s)
			continue
		}
		name, val, hasVal := strings.Cut(strings.TrimLeft(s, "-"), "=")
		if !strings.HasPrefix(s, "--") {
			long, ok := short[name]
			if !ok {
				return nil, fmt.Errorf("%s: no such flag", s)
			}
			name = long
		}
		if bools[name] {
			if hasVal {
				return nil, fmt.Errorf("--%s takes no value", name)
			}
			a.bools[name] = true
			continue
		}
		if !hasVal {
			if i+1 >= len(in) {
				return nil, fmt.Errorf("--%s needs a value", name)
			}
			i++
			val = in[i]
		}
		a.flags[name] = append(a.flags[name], val)
	}
	return a, nil
}

// take is a tool flag's one value, taken out of the options.
func (a *args) take(name string) (string, error) {
	v := a.flags[name]
	delete(a.flags, name)
	if len(v) > 1 {
		return "", fmt.Errorf("--%s: once", name)
	}
	if len(v) == 0 {
		return "", nil
	}
	return v[0], nil
}

func loadFlows() (*app.App, error) {
	a, err := load()
	if err != nil {
		return nil, err
	}
	if ui.Prompting {
		a.Ask = func(name string, secret bool) (string, error) { return ui.Ask("--"+name, secret) }
		a.Confirm = func(q string) (bool, error) { return ui.Confirm(q, false) }
	}
	return a, nil
}

// confirmable refuses a command that applies plans when no one can confirm them (no terminal and no
// --yes), before it does anything: refused at its first plan, it would leave what it made before
// (the backup identity, a generated secret, a begun deployment).
func confirmable() error {
	if !yes && !ui.Prompting {
		return fmt.Errorf("no terminal to confirm its plans on: give --yes to apply them without asking")
	}
	return nil
}

// createOpts reads create's and add's flags: the tool's, then every other one an option.
func createOpts(a *args) (app.CreateOpts, error) {
	var o app.CreateOpts
	var err error
	for _, f := range []struct {
		name string
		dst  *string
	}{{"stack", &o.Stack}, {"template", &o.Template}, {"location", &o.Location}} {
		if *f.dst, err = a.take(f.name); err != nil {
			return o, err
		}
	}
	o.With = a.flags["with"]
	delete(a.flags, "with")
	if o.FromSet, err = a.take("from-set"); err != nil {
		return o, err
	}
	rootDir, err := a.take("root-dir")
	if err != nil {
		return o, err
	}
	product, err := a.take("product")
	if err != nil {
		return o, err
	}
	if rootDir != "" || product != "" {
		if product == "" || rootDir == "" {
			return o, fmt.Errorf("--root-dir names the product it points at, and --product its directory: --product P --root-dir D")
		}
		abs, err := filepath.Abs(rootDir)
		if err != nil {
			return o, err
		}
		o.Dev = map[string]*model.Dev{product: {RootDir: abs}}
	}
	o.Options = app.Given(a.flags)
	return o, nil
}

func flowCmds(ctx context.Context) []*cobra.Command {
	short := map[string]string{"t": "template"}
	return []*cobra.Command{
		{
			Use: "create <slug> [--stack S] [-t T] [--with U] [--from-set TIME [--unrecorded]] [options]", Short: "the deployment's units in order, handoffs between them", DisableFlagParsing: true,
			Long: "Options: a product's create options (stowage-deploy templates), --location (of the units\n" +
				"on PROVIDER's cloud that the stack gives none), and for development\n" +
				"--product P with --root-dir DIR (a package directory). Run again, it takes a stopped create up.\n" +
				"--from-set TIME makes a deployment that does not exist from its set (backup import makes one):\n" +
				"the set's boxes made from their exports, then given their backups. A backup nothing proves is\n" +
				"asked about; --unrecorded restores it unchecked (--yes does not).",
			RunE: func(_ *cobra.Command, in []string) error {
				p, err := parseArgs(in, map[string]bool{"unrecorded": true}, short)
				if err != nil {
					return err
				}
				if len(p.pos) != 1 {
					return fmt.Errorf("usage: stowage-deploy create <slug> [--stack S] [-t T] [--with U] [--from-set TIME [--unrecorded]] [options]")
				}
				o, err := createOpts(p)
				if err != nil {
					return err
				}
				o.Unrecorded = p.bools["unrecorded"]
				if o.Unrecorded && o.FromSet == "" {
					return fmt.Errorf("--unrecorded goes with --from-set: it is for the backups of a set")
				}
				if err := confirmable(); err != nil {
					return err
				}
				a, err := loadFlows()
				if err != nil {
					return err
				}
				// A development run (--root-dir): stowage and the release keys warned of alone.
				if err := doctor(ctx, app.DoctorOpts{Releases: true, SealsAfter: true}, len(o.Dev) > 0); err != nil {
					return fmt.Errorf("%w (create runs doctor first)", err)
				}
				return a.Create(ctx, p.pos[0], o)
			},
		},
		{
			Use: "add <slug> <unit> [<name>] [options]", Short: "an optional unit, or an instance of a repeated one", DisableFlagParsing: true,
			Long: "Options: the product's create options (stowage-deploy templates), and --location, where a unit on\n" +
				"PROVIDER's cloud that the stack gives no location is made.",
			RunE: func(_ *cobra.Command, in []string) error {
				p, err := parseArgs(in, nil, short)
				if err != nil {
					return err
				}
				if len(p.pos) < 2 || len(p.pos) > 3 {
					return fmt.Errorf("usage: stowage-deploy add <slug> <unit> [<name>] [options]")
				}
				o, err := createOpts(p)
				if err != nil {
					return err
				}
				if err := confirmable(); err != nil {
					return err
				}
				a, err := loadFlows()
				if err != nil {
					return err
				}
				name := ""
				if len(p.pos) == 3 {
					name = p.pos[2]
				}
				return a.Add(ctx, p.pos[0], p.pos[1], name, o)
			},
		},
		{
			Use: "remove <slug> [<unit> [<name>]]", Aliases: []string{"rm"}, Short: "the deployment, a unit or an instance, destroyed in reverse order", DisableFlagParsing: true,
			RunE: func(_ *cobra.Command, in []string) error {
				p, err := parseArgs(in, nil, nil)
				if err != nil {
					return err
				}
				if len(p.pos) < 1 || len(p.pos) > 3 || len(p.flags) > 0 {
					return fmt.Errorf("usage: stowage-deploy remove <slug> [<unit> [<name>]]")
				}
				a, err := loadFlows()
				if err != nil {
					return err
				}
				pos := append(p.pos, "", "")
				what := strings.TrimSpace(strings.Join(p.pos, " "))
				if !yes {
					if !ui.Prompting {
						return fmt.Errorf("no terminal to confirm on: --yes")
					}
					ok, err := ui.Typed("Remove "+what+" and everything made for it?", "Not undone. Type the slug to confirm.", pos[0])
					if err != nil {
						return err
					}
					if !ok {
						return fmt.Errorf("not removed")
					}
				}
				a.Yes = true
				return a.Remove(ctx, pos[0], pos[1], pos[2])
			},
		},
		{
			Use: "unlock <slug> | operator", Short: "the deployment's lock, left by a run gone, taken away", Args: cobra.ExactArgs(1),
			Long: "A run that changes a deployment holds its lock; one stopped before releasing it (killed, its\n" +
				"machine lost) leaves it, and every command after names its holder. Take it away once that run is\n" +
				"gone: a run still holding it would share the deployment with the next. unlock operator takes away\n" +
				"the operator's lock, held by recipients and by each seal of the operator's files.",
			RunE: func(_ *cobra.Command, in []string) error {
				a, err := loadFlows()
				if err != nil {
					return err
				}
				return a.Unlock(ctx, in[0], func() (bool, error) {
					return ui.Confirm("Unlock "+in[0]+"? Only once the run holding it is gone.", yes)
				})
			},
		},
		{
			Use: "reconfigure <slug> [options]", Short: "later values, changed options, SSH sources from .env", DisableFlagParsing: true,
			RunE: func(_ *cobra.Command, in []string) error {
				p, err := parseArgs(in, nil, nil)
				if err != nil {
					return err
				}
				if len(p.pos) != 1 {
					return fmt.Errorf("usage: stowage-deploy reconfigure <slug> [options]")
				}
				if err := confirmable(); err != nil {
					return err
				}
				a, err := loadFlows()
				if err != nil {
					return err
				}
				return a.Reconfigure(ctx, p.pos[0], app.Given(p.flags))
			},
		},
		{
			Use: "credentials <slug>… | --all", Short: "the .env credentials given again", DisableFlagParsing: true,
			RunE: func(_ *cobra.Command, in []string) error {
				p, err := parseArgs(in, map[string]bool{"all": true}, nil)
				if err != nil {
					return err
				}
				if len(p.flags) > 0 {
					return fmt.Errorf("usage: stowage-deploy credentials <slug>… | --all")
				}
				if err := confirmable(); err != nil {
					return err
				}
				a, err := loadFlows()
				if err != nil {
					return err
				}
				return a.Credentials(ctx, p.pos, p.bools["all"])
			},
		},
		{
			Use: "rekey <slug>… | --all", Short: "every state written again with STATE_PASSPHRASE", DisableFlagParsing: true,
			Long: "The state passphrase rotated: the new one as STATE_PASSPHRASE, the old one as STATE_PASSPHRASE_OLD in\n" +
				".env, then every state is read and written again with the new one, in two passes, each deployment\n" +
				"under its lock. A run stopped is taken up by the next. --all, once every state is, takes\n" +
				"STATE_PASSPHRASE_OLD out of .env and seals the operator's files again; until then, every other\n" +
				"command that opens a unit's state is refused. It needs the store's keys alone, whatever clouds the\n" +
				"deployments are on.",
			RunE: func(_ *cobra.Command, in []string) error {
				p, err := parseArgs(in, map[string]bool{"all": true}, nil)
				if err != nil {
					return err
				}
				if len(p.flags) > 0 {
					return fmt.Errorf("usage: stowage-deploy rekey <slug>… | --all")
				}
				h := home()
				a, err := app.LoadStore(h, cache(h))
				if err != nil {
					return err
				}
				return a.Rekey(ctx, p.pos, p.bools["all"])
			},
		},
		{
			Use: "recipients", Short: "the backup identity and the operator's files sealed for AGE_RECIPIENTS again", Args: cobra.NoArgs,
			Long: "Run once AGE_RECIPIENTS changed in .env, with an age identity the store's objects are sealed for\n" +
				"(AGE_IDENTITY_FILE) that also holds an identity of the new AGE_RECIPIENTS (to replace your own\n" +
				"key, put the old and the new identity in the file). A key removed makes a new backup identity for the backups from here on; the\n" +
				"one it replaces is kept, sealed with the others, for the sets encrypted to it. A key added alone\n" +
				"keeps the identity. The operator's files are sealed again last. Each deployment whose boxes\n" +
				"keep their own backups for other keys is named: stowage-deploy reconfigure <slug> gives them the\n" +
				"new ones. A run stopped is taken up by the next. It needs the store's keys alone, no cloud's.",
			RunE: func(*cobra.Command, []string) error {
				h := home()
				a, err := app.LoadStore(h, cache(h))
				if err != nil {
					return err
				}
				return a.Recipients(ctx)
			},
		},
		powerCmd(ctx, "start", "on", "power on, unit by unit in order, until every box is ready"),
		powerCmd(ctx, "stop", "off", "power off, unit by unit in reverse order"),
		{
			Use: "bootstrap", Short: "this machine an operator's again, from the sealed operator files", Args: cobra.NoArgs,
			Long: "The operator's files sealed in the store — .env, the stacks, the pins, the files .env names, the\n" +
				"options' operator files — opened with your age identity and written where they were. Needs no .env,\n" +
				"no PROVIDER and no cloud's key: the store's keys in the environment (STATE_S3_ENDPOINT,\n" +
				"STATE_BUCKET, STATE_ACCESS_KEY, STATE_SECRET_KEY, and STATE_S3_REGION, the endpoint's region, if\n" +
				"not us-east-1; or STATE_STORE=local and STATE_DIR), STATE_PREFIX if not stowage-deploy,\n" +
				"AGE_IDENTITY_FILE if not sops's keys.txt. A file already here and different refuses it, nothing\n" +
				"written.",
			RunE: func(*cobra.Command, []string) error {
				v := env.Values{}
				for _, kv := range os.Environ() {
					if k, val, ok := strings.Cut(kv, "="); ok {
						v[k] = val
					}
				}
				return app.Bootstrap(ctx, home(), "", v)
			},
		},
	}
}

func powerCmd(ctx context.Context, name, want, short string) *cobra.Command {
	return &cobra.Command{
		Use: name + " <slug>", Short: short, Args: cobra.ExactArgs(1),
		RunE: func(_ *cobra.Command, in []string) error {
			if err := confirmable(); err != nil {
				return err
			}
			a, err := loadFlows()
			if err != nil {
				return err
			}
			return a.Power(ctx, in[0], want)
		},
	}
}
