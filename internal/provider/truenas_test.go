package provider

import (
	"context"
	"reflect"
	"slices"
	"strings"
	"testing"

	"github.com/norvexlabs/stowage-deploy/internal/env"
)

func tn() env.Values {
	return env.Values{
		"PROVIDER":         "truenas",
		"TRUENAS_ENDPOINT": "wss://192.0.2.1:444/api/current", "TRUENAS_API_KEY": "1-key",
		"TRUENAS_POOL": "fast", "TRUENAS_PARENT_DATASET": "vms/stowage", "TRUENAS_ATTACH": "br0",
		"TRUENAS_GATEWAY": "192.0.2.254", "TRUENAS_DNS": "192.0.2.53, 198.51.100.53",
		"STATE_S3_ENDPOINT": "https://192.0.2.1:9000", "STATE_BUCKET": "states",
		"STATE_ACCESS_KEY": "AK", "STATE_SECRET_KEY": "SK",
	}
}

func TestTrueNASTakesItsHostAndStoreFromTheEnv(t *testing.T) {
	p, err := For(tn())
	if err != nil {
		t.Fatal(err)
	}
	if p.Name() != "truenas" || p.DefaultLocation() != "fast" {
		t.Fatalf("%s %s", p.Name(), p.DefaultLocation())
	}
	want := map[string]any{
		"parent_dataset": "vms/stowage", "attach": "br0", "gateway": "192.0.2.254",
		"dns": []any{"192.0.2.53", "198.51.100.53"}, "insecure": false,
	}
	if got := p.TFVars(); !reflect.DeepEqual(got, want) {
		t.Fatalf("TFVars %#v", got)
	}
	wantEnv := []string{
		"TRUENAS_ENDPOINT=wss://192.0.2.1:444/api/current", "TRUENAS_API_KEY=1-key",
		"AWS_ACCESS_KEY_ID=AK", "AWS_SECRET_ACCESS_KEY=SK",
	}
	if got := p.TFEnv(); !reflect.DeepEqual(got, wantEnv) {
		t.Fatalf("TFEnv %q", got)
	}
	if got := p.DropEnv(); !reflect.DeepEqual(got, append([]string{
		"TRUENAS_USERNAME", "TRUENAS_PASSWORD", "TRUENAS_URL", "TRUENAS_INSECURE_SKIP_VERIFY", "TRUENAS_CA_CERT",
	}, awsEnv...)) {
		t.Fatalf("DropEnv %q", got)
	}
	if d := p.State().Describe(); d != "s3://states (192.0.2.1:9000)" {
		t.Fatal(d)
	}
	if msg, err := p.Cleanup(context.Background(), "acme"); msg != "" || err != nil {
		t.Fatalf("%q %v", msg, err)
	}
}

func TestTrueNASInsecureIsABool(t *testing.T) {
	for val, want := range map[string]any{"true": true, "false": false} {
		v := tn()
		v["TRUENAS_INSECURE"] = val
		p, err := For(v)
		if err != nil {
			t.Fatalf("%s: %v", val, err)
		}
		if got := p.TFVars()["insecure"]; got != want {
			t.Errorf("%s: %v", val, got)
		}
		skip := slices.Contains(p.TFEnv(), "TRUENAS_INSECURE_SKIP_VERIFY=1")
		if skip != want || strings.Count(strings.Join(p.TFEnv(), " "), "TRUENAS_INSECURE_SKIP_VERIFY") > 1 {
			t.Errorf("%s: TFEnv %q", val, p.TFEnv())
		}
	}
	for _, val := range []string{"yes", "1", "TRUE", "t"} {
		v := tn()
		v["TRUENAS_INSECURE"] = val
		if _, err := For(v); err == nil || !strings.Contains(err.Error(), "TRUENAS_INSECURE="+val) {
			t.Errorf("%s: got %v", val, err)
		}
	}
}

func TestTrueNASNamesTheKeysItLacks(t *testing.T) {
	for _, k := range (&TrueNAS{}).RequiredEnv() {
		v := tn()
		delete(v, k)
		if _, err := For(v); err == nil || !strings.Contains(err.Error(), k) {
			t.Errorf("%s: got %v", k, err)
		}
	}
}

func TestTrueNASRefusesAWrongValueNamingItsKey(t *testing.T) {
	for k, vals := range map[string]map[string]bool{
		"TRUENAS_ENDPOINT": {
			"wss://nas:444/api/current": true, "wss://192.0.2.1/api/current": true,
			"ws://192.0.2.1:444/api/current": false, "https://nas/api/current": false, "wss://": false, "nas": false,
			"wss://nas": false, "wss://nas/api": false, "wss://:444/api/current": false, "wss://u:p@nas/api/current": false,
			"wss://nas/api/current?x=1": false, "wss://nas/api/current#f": false,
		},
		"TRUENAS_POOL":           {"fast": true, "tank_2.a:b-c": true, "2fast": false, "fast/vms": false, "": false},
		"TRUENAS_PARENT_DATASET": {"vms": true, "vms/stowage": true, "vms/a.b": true, "/vms": false, "vms/": false, "fast vms": false, ".": false, "vms/..": false, "vms/.x": false},
		"TRUENAS_GATEWAY":        {"192.0.2.254": true, "2001:db8::1": false, "::ffff:192.0.2.254": false, "192.0.2": false},
		"TRUENAS_DNS":            {"192.0.2.53": true, "192.0.2.53,192.0.2.54": true, " , ": false, "192.0.2.53,2001:db8::53": false},
		"STATE_S3_ENDPOINT": {
			"https://s3.example": true, "http://192.0.2.1:9000": true, "https://s3.example/": true,
			"ftp://s3.example": false, "s3.example": false, "https://s3.example/bucket": false,
			"https://k:s@s3.example": false, "https://s3.example?x=1": false, "https://s3.example#f": false, "https://:9000": false,
		},
		"STATE_LOCK": {"true": true, "false": true, "yes": false, "true\nx = 1": false},
	} {
		for val, ok := range vals {
			v := tn()
			v[k] = val
			_, err := For(v)
			if (err == nil) != ok || (err != nil && !strings.Contains(err.Error(), k)) {
				t.Errorf("%s=%q: got %v", k, val, err)
			}
		}
	}
}

func TestTrueNASLocationIsAPool(t *testing.T) {
	p, _ := For(tn())
	for loc, ok := range map[string]bool{"slow": true, "fast": true, "fast/vms": false, "9": false, "": false} {
		if err := p.CheckLocation(loc); (err == nil) != ok {
			t.Errorf("%s: %v", loc, err)
		}
	}
}

func TestTrueNASBackendIsTheStoreWithPathStyleAndItsLock(t *testing.T) {
	v := tn()
	v["STATE_S3_REGION"] = "garage"
	v["STATE_LOCK"] = "false"
	p, _ := For(v)
	kind, cfg := p.Backend("stowage-deploy/acme/gateway.tfstate")
	for _, want := range []string{
		`bucket                      = "states"`, `key                         = "stowage-deploy/acme/gateway.tfstate"`,
		`region                      = "garage"`, `s3 = "https://192.0.2.1:9000"`,
		"use_path_style              = true", "use_lockfile                = false",
	} {
		if !strings.Contains(cfg, want) {
			t.Errorf("missing %q in\n%s", want, cfg)
		}
	}
	if kind != "s3" {
		t.Fatal(kind)
	}
	_, cfg = func() (string, string) { p, _ := For(tn()); return p.Backend("k") }()
	for _, want := range []string{`region                      = "us-east-1"`, "use_lockfile                = true"} {
		if !strings.Contains(cfg, want) {
			t.Errorf("defaults: missing %q in\n%s", want, cfg)
		}
	}
}

func TestScalewayRefusesALockThatIsNotABool(t *testing.T) {
	for val, ok := range map[string]bool{"true": true, "false": true, "no": false, "true\nx = 1": false} {
		v := scw()
		v["STATE_LOCK"] = val
		if _, err := For(v); (err == nil) != ok || (err != nil && !strings.Contains(err.Error(), "STATE_LOCK")) {
			t.Errorf("%q: %v", val, err)
		}
	}
}

// The shell's AWS settings never reach OpenTofu's backend, on either cloud: the .env's key alone.
func TestTheShellsAWSSettingsAreDropped(t *testing.T) {
	ps, _ := For(scw())
	pt, _ := For(tn())
	for _, p := range []Provider{ps, pt} {
		drop := map[string]bool{}
		for _, k := range p.DropEnv() {
			drop[k] = true
		}
		for _, k := range []string{"AWS_SESSION_TOKEN", "AWS_PROFILE", "AWS_SHARED_CREDENTIALS_FILE", "AWS_ENDPOINT_URL_S3"} {
			if !drop[k] {
				t.Errorf("%s: %s reaches OpenTofu", p.Name(), k)
			}
		}
		for _, k := range []string{"AWS_ACCESS_KEY_ID", "AWS_SECRET_ACCESS_KEY"} {
			if drop[k] {
				t.Errorf("%s: %s, the key it gives, dropped", p.Name(), k)
			}
		}
	}
}

// A refused endpoint is never shown with its user part: it may carry a key.
func TestARefusedEndpointNeverShowsItsUserPart(t *testing.T) {
	for _, k := range []string{"TRUENAS_ENDPOINT", "STATE_S3_ENDPOINT"} {
		v := tn()
		v[k] = "https://AKIDSECRET:s3cr3tpass@192.0.2.1:9000"
		_, err := For(v)
		if err == nil || strings.Contains(err.Error(), "s3cr3tpass") || strings.Contains(err.Error(), "AKIDSECRET") || !strings.Contains(err.Error(), "192.0.2.1:9000") {
			t.Errorf("%s: %v", k, err)
		}
	}
	for _, k := range []string{"TRUENAS_ENDPOINT", "STATE_S3_ENDPOINT"} {
		v := tn()
		v[k] = "wss://nas/api/current?api_key=1-s3cr3t#tok"
		if _, err := For(v); err == nil || strings.Contains(err.Error(), "s3cr3t") || strings.Contains(err.Error(), "tok") {
			t.Errorf("%s: %v", k, err)
		}
	}
	v := tn()
	v["STATE_S3_ENDPOINT"] = "https://k:%zz@host"
	if _, err := For(v); err == nil || strings.Contains(err.Error(), "%zz") {
		t.Errorf("unparsed: %v", err)
	}
}

// With the states kept on this machine (STATE_STORE=local), a cloud needs none of its state
// store's keys and opens no store; OpenTofu gets no store key. Otherwise each is required.
func TestALocalStateNeedsNoStateStore(t *testing.T) {
	for _, v := range []env.Values{tn(), {"PROVIDER": "scaleway", "SCW_ACCESS_KEY": "a", "SCW_SECRET_KEY": "s", "SCW_DEFAULT_PROJECT_ID": "p", "DISK_BUCKET": "d", "STATE_BUCKET": "b"}} {
		name := v["PROVIDER"]
		for _, k := range []string{"STATE_S3_ENDPOINT", "STATE_BUCKET", "STATE_ACCESS_KEY", "STATE_SECRET_KEY"} {
			delete(v, k)
		}
		if _, err := For(v); err == nil || !strings.Contains(err.Error(), "STATE_BUCKET") {
			t.Fatalf("%s: a store's key not required: %v", name, err)
		}
		v["STATE_STORE"] = "local"
		p, err := For(v)
		if err != nil {
			t.Fatalf("%s: %v", name, err)
		}
		if p.State() != nil {
			t.Fatalf("%s: a store opened", name)
		}
		if name == "truenas" && strings.Contains(strings.Join(p.TFEnv(), " "), "AWS_") {
			t.Fatalf("%s: %q", name, p.TFEnv())
		}
	}
}
