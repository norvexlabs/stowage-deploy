// Package stowagecli runs Stowage's operator-side commands, `stowage resolve` and `stowage fetch`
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
	"strconv"
	"strings"
)

// Format is the machine interface's format this package reads.
const Format = 1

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
}

// Want is the release asked for: the installer repository, the version, and the channel and
// revision when known ("" and 0: Stowage's choice, the one channel holding it and its latest
// revision).
type Want struct {
	Repo, Version, Channel string
	Revision               int
	// AllowYanked takes a yanked release (a pinned one taken again) instead of refusing it.
	AllowYanked bool
}

// Releases takes releases from the registry, their signatures checked.
type Releases interface {
	Resolve(ctx context.Context, w Want) (*Release, error)
	// Fetch unpacks the release's OpenTofu package into dir, which must not exist (its parent
	// must). On any failure dir is not made.
	Fetch(ctx context.Context, w Want, dir string) (*Release, error)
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
	signedByRe  = regexp.MustCompile(`^sha256:[0-9a-f]{64}$`)
	maxOutput   = 1 << 20
	errNoKeys   = errors.New("RELEASE_PUBLIC_KEY_FILES names no key: the release keys are the only trust")
	dockerHosts = regexp.MustCompile(`^[^/\s]+$`)
)

func (c *CLI) run(ctx context.Context, verb string, w Want, extra []string) (*Release, error) {
	if len(c.Keys) == 0 {
		return nil, errNoKeys
	}
	args := append([]string{verb, w.Repo, w.Version}, extra...)
	for _, k := range c.Keys {
		args = append(args, "--key", k)
	}
	if w.Channel != "" {
		args = append(args, "--channel", w.Channel)
	}
	if w.Revision > 0 {
		args = append(args, "--revision", strconv.Itoa(w.Revision))
	}
	if w.AllowYanked {
		args = append(args, "--allow-yanked")
	}
	if c.CA != "" {
		args = append(args, "--registry-ca", c.CA)
	}
	args = append(args, "--json")
	bin := c.Bin
	if bin == "" {
		bin = "stowage"
	}
	cmd := exec.CommandContext(ctx, bin, args...)
	cmd.Env = os.Environ()
	if c.User != "" {
		dir, err := c.dockerConfig(w.Repo)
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
		return nil, &Refused{Msg: fmt.Sprintf("stowage %s %s %s refused it: %s", verb, w.Repo, w.Version, msg)}
	case errors.Is(err, exec.ErrNotFound) || errors.Is(err, fs.ErrNotExist):
		return nil, fmt.Errorf("no %s (not on PATH, or no such file): stowage-deploy takes releases with Stowage's `stowage` (STOWAGE in .env names another)", bin)
	case err != nil:
		return nil, fmt.Errorf("stowage %s %s %s: %v: %s", verb, w.Repo, w.Version, err, msg)
	}
	return parse(verb, w, out.Bytes())
}

// parse reads the one object resolve and fetch print, its format first.
func parse(verb string, w Want, b []byte) (*Release, error) {
	var f struct {
		Format int `json:"format"`
	}
	if err := json.Unmarshal(b, &f); err != nil {
		return nil, fmt.Errorf("stowage %s %s %s: its answer is not JSON: %v", verb, w.Repo, w.Version, err)
	}
	if f.Format != Format {
		return nil, fmt.Errorf("stowage %s %s %s: answer format %d, this stowage-deploy reads format %d (a newer Stowage: upgrade stowage-deploy)", verb, w.Repo, w.Version, f.Format, Format)
	}
	var r Release
	if err := json.Unmarshal(b, &r); err != nil {
		return nil, fmt.Errorf("stowage %s %s %s: %v", verb, w.Repo, w.Version, err)
	}
	if r.Release.Version != w.Version || r.Release.Revision < 1 || r.Channel == "" || !signedByRe.MatchString(r.SignedBy) {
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
