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
	}
}

func TestTrueNASTakesItsHostFromTheEnv(t *testing.T) {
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
	}
	if got := p.TFEnv(); !reflect.DeepEqual(got, wantEnv) {
		t.Fatalf("TFEnv %q", got)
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

// A refused endpoint is never shown with its user part, query or fragment: they may carry a key.
func TestARefusedEndpointNeverShowsItsUserPart(t *testing.T) {
	for raw, shown := range map[string]string{
		"https://AKIDSECRET:s3cr3tpass@192.0.2.1:9000":      "192.0.2.1:9000",
		"wss://nas/api/current?api_key=1-s3cr3t#AKIDSECRET": "wss://nas/api/current",
		"wss://k:%zz-s3cr3t@host":                           "(not a URL)",
		"root:s3cr3t@nas":                                   "(not a URL)",
		"wss:AKIDSECRET:s3cr3t@nas":                         "(not a URL)",
		"AKIDSECRET/s3cr3t@nas":                             "(not a URL)",
	} {
		v := tn()
		v["TRUENAS_ENDPOINT"] = raw
		_, err := For(v)
		if err == nil || strings.Contains(err.Error(), "s3cr3t") || strings.Contains(err.Error(), "AKIDSECRET") || !strings.Contains(err.Error(), shown) {
			t.Errorf("%s: %v", raw, err)
		}
	}
}
