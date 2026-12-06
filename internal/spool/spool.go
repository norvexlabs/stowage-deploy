// Package spool is where an archive passes through this machine (a box's backup on its way to the
// store, a set's backups on their way to their boxes, an import's objects encrypted again): a file
// of the operator's cache with no name, so an archive is never whole in memory and nothing of it
// is left on disk however the run ends.
package spool

import (
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"hash"
	"io"
	"os"
	"path/filepath"
)

// File is a temporary file whose name is removed as it is made (0600, in a 0700 directory): the
// run's open descriptor is all that holds it, so the system frees it when the run ends, killed
// or not. What is written is counted and hashed (sha256) as it is written.
type File struct {
	f    *os.File
	size int64
	sum  hash.Hash
}

// New is an empty File in dir.
func New(dir string) (*File, error) {
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return nil, fmt.Errorf("the spool %s: %w", dir, err)
	}
	if err := os.Chmod(dir, 0o700); err != nil {
		return nil, fmt.Errorf("the spool %s: %w", dir, err)
	}
	f, err := os.CreateTemp(dir, ".spool-*")
	if err != nil {
		return nil, fmt.Errorf("the spool %s: %w", dir, err)
	}
	if err := os.Remove(f.Name()); err != nil {
		f.Close()
		os.Remove(f.Name())
		return nil, fmt.Errorf("the spool %s: %w", dir, err)
	}
	return &File{f: f, sum: sha256.New()}, nil
}

// Dir is the spool of the operator's cache.
func Dir(cache string) string { return filepath.Join(cache, "spool") }

// Write appends p.
func (s *File) Write(p []byte) (int, error) {
	n, err := s.f.WriteAt(p, s.size)
	s.size += int64(n)
	s.sum.Write(p[:n])
	if err != nil {
		return n, &WriteError{err}
	}
	return n, nil
}

// WriteError is a write to the spool that failed (a full disk): this machine's failure, never
// the data's.
type WriteError struct{ Err error }

func (e *WriteError) Error() string { return "writing to the spool: " + e.Err.Error() }
func (e *WriteError) Unwrap() error { return e.Err }

// Size is the bytes written.
func (s *File) Size() int64 { return s.size }

// SHA256 is the hex sha256 of what was written.
func (s *File) SHA256() string { return hex.EncodeToString(s.sum.Sum(nil)) }

// Reader reads what was written from its start; each Reader is its own.
func (s *File) Reader() *io.SectionReader { return io.NewSectionReader(s.f, 0, s.size) }

// Close frees the file.
func (s *File) Close() error { return s.f.Close() }
