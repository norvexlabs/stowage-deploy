// Package localtest is a cloud for tests alone: its state backend OpenTofu's "local" (a file per
// state key under a directory) and its store that same directory, so a test runs whole units with no
// object storage. Importing it registers the cloud "local"; only test files import it, so the binary
// never has it (cmd/stowage-deploy's tests check that).
package localtest

import (
	"context"
	"fmt"
	"path/filepath"

	"github.com/norvexlabs/stowage-deploy/internal/env"
	"github.com/norvexlabs/stowage-deploy/internal/provider"
	"github.com/norvexlabs/stowage-deploy/internal/store"
)

// Name is the cloud's name: PROVIDER=local, and a descriptor's roots key.
const Name = "local"

func init() { provider.Register(Name, func() provider.Provider { return &Local{} }) }

// Local is the test cloud, under LOCAL_STORE_DIR.
type Local struct {
	dir   string
	state *store.Dir
	// Cleaned is every name Cleanup was asked to clean, in order.
	Cleaned []string
}

func (l *Local) Name() string          { return Name }
func (l *Local) RequiredEnv() []string { return []string{"LOCAL_STORE_DIR"} }
func (l *Local) StateEnv() []string    { return nil }

func (l *Local) Configure(v env.Values) error {
	d, err := filepath.Abs(v.Get("LOCAL_STORE_DIR"))
	if err != nil {
		return err
	}
	l.dir, l.state = d, &store.Dir{Root: d}
	return nil
}

func (l *Local) DefaultLocation() string    { return "here" }
func (l *Local) CheckLocation(string) error { return nil }
func (l *Local) TFVars() map[string]any     { return map[string]any{"bucket": "local-disks"} }
func (l *Local) TFEnv() []string            { return nil }
func (l *Local) TFSettings() []string       { return nil }
func (l *Local) DropEnv() []string          { return nil }
func (l *Local) State() store.Store         { return l.state }
func (l *Local) Cleanup(_ context.Context, name string) (string, error) {
	l.Cleaned = append(l.Cleaned, name)
	return "", nil
}

// Backend is OpenTofu's local backend, its file the state key under the directory: the same key
// as an object store's.
func (l *Local) Backend(stateKey string) (string, string) {
	return "local", fmt.Sprintf("path = %q\n", filepath.Join(l.dir, filepath.FromSlash(stateKey)))
}
