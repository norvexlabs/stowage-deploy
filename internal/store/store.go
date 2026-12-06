// Package store is the object storage a deployment's objects live in (docs/operations.md, "Store"):
// an interface, its S3 implementation (any S3-compatible store: Scaleway, AWS, OVH, MinIO…), an
// in-memory one for tests, and the layout of the keys.
package store

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"net/url"
	"strings"

	"github.com/minio/minio-go/v7"
	"github.com/minio/minio-go/v7/pkg/credentials"
)

// ErrNotFound is an object that does not exist — never a failure to read one.
var ErrNotFound = errors.New("not found")

// ErrExists is a conditional create that found its key taken.
var ErrExists = errors.New("exists already")

// Store is a bucket's objects by key.
type Store interface {
	Get(ctx context.Context, key string) ([]byte, error) // ErrNotFound when absent
	Put(ctx context.Context, key string, data []byte) error
	Delete(ctx context.Context, key string) error
	// PutNew creates key only if it does not exist (ErrExists when it does): one writer wins.
	PutNew(ctx context.Context, key string, data []byte) error
	// GetTo copies key's object into w as it is read, never whole in memory (ErrNotFound when absent).
	GetTo(ctx context.Context, key string, w io.Writer) error
	// PutFrom writes key from r, which holds exactly size bytes: whole, or not at all.
	PutFrom(ctx context.Context, key string, r io.Reader, size int64) error
	// Purge deletes every version of key (a versioned bucket keeps them past a Delete).
	Purge(ctx context.Context, key string) error
	// List is every key under prefix, its pages followed; a listing that fails is an error,
	// never no key.
	List(ctx context.Context, prefix string) ([]string, error)
	// Describe names the store in messages (scheme://bucket).
	Describe() string
}

// S3 is a bucket of an S3-compatible store.
type S3 struct {
	c      *minio.Client
	bucket string
	host   string
}

// NewS3 opens bucket at endpoint (https://host) in region with a static key.
func NewS3(endpoint, region, bucket, accessKey, secretKey string) (*S3, error) {
	u, err := url.Parse(endpoint)
	if err != nil || u.Host == "" {
		return nil, fmt.Errorf("the store's endpoint %q is not a URL", endpoint)
	}
	c, err := minio.New(u.Host, &minio.Options{
		Creds:  credentials.NewStaticV4(accessKey, secretKey, ""),
		Secure: u.Scheme != "http",
		Region: region,
	})
	if err != nil {
		return nil, err
	}
	return &S3{c: c, bucket: bucket, host: u.Host}, nil
}

func (s *S3) Describe() string { return "s3://" + s.bucket + " (" + s.host + ")" }

// notFound is an object that does not exist — never a bucket that does not (NoSuchBucket is a 404
// too, and a wrong bucket or region must be an error, never "no deployment").
func notFound(err error) bool { return minio.ToErrorResponse(err).Code == "NoSuchKey" }

func (s *S3) Get(ctx context.Context, key string) ([]byte, error) {
	o, err := s.c.GetObject(ctx, s.bucket, key, minio.GetObjectOptions{})
	if err != nil {
		return nil, s.wrap(key, err)
	}
	defer o.Close()
	b, err := io.ReadAll(o)
	if err != nil {
		return nil, s.wrap(key, err)
	}
	return b, nil
}

// GetTo wraps a read's error too: the object's absence surfaces on its first read.
func (s *S3) GetTo(ctx context.Context, key string, w io.Writer) error {
	o, err := s.c.GetObject(ctx, s.bucket, key, minio.GetObjectOptions{})
	if err != nil {
		return s.wrap(key, err)
	}
	defer o.Close()
	_, err = io.Copy(w, o)
	return s.wrap(key, err)
}

// contentType is a key's content type: JSON for a .json key, bytes otherwise.
func contentType(key string) string {
	if strings.HasSuffix(key, ".json") {
		return "application/json"
	}
	return "application/octet-stream"
}

func (s *S3) Put(ctx context.Context, key string, data []byte) error {
	_, err := s.c.PutObject(ctx, s.bucket, key, bytes.NewReader(data), int64(len(data)), minio.PutObjectOptions{ContentType: contentType(key)})
	return s.wrap(key, err)
}

// PutFrom uploads size bytes of r (a reader whose size is exact: a spool file's; minio reads an
// io.ReaderAt at its own offsets, in parts past 16 MiB). minio aborts an upload in parts that
// fails, interrupted included (its abort is not cancelled with the run): no part is left.
func (s *S3) PutFrom(ctx context.Context, key string, r io.Reader, size int64) error {
	// minio reads size bytes and no more: a reader holding more is refused before the upload, as
	// Dir and Memory refuse it, rather than stored cut short.
	if ra, ok := r.(io.ReaderAt); ok {
		if n, _ := ra.ReadAt(make([]byte, 1), size); n > 0 {
			return s.wrap(key, fmt.Errorf("its reader holds more than %d bytes", size))
		}
	}
	_, err := s.c.PutObject(ctx, s.bucket, key, r, size, minio.PutObjectOptions{ContentType: contentType(key)})
	return s.wrap(key, err)
}

func (s *S3) PutNew(ctx context.Context, key string, data []byte) error {
	o := minio.PutObjectOptions{ContentType: "application/octet-stream"}
	o.SetMatchETagExcept("*")
	_, err := s.c.PutObject(ctx, s.bucket, key, bytes.NewReader(data), int64(len(data)), o)
	// 412 is the key taken; 409 ConditionalRequestConflict the loser of two conditional writes at once
	// (AWS): the key is taken either way.
	if r := minio.ToErrorResponse(err); r.StatusCode == 412 || r.Code == "PreconditionFailed" || r.Code == "ConditionalRequestConflict" {
		return fmt.Errorf("%s/%s: %w", s.Describe(), key, ErrExists)
	}
	return s.wrap(key, err)
}

func (s *S3) Purge(ctx context.Context, key string) error {
	for o := range s.c.ListObjects(ctx, s.bucket, minio.ListObjectsOptions{Prefix: key, Recursive: true, WithVersions: true}) {
		if o.Err != nil {
			return s.wrap(key, o.Err)
		}
		if o.Key != key {
			continue
		}
		if err := s.c.RemoveObject(ctx, s.bucket, key, minio.RemoveObjectOptions{VersionID: o.VersionID}); err != nil {
			return s.wrap(key, err)
		}
	}
	return nil
}

func (s *S3) Delete(ctx context.Context, key string) error {
	return s.wrap(key, s.c.RemoveObject(ctx, s.bucket, key, minio.RemoveObjectOptions{}))
}

func (s *S3) List(ctx context.Context, prefix string) ([]string, error) {
	var keys []string
	for o := range s.c.ListObjects(ctx, s.bucket, minio.ListObjectsOptions{Prefix: prefix, Recursive: true}) {
		if o.Err != nil {
			return nil, fmt.Errorf("%s: its listing failed (its credentials, its name?): %w", s.Describe(), o.Err)
		}
		keys = append(keys, o.Key)
	}
	return keys, nil
}

// AbortUploads aborts the multipart uploads left incomplete under prefix whose key match accepts
// (an upload a stopped run cut off: its parts are kept, and billed, until aborted; no listing of
// objects shows them). The prefix only narrows the listing: match says which are this caller's.
func (s *S3) AbortUploads(ctx context.Context, prefix string, match func(key string) bool) (int, error) {
	n := 0
	for u := range s.c.ListIncompleteUploads(ctx, s.bucket, prefix, true) {
		if u.Err != nil {
			return n, u.Err
		}
		if !match(u.Key) {
			continue
		}
		if err := s.c.RemoveIncompleteUpload(ctx, s.bucket, u.Key); err != nil {
			return n, err
		}
		n++
	}
	return n, nil
}

func (s *S3) wrap(key string, err error) error {
	if err == nil {
		return nil
	}
	if notFound(err) {
		return fmt.Errorf("%s/%s: %w", s.Describe(), key, ErrNotFound)
	}
	return fmt.Errorf("%s/%s: %w", s.Describe(), key, err)
}
