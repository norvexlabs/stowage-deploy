package store

import (
	"bufio"
	"bytes"
	"context"
	"crypto/rand"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"strconv"
	"strings"
	"sync"
	"testing"
)

// fakeS3 is a bucket over HTTP: PUT and GET of whole objects, DELETE, multipart uploads (begun,
// parts, completed, listed, aborted), aws-chunked bodies read.
type fakeS3 struct {
	mu      sync.Mutex
	objs    map[string][]byte
	uploads map[string]map[int][]byte // by upload id: its parts
	keys    map[string]string         // upload id → key
	n       int
}

func (f *fakeS3) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	f.mu.Lock()
	defer f.mu.Unlock()
	q := r.URL.Query()
	id := q.Get("uploadId")
	switch {
	case r.Method == http.MethodPost && q.Has("uploads"):
		f.n++
		id = "u" + strconv.Itoa(f.n)
		f.uploads[id], f.keys[id] = map[int][]byte{}, r.URL.Path
		fmt.Fprintf(w, `<InitiateMultipartUploadResult><Bucket>bucket</Bucket><Key>%s</Key><UploadId>%s</UploadId></InitiateMultipartUploadResult>`, r.URL.Path, id)
		return
	case r.Method == http.MethodPut && id != "":
		body, err := readBody(r)
		if err != nil || f.uploads[id] == nil {
			http.Error(w, "no upload", http.StatusBadRequest)
			return
		}
		n, _ := strconv.Atoi(q.Get("partNumber"))
		f.uploads[id][n] = body
		w.Header().Set("ETag", `"p`+strconv.Itoa(n)+`"`)
		return
	case r.Method == http.MethodPost && id != "":
		var all []byte
		for i := 1; i <= len(f.uploads[id]); i++ {
			all = append(all, f.uploads[id][i]...)
		}
		f.objs[f.keys[id]] = all
		delete(f.uploads, id)
		fmt.Fprintf(w, `<CompleteMultipartUploadResult><Bucket>bucket</Bucket><Key>%s</Key><ETag>"x"</ETag></CompleteMultipartUploadResult>`, f.keys[id])
		return
	case r.Method == http.MethodDelete && id != "":
		delete(f.uploads, id)
		w.WriteHeader(http.StatusNoContent)
		return
	case r.Method == http.MethodGet && q.Has("uploads"):
		var b strings.Builder
		b.WriteString(`<ListMultipartUploadsResult><Bucket>bucket</Bucket><IsTruncated>false</IsTruncated>`)
		for id, key := range f.keys {
			if _, open := f.uploads[id]; open && strings.TrimPrefix(key, "/bucket/") == q.Get("prefix") {
				fmt.Fprintf(&b, `<Upload><Key>%s</Key><UploadId>%s</UploadId><Initiated>2026-12-07T00:00:00.000Z</Initiated></Upload>`, q.Get("prefix"), id)
			}
		}
		b.WriteString(`</ListMultipartUploadsResult>`)
		io.WriteString(w, b.String())
		return
	}
	switch r.Method {
	case http.MethodPut:
		body, err := readBody(r)
		if err != nil {
			http.Error(w, err.Error(), http.StatusBadRequest)
			return
		}
		f.objs[r.URL.Path] = body
		w.Header().Set("ETag", `"0"`)
	case http.MethodGet, http.MethodHead:
		b, ok := f.objs[r.URL.Path]
		if !ok {
			w.Header().Set("Content-Type", "application/xml")
			w.WriteHeader(http.StatusNotFound)
			io.WriteString(w, `<?xml version="1.0" encoding="UTF-8"?><Error><Code>NoSuchKey</Code><Message>no</Message></Error>`)
			return
		}
		w.Header().Set("Content-Length", strconv.Itoa(len(b)))
		w.Header().Set("ETag", `"0"`)
		w.Header().Set("Last-Modified", "Mon, 07 Dec 2026 00:00:00 GMT")
		if r.Method == http.MethodGet {
			w.Write(b)
		}
	case http.MethodDelete:
		delete(f.objs, r.URL.Path)
		w.WriteHeader(http.StatusNoContent)
	default:
		http.Error(w, "unsupported", http.StatusNotImplemented)
	}
}

// readBody is a PUT's object: its body, or its aws-chunked chunks' data.
func readBody(r *http.Request) ([]byte, error) {
	if !strings.HasPrefix(r.Header.Get("X-Amz-Content-Sha256"), "STREAMING-") {
		return io.ReadAll(r.Body)
	}
	br := bufio.NewReader(r.Body)
	var out bytes.Buffer
	for {
		line, err := br.ReadString('\n')
		if err != nil {
			return nil, err
		}
		h, _, _ := strings.Cut(strings.TrimSpace(line), ";")
		n, err := strconv.ParseInt(h, 16, 64)
		if err != nil {
			return nil, err
		}
		if n == 0 {
			return out.Bytes(), nil
		}
		if _, err := io.CopyN(&out, br, n); err != nil {
			return nil, err
		}
		if _, err := br.Discard(2); err != nil {
			return nil, err
		}
	}
}

// An S3 store streams: PutFrom uploads a spool-like reader (an io.ReaderAt minio reads at its own
// offsets) whole, in one request or in parts past 16 MiB, GetTo copies it back, a missing key is
// ErrNotFound; an upload interrupted half way leaves no part.
func TestAnS3StoreStreams(t *testing.T) {
	t.Parallel()
	f := &fakeS3{objs: map[string][]byte{}, uploads: map[string]map[int][]byte{}, keys: map[string]string{}}
	srv := httptest.NewServer(f)
	defer srv.Close()
	s, err := NewS3(srv.URL, "us-east-1", "bucket", "AKIA", "secret")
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
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.n != 2 { // the big upload's and the cut one's: in parts, not in one request
		t.Fatalf("%d multipart uploads begun, not 2", f.n)
	}
	if len(f.uploads) != 0 {
		t.Fatalf("an interrupted upload left %d unfinished", len(f.uploads))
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
