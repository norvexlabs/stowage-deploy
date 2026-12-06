package spool

import (
	"bytes"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"io"
	"os"
	"path/filepath"
	"testing"
)

// A spool file has no name from the start: its directory (made 0700, or made so) is empty while
// it holds data, and it reads back what was written, counted and hashed, by each reader.
func TestASpoolFileHasNoName(t *testing.T) {
	t.Parallel()
	dir := filepath.Join(t.TempDir(), "spool")
	if err := os.MkdirAll(dir, 0o755); err != nil {
		t.Fatal(err)
	}
	f, err := New(dir)
	if err != nil {
		t.Fatal(err)
	}
	defer f.Close()
	f.Write([]byte("hello "))
	f.Write([]byte("world"))
	if e, _ := os.ReadDir(dir); len(e) != 0 {
		t.Fatalf("%d names in the spool", len(e))
	}
	if st, _ := os.Stat(dir); st.Mode().Perm() != 0o700 {
		t.Fatalf("spool directory %v", st.Mode())
	}
	b, _ := io.ReadAll(f.Reader())
	s := sha256.Sum256([]byte("hello world"))
	if string(b) != "hello world" || f.Size() != 11 || f.SHA256() != hex.EncodeToString(s[:]) {
		t.Fatalf("%q %d %s", b, f.Size(), f.SHA256())
	}
	if b2, _ := io.ReadAll(f.Reader()); !bytes.Equal(b, b2) {
		t.Fatal("a second reader differs")
	}
}

// A write that fails is a WriteError: this machine's, told from the data's.
func TestAFailedWriteIsTheSpools(t *testing.T) {
	t.Parallel()
	f, err := New(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	f.Close()
	_, err = f.Write([]byte("x"))
	var we *WriteError
	if !errors.As(err, &we) {
		t.Fatalf("%T %v", err, err)
	}
}
