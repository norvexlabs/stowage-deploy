// Package mirror installs the providers a root needs that are in no registry (norvexlabs/stowage)
// into a filesystem mirror stowage-deploy owns, each checked as the provider's README says: the
// release key one key, of the fingerprint written here (never taken from the download); the
// release's SHA256SUMS verified by gpgv against that key alone; the zip's sum the one the signed
// list names. OpenTofu then runs with a CLI configuration (TF_CLI_CONFIG_FILE) that takes those
// providers from the mirror alone, and every other from its registry.
package mirror

import (
	"archive/zip"
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"runtime"
	"sort"
	"strings"
	"time"

	"github.com/hashicorp/hcl/v2"
	"github.com/hashicorp/hcl/v2/hclparse"
	"github.com/zclconf/go-cty/cty"

	"github.com/norvexlabs/stowage-deploy/internal/env"
)

// Fingerprint is the Norvex Labs release key's: the only key a mirrored provider's release is
// taken signed by.
var Fingerprint = "686D3351040F9F4463D9D3AC0C705E9BAA4F4981"

// Sources is the providers in no registry, by source, each with the GitHub repository it is
// released from.
var Sources = map[string]string{"norvexlabs/stowage": "norvexlabs/terraform-provider-stowage"}

// KeyPath is the release key's path in the provider's repository, at the release's tag.
const KeyPath = "keys/norvexlabs-gpg-public.asc"

// Host is the registry host a mirrored provider is installed under.
const Host = "registry.opentofu.org"

// Fetcher fetches a release's files and its key.
type Fetcher interface {
	// Asset is one file of the release tag of repo.
	Asset(ctx context.Context, repo, tag, name string) ([]byte, error)
	// File is a file of repo at tag.
	File(ctx context.Context, repo, tag, path string) ([]byte, error)
}

// GitHub fetches from github.com.
type GitHub struct{ Client *http.Client }

func (g GitHub) get(ctx context.Context, u string) ([]byte, error) {
	c := g.Client
	if c == nil {
		c = &http.Client{Timeout: 5 * time.Minute}
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, u, nil)
	if err != nil {
		return nil, err
	}
	r, err := c.Do(req)
	if err != nil {
		return nil, err
	}
	defer r.Body.Close()
	if r.StatusCode != http.StatusOK {
		return nil, fmt.Errorf("%s: %s", u, r.Status)
	}
	return io.ReadAll(io.LimitReader(r.Body, 512<<20))
}

func (g GitHub) Asset(ctx context.Context, repo, tag, name string) ([]byte, error) {
	return g.get(ctx, "https://github.com/"+repo+"/releases/download/"+tag+"/"+name)
}

func (g GitHub) File(ctx context.Context, repo, tag, path string) ([]byte, error) {
	return g.get(ctx, "https://raw.githubusercontent.com/"+repo+"/"+tag+"/"+path)
}

// Mirror is the tool's filesystem mirror.
type Mirror struct {
	Dir      string
	Fetch    Fetcher
	OS, Arch string
}

// New is the mirror in dir, for this machine.
func New(dir string) *Mirror {
	return &Mirror{Dir: dir, Fetch: GitHub{}, OS: runtime.GOOS, Arch: runtime.GOARCH}
}

var versionRe = regexp.MustCompile(`^=?\s*([0-9]+\.[0-9]+\.[0-9]+)$`)

// Required is the mirrored providers a root's required_providers names, by source, each at its
// exact version (a mirrored provider is pinned exactly: a range has no one release to check).
func Required(root string) (map[string]string, error) {
	files, err := filepath.Glob(filepath.Join(root, "*.tf"))
	if err != nil {
		return nil, err
	}
	more, _ := filepath.Glob(filepath.Join(root, "*.tofu"))
	files = append(files, more...)
	sort.Strings(files)
	p := hclparse.NewParser()
	out := map[string]string{}
	for _, f := range files {
		file, diags := p.ParseHCLFile(f)
		if diags.HasErrors() {
			return nil, fmt.Errorf("%s: %s", f, diags.Error())
		}
		c, _, _ := file.Body.PartialContent(&hcl.BodySchema{Blocks: []hcl.BlockHeaderSchema{{Type: "terraform"}}})
		for _, tb := range c.Blocks {
			tc, _, _ := tb.Body.PartialContent(&hcl.BodySchema{Blocks: []hcl.BlockHeaderSchema{{Type: "required_providers"}}})
			for _, rp := range tc.Blocks {
				attrs, d := rp.Body.JustAttributes()
				if d.HasErrors() {
					return nil, fmt.Errorf("%s: required_providers: %s", f, d.Error())
				}
				for _, a := range attrs {
					v, d := a.Expr.Value(nil)
					if d.HasErrors() || !v.Type().IsObjectType() || !v.Type().HasAttribute("source") {
						continue
					}
					src := v.GetAttr("source")
					if src.Type() != cty.String || src.IsNull() {
						continue
					}
					source := strings.TrimPrefix(strings.ToLower(src.AsString()), Host+"/")
					if _, ok := Sources[source]; !ok {
						continue
					}
					var ver string
					if v.Type().HasAttribute("version") && v.GetAttr("version").Type() == cty.String && !v.GetAttr("version").IsNull() {
						ver = strings.TrimSpace(v.GetAttr("version").AsString())
					}
					m := versionRe.FindStringSubmatch(ver)
					if m == nil {
						return nil, fmt.Errorf("%s: %s %q: a mirrored provider is pinned to one version (x.y.z)", f, source, ver)
					}
					out[source] = m[1]
				}
			}
		}
	}
	return out, nil
}

// dir is where a provider's version is installed for this machine.
func (m *Mirror) dir(source, version string) string {
	ns, typ, _ := strings.Cut(source, "/")
	return filepath.Join(m.Dir, Host, ns, typ, version, m.OS+"_"+m.Arch)
}

// Ensure installs every mirrored provider root needs that the mirror lacks.
func (m *Mirror) Ensure(ctx context.Context, root string) error {
	req, err := Required(root)
	if err != nil {
		return err
	}
	var sources []string
	for s := range req {
		sources = append(sources, s)
	}
	sort.Strings(sources)
	for _, s := range sources {
		if err := m.Install(ctx, s, req[s]); err != nil {
			return err
		}
	}
	return nil
}

// Install puts source at version in the mirror, checked first; one there already is kept.
func (m *Mirror) Install(ctx context.Context, source, version string) error {
	repo, ok := Sources[source]
	if !ok {
		return fmt.Errorf("%s is not a provider stowage-deploy mirrors", source)
	}
	dest := m.dir(source, version)
	if verified(dest) {
		return nil
	}
	// Not verified (none, a write cut off, a file changed since): installed again.
	if err := os.RemoveAll(dest); err != nil {
		return err
	}
	_, typ, _ := strings.Cut(source, "/")
	base := "terraform-provider-" + typ + "_" + version
	tag := "v" + version
	zipName := base + "_" + m.OS + "_" + m.Arch + ".zip"
	get := func(name string) ([]byte, error) { return m.Fetch.Asset(ctx, repo, tag, name) }
	key, err := m.Fetch.File(ctx, repo, tag, KeyPath)
	if err != nil {
		return fmt.Errorf("%s %s: its release key: %w", source, version, err)
	}
	sums, err := get(base + "_SHA256SUMS")
	if err != nil {
		return fmt.Errorf("%s %s: %w", source, version, err)
	}
	sig, err := get(base + "_SHA256SUMS.sig")
	if err != nil {
		return fmt.Errorf("%s %s: %w", source, version, err)
	}
	if err := Verify(key, sums, sig); err != nil {
		return fmt.Errorf("%s %s: %w", source, version, err)
	}
	z, err := get(zipName)
	if err != nil {
		return fmt.Errorf("%s %s: %w", source, version, err)
	}
	if err := checkSum(sums, zipName, z); err != nil {
		return fmt.Errorf("%s %s: %w", source, version, err)
	}
	if err := os.MkdirAll(filepath.Dir(dest), 0o755); err != nil {
		return err
	}
	tmp, err := os.MkdirTemp(filepath.Dir(dest), "."+filepath.Base(dest)+".*")
	if err != nil {
		return err
	}
	defer os.RemoveAll(tmp)
	if err := unzip(z, tmp); err != nil {
		return fmt.Errorf("%s %s: %w", source, version, err)
	}
	if err := os.Chmod(tmp, 0o755); err != nil {
		return err
	}
	files, err := dirSums(tmp)
	if err != nil {
		return err
	}
	if err := os.Rename(tmp, dest); err != nil {
		return err
	}
	b, _ := json.Marshal(files)
	rec, err := os.CreateTemp(filepath.Dir(dest), ".verified-*")
	if err != nil {
		return err
	}
	defer os.Remove(rec.Name())
	if _, err := rec.Write(b); err != nil {
		rec.Close()
		return err
	}
	if err := rec.Close(); err != nil {
		return err
	}
	return os.Rename(rec.Name(), dest+".verified")
}

// dirSums is every file's sha256 in dir, by name.
func dirSums(dir string) (map[string]string, error) {
	entries, err := os.ReadDir(dir)
	if err != nil {
		return nil, err
	}
	out := map[string]string{}
	for _, e := range entries {
		b, err := os.ReadFile(filepath.Join(dir, e.Name()))
		if err != nil {
			return nil, err
		}
		sum := sha256.Sum256(b)
		out[e.Name()] = hex.EncodeToString(sum[:])
	}
	return out, nil
}

// verified is whether dest holds exactly the files its record (<dest>.verified, written once the
// release was checked and its files in place) says, each with its recorded sum.
func verified(dest string) bool {
	b, err := os.ReadFile(dest + ".verified")
	if err != nil {
		return false
	}
	var want map[string]string
	if json.Unmarshal(b, &want) != nil || len(want) == 0 {
		return false
	}
	got, err := dirSums(dest)
	if err != nil || len(got) != len(want) {
		return false
	}
	for k, v := range want {
		if got[k] != v {
			return false
		}
	}
	return true
}

// Verify checks sums signed by sig with key: key is one key, of Fingerprint; gpgv checks the
// signature against that key alone (a keyring of it, in a directory of its own), never the
// operator's keyring.
func Verify(key, sums, sig []byte) error {
	home, err := os.MkdirTemp("", "stowage-deploy-gpg-*")
	if err != nil {
		return err
	}
	defer os.RemoveAll(home)
	if err := os.Chmod(home, 0o700); err != nil {
		return err
	}
	write := func(name string, b []byte) (string, error) {
		p := filepath.Join(home, name)
		return p, os.WriteFile(p, b, 0o600)
	}
	keyFile, err := write("key.asc", key)
	if err != nil {
		return err
	}
	gpg := func(stdin []byte, args ...string) ([]byte, error) {
		c := exec.Command("gpg", append([]string{"--batch", "--no-tty", "--homedir", home}, args...)...)
		c.Env = env.Child()
		var out, errb bytes.Buffer
		c.Stdout, c.Stderr = &out, &errb
		if stdin != nil {
			c.Stdin = bytes.NewReader(stdin)
		}
		if err := c.Run(); err != nil {
			return nil, fmt.Errorf("gpg %s: %w: %s", args[0], err, strings.TrimSpace(errb.String()))
		}
		return out.Bytes(), nil
	}
	shown, err := gpg(nil, "--with-colons", "--show-keys", keyFile)
	if err != nil {
		return err
	}
	var pubs, fprs []string
	primary := false
	for _, l := range strings.Split(string(shown), "\n") {
		f := strings.Split(l, ":")
		switch {
		case f[0] == "pub":
			pubs = append(pubs, l)
			primary = true
		case f[0] == "fpr" && primary && len(f) > 9:
			fprs = append(fprs, f[9])
			primary = false
		case f[0] == "sub":
			primary = false
		}
	}
	if len(pubs) != 1 || len(fprs) != 1 {
		return fmt.Errorf("the release key file holds %d keys: one, and only, is taken", len(pubs))
	}
	if !strings.EqualFold(fprs[0], Fingerprint) {
		return fmt.Errorf("the release key is %s, not %s: refused", fprs[0], Fingerprint)
	}
	ring, err := gpg(key, "--dearmor")
	if err != nil {
		return err
	}
	ringFile, err := write("key.gpg", ring)
	if err != nil {
		return err
	}
	sumsFile, err := write("SHA256SUMS", sums)
	if err != nil {
		return err
	}
	sigFile, err := write("SHA256SUMS.sig", sig)
	if err != nil {
		return err
	}
	c := exec.Command("gpgv", "--homedir", home, "--keyring", ringFile, sigFile, sumsFile)
	c.Env = env.Child()
	if out, err := c.CombinedOutput(); err != nil {
		return fmt.Errorf("its SHA256SUMS is not signed by the release key: %w: %s", err, strings.TrimSpace(string(out)))
	}
	return nil
}

// checkSum refuses a file the signed list does not name with its sum.
func checkSum(sums []byte, name string, data []byte) error {
	sum := sha256.Sum256(data)
	got := hex.EncodeToString(sum[:])
	for _, l := range strings.Split(string(sums), "\n") {
		f := strings.Fields(l)
		if len(f) == 2 && strings.TrimPrefix(f[1], "*") == name {
			if f[0] != got {
				return fmt.Errorf("%s: its sum is not the one the signed list names", name)
			}
			return nil
		}
	}
	return fmt.Errorf("%s: the signed list does not name it", name)
}

// unzip writes the zip's regular files, flat, into dest (executable).
func unzip(z []byte, dest string) error {
	r, err := zip.NewReader(bytes.NewReader(z), int64(len(z)))
	if err != nil {
		return err
	}
	if err := os.MkdirAll(dest, 0o755); err != nil {
		return err
	}
	n := 0
	for _, f := range r.File {
		if f.FileInfo().IsDir() {
			continue
		}
		name := filepath.Base(f.Name)
		if name != f.Name || name == "." || name == ".." || !f.Mode().IsRegular() {
			return fmt.Errorf("the zip holds %q: a file at its top alone is taken", f.Name)
		}
		rc, err := f.Open()
		if err != nil {
			return err
		}
		b, err := io.ReadAll(io.LimitReader(rc, 512<<20))
		rc.Close()
		if err != nil {
			return err
		}
		if err := os.WriteFile(filepath.Join(dest, name), b, 0o755); err != nil {
			return err
		}
		n++
	}
	if n == 0 {
		return fmt.Errorf("the zip holds no file")
	}
	return nil
}

// CLIConfig is the TF_CLI_CONFIG_FILE content: the mirrored providers from the mirror alone,
// every other from its registry.
func CLIConfig(dir string) string {
	var inc []string
	for s := range Sources {
		inc = append(inc, fmt.Sprintf("%q", Host+"/"+s))
	}
	sort.Strings(inc)
	list := strings.Join(inc, ", ")
	return fmt.Sprintf(`provider_installation {
  filesystem_mirror {
    path    = %q
    include = [%s]
  }
  direct {
    exclude = [%s]
  }
}
`, dir, list, list)
}
