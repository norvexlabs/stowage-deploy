// Package storetest is an S3-compatible store for tests alone, over HTTP on this machine: what
// stowage-deploy's store and OpenTofu's S3 backend ask of one. The binary never imports it
// (cmd/stowage-deploy's tests check that).
package storetest

import (
	"bufio"
	"bytes"
	"crypto/hmac"
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"sync"
	"testing"
)

// Region is the region the store is of: no client's default, so one signing for its default is refused.
const Region = "eu-test-1"

// S3 is one bucket over HTTP, opened by one key: a request whose signature (AWS's version 4) is not
// that key's, its secret's and Region's is refused. PUT of whole objects
// (If-None-Match: * honoured), GET, DELETE, listings (its versions': each object's one), multipart
// uploads (begun, parts, completed, listed, aborted), aws-chunked bodies read.
type S3 struct {
	// URL is its endpoint.
	URL string

	bucket, access, secret string

	mu      sync.Mutex
	objs    map[string][]byte
	uploads map[string]map[int][]byte // by upload id: its parts
	keys    map[string]string         // upload id → key
	n       int
	refused []string
}

// NewS3 serves an empty bucket until the test ends, to requests signed with the key access, its
// secret and Region.
func NewS3(t *testing.T, bucket, access, secret string) *S3 {
	f := &S3{bucket: bucket, access: access, secret: secret, objs: map[string][]byte{}, uploads: map[string]map[int][]byte{}, keys: map[string]string{}}
	srv := httptest.NewServer(f)
	t.Cleanup(srv.Close)
	f.URL = srv.URL
	return f
}

// Keys is every object's key, sorted.
func (f *S3) Keys() []string {
	f.mu.Lock()
	defer f.mu.Unlock()
	var out []string
	for p := range f.objs {
		out = append(out, strings.TrimPrefix(p, "/"+f.bucket+"/"))
	}
	slices.Sort(out)
	return out
}

// Refused is the requests refused: another key, secret, region or bucket.
func (f *S3) Refused() []string {
	f.mu.Lock()
	defer f.mu.Unlock()
	return slices.Clone(f.refused)
}

// Uploads is the multipart uploads begun, and those neither completed nor aborted.
func (f *S3) Uploads() (begun, open int) {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.n, len(f.uploads)
}

func fail(w http.ResponseWriter, status int, code string) {
	w.Header().Set("Content-Type", "application/xml")
	w.WriteHeader(status)
	fmt.Fprintf(w, `<?xml version="1.0" encoding="UTF-8"?><Error><Code>%s</Code><Message>%s</Message></Error>`, code, code)
}

// list answers a listing under the query's prefix, whole.
func (f *S3) list(w http.ResponseWriter, prefix string, versions bool) {
	var keys []string
	for p := range f.objs {
		if k := strings.TrimPrefix(p, "/"+f.bucket+"/"); strings.HasPrefix(k, prefix) {
			keys = append(keys, k)
		}
	}
	slices.Sort(keys)
	root, item, extra, count := "ListBucketResult", "Contents", "", fmt.Sprintf("<KeyCount>%d</KeyCount>", len(keys))
	if versions {
		root, item, extra, count = "ListVersionsResult", "Version", "<VersionId>null</VersionId><IsLatest>true</IsLatest>", ""
	}
	w.Header().Set("Content-Type", "application/xml")
	fmt.Fprintf(w, `<?xml version="1.0" encoding="UTF-8"?><%s><Name>%s</Name>%s<IsTruncated>false</IsTruncated>`, root, f.bucket, count)
	for _, k := range keys {
		fmt.Fprintf(w, `<%s><Key>%s</Key>%s<LastModified>2026-12-07T00:00:00.000Z</LastModified><ETag>"0"</ETag><Size>%d</Size></%s>`, item, k, extra, len(f.objs["/"+f.bucket+"/"+k]), item)
	}
	fmt.Fprintf(w, `</%s>`, root)
}

func (f *S3) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if code := f.unsigned(r); code != "" {
		f.refused = append(f.refused, r.Method+" "+r.URL.Path+": "+code)
		fail(w, http.StatusForbidden, code)
		return
	}
	if r.URL.Path != "/"+f.bucket && !strings.HasPrefix(r.URL.Path, "/"+f.bucket+"/") {
		f.refused = append(f.refused, r.Method+" "+r.URL.Path+": NoSuchBucket")
		fail(w, http.StatusNotFound, "NoSuchBucket")
		return
	}
	q := r.URL.Query()
	id := q.Get("uploadId")
	switch {
	case r.Method == http.MethodPost && q.Has("uploads"):
		f.n++
		id = "u" + strconv.Itoa(f.n)
		f.uploads[id], f.keys[id] = map[int][]byte{}, r.URL.Path
		fmt.Fprintf(w, `<InitiateMultipartUploadResult><Bucket>`+f.bucket+`</Bucket><Key>%s</Key><UploadId>%s</UploadId></InitiateMultipartUploadResult>`, r.URL.Path, id)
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
		fmt.Fprintf(w, `<CompleteMultipartUploadResult><Bucket>`+f.bucket+`</Bucket><Key>%s</Key><ETag>"x"</ETag></CompleteMultipartUploadResult>`, f.keys[id])
		return
	case r.Method == http.MethodDelete && id != "":
		delete(f.uploads, id)
		w.WriteHeader(http.StatusNoContent)
		return
	case r.Method == http.MethodGet && q.Has("uploads"):
		var b strings.Builder
		b.WriteString(`<ListMultipartUploadsResult><Bucket>` + f.bucket + `</Bucket><IsTruncated>false</IsTruncated>`)
		for id, key := range f.keys {
			if _, open := f.uploads[id]; open && strings.TrimPrefix(key, "/"+f.bucket+"/") == q.Get("prefix") {
				fmt.Fprintf(&b, `<Upload><Key>%s</Key><UploadId>%s</UploadId><Initiated>2026-12-07T00:00:00.000Z</Initiated></Upload>`, q.Get("prefix"), id)
			}
		}
		b.WriteString(`</ListMultipartUploadsResult>`)
		io.WriteString(w, b.String())
		return
	}
	if r.Method == http.MethodGet && strings.Trim(r.URL.Path, "/") == f.bucket {
		f.list(w, q.Get("prefix"), q.Has("versions"))
		return
	}
	switch r.Method {
	case http.MethodPut:
		if _, taken := f.objs[r.URL.Path]; taken && r.Header.Get("If-None-Match") == "*" {
			fail(w, http.StatusPreconditionFailed, "PreconditionFailed")
			return
		}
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
			fail(w, http.StatusNotFound, "NoSuchKey")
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

var authRe = regexp.MustCompile(`^AWS4-HMAC-SHA256 Credential=([^/]+)/([0-9]{8})/([^/]+)/s3/aws4_request, ?SignedHeaders=([^,]+), ?Signature=([0-9a-f]{64})$`)

// unsigned is the error code of a request not signed with f's key for Region ("": it is). A body's
// own chunk signatures are not checked.
func (f *S3) unsigned(r *http.Request) string {
	m := authRe.FindStringSubmatch(r.Header.Get("Authorization"))
	switch {
	case m == nil:
		return "AccessDenied"
	case m[1] != f.access:
		return "InvalidAccessKeyId"
	case m[3] != Region:
		return "AuthorizationHeaderMalformed"
	}
	day, signed := m[2], m[4]
	var c strings.Builder
	fmt.Fprintf(&c, "%s\n%s\n%s\n", r.Method, r.URL.EscapedPath(), strings.ReplaceAll(r.URL.Query().Encode(), "+", "%20"))
	for _, h := range strings.Split(signed, ";") {
		v := strings.Join(r.Header.Values(h), ",")
		switch h {
		case "host":
			v = r.Host
		case "content-length":
			v = strconv.FormatInt(r.ContentLength, 10)
		}
		fmt.Fprintf(&c, "%s:%s\n", h, strings.Join(strings.Fields(v), " "))
	}
	fmt.Fprintf(&c, "\n%s\n%s", signed, r.Header.Get("X-Amz-Content-Sha256"))
	sum := sha256.Sum256([]byte(c.String()))
	mac := []byte("AWS4" + f.secret)
	for _, s := range []string{day, Region, "s3", "aws4_request",
		"AWS4-HMAC-SHA256\n" + r.Header.Get("X-Amz-Date") + "\n" + day + "/" + Region + "/s3/aws4_request\n" + hex.EncodeToString(sum[:])} {
		h := hmac.New(sha256.New, mac)
		h.Write([]byte(s))
		mac = h.Sum(nil)
	}
	if hex.EncodeToString(mac) != m[5] {
		return "SignatureDoesNotMatch"
	}
	return ""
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
