// Package unit runs OpenTofu on one unit: one root module of one product, with its own state
// (Terragrunt's sense). A Unit is the root checked out (at its pin's ref, a branch, or a local
// directory), initialised on its state by partial backend configuration, its state and plans
// encrypted through TF_ENCRYPTION, given only the variables it declares — secrets and ephemeral
// values in its environment alone — and every plan checked against the root contract before it is
// applied.
package unit

import (
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"sort"
	"strings"
	"time"

	"github.com/hashicorp/hcl/v2/hclwrite"
	"github.com/zclconf/go-cty/cty"

	"github.com/norvexlabs/stowage-deploy/internal/backend"
	"github.com/norvexlabs/stowage-deploy/internal/model"
	"github.com/norvexlabs/stowage-deploy/internal/plan"
	"github.com/norvexlabs/stowage-deploy/internal/provider"
	"github.com/norvexlabs/stowage-deploy/internal/rootmod"
	"github.com/norvexlabs/stowage-deploy/internal/store"
	"github.com/norvexlabs/stowage-deploy/internal/tofu"
	"github.com/norvexlabs/stowage-deploy/internal/ui"
)

// Config is what a unit is opened with.
type Config struct {
	Slug string
	Ref  model.Ref
	// Root is the root module's directory, in the unit's working copy of its package: OpenTofu runs
	// there, and the deployer's backend override is written there.
	Root string
	// Source is the root module as its package holds it, which the contract is checked on ("":
	// Root).
	Source string
	// LockReadOnly is init's -lockfile=readonly: a published package's lock file is taken as it
	// is, never completed (a local package directory's may be).
	LockReadOnly bool
	// Cache is the operator's .cache: the unit's working directory and its logs are under it.
	Cache string
	// Provider is the cloud the unit runs in: its keys reach the root's providers. nil opens the unit
	// on its state alone, with no cloud's key: its state is read and rekeyed, and nothing is planned,
	// applied or run as typed.
	Provider provider.Provider
	// Redact is the secrets of the other clouds the run holds (KEY=VALUE, a cloud's TFEnv): kept out
	// of the unit's logs, and never given to its OpenTofu.
	// Read at each run: a cloud configured after the unit was opened is among them.
	Redact func() []string
	// Backend is the store its state is kept in, whatever its cloud: its key reaches OpenTofu's
	// backend. A store on this machine (Local) replaces the root's own backend block by OpenTofu's
	// local backend (backend_override.tf), its file the state's key under the store's directory.
	Backend *backend.Backend
	Layout  store.Layout
	// Passphrase is STATE_PASSPHRASE: the state's and the plans' encryption (contract rule 2).
	Passphrase string
	// KeyFile is SSH_KEY_FILE as .env writes it (~/…), given to every run as KeyFileVar.
	KeyFile string
	// Yes applies a plan without asking.
	Yes bool
	// CLIConfig is OpenTofu's CLI configuration (TF_CLI_CONFIG_FILE: the provider mirror); "": every
	// provider from its registry. The operator's own (~/.tofurc) is never read.
	CLIConfig string
}

// KeyFileVar is the variable terraform-provider-stowage 0.24.0 and later read the SSH key's path from,
// for an install whose private_key_file is null: its state then holds no path. An older provider
// ignores it. The operator's shell never gives it.
const KeyFileVar = "STOWAGE_PRIVATE_KEY_FILE"

// Unit is one unit's root, initialised on its state.
type Unit struct {
	Slug   string
	Ref    model.Ref
	Root   string
	Module *rootmod.Root

	cache string
	yes   bool
	// stateOnly: opened with no cloud (Config.Provider nil).
	stateOnly bool
	dir       string // <cache>/tofu/<slug>
	base      []string
	secrets   []string
	redact    func() []string // Config.Redact
	drop      []string
	runners   []*tofu.Runner
	// initArgs is the unit's init: its backend configuration, its lock file's mode.
	initArgs []string
}

// MinPassphrase is the shortest passphrase OpenTofu's pbkdf2 key provider takes.
const MinPassphrase = 16

// Encryption is TF_ENCRYPTION's value: the contract's block (rule 2), its names fixed, since they
// are part of every state written.
func Encryption(passphrase string) string {
	return encryption(key{contractName, passphrase}, nil)
}

// contractName is the contract's name of the key provider and the method (rule 2): the metadata of
// every state written names it.
const contractName = "state"

// key is a passphrase under the name its key provider and method take.
type key struct{ name, passphrase string }

// encryption is TF_ENCRYPTION's value writing with primary, and reading what primary does not open
// with fallback: OpenTofu finds a key provider's metadata in a state by the provider's name, so a
// state opens only under the name it was written with.
func encryption(primary key, fallback *key) string {
	keys := []key{primary}
	fb := ""
	if fallback != nil {
		keys = append(keys, *fallback)
		fb = "  fallback {\n    method = method.aes_gcm." + fallback.name + "\n  }\n"
	}
	var b strings.Builder
	for _, k := range keys {
		p := string(hclwrite.TokensForValue(cty.StringVal(k.passphrase)).Bytes())
		fmt.Fprintf(&b, "key_provider \"pbkdf2\" %q {\n  passphrase = %s\n}\nmethod \"aes_gcm\" %q {\n  keys = key_provider.pbkdf2.%s\n}\n", k.name, p, k.name, k.name)
	}
	for _, target := range []string{"state", "plan"} {
		fmt.Fprintf(&b, "%s {\n  method   = method.aes_gcm.%s\n  enforced = true\n%s}\n", target, primary.name, fb)
	}
	return b.String()
}

// Open reads the unit's root (contract rules 1 and 2 checked), writes its backend configuration and
// initialises it on its state: init -reconfigure -backend-config=<file>, its own TF_DATA_DIR.
func Open(c Config) (*Unit, error) {
	u, err := Prepare(c)
	if err != nil {
		return nil, err
	}
	r := u.runner(nil, nil)
	log := u.Log("init")
	if err := r.Run(u.Name()+": OpenTofu init", log, u.header("init"), u.initArgs...); err != nil {
		return nil, Failed(&Logged{Path: log, Err: fmt.Errorf("%s: OpenTofu's init failed: %w", u.Name(), err)})
	}
	return u, nil
}

// Prepare is Open without the init: the root read and checked, its backend configuration written.
// Rekey initialises such a unit itself, once per encryption.
func Prepare(c Config) (*Unit, error) {
	if err := model.ValidSlug(c.Slug); err != nil {
		return nil, err
	}
	if err := model.ValidName("unit", c.Ref.Unit); err != nil {
		return nil, err
	}
	if c.Ref.Name != "" {
		if err := model.ValidName("instance", c.Ref.Name); err != nil {
			return nil, err
		}
	}
	if len(c.Passphrase) < MinPassphrase {
		return nil, fmt.Errorf("STATE_PASSPHRASE: %d characters at least", MinPassphrase)
	}
	stateKey := c.Layout.State(c.Slug, c.Ref.String())
	src := c.Source
	if src == "" {
		src = c.Root
	}
	mod, err := rootmod.Read(src, backend.Kind)
	if err != nil {
		return nil, err
	}
	if c.Backend.Local() {
		if err := localBackend(c.Root, c.Backend.Path(stateKey)); err != nil {
			return nil, err
		}
	}
	u := &Unit{Slug: c.Slug, Ref: c.Ref, Root: c.Root, Module: mod, cache: c.Cache, yes: c.Yes, stateOnly: c.Provider == nil,
		dir: filepath.Join(c.Cache, "tofu", c.Slug), drop: slices.Concat(provider.DropEnv(), c.Backend.DropEnv(), []string{KeyFileVar})}
	if err := os.MkdirAll(u.dir, 0o700); err != nil {
		return nil, err
	}
	cfgFile := u.file("tfbackend")
	if err := model.WriteFile(cfgFile, []byte(c.Backend.Config(stateKey)), 0o600); err != nil {
		return nil, err
	}
	secret, settings := c.Backend.TFEnv(), c.Backend.TFSettings()
	if !u.stateOnly {
		// Written again at each opening: a provider that wrote its settings there never gives them to
		// the next run.
		empty := u.file("empty")
		if err := model.WriteFile(empty, nil, 0o600); err != nil {
			return nil, err
		}
		secret, settings = append(secret, c.Provider.TFEnv()...), append(settings, c.Provider.TFSettings(empty)...)
	}
	u.base = append([]string{
		"TF_DATA_DIR=" + u.file("d"),
		"TF_IN_AUTOMATION=1",
		"TF_ENCRYPTION=" + Encryption(c.Passphrase),
	}, secret...)
	u.base = append(u.base, settings...)
	if c.KeyFile != "" {
		u.base = append(u.base, KeyFileVar+"="+c.KeyFile)
	}
	cli := c.CLIConfig
	if cli == "" {
		cli = u.file("tfrc")
		if err := model.WriteFile(cli, []byte(directOnly), 0o600); err != nil {
			return nil, err
		}
	}
	u.base = append(u.base, "TF_CLI_CONFIG_FILE="+cli)
	u.secrets, u.redact = []string{c.Passphrase}, c.Redact
	for _, kv := range secret {
		if _, v, ok := strings.Cut(kv, "="); ok {
			u.secrets = append(u.secrets, v)
		}
	}
	u.initArgs = []string{"init", "-input=false", "-reconfigure", "-backend-config=" + cfgFile}
	if c.LockReadOnly {
		u.initArgs = append(u.initArgs, "-lockfile=readonly")
	}
	return u, nil
}

// directOnly is the CLI configuration of a unit given none: every provider from its registry, not from
// a mirror or an override of the operator's (~/.tofurc, ~/.terraform.d).
const directOnly = "provider_installation {\n  direct {}\n}\n"

// hasCloud refuses what needs the unit's cloud on a unit opened on its state alone.
func (u *Unit) hasCloud() error {
	if u.stateOnly {
		return fmt.Errorf("%s: opened on its state alone, with no cloud's key: nothing can be planned, applied or run on it", u.Name())
	}
	return nil
}

// OverrideFile is the deployer's override of a root's backend for local state.
const OverrideFile = "backend_override.tf"

// localBackend writes root's backend override, OpenTofu's local backend, and makes the directory of
// the state's file.
func localBackend(root, state string) error {
	if err := os.MkdirAll(filepath.Dir(state), 0o700); err != nil {
		return err
	}
	o := "# Written by stowage-deploy: the state is kept on this machine (STATE_STORE=local).\nterraform {\n  backend \"local\" {}\n}\n"
	return model.WriteFile(filepath.Join(root, OverrideFile), []byte(o), 0o600)
}

// Name is the unit as messages name it: <slug>/<unit>[.<name>].
func (u *Unit) Name() string { return u.Slug + "/" + u.Ref.String() }

// file is one of the unit's files in its deployment's working directory: <ref>.<ext>.
func (u *Unit) file(ext string) string { return filepath.Join(u.dir, u.Ref.String()+"."+ext) }

func (u *Unit) runner(env, secrets []string) *tofu.Runner {
	secrets = slices.Clone(secrets)
	if u.redact != nil {
		for _, kv := range u.redact() {
			if _, v, ok := strings.Cut(kv, "="); ok {
				secrets = append(secrets, v)
			}
		}
	}
	r := &tofu.Runner{Root: u.Root, Env: append(append([]string{}, u.base...), env...), Drop: u.drop,
		Secrets: append(append([]string{}, u.secrets...), secrets...)}
	u.runners = append(u.runners, r)
	return r
}

// Ran is every argument list tofu was started with for this unit (the process list's view).
func (u *Unit) Ran() [][]string {
	var out [][]string
	for _, r := range u.runners {
		out = append(out, r.Ran()...)
	}
	return out
}

// Log is a new run's log: <cache>/logs/<time>-<slug>-<unit>[.<name>]-<run>.log.
func (u *Unit) Log(run string) string {
	dir := filepath.Join(u.cache, "logs")
	_ = os.MkdirAll(dir, 0o700)
	return filepath.Join(dir, fmt.Sprintf("%s-%s-%s-%s.log", time.Now().Format("20060102-150405"), u.Slug, u.Ref.String(), run))
}

func (u *Unit) header(run string) string { return Header(u.Slug, u.Ref.String(), run) }

// Value is one variable given to a unit.
type Value struct {
	// V is the value as encoding/json reads it; nil leaves the variable out (its default).
	V any
	// Secret goes by the environment alone (TF_VAR_*), redacted from logs: never an argument or a
	// file. A variable the root declares sensitive or ephemeral goes so whatever this says.
	Secret bool
	// Required refuses a root that does not declare the variable (a wiring, an option for this unit).
	Required bool
}

// Inputs is the variables given to a unit, by name. Only those the root declares reach it.
type Inputs map[string]Value

// given is a run's variables as OpenTofu takes them: a var-file of plain values (0600, the run's
// own) and the environment of secret and ephemeral ones.
type given struct {
	varFile string
	env     []string
	secrets []string
}

// give checks inputs against the root's declarations (contract rule 3: only declared variables, of
// a compatible type) and lays them out: plain values in the var-file, secret and ephemeral ones in
// TF_VAR_*. Never a -var.
func (u *Unit) give(in Inputs) (*given, error) {
	if err := u.hasCloud(); err != nil {
		return nil, err
	}
	g := &given{}
	plain := map[string]any{}
	var errs []string
	names := make([]string, 0, len(in))
	for k := range in {
		names = append(names, k)
	}
	sort.Strings(names)
	for _, k := range names {
		v := in[k]
		decl, ok := u.Module.Variables[k]
		if !ok {
			if v.Required {
				errs = append(errs, fmt.Sprintf("%s is given to the unit, and its root declares no such variable", k))
			}
			continue
		}
		if v.V == nil {
			continue
		}
		if v.Secret || decl.Sensitive || decl.Ephemeral {
			s, err := decl.EnvValue(v.V)
			if err != nil {
				errs = append(errs, err.Error())
				continue
			}
			g.env = append(g.env, "TF_VAR_"+k+"="+s)
			g.secrets = append(g.secrets, s)
			g.secrets = append(g.secrets, leaves(v.V)...)
			continue
		}
		if _, err := decl.Convert(v.V); err != nil {
			errs = append(errs, err.Error())
			continue
		}
		plain[k] = v.V
	}
	if len(errs) > 0 {
		return nil, fmt.Errorf("%s: %s (contract rule 3)", u.Name(), strings.Join(errs, "; "))
	}
	b, err := json.MarshalIndent(plain, "", "  ")
	if err != nil {
		return nil, err
	}
	// A var-file of this run's own: two plans of one unit never share one.
	f, err := os.CreateTemp(u.dir, u.Ref.String()+".*.tfvars.json")
	if err != nil {
		return nil, err
	}
	g.varFile = f.Name()
	if _, err := f.Write(b); err != nil {
		f.Close()
		os.Remove(g.varFile)
		return nil, err
	}
	if err := f.Close(); err != nil {
		os.Remove(g.varFile)
		return nil, err
	}
	return g, nil
}

// leaves is every text in a value (a map's values, a list's items): what a log could show of it.
func leaves(x any) []string {
	switch v := x.(type) {
	case string:
		return []string{v}
	case map[string]any:
		var out []string
		for _, e := range v {
			out = append(out, leaves(e)...)
		}
		return out
	case map[string]string:
		var out []string
		for _, e := range v {
			out = append(out, e)
		}
		return out
	case []any:
		var out []string
		for _, e := range v {
			out = append(out, leaves(e)...)
		}
		return out
	case []string:
		return append([]string(nil), v...)
	}
	return nil
}

// PlanOpts is what a plan is for.
type PlanOpts struct {
	Kind plan.Kind
	// Replace is the addresses a restore replaces (-replace=).
	Replace []string
	// Target is the addresses a lift (kind plan.Lift) applies alone, with what they depend on
	// (-target=).
	Target []string
	// Expect is what the product's descriptor says of the plan (its boxes, its sealed resources).
	Expect plan.Expect
	// NoRefresh plans with -refresh=false (a lost box answers nothing; a destroy checked, not
	// applied).
	NoRefresh bool
	// Before, when set, checks the plan before it is shown (another unit's names: rule 10).
	Before func(*Planned) error
}

// Planned is a saved plan, read and checked, ready to be applied as it is. Its plan file and
// var-file are its own.
type Planned struct {
	Plan    *plan.Plan
	Boxes   map[string]plan.Box
	file    string
	varFile string
	log     string
	run     *tofu.Runner
}

// Discard removes the plan's file and its var-file.
func (p *Planned) Discard() {
	_ = os.Remove(p.file)
	_ = os.Remove(p.varFile)
}

// Plan plans the unit with in, reads the saved plan (tofu show -json, held in memory) and checks it
// against the contract for its kind.
func (u *Unit) Plan(in Inputs, o PlanOpts) (*Planned, error) {
	g, err := u.give(in)
	if err != nil {
		return nil, err
	}
	r := u.runner(g.env, g.secrets)
	pf, err := os.CreateTemp(u.dir, u.Ref.String()+".*.tfplan")
	if err != nil {
		_ = os.Remove(g.varFile)
		return nil, err
	}
	pf.Close()
	file := pf.Name()
	refuse := func(err error) (*Planned, error) {
		_ = os.Remove(file)
		_ = os.Remove(g.varFile)
		return nil, err
	}
	args := []string{"plan", "-input=false", "-out=" + file, "-var-file=" + g.varFile}
	switch o.Kind {
	case plan.Power:
		args = append(args, "-refresh=false")
	case plan.Destroy:
		args = append(args, "-destroy")
		if o.NoRefresh {
			args = append(args, "-refresh=false")
		}
	default:
		if o.NoRefresh {
			args = append(args, "-refresh=false")
		}
	}
	for _, a := range o.Replace {
		args = append(args, "-replace="+a)
	}
	for _, a := range o.Target {
		args = append(args, "-target="+a)
	}
	log := u.Log("apply")
	if err := r.Run(u.Name()+": planning", log, u.header("apply"), args...); err != nil {
		return refuse(Failed(&Logged{Path: log, Err: fmt.Errorf("%s: its plan failed: %w", u.Name(), err)}))
	}
	js, err := r.Output("show", "-json", file)
	if err != nil {
		return refuse(fmt.Errorf("%s: its plan could not be read (the run: %s): %w", u.Name(), log, err))
	}
	p, err := plan.Parse(js)
	if err != nil {
		return refuse(fmt.Errorf("%s: %w", u.Name(), err))
	}
	e := o.Expect
	if o.Kind == plan.Restore {
		e.Replace = append([]string{}, o.Replace...)
	}
	e.Target = append([]string{}, o.Target...)
	boxes, err := plan.Check(p, o.Kind, e)
	if err != nil {
		return refuse(u.explain(err))
	}
	return &Planned{Plan: p, Boxes: boxes, file: file, varFile: g.varFile, log: log, run: r}, nil
}

// Apply applies a saved plan, exactly: its ephemeral values given again through the same
// environment (a saved plan keeps only their names). The plan's files are removed after.
func (u *Unit) Apply(p *Planned, label string) error {
	defer p.Discard()
	if err := p.run.Run(u.Name()+": "+label, p.log, u.header("apply"), "apply", "-input=false", p.file); err != nil {
		return Failed(&Logged{Path: p.log, Err: fmt.Errorf("%s: %s failed: %w", u.Name(), label, err)})
	}
	return nil
}

// explain is a plan check's refusal, named by the unit, with the way out of an Undeclared: the
// root applied first, which drops what it no longer declares while the box runs, or, with the
// machine gone, those addresses taken out of the state.
func (u *Unit) explain(err error) error {
	und := (*plan.Undeclared)(nil)
	if !errors.As(err, &und) {
		return fmt.Errorf("%s: %w", u.Name(), err)
	}
	tf := u.TfPrefix()
	quoted := make([]string, len(und.Addresses))
	for i, a := range und.Addresses {
		quoted[i] = ShellQuote(a)
	}
	return fmt.Errorf("%s: %w: apply its root first while its boxes run (%s apply: it applies what the root now says, which drops them), or, with its machines gone from their host, take them out of the state (%s state rm %s); then run this again",
		u.Name(), err, tf, tf, strings.Join(quoted, " "))
}

// TfPrefix is the unit's `stowage-deploy tf <slug> <unit> [<name>]`, which a way out names.
func (u *Unit) TfPrefix() string {
	tf := "stowage-deploy tf " + u.Slug + " " + u.Ref.Unit
	if u.Ref.Name != "" {
		tf += " " + u.Ref.Name
	}
	return tf
}

// ShellQuote is s as one word of a POSIX shell.
func ShellQuote(s string) string { return "'" + strings.ReplaceAll(s, "'", `'\''`) + "'" }

// ErrNotApplied is a plan the operator declined.
var ErrNotApplied = errors.New("not applied")

// Change plans the unit, shows the plan's resources (+ made, ~ changed, ± replaced, - destroyed),
// asks (unless Yes), and applies that very plan. A plan that changes nothing applies nothing. It
// returns the plan's boxes.
func (u *Unit) Change(in Inputs, o PlanOpts, label string) (map[string]plan.Box, error) {
	p, err := u.Plan(in, o)
	if err != nil {
		return nil, err
	}
	if o.Before != nil {
		if err := o.Before(p); err != nil {
			p.Discard()
			return nil, err
		}
	}
	if p.Plan.Empty() {
		p.Discard()
		ui.Ok("%s: nothing to change", u.Name())
		return p.Boxes, nil
	}
	ui.ShowPlan(p.Plan.Changes(), p.Plan.ChangedOutputs())
	yes, err := ui.Confirm(u.Name()+": "+label+"?", u.yes)
	if err != nil {
		p.Discard()
		return nil, err
	}
	if !yes {
		p.Discard()
		return nil, fmt.Errorf("%s: %w", u.Name(), ErrNotApplied)
	}
	if err := u.Apply(p, label); err != nil {
		return nil, err
	}
	ui.Ok("%s: %s (%s)", u.Name(), label, done(p.log))
	return p.Boxes, nil
}

// done is the run's last "Apply complete! …" or "Destroy complete! …".
func done(log string) string {
	b, _ := os.ReadFile(log)
	out := ""
	for _, l := range strings.Split(ui.StripANSI(string(b)), "\n") {
		if r, ok := strings.CutPrefix(l, "Apply complete! "); ok {
			out = strings.TrimSuffix(r, ".")
		} else if r, ok := strings.CutPrefix(l, "Destroy complete! "); ok {
			out = strings.TrimSuffix(r, ".")
		}
	}
	return out
}

// Outputs is a root's outputs from its state: their values by name, and which are sensitive (a
// value wired from one is a secret wherever it goes).
type Outputs struct {
	Values    map[string]any
	Sensitive map[string]bool
}

// Outputs is the root's outputs from its state (none before its first apply).
func (u *Unit) Outputs() (*Outputs, error) {
	b, err := u.runner(nil, nil).Output("output", "-json")
	if err != nil {
		return nil, err
	}
	var raw map[string]struct {
		Value     any  `json:"value"`
		Sensitive bool `json:"sensitive"`
	}
	if err := json.Unmarshal(b, &raw); err != nil {
		return nil, fmt.Errorf("%s: its outputs: %w", u.Name(), err)
	}
	out := &Outputs{Values: map[string]any{}, Sensitive: map[string]bool{}}
	for k, v := range raw {
		out.Values[k] = v.Value
		if v.Sensitive {
			out.Sensitive[k] = true
		}
	}
	return out, nil
}

// Refresh brings the unit's state up to what its resources are (apply -refresh-only): a box's
// ctl_path is then this machine's (a refresh fetches the installer a machine's cache lacks). It
// changes no resource.
func (u *Unit) Refresh(in Inputs) error {
	g, err := u.give(in)
	if err != nil {
		return err
	}
	defer os.Remove(g.varFile)
	r := u.runner(g.env, g.secrets)
	log := u.Log("refresh")
	if err := r.Run(u.Name()+": refreshing", log, u.header("refresh"), "apply", "-refresh-only", "-auto-approve", "-input=false", "-var-file="+g.varFile); err != nil {
		return Failed(&Logged{Path: log, Err: fmt.Errorf("%s: its refresh failed: %w", u.Name(), err)})
	}
	return nil
}

// StateNames is the unit's cloud resource names as its state holds them (contract rule 10).
func (u *Unit) StateNames() (map[[2]string]string, error) {
	js, err := u.runner(nil, nil).Output("show", "-json")
	if err != nil {
		return nil, err
	}
	return plan.StateNames(js)
}

// Declares is whether the unit's root declares variable name.
func (u *Unit) Declares(name string) bool { return u.Module.Variables[name] != nil }

// StateList is the addresses the unit's state holds.
func (u *Unit) StateList() ([]string, error) { return u.runner(nil, nil).StateList() }

// Tofu runs tofu interactively on the unit's state (stowage-deploy tf): a command that reads
// variables given inputs' (read only then), anything else as typed.
func (u *Unit) Tofu(inputs func() (Inputs, error), args ...string) error {
	if err := u.hasCloud(); err != nil {
		return err
	}
	if len(args) == 0 {
		return fmt.Errorf("usage: stowage-deploy tf <slug> <unit> [<name>] <tofu command> [args…]")
	}
	var env, secrets []string
	switch args[0] {
	case "plan", "apply", "destroy", "import", "refresh", "console":
		in, err := inputs()
		if err != nil {
			return err
		}
		g, err := u.give(in)
		if err != nil {
			return err
		}
		defer os.Remove(g.varFile)
		env, secrets = g.env, g.secrets
		head := []string{args[0]}
		if u.yes && (args[0] == "apply" || args[0] == "destroy") {
			head = append(head, "-auto-approve")
		}
		args = append(append(head, "-var-file="+g.varFile), args[1:]...)
	}
	return u.runner(env, secrets).Interactive(args...)
}

// Logged is an error of a run whose log holds the rest.
type Logged struct {
	Path string
	Err  error
}

func (l *Logged) Error() string { return l.Err.Error() }
func (l *Logged) Unwrap() error { return l.Err }

// Failed shows a failed run's errors (when its log is named in err) and returns err.
func Failed(err error) error {
	var le *Logged
	if errors.As(err, &le) {
		ui.ShowErrors(le.Path)
	}
	return err
}
