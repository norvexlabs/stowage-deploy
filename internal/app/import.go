package app

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"strconv"
	"strings"

	"filippo.io/age"

	"github.com/norvexlabs/stowage-deploy/internal/backup"
	"github.com/norvexlabs/stowage-deploy/internal/model"
	"github.com/norvexlabs/stowage-deploy/internal/operator"
	"github.com/norvexlabs/stowage-deploy/internal/spool"
	"github.com/norvexlabs/stowage-deploy/internal/store"
	"github.com/norvexlabs/stowage-deploy/internal/ui"
)

// ImportBox is one box's backup taken elsewhere: its unit's state, its name, the archive (what
// `<short>-stow backup run --output -` writes) and its secrets export (`secrets export -o -`).
type ImportBox struct {
	Ref     model.Ref
	Box     string
	Archive string
	Export  string
}

// ImportOpts is what backup import is given.
type ImportOpts struct {
	// Stack is the stack's name (none: the one stack of stacks/).
	Stack string
	// Identity is the age identity file that opens the archives' objects and the exports.
	Identity string
	Boxes    []ImportBox
}

// ParseImportBox reads <unit>[.<name>]/<box>=<archive>,<export> (split at the last comma).
func ParseImportBox(s string) (ImportBox, error) {
	where, files, ok := strings.Cut(s, "=")
	ref, box, ok2 := strings.Cut(where, "/")
	i := strings.LastIndex(files, ",") // an export's path holds no comma; an archive's may
	ok3 := i >= 0
	archive, export := files, ""
	if ok3 {
		archive, export = files[:i], files[i+1:]
	}
	if !ok || !ok2 || !ok3 || archive == "" || export == "" {
		return ImportBox{}, fmt.Errorf("--box %q: <unit>[.<name>]/<box>=<archive>,<export>", s)
	}
	r, err := model.ParseRef(ref)
	if err != nil {
		return ImportBox{}, fmt.Errorf("--box %q: %w", s, err)
	}
	return ImportBox{Ref: r, Box: box, Archive: archive, Export: export}, nil
}

// Import makes a set of a deployment that does not exist from backups taken elsewhere: each
// archive's objects opened with the identity given and encrypted again to the backup identity and
// AGE_RECIPIENTS, its release read from its last object's name and required to be its product's
// pin; each export opened with the same identity, required to be an export, and sealed for
// AGE_RECIPIENTS; the set's time claimed, set.json written last. It returns the set's time
// (create --from-set takes it).
func (a *App) Import(ctx context.Context, slug string, o ImportOpts) (_ string, err error) {
	release, err := a.takeLock(ctx, slug, "backup import")
	if err != nil {
		return "", err
	}
	defer release()
	if _, err := a.Record(ctx, slug); err == nil {
		return "", fmt.Errorf("%s exists: its own backups are its sets (an import makes the set of a deployment to make)", slug)
	} else if !strings.Contains(err.Error(), "no deployment") {
		return "", err
	}
	if len(o.Boxes) == 0 {
		return "", fmt.Errorf("no --box to import")
	}
	stackName := o.Stack
	if stackName == "" {
		if stackName, err = a.onlyStack(); err != nil {
			return "", err
		}
	}
	stack, err := a.Stack(stackName)
	if err != nil {
		return "", err
	}
	raw, err := os.ReadFile(a.argPath(o.Identity))
	if err != nil {
		return "", fmt.Errorf("--identity: %w", err)
	}
	ids, err := age.ParseIdentities(bytes.NewReader(raw))
	if err != nil {
		return "", fmt.Errorf("--identity %s: %w", o.Identity, err)
	}
	a.warnClassic()
	to, _, err := a.keys().BackupRecipients(ctx)
	if err != nil {
		return "", err
	}
	ops := to[1:] // AGE_RECIPIENTS': what an export is sealed for
	type imported struct {
		archive *spool.File
		export  []byte
	}
	set := &backup.Set{Format: model.RecordFormat, Units: map[string]*backup.Unit{}}
	data := map[string]map[string]*imported{}
	defer func() {
		for _, u := range data {
			for _, d := range u {
				d.archive.Close()
			}
		}
	}()
	for _, ib := range o.Boxes {
		k := ib.Ref.String()
		su, ok := stack.Units[ib.Ref.Unit]
		switch {
		case !ok:
			return "", fmt.Errorf("--box %s/%s: stack %s has no unit %s", k, ib.Box, stackName, ib.Ref.Unit)
		case su.Repeated != (ib.Ref.Name != ""):
			return "", fmt.Errorf("--box %s/%s: an instance's name goes with a repeated unit alone (stack %s)", k, ib.Box, stackName)
		}
		u := set.Units[k]
		if u == nil {
			pin, err := model.ReadPin(a.Home, su.Product)
			if err != nil {
				return "", err
			}
			u = &backup.Unit{Product: su.Product, Pin: pin, Boxes: map[string]*backup.Box{}}
			set.Units[k] = u
			data[k] = map[string]*imported{}
		}
		if _, ok := u.Pin.Installers[ib.Box]; !ok {
			return "", fmt.Errorf("--box %s/%s: %s has no box %s", k, ib.Box, su.Product, ib.Box)
		}
		if u.Boxes[ib.Box] != nil {
			return "", fmt.Errorf("--box %s/%s: given twice", k, ib.Box)
		}
		// Read from its file and written again to a spool file, hashed as it is written: never
		// whole in memory.
		in, err := os.Open(a.argPath(ib.Archive))
		if err != nil {
			return "", fmt.Errorf("--box %s/%s: %w", k, ib.Box, err)
		}
		out, err := spool.New(spool.Dir(a.Cache))
		if err != nil {
			in.Close()
			return "", err
		}
		data[k][ib.Box] = &imported{archive: out}
		last, err := backup.Reencrypt(bufio.NewReader(in), ids, to, out, spool.Dir(a.Cache))
		in.Close()
		if err != nil {
			return "", fmt.Errorf("--box %s/%s: %s: %w", k, ib.Box, ib.Archive, err)
		}
		v, rev, ok := backup.Release(last)
		if !ok {
			return "", fmt.Errorf("--box %s/%s: %s: its last object, %s, names no release (<name>-<profile>-<time>-<version>-r<revision>.pgdump.age or .manifest.age): not a backup run's archive", k, ib.Box, ib.Archive, last)
		}
		if v != u.Pin.Version || rev != u.Pin.Revision {
			return "", fmt.Errorf("--box %s/%s: the backup was taken at %s; %s is pinned at %s: a box is made again at its backup's release (stowage-deploy pin %s %s)", k, ib.Box, releaseName(v, rev), su.Product, releaseName(u.Pin.Version, u.Pin.Revision), su.Product, v)
		}
		sealed, err := os.ReadFile(a.argPath(ib.Export))
		if err != nil {
			return "", fmt.Errorf("--box %s/%s: %w", k, ib.Box, err)
		}
		if !operator.IsAge(sealed) {
			return "", fmt.Errorf("--box %s/%s: %s is no age file (secrets export -o - --recipient …)", k, ib.Box, ib.Export)
		}
		plain, err := operator.Open(sealed, ids)
		if err != nil {
			return "", fmt.Errorf("--box %s/%s: %s does not open with the identity given: %w", k, ib.Box, ib.Export, err)
		}
		if !backup.IsExport(plain) {
			return "", fmt.Errorf("--box %s/%s: %s carries no export: true: it is no secrets export", k, ib.Box, ib.Export)
		}
		export, err := operator.Seal(plain, ops)
		if err != nil {
			return "", err
		}
		u.Boxes[ib.Box] = &backup.Box{Object: last, SHA256: out.SHA256(), Release: v}
		data[k][ib.Box].export = export
	}
	t := backup.NewTime()
	if err := a.Store.PutNew(ctx, a.Layout.Claim(slug, t), []byte(t)); errors.Is(err, store.ErrExists) {
		return "", fmt.Errorf("a set of %s was begun this second (%s): run it again", slug, t)
	} else if err != nil {
		return "", err
	}
	var wrote []string // the objects this run stored
	defer func() {
		if err != nil { // what this run stored is no set: removed, and the second free again
			err = a.unstore(ctx, err, wrote, a.Layout.Claim(slug, t))
		}
	}()
	set.Time = t
	for _, k := range sortedNames(data) {
		for _, name := range sortedNames(data[k]) {
			arc := data[k][name].archive
			bk, ek := a.Layout.Backup(slug, t, k, name), a.Layout.Export(slug, t, k, name)
			wrote = append(wrote, bk, ek)
			if err := a.Store.PutFrom(ctx, bk, arc.Reader(), arc.Size()); err != nil {
				return "", err
			}
			if err := a.Store.Put(ctx, ek, data[k][name].export); err != nil {
				return "", err
			}
		}
	}
	js, _ := json.MarshalIndent(set, "", "  ")
	wrote = append(wrote, a.Layout.Set(slug, t))
	if err := a.Store.Put(ctx, a.Layout.Set(slug, t), js); err != nil {
		return "", err
	}
	ui.Ok("%s: set %s imported: stowage-deploy create %s --stack %s --from-set %s", slug, t, slug, stackName, t)
	return t, nil
}

// releaseName is a release as messages name it: <version>-r<revision>.
func releaseName(v string, rev int) string { return v + "-r" + strconv.Itoa(rev) }
