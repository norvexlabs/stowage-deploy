// Package provider is what stowage-deploy knows of a cloud: its state backend, the location a unit
// is made in, the account variables and environment every root of that cloud reads, and its object
// storage. Nothing here knows a product: a root's path and its location variable are the product
// descriptor's. A cloud is added by implementing Provider and registering it.
package provider

import (
	"context"
	"fmt"
	"sort"
	"strings"
	"sync"

	"github.com/norvexlabs/stowage-deploy/internal/env"
	"github.com/norvexlabs/stowage-deploy/internal/store"
)

// Provider is one cloud.
type Provider interface {
	// Name is PROVIDER's value in .env, and the cloud's key under a descriptor's `roots`.
	Name() string
	// RequiredEnv is the .env keys it needs beside stowage-deploy's own.
	RequiredEnv() []string
	// Configure takes the .env (after RequiredEnv was checked).
	// Configure opens the cloud from v; with LocalState(v), no state store.
	Configure(v env.Values) error
	// StateEnv is the keys of the cloud's state store, required beside RequiredEnv unless the
	// states are kept on this machine (LocalState).
	StateEnv() []string

	// DefaultLocation is where a new unit is made unless told otherwise.
	DefaultLocation() string
	// CheckLocation refuses a location the provider or its storage cannot serve.
	CheckLocation(loc string) error

	// TFVars is the cloud's account variables (contract rule 3), given to a root that declares them.
	TFVars() map[string]any
	// TFEnv is the environment OpenTofu runs with for the cloud's provider and the backend
	// (KEY=VALUE). Its values are secret: they never reach a log or an argument.
	TFEnv() []string
	// TFSettings is the environment OpenTofu runs with that holds no secret (a switch, KEY=VALUE):
	// a value of it may reach a log as it is. A value redacted would blank every match of it
	// ("true", "false") in a log.
	TFSettings() []string
	// DropEnv is the variables of stowage-deploy's own environment OpenTofu must not see (a provider
	// given a setting twice warns).
	DropEnv() []string
	// Backend is the state backend for a state key: its kind (the root's empty `backend "<kind>" {}`)
	// and the content of its -backend-config file.
	Backend(stateKey string) (kind, config string)

	// State is the store a deployment's objects live in (docs/operations.md, "Store").
	State() store.Store
	// Cleanup removes what a stopped or failed run of a unit left that no state records (an upload
	// cut off); name is the unit's resource name (contract rule 10).
	Cleanup(ctx context.Context, name string) (string, error)
}

// awsEnv is the AWS settings of the operator's shell that OpenTofu's S3 backend would read beside
// the store key a cloud gives it (a session token, a profile, a credentials file): dropped, so the
// .env's key is the one the backend signs with.
var awsEnv = []string{
	"AWS_SESSION_TOKEN", "AWS_SECURITY_TOKEN", "AWS_PROFILE", "AWS_DEFAULT_PROFILE",
	"AWS_SHARED_CREDENTIALS_FILE", "AWS_CONFIG_FILE", "AWS_ROLE_ARN", "AWS_ROLE_SESSION_NAME",
	"AWS_WEB_IDENTITY_TOKEN_FILE", "AWS_CONTAINER_CREDENTIALS_FULL_URI",
	"AWS_CONTAINER_CREDENTIALS_RELATIVE_URI", "AWS_CONTAINER_AUTHORIZATION_TOKEN",
	"AWS_ENDPOINT_URL", "AWS_ENDPOINT_URL_S3", "AWS_CA_BUNDLE",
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

// LocalState is whether v keeps the states and records on this machine (STATE_STORE=local) rather
// than in the cloud's state store.
func LocalState(v env.Values) bool { return v.Get("STATE_STORE") == "local" }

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
	required := p.RequiredEnv()
	if !LocalState(v) {
		required = append(required, p.StateEnv()...)
	}
	if err := v.Require(required...); err != nil {
		return nil, fmt.Errorf("%w (PROVIDER=%s)", err, name)
	}
	return p, p.Configure(v)
}
