package store

import (
	"bytes"
	"context"
	"crypto/rand"
	"errors"
	"io"
	"strings"
	"testing"

	"github.com/norvexlabs/stowage-deploy/internal/store/storetest"
)

// An S3 store streams: PutFrom uploads a spool-like reader (an io.ReaderAt minio reads at its own
// offsets) whole, in one request or in parts past 16 MiB, GetTo copies it back, a missing key is
// ErrNotFound; an upload interrupted half way leaves no part.
func TestAnS3StoreStreams(t *testing.T) {
	t.Parallel()
	f := storetest.NewS3(t, "bucket", "AKIA", "secret")
	s, err := NewS3(f.URL, storetest.Region, "bucket", "AKIA", "secret")
	if err != nil {
		t.Fatal(err)
	}
	ctx := context.Background()
	data := make([]byte, 1<<20)
	rand.Read(data)
	if err := s.PutFrom(ctx, "d/backups/t/base.hub.age", io.NewSectionReader(bytes.NewReader(data), 0, int64(len(data))), int64(len(data))); err != nil {
		t.Fatal(err)
	}
	var got bytes.Buffer
	if err := s.GetTo(ctx, "d/backups/t/base.hub.age", &got); err != nil || !bytes.Equal(got.Bytes(), data) {
		t.Fatalf("read back %d bytes, %v", got.Len(), err)
	}
	if err := s.GetTo(ctx, "d/none", io.Discard); !errors.Is(err, ErrNotFound) {
		t.Fatalf("a missing key: %v", err)
	}

	// A reader holding more than size: refused, nothing stored cut short.
	if err := s.PutFrom(ctx, "d/long.age", bytes.NewReader(data), int64(len(data))-1); err == nil || !strings.Contains(err.Error(), "holds more than") {
		t.Fatalf("a reader longer than its size: %v", err)
	}
	if err := s.GetTo(ctx, "d/long.age", io.Discard); !errors.Is(err, ErrNotFound) {
		t.Fatalf("a refused upload stored: %v", err)
	}

	big := make([]byte, 17<<20)
	rand.Read(big)
	if err := s.PutFrom(ctx, "d/big.age", io.NewSectionReader(bytes.NewReader(big), 0, int64(len(big))), int64(len(big))); err != nil {
		t.Fatal(err)
	}
	got.Reset()
	if err := s.GetTo(ctx, "d/big.age", &got); err != nil || !bytes.Equal(got.Bytes(), big) {
		t.Fatalf("in parts: read back %d bytes, %v", got.Len(), err)
	}

	cctx, cancel := context.WithCancel(ctx)
	cut := &cancelAt{r: bytes.NewReader(big), at: 16<<20 + 1, cancel: cancel}
	if err := s.PutFrom(cctx, "d/cut.age", io.NewSectionReader(cut, 0, int64(len(big))), int64(len(big))); err == nil {
		t.Fatal("an interrupted upload succeeded")
	}
	begun, open := f.Uploads()
	if begun != 2 { // the big upload's and the cut one's: in parts, not in one request
		t.Fatalf("%d multipart uploads begun, not 2", begun)
	}
	if open != 0 {
		t.Fatalf("an interrupted upload left %d unfinished", open)
	}
}

// Every request is signed with the key, the secret and the region the store was given: one that is
// another is refused by the store, whichever.
func TestAnS3StoreSignsWithWhatItIsGiven(t *testing.T) {
	t.Parallel()
	for _, c := range []struct{ region, access, secret, code string }{
		{storetest.Region, "AKIA", "secret", ""},
		{"us-east-1", "AKIA", "secret", "AuthorizationHeaderMalformed"},
		{storetest.Region, "OTHER", "secret", "InvalidAccessKeyId"},
		{storetest.Region, "AKIA", "wrong", "SignatureDoesNotMatch"},
	} {
		f := storetest.NewS3(t, "bucket", "AKIA", "secret")
		s, err := NewS3(f.URL, c.region, "bucket", c.access, c.secret)
		if err != nil {
			t.Fatal(err)
		}
		err = s.Put(context.Background(), "d/a b+c", []byte("x"))
		if _, lerr := s.List(context.Background(), "d/"); (err == nil) != (c.code == "") || (lerr == nil) != (c.code == "") {
			t.Errorf("%+v: put %v, list %v", c, err, lerr)
		}
		refused := strings.Join(f.Refused(), " ")
		if (c.code == "" && refused != "") || !strings.Contains(refused, c.code) {
			t.Errorf("%+v: refused %q", c, refused)
		}
	}
}

// cancelAt is r, cancel called at its first read reaching at.
type cancelAt struct {
	r      io.ReaderAt
	at     int64
	cancel func()
}

func (c *cancelAt) ReadAt(p []byte, off int64) (int, error) {
	if off+int64(len(p)) >= c.at {
		c.cancel()
	}
	return c.r.ReadAt(p, off)
}
