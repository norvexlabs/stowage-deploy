// Package localtest is a cloud for tests alone: its units are resources of OpenTofu's own, so a test
// runs whole ones with no cloud. Like every cloud it keeps no state: a test gives a store of its own
// (STATE_STORE=local, or an S3-compatible one: internal/store/storetest). Importing it registers the
// cloud "local"; only test files import it, so the binary never has it (cmd/stowage-deploy's tests
// check that).
package localtest

import (
	"context"

	"github.com/norvexlabs/stowage-deploy/internal/env"
	"github.com/norvexlabs/stowage-deploy/internal/provider"
)

// Name is the cloud's name: PROVIDER=local, and a descriptor's roots key.
const Name = "local"

func init() { provider.Register(Name, func() provider.Provider { return &Local{} }) }

// Local is the test cloud.
type Local struct {
	// Cleaned is every name Cleanup was asked to clean, in order.
	Cleaned []string
}

func (l *Local) Name() string               { return Name }
func (l *Local) RequiredEnv() []string      { return nil }
func (l *Local) Configure(env.Values) error { return nil }
func (l *Local) DefaultLocation() string    { return "here" }
func (l *Local) CheckLocation(string) error { return nil }
func (l *Local) TFVars() map[string]any     { return map[string]any{"bucket": "local-disks"} }
func (l *Local) TFEnv() []string            { return nil }
func (l *Local) TFSettings(string) []string { return nil }
func (l *Local) DropEnv() []string          { return nil }
func (l *Local) Cleanup(_ context.Context, name string) (string, error) {
	l.Cleaned = append(l.Cleaned, name)
	return "", nil
}
