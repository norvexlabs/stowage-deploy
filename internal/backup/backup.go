// Package backup is a deployment's backup set as the store keeps it: each box's backup (a stream
// of Stowage's age-encrypted objects), and set.json, the set's description (each unit's product
// and release, each box's object, sha256 and identity). A set without its set.json is no set.
package backup

import (
	"archive/tar"
	"bytes"
	"encoding/json"
	"fmt"
	"io"
	"regexp"
	"sort"
	"strings"
	"time"

	"filippo.io/age"
	"go.yaml.in/yaml/v3"

	"github.com/norvexlabs/stowage-deploy/internal/model"
	"github.com/norvexlabs/stowage-deploy/internal/operator"
)

// TimeFormat is a set's time, its key under backups/.
const TimeFormat = "20060102-150405"

// Set is set.json.
type Set struct {
	Format int              `json:"format"`
	Time   string           `json:"time"`
	Units  map[string]*Unit `json:"units"` // by <unit>[.<name>]
}

// Unit is one state's part of a set: its product, the release its boxes ran (what a restore makes
// them again at), and its boxes.
type Unit struct {
	Product string          `json:"product"`
	Pin     *model.Pin      `json:"pin"`
	Boxes   map[string]*Box `json:"boxes"`
}

// Box is one box's backup.
type Box struct {
	Object   string            `json:"object"`
	SHA256   string            `json:"sha256"`
	Release  string            `json:"release"`
	Identity map[string]string `json:"identity,omitempty"`
}

// NewTime is a set's time now.
func NewTime() string { return time.Now().UTC().Format(TimeFormat) }

var timeRe = regexp.MustCompile(`^[0-9]{8}-[0-9]{6}$`)

// ValidTime refuses what is not a set's time.
func ValidTime(t string) error {
	if !timeRe.MatchString(t) {
		return fmt.Errorf("set %q: YYYYMMDD-HHMMSS", t)
	}
	return nil
}

// Parse reads set.json strictly.
func Parse(name string, data []byte) (*Set, error) {
	if err := model.CheckFormat(name, data); err != nil {
		return nil, err
	}
	dec := json.NewDecoder(bytes.NewReader(data))
	dec.DisallowUnknownFields()
	var s Set
	if err := dec.Decode(&s); err != nil {
		return nil, fmt.Errorf("%s: %w", name, err)
	}
	if err := ValidTime(s.Time); err != nil {
		return nil, fmt.Errorf("%s: %w", name, err)
	}
	for ref, u := range s.Units {
		if u == nil || u.Pin == nil || len(u.Boxes) == 0 {
			return nil, fmt.Errorf("%s: unit %s: no pin or no box", name, ref)
		}
		u.Pin.Product = u.Product
		if err := u.Pin.Validate(); err != nil {
			return nil, fmt.Errorf("%s: unit %s: %w", name, ref, err)
		}
	}
	return &s, nil
}

// Times is the sets among keys (a listing of a deployment's backups/), those with a set.json, the
// latest last.
func Times(prefix string, keys []string) []string {
	var out []string
	for _, k := range keys {
		rest, ok := strings.CutPrefix(k, prefix)
		if !ok {
			continue
		}
		if t, ok := strings.CutSuffix(rest, "/set.json"); ok && ValidTime(t) == nil {
			out = append(out, t)
		}
	}
	sort.Strings(out)
	return out
}

// Objects reads a streamed backup (a tar of Stowage's age-encrypted objects, the dump last): each
// an age file; with id, each opened with it to its end. The objects counted.
func Objects(archive []byte, id age.Identity) (int, error) {
	tr := tar.NewReader(bytes.NewReader(archive))
	n := 0
	for {
		h, err := tr.Next()
		if err == io.EOF {
			break
		}
		if err != nil {
			return n, fmt.Errorf("not a whole archive: %w", err)
		}
		if h.Typeflag != tar.TypeReg {
			continue
		}
		body, err := io.ReadAll(tr)
		if err != nil {
			return n, fmt.Errorf("%s cut short: %w", h.Name, err)
		}
		if !operator.IsAge(body) {
			return n, fmt.Errorf("%s is no age file", h.Name)
		}
		if id != nil {
			if _, err := operator.Open(body, []age.Identity{id}); err != nil {
				return n, fmt.Errorf("%s does not open with the backup identity: %w", h.Name, err)
			}
		}
		n++
	}
	if n == 0 {
		return 0, fmt.Errorf("no object in it")
	}
	return n, nil
}

// Info is a backup run's --json line on standard error: its object, the archive's sha256, the
// release it was taken from.
type Info struct {
	Object  string `json:"object"`
	SHA256  string `json:"sha256"`
	Bytes   int64  `json:"bytes"`
	Release struct {
		Version  string `json:"version"`
		Revision int    `json:"revision"`
	} `json:"release"`
}

// ParseInfo is the last JSON line of a backup run's standard error.
func ParseInfo(stderr string) (*Info, error) {
	lines := strings.Split(strings.TrimSpace(stderr), "\n")
	for i := len(lines) - 1; i >= 0; i-- {
		l := strings.TrimSpace(lines[i])
		if strings.HasPrefix(l, "{") {
			var in Info
			if err := json.Unmarshal([]byte(l), &in); err != nil {
				return nil, fmt.Errorf("the backup run's --json line: %w", err)
			}
			if in.SHA256 == "" {
				return nil, fmt.Errorf("the backup run reported no sha256 (--json)")
			}
			return &in, nil
		}
	}
	return nil, fmt.Errorf("the backup run reported no --json line")
}

// IsExport is whether a decrypted secrets file is an export: its top-level mapping, read as YAML,
// holds `export: true` (Stowage's machine interface: the export mark). Any other file, or one that
// does not read, is not.
func IsExport(plain []byte) bool {
	var top map[string]any
	if err := yaml.Unmarshal(plain, &top); err != nil {
		return false
	}
	v, ok := top["export"].(bool)
	return ok && v
}

// KeyValues reads KEY=VALUE lines (a check's, an identity's), every other line ignored.
func KeyValues(out string) map[string]string {
	kv := map[string]string{}
	for _, l := range strings.Split(out, "\n") {
		k, v, ok := strings.Cut(strings.TrimSpace(l), "=")
		if ok && k != "" && !strings.ContainsAny(k, " \t") {
			kv[k] = v
		}
	}
	return kv
}
