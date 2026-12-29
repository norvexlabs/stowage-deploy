// Package localtest is a cloud for tests alone: its units are resources of OpenTofu's own, so a test
// runs whole ones with no cloud. Like every cloud it keeps no state: a test gives a store of its own
// (STATE_STORE=local, or an S3-compatible one: internal/store/storetest). Importing it registers the
// cloud "local"; only test files import it, so the binary never has it (cmd/stowage-deploy's tests
// check that). internal/provider/fartest is the other one, for a deployment on two clouds.
package localtest

import (
	"context"
	"errors"

	"github.com/norvexlabs/stowage-deploy/internal/env"
	"github.com/norvexlabs/stowage-deploy/internal/provider"
)

// Name is the cloud's name: PROVIDER=local, and a descriptor's roots key.
const Name = "local"

// Key is the .env key it needs, a secret.
const Key = "LOCAL_KEY"

func init() { provider.Register(Name, func() provider.Provider { return &Local{} }) }

// Local is the test cloud.
type Local struct {
	// Cleaned is every name Cleanup was asked to clean, in order.
	Cleaned []string

	key string
}

func (l *Local) Name() string          { return Name }
func (l *Local) RequiredEnv() []string { return []string{Key} }
func (l *Local) Configure(v env.Values) error {
	l.key = v.Get(Key)
	return nil
}
func (l *Local) OnPremise() bool         { return true }
func (l *Local) DefaultLocation() string { return "here" }

// CheckLocation serves any location but nowhere.
func (l *Local) CheckLocation(loc string) error {
	if loc == "nowhere" {
		return errors.New("location nowhere: local does not serve it")
	}
	return nil
}

func (l *Local) TFVars() map[string]any { return map[string]any{"bucket": "local-disks"} }

// TFEnv names one variable of its own, and one the other test cloud names too.
func (l *Local) TFEnv() []string            { return []string{Key + "=" + l.key, "CLOUD_TOKEN=" + l.key} }
func (l *Local) TFSettings(string) []string { return nil }
func (l *Local) DropEnv() []string          { return []string{Key, "CLOUD_TOKEN"} }
func (l *Local) Cleanup(_ context.Context, name string) (string, error) {
	l.Cleaned = append(l.Cleaned, name)
	return "", nil
}
