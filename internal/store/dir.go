package store

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"path/filepath"
	"sort"
	"strings"
)

// Dir is a store over a directory of this machine (STATE_STORE=local): a key is a file under
// Root, 0600 in 0700 directories. A write is whole (a temporary file beside the key, renamed);
// PutNew creates its key only if no other writer did (a hard link, which fails on an existing
// name). Files whose name starts with a dot are never keys: the temporary files, and OpenTofu's
// local backend's lock.
type Dir struct {
	Root string
}

func (d *Dir) Describe() string { return "dir://" + d.Root }

func (d *Dir) path(key string) (string, error) {
	p := filepath.FromSlash(key)
	if key == "" || filepath.Clean(p) != p || !filepath.IsLocal(p) || strings.HasPrefix(filepath.Base(p), ".") {
		return "", fmt.Errorf("%q: not a key", key)
	}
	return filepath.Join(d.Root, p), nil
}

func (d *Dir) Get(_ context.Context, key string) ([]byte, error) {
	p, err := d.path(key)
	if err != nil {
		return nil, err
	}
	b, err := os.ReadFile(p)
	if errors.Is(err, os.ErrNotExist) {
		return nil, fmt.Errorf("%s: %w", key, ErrNotFound)
	}
	return b, err
}

// temp writes r to a temporary file beside p and returns its name and the bytes written.
func temp(p string, r io.Reader) (string, int64, error) {
	if err := os.MkdirAll(filepath.Dir(p), 0o700); err != nil {
		return "", 0, err
	}
	f, err := os.CreateTemp(filepath.Dir(p), "."+filepath.Base(p)+".*")
	if err != nil {
		return "", 0, err
	}
	n, err := io.Copy(f, r)
	if err != nil {
		f.Close()
		os.Remove(f.Name())
		return "", 0, err
	}
	if err := f.Close(); err != nil {
		os.Remove(f.Name())
		return "", 0, err
	}
	return f.Name(), n, nil
}

func (d *Dir) Put(_ context.Context, key string, data []byte) error {
	p, err := d.path(key)
	if err != nil {
		return err
	}
	t, _, err := temp(p, bytes.NewReader(data))
	if err != nil {
		return err
	}
	if err := os.Rename(t, p); err != nil {
		os.Remove(t)
		return err
	}
	return nil
}

// GetTo copies key's file into w.
func (d *Dir) GetTo(_ context.Context, key string, w io.Writer) error {
	p, err := d.path(key)
	if err != nil {
		return err
	}
	f, err := os.Open(p)
	if errors.Is(err, os.ErrNotExist) {
		return fmt.Errorf("%s: %w", key, ErrNotFound)
	}
	if err != nil {
		return err
	}
	defer f.Close()
	if _, err := io.Copy(w, f); err != nil {
		return fmt.Errorf("%s: %w", key, err)
	}
	return nil
}

// PutFrom writes r to a temporary file, renamed to key only when it held exactly size bytes.
func (d *Dir) PutFrom(_ context.Context, key string, r io.Reader, size int64) error {
	p, err := d.path(key)
	if err != nil {
		return err
	}
	t, n, err := temp(p, io.LimitReader(r, size+1))
	if err != nil {
		return fmt.Errorf("%s: %w", key, err)
	}
	if n != size {
		os.Remove(t)
		return fmt.Errorf("%s: its reader held %s bytes, not %d", key, held(n, size), size)
	}
	if err := os.Rename(t, p); err != nil {
		os.Remove(t)
		return err
	}
	return nil
}

// held names the bytes a reader gave out of the size+1 read: more than size when it reached it.
func held(n, size int64) string {
	if n > size {
		return fmt.Sprintf("more than %d", size)
	}
	return fmt.Sprint(n)
}

func (d *Dir) PutNew(_ context.Context, key string, data []byte) error {
	p, err := d.path(key)
	if err != nil {
		return err
	}
	t, _, err := temp(p, bytes.NewReader(data))
	if err != nil {
		return err
	}
	defer os.Remove(t)
	if err := os.Link(t, p); err != nil {
		if errors.Is(err, fs.ErrExist) {
			return fmt.Errorf("%s: %w", key, ErrExists)
		}
		return err
	}
	return nil
}

func (d *Dir) Delete(_ context.Context, key string) error {
	p, err := d.path(key)
	if err != nil {
		return err
	}
	if err := os.Remove(p); err != nil && !errors.Is(err, os.ErrNotExist) {
		return err
	}
	return nil
}

// Purge is Delete: a directory keeps no versions.
func (d *Dir) Purge(ctx context.Context, key string) error { return d.Delete(ctx, key) }

func (d *Dir) List(_ context.Context, prefix string) ([]string, error) {
	var keys []string
	err := filepath.WalkDir(d.Root, func(p string, e fs.DirEntry, err error) error {
		if errors.Is(err, os.ErrNotExist) && p == d.Root {
			return nil
		}
		if err != nil || e.IsDir() || strings.HasPrefix(e.Name(), ".") {
			return err
		}
		rel, err := filepath.Rel(d.Root, p)
		if err != nil {
			return err
		}
		if k := filepath.ToSlash(rel); strings.HasPrefix(k, prefix) {
			keys = append(keys, k)
		}
		return nil
	})
	sort.Strings(keys)
	return keys, err
}
