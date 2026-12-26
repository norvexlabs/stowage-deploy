package model

import (
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"sort"
	"strconv"
	"strings"

	"github.com/norvexlabs/stowage-deploy/internal/env"
	"github.com/norvexlabs/stowage-deploy/internal/identity"
)

// Pin is a product's pins/<product>.env: the release its units are made at and upgraded to. Its
// OpenTofu package (the roots) and its installers come from one signed release and always go
// together. `pin` writes it; nothing else does.
type Pin struct {
	Product string `json:"-"`
	// From is the installer repository whose release ships the product's OpenTofu package
	// (<prefix>/<name>-installer): what `stowage fetch` takes.
	From     string `json:"from"`
	Version  string `json:"version"`
	Revision int    `json:"revision"`
	Channel  string `json:"channel"`
	// OpenTofu is the package by digest (<prefix>/<name>-opentofu@sha256:…), as the release's
	// signed manifest names it.
	OpenTofu string `json:"opentofu"`
	// SignedBy is what signed the release: sha256: of the DER public key, or a release workflow's name.
	SignedBy   string            `json:"signed_by"`
	Installers map[string]string `json:"installers"` // box → <registry>/<name>@sha256:…
}

var (
	installerRe = regexp.MustCompile(`^[^@\s]+@sha256:[0-9a-f]{64}$`)
	fromRe      = regexp.MustCompile(`^[a-z0-9][a-z0-9.:-]*(/[a-z0-9]+([._-][a-z0-9]+)*)+-installer$`)
	opentofuRe  = regexp.MustCompile(`^[a-z0-9][a-z0-9.:-]*(/[a-z0-9]+([._-][a-z0-9]+)*)+-opentofu@sha256:[0-9a-f]{64}$`)
	channelRe   = regexp.MustCompile(`^[a-z0-9][a-z0-9._-]*$`)
)

// ValidFrom refuses what is not an installer repository (<host>/<path>/<name>-installer).
func ValidFrom(from string) error {
	if !fromRe.MatchString(from) {
		return fmt.Errorf("%q is not an installer repository (<host>/<path>/<name>-installer)", from)
	}
	return nil
}

// Digest is the package's digest's hex (the cache's name for it).
func (p *Pin) Digest() string {
	_, d, _ := strings.Cut(p.OpenTofu, "@sha256:")
	return d
}

// PinPath is a product's pin in the operator's directory.
func PinPath(home, product string) string {
	return filepath.Join(home, "pins", product+".env")
}

// pinKeys is a pin's keys but INSTALLER_<box>, in the order they are written.
const pinKeys = "PRODUCT, FROM, VERSION, REVISION, CHANNEL, OPENTOFU, SIGNED_BY, INSTALLER_<box>"

// ReadPin reads and checks product's pin in the operator's directory home.
func ReadPin(home, product string) (*Pin, error) {
	path := PinPath(home, product)
	v, err := env.Read(path)
	if errors.Is(err, os.ErrNotExist) {
		return nil, fmt.Errorf("no release of %s pinned (%s): stowage-deploy pin %s <version> --from <prefix>/<name>-installer", product, path, product)
	}
	if err != nil {
		return nil, err
	}
	p := &Pin{Installers: map[string]string{}}
	for k, val := range v {
		switch {
		case k == "PRODUCT":
			p.Product = val
		case k == "FROM":
			p.From = val
		case k == "VERSION":
			p.Version = val
		case k == "REVISION":
			n, err := strconv.Atoi(val)
			if err != nil || strconv.Itoa(n) != val {
				return nil, fmt.Errorf("%s: REVISION %q is not a number", path, val)
			}
			p.Revision = n
		case k == "CHANNEL":
			p.Channel = val
		case k == "OPENTOFU":
			p.OpenTofu = val
		case k == "SIGNED_BY":
			p.SignedBy = val
		case strings.HasPrefix(k, "INSTALLER_"):
			p.Installers[strings.TrimPrefix(k, "INSTALLER_")] = val
		case k == "REPO" || k == "REF":
			return nil, fmt.Errorf("%s: %s: a pin written when releases came from git; pin it again: stowage-deploy pin %s <version> --from <prefix>/<name>-installer", path, k, product)
		default:
			return nil, fmt.Errorf("%s: unknown key %s (%s)", path, k, pinKeys)
		}
	}
	if p.Product != product {
		return nil, fmt.Errorf("%s: PRODUCT=%s, not %s", path, p.Product, product)
	}
	if err := p.Validate(); err != nil {
		return nil, fmt.Errorf("%s: %w", path, err)
	}
	return p, nil
}

// Validate checks a pin's fields.
func (p *Pin) Validate() error {
	var errs []string
	if err := ValidFrom(p.From); err != nil {
		errs = append(errs, "FROM "+err.Error())
	}
	if err := ValidVersion(p.Version); err != nil {
		errs = append(errs, "VERSION "+err.Error())
	}
	if p.Revision < 1 {
		errs = append(errs, fmt.Sprintf("REVISION %d: 1 or more", p.Revision))
	}
	if !channelRe.MatchString(p.Channel) {
		errs = append(errs, fmt.Sprintf("CHANNEL %q is not a channel name", p.Channel))
	}
	if !opentofuRe.MatchString(p.OpenTofu) {
		errs = append(errs, fmt.Sprintf("OPENTOFU %q is not an OpenTofu package by digest (<prefix>/<name>-opentofu@sha256:…)", p.OpenTofu))
	}
	if !identity.IsSigner(p.SignedBy) {
		errs = append(errs, fmt.Sprintf("SIGNED_BY %q is neither a key's sha256: nor a release workflow's name", p.SignedBy))
	}
	if len(p.Installers) == 0 {
		errs = append(errs, "no INSTALLER_<box>")
	}
	for b, i := range p.Installers {
		if !boxRe.MatchString(b) {
			errs = append(errs, fmt.Sprintf("INSTALLER_%s: not a box name", b))
		}
		if !installerRe.MatchString(i) {
			errs = append(errs, fmt.Sprintf("INSTALLER_%s: %q is not an image by digest (…@sha256:…)", b, i))
		}
	}
	if len(errs) > 0 {
		sort.Strings(errs)
		return errors.New(strings.Join(errs, "; "))
	}
	return nil
}

// Same is whether two pins name the same release: the version, its revision, channel and signer,
// the package and every installer.
func (p *Pin) Same(q *Pin) bool {
	if p.Version != q.Version || p.Revision != q.Revision || p.Channel != q.Channel || p.SignedBy != q.SignedBy ||
		p.OpenTofu != q.OpenTofu || len(p.Installers) != len(q.Installers) {
		return false
	}
	for b, i := range p.Installers {
		if q.Installers[b] != i {
			return false
		}
	}
	return true
}

// Matches refuses a pin whose installers are not the descriptor's boxes, each by its installer's
// name.
func (p *Pin) Matches(d *Descriptor) error {
	for _, b := range d.Boxes() {
		name := d.Installers[b]
		i, ok := p.Installers[b]
		if !ok {
			return fmt.Errorf("the pin of %s %s has no installer for box %s", d.Product, p.Version, b)
		}
		repo, _, _ := strings.Cut(i, "@")
		if !strings.HasSuffix(repo, "/"+name) {
			return fmt.Errorf("the pin of %s %s: box %s's installer %s is not %s", d.Product, p.Version, b, i, name)
		}
	}
	var pinned []string
	for b := range p.Installers {
		pinned = append(pinned, b)
	}
	sort.Strings(pinned)
	for _, b := range pinned {
		if _, ok := d.Installers[b]; !ok {
			return fmt.Errorf("the pin of %s %s: box %s is not the product's", d.Product, p.Version, b)
		}
	}
	return nil
}

// Write writes the pin to its place in the operator's directory, whole or not at all.
func (p *Pin) Write(home string) error {
	if err := p.Validate(); err != nil {
		return err
	}
	var b strings.Builder
	fmt.Fprintf(&b, "# Written by stowage-deploy pin %s %s: the release its units are made at and upgraded to.\n", p.Product, p.Version)
	fmt.Fprintf(&b, "# Its OpenTofu package and its installers come from one signed release: they always go together.\n")
	fmt.Fprintf(&b, "PRODUCT=%s\nFROM=%s\nVERSION=%s\nREVISION=%d\nCHANNEL=%s\nOPENTOFU=%s\nSIGNED_BY=%s\n",
		p.Product, p.From, p.Version, p.Revision, p.Channel, p.OpenTofu, p.SignedBy)
	var boxes []string
	for k := range p.Installers {
		boxes = append(boxes, k)
	}
	sort.Strings(boxes)
	for _, k := range boxes {
		fmt.Fprintf(&b, "INSTALLER_%s=%s\n", k, p.Installers[k])
	}
	return WriteFile(PinPath(home, p.Product), []byte(b.String()), 0o644)
}

// Pins is every product pinned in the operator's directory, sorted.
func Pins(home string) ([]string, error) {
	files, err := filepath.Glob(filepath.Join(home, "pins", "*.env"))
	if err != nil {
		return nil, err
	}
	var out []string
	for _, f := range files {
		out = append(out, strings.TrimSuffix(filepath.Base(f), ".env"))
	}
	sort.Strings(out)
	return out, nil
}

// WriteFile writes a file whole or not at all (a temporary file beside it, renamed), with mode.
func WriteFile(path string, data []byte, mode os.FileMode) error {
	if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
		return err
	}
	f, err := os.CreateTemp(filepath.Dir(path), "."+filepath.Base(path)+".*")
	if err != nil {
		return err
	}
	defer os.Remove(f.Name())
	if err := f.Chmod(mode); err != nil {
		f.Close()
		return err
	}
	if _, err := f.Write(data); err != nil {
		f.Close()
		return err
	}
	if err := f.Close(); err != nil {
		return err
	}
	return os.Rename(f.Name(), path)
}
