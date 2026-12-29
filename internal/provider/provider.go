// Package provider is what stowage-deploy knows of a cloud: the location a unit is made in, the
// account variables and environment every root of that cloud reads, and what a cut run leaves
// there. Where states and objects are kept is no cloud's (internal/backend). Nothing here knows a
// product: a root's path and its location variable are the product descriptor's. A cloud is added
// by implementing Provider and registering it.
package provider

import (
	"context"
	"fmt"
	"slices"
	"sort"
	"strings"
	"sync"

	"github.com/norvexlabs/stowage-deploy/internal/env"
)

// Provider is one cloud.
type Provider interface {
	// Name is PROVIDER's value in .env, and the cloud's key under a descriptor's `roots`.
	Name() string
	// RequiredEnv is the .env keys it needs beside stowage-deploy's own.
	RequiredEnv() []string
	// Configure takes the .env (after RequiredEnv was checked).
	Configure(v env.Values) error

	// DefaultLocation is where a new unit is made unless told otherwise.
	DefaultLocation() string
	// CheckLocation refuses a location the provider or its disks' storage cannot serve.
	CheckLocation(loc string) error

	// TFVars is the cloud's account variables (contract rule 3), given to a root that declares them.
	TFVars() map[string]any
	// TFEnv is the environment OpenTofu runs with for the cloud's provider (KEY=VALUE),
	// never the state store's key. Its values are secret: they never reach a log or an argument.
	TFEnv() []string
	// TFSettings is the environment OpenTofu runs with that holds no secret (a switch, KEY=VALUE):
	// a value of it may reach a log as it is. A value redacted would blank every match of it
	// ("true", "false") in a log. empty is the path of an empty file, for a setting that names a file
	// of the operator's the cloud's provider would read.
	TFSettings(empty string) []string
	// DropEnv is the variables of stowage-deploy's own environment the cloud's provider reads, whole
	// prefixes (PREFIX_*), the same before Configure: one the .env does not give (another address of
	// the API, another profile) would send the .env's key there. No unit's OpenTofu sees them,
	// whatever its cloud (this package's DropEnv).
	DropEnv() []string

	// Cleanup removes what a stopped or failed run of a unit left that no state records (an upload
	// cut off); name is the unit's resource name (contract rule 10).
	Cleanup(ctx context.Context, name string) (string, error)
}

var (
	mu       sync.Mutex
	registry = map[string]func() Provider{}
)

// Register adds a cloud under name. The binary's clouds register themselves from their init; a
// test registers its own (internal/provider/localtest), which the binary never imports.
func Register(name string, f func() Provider) {
	mu.Lock()
	defer mu.Unlock()
	registry[name] = f
}

// Names is every registered cloud, sorted.
func Names() []string {
	mu.Lock()
	defer mu.Unlock()
	var names []string
	for n := range registry {
		names = append(names, n)
	}
	sort.Strings(names)
	return names
}

// DropEnv is every registered cloud's DropEnv, sorted: what no unit's OpenTofu is given from the
// operator's shell, the unit's own cloud's variables given it by TFEnv and TFSettings alone.
func DropEnv() []string {
	mu.Lock()
	defer mu.Unlock()
	var out []string
	for _, f := range registry {
		out = append(out, f().DropEnv()...)
	}
	slices.Sort(out)
	return slices.Compact(out)
}

// For is the provider PROVIDER names, configured from v.
func For(v env.Values) (Provider, error) {
	name := v.Or("PROVIDER", "scaleway")
	mu.Lock()
	f, ok := registry[name]
	mu.Unlock()
	if !ok {
		return nil, fmt.Errorf("PROVIDER=%s: no such provider (%s)", name, strings.Join(Names(), ", "))
	}
	p := f()
	if err := v.Require(p.RequiredEnv()...); err != nil {
		return nil, fmt.Errorf("%w (PROVIDER=%s)", err, name)
	}
	return p, p.Configure(v)
}
