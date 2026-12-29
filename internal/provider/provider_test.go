package provider

import (
	"maps"
	"reflect"
	"slices"
	"strings"
	"testing"

	"github.com/norvexlabs/stowage-deploy/internal/env"
)

func scw() env.Values {
	return env.Values{
		"SCW_ACCESS_KEY": "AK", "SCW_SECRET_KEY": "SK", "SCW_DEFAULT_PROJECT_ID": "p",
		"DISK_BUCKET": "d", "SCW_ZONE": "nl-ams-1",
	}
}

func TestTheDefaultProviderIsScaleway(t *testing.T) {
	p, err := For(scw())
	if err != nil {
		t.Fatal(err)
	}
	if p.Name() != "scaleway" || p.DefaultLocation() != "nl-ams-1" {
		t.Fatalf("%s %s", p.Name(), p.DefaultLocation())
	}
}

func TestAnUnknownProviderIsRefusedNamingTheKnownOnes(t *testing.T) {
	v := scw()
	v["PROVIDER"] = "no-such-cloud"
	_, err := For(v)
	if err == nil || !strings.Contains(err.Error(), "scaleway") {
		t.Fatalf("got %v", err)
	}
}

func TestAProviderNamesTheKeysItLacks(t *testing.T) {
	for _, k := range (&Scaleway{}).RequiredEnv() {
		v := scw()
		delete(v, k)
		if _, err := For(v); err == nil || !strings.Contains(err.Error(), ".env lacks "+k+" (PROVIDER=scaleway)") {
			t.Errorf("%s: %v", k, err)
		}
	}
}

func TestAZoneMustBeOfTheDiskBucketsRegion(t *testing.T) {
	p, _ := For(scw())
	for loc, ok := range map[string]bool{"nl-ams-2": true, "nl-ams-3": true, "fr-par-1": false, "nl-ams": false, "x": false} {
		if err := p.CheckLocation(loc); (err == nil) != ok {
			t.Errorf("%s: %v", loc, err)
		}
	}
}

// Scaleway's own key is its provider's and its disk bucket's: the store's, another one, is never
// given with it.
func TestScalewayGivesItsOwnKeyAlone(t *testing.T) {
	p, err := For(scw())
	if err != nil {
		t.Fatal(err)
	}
	if got := p.TFEnv(); !reflect.DeepEqual(got, []string{"SCW_ACCESS_KEY=AK", "SCW_SECRET_KEY=SK"}) {
		t.Errorf("TFEnv %q", got)
	}
	if got := p.TFVars(); !reflect.DeepEqual(got, map[string]any{"project": "p", "bucket": "d"}) {
		t.Errorf("TFVars %v", got)
	}
	if d := p.(*Scaleway).disks.Describe(); d != "s3://d (s3.nl-ams.scw.cloud)" {
		t.Error(d)
	}
}

// No cloud asks for the state store's keys, reads them, or gives OpenTofu's backend anything: with
// them in the .env, wrong ones included, what it gives is what it gives without.
func TestNoCloudKnowsTheStateStore(t *testing.T) {
	for _, v := range []env.Values{scw(), tn(), vs()} {
		without, err := For(v)
		if err != nil {
			t.Fatal(err)
		}
		with := maps.Clone(v)
		maps.Copy(with, env.Values{"STATE_S3_ENDPOINT": "not a URL", "STATE_BUCKET": "states", "STATE_ACCESS_KEY": "STORE-AK", "STATE_SECRET_KEY": "STORE-SK", "STATE_LOCK": "maybe"})
		p, err := For(with)
		if err != nil {
			t.Errorf("%s: %v", without.Name(), err)
			continue
		}
		for _, k := range p.RequiredEnv() {
			if strings.HasPrefix(k, "STATE_") {
				t.Errorf("%s requires %s", p.Name(), k)
			}
		}
		if !reflect.DeepEqual(p.TFVars(), without.TFVars()) || !reflect.DeepEqual(p.TFEnv(), without.TFEnv()) || !reflect.DeepEqual(p.TFSettings("/e"), without.TFSettings("/e")) {
			t.Errorf("%s: %v %q %q", p.Name(), p.TFVars(), p.TFEnv(), p.TFSettings("/e"))
		}
		for _, kv := range append(p.TFEnv(), p.TFSettings("/e")...) {
			if strings.HasPrefix(kv, "AWS_") {
				t.Errorf("%s gives the backend's %s", p.Name(), kv)
			}
		}
	}
}

func TestADiskIsTheUnitsOwnNeverOneWhoseNameStartsTheSame(t *testing.T) {
	for key, ok := range map[string]bool{
		"stowage/acme-4ef11202495e-9fce40a0.qcow2":    true,
		"stowage/acme-eu-4ef11202495e-9fce40a0.qcow2": false,
		"stowage/acme-4ef11202495e-9fce40a0.qcow2.x":  false,
		"stowage/acmex-4ef11202495e-9fce40a0.qcow2":   false,
		"other/acme-4ef11202495e-9fce40a0.qcow2":      false,
	} {
		if DiskKey("acme", key) != ok {
			t.Errorf("%s", key)
		}
	}
}

// No unit's OpenTofu is given a cloud's variable of the operator's shell, whatever its own cloud:
// every registered cloud's prefix is dropped, each covering all its provider is given. Scaleway's
// configuration file is read as the empty one given.
func TestEveryCloudsShellVariablesAreDropped(t *testing.T) {
	if got := DropEnv(); !reflect.DeepEqual(got, []string{"SCALEWAY_*", "SCW_*", "TRUENAS_*", "VSPHERE_*"}) {
		t.Errorf("%q", got)
	}
	for _, v := range []env.Values{scw(), tn(), vs()} {
		p, err := For(v)
		if err != nil {
			t.Fatal(err)
		}
		for _, kv := range append(p.TFEnv(), p.TFSettings("/e")...) {
			if !slices.ContainsFunc(p.DropEnv(), func(d string) bool { return strings.HasPrefix(kv, strings.TrimSuffix(d, "*")) }) {
				t.Errorf("%s gives %s, which the shell may give too", p.Name(), kv)
			}
		}
	}
	if p, _ := For(scw()); !reflect.DeepEqual(p.TFSettings("/e"), []string{"SCW_CONFIG_PATH=/e"}) {
		t.Errorf("%q", p.TFSettings("/e"))
	}
}

// Each cloud says whether its boxes are on the operator's own network; a name that is no cloud is not.
func TestOnPremise(t *testing.T) {
	for name, want := range map[string]bool{"scaleway": false, "truenas": true, "vsphere": true, "mars": false} {
		if got := OnPremise(name); got != want {
			t.Errorf("%s: %v", name, got)
		}
	}
}
