// Package backend is where an operator's states and objects are kept: one store for every
// deployment and every cloud, named by .env's STATE_* keys alone. It is both the state backend
// OpenTofu runs on (its configuration, its key) and the object store stowage-deploy keeps its own
// objects in (docs/operations.md, "Store"). It knows no cloud: the store of units on several clouds
// is the same one, and it opens with no cloud's key.
package backend

import (
	"fmt"
	"net/url"
	"os"
	"path/filepath"

	"github.com/hashicorp/hcl/v2/hclwrite"
	"github.com/zclconf/go-cty/cty"

	"github.com/norvexlabs/stowage-deploy/internal/env"
	"github.com/norvexlabs/stowage-deploy/internal/store"
)

// Kind is the kind of the one empty backend block a root declares (contract rule 1), whatever its
// cloud: the store is S3-compatible, and a store on this machine replaces the block by an override.
const Kind = "s3"

// Required is the .env keys of the S3-compatible store.
var Required = []string{"STATE_S3_ENDPOINT", "STATE_BUCKET", "STATE_ACCESS_KEY", "STATE_SECRET_KEY"}

// defaultRegion is the region requests are signed for when STATE_S3_REGION is unset: the one an
// S3-compatible service of no region takes.
const defaultRegion = "us-east-1"

// Backend is the store: an S3-compatible bucket, or a directory of this machine (STATE_STORE=local).
type Backend struct {
	endpoint, region       string
	bucket, access, secret string
	lock                   string
	objects                store.Store
	dir                    string
}

// Open opens the store v names (STATE_STORE: s3, the default, or local; home: the operator's
// directory, a relative STATE_DIR's). A store's missing key is refused as an *env.Missing naming
// every one.
func Open(home string, v env.Values) (*Backend, error) {
	switch k := v.Or("STATE_STORE", "s3"); k {
	case "s3":
		return openS3(v)
	case "local":
		dir := v.Or("STATE_DIR", ".state")
		if !filepath.IsAbs(dir) {
			dir = filepath.Join(home, dir)
		}
		return &Backend{dir: dir, objects: &store.Dir{Root: dir}}, nil
	default:
		return nil, fmt.Errorf("STATE_STORE %q: s3 (an S3-compatible bucket, the default) or local (a directory of this machine, STATE_DIR)", k)
	}
}

func openS3(v env.Values) (*Backend, error) {
	if v.Get("STATE_DIR") != "" {
		return nil, fmt.Errorf("STATE_DIR is STATE_STORE=local's: leave it out, or give STATE_STORE=local")
	}
	if err := v.Require(Required...); err != nil {
		return nil, fmt.Errorf("%w (the state store's own keys, whatever the cloud; %snone with STATE_STORE=local)", err, RegionNote(v))
	}
	b := &Backend{
		endpoint: v.Get("STATE_S3_ENDPOINT"), region: v.Or("STATE_S3_REGION", defaultRegion),
		bucket: v.Get("STATE_BUCKET"), access: v.Get("STATE_ACCESS_KEY"), secret: v.Get("STATE_SECRET_KEY"),
	}
	if u, err := url.Parse(b.endpoint); err != nil || (u.Scheme != "https" && u.Scheme != "http") || u.Hostname() == "" || (u.Path != "" && u.Path != "/") || !env.BareURL(u) {
		return nil, fmt.Errorf("STATE_S3_ENDPOINT=%s: the store's URL, https://<host>[:<port>] (http:// on a trusted network alone), no path, user, query or fragment", env.ShownURL(b.endpoint))
	}
	var err error
	if b.lock, err = v.Flag("STATE_LOCK", "true"); err != nil {
		return nil, err
	}
	if b.objects, err = store.NewS3(b.endpoint, b.region, b.bucket, b.access, b.secret); err != nil {
		return nil, err
	}
	return b, nil
}

// RegionNote is what a refusal of a missing key says of STATE_S3_REGION, which has a default and is
// therefore never missing, though wrong for most endpoints: "" once v gives it.
func RegionNote(v env.Values) string {
	if v.Get("STATE_S3_REGION") != "" {
		return ""
	}
	return "STATE_S3_REGION beside them, the region the endpoint is of: unset, it is " + defaultRegion + "; "
}

// Objects is the store stowage-deploy's own objects are in, the states beside them.
func (b *Backend) Objects() store.Store { return b.objects }

// Local is whether the states are kept on this machine: a root's backend block is then replaced by
// OpenTofu's local backend.
func (b *Backend) Local() bool { return b.dir != "" }

// Path is the file stateKey's state is kept in when Local.
func (b *Backend) Path(stateKey string) string {
	return filepath.Join(b.dir, filepath.FromSlash(stateKey))
}

// Config is the content of the -backend-config file for a state's key. It holds no credential:
// OpenTofu writes it to its data directory and to plan files (TFEnv gives the key).
func (b *Backend) Config(stateKey string) string {
	if b.Local() {
		return fmt.Sprintf("path = %s\n", quote(b.Path(stateKey)))
	}
	return fmt.Sprintf(`bucket                      = %s
key                         = %s
region                      = %s
endpoints                   = { s3 = %s }
use_path_style              = true
skip_credentials_validation = true
skip_region_validation      = true
skip_requesting_account_id  = true
skip_s3_checksum            = true
use_lockfile                = %s
`, quote(b.bucket), quote(stateKey), quote(b.region), quote(b.endpoint), b.lock)
}

// quote is s as an HCL string, nothing in it a template.
func quote(s string) []byte { return hclwrite.TokensForValue(cty.StringVal(s)).Bytes() }

// TFEnv is the store's key as OpenTofu's S3 backend reads it (KEY=VALUE), secret: it never reaches
// a log or an argument. None when Local.
func (b *Backend) TFEnv() []string {
	if b.Local() {
		return nil
	}
	return []string{"AWS_ACCESS_KEY_ID=" + b.access, "AWS_SECRET_ACCESS_KEY=" + b.secret}
}

// TFSettings is what OpenTofu is given beside TFEnv that is no secret, whichever the store: the
// operator's AWS files (~/.aws/config, ~/.aws/credentials) read as empty, since the S3 backend would
// take their default profile's settings (another endpoint, a CA bundle) with the .env's key.
func (b *Backend) TFSettings() []string {
	return []string{"AWS_CONFIG_FILE=" + os.DevNull, "AWS_SHARED_CREDENTIALS_FILE=" + os.DevNull}
}

// DropEnv is the AWS settings of the operator's shell, every one: the S3 backend would read them
// beside the .env's key (a session token, a profile, another endpoint, a customer encryption key).
func (b *Backend) DropEnv() []string { return []string{"AWS_*"} }
