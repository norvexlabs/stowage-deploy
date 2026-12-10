package provider

import (
	"context"
	"fmt"
	"net/url"
	"regexp"
	"strings"

	"github.com/norvexlabs/stowage-deploy/internal/env"
)

func init() { Register("truenas", func() Provider { return &TrueNAS{} }) }

// TrueNAS is one TrueNAS SCALE host: a unit's VM made in one of its pools, the deployments' states
// and objects in an S3-compatible store of the operator's choosing (a service on the host or a
// cloud's object storage).
type TrueNAS struct {
	endpoint, apiKey     string
	pool, parent, attach string
	gateway              string
	dns                  []string
	insecure             bool
	s3State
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
	var err error
	if t.gateway, err = ipv4Key(v, "TRUENAS_GATEWAY"); err != nil {
		return err
	}
	if t.dns, err = dnsList(v, "TRUENAS_DNS"); err != nil {
		return err
	}
	ins, err := flag(v, "TRUENAS_INSECURE", "false")
	if err != nil {
		return err
	}
	t.insecure = ins == "true"
	return t.configureState(v)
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
	return map[string]any{
		"parent_dataset": t.parent, "attach": t.attach, "gateway": t.gateway, "dns": anyList(t.dns),
		"insecure": t.insecure,
	}
}

// TFEnv: the host's endpoint and key, which the truenas provider, the VM module's steps and its stop
// before a destroy (stowage_truenas_vm_stop) read; TRUENAS_INSECURE_SKIP_VERIFY=1 with
// TRUENAS_INSECURE=true, as that stop reads the certificate's check from the environment alone (the
// insecure variable does not reach it); the store's key for the S3 backend.
func (t *TrueNAS) TFEnv() []string {
	env := []string{"TRUENAS_ENDPOINT=" + t.endpoint, "TRUENAS_API_KEY=" + t.apiKey}
	if t.insecure {
		env = append(env, "TRUENAS_INSECURE_SKIP_VERIFY=1")
	}
	return append(env, t.stateTFEnv()...)
}

// TFSettings: none (insecure is an account variable).
func (t *TrueNAS) TFSettings() []string { return nil }

// DropEnv: another login to the host the operator's shell may hold, another address of it
// (TRUENAS_URL), another check of its certificate (TRUENAS_INSECURE_SKIP_VERIFY, TRUENAS_CA_CERT: the
// host's certificate is checked against this machine's trusted CAs unless TRUENAS_INSECURE=true), and
// its AWS settings (awsEnv): the .env's keys are the ones the providers and the backend use.
func (t *TrueNAS) DropEnv() []string {
	return append([]string{
		"TRUENAS_USERNAME", "TRUENAS_PASSWORD", "TRUENAS_URL", "TRUENAS_INSECURE_SKIP_VERIFY", "TRUENAS_CA_CERT",
	}, awsEnv...)
}

// Cleanup: a stopped run leaves nothing no state records on the host (the VM module's disk import
// goes into its staging dataset, which the state holds) and nothing billed.
func (t *TrueNAS) Cleanup(context.Context, string) (string, error) { return "", nil }
