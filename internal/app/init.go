package app

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io/fs"
	"maps"
	"os"
	"path/filepath"
	"slices"
	"strings"

	"github.com/norvexlabs/stowage-deploy/internal/env"
	"github.com/norvexlabs/stowage-deploy/internal/model"
	"github.com/norvexlabs/stowage-deploy/internal/provider"
	"github.com/norvexlabs/stowage-deploy/internal/roots"
	"github.com/norvexlabs/stowage-deploy/internal/stowagecli"
	"github.com/norvexlabs/stowage-deploy/internal/ui"
)

// InitOpts is what init is given beside the product.
type InitOpts struct {
	// From is the installer repository whose release ships the product's package.
	From string
	// Keys are the release public keys (PEM files) or workflows' identities, copied into keys/.
	Keys []string
	// Channel is the channel the first release is taken from (default stable).
	Channel string
	// Version is the release to pin ("": the channel's latest).
	Version string
	// Clouds is the clouds .env gets the keys of, each once (none: scaleway); the first is its PROVIDER.
	Clouds []string
}

// envDoc is one .env key init writes: its meaning, and its value ("" left to fill; a default is
// written commented out).
type envDoc struct {
	key, meaning, def string
	required          bool
}

// toolEnv is stowage-deploy's own keys but PUBLIC_ADDRESS, after SSH_SOURCES (addressEnv) (operations.md, The operator's directory).
var toolEnv = []envDoc{
	{"STATE_PASSPHRASE", "16 characters at least: the key OpenTofu encrypts each state and plan with", "", true},
	{"SSH_SOURCES", "the CIDRs the boxes admit SSH from, comma-separated (this machine's among them)", "", true},
	{"SSH_KEY_FILE", "the private key the boxes admit, written ~/<path> (its .pub beside it)", "~/.ssh/id_ed25519", false},
	{"SSH_USER", "the user on the boxes", "ops", false},
	{"AGE_RECIPIENTS", "the age recipients the operator's files and the backup identity are sealed for (age-keygen -pq); unset, nothing is sealed", "", false},
	{"AGE_IDENTITY_FILE", "the age identity that opens them", "~/.config/sops/age/keys.txt", false},
	{"REGISTRY_PULL_USER", "the registry's pull account (unset: this machine's docker login), given to the boxes too", "", false},
	{"REGISTRY_PULL_PASSWORD", "its password", "", false},
	{"REGISTRY_CA_FILE", "a PEM file the registry's certificate is checked against besides the system's (a mirror's)", "", false},
	{"STOWAGE", "the stowage binary (a name on PATH, or a path)", "stowage", false},
}

// storeEnv is the state store's keys, the same whatever the cloud (operations.md, Store).
var storeEnv = []envDoc{
	{"STATE_STORE", "s3 (an S3-compatible bucket, the keys below) or local (a directory of this machine, STATE_DIR, default .state: no key of a bucket is needed)", "s3", false},
	{"STATE_S3_ENDPOINT", "the store's URL, https://<host>[:<port>] (Scaleway's Object Storage: https://s3.nl-ams.scw.cloud)", "", true},
	{"STATE_S3_REGION", "the store's region (Scaleway's: the endpoint's, nl-ams)", "us-east-1", false},
	{"STATE_BUCKET", "the bucket of the states, records, backups and sealed files", "", true},
	{"STATE_ACCESS_KEY", "the store's access key (Scaleway's: an API key's; one with the rights on this bucket alone will do)", "", true},
	{"STATE_SECRET_KEY", "the store's secret key", "", true},
	{"STATE_LOCK", "true or false: OpenTofu's lock file in the bucket (conditional writes)", "true", false},
	{"STATE_PREFIX", "the store's key prefix", "stowage-deploy", false},
}

// cloudEnv is each cloud's keys (operations.md, Clouds).
var cloudEnv = map[string][]envDoc{
	"scaleway": {
		{"SCW_ACCESS_KEY", "the API key's access key", "", true},
		{"SCW_SECRET_KEY", "the API key's secret key", "", true},
		{"SCW_DEFAULT_PROJECT_ID", "the API key's project", "", true},
		{"DISK_BUCKET", "the release disks' bucket", "", true},
		{"SCW_ZONE", "the default location, a zone", "nl-ams-1", false},
	},
	"truenas": {
		{"TRUENAS_ENDPOINT", "the host's API, wss://<host>[:<port>]/api/current", "", true},
		{"TRUENAS_API_KEY", "the host's API key", "", true},
		{"TRUENAS_POOL", "the default location, a pool's name", "", true},
		{"TRUENAS_PARENT_DATASET", "the dataset under the pool the VMs' zvols are made in (vms/stowage)", "", true},
		{"TRUENAS_ATTACH", "the bridge the VMs' primary NIC attaches to (br0)", "", true},
		{"TRUENAS_GATEWAY", "the network's IPv4 gateway", "", true},
		{"TRUENAS_DNS", "its DNS servers, IPv4, comma-separated", "", true},
		{"TRUENAS_INSECURE", "true or false: accept the host's self-signed certificate", "false", false},
	},
	"vsphere": {
		{"VSPHERE_SERVER", "vCenter's host name or address, <host>[:<port>]", "", true},
		{"VSPHERE_USER", "vCenter's login (deploy@vsphere.local)", "", true},
		{"VSPHERE_PASSWORD", "its password", "", true},
		{"VSPHERE_DATACENTER", "the datacenter (its name or path)", "", true},
		{"VSPHERE_ESXI_HOST", "the ESXi host the release's OVA is deployed through", "", true},
		{"VSPHERE_CLUSTER", "the compute cluster (unset: the ESXi host's own resource pool)", "", false},
		{"VSPHERE_FOLDER", "the VM folder, relative to the datacenter's (unset: its root)", "", false},
		{"VSPHERE_DATASTORE", "the default location, a datastore's name", "", true},
		{"VSPHERE_NETWORK", "the port group the VMs' primary NIC attaches to", "", true},
		{"VSPHERE_GATEWAY", "the network's IPv4 gateway", "", true},
		{"VSPHERE_DNS", "its DNS servers, IPv4, comma-separated", "", true},
		{"VSPHERE_ALLOW_UNVERIFIED_SSL", "true or false: accept vCenter's and the ESXi host's certificates unverified", "false", false},
	},
}

// accessEnv is what .env gives the boxes of cloud, one beside PROVIDER's, apart from PROVIDER's own. Left
// empty, SSH_SOURCES falls back to the plain key, so it is asked for as required: an on-premise range
// is not admitted on another cloud unless the operator leaves it so.
func accessEnv(cloud string) []envDoc {
	address := addressEnv(ofCloud(addressKey, cloud), "the boxes on "+cloud, cloud)
	address.meaning += " (left empty: " + addressKey + ")"
	return []envDoc{
		{ofCloud(sourcesKey, cloud), "the CIDRs the boxes on " + cloud + " admit SSH from, this machine's as they see it among them (left empty, they admit " + sourcesKey + ")", "", true},
		address,
	}
}

// addressEnv is the key of this machine's address as boxes, of cloud, see it: lookup, but for a cloud on
// premise, where a lookup would give the site's public address: the operator gives it.
func addressEnv(key, boxes, cloud string) envDoc {
	if provider.OnPremise(cloud) {
		return envDoc{key, "this machine's address as " + boxes + " see it, the one on their network (`lookup` would give the site's public one), or `none`", "", true}
	}
	return envDoc{key, "this machine's address as " + boxes + " see it, `lookup` to ask it at each apply, or `none`", "lookup", true}
}

// initClouds is init's clouds as given (none: scaleway), each one there is, and once.
func initClouds(given []string) ([]string, error) {
	if len(given) == 0 {
		return []string{"scaleway"}, nil
	}
	known := strings.Join(slices.Sorted(maps.Keys(cloudEnv)), ", ")
	for i, c := range given {
		if _, ok := cloudEnv[c]; !ok {
			return nil, fmt.Errorf("--cloud %q: one of %s (several separated by commas alone, PROVIDER's first)", c, known)
		}
		if slices.Contains(given[:i], c) {
			return nil, fmt.Errorf("--cloud: %s twice: each of %s once at most", c, known)
		}
	}
	return given, nil
}

// Init makes a new operator's directory home for product: the release keys copied into keys/,
// the product's first release pinned (o.Version, else the channel's latest), then .env written
// with every key the tool, the store, each cloud and the product's descriptor name (each with its
// meaning, secrets and values to give left empty), and each stack the descriptor offers under
// stacks/, .env last: a run that fails is run again as is. A home holding .env is refused before anything
// is written; a stack file already there is kept.
// The providers the roots need are mirrored by the first run.
func Init(ctx context.Context, home, cache, user, product string, o InitOpts) error {
	return initWith(ctx, home, cache, user, product, o, nil)
}

// initWith is Init taking releases with rel (nil: the stowage .env will name, with the keys
// copied).
func initWith(ctx context.Context, home, cache, user, product string, o InitOpts, rel stowagecli.Releases) error {
	if _, err := os.Lstat(filepath.Join(home, ".env")); err == nil {
		return fmt.Errorf("%s/.env exists: init makes a new operator's directory; in this one, `stowage-deploy pin %s <version> --from %s` pins the product", home, product, o.From)
	} else if !errors.Is(err, fs.ErrNotExist) {
		return err
	}
	clouds, err := initClouds(o.Clouds)
	if err != nil {
		return err
	}
	if err := model.ValidFrom(o.From); err != nil {
		return fmt.Errorf("--from %w", err)
	}
	if len(o.Keys) == 0 {
		return errors.New("--key is required: the public key the product signs its releases with, or its release workflow's identity (the only trust)")
	}
	vals := env.Values{}
	for _, k := range initFromEnv {
		v := os.Getenv(k)
		if strings.ContainsAny(v, "\n\r") || (len(v) >= 2 && env.Unquote(v) != v) {
			return fmt.Errorf("%s: a value with a line break, or within quotes, is not written to .env as it is: give it without, or write .env by hand", k)
		}
		if v != "" {
			vals[k] = v
		}
	}
	keys, err := copyKeys(home, o.Keys)
	if err != nil {
		return err
	}
	vals["RELEASE_PUBLIC_KEY_FILES"] = strings.Join(keys, ",")
	a := &App{Home: home, Cache: cache, UserHome: user, Env: vals}
	if a.Releases = rel; rel == nil {
		cli, err := a.releases()
		if err != nil {
			return err
		}
		a.Releases = cli
	}
	channel := o.Channel
	if channel == "" {
		channel = "stable"
	}
	version := o.Version
	if version == "" {
		r, err := a.Releases.Resolve(ctx, stowagecli.Want{Repo: o.From, Version: stowagecli.Latest, Channel: channel})
		if err != nil {
			return err
		}
		version = r.Release.Version
	}
	if err := a.Pin(ctx, product, version, PinOpts{From: o.From, Channel: channel}); err != nil {
		return err
	}
	pin, err := model.ReadPin(home, product)
	if err != nil {
		return err
	}
	dir, err := roots.Ensure(ctx, a.Releases, a.Cache, pin)
	if err != nil {
		return err
	}
	d, err := Descriptor(dir, product)
	if err != nil {
		return err
	}
	for _, name := range slices.Sorted(maps.Keys(d.Stacks)) {
		b, err := d.Stack(name)
		if err != nil {
			return err
		}
		path := filepath.Join(home, "stacks", name+".yaml")
		switch err := writeNew(path, b); {
		case errors.Is(err, fs.ErrExist):
			ui.Warn("stacks/%s.yaml exists: kept", name)
		case err != nil:
			return err
		default:
			ui.Ok("stacks/%s.yaml: the stack %s offers", name, product)
			st, err := model.ParseStack(name, b)
			if err != nil {
				return err
			}
			for _, u := range slices.Sorted(maps.Keys(st.Units)) {
				if c := st.Units[u].Cloud; c != "" && !slices.Contains(clouds, c) {
					ui.Warn("the stack %s %s offers makes %s on %s, whose keys this .env has no line for: add them (docs/operations.md, Clouds), or change units.%s.cloud in stacks/%s.yaml", name, product, u, c, u, name)
				}
			}
		}
	}
	if err := writeNew(filepath.Join(home, ".env"), initEnv(clouds, vals, d)); err != nil {
		return err
	}
	ui.Ok(".env: every key %s, its store, %s and %s need; fill the empty ones (docs/operations.md)", "stowage-deploy", strings.Join(clouds, ", "), product)
	if len(clouds) > 1 {
		ui.Say("a unit is made on %s, PROVIDER's, unless its stack says another: units.<unit>.cloud: %s in stacks/<stack>.yaml; doctor checks another cloud's keys once a stack names it", clouds[0], strings.Join(clouds[1:], " or "))
	}
	ui.Say("next: fill .env, then `stowage-deploy doctor`")
	return nil
}

// copyKeys copies each key file into home's keys/ (an identical file there is kept, another
// refused), returning their paths relative to home.
func copyKeys(home string, files []string) ([]string, error) {
	for _, f := range files { // every key checked before one is written
		if base := filepath.Base(f); strings.ContainsAny(base, ",\n\r'\"") {
			return nil, fmt.Errorf("--key %s: a file name with a comma, a line break or a quote cannot be listed in RELEASE_PUBLIC_KEY_FILES: rename the file", f)
		}
		b, err := os.ReadFile(f)
		if err != nil {
			return nil, fmt.Errorf("--key: %w", err)
		}
		if _, err := signer(b); err != nil {
			return nil, fmt.Errorf("--key %s: %v", f, err)
		}
	}
	var out []string
	for _, f := range files {
		b, err := os.ReadFile(f)
		if err != nil {
			return nil, fmt.Errorf("--key: %w", err)
		}
		rel := filepath.Join("keys", filepath.Base(f))
		dst := filepath.Join(home, rel)
		switch old, err := os.ReadFile(dst); {
		case err == nil && !bytes.Equal(old, b):
			return nil, fmt.Errorf("%s exists and is another key: remove it, or give the key another file name", dst)
		case err == nil:
		case !errors.Is(err, fs.ErrNotExist):
			return nil, err
		default:
			if err := os.MkdirAll(filepath.Dir(dst), 0o755); err != nil {
				return nil, err
			}
			if err := os.WriteFile(dst, b, 0o644); err != nil {
				return nil, err
			}
		}
		if !slices.Contains(out, rel) {
			out = append(out, rel)
		}
	}
	return out, nil
}

// writeNew writes data to path (0600, its directory made), refusing a file already there
// (fs.ErrExist): one of two runs at once writes it.
func writeNew(path string, data []byte) error {
	if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
		return err
	}
	f, err := os.OpenFile(path, os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0o600)
	if err != nil {
		return err
	}
	if _, err := f.Write(data); err != nil {
		f.Close()
		os.Remove(path)
		return err
	}
	return f.Close()
}

// initFromEnv is the keys init reads from its environment, never an argument: what it needs to
// reach the registry before .env exists (a pull account, a mirror's CA, another stowage). Each
// given is written into .env.
var initFromEnv = []string{"STOWAGE", "REGISTRY_CA_FILE", "REGISTRY_PULL_USER", "REGISTRY_PULL_PASSWORD"}

// initEnv is the .env init writes: the tool's keys, the store's, each cloud's and the product's, each
// under a comment of its meaning; a value vals holds written, else a default commented out, else empty.
func initEnv(clouds []string, vals env.Values, d *model.Descriptor) []byte {
	var b bytes.Buffer
	section := func(title string, docs []envDoc) {
		fmt.Fprintf(&b, "\n# --- %s ---\n", title)
		for _, e := range docs {
			req := ""
			if e.required {
				req = "required: "
			}
			fmt.Fprintf(&b, "# %s%s\n", req, e.meaning)
			if v := vals.Get(e.key); v != "" {
				fmt.Fprintf(&b, "%s=%s\n", e.key, v)
			} else if e.def != "" && !e.required {
				fmt.Fprintf(&b, "# %s=%s\n", e.key, e.def)
			} else {
				fmt.Fprintf(&b, "%s=%s\n", e.key, e.def)
			}
		}
	}
	fmt.Fprintf(&b, "# Written by stowage-deploy init: each key under its meaning (docs/operations.md, The operator's directory).\n")
	fmt.Fprintf(&b, "# A commented key holds its default.\n")
	meaning := "the cloud"
	if len(clouds) > 1 {
		meaning = "the cloud of a new unit whose stack names none"
	}
	fmt.Fprintf(&b, "\n# %s: scaleway, truenas or vsphere\nPROVIDER=%s\n", meaning, clouds[0])
	fmt.Fprintf(&b, "# the release public keys, the only trust\nRELEASE_PUBLIC_KEY_FILES=%s\n", vals.Get("RELEASE_PUBLIC_KEY_FILES"))
	at := 1 + slices.IndexFunc(toolEnv, func(e envDoc) bool { return e.key == sourcesKey })
	section("stowage-deploy", slices.Insert(slices.Clone(toolEnv), at, addressEnv(addressKey, "the boxes", clouds[0])))
	section("the state store", storeEnv)
	for i, c := range clouds {
		docs := cloudEnv[c]
		if i > 0 {
			docs = append(accessEnv(c), docs...)
		}
		section(c, docs)
	}
	var prod []envDoc
	for _, k := range slices.Sorted(maps.Keys(d.Env)) {
		e := d.Env[k]
		meaning := e.Description
		if meaning == "" {
			meaning = "the root's " + e.Var
		}
		if e.Secret {
			meaning += " (secret)"
		}
		if e.File != "" {
			meaning += " (a file's path)"
		}
		prod = append(prod, envDoc{key: k, meaning: meaning, required: !e.Optional})
	}
	if len(prod) > 0 {
		section(d.Product, prod)
	}
	return b.Bytes()
}
