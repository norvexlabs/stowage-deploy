package provider

import (
	"strings"
	"testing"

	"github.com/norvexlabs/stowage-deploy/internal/env"
)

func scw() env.Values {
	return env.Values{
		"SCW_ACCESS_KEY": "AK", "SCW_SECRET_KEY": "SK", "SCW_DEFAULT_PROJECT_ID": "p",
		"DISK_BUCKET": "d", "STATE_BUCKET": "s", "SCW_ZONE": "nl-ams-1",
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
	v := scw()
	delete(v, "STATE_BUCKET")
	_, err := For(v)
	if err == nil || !strings.Contains(err.Error(), "STATE_BUCKET") {
		t.Fatalf("got %v", err)
	}
}

func TestAZoneMustBeOfTheBucketsRegion(t *testing.T) {
	p, _ := For(scw())
	for loc, ok := range map[string]bool{"nl-ams-2": true, "nl-ams-3": true, "fr-par-1": false, "nl-ams": false, "x": false} {
		if err := p.CheckLocation(loc); (err == nil) != ok {
			t.Errorf("%s: %v", loc, err)
		}
	}
}

func TestTheBackendIsTheRegionsStoreWithItsLock(t *testing.T) {
	p, _ := For(scw())
	kind, cfg := p.Backend("stowage-deploy/acme/gateway.tfstate")
	for _, want := range []string{`bucket                      = "s"`, `key                         = "stowage-deploy/acme/gateway.tfstate"`, `s3 = "https://s3.nl-ams.scw.cloud"`, "use_lockfile                = true"} {
		if !strings.Contains(cfg, want) {
			t.Errorf("missing %q in\n%s", want, cfg)
		}
	}
	if kind != "s3" {
		t.Fatal(kind)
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
