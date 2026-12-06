package fake

import (
	"bytes"
	"context"
	"errors"
	"io"
	"strings"
	"testing"

	"github.com/norvexlabs/stowage-deploy/internal/remote"
)

type brokenReader struct{ n int }

func (b *brokenReader) Read(p []byte) (int, error) {
	if b.n == 0 {
		return 0, errors.New("disk died")
	}
	b.n--
	return copy(p, "part"), nil
}

type failWriter struct{}

func (failWriter) Write([]byte) (int, error) { return 0, errors.New("disk full") }

// A backup from ArchiveFrom is streamed to the writer; its reader's failure is the backup's exit 1,
// the writer's a local error; without Info the fake refuses; a restore's stream is recorded.
func TestStreamCopiesArchiveFrom(t *testing.T) {
	t.Parallel()
	f := New()
	b := f.Add("192.0.2.20", "alpha")
	b.Info = []byte(`{"object":"alpha-full.age"}`)
	b.ArchiveFrom = func() io.Reader { return strings.NewReader("ARCHIVE") }
	tg := remote.Target{Address: "192.0.2.20", HostKey: "x ssh-ed25519 AAAA"}
	const cmd = "sudo alpha-stow backup run --output - --json"
	var out bytes.Buffer
	r, err := f.Stream(context.Background(), tg, cmd, nil, &out)
	if err != nil || r.Code != 0 || out.String() != "ARCHIVE" || !strings.Contains(r.Stderr, "alpha-full.age") {
		t.Fatalf("%+v %v %q", r, err, out.String())
	}
	if r, err := f.Run(context.Background(), tg, cmd, nil); err != nil || string(r.Stdout) != "ARCHIVE" {
		t.Fatalf("run: %+v %v", r, err)
	}
	if _, err := f.Stream(context.Background(), tg, cmd, nil, failWriter{}); err == nil || !strings.Contains(err.Error(), "disk full") {
		t.Fatalf("writer: %v", err)
	}
	b.ArchiveFrom = func() io.Reader { return &brokenReader{n: 2} }
	if r, err := f.Stream(context.Background(), tg, cmd, nil, io.Discard); err != nil || r.Code != 1 || r.Stderr != "backup run: disk died" {
		t.Fatalf("reader: %+v %v", r, err)
	}
	if r, err := f.Run(context.Background(), tg, cmd, nil); err != nil || r.Code != 1 || r.Stderr != "backup run: disk died" {
		t.Fatalf("run reader: %+v %v", r, err)
	}
	b.Info = nil
	if r, err := f.Stream(context.Background(), tg, cmd, nil, io.Discard); err != nil || r.Code != 1 || !strings.Contains(r.Stderr, "without Info") {
		t.Fatalf("no info: %+v %v", r, err)
	}
	if r, err := f.Stream(context.Background(), tg, "sudo alpha-stow restore --input -", strings.NewReader("BACK"), io.Discard); err != nil || r.Code != 0 ||
		len(b.Restored) != 1 || string(b.Restored[0]) != "BACK" || string(f.Calls[len(f.Calls)-1].Stdin) != "BACK" {
		t.Fatalf("restore: %+v %v %q", r, err, b.Restored)
	}
}
