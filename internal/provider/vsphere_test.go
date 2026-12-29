package provider

import (
	"context"
	"reflect"
	"strings"
	"testing"

	"github.com/norvexlabs/stowage-deploy/internal/env"
)

func vs() env.Values {
	return env.Values{
		"PROVIDER":       "vsphere",
		"VSPHERE_SERVER": "vc.example.com", "VSPHERE_USER": "deploy@vsphere.local", "VSPHERE_PASSWORD": "pa55-word",
		"VSPHERE_DATACENTER": "dc1", "VSPHERE_ESXI_HOST": "esx1.example.com", "VSPHERE_DATASTORE": "ds-fast",
		"VSPHERE_NETWORK": "VM Network", "VSPHERE_GATEWAY": "192.0.2.254", "VSPHERE_DNS": "192.0.2.53, 198.51.100.53",
	}
}

func TestVSphereTakesItsVCenterFromTheEnv(t *testing.T) {
	p, err := For(vs())
	if err != nil {
		t.Fatal(err)
	}
	if p.Name() != "vsphere" || p.DefaultLocation() != "ds-fast" {
		t.Fatalf("%s %s", p.Name(), p.DefaultLocation())
	}
	want := map[string]any{
		"datacenter": "dc1", "cluster": nil, "esxi_host": "esx1.example.com", "folder": nil,
		"network": "VM Network", "gateway": "192.0.2.254", "dns": []any{"192.0.2.53", "198.51.100.53"},
	}
	if got := p.TFVars(); !reflect.DeepEqual(got, want) {
		t.Fatalf("TFVars %#v", got)
	}
	wantEnv := []string{
		"VSPHERE_SERVER=vc.example.com", "VSPHERE_PASSWORD=pa55-word",
	}
	if got := p.TFEnv(); !reflect.DeepEqual(got, wantEnv) {
		t.Fatalf("TFEnv %q", got)
	}
	if got := p.TFSettings(""); !reflect.DeepEqual(got, []string{"VSPHERE_USER=deploy@vsphere.local", "VSPHERE_ALLOW_UNVERIFIED_SSL=false"}) {
		t.Fatalf("TFSettings %q", got)
	}
	if msg, err := p.Cleanup(context.Background(), "acme"); msg != "" || err != nil {
		t.Fatalf("%q %v", msg, err)
	}
}

func TestVSphereGivesItsClusterAndFolderWhenSet(t *testing.T) {
	v := vs()
	v["VSPHERE_CLUSTER"], v["VSPHERE_FOLDER"] = "c1", "stowage/prod"
	p, err := For(v)
	if err != nil {
		t.Fatal(err)
	}
	if tv := p.TFVars(); tv["cluster"] != "c1" || tv["folder"] != "stowage/prod" {
		t.Fatalf("%#v", tv)
	}
}

func TestVSphereAllowUnverifiedSSLIsABool(t *testing.T) {
	for _, val := range []string{"true", "false"} {
		v := vs()
		v["VSPHERE_ALLOW_UNVERIFIED_SSL"] = val
		p, err := For(v)
		if err != nil {
			t.Fatalf("%s: %v", val, err)
		}
		if got := p.TFSettings(""); !reflect.DeepEqual(got, []string{"VSPHERE_USER=deploy@vsphere.local", "VSPHERE_ALLOW_UNVERIFIED_SSL=" + val}) {
			t.Errorf("%s: %q", val, got)
		}
	}
	for _, val := range []string{"yes", "1", "TRUE", "t"} {
		v := vs()
		v["VSPHERE_ALLOW_UNVERIFIED_SSL"] = val
		if _, err := For(v); err == nil || !strings.Contains(err.Error(), "VSPHERE_ALLOW_UNVERIFIED_SSL="+val) {
			t.Errorf("%s: got %v", val, err)
		}
	}
}

func TestVSphereNamesTheKeysItLacks(t *testing.T) {
	for _, k := range (&VSphere{}).RequiredEnv() {
		v := vs()
		delete(v, k)
		if _, err := For(v); err == nil || !strings.Contains(err.Error(), k) {
			t.Errorf("%s: got %v", k, err)
		}
	}
}

func TestVSphereRefusesAWrongValueNamingItsKey(t *testing.T) {
	for k, vals := range map[string]map[string]bool{
		"VSPHERE_SERVER": {
			"vc.example.com": true, "vc": true, "VC-1.example.com": true, "192.0.2.10": true,
			"vc.example.com:8443": true, "192.0.2.10:443": true, "[2001:db8::10]": true, "[2001:db8::10]:443": true,
			"vc.example.com:1": true, "vc.example.com:65535": true,
			"vc.example.com:0": false, "vc.example.com:65536": false, "vc.example.com:": false, "vc.example.com:0443": false,
			"https://vc.example.com": false, "vc.example.com/sdk": false, "user@vc.example.com": false,
			"vc.example.com?x=1": false, "2001:db8::10": false, "[192.0.2.10]": false, "[192.0.2.10]:443": false, "[vc]:443": false, "[2001:db8::10]:x": false,
			"192.0.2": false, "-vc.example.com": false, "vc_1.example.com": false, "vc..example.com": false,
			"vc.example.com.": false, " vc.example.com": false, ":443": false,
			strings.Repeat("a", 63) + ".example": true, strings.Repeat("a", 64) + ".example": false,
			strings.Repeat(strings.Repeat("a", 63)+".", 3) + strings.Repeat("a", 61): true,
			strings.Repeat(strings.Repeat("a", 63)+".", 3) + strings.Repeat("a", 62): false,
		},
		"VSPHERE_DATASTORE": {"ds-fast": true, "datastore 1 (ssd)": true, "dépôt": true, "a/b": false, "ds\tx": false, "ds\nx": false, "ds\x7f": false},
		"VSPHERE_GATEWAY":   {"192.0.2.254": true, "2001:db8::1": false, "::ffff:192.0.2.254": false, "192.0.2": false},
		"VSPHERE_DNS":       {"192.0.2.53": true, "192.0.2.53,192.0.2.54": true, " , ": false, "192.0.2.53,2001:db8::53": false},
	} {
		for val, ok := range vals {
			v := vs()
			v[k] = val
			_, err := For(v)
			if (err == nil) != ok || (err != nil && !strings.Contains(err.Error(), k)) {
				t.Errorf("%s=%q: got %v", k, val, err)
			}
		}
	}
}

// A refused server is never shown: written as a URL, it may carry the login.
func TestARefusedVSphereServerIsNeverShown(t *testing.T) {
	v := vs()
	v["VSPHERE_SERVER"] = "https://admin:s3cr3tpass@vc.example.com/sdk"
	_, err := For(v)
	if err == nil || strings.Contains(err.Error(), "s3cr3tpass") || strings.Contains(err.Error(), "admin") || strings.Contains(err.Error(), "vc.example.com/sdk") {
		t.Fatalf("%v", err)
	}
}

func TestVSphereLocationIsADatastoresName(t *testing.T) {
	p, _ := For(vs())
	for loc, ok := range map[string]bool{"ds-slow": true, "datastore 2": true, "": false, "ds/x": false, "ds\x00": false} {
		if err := p.CheckLocation(loc); (err == nil) != ok {
			t.Errorf("%q: %v", loc, err)
		}
	}
}
