package s3store

import (
	"context"
	"errors"
	"io"
	"strings"
	"testing"
	"time"

	"github.com/aws/aws-sdk-go-v2/aws/signer/v4"
	"github.com/aws/aws-sdk-go-v2/service/s3"
	"github.com/aws/smithy-go"
	"github.com/nicolasvlachos/nvl-media/media"
)

type fakeClient struct{ put *s3.PutObjectInput }

func (f *fakeClient) PutObject(_ context.Context, i *s3.PutObjectInput, _ ...func(*s3.Options)) (*s3.PutObjectOutput, error) {
	f.put = i
	return &s3.PutObjectOutput{}, nil
}
func (f *fakeClient) GetObject(_ context.Context, _ *s3.GetObjectInput, _ ...func(*s3.Options)) (*s3.GetObjectOutput, error) {
	return &s3.GetObjectOutput{Body: io.NopCloser(strings.NewReader("bytes"))}, nil
}
func (f *fakeClient) DeleteObject(_ context.Context, _ *s3.DeleteObjectInput, _ ...func(*s3.Options)) (*s3.DeleteObjectOutput, error) {
	return &s3.DeleteObjectOutput{}, nil
}
func TestPutUsesExclusiveCondition(t *testing.T) {
	f := &fakeClient{}
	s, err := New(f, "bucket")
	if err != nil {
		t.Fatal(err)
	}
	if err = s.Put(context.Background(), "a/b.txt", strings.NewReader("bytes"), 5, "text/plain"); err != nil {
		t.Fatal(err)
	}
	if f.put.IfNoneMatch == nil || *f.put.IfNoneMatch != "*" || *f.put.ContentLength != 5 || *f.put.Bucket != "bucket" {
		t.Fatalf("incorrect PutObject: %+v", f.put)
	}
}

type errorClient struct {
	fakeClient
	putErr, getErr, deleteErr error
	out                       *s3.GetObjectOutput
}

func (f *errorClient) PutObject(_ context.Context, _ *s3.PutObjectInput, _ ...func(*s3.Options)) (*s3.PutObjectOutput, error) {
	return nil, f.putErr
}
func (f *errorClient) GetObject(_ context.Context, _ *s3.GetObjectInput, _ ...func(*s3.Options)) (*s3.GetObjectOutput, error) {
	return f.out, f.getErr
}
func (f *errorClient) DeleteObject(_ context.Context, _ *s3.DeleteObjectInput, _ ...func(*s3.Options)) (*s3.DeleteObjectOutput, error) {
	return nil, f.deleteErr
}
func TestS3AdapterErrorNormalizationAndReads(t *testing.T) {
	ctx := context.Background()
	if _, err := New((*fakeClient)(nil), "bucket"); !errors.Is(err, media.ErrInvalid) {
		t.Fatalf("typed nil client accepted %v", err)
	}
	if _, err := New(&fakeClient{}, " "); !errors.Is(err, media.ErrInvalid) {
		t.Fatalf("blank bucket accepted %v", err)
	}
	f := &errorClient{}
	store, err := New(f, "bucket")
	if err != nil {
		t.Fatal(err)
	}
	f.putErr = &smithy.GenericAPIError{Code: "PreconditionFailed"}
	if err = store.Put(ctx, "key", strings.NewReader("x"), 1, "text/plain"); !errors.Is(err, media.ErrObjectExists) {
		t.Fatalf("collision %v", err)
	}
	f.putErr = &smithy.GenericAPIError{Code: "AccessDenied"}
	if err = store.Put(ctx, "key", strings.NewReader("x"), 1, "text/plain"); err == nil || errors.Is(err, media.ErrObjectExists) {
		t.Fatalf("access denied misclassified %v", err)
	}
	f.getErr = &smithy.GenericAPIError{Code: "NoSuchKey"}
	if _, err = store.Open(ctx, "key"); !errors.Is(err, media.ErrNotFound) {
		t.Fatalf("not found %v", err)
	}
	f.getErr = nil
	f.out = &s3.GetObjectOutput{Body: io.NopCloser(strings.NewReader("bytes"))}
	r, err := store.Open(ctx, "key")
	if err != nil {
		t.Fatal(err)
	}
	b, err := io.ReadAll(r)
	r.Close()
	if err != nil || string(b) != "bytes" {
		t.Fatalf("object %q %v", b, err)
	}
	f.deleteErr = &smithy.GenericAPIError{Code: "NoSuchKey"}
	if err = store.Delete(ctx, "key"); err != nil {
		t.Fatalf("delete not idempotent %v", err)
	}
	f.deleteErr = errors.New("network failure")
	if err = store.Delete(ctx, "key"); !errors.Is(err, f.deleteErr) {
		t.Fatalf("delete swallowed error %v", err)
	}
	var nilReader *strings.Reader
	if err = store.Put(ctx, "key", nilReader, 1, "text/plain"); !errors.Is(err, media.ErrInvalid) {
		t.Fatalf("typed nil body %v", err)
	}
	if _, err = store.Open(ctx, ""); !errors.Is(err, media.ErrInvalid) {
		t.Fatalf("empty key %v", err)
	}
}

type fakePresigner struct {
	key string
	ttl time.Duration
	url string
	err error
}

func (f *fakePresigner) PresignGetObject(_ context.Context, in *s3.GetObjectInput, fn ...func(*s3.PresignOptions)) (*v4.PresignedHTTPRequest, error) {
	o := s3.PresignOptions{}
	for _, apply := range fn {
		apply(&o)
	}
	f.key = *in.Key
	f.ttl = o.Expires
	return &v4.PresignedHTTPRequest{URL: f.url}, f.err
}
func TestPresignBoundsAndErrors(t *testing.T) {
	store, err := New(&fakeClient{}, "bucket")
	if err != nil {
		t.Fatal(err)
	}
	ctx := context.Background()
	if _, err = store.PresignGet(ctx, "key", time.Minute); !errors.Is(err, media.ErrInvalid) {
		t.Fatalf("unconfigured presigner %v", err)
	}
	f := &fakePresigner{url: "https://fixture.example/signed"}
	store.presigner = f
	if _, err = store.PresignGet(ctx, "key", 2*time.Hour); !errors.Is(err, media.ErrInvalid) {
		t.Fatalf("oversized ttl %v", err)
	}
	link, err := store.PresignGet(ctx, "key", time.Minute)
	if err != nil || link != f.url || f.ttl != time.Minute || f.key != "key" {
		t.Fatalf("presign %q %v", link, err)
	}
	f.err = errors.New("unavailable")
	if _, err = store.PresignGet(ctx, "key", time.Minute); !errors.Is(err, f.err) {
		t.Fatalf("presign failure %v", err)
	}
	f.err = nil
	f.url = ""
	if _, err = store.PresignGet(ctx, "key", time.Minute); !errors.Is(err, media.ErrInvalid) {
		t.Fatalf("empty presign %v", err)
	}
}
