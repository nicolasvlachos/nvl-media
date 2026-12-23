// Package s3store implements the media.Store contract using AWS SDK for Go v2.
// Its client may target AWS S3 or Cloudflare R2.
package s3store

import (
	"context"
	"errors"
	"fmt"
	"io"
	"reflect"
	"strings"
	"time"

	"github.com/aws/aws-sdk-go-v2/aws/signer/v4"
	"github.com/aws/aws-sdk-go-v2/service/s3"
	"github.com/aws/smithy-go"
	"github.com/nicolasvlachos/nvl-media/media"
)

type Client interface {
	PutObject(context.Context, *s3.PutObjectInput, ...func(*s3.Options)) (*s3.PutObjectOutput, error)
	GetObject(context.Context, *s3.GetObjectInput, ...func(*s3.Options)) (*s3.GetObjectOutput, error)
	DeleteObject(context.Context, *s3.DeleteObjectInput, ...func(*s3.Options)) (*s3.DeleteObjectOutput, error)
}

type Store struct {
	client    Client
	bucket    string
	presigner PresignClient
}

func New(client Client, bucket string) (*Store, error) {
	if nilLike(client) || strings.TrimSpace(bucket) == "" || strings.TrimSpace(bucket) != bucket {
		return nil, fmt.Errorf("%w: S3 client and bucket required", media.ErrInvalid)
	}
	store := &Store{client: client, bucket: bucket}
	if c, ok := client.(*s3.Client); ok {
		store.presigner = s3.NewPresignClient(c)
	}
	return store, nil
}

// Check verifies bucket access without reading, listing or writing any objects.
// Clients lacking HeadBucket cannot demonstrate readiness.
func (s *Store) Check(ctx context.Context) error {
	client, ok := s.client.(interface {
		HeadBucket(context.Context, *s3.HeadBucketInput, ...func(*s3.Options)) (*s3.HeadBucketOutput, error)
	})
	if !ok {
		return errors.New("S3 readiness: HeadBucket unavailable")
	}
	out, err := client.HeadBucket(ctx, &s3.HeadBucketInput{Bucket: &s.bucket})
	if err != nil || out == nil {
		if ctx.Err() != nil {
			return ctx.Err()
		}
		return errors.New("S3 readiness: HeadBucket failed")
	}
	return nil
}

var _ media.StorageChecker = (*Store)(nil)
var _ media.Store = (*Store)(nil)
var _ Client = (*s3.Client)(nil)

func nilLike(v any) bool {
	if v == nil {
		return true
	}
	r := reflect.ValueOf(v)
	switch r.Kind() {
	case reflect.Pointer, reflect.Interface, reflect.Map, reflect.Slice, reflect.Chan, reflect.Func:
		return r.IsNil()
	}
	return false
}
func (s *Store) Put(ctx context.Context, key string, body io.Reader, size int64, mime string) error {
	if key == "" || nilLike(body) || size < 0 {
		return media.ErrInvalid
	}
	noneMatch := "*"
	_, err := s.client.PutObject(ctx, &s3.PutObjectInput{Bucket: &s.bucket, Key: &key, Body: body, ContentLength: &size, ContentType: &mime, IfNoneMatch: &noneMatch})
	var api smithy.APIError
	if errors.As(err, &api) {
		switch api.ErrorCode() {
		case "PreconditionFailed":
			return errors.Join(media.ErrObjectExists, err)
		case "ConditionalRequestConflict":
			// Do not replay a possibly consumed reader or reuse a contested key.
			return errors.Join(media.ErrWriteConflict, err)
		}
	}
	// Some compatible endpoints omit the modeled XML error code.
	var response interface{ HTTPStatusCode() int }
	if errors.As(err, &response) {
		switch response.HTTPStatusCode() {
		case 409:
			return errors.Join(media.ErrWriteConflict, err)
		case 412:
			return errors.Join(media.ErrObjectExists, err)
		}
	}
	return err
}
func (s *Store) Open(ctx context.Context, key string) (io.ReadCloser, error) {
	if key == "" {
		return nil, media.ErrInvalid
	}
	out, err := s.client.GetObject(ctx, &s3.GetObjectInput{Bucket: &s.bucket, Key: &key})
	if err != nil {
		if out != nil && !nilLike(out.Body) {
			_ = out.Body.Close()
		}
		var api smithy.APIError
		if errors.As(err, &api) && (api.ErrorCode() == "NoSuchKey" || api.ErrorCode() == "NotFound") {
			return nil, errors.Join(media.ErrNotFound, err)
		}
		return nil, err
	}
	if out == nil || nilLike(out.Body) {
		return nil, fmt.Errorf("S3 adapter returned no body")
	}
	return out.Body, nil
}
func (s *Store) Delete(ctx context.Context, key string) error {
	if key == "" {
		return media.ErrInvalid
	}
	_, err := s.client.DeleteObject(ctx, &s3.DeleteObjectInput{Bucket: &s.bucket, Key: &key})
	var api smithy.APIError
	if errors.As(err, &api) && (api.ErrorCode() == "NoSuchKey" || api.ErrorCode() == "NotFound") {
		return nil
	}
	return err
}

type PresignClient interface {
	PresignGetObject(context.Context, *s3.GetObjectInput, ...func(*s3.PresignOptions)) (*v4.PresignedHTTPRequest, error)
}

func (s *Store) PresignGet(ctx context.Context, key string, ttl time.Duration) (string, error) {
	if key == "" || nilLike(s.presigner) || ttl < time.Second || ttl > time.Hour {
		return "", media.ErrInvalid
	}
	out, e := s.presigner.PresignGetObject(ctx, &s3.GetObjectInput{Bucket: &s.bucket, Key: &key}, func(o *s3.PresignOptions) { o.Expires = ttl })
	if e != nil {
		return "", e
	}
	if out == nil || out.URL == "" {
		return "", media.ErrInvalid
	}
	return out.URL, nil
}

var _ media.ProviderSigner = (*Store)(nil)
