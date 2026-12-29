package backend

import (
	"errors"
	"maps"
	"path/filepath"
	"reflect"
	"slices"
	"strings"
	"testing"

	"github.com/norvexlabs/stowage-deploy/internal/env"
)

func s3() env.Values {
	return env.Values{
		"STATE_S3_ENDPOINT": "https://s3.nl-ams.scw.cloud", "STATE_S3_REGION": "nl-ams", "STATE_BUCKET": "states",
		"STATE_ACCESS_KEY": "STORE-AK", "STATE_SECRET_KEY": "STORE-SK",
	}
}

// The store is an S3-compatible bucket by its own keys: its backend configuration names the bucket,
// the key and the endpoint, and holds no credential (OpenTofu writes it to its data directory and
// to plan files); the key is OpenTofu's by the environment.
func TestTheStoreIsABucketByItsOwnKeys(t *testing.T) {
	t.Parallel()
	b, err := Open("", s3())
	if err != nil {
		t.Fatal(err)
	}
	const want = `bucket                      = "states"
key                         = "stowage-deploy/acme/gateway.tfstate"
region                      = "nl-ams"
endpoints                   = { s3 = "https://s3.nl-ams.scw.cloud" }
use_path_style              = true
skip_credentials_validation = true
skip_region_validation      = true
skip_requesting_account_id  = true
skip_s3_checksum            = true
use_lockfile                = true
`
	if got := b.Config("stowage-deploy/acme/gateway.tfstate"); got != want {
		t.Errorf("config\n%s", got)
	}
	if got := b.TFEnv(); !reflect.DeepEqual(got, []string{"AWS_ACCESS_KEY_ID=STORE-AK", "AWS_SECRET_ACCESS_KEY=STORE-SK"}) {
		t.Errorf("TFEnv %q", got)
	}
	if d := b.Objects().Describe(); b.Local() || d != "s3://states (s3.nl-ams.scw.cloud)" {
		t.Errorf("%v %s", b.Local(), d)
	}
	v := s3()
	delete(v, "STATE_S3_REGION")
	v["STATE_LOCK"] = "false"
	if b, err = Open("", v); err != nil {
		t.Fatal(err)
	}
	for _, want := range []string{`region                      = "us-east-1"`, "use_lockfile                = false"} {
		if got := b.Config("k"); !strings.Contains(got, want) {
			t.Errorf("missing %q in\n%s", want, got)
		}
	}
	// A value is never an HCL template.
	if got := b.Config("p${x}/k"); !strings.Contains(got, `"p$${x}/k"`) {
		t.Errorf("a template: %s", got)
	}
}

// Each missing key is refused by name, all of them at once.
func TestTheStoreNamesTheKeysItLacks(t *testing.T) {
	t.Parallel()
	for _, k := range Required {
		v := s3()
		delete(v, k)
		_, err := Open("", v)
		if m := (*env.Missing)(nil); !errors.As(err, &m) || !reflect.DeepEqual(m.Keys, []string{k}) || !strings.Contains(err.Error(), ".env lacks "+k+" (the state store's own keys") {
			t.Errorf("%s: %v", k, err)
		}
	}
	// The region has a default, wrong for most stores: named beside them, until it is given.
	const region = "STATE_S3_REGION beside them, the region the endpoint is of: unset, it is us-east-1; "
	v := s3()
	delete(v, "STATE_SECRET_KEY")
	if _, err := Open("", v); err == nil || strings.Contains(err.Error(), "STATE_S3_REGION") {
		t.Errorf("the region given: %v", err)
	}
	delete(v, "STATE_S3_REGION")
	if _, err := Open("", v); err == nil || !strings.Contains(err.Error(), region) {
		t.Errorf("no region: %v", err)
	}
	if _, err := Open("", env.Values{}); err == nil || !strings.Contains(err.Error(), ".env lacks STATE_ACCESS_KEY STATE_BUCKET STATE_S3_ENDPOINT STATE_SECRET_KEY ") {
		t.Errorf("none given: %v", err)
	}
}

func TestTheStoreRefusesAWrongValueNamingItsKey(t *testing.T) {
	t.Parallel()
	for k, vals := range map[string]map[string]bool{
		"STATE_S3_ENDPOINT": {
			"https://s3.example": true, "http://192.0.2.1:9000": true, "https://s3.example/": true,
			"ftp://s3.example": false, "s3.example": false, "https://s3.example/bucket": false,
			"https://k:s@s3.example": false, "https://s3.example?x=1": false, "https://s3.example#f": false, "https://:9000": false,
		},
		"STATE_LOCK":  {"true": true, "false": true, "yes": false, "true\nx = 1": false},
		"STATE_STORE": {"s3": true, "disk": false},
		"STATE_DIR":   {"": true, "/x": false},
	} {
		for val, ok := range vals {
			v := s3()
			v[k] = val
			_, err := Open("", v)
			if (err == nil) != ok || (err != nil && !strings.Contains(err.Error(), k)) {
				t.Errorf("%s=%q: got %v", k, val, err)
			}
		}
	}
}

// A refused endpoint is never shown with its user part, query or fragment: they may carry a key.
func TestARefusedEndpointNeverShowsAKey(t *testing.T) {
	t.Parallel()
	for raw, shown := range map[string]string{
		"https://AKIDSECRET:s3cr3tpass@192.0.2.1:9000": "192.0.2.1:9000",
		"https://nas/x?api_key=1-s3cr3t#AKIDSECRET":    "https://nas/x",
		"https://k:%zz-s3cr3t@host":                    "(not a URL)",
		"AKIDSECRET:s3cr3t@h:9000":                     "(not a URL)",
		"https:AKIDSECRET:s3cr3t@h":                    "(not a URL)",
		"AKIDSECRET/s3cr3t@h":                          "(not a URL)",
		"https://h/AKIDSECRET:s3cr3t@h":                "(not a URL)",
	} {
		v := s3()
		v["STATE_S3_ENDPOINT"] = raw
		_, err := Open("", v)
		if err == nil || strings.Contains(err.Error(), "s3cr3t") || strings.Contains(err.Error(), "AKIDSECRET") || !strings.Contains(err.Error(), shown) {
			t.Errorf("%s: %v", raw, err)
		}
	}
}

// With STATE_STORE=local the store is a directory of this machine: no key is needed, none given is
// read, and OpenTofu gets none.
func TestALocalStoreNeedsNoKey(t *testing.T) {
	t.Parallel()
	home := t.TempDir()
	other := s3()
	maps.Copy(other, env.Values{"STATE_STORE": "local", "STATE_LOCK": "not read", "STATE_S3_ENDPOINT": "not read"})
	for _, c := range []struct {
		v   env.Values
		dir string
	}{
		{env.Values{"STATE_STORE": "local"}, filepath.Join(home, ".state")},
		{env.Values{"STATE_STORE": "local", "STATE_DIR": "kept"}, filepath.Join(home, "kept")},
		{env.Values{"STATE_STORE": "local", "STATE_DIR": "/srv/states"}, "/srv/states"},
		{other, filepath.Join(home, ".state")},
	} {
		b, err := Open(home, c.v)
		if err != nil {
			t.Errorf("%v: %v", c.v, err)
			continue
		}
		file := filepath.Join(c.dir, "sd", "acme", "hub.tfstate")
		if !b.Local() || b.Path("sd/acme/hub.tfstate") != file || b.Config("sd/acme/hub.tfstate") != "path = \""+file+"\"\n" || b.Objects().Describe() != "dir://"+c.dir {
			t.Errorf("%v: %s %q %s", c.v, b.Path("sd/acme/hub.tfstate"), b.Config("sd/acme/hub.tfstate"), b.Objects().Describe())
		}
		if len(b.TFEnv()) != 0 {
			t.Errorf("%v: TFEnv %q", c.v, b.TFEnv())
		}
	}
}

// Every AWS setting of the shell is dropped, and the operator's AWS files read as empty, whichever the store.
func TestTheShellsAWSSettingsAreTheStoresToDrop(t *testing.T) {
	t.Parallel()
	for _, v := range []env.Values{s3(), {"STATE_STORE": "local"}} {
		b, err := Open("", v)
		if err != nil {
			t.Fatal(err)
		}
		if !slices.Contains(b.DropEnv(), "AWS_*") {
			t.Errorf("%q", b.DropEnv())
		}
		if got := b.TFSettings(); !slices.Equal(got, []string{"AWS_CONFIG_FILE=/dev/null", "AWS_SHARED_CREDENTIALS_FILE=/dev/null"}) {
			t.Errorf("%q", got)
		}
	}
}
