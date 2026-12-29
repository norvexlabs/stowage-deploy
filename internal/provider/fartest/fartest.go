// Package fartest is a second cloud for tests alone, beside internal/provider/localtest, for a
// deployment on two clouds: its own name, key and location, an account variable of its own and one
// whose name the other cloud's has too. Importing it registers the cloud "far"; only test files
// import it.
package fartest

import (
	"context"
	"fmt"

	"github.com/norvexlabs/stowage-deploy/internal/env"
	"github.com/norvexlabs/stowage-deploy/internal/provider"
)

// Name is the cloud's name.
const Name = "far"

// Key is the .env key it needs, a secret.
const Key = "FAR_KEY"

func init() { provider.Register(Name, func() provider.Provider { return &Far{} }) }

// Far is the second test cloud.
type Far struct {
	// Cleaned is every name Cleanup was asked to clean, in order.
	Cleaned []string

	key string
}

func (f *Far) Name() string          { return Name }
func (f *Far) RequiredEnv() []string { return []string{Key} }
func (f *Far) Configure(v env.Values) error {
	f.key = v.Get(Key)
	return nil
}
func (f *Far) OnPremise() bool         { return false }
func (f *Far) DefaultLocation() string { return "yonder" }

// CheckLocation serves its own locations alone, not the other test cloud's.
func (f *Far) CheckLocation(loc string) error {
	if loc != "yonder" && loc != "beyond" {
		return fmt.Errorf("location %s: far serves yonder and beyond", loc)
	}
	return nil
}
func (f *Far) TFVars() map[string]any {
	return map[string]any{"bucket": "far-disks", "far_account": "far-account"}
}
func (f *Far) TFEnv() []string            { return []string{Key + "=" + f.key, "CLOUD_TOKEN=" + f.key} }
func (f *Far) TFSettings(string) []string { return nil }
func (f *Far) DropEnv() []string          { return []string{Key, "CLOUD_TOKEN"} }
func (f *Far) Cleanup(_ context.Context, name string) (string, error) {
	f.Cleaned = append(f.Cleaned, name)
	return "", nil
}
