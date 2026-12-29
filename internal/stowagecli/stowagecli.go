// Package stowagecli runs Stowage's operator-side commands, `stowage resolve` and `stowage fetch`
// (once `stowage capabilities` names what stowage-deploy reads)
// (Stowage's machine interface): a release taken by its signature alone, with the operator's
// release keys, and its OpenTofu package unpacked by the digest its signed manifest names.
package stowagecli

import (
	"bytes"
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"sync"

	"github.com/norvexlabs/stowage-deploy/internal/env"
	"github.com/norvexlabs/stowage-deploy/internal/identity"
)

// formats are the machine interface's formats stowage-deploy reads: 2, and 1, an installer built
// before Stowage 0.64.0, whose documents it reads alike (they differ in host keys alone, which it
// does not read).
var formats = []int{1, 2}

// ReadsFormat says whether f is one of the formats stowage-deploy reads.
func ReadsFormat(f int) bool { return slices.Contains(formats, f) }

// FormatsText names the formats stowage-deploy reads, for a message: "formats 1 and 2".
func FormatsText() string {
	names := make([]string, len(formats))
	for i, f := range formats {
		names[i] = strconv.Itoa(f)
	}
	if len(names) == 1 {
		return "format " + names[0]
	}
	return "formats " + strings.Join(names[:len(names)-1], ", ") + " and " + names[len(names)-1]
}

// Release is a release resolve or fetch took.
type Release struct {
	Name    string `json:"name"`
	Release struct {
		Version  string `json:"version"`
		Revision int    `json:"revision"`
	} `json:"release"`
	Channel  string `json:"channel"`
	SignedBy string `json:"signed_by"`
	Yanked   bool   `json:"yanked"`
	// Installer is resolve's: the installer by digest.
	Installer string `json:"installer,omitempty"`
	// OpenTofu is the OpenTofu package by digest (fetch's; resolve's when the release has one).
	OpenTofu string `json:"opentofu,omitempty"`
	// Changelog is resolve's: the release's section of its project's changelog ("": none).
	Changelog string `json:"changelog,omitempty"`
}

// Latest is the version word that asks for the channel's latest release (Want.Version; the
// channel is then required).
const Latest = "latest"

// Listed is one release of `stowage resolve --after`'s list.
type Listed struct {
	Version   string `json:"version"`
	Revision  int    `json:"revision"`
	Yanked    bool   `json:"yanked"`
	Changelog string `json:"changelog,omitempty"`
}

// List is `stowage resolve --after`: the channel's releases after a version, in the order of
// the release's scheme, each signed by a release key.
type List struct {
	Name     string   `json:"name"`
	Channel  string   `json:"channel"`
	After    string   `json:"after"`
	Releases []Listed `json:"releases"`
}

// Capability is the name `stowage capabilities` gives for what stowage-deploy reads of it: resolve's
// latest, --after and changelog. A stowage without it is refused before it is run for anything.
const Capability = "release-discovery"

// MinStowage is the first Stowage release naming Capability, for the refusal's fix only: a version
// is never compared.
const MinStowage = "0.62.0"

// IdentityCapability is the name it gives for taking a release workflow's identity as a --key, asked
// when a release key is one, and MinIdentity the first Stowage release naming it.
const (
	IdentityCapability = "keyless-identity"
	MinIdentity        = "0.76.0"
)

// Want is the release asked for: the installer repository, the version, and the channel and
// revision when known ("" and 0: Stowage's choice, the one channel holding it and its latest
// revision).
type Want struct {
	Repo, Version, Channel string
	Revision               int
	// AllowYanked takes a yanked release (a pinned one taken again) instead of refusing it.
	AllowYanked bool
	// PublicOnly checks the release with the public keys alone, as a root whose provider takes no
	// workflow's identity does.
	PublicOnly bool
}

// PublicKeys is files without those holding a release workflow's identity; one that cannot be read
// is kept: what reads it names it.
func PublicKeys(files []string) []string {
	var out []string
	for _, f := range files {
		if b, err := os.ReadFile(f); err != nil || !identity.Is(b) {
			out = append(out, f)
		}
	}
	return out
}

// Releases takes releases from the registry, their signatures checked.
type Releases interface {
	Resolve(ctx context.Context, w Want) (*Release, error)
	// Fetch unpacks the release's OpenTofu package into dir, which must not exist (its parent
	// must). On any failure dir is not made.
	Fetch(ctx context.Context, w Want, dir string) (*Release, error)
	// After lists the releases of repo on channel after version, each signed by a release key.
	After(ctx context.Context, repo, channel, version string) (*List, error)
}

// CLI is the stowage binary, with the operator's keys, registry CA and pull account.
type CLI struct {
	// Bin is the stowage binary (a path, or a name on PATH).
	Bin string
	// Keys are the release public keys (PEM files): the only trust.
	Keys []string
	// CA is a PEM file the registry's certificate is checked against besides the system's ("").
	CA string
	// User and Pass are the registry's pull account: given to stowage in a Docker configuration
	// of its own (DOCKER_CONFIG), never an argument. None: the operator's own Docker login.
	User, Pass string
	// TempDir is where that configuration is written ("": the system's).
	TempDir string

	capsMu   sync.Mutex
	capsDone bool  // a definite answer: capable, or a stowage that is not
	capsErr  error // that answer's refusal (nil: capable)
}

// Refused is a release Stowage refused (exit 3): its reason and fix are the message.
type Refused struct{ Msg string }

func (r *Refused) Error() string { return r.Msg }

// Resolve runs `stowage resolve … --json`.
func (c *CLI) Resolve(ctx context.Context, w Want) (*Release, error) {
	r, err := c.run(ctx, "resolve", w, nil)
	if err != nil {
		return nil, err
	}
	if !digestRef.MatchString(r.Installer) {
		return nil, fmt.Errorf("stowage resolve %s %s: no installer by digest in its answer (%q)", w.Repo, w.Version, r.Installer)
	}
	return r, nil
}

// Fetch runs `stowage fetch … opentofu DIR --json`.
func (c *CLI) Fetch(ctx context.Context, w Want, dir string) (*Release, error) {
	_, serr := os.Lstat(dir)
	existed := serr == nil
	r, err := c.run(ctx, "fetch", w, []string{"opentofu", dir})
	if err != nil {
		if !existed {
			os.RemoveAll(dir) // made by this run, then refused or failed: nothing is left made
		}
		return nil, err
	}
	if !digestRef.MatchString(r.OpenTofu) {
		if !existed {
			os.RemoveAll(dir)
		}
		return nil, fmt.Errorf("stowage fetch %s %s: no OpenTofu package by digest in its answer (%q)", w.Repo, w.Version, r.OpenTofu)
	}
	return r, nil
}

var (
	digestRef   = regexp.MustCompile(`^[^@\s]+@sha256:[0-9a-f]{64}$`)
	maxOutput   = 1 << 20
	errNoKeys   = errors.New("RELEASE_PUBLIC_KEY_FILES names no key: the release keys are the only trust")
	dockerHosts = regexp.MustCompile(`^[^/\s]+$`)
)

// After runs `stowage resolve <repo> --after <version> --channel <channel> --json`.
func (c *CLI) After(ctx context.Context, repo, channel, version string) (*List, error) {
	what := fmt.Sprintf("stowage resolve %s --after %s", repo, version)
	b, err := c.exec(ctx, what, []string{"resolve", repo, "--after", version, "--channel", channel}, c.Keys, repo)
	if err != nil {
		return nil, err
	}
	if err := format(what, b); err != nil {
		return nil, err
	}
	var l List
	if err := json.Unmarshal(b, &l); err != nil {
		return nil, fmt.Errorf("%s: %v", what, err)
	}
	if l.Channel != channel || l.After != version {
		return nil, fmt.Errorf("%s: its answer lists %s after %q", what, l.Channel, l.After)
	}
	for _, r := range l.Releases {
		if r.Version == "" || r.Revision < 1 {
			return nil, fmt.Errorf("%s: its answer lists %q revision %d", what, r.Version, r.Revision)
		}
	}
	return &l, nil
}

// Capabilities checks that the stowage run names Capability (`stowage capabilities --json`),
// refusing one that does not, or has no such command, naming the Stowage to install. A definite
// answer is kept for the CLI's later runs; a failure (a run that could not answer) is asked again.
func (c *CLI) Capabilities(ctx context.Context) error {
	c.capsMu.Lock()
	defer c.capsMu.Unlock()
	if c.capsDone {
		return c.capsErr
	}
	definite, err := c.capabilities(ctx)
	if definite {
		c.capsDone, c.capsErr = true, err
	}
	return err
}

// capabilities is whether its answer is definite (capable, or a stowage that is not), and it.
func (c *CLI) capabilities(ctx context.Context) (bool, error) {
	bin := c.bin()
	old := fmt.Errorf("%s names no %s capability (stowage capabilities): stowage-deploy needs Stowage %s or later: install it (or set STOWAGE in .env to one)", bin, Capability, MinStowage)
	cmd := exec.CommandContext(ctx, bin, "capabilities", "--json")
	cmd.Env = env.Child()
	var out, errb bytes.Buffer
	cmd.Stdout, cmd.Stderr = &limited{w: &out}, &limited{w: &errb}
	err := cmd.Run()
	var ee *exec.ExitError
	switch {
	case errors.Is(err, exec.ErrNotFound) || errors.Is(err, fs.ErrNotExist):
		return false, fmt.Errorf("no %s (not on PATH, or no such file): stowage-deploy takes releases with Stowage's `stowage` %s or later (STOWAGE in .env names another)", bin, MinStowage)
	case errors.As(err, &ee) && ee.ExitCode() == 1 && strings.Contains(errb.String(), `unknown command "capabilities"`):
		return true, old // a stowage without the command
	case err != nil:
		return false, fmt.Errorf("%s capabilities: %v: %s", bin, err, strings.TrimSpace(errb.String()))
	}
	if err := format(bin+" capabilities", out.Bytes()); err != nil {
		return true, err
	}
	var caps struct {
		Capabilities []string `json:"capabilities"`
	}
	if err := json.Unmarshal(out.Bytes(), &caps); err != nil {
		return true, fmt.Errorf("%s capabilities: %v", bin, err)
	}
	if !slices.Contains(caps.Capabilities, Capability) {
		return true, old
	}
	for _, k := range c.Keys {
		b, err := os.ReadFile(k) // stowage refuses the one it cannot read, naming it
		if err == nil && identity.Is(b) && !slices.Contains(caps.Capabilities, IdentityCapability) {
			return true, fmt.Errorf("%s names no %s capability (stowage capabilities), and %s is a release workflow's identity: it needs Stowage %s or later: install it (or set STOWAGE in .env to one)", bin, IdentityCapability, k, MinIdentity)
		}
	}
	return true, nil
}

func (c *CLI) bin() string {
	if c.Bin == "" {
		return "stowage"
	}
	return c.Bin
}

func (c *CLI) run(ctx context.Context, verb string, w Want, extra []string) (*Release, error) {
	args := append([]string{verb, w.Repo, w.Version}, extra...)
	if w.Channel != "" {
		args = append(args, "--channel", w.Channel)
	}
	if w.Revision > 0 {
		args = append(args, "--revision", strconv.Itoa(w.Revision))
	}
	if w.AllowYanked {
		args = append(args, "--allow-yanked")
	}
	keys := c.Keys
	if w.PublicOnly {
		keys = PublicKeys(keys)
	}
	b, err := c.exec(ctx, fmt.Sprintf("stowage %s %s %s", verb, w.Repo, w.Version), args, keys, w.Repo)
	if err != nil {
		return nil, err
	}
	return parse(verb, w, b)
}

// exec runs stowage with args, the release keys, the registry's CA and --json (the pull account
// in a Docker configuration for repo's host), once Capabilities holds: its standard output, a
// refusal (exit 3) as Refused.
func (c *CLI) exec(ctx context.Context, what string, args, keys []string, repo string) ([]byte, error) {
	if len(keys) == 0 {
		return nil, errNoKeys
	}
	if err := c.Capabilities(ctx); err != nil {
		return nil, err
	}
	for _, k := range keys {
		args = append(args, "--key", k)
	}
	if c.CA != "" {
		args = append(args, "--registry-ca", c.CA)
	}
	args = append(args, "--json")
	cmd := exec.CommandContext(ctx, c.bin(), args...)
	cmd.Env = env.Child()
	if c.User != "" {
		dir, err := c.dockerConfig(repo)
		if err != nil {
			return nil, err
		}
		defer os.RemoveAll(dir)
		cmd.Env = append(cmd.Env, "DOCKER_CONFIG="+dir)
	}
	var out, errb bytes.Buffer
	cmd.Stdout, cmd.Stderr = &limited{w: &out}, &limited{w: &errb}
	err := cmd.Run()
	msg := strings.TrimSpace(errb.String())
	var ee *exec.ExitError
	switch {
	case errors.As(err, &ee) && ee.ExitCode() == 3:
		return nil, &Refused{Msg: fmt.Sprintf("%s refused it: %s", what, msg)}
	case errors.Is(err, exec.ErrNotFound) || errors.Is(err, fs.ErrNotExist):
		return nil, fmt.Errorf("no %s (not on PATH, or no such file): stowage-deploy takes releases with Stowage's `stowage` (STOWAGE in .env names another)", c.bin())
	case err != nil:
		return nil, fmt.Errorf("%s: %v: %s", what, err, msg)
	}
	return out.Bytes(), nil
}

// format checks the answer's machine-interface format.
func format(what string, b []byte) error {
	var f struct {
		Format int `json:"format"`
	}
	if err := json.Unmarshal(b, &f); err != nil {
		return fmt.Errorf("%s: its answer is not JSON: %v", what, err)
	}
	if !ReadsFormat(f.Format) {
		return fmt.Errorf("%s: answer format %d, this stowage-deploy reads %s (a newer Stowage: upgrade stowage-deploy)", what, f.Format, FormatsText())
	}
	return nil
}

// parse reads the one object resolve and fetch print, its format first. Asked for Latest, the
// release's own version is the answer.
func parse(verb string, w Want, b []byte) (*Release, error) {
	if err := format(fmt.Sprintf("stowage %s %s %s", verb, w.Repo, w.Version), b); err != nil {
		return nil, err
	}
	var r Release
	if err := json.Unmarshal(b, &r); err != nil {
		return nil, fmt.Errorf("stowage %s %s %s: %v", verb, w.Repo, w.Version, err)
	}
	if (r.Release.Version != w.Version && (w.Version != Latest || r.Release.Version == "")) || r.Release.Revision < 1 || r.Channel == "" || !identity.IsSigner(r.SignedBy) {
		return nil, fmt.Errorf("stowage %s %s %s: its answer names %s revision %d on %q signed by %q", verb, w.Repo, w.Version, r.Release.Version, r.Release.Revision, r.Channel, r.SignedBy)
	}
	if (w.Channel != "" && r.Channel != w.Channel) || (w.Revision > 0 && r.Release.Revision != w.Revision) {
		return nil, fmt.Errorf("stowage %s %s %s: asked for revision %d on %s, it gave revision %d on %s", verb, w.Repo, w.Version, w.Revision, w.Channel, r.Release.Revision, r.Channel)
	}
	return &r, nil
}

// dockerConfig writes a Docker configuration holding the pull account for repo's host alone, in a
// 0700 directory of its own (removed by the caller).
func (c *CLI) dockerConfig(repo string) (string, error) {
	host, _, _ := strings.Cut(repo, "/")
	if !dockerHosts.MatchString(host) {
		return "", fmt.Errorf("%q names no registry host", repo)
	}
	dir, err := os.MkdirTemp(c.TempDir, "stowage-deploy-docker-")
	if err != nil {
		return "", err
	}
	auth := base64.StdEncoding.EncodeToString([]byte(c.User + ":" + c.Pass))
	b, err := json.Marshal(map[string]any{"auths": map[string]any{host: map[string]string{"auth": auth}}})
	if err == nil {
		err = os.WriteFile(filepath.Join(dir, "config.json"), b, 0o600)
	}
	if err != nil {
		os.RemoveAll(dir)
		return "", err
	}
	return dir, nil
}

// limited keeps the first maxOutput bytes written and drops the rest.
type limited struct {
	w io.Writer
	n int
}

func (l *limited) Write(p []byte) (int, error) {
	if room := maxOutput - l.n; room > 0 {
		q := p
		if len(q) > room {
			q = q[:room]
		}
		n, err := l.w.Write(q)
		l.n += n
		if err != nil {
			return n, err
		}
	}
	return len(p), nil
}
