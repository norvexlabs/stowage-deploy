package provider

import (
	"fmt"
	"net"
	"net/url"

	"github.com/norvexlabs/stowage-deploy/internal/env"
	"github.com/norvexlabs/stowage-deploy/internal/store"
)

// s3State is the state store of a cloud with no object storage of its own: any S3-compatible store
// the operator names (STATE_S3_ENDPOINT, STATE_S3_REGION, STATE_BUCKET, STATE_ACCESS_KEY,
// STATE_SECRET_KEY, STATE_LOCK), or none with STATE_STORE=local. A cloud embeds it for its
// StateEnv, Backend and State, configures it last (configureState) and adds stateTFEnv to its TFEnv.
type s3State struct {
	s3Endpoint, region     string
	bucket, access, secret string
	lock                   string
	state                  *store.S3
}

func (s *s3State) StateEnv() []string {
	return []string{"STATE_S3_ENDPOINT", "STATE_BUCKET", "STATE_ACCESS_KEY", "STATE_SECRET_KEY"}
}

// configureState reads the store's keys and opens it; with LocalState(v), nothing (no store, no key
// for OpenTofu).
func (s *s3State) configureState(v env.Values) error {
	if LocalState(v) {
		return nil
	}
	var err error
	s.s3Endpoint, s.region = v.Get("STATE_S3_ENDPOINT"), v.Or("STATE_S3_REGION", "us-east-1")
	if u, err := url.Parse(s.s3Endpoint); err != nil || (u.Scheme != "https" && u.Scheme != "http") || u.Hostname() == "" || (u.Path != "" && u.Path != "/") || !bare(u) {
		return fmt.Errorf("STATE_S3_ENDPOINT=%s: the store's URL, https://<host>[:<port>] (http:// on a trusted network alone), no path, user, query or fragment", shown(s.s3Endpoint))
	}
	s.bucket, s.access, s.secret = v.Get("STATE_BUCKET"), v.Get("STATE_ACCESS_KEY"), v.Get("STATE_SECRET_KEY")
	if s.lock, err = flag(v, "STATE_LOCK", "true"); err != nil {
		return err
	}
	s.state, err = store.NewS3(s.s3Endpoint, s.region, s.bucket, s.access, s.secret)
	return err
}

// stateTFEnv is the store's key as the S3 backend reads it; none with the states on this machine.
func (s *s3State) stateTFEnv() []string {
	if s.access == "" {
		return nil
	}
	return []string{"AWS_ACCESS_KEY_ID=" + s.access, "AWS_SECRET_ACCESS_KEY=" + s.secret}
}

func (s *s3State) Backend(stateKey string) (string, string) {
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
`, s.bucket, stateKey, s.region, s.s3Endpoint, s.lock)
}

// State is the state store; nil with the states on this machine (never a nil *S3 in the interface).
func (s *s3State) State() store.Store {
	if s.state == nil {
		return nil
	}
	return s.state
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

// flag is key's value, true or false exactly, def when unset.
func flag(v env.Values, key, def string) (string, error) {
	switch f := v.Or(key, def); f {
	case "true", "false":
		return f, nil
	default:
		return "", fmt.Errorf("%s=%s: true or false", key, f)
	}
}

// ipv4Key is key's value, an IPv4 address.
func ipv4Key(v env.Values, key string) (string, error) {
	g := v.Get(key)
	if !ipv4(g) {
		return "", fmt.Errorf("%s=%s: an IPv4 address", key, g)
	}
	return g, nil
}

// dnsList is key's value, IPv4 addresses, comma-separated, one at least.
func dnsList(v env.Values, key string) ([]string, error) {
	dns := env.List(v.Get(key))
	if len(dns) == 0 {
		return nil, fmt.Errorf("%s: one IPv4 address at least, comma-separated", key)
	}
	for _, d := range dns {
		if !ipv4(d) {
			return nil, fmt.Errorf("%s: %s is not an IPv4 address", key, d)
		}
	}
	return dns, nil
}

// anyList is l as a variable's list value.
func anyList(l []string) []any {
	out := make([]any, len(l))
	for i, s := range l {
		out[i] = s
	}
	return out
}
