package provider

import (
	"context"
	"fmt"
	"net"
	"net/url"
	"regexp"
	"strings"

	"github.com/norvexlabs/stowage-deploy/internal/env"
	"github.com/norvexlabs/stowage-deploy/internal/store"
)

func init() { Register("truenas", func() Provider { return &TrueNAS{} }) }

// TrueNAS is one TrueNAS SCALE host: a unit's VM made in one of its pools, the deployments' states
// and objects in an S3-compatible store of the operator's choosing (a service on the host or a
// cloud's object storage).
type TrueNAS struct {
	endpoint, apiKey       string
	pool, parent, attach   string
	gateway                string
	dns                    []string
	insecure               bool
	s3Endpoint, region     string
	bucket, access, secret string
	lock                   string
	state                  *store.S3
}

// poolRe is a ZFS pool name; datasetRe a dataset path under it.
var (
	poolRe    = regexp.MustCompile(`^[A-Za-z][A-Za-z0-9_.:-]*$`)
	datasetRe = regexp.MustCompile(`^[A-Za-z0-9_.:-]+(/[A-Za-z0-9_.:-]+)*$`)
)

func (t *TrueNAS) Name() string { return "truenas" }

func (t *TrueNAS) RequiredEnv() []string {
	return []string{
		"TRUENAS_ENDPOINT", "TRUENAS_API_KEY", "TRUENAS_POOL", "TRUENAS_PARENT_DATASET",
		"TRUENAS_ATTACH", "TRUENAS_GATEWAY", "TRUENAS_DNS",
	}
}

func (t *TrueNAS) StateEnv() []string {
	return []string{"STATE_S3_ENDPOINT", "STATE_BUCKET", "STATE_ACCESS_KEY", "STATE_SECRET_KEY"}
}

func (t *TrueNAS) Configure(v env.Values) error {
	t.endpoint, t.apiKey = v.Get("TRUENAS_ENDPOINT"), v.Get("TRUENAS_API_KEY")
	if u, err := url.Parse(t.endpoint); err != nil || u.Scheme != "wss" || u.Hostname() == "" || u.Path != "/api/current" || !bare(u) {
		return fmt.Errorf("TRUENAS_ENDPOINT=%s: the host's API over TLS, wss://<host>[:<port>]/api/current (the API key never crosses the network in clear)", shown(t.endpoint))
	}
	t.pool, t.parent, t.attach = v.Get("TRUENAS_POOL"), v.Get("TRUENAS_PARENT_DATASET"), v.Get("TRUENAS_ATTACH")
	if err := checkPool(t.pool); err != nil {
		return fmt.Errorf("TRUENAS_POOL: %w", err)
	}
	if !datasetRe.MatchString(t.parent) || dotted(t.parent) {
		return fmt.Errorf("TRUENAS_PARENT_DATASET=%s: a dataset's path under the pool, without the pool (vms, or vms/stowage)", t.parent)
	}
	t.gateway = v.Get("TRUENAS_GATEWAY")
	if !ipv4(t.gateway) {
		return fmt.Errorf("TRUENAS_GATEWAY=%s: an IPv4 address", t.gateway)
	}
	t.dns = env.List(v.Get("TRUENAS_DNS"))
	if len(t.dns) == 0 {
		return fmt.Errorf("TRUENAS_DNS: one IPv4 address at least, comma-separated")
	}
	for _, d := range t.dns {
		if !ipv4(d) {
			return fmt.Errorf("TRUENAS_DNS: %s is not an IPv4 address", d)
		}
	}
	switch ins := v.Or("TRUENAS_INSECURE", "false"); ins {
	case "true", "false":
		t.insecure = ins == "true"
	default:
		return fmt.Errorf("TRUENAS_INSECURE=%s: true or false", ins)
	}
	if LocalState(v) {
		return nil
	}
	var err error
	t.s3Endpoint, t.region = v.Get("STATE_S3_ENDPOINT"), v.Or("STATE_S3_REGION", "us-east-1")
	if u, err := url.Parse(t.s3Endpoint); err != nil || (u.Scheme != "https" && u.Scheme != "http") || u.Hostname() == "" || (u.Path != "" && u.Path != "/") || !bare(u) {
		return fmt.Errorf("STATE_S3_ENDPOINT=%s: the store's URL, https://<host>[:<port>] (http:// on a trusted network alone), no path, user, query or fragment", shown(t.s3Endpoint))
	}
	t.bucket, t.access, t.secret = v.Get("STATE_BUCKET"), v.Get("STATE_ACCESS_KEY"), v.Get("STATE_SECRET_KEY")
	t.lock = v.Or("STATE_LOCK", "true")
	if t.lock != "true" && t.lock != "false" {
		return fmt.Errorf("STATE_LOCK=%s: true or false", t.lock)
	}
	t.state, err = store.NewS3(t.s3Endpoint, t.region, t.bucket, t.access, t.secret)
	return err
}

// shown is a refused URL as a message may show it: never its user part, query or fragment, which
// may carry a key.
func shown(raw string) string {
	u, err := url.Parse(raw)
	if err != nil {
		return "(not a URL)"
	}
	u.User, u.RawQuery, u.ForceQuery, u.Fragment = nil, "", false, ""
	return u.String()
}

// bare is a URL with no user, query or fragment: nothing a backend file or a log would carry
// beside the host.
func bare(u *url.URL) bool {
	return u.User == nil && u.RawQuery == "" && !u.ForceQuery && u.Fragment == ""
}

func ipv4(s string) bool {
	ip := net.ParseIP(s)
	return ip != nil && ip.To4() != nil && ip.String() == s
}

// dotted is a dataset path with a component that starts with a dot (".", ".."): never a dataset.
func dotted(p string) bool {
	for _, c := range strings.Split(p, "/") {
		if strings.HasPrefix(c, ".") {
			return true
		}
	}
	return false
}

func checkPool(p string) error {
	if !poolRe.MatchString(p) {
		return fmt.Errorf("%q is not a pool's name (a letter first, then letters, digits, _ . : -)", p)
	}
	return nil
}

func (t *TrueNAS) DefaultLocation() string { return t.pool }

// CheckLocation: a pool's name. Whether the host has it, OpenTofu's plan says.
func (t *TrueNAS) CheckLocation(loc string) error {
	if err := checkPool(loc); err != nil {
		return fmt.Errorf("location %s: %w", loc, err)
	}
	return nil
}

func (t *TrueNAS) TFVars() map[string]any {
	dns := make([]any, len(t.dns))
	for i, d := range t.dns {
		dns[i] = d
	}
	return map[string]any{
		"parent_dataset": t.parent, "attach": t.attach, "gateway": t.gateway, "dns": dns,
		"insecure": t.insecure,
	}
}

// TFEnv: the host's endpoint and key, which the truenas provider and the VM module's steps read; the
// store's key for the S3 backend.
func (t *TrueNAS) TFEnv() []string {
	e := []string{"TRUENAS_ENDPOINT=" + t.endpoint, "TRUENAS_API_KEY=" + t.apiKey}
	if t.access != "" {
		e = append(e, "AWS_ACCESS_KEY_ID="+t.access, "AWS_SECRET_ACCESS_KEY="+t.secret)
	}
	return e
}

// DropEnv: another login to the host the operator's shell may hold, and its AWS settings (awsEnv):
// the .env's keys are the ones the provider and the backend use.
func (t *TrueNAS) DropEnv() []string {
	return append([]string{"TRUENAS_USERNAME", "TRUENAS_PASSWORD"}, awsEnv...)
}

func (t *TrueNAS) Backend(stateKey string) (string, string) {
	return "s3", fmt.Sprintf(`bucket                      = %q
key                         = %q
region                      = %q
endpoints                   = { s3 = %q }
use_path_style              = true
skip_credentials_validation = true
skip_region_validation      = true
skip_requesting_account_id  = true
skip_s3_checksum            = true
use_lockfile                = %s
`, t.bucket, stateKey, t.region, t.s3Endpoint, t.lock)
}

// State is the state store; nil with the states on this machine (never a nil *S3 in the interface).
func (t *TrueNAS) State() store.Store {
	if t.state == nil {
		return nil
	}
	return t.state
}

// Cleanup: a stopped run leaves nothing no state records on the host (the VM module's disk import
// goes into its staging dataset, which the state holds) and nothing billed.
func (t *TrueNAS) Cleanup(context.Context, string) (string, error) { return "", nil }
