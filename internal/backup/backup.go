// Package backup is a deployment's backup set as the store keeps it: each box's backup (a stream
// of Stowage's age-encrypted objects), and set.json, the set's description (each unit's product
// and release, each box's object, sha256 and identity). A set without its set.json is no set.
package backup

import (
	"archive/tar"
	"bufio"
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"regexp"
	"slices"
	"sort"
	"strconv"
	"strings"
	"time"

	"filippo.io/age"
	"go.yaml.in/yaml/v3"

	"github.com/norvexlabs/stowage-deploy/internal/identity"
	"github.com/norvexlabs/stowage-deploy/internal/model"
	"github.com/norvexlabs/stowage-deploy/internal/operator"
	"github.com/norvexlabs/stowage-deploy/internal/spool"
)

// TimeFormat is a set's time, its key under backups/.
const TimeFormat = "20060102-150405"

// setFormat is the format of set.json, and workflowFormat the one of a set a pin of which was
// signed by a release workflow, which a stowage-deploy before 0.10.0 cannot read: written only then,
// so such a one reads every other set, and names the upgrade for this one. A deployment's record has
// formats of its own (model.ParseDeployment).
const (
	setFormat      = 2
	workflowFormat = 3
)

// Set is set.json.
type Set struct {
	// Format is Marshal's to set.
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

// Marshal is set.json as stored, its format the one its pins need.
func (s *Set) Marshal() []byte {
	s.Format = setFormat
	for _, u := range s.Units {
		if u.Pin != nil && identity.IsWorkflow(u.Pin.SignedBy) {
			s.Format = workflowFormat
		}
	}
	b, _ := json.MarshalIndent(s, "", "  ") // strings, numbers and maps of them: always encoded
	return b
}

// Parse reads set.json strictly.
func Parse(name string, data []byte) (*Set, error) {
	if _, err := model.CheckFormat(name, data, setFormat, workflowFormat); err != nil {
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

// Objects reads a streamed backup (a tar of Stowage's age-encrypted objects, the dump last) as
// it flows, never whole in memory: each object an age file, read to its end; with id, each opened
// with it to its end (a cut or altered object fails). The objects' names, in order.
func Objects(archive io.Reader, id age.Identity) ([]string, error) {
	tr := tar.NewReader(archive)
	var names []string
	for {
		h, err := tr.Next()
		if err == io.EOF {
			break
		}
		if err != nil {
			return names, fmt.Errorf("not a whole archive: %w", err)
		}
		if h.Typeflag != tar.TypeReg {
			continue
		}
		br := bufio.NewReader(tr)
		if !operator.IsAgeStream(br) {
			return names, fmt.Errorf("%s is no age file", h.Name)
		}
		var body io.Reader = br
		if id != nil {
			if body, err = operator.Decrypt(br, []age.Identity{id}); err != nil {
				return names, fmt.Errorf("%s does not open with the backup identity: %w", h.Name, err)
			}
		}
		if _, err := io.Copy(io.Discard, body); err != nil {
			if id != nil {
				return names, fmt.Errorf("%s does not open with the backup identity: %w", h.Name, err)
			}
			return names, fmt.Errorf("%s cut short: %w", h.Name, err)
		}
		names = append(names, h.Name)
	}
	if len(names) == 0 {
		return nil, fmt.Errorf("no object in it")
	}
	return names, nil
}

// Sealed is whether a backup's objects (Objects' names) hold its seal, which a release built with
// Stowage 0.74.0 or later stores beside them.
func Sealed(objects []string) bool {
	return slices.ContainsFunc(objects, func(o string) bool { return strings.HasSuffix(o, ".seal.age") })
}

// Key is the secret a backup's seal is made with: an export without it proves none.
const Key = "STOWAGE_BACKUP_KEY"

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

// ExportSecret is the secret key of a decrypted export (its top-level `secrets` mapping), as
// written (a scalar's text, 0123 kept so), and whether it holds it: an empty, null or nested value
// is not held.
func ExportSecret(plain []byte, key string) (string, bool) {
	var top struct {
		Secrets map[string]yaml.Node `yaml:"secrets"`
	}
	if err := yaml.Unmarshal(plain, &top); err != nil {
		return "", false
	}
	n, ok := top.Secrets[key]
	if !ok || n.Kind != yaml.ScalarNode || n.Tag == "!!null" || n.Value == "" {
		return "", false
	}
	return n.Value, true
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

// Release is the release a backup was taken from, as Stowage names its last object (the dump, or a
// volumes backup's manifest): <name>-<profile>-<UTC time>-<version>-r<revision>.pgdump.age or
// .manifest.age, the time 20261010T030000Z. The version is read as written, never ordered.
func Release(object string) (version string, revision int, ok bool) {
	base, found := strings.CutSuffix(object, ".pgdump.age")
	if !found {
		if base, found = strings.CutSuffix(object, ".manifest.age"); !found {
			return "", 0, false
		}
	}
	i := strings.LastIndex(base, "-r")
	if i < 0 {
		return "", 0, false
	}
	rev, err := strconv.Atoi(base[i+2:])
	if err != nil || rev < 1 || strconv.Itoa(rev) != base[i+2:] {
		return "", 0, false
	}
	// The version follows the time, the first in the name: a project's or a profile's name holds none.
	t := objectTime.FindStringIndex(base[:i])
	if t == nil {
		return "", 0, false
	}
	version = base[:i][t[1]:]
	if version == "" {
		return "", 0, false
	}
	return version, rev, true
}

var objectTime = regexp.MustCompile(`-[0-9]{8}T[0-9]{6}Z-`)

// Reencrypt writes to out a streamed backup whose every object is opened with ids and encrypted
// again to recipients, in the same order under the same names: what a backup taken elsewhere, for
// other keys, becomes to be one of this operator's. Neither the archive nor an object is ever
// whole in memory: each object is encrypted into a spool file of spoolDir (its size goes before
// it in the tar), its plaintext never written. Its last object's name is returned (the release's).
// Anything but a whole tar of age objects is refused.
func Reencrypt(archive io.Reader, ids []age.Identity, to []age.Recipient, out io.Writer, spoolDir string) (string, error) {
	tr := tar.NewReader(archive)
	tw := tar.NewWriter(out)
	last := ""
	for {
		h, err := tr.Next()
		if err == io.EOF {
			break
		}
		if err != nil {
			return "", fmt.Errorf("not a whole archive: %w", err)
		}
		if h.Typeflag != tar.TypeReg {
			return "", fmt.Errorf("%s is not an object (a tar entry of type %q)", h.Name, h.Typeflag)
		}
		if err := reencryptOne(tr, tw, h, ids, to, spoolDir); err != nil {
			return "", err
		}
		last = h.Name
	}
	if last == "" {
		return "", fmt.Errorf("no object in it")
	}
	return last, tw.Close()
}

// reencryptOne is one object of Reencrypt: h's body from tr, opened and encrypted again, written
// to tw under h.
func reencryptOne(tr io.Reader, tw *tar.Writer, h *tar.Header, ids []age.Identity, to []age.Recipient, spoolDir string) error {
	br := bufio.NewReader(tr)
	if !operator.IsAgeStream(br) {
		return fmt.Errorf("%s is no age file", h.Name)
	}
	plain, err := operator.Decrypt(br, ids)
	if err != nil {
		return fmt.Errorf("%s does not open with the identity given: %w", h.Name, err)
	}
	sealed, err := spool.New(spoolDir)
	if err != nil {
		return err
	}
	defer sealed.Close()
	w, err := age.Encrypt(sealed, to...)
	if err != nil {
		return err
	}
	if _, err := io.Copy(w, plain); err != nil {
		var ew *spool.WriteError
		if errors.As(err, &ew) {
			return err
		}
		return fmt.Errorf("%s does not open with the identity given: %w", h.Name, err)
	}
	if err := w.Close(); err != nil {
		return err
	}
	nh := *h // the entry as it was, its size the new object's
	nh.Size = sealed.Size()
	if err := tw.WriteHeader(&nh); err != nil {
		return err
	}
	_, err = io.Copy(tw, sealed.Reader())
	return err
}
