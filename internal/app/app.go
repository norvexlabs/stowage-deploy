// Package app is stowage-deploy in one operator's directory: its .env, its stacks and pins, the
// cloud its deployments are on and their store; each deployment's units opened in their product's
// OpenTofu package, and the variables each is given (contract rule 3).
package app

import (
	"context"
	"encoding/base64"
	"errors"
	"fmt"
	"maps"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"sort"
	"strings"
	"sync"
	"time"

	"github.com/norvexlabs/stowage-deploy/internal/backend"
	"github.com/norvexlabs/stowage-deploy/internal/env"
	"github.com/norvexlabs/stowage-deploy/internal/identity"
	"github.com/norvexlabs/stowage-deploy/internal/mirror"
	"github.com/norvexlabs/stowage-deploy/internal/model"
	"github.com/norvexlabs/stowage-deploy/internal/operator"
	"github.com/norvexlabs/stowage-deploy/internal/plan"
	"github.com/norvexlabs/stowage-deploy/internal/provider"
	"github.com/norvexlabs/stowage-deploy/internal/remote"
	"github.com/norvexlabs/stowage-deploy/internal/rootmod"
	"github.com/norvexlabs/stowage-deploy/internal/roots"
	"github.com/norvexlabs/stowage-deploy/internal/store"
	"github.com/norvexlabs/stowage-deploy/internal/stowagecli"
	"github.com/norvexlabs/stowage-deploy/internal/unit"
)

// DefaultPrefix is STATE_PREFIX when .env names none.
const DefaultPrefix = "stowage-deploy"

// App is stowage-deploy in one operator's directory.
type App struct {
	Home, Cache string
	// UserHome is the operator's home directory, a ~/ path's (Load refuses to run without one).
	UserHome string
	// SSHKeyFile is .env's SSH_KEY_FILE as written (~/…), the default's when it names none.
	SSHKeyFile string
	Env        env.Values
	// Provider is the cloud PROVIDER names: that of a new unit whose stack names none.
	Provider string
	// clouds is each cloud a command needed, configured from .env on its first use (cloud).
	clouds   map[string]provider.Provider
	cloudsMu sync.Mutex
	// Backend is the store as OpenTofu's state backend, apart from every cloud; Store its objects.
	Backend *backend.Backend
	Store   store.Store
	Layout  store.Layout
	// Yes applies without asking.
	Yes bool
	// classic warns of a classic AGE_RECIPIENTS alone once a run (warnClassic).
	classic sync.Once
	// keysTold is the products whose workflow's identity was said not to be given, once each.
	keysTold sync.Map

	// Remote runs commands on boxes; Taker gives a kit to a running box from here.
	Remote remote.Runner
	Taker  remote.Taker
	// Shell is the operator's own session on a box (ssh).
	Shell remote.Shell
	// Releases takes releases and their OpenTofu packages from the registry, signatures checked
	// (stowage resolve and fetch).
	Releases stowagecli.Releases
	// Dial probes a box's closed port from this machine (check).
	Dial Dial
	// Mirror is the filesystem mirror the providers in no registry are installed into.
	Mirror *mirror.Mirror
	// Here looks this machine's public address up, for the SSH preflight when .env's
	// PUBLIC_ADDRESS says lookup ("" when it cannot be read).
	Here func(ctx context.Context) string
	// Ask asks the operator for an option's value on a terminal (nil: no terminal).
	Ask func(prompt string, secret bool) (string, error)
	// Confirm asks the operator a yes/no question on a terminal, whatever Yes (nil: no terminal).
	Confirm func(question string) (bool, error)
	// TempDir is where a run's kit files are (none: the system's).
	TempDir string
	// ReadyTimeout and ReadyEvery bound the wait for a started box to be ready.
	ReadyTimeout, ReadyEvery time.Duration
	// StreamIdle and BoxWork bound a box's backup and restore streams (idle.go's constants).
	StreamIdle, BoxWork time.Duration

	// onOpen, set by a test, sees every unit opened (its tofu runs read after).
	onOpen func(*Opened)
}

// Load reads the operator's .env and opens its store. A cloud is opened by the command that needs it
// (cloud), so one that needs none asks for no cloud's key.
func Load(home, cache string) (*App, error) { return loadDir(home, cache, true) }

// LoadStore is Load for a command that needs the store alone (rekey, recipients): PROVIDER is neither
// needed nor read, and a unit is opened on its state alone (opening.stateOnly).
func LoadStore(home, cache string) (*App, error) { return loadDir(home, cache, false) }

// loadDir is Load, PROVIDER read when cloud.
func loadDir(home, cache string, cloud bool) (*App, error) {
	name := filepath.Join(home, ".env")
	data, err := os.ReadFile(name) // read once: the values and SSH_KEY_FILE as written are of one file
	if errors.Is(err, os.ErrNotExist) {
		return nil, fmt.Errorf("%s/.env is missing: write it, each key in docs/operations.md (The operator's directory)", home)
	}
	if err != nil {
		return nil, err
	}
	v, err := env.Parse(name, data)
	if err != nil {
		return nil, err
	}
	vals := env.Values(v)
	raw, err := env.Raw(name, data)
	if err != nil {
		return nil, err
	}
	// The tool's and the store's keys, before any other check; PROVIDER's cloud's beside them when one
	// is missing, so every missing key is named at once.
	var byDefault string
	var perr error
	if cloud {
		byDefault = provider.Default(vals)
		perr = provider.Known(byDefault, vals)
	}
	b, berr := backend.Open(home, vals)
	if err := vals.Require("STATE_PASSPHRASE"); err != nil || perr != nil || berr != nil {
		if cloud && perr == nil {
			_, perr = provider.For(vals)
		}
		return nil, errors.Join(err, perr, berr)
	}
	user := userHome()
	key, err := sshKeyFile(raw["SSH_KEY_FILE"], user, home)
	if err != nil {
		return nil, err
	}
	if n := len(vals.Get("STATE_PASSPHRASE")); n < unit.MinPassphrase {
		return nil, fmt.Errorf("STATE_PASSPHRASE: %d characters at least", unit.MinPassphrase)
	}
	if old := vals.Get("STATE_PASSPHRASE_OLD"); old != "" && old == vals.Get("STATE_PASSPHRASE") {
		return nil, fmt.Errorf("STATE_PASSPHRASE_OLD is STATE_PASSPHRASE: the old passphrase goes in STATE_PASSPHRASE_OLD, the new one in STATE_PASSPHRASE")
	}
	if err := validAccess(vals); err != nil {
		return nil, err
	}
	layout, err := layoutOf(vals)
	if err != nil {
		return nil, err
	}
	a := &App{Home: home, Cache: cache, UserHome: user, SSHKeyFile: key, Env: vals, Provider: byDefault, Backend: b, Store: b.Objects(), Layout: layout,
		Remote: remote.SSH{}, Taker: remote.Ctl{}, Shell: remote.SSH{}, Here: PublicAddress, ReadyTimeout: 10 * time.Minute, ReadyEvery: 10 * time.Second, StreamIdle: StreamIdle, BoxWork: BoxWork,
		Dial: DialTCP, Mirror: mirror.New(filepath.Join(cache, "mirror"))}
	if a.Releases, err = a.releases(); err != nil {
		return nil, err
	}
	return a, nil
}

// LoadReleases is the operator's directory for what reads pins and packages alone (templates):
// .env read, no cloud opened.
func LoadReleases(home, cache string) (*App, error) {
	v, err := env.Read(filepath.Join(home, ".env"))
	if errors.Is(err, os.ErrNotExist) {
		return nil, fmt.Errorf("%s/.env is missing: write it, each key in docs/operations.md (The operator's directory)", home)
	}
	if err != nil {
		return nil, err
	}
	a := &App{Home: home, Cache: cache, Env: env.Values(v)}
	if a.Releases, err = a.releases(); err != nil {
		return nil, err
	}
	return a, nil
}

// releases is stowage, with .env's binary, keys, registry CA and pull account.
func (a *App) releases() (*stowagecli.CLI, error) {
	bin := a.Env.Or("STOWAGE", "stowage")
	if strings.ContainsRune(bin, filepath.Separator) {
		bin = a.path(bin) // a path: the operator directory's when relative; a name: found on PATH
	}
	cli := &stowagecli.CLI{Bin: bin, CA: a.path(a.Env.Get("REGISTRY_CA_FILE")),
		User: a.Env.Get("REGISTRY_PULL_USER"), Pass: a.Env.Get("REGISTRY_PULL_PASSWORD")}
	keys, err := a.releaseKeys()
	if err != nil {
		return nil, err
	}
	cli.Keys = keys
	return cli, nil
}

// keysVariable is the root variable the release keys are given in.
const keysVariable = "release_public_key_files"

// noPublicKey is rootKeys' refusal of a list holding no public key.
type noPublicKey string

func (e noPublicKey) Error() string { return string(e) }

// takesKeys is whether d's root named root (nil: any) on one of clouds, in the package dir, declares
// keysVariable.
func takesKeys(dir string, d *model.Descriptor, clouds []string, root *string) (bool, error) {
	var rels []string
	if root != nil {
		rel, err := d.Root(clouds[0], *root)
		if err != nil {
			return false, err
		}
		rels = []string{rel}
	} else {
		for _, k := range slices.Sorted(maps.Keys(d.Roots)) {
			if c, _, _ := strings.Cut(k, "/"); slices.Contains(clouds, c) {
				rels = append(rels, d.Roots[k])
			}
		}
	}
	for _, rel := range rels {
		r, err := rootmod.Read(filepath.Join(dir, filepath.FromSlash(rel)), backend.Kind)
		if err != nil {
			return false, err
		}
		if r.Variables[keysVariable] != nil {
			return true, nil
		}
	}
	return false, nil
}

// keysOf is the release keys o's root is given (rootKeys); a root that declares none has none to
// refuse. Every unit of a run is asked it before the first is changed.
func (a *App) keysOf(o *Opened) ([]string, error) {
	keys, err := a.rootKeys(o.Descriptor)
	if errors.As(err, new(noPublicKey)) && !o.Declares(keysVariable) {
		return nil, nil
	}
	return keys, err
}

// rootKeys is the release keys d's roots are given: every one when the descriptor says their provider
// takes a release workflow's identity, else the public keys alone, as an older provider refuses an
// identity even listed for another product. A file that cannot be read is given: the run names it.
func (a *App) rootKeys(d *model.Descriptor) ([]string, error) {
	files, err := a.releaseKeys()
	if err != nil || d.WorkflowIdentities {
		return files, err
	}
	public := stowagecli.PublicKeys(files)
	if len(public) == 0 && len(files) > 0 {
		return nil, noPublicKey(fmt.Sprintf("RELEASE_PUBLIC_KEY_FILES holds release workflows' identities alone, and %s's package does not say its roots take one: its vendor pins terraform-provider-stowage 0.22.0 or later in them and writes workflow_identities: true in %s; until that release, keep the product's public key in the list", d.Product, model.DescriptorFile))
	}
	return public, nil
}

// releaseKeys is RELEASE_PUBLIC_KEY_FILES' files: each item ~/… the home directory's (Read takes
// only the value's first), a relative one the operator directory's. A ~/ no home directory is
// known for is refused, never taken under the operator's directory.
func (a *App) releaseKeys() ([]string, error) {
	var out []string
	for _, k := range env.List(a.Env.Get("RELEASE_PUBLIC_KEY_FILES")) {
		p := env.Home(k)
		if strings.HasPrefix(p, "~/") {
			return nil, fmt.Errorf("RELEASE_PUBLIC_KEY_FILES: %s: no home directory is known for its ~/ (HOME unset): set HOME", k)
		}
		out = append(out, a.path(p))
	}
	return out, nil
}

// layoutOf is the keys' layout under v's STATE_PREFIX.
func layoutOf(v env.Values) (store.Layout, error) {
	prefix := v.Or("STATE_PREFIX", DefaultPrefix)
	for _, c := range strings.Split(prefix, "/") {
		// A path of dots would name another directory in a store on this machine.
		if c == "" || c == "." || c == ".." || strings.Contains(c, " ") {
			return store.Layout{}, fmt.Errorf("STATE_PREFIX %q: a key prefix, no space, no leading, trailing or double slash, no . or .. between slashes", prefix)
		}
	}
	return store.Layout{Prefix: prefix}, nil
}

// path is p, a relative one taken as the operator directory's.
func (a *App) path(p string) string {
	if p == "" || filepath.IsAbs(p) {
		return p
	}
	return filepath.Join(a.Home, p)
}

// ── Deployments ─────────────────────────────────────────────────────────────────────────────────

// Slugs is every deployment, the store's whole listing read (a listing that fails is an error,
// never no deployment).
func (a *App) Slugs(ctx context.Context) ([]string, error) {
	keys, err := a.Store.List(ctx, a.Layout.Prefix+"/")
	if err != nil {
		return nil, err
	}
	return a.Layout.Slugs(keys), nil
}

// Deployment is a deployment's record, refused while it holds a unit carried from another tool
// (adopt alone runs one: Record).
func (a *App) Deployment(ctx context.Context, slug string) (*model.Deployment, error) {
	d, err := a.Record(ctx, slug)
	if err != nil {
		return nil, err
	}
	if c := d.Carried(); len(c) > 0 {
		return nil, fmt.Errorf("%s: %s carried from another tool: stowage-deploy adopt %s first", slug, refList(c), slug)
	}
	return d, nil
}

// Settled is a deployment no remove, no restore and no create from a set leaves under way: what
// every command that applies or backs it up needs (the one under way takes it up; remove removes it
// whatever it is).
func (a *App) Settled(ctx context.Context, slug string) (*model.Deployment, error) {
	d, err := a.Deployment(ctx, slug)
	if err != nil {
		return nil, err
	}
	return settled(d)
}

// settled is d, unless a restore or a create from a set is under way on it, or stopped at a box
// that was not its set's own (Restore.NotItself): the refusal names the way on.
func settled(d *model.Deployment) (*model.Deployment, error) {
	if p := d.Removing; p != nil {
		return nil, fmt.Errorf("%s: a remove is under way (some of its boxes' protection may be lifted, some destroyed): %s takes it up", d.Slug, p.Command(d.Slug))
	}
	if p := d.Restore; p != nil {
		what := map[bool]string{true: "create", false: "restore"}[p.Create]
		if p.NotItself != "" {
			return nil, fmt.Errorf("%s: a %s from set %s stopped: %s's box restored was not the set's own: %s", d.Slug, what, p.Set, p.NotItself, takeUp(d.Slug, p))
		}
		return nil, fmt.Errorf("%s: a %s from set %s is under way: %s takes it up", d.Slug, what, p.Set, takeUp(d.Slug, p))
	}
	return d, nil
}

// takeUp is the command that takes a restore under way up (the way on, once its set is known not
// to be the boxes' own).
func takeUp(slug string, p *model.Restore) string {
	switch {
	case p.NotItself != "" && p.Create:
		return "remove " + slug + " (the set is not of these boxes)"
	case p.NotItself != "":
		return "restore " + slug + " --set <another set holding " + p.NotItself + "> (or remove " + slug + ")"
	case p.Create:
		return "create " + slug + " --from-set " + p.Set
	case p.Partial:
		return "restore " + slug + " --set " + p.Set + " --partial"
	}
	return "restore " + slug + " --set " + p.Set
}

// refList is refs as a message names them.
func refList(refs []model.Ref) string {
	var l []string
	for _, r := range refs {
		l = append(l, r.String())
	}
	return strings.Join(l, ", ")
}

// Record is a deployment's record as it is, units carried from another tool included.
func (a *App) Record(ctx context.Context, slug string) (*model.Deployment, error) {
	if err := model.ValidSlug(slug); err != nil {
		return nil, err
	}
	key := a.Layout.Deployment(slug)
	b, err := a.Store.Get(ctx, key)
	if errors.Is(err, store.ErrNotFound) {
		return nil, fmt.Errorf("no deployment %s (stowage-deploy list)", slug)
	}
	if err != nil {
		return nil, err
	}
	d, err := model.ParseDeployment(key, b)
	if err != nil {
		return nil, err
	}
	if d.Slug != slug {
		return nil, fmt.Errorf("%s: its slug is %s", key, d.Slug)
	}
	return d, nil
}

// PutDeployment records a deployment.
func (a *App) PutDeployment(ctx context.Context, d *model.Deployment) error {
	b, err := d.Marshal()
	if err != nil {
		return err
	}
	return a.Store.Put(ctx, a.Layout.Deployment(d.Slug), b)
}

// Stack is the operator's stacks/<name>.yaml.
func (a *App) Stack(name string) (*model.Stack, error) {
	if strings.ContainsAny(name, `/\.`) || name == "" {
		return nil, fmt.Errorf("no stack %q", name)
	}
	s, err := model.ReadStack(filepath.Join(a.Home, "stacks", name+".yaml"))
	if errors.Is(err, os.ErrNotExist) {
		return nil, fmt.Errorf("no stack %s in %s", name, filepath.Join(a.Home, "stacks"))
	}
	if err != nil {
		return nil, err
	}
	if s.Stack != name {
		return nil, fmt.Errorf("stacks/%s.yaml: its stack is %s", name, s.Stack)
	}
	return s, nil
}

// ── Products ────────────────────────────────────────────────────────────────────────────────────

// Package is a product's OpenTofu package for an instance: its local directory (--root-dir), else
// its pin's package in the cache, fetched again when it is not there.
func (a *App) Package(ctx context.Context, inst *model.Instance) (string, error) {
	if inst.Dev != nil {
		if !filepath.IsAbs(inst.Dev.RootDir) {
			return "", fmt.Errorf("a local package directory %q is not an absolute path", inst.Dev.RootDir)
		}
		// A link to the directory is the directory: its walk starts there.
		dir, err := filepath.EvalSymlinks(inst.Dev.RootDir)
		if err != nil {
			return "", fmt.Errorf("the local package directory %s (--root-dir): %w", inst.Dev.RootDir, err)
		}
		return dir, nil
	}
	return roots.Ensure(ctx, a.Releases, a.Cache, inst.Pin)
}

// Descriptor is a product's descriptor at the top of its package dir, checked to be that product's.
func Descriptor(dir, product string) (*model.Descriptor, error) {
	d, err := model.ReadDescriptor(filepath.Join(dir, model.DescriptorFile))
	if err != nil {
		return nil, err
	}
	if d.Product != product {
		return nil, fmt.Errorf("%s: the descriptor of %s, not %s", filepath.Join(dir, model.DescriptorFile), d.Product, product)
	}
	return d, nil
}

// productAt is a product's package for an instance and its descriptor there.
func (a *App) productAt(ctx context.Context, product string, inst *model.Instance) (string, *model.Descriptor, error) {
	dir, err := a.Package(ctx, inst)
	if err != nil {
		return "", nil, err
	}
	d, err := Descriptor(dir, product)
	return dir, d, err
}

// Opened is one unit of a deployment, open on its state.
type Opened struct {
	*unit.Unit
	Deployment *model.Deployment
	Stack      *model.Stack
	Descriptor *model.Descriptor
	Instance   *model.Instance
	// Several is whether the product has several roots on the cloud (its boxes split among them).
	Several bool
	// stateOnly is whether it was opened with no cloud's key (opening.stateOnly).
	stateOnly bool

	// private is the directory holding the run's own working copy (tf), removed by the run: "" for
	// a shared one.
	private string
}

// Open opens a deployment's unit in its product's package (its pin's, or a local package
// directory), on its state, with its cloud's keys.
func (a *App) Open(ctx context.Context, dep *model.Deployment, stack *model.Stack, ref model.Ref) (*Opened, error) {
	return a.open(ctx, dep, stack, ref, false)
}

func (a *App) open(ctx context.Context, dep *model.Deployment, stack *model.Stack, ref model.Ref, private bool) (o *Opened, err error) {
	return a.openFor(ctx, dep, stack, ref, opening{private: private})
}

// opening is how openFor opens a unit.
type opening struct {
	// private: in a working copy of the run's own.
	private bool
	// stateOnly: with no cloud's key, whatever cloud the unit is on (unit.Config.Provider nil):
	// its state is read or written again, nothing planned.
	stateOnly bool
	// rekey: prepared and not initialised (rekey initialises it once per encryption). Every opening
	// but rekey's is refused while STATE_PASSPHRASE_OLD is set.
	rekey bool
}

// openFor opens ref as how says: with its own cloud's keys and no other's, or on its state alone.
func (a *App) openFor(ctx context.Context, dep *model.Deployment, stack *model.Stack, ref model.Ref, how opening) (o *Opened, err error) {
	if !how.rekey {
		if err := a.notRekeying(); err != nil {
			return nil, err
		}
	}
	inst, err := dep.Get(ref)
	if err != nil {
		return nil, err
	}
	var p provider.Provider
	if !how.stateOnly {
		if p, err = a.cloud(inst.Cloud); err != nil {
			return nil, fmt.Errorf("%s/%s: %w", dep.Slug, ref, err)
		}
	}
	if inst.Pin == nil { // carried: adopt gives it its pin before it opens it
		return nil, fmt.Errorf("%s/%s: carried from another tool: stowage-deploy adopt %s first", dep.Slug, ref, dep.Slug)
	}
	if !how.private { // tf alone opens a unit whose state is lost
		if err := a.stateKept(ctx, dep, ref, inst); err != nil {
			return nil, err
		}
	}
	su, ok := stack.Units[ref.Unit]
	if !ok {
		return nil, fmt.Errorf("%s: unit %s is not in stack %s", dep.Slug, ref.Unit, stack.Stack)
	}
	if su.Product != dep.Units[ref.Unit].Product {
		return nil, fmt.Errorf("%s: unit %s is of %s; stack %s says %s", dep.Slug, ref.Unit, dep.Units[ref.Unit].Product, stack.Stack, su.Product)
	}
	if su.Repeated != (ref.Name != "") {
		return nil, fmt.Errorf("%s: unit %s: an instance's name goes with a repeated unit alone", dep.Slug, ref.Unit)
	}
	dir, d, err := a.productAt(ctx, su.Product, inst)
	if err != nil {
		return nil, err
	}
	if err := inst.Pin.Matches(d); err != nil {
		return nil, err
	}
	if !how.stateOnly { // what a plan would be given: a state alone is given nothing
		if err := stack.CheckUnit(ref.Unit, d, inst.Cloud, accountVars(p)); err != nil {
			return nil, fmt.Errorf("stack %s: %w", stack.Stack, err)
		}
	}
	rel, err := d.Root(inst.Cloud, su.Root)
	if err != nil {
		return nil, err
	}
	// The unit runs in a working copy of its package, named by the package's digest (a local
	// directory's copy: by its own content) and the state's place: the package stays as published,
	// and the copy holds the deployer's backend override. A run that may write to its root (tf)
	// takes a copy of its own, which its caller removes.
	suffix := ""
	if a.Backend.Local() {
		suffix = "-local"
	}
	var work string
	switch {
	case how.private:
		work, err = roots.Private(a.Cache, dir, inst.Dev == nil)
	case inst.Dev != nil:
		work, err = roots.WorkDev(a.Cache, dir, suffix)
	default:
		work, err = roots.Work(a.Cache, dir, inst.Pin.Digest()+suffix, true)
	}
	if err != nil {
		return nil, fmt.Errorf("%s/%s: its working copy: %w", dep.Slug, ref, err)
	}
	if how.private {
		defer func() {
			if o == nil {
				os.RemoveAll(filepath.Dir(work))
			}
		}()
	}
	cli, err := a.providersFor(ctx, work, rel)
	if err != nil {
		return nil, err
	}
	opener := unit.Open
	if how.rekey {
		opener = unit.Prepare
	}
	u, err := opener(unit.Config{Slug: dep.Slug, Ref: ref, Root: filepath.Join(work, filepath.FromSlash(rel)),
		Source: filepath.Join(dir, filepath.FromSlash(rel)), Cache: a.Cache,
		Provider: p, Redact: a.cloudSecrets, Backend: a.Backend, Layout: a.Layout, Passphrase: a.Env.Get("STATE_PASSPHRASE"), KeyFile: a.SSHKeyFile, Yes: a.Yes, CLIConfig: cli, LockReadOnly: inst.Dev == nil})
	if err != nil {
		return nil, err
	}
	several := false
	for k := range d.Roots {
		if strings.HasPrefix(k, inst.Cloud+"/") {
			several = true
		}
	}
	o = &Opened{Unit: u, Deployment: dep, Stack: stack, Descriptor: d, Instance: inst, Several: several, stateOnly: how.stateOnly}
	if how.private {
		o.private = filepath.Dir(work)
	}
	if a.onOpen != nil {
		a.onOpen(o)
	}
	return o, nil
}

// stateKept refuses a unit recorded as applied whose state is not in the store: planned from
// nothing, all it made would be made again beside what runs. A destroy leaves its state there,
// empty of resources, and a remove records the unit as not applied before it deletes it.
func (a *App) stateKept(ctx context.Context, dep *model.Deployment, ref model.Ref, inst *model.Instance) error {
	if !inst.Applied {
		return nil
	}
	key := a.Layout.State(dep.Slug, ref.String())
	_, err := a.Store.Get(ctx, key)
	if errors.Is(err, store.ErrNotFound) {
		return fmt.Errorf("%s/%s: applied, but its state is not in the store read, %s: %s: put it back there as it was, still encrypted; once it is lost for good, an empty file put there says so, and a remove of the unit then drops it, what it made left on its cloud (docs/operations.md, \"A state not in the store\")", dep.Slug, ref, a.Store.Describe(), key)
	}
	if err != nil {
		return fmt.Errorf("%s/%s: its state: %w", dep.Slug, ref, err)
	}
	return nil
}

// accountVars is a cloud's account variables' names.
func accountVars(p provider.Provider) []string {
	return slices.Sorted(maps.Keys(p.TFVars()))
}

// Expect is what the unit's descriptor says of its plans.
func (o *Opened) Expect() plan.Expect {
	return plan.Expect{Boxes: o.Descriptor.Boxes(), Exact: !o.Several}
}

// ── Variables ───────────────────────────────────────────────────────────────────────────────────

// Inputs is what the unit is given (contract rule 3): its recorded settings, the contract's
// variables (the recorded stack_ipv6 among them), its own cloud's SSH sources, account variables and location,
// the descriptor's .env keys, and its wiring; its `later` variables left out until given. Only
// those the root declares reach it.
func (a *App) Inputs(o *Opened, wired map[string]model.WiredValue) (unit.Inputs, error) {
	dep, inst := o.Deployment, o.Instance
	p, err := a.cloud(inst.Cloud)
	if err != nil {
		return nil, fmt.Errorf("%s: %w", o.Name(), err)
	}
	in := unit.Inputs{}
	for k, v := range inst.Settings {
		in[k] = unit.Value{V: v}
	}
	set := func(k string, v any) { in[k] = unit.Value{V: v} }
	set("slug", dep.Slug)
	if o.Ref.Name != "" {
		set("unit_name", o.Ref.Name)
	}
	if _, ok := inst.Settings["power"]; !ok {
		set("power", "on")
	}
	// .env's SSH sources for its cloud, else those last given (a power change gives those back: 2b).
	if src := a.sshSources(inst.Cloud); len(src) > 0 {
		set("ssh_sources", toAny(src))
	}
	set("ssh_key_file", a.SSHKeyFile)
	set("user", a.Env.Or("SSH_USER", "ops"))
	set("deletion_protection", true)
	installers := map[string]any{}
	for b, i := range inst.Pin.Installers {
		installers[b] = i
	}
	set("installers", installers)
	set("release_version", inst.Pin.Version)
	if _, ok := inst.Settings["secret_inputs_version"]; !ok {
		set("secret_inputs_version", 1)
	}
	if _, ok := inst.Settings["inputs"]; !ok {
		set("inputs", map[string]any{})
	}
	if u := a.Env.Get("REGISTRY_PULL_USER"); u != "" {
		set("registry_pull_user", u)
	}
	if p := a.Env.Get("REGISTRY_PULL_PASSWORD"); p != "" {
		in["registry_pull_password"] = unit.Value{V: p, Secret: true}
	}
	keys, err := a.keysOf(o)
	if err != nil {
		return nil, err
	}
	if o.Declares(keysVariable) && !o.Descriptor.WorkflowIdentities && identity.IsWorkflow(inst.Pin.SignedBy) {
		if _, told := a.keysTold.LoadOrStore(o.Descriptor.Product, true); !told {
			warnf("%s: its release is signed by %s, whose identity its roots are not given (no workflow_identities: true in its %s): they check it with the public keys alone", o.Descriptor.Product, inst.Pin.SignedBy, model.DescriptorFile)
		}
	}
	if len(keys) > 0 {
		var files []any
		for _, k := range keys {
			files = append(files, k)
		}
		set(keysVariable, files)
	}
	// ~/… when it lies there: the module's state keeps it, and another operator's plan sees no change.
	set("disk_dir", env.Tilde(absolute(filepath.Join(a.Cache, "disks")), a.UserHome))
	// stack_ipv6 is the one recorded (stackipv6.go): left out when recorded so, or none recorded;
	// a root that declares none is given none (run.inputs refuses that but in a remove).
	if v, ok := in["stack_ipv6"]; ok && v.V == nil {
		delete(in, "stack_ipv6")
	}
	for k, v := range p.TFVars() {
		set(k, v)
	}
	set(o.Descriptor.LocationVar.For(inst.Cloud), inst.Location)
	// What the tool gives is never given again by the product's .env keys or a wiring.
	ours := map[string]bool{o.Descriptor.LocationVar.For(inst.Cloud): true}
	for k := range model.ContractVariables {
		ours[k] = true
	}
	for k := range p.TFVars() {
		ours[k] = true
	}
	ev, err := a.envInputs(o.Descriptor)
	if err != nil {
		return nil, err
	}
	for k, v := range ev {
		if ours[k] {
			return nil, fmt.Errorf("%s: the .env of %s gives %s, a variable stowage-deploy gives itself", o.Name(), o.Descriptor.Product, k)
		}
		in[k] = v
	}
	if err := a.keptSecrets(o, in); err != nil {
		return nil, err
	}
	for k, v := range wired {
		if ours[k] {
			return nil, fmt.Errorf("%s: %s is wired, and stowage-deploy gives it itself", o.Name(), k)
		}
		in[k] = unit.Value{V: v.V, Secret: v.Secret, Required: true}
	}
	given, err := a.laterInputs(o, in)
	if err != nil {
		return nil, err
	}
	for k := range o.Stack.LeftOut(o.Ref.Unit, given) {
		delete(in, k)
	}
	return in, nil
}

// keptSecrets gives the unit, on every run, each secret option it takes that is kept in an operator
// file, read from it (a later one is laterInputs'); never a repeated unit's instance, which takes
// none (keptByOne). A file not there is an option never given,
// unless the record says the unit was given it (Kept): refused then, naming bootstrap.
func (a *App) keptSecrets(o *Opened, in unit.Inputs) error {
	if o.Stack.Units[o.Ref.Unit].Repeated {
		return nil
	}
	later := map[string]bool{}
	for _, l := range o.Stack.Later[o.Ref.Unit] {
		later[l.Option] = true
	}
	for _, name := range sortedNames(o.Descriptor.CreateOptions) {
		opt := o.Descriptor.CreateOptions[name]
		if !opt.Secret || opt.OperatorFile == "" || later[name] || !o.Declares(opt.Var) || !takes(o, name, opt) {
			continue
		}
		file := a.operatorFile(opt, o.Deployment.Slug)
		b, err := os.ReadFile(file)
		kept := slices.Contains(o.Instance.Kept, opt.Var)
		if errors.Is(err, os.ErrNotExist) && !kept {
			continue
		}
		if err != nil {
			return fmt.Errorf("%s: --%s is kept in %s: %w (stowage-deploy bootstrap brings the operator's files back)", o.Name(), name, file, err)
		}
		v := strings.TrimRight(string(b), "\r\n")
		if strings.TrimSpace(v) == "" {
			if kept {
				return fmt.Errorf("%s: --%s is kept in %s, which is empty", o.Name(), name, file)
			}
			continue
		}
		in[opt.Var] = unit.Value{V: v, Secret: true}
	}
	return nil
}

// laterInputs gives the unit its later variables given so far (the record's marker): a secret one
// read from its option's operator file, a plain one from the settings. It returns which are given.
func (a *App) laterInputs(o *Opened, in unit.Inputs) (map[string]bool, error) {
	inst := o.Instance
	marked := map[string]bool{}
	for _, g := range inst.Given {
		marked[g] = true
	}
	given := map[string]bool{}
	for v, l := range o.Stack.Later[o.Ref.Unit] {
		opt := o.Descriptor.CreateOptions[l.Option]
		if opt.Secret {
			if _, kept := inst.Settings[v]; kept {
				return nil, fmt.Errorf("%s: the record's settings hold %s, a secret: it is kept in %s alone", o.Name(), v, opt.OperatorFile)
			}
		}
		if !marked[v] {
			continue
		}
		given[v] = true
		if !opt.Secret {
			if _, ok := inst.Settings[v]; !ok {
				return nil, fmt.Errorf("%s: %s is given (the record says so), and its settings lack it", o.Name(), v)
			}
			continue
		}
		file := a.path(strings.ReplaceAll(opt.OperatorFile, "{slug}", o.Deployment.Slug))
		b, err := os.ReadFile(file)
		if err != nil {
			return nil, fmt.Errorf("%s: %s is given, kept in %s: %w (stowage-deploy bootstrap brings the operator's files back)", o.Name(), v, file, err)
		}
		val := strings.TrimRight(string(b), "\r\n")
		if val == "" {
			return nil, fmt.Errorf("%s: %s is given, and %s is empty", o.Name(), v, file)
		}
		in[v] = unit.Value{V: val, Secret: true, Required: true}
	}
	return given, nil
}

// envInputs is the descriptor's .env keys as the variables they map to: a file's content base64,
// a secret by the environment; an optional key left out when empty; keys `with` one another given
// together or not at all.
func (a *App) envInputs(d *model.Descriptor) (unit.Inputs, error) {
	in := unit.Inputs{}
	var keys []string
	for k := range d.Env {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	var missing []string
	for _, k := range keys {
		e := d.Env[k]
		v := a.Env.Get(k)
		for _, w := range e.With {
			if (v == "") != (a.Env.Get(w) == "") {
				return nil, fmt.Errorf(".env: %s and %s go together, or neither (product %s)", k, w, d.Product)
			}
		}
		if v == "" {
			if !e.Optional {
				missing = append(missing, k)
			}
			continue
		}
		if e.File == "base64" {
			b, err := os.ReadFile(a.path(v))
			if err != nil {
				return nil, fmt.Errorf(".env %s: %w", k, err)
			}
			if len(b) == 0 {
				return nil, fmt.Errorf(".env %s: %s is empty", k, a.path(v))
			}
			v = base64.StdEncoding.EncodeToString(b)
		}
		in[e.Var] = unit.Value{V: v, Secret: e.Secret}
	}
	if len(missing) > 0 {
		return nil, fmt.Errorf(".env lacks %s (product %s)", strings.Join(missing, " "), d.Product)
	}
	return in, nil
}

// SSHKey is the operator's SSH key file on this machine: SSHKeyFile under UserHome.
func (a *App) SSHKey() string {
	return env.HomeOf(a.SSHKeyFile, a.UserHome)
}

// sshKeyFile is SSH_KEY_FILE as .env writes it, the default when empty: a path under the home
// directory, ~/…, alone, with a home directory known (user); a key already under it (absolute, or
// relative to the operator's directory dir) is named in its ~/ form. OpenTofu's state keeps it (the
// install's private_key_file), and a refresh logs in with the state's on whichever operator's
// machine runs it, each expanding ~/ to its own home, where bootstrap writes the key back: a path
// of one machine (absolute, or the operator's directory's) would fail on every other.
func sshKeyFile(v, user, dir string) (string, error) {
	if v == "" {
		v = operator.DefaultSSHKey
	}
	if user == "" {
		return "", fmt.Errorf("SSH_KEY_FILE: %s: no home directory is known for the key, written ~/… (HOME unset): set HOME", v)
	}
	if r, ok := strings.CutPrefix(v, "~/"); !ok || !filepath.IsLocal(r) {
		abs := v
		if !filepath.IsAbs(abs) && !strings.HasPrefix(abs, "~") {
			abs = absolute(filepath.Join(dir, abs))
		}
		if t := env.Tilde(filepath.Clean(abs), user); strings.HasPrefix(t, "~/") && !ok {
			return "", fmt.Errorf("SSH_KEY_FILE=%s: set SSH_KEY_FILE=%s, the same file written under the home directory: OpenTofu's state keeps the path, and every operator's machine logs in with it from its own home", v, strings.TrimSuffix(t, ".pub"))
		}
		return "", fmt.Errorf("SSH_KEY_FILE=%s: move the key and its .pub under the home directory and set SSH_KEY_FILE=~/<path> (bootstrap writes them back there on every operator's machine): OpenTofu's state keeps the path, and every operator's machine logs in with it", v)
	}
	if priv, ok := strings.CutSuffix(v, ".pub"); ok {
		return "", fmt.Errorf("SSH_KEY_FILE=%s: the private key the boxes admit, not its .pub: set SSH_KEY_FILE=%s", v, priv)
	}
	return v, nil
}

// absolute is p made absolute from the working directory, p as it is when that fails.
func absolute(p string) string {
	if a, err := filepath.Abs(p); err == nil {
		return a
	}
	return p
}

func toAny(l []string) []any {
	out := make([]any, len(l))
	for i, s := range l {
		out[i] = s
	}
	return out
}

// Wired is the unit's wired variables, its producers' outputs read from their states alone (a
// producer may be on another cloud: no key of it is asked for). A producer not
// applied, or whose state holds nothing, is refused (Stack.Wired); a remove leaves its values out,
// and a command as typed (tf) those of an applied one, said: its `-var` gives them.
func (a *App) Wired(ctx context.Context, o *Opened, removing, typed bool) (map[string]model.WiredValue, error) {
	present := map[string]bool{}
	for u := range o.Deployment.Units {
		present[u] = true
	}
	outputs := map[string]map[string]any{}
	sensitive := map[string]map[string]bool{}
	for _, w := range o.Stack.Wiring[o.Ref.Unit] {
		if !present[w.From] || outputs[w.From] != nil {
			continue
		}
		inst, err := o.Deployment.Get(model.Ref{Unit: w.From})
		if err != nil {
			return nil, err
		}
		if !inst.Applied {
			present[w.From] = !removing
			continue
		}
		p, err := a.openFor(ctx, o.Deployment, o.Stack, model.Ref{Unit: w.From}, opening{stateOnly: true})
		if err != nil {
			return nil, err
		}
		out, err := p.Outputs()
		if err != nil {
			return nil, err
		}
		if len(out.Values) == 0 {
			if present[w.From] = !removing && !typed; typed {
				warnf("%s/%s: %s's state holds nothing: what is wired from it is left out (-var gives it)", o.Deployment.Slug, o.Ref, w.From)
			}
			continue
		}
		outputs[w.From], sensitive[w.From] = out.Values, out.Sensitive
	}
	return o.Stack.Wired(o.Ref.Unit, present, outputs, sensitive)
}

var refRe = regexp.MustCompile(`^[a-z]`)

// ParseRef is a unit named on a command line: <unit> [<name>] (a repeated unit's instance), the
// rest of args returned.
func ParseRef(dep *model.Deployment, args []string) (model.Ref, []string, error) {
	if len(args) == 0 || !refRe.MatchString(args[0]) {
		return model.Ref{}, nil, fmt.Errorf("name a unit of %s", dep.Slug)
	}
	u, ok := dep.Units[args[0]]
	if !ok {
		var names []string
		for n := range dep.Units {
			names = append(names, n)
		}
		sort.Strings(names)
		return model.Ref{}, nil, fmt.Errorf("%s has no unit %s (%s)", dep.Slug, args[0], strings.Join(names, ", "))
	}
	if u.Instances == nil {
		return model.Ref{Unit: args[0]}, args[1:], nil
	}
	if len(args) < 2 {
		return model.Ref{}, nil, fmt.Errorf("%s: unit %s is repeated: name one of its instances", dep.Slug, args[0])
	}
	if _, ok := u.Instances[args[1]]; !ok {
		return model.Ref{}, nil, fmt.Errorf("%s: unit %s has no instance %s", dep.Slug, args[0], args[1])
	}
	return model.Ref{Unit: args[0], Name: args[1]}, args[2:], nil
}

// Tofu runs OpenTofu itself on a unit's state (stowage-deploy tf <slug> <unit> [<name>] …), with
// the unit's variables for a command that reads them.
func (a *App) Tofu(ctx context.Context, slug string, args []string) error {
	release, err := a.lock(ctx, slug, "tf")
	if err != nil {
		return err
	}
	defer release()
	d, err := a.Deployment(ctx, slug)
	if err != nil {
		return err
	}
	s, err := a.Stack(d.Stack)
	if err != nil {
		return err
	}
	ref, rest, err := ParseRef(d, args)
	if err != nil {
		return err
	}
	if len(rest) == 0 {
		return fmt.Errorf("usage: stowage-deploy tf <slug> <unit> [<name>] <tofu command> [args…]")
	}
	// OpenTofu given any command may write to its root (init -upgrade, providers lock, fmt): it
	// runs in a working copy of its own, never the one deployments share.
	o, err := a.open(ctx, d, s, ref, true)
	if err != nil {
		return err
	}
	defer os.RemoveAll(o.private)
	// The variables a run gives the unit (its options, its wired outputs, the kits the record names
	// taken by its boxes), so a plan or an apply here plans what an ordinary run would: without the
	// kits, a box a kit made would plan reserved, its install destroyed.
	r := a.newRun(ctx, d, s)
	defer r.close()
	r.opened[ref.String()], r.typed = o, true
	r.clouds[o.Instance.Cloud] = true
	return o.Tofu(func() (unit.Inputs, error) { return r.inputs(o) }, rest...)
}
