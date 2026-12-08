package unit

import (
	"bytes"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/norvexlabs/stowage-deploy/internal/env"
	"github.com/norvexlabs/stowage-deploy/internal/model"
	"github.com/norvexlabs/stowage-deploy/internal/provider"
	"github.com/norvexlabs/stowage-deploy/internal/store"
	"github.com/norvexlabs/stowage-deploy/internal/tofu"
)

// A cloud's TFEnv reaches OpenTofu's environment and is redacted from its logs (vCenter's address
// and login included); its TFSettings reach the environment and are not redacted, so a switch's
// "false" never blanks every "false" of a log. Neither is ever an argument.
func TestACloudsKeysAreRedactedAndItsSettingsAreNot(t *testing.T) {
	t.Parallel()
	p, err := provider.For(env.Values{
		"PROVIDER": "vsphere", "STATE_STORE": "local",
		"VSPHERE_SERVER": "vc.example.com", "VSPHERE_USER": "deploy@vsphere.local", "VSPHERE_PASSWORD": "pa55-word",
		"VSPHERE_DATACENTER": "dc1", "VSPHERE_ESXI_HOST": "esx1", "VSPHERE_DATASTORE": "ds1",
		"VSPHERE_NETWORK": "VM Network", "VSPHERE_GATEWAY": "192.0.2.254", "VSPHERE_DNS": "192.0.2.53",
	})
	if err != nil {
		t.Fatal(err)
	}
	root := filepath.Join(t.TempDir(), "root")
	if err := os.CopyFS(root, os.DirFS(filepath.Join("..", "..", "testdata", alphaRoot))); err != nil {
		t.Fatal(err)
	}
	main := filepath.Join(root, "main.tf")
	b, _ := os.ReadFile(main)
	s3 := strings.Replace(string(b), `backend "local" {}`, `backend "s3" {}`, 1)
	if s3 == string(b) {
		t.Fatal("no backend replaced")
	}
	if err := os.WriteFile(main, []byte(s3), 0o644); err != nil {
		t.Fatal(err)
	}
	u, err := Prepare(Config{Slug: "acme", Ref: model.Ref{Unit: "hub"}, Root: root, Cache: filepath.Join(t.TempDir(), "cache"),
		Provider: p, Layout: store.Layout{Prefix: "sd"}, Passphrase: passphrase, LocalState: t.TempDir()})
	if err != nil {
		t.Fatal(err)
	}
	r := u.runner(nil, nil)
	for _, kv := range []string{"VSPHERE_SERVER=vc.example.com", "VSPHERE_USER=deploy@vsphere.local", "VSPHERE_PASSWORD=pa55-word", "VSPHERE_ALLOW_UNVERIFIED_SSL=false"} {
		if !slices.Contains(r.Env, kv) {
			t.Errorf("%s not in OpenTofu's environment", kv)
		}
	}
	var log bytes.Buffer
	w := tofu.NewRedactor(&log, r.Secrets)
	w.Write([]byte("Connecting to vc.example.com as deploy@vsphere.local with pa55-word; allow_unverified_ssl = false\n"))
	w.Close()
	got := log.String()
	for _, s := range []string{"vc.example.com", "pa55-word"} {
		if strings.Contains(got, s) {
			t.Errorf("%q in the log: %s", s, got)
		}
	}
	// The user and the switch are no secrets: a user named root would blank every "root".
	if !strings.Contains(got, "as deploy@vsphere.local") || !strings.Contains(got, "allow_unverified_ssl = false") {
		t.Errorf("a setting redacted: %s", got)
	}
	for _, a := range u.initArgs {
		if strings.Contains(a, "pa55-word") || strings.Contains(a, "vc.example.com") {
			t.Errorf("a secret in the argument %q", a)
		}
	}
}
