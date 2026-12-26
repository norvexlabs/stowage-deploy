// Package model is stowage-deploy's data, read strictly (an unknown key is refused): a product's
// descriptor (docs/descriptor.md), an operator's stack and the order of its units
// (docs/stack.md), a product's pin and a deployment's record (docs/operations.md).
package model

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"regexp"

	"go.yaml.in/yaml/v3"

	"github.com/norvexlabs/stowage-deploy/internal/identity"
)

var (
	slugRe    = regexp.MustCompile(`^[a-z]([a-z0-9-]{0,30}[a-z0-9])?$`)
	productRe = regexp.MustCompile(`^[a-z][a-z0-9-]*$`)
	boxRe     = regexp.MustCompile(`^[a-z][a-z0-9_]*$`)
	optionRe  = regexp.MustCompile(`^[a-z][a-z0-9-]*$`)
	varRe     = regexp.MustCompile(`^[A-Za-z_][A-Za-z0-9_-]*$`)
	envKeyRe  = regexp.MustCompile(`^[A-Z_][A-Z0-9_]*$`)
	// versionRe is a version as a word stowage-deploy carries: Stowage's release scheme alone
	// validates and orders it.
	versionRe = regexp.MustCompile(`^[0-9A-Za-z][0-9A-Za-z._+-]{0,127}$`)
	// rootDirRe is a root module's directory name, directly under the package.
	rootDirRe = regexp.MustCompile(`^[A-Za-z0-9_][A-Za-z0-9._-]*$`)
)

// ReservedSlugs is the names no deployment takes, and why: the store's layout takes operator under
// the state prefix beside the deployments' (<prefix>/operator/…); import is a word of backup's.
var ReservedSlugs = map[string]string{
	"operator": "the store keeps the operator's objects under it",
	"import":   "backup import is a command",
}

// ValidSlug refuses a slug the names it makes could not carry, or one the store reserves.
func ValidSlug(s string) error {
	if !slugRe.MatchString(s) {
		return fmt.Errorf("slug %q: 1 to 32 lower-case letters, digits and dashes, beginning with a letter, not ending with a dash", s)
	}
	if why, ok := ReservedSlugs[s]; ok {
		return fmt.Errorf("slug %q: reserved (%s)", s, why)
	}
	return nil
}

// ValidName refuses a unit or instance name: a slug's grammar (no dot: it separates a unit from its
// instance in a store key).
func ValidName(what, s string) error {
	if !slugRe.MatchString(s) {
		return fmt.Errorf("%s %q: 1 to 32 lower-case letters, digits and dashes, beginning with a letter, not ending with a dash", what, s)
	}
	return nil
}

// ValidVersion refuses what no release scheme could name: an empty word, or one holding a space, a
// slash or a character of a shell or a path. Whether it is a version of the product, and its order,
// are the release scheme's, which Stowage applies (stowage resolve and fetch refuse a version no
// scheme of the repository's releases takes; an install refuses an upgrade to an older release).
func ValidVersion(v string) error {
	if !versionRe.MatchString(v) {
		return fmt.Errorf("%q is not a version: letters, digits, '.', '_', '+' and '-', beginning with a letter or a digit, at most 128", v)
	}
	return nil
}

// inputKeyRe is a release input's key, as Stowage's provider takes it.
var inputKeyRe = regexp.MustCompile(`^[A-Za-z_][A-Za-z0-9_]*$`)

// ValidInputKey is whether k is a release input's key: a letter or _, then letters, digits or _;
// not tls (the answers file's reserved section).
func ValidInputKey(k string) bool { return inputKeyRe.MatchString(k) && k != "tls" }

// ContractVariables is the variables stowage-deploy gives by these names (contract rule 3), beside
// the cloud's account variables and the descriptor's location variable.
var ContractVariables = map[string]bool{
	"slug": true, "unit_name": true, "power": true, "ssh_sources": true, "ssh_key_file": true,
	"user": true, "deletion_protection": true, "installers": true, "release_version": true,
	"secret_inputs_version": true, "backup": true, "secrets_export": true, "restore_pending": true,
	"registry_pull_user": true, "registry_pull_password": true, "release_public_key_files": true,
	"disk_dir": true, "inputs": true, "stack_ipv6": true,
}

// BoxFields is the fields of each box of the `boxes` output (contract rule 4).
var BoxFields = []string{"made", "address", "user", "host_key_line", "short_name", "version", "names", "ctl_path", "server", "remake"}

// decodeYAML reads one YAML document into v, refusing an unknown key, a second document or none.
func decodeYAML(name string, data []byte, v any) error {
	dec := yaml.NewDecoder(bytes.NewReader(data))
	dec.KnownFields(true)
	if err := dec.Decode(v); err != nil {
		if errors.Is(err, io.EOF) {
			return fmt.Errorf("%s: empty", name)
		}
		return fmt.Errorf("%s: %w", name, err)
	}
	var more yaml.Node
	if err := dec.Decode(&more); !errors.Is(err, io.EOF) {
		return fmt.Errorf("%s: one YAML document only", name)
	}
	return nil
}

// RecordFormat is the format of deployment.json and of a backup set's set.json. Format 1 recorded
// releases by a git repository and tag.
const RecordFormat = 2

// workflowFormat is RecordFormat's, a pin of it signed by a release workflow, which a
// stowage-deploy before 0.10.0 cannot read: written only then, so such a one reads every other
// record, and names the upgrade for this one.
const workflowFormat = 3

// FormatOf is the format a record holding pins is written in.
func FormatOf(pins ...*Pin) int {
	for _, p := range pins {
		if p != nil && identity.IsWorkflow(p.SignedBy) {
			return workflowFormat
		}
	}
	return RecordFormat
}

// checkFormat refuses a record (deployment.json, set.json) of another format, before its fields
// are read strictly: an older one is named for what it is.
func checkFormat(name string, data []byte) error {
	var f struct {
		Format int `json:"format"`
	}
	if err := json.Unmarshal(data, &f); err != nil {
		return fmt.Errorf("%s: %w", name, err)
	}
	switch {
	case f.Format == RecordFormat || f.Format == workflowFormat:
		return nil
	case f.Format == 1:
		return fmt.Errorf("%s: format 1, recorded when releases came from a git repository: this stowage-deploy reads formats %d and %d (a deployment: made again; a backup set: restore it with the stowage-deploy that wrote it, upgrade, then back up)", name, RecordFormat, workflowFormat)
	case f.Format > workflowFormat:
		return fmt.Errorf("%s: format %d, newer than this stowage-deploy's %d: upgrade stowage-deploy", name, f.Format, workflowFormat)
	}
	return fmt.Errorf("%s: format %d, this stowage-deploy reads formats %d and %d", name, f.Format, RecordFormat, workflowFormat)
}

// CheckFormat is checkFormat for the records another package reads (set.json).
func CheckFormat(name string, data []byte) error { return checkFormat(name, data) }

// decodeJSON reads one JSON value into v, refusing an unknown key or anything after it.
func decodeJSON(name string, data []byte, v any) error {
	dec := json.NewDecoder(bytes.NewReader(data))
	dec.DisallowUnknownFields()
	if err := dec.Decode(v); err != nil {
		return fmt.Errorf("%s: %w", name, err)
	}
	if _, err := dec.Token(); !errors.Is(err, io.EOF) {
		return fmt.Errorf("%s: one JSON value only", name)
	}
	return nil
}
