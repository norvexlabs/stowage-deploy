package model

import (
	"encoding/json"
	"strings"
	"testing"
)

// A record is of format 3 only while a pin of it names a workflow; both are read, a later one not.
func TestARecordsFormatFollowsItsSigners(t *testing.T) {
	t.Parallel()
	const san = "https://github.com/acme/notes/.github/workflows/release.yml@refs/tags/v{v}"
	key := "sha256:" + strings.Repeat("a", 64)
	d := &Deployment{Slug: "acme", Stack: "pair", Cloud: "local", Location: "here", Units: map[string]*Unit{
		"hub": {Product: "alpha", Instance: &Instance{Pin: &Pin{Product: "alpha", From: "r.example/p/alpha-installer", Version: "1.0.0", Revision: 1, Channel: "stable",
			OpenTofu: "r.example/p/alpha-opentofu@" + key, SignedBy: san, Installers: map[string]string{"box": "r.example/p/alpha-installer@" + key}}}}}}
	for _, c := range []struct {
		signer string
		want   int
	}{{san, 3}, {key, 2}} {
		d.Units["hub"].Instance.Pin.SignedBy = c.signer
		b, err := d.Marshal()
		if err != nil {
			t.Fatal(err)
		}
		var f struct{ Format int }
		if err := json.Unmarshal(b, &f); err != nil || f.Format != c.want {
			t.Errorf("signed by %s: format %d %v, want %d", c.signer, f.Format, err, c.want)
		}
		if _, err := ParseDeployment("deployment.json", b); err != nil {
			t.Errorf("read back: %v", err)
		}
	}
}
