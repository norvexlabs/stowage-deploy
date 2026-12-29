package main

import (
	"context"
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/x509"
	"encoding/pem"
	"maps"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/norvexlabs/stowage-deploy/internal/env"
	"github.com/norvexlabs/stowage-deploy/internal/provider"
	"github.com/norvexlabs/stowage-deploy/internal/testutil"
	"github.com/norvexlabs/stowage-deploy/internal/ui"
)

// standIn is a cloud of this package's tests: one key, <NAME>_KEY, and nothing behind it.
type standIn string

func (s standIn) Name() string                                    { return string(s) }
func (s standIn) RequiredEnv() []string                           { return []string{strings.ToUpper(string(s)) + "_KEY"} }
func (s standIn) Configure(env.Values) error                      { return nil }
func (s standIn) OnPremise() bool                                 { return false }
func (s standIn) DefaultLocation() string                         { return "here" }
func (s standIn) CheckLocation(string) error                      { return nil }
func (s standIn) TFVars() map[string]any                          { return nil }
func (s standIn) TFEnv() []string                                 { return nil }
func (s standIn) TFSettings(string) []string                      { return nil }
func (s standIn) DropEnv() []string                               { return nil }
func (s standIn) Cleanup(context.Context, string) (string, error) { return "", nil }

func init() {
	for _, c := range []standIn{"near", "apart"} {
		provider.Register(string(c), func() provider.Provider { return c })
	}
}

// create through the command line, its own doctor first, PROVIDER's cloud near: a cloud the create
// makes nothing on stops nothing, whatever it lacks; one it uses is refused for its keys, then for an
// address its boxes do not admit. A create nothing refuses goes as far as OpenTofu, which here only fails.
func TestACreatesDoctorChecksTheCloudsItUses(t *testing.T) {
	dir := t.TempDir()
	t.Setenv("HOME", t.TempDir())
	t.Setenv("STOWAGE_DEPLOY_HOME", dir)
	bin := filepath.Join(dir, "bin")
	if err := os.Mkdir(bin, 0o755); err != nil {
		t.Fatal(err)
	}
	for name, script := range map[string]string{
		"tofu":    "[ \"$1\" = version ] && echo 'OpenTofu v1.13.0' && exit 0\necho 'the stand-in runs nothing' >&2\nexit 1\n",
		"stowage": "printf '%s' '{\"format\":1,\"stowage_version\":\"0.62.0\",\"capabilities\":[\"release-discovery\"]}'\n",
	} {
		if err := testutil.WriteExecutable(filepath.Join(bin, name), []byte("#!/bin/sh\n"+script)); err != nil {
			t.Fatal(err)
		}
	}
	t.Setenv("PATH", bin+string(os.PathListSeparator)+os.Getenv("PATH"))
	k, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	der, err := x509.MarshalPKIXPublicKey(&k.PublicKey)
	if err != nil {
		t.Fatal(err)
	}
	write(t, filepath.Join(dir, "release.pub"), string(pem.EncodeToMemory(&pem.Block{Type: "PUBLIC KEY", Bytes: der})))
	pkg := filepath.Join(dir, "pkg")
	write(t, filepath.Join(pkg, "stowage-deploy.yaml"), "format: 1\nproduct: alpha\nlocation_var: zone\nroots: { near: root, apart: root }\ninstallers: { hub: alpha-hub-installer }\n")
	root, err := os.ReadFile("../../testdata/products/alpha/local/main.tf")
	if err != nil {
		t.Fatal(err)
	}
	write(t, filepath.Join(pkg, "root", "main.tf"), string(root))
	write(t, filepath.Join(dir, "pins", "alpha.env"), "PRODUCT=alpha\nFROM=registry.example/p/alpha-installer\nVERSION=1.0.0\nREVISION=1\nCHANNEL=stable\nOPENTOFU=registry.example/p/alpha-opentofu@sha256:"+strings.Repeat("0", 64)+
		"\nSIGNED_BY=sha256:"+strings.Repeat("0", 64)+"\nINSTALLER_hub=registry.example/p/alpha-hub-installer@sha256:"+strings.Repeat("0", 64)+"\n")
	write(t, filepath.Join(dir, "stacks", "away.yaml"), "format: 1\nstack: away\nunits:\n  hub: { product: alpha, cloud: apart }\n")
	write(t, filepath.Join(dir, "stacks", "both.yaml"), "format: 1\nstack: both\nunits:\n  hub: { product: alpha }\n  app: { product: alpha, cloud: apart }\n")
	prompting := ui.Prompting
	ui.Prompting = false
	t.Cleanup(func() { ui.Prompting = prompting; yes = false })

	const past = "OpenTofu's init failed"
	for _, c := range []struct {
		what, stack string
		change      map[string]string
		want, not   []string
	}{
		{"every key there", "both", nil, []string{past}, []string{"lacks", "does not admit"}},
		{"PROVIDER's key missing, not used", "away", map[string]string{"NEAR_KEY": ""}, []string{past}, []string{"lacks", "NEAR"}},
		{"PROVIDER's sources not admitting this machine, not used", "away", map[string]string{"SSH_SOURCES": "203.0.113.0/24"}, []string{past}, []string{"does not admit"}},
		{"the other's key missing", "away", map[string]string{"APART_KEY": ""}, []string{"acme/hub: .env lacks APART_KEY (cloud apart)"}, []string{past}},
		{"both keys missing", "both", map[string]string{"NEAR_KEY": "", "APART_KEY": ""}, []string{"acme/hub: .env lacks NEAR_KEY (PROVIDER=near)", "acme/app: .env lacks APART_KEY (cloud apart)"}, []string{past}},
		{"the other's sources not admitting this machine", "both", map[string]string{"SSH_SOURCES_APART": "203.0.113.0/24"}, []string{"which SSH_SOURCES_APART (203.0.113.0/24) does not admit"}, []string{past}},
		{"PROVIDER's sources not admitting this machine", "both", map[string]string{"SSH_SOURCES": "203.0.113.0/24"}, []string{"which SSH_SOURCES (203.0.113.0/24) does not admit"}, []string{past}},
	} {
		v := map[string]string{"PROVIDER": "near", "STATE_STORE": "local", "STATE_DIR": t.TempDir(), "STATE_PASSPHRASE": "correct-horse-battery-staple-0123", "RELEASE_PUBLIC_KEY_FILES": "release.pub",
			"NEAR_KEY": "n", "APART_KEY": "a", "SSH_SOURCES": "192.0.2.0/24", "PUBLIC_ADDRESS": "192.0.2.7", "SSH_SOURCES_APART": "198.51.100.0/24", "PUBLIC_ADDRESS_APART": "198.51.100.7"}
		maps.Copy(v, c.change)
		var dotenv string
		for _, k := range slices.Sorted(maps.Keys(v)) {
			dotenv += k + "=" + v[k] + "\n"
		}
		write(t, filepath.Join(dir, ".env"), dotenv)
		_, err := stdoutOf(t, "create", "acme", "--stack", c.stack, "--product", "alpha", "--root-dir", pkg, "--yes")
		if err == nil {
			t.Errorf("%s: made", c.what)
			continue
		}
		for _, w := range c.want {
			if !strings.Contains(err.Error(), w) {
				t.Errorf("%s: %v, want %q", c.what, err, w)
			}
		}
		for _, n := range c.not {
			if strings.Contains(err.Error(), n) {
				t.Errorf("%s: %v, with %q", c.what, err, n)
			}
		}
	}
}

// init's --cloud is one comma-separated list, given once, an empty one refused.
func TestInitsCloudsAreOneList(t *testing.T) {
	t.Setenv("HOME", t.TempDir())
	t.Setenv("STOWAGE_DEPLOY_HOME", t.TempDir())
	for args, want := range map[string]string{
		"--cloud vsphere --cloud scaleway": "--cloud: once",
		"--cloud=":                         `--cloud "": one of scaleway, truenas, vsphere`,
		"--cloud vsphere,":                 `--cloud "": one of`,
		"--cloud vsphere,mars":             `--cloud "mars": one of`,
		"--cloud vsphere,vsphere":          "--cloud: vsphere twice",
		"--cloud vsphere,scaleway":         "--key is required", // the clouds taken: the next refusal
	} {
		if _, err := stdoutOf(t, append([]string{"init", "alpha", "--from", "registry.example/p/alpha-installer"}, strings.Fields(args)...)...); err == nil || !strings.Contains(err.Error(), want) {
			t.Errorf("%s: %v, want %q", args, err, want)
		}
	}
}
