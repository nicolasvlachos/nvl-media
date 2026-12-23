package s3store

import (
	"bytes"
	"context"
	"crypto/sha256"
	"errors"
	"fmt"
	"io"
	"os"
	"strconv"
	"testing"
	"time"

	"github.com/aws/aws-sdk-go-v2/aws"
	"github.com/aws/aws-sdk-go-v2/service/s3"
	"github.com/nicolasvlachos/nvl-media/media"
	"github.com/nicolasvlachos/nvl-media/media/database/memory"
	"github.com/nicolasvlachos/nvl-media/media/scanner"
)

func TestLiveService(t *testing.T) {
	port := os.Getenv("NVL_TEST_RUSTFS_PORT")
	addr := os.Getenv("NVL_TEST_CLAMD")
	if port == "" || addr == "" {
		t.Skip("needs both loopback fixtures")
	}
	if _, e := strconv.ParseUint(port, 10, 16); e != nil {
		t.Fatal(e)
	}
	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Minute)
	defer cancel()
	ep := "http://127.0.0.1:" + port
	client := s3.New(s3.Options{BaseEndpoint: &ep, UsePathStyle: true, Region: "us-east-1", ResponseChecksumValidation: aws.ResponseChecksumValidationWhenSupported,
		Credentials: aws.CredentialsProviderFunc(func(context.Context) (aws.Credentials, error) {
			return aws.Credentials{AccessKeyID: "mediafixture", SecretAccessKey: os.Getenv("NVL_TEST_RUSTFS_KEY")}, nil
		})})
	bucket := fmt.Sprintf("nvl-live-%d", time.Now().UnixNano())
	_, err := client.CreateBucket(ctx, &s3.CreateBucketInput{Bucket: &bucket})
	if err != nil {
		t.Fatal(err)
	}
	defer func() {
		if _, e := client.DeleteBucket(ctx, &s3.DeleteBucketInput{Bucket: &bucket}); e != nil {
			t.Error(e)
		}
	}()
	store, err := New(client, bucket)
	if err != nil {
		t.Fatal(err)
	}
	for i, k := range []string{"a b", "a+b", "a%20b", "a#b", "a?b", "café", "cafe\u0301", "Ελλάδα", "東京/文書", "nested/2026/12"} {
		t.Run(fmt.Sprintf("key-%d", i), func(t *testing.T) {
			key := "files/" + k + ".pdf"
			buf := []byte("%PDF-1.6 " + k)
			if e := store.Put(ctx, key, bytes.NewReader(buf), int64(len(buf)), "application/pdf"); e != nil {
				t.Fatal(e)
			}
			defer func() {
				if e := store.Delete(ctx, key); e != nil {
					t.Error(e)
				}
			}()
			if e := store.Put(ctx, key, bytes.NewReader([]byte("X")), 1, "text/plain"); !errors.Is(e, media.ErrObjectExists) {
				t.Fatal("exclusive create", e)
			}
			body, e := store.Open(ctx, key)
			if e != nil {
				t.Fatal(e)
			}
			got, e := io.ReadAll(body)
			if err := errors.Join(e, body.Close()); err != nil || !bytes.Equal(got, buf) {
				t.Fatal("round trip", err)
			}
		})
	}
	actor := media.Actor{Type: "user", ID: "test"}
	owner := media.OwnerRef{Type: "user", ID: "test"}
	svc, e := media.New(media.Config{Repo: memory.New(), StagingDisk: "private",
		Auth: media.AuthorizerFunc(func(_ context.Context, a media.Actor, _ media.Action, _ media.Target) error {
			if a != actor {
				return media.ErrForbidden
			}
			return nil
		}),
		Owners: media.OwnerResolverFunc(func(_ context.Context, o media.OwnerRef) error {
			if o != owner {
				return media.ErrNotFound
			}
			return nil
		}),
		Scanner: scanner.ClamAV{Network: "tcp", Address: addr, MaxBytes: 4 << 20},
		Disks:   map[string]media.Disk{"private": {Store: store, AllowPrivate: true, PhysicallyPrivate: true}},
		Slots:   map[string][]media.Slot{"user": {{Name: "docs", Disk: "private", Visibility: media.Private, MaxFiles: 5, MaxBytes: 4 << 20, MIMEs: []string{"application/pdf"}}}}})
	if e != nil {
		t.Fatal(e)
	}
	digest := func(b []byte) string { return fmt.Sprintf("%x", sha256.Sum256(b)) }
	for _, mode := range []string{"direct", "multipart"} {
		for _, size := range []int{65535, 65536, 65537, 131072, 131073} {
			for _, pin := range []bool{false, true} {
				t.Run(fmt.Sprintf("%s/bytes-%d/pinned-%t", mode, size, pin), func(t *testing.T) {
					original := bytes.Repeat([]byte("a"), size)
					copy(original, "%PDF-1.6 original")
					changed := []byte("%PDF-1.6 replacement")
					var result media.UploadResult
					placement := media.Placement{PinRevision: pin}
					if mode == "direct" {
						result, e = svc.UploadAndAttach(ctx, actor, media.UploadInput{Owner: owner, Slot: "docs", Filename: "file.pdf", Body: bytes.NewReader(original)}, placement)
					} else {
						u, err := svc.BeginMultipart(ctx, actor, media.BeginUpload{Owner: owner, Slot: "docs", Filename: "file.pdf", Size: int64(size), PartSize: 65536, TTL: time.Hour, SHA256: digest(original)})
						if err != nil {
							t.Fatal(err)
						}
						for j := (size - 1) / 65536; j >= 0; j-- {
							part := original[j*65536 : min(size, (j+1)*65536)]
							if _, err := svc.PutPart(ctx, actor, u.ID, j+1, digest(part), bytes.NewReader(part)); err != nil {
								t.Fatal(err)
							}
						}
						result, e = svc.CompleteMultipart(ctx, actor, u.ID, &placement)
					}
					if e != nil {
						t.Fatal(e)
					}
					id := result.Asset.ID
					att := result.Attachment.ID
					if _, e := svc.ReplaceSource(ctx, actor, media.ReplaceInput{AssetID: id, ExpectedRevision: 1, Body: bytes.NewReader(changed), Filename: "second.pdf"}); e != nil {
						t.Fatal(e)
					}
					d, e := svc.OpenDownload(ctx, actor, media.DownloadRequest{Owner: owner, Slot: "docs", AttachmentID: att})
					if e != nil {
						t.Fatal(e)
					}
					got, e := io.ReadAll(d.Body)
					if e = errors.Join(e, d.Body.Close()); e != nil {
						t.Fatal(e)
					}
					expected := changed
					if pin {
						expected = original
					}
					if !bytes.Equal(got, expected) {
						t.Fatal("wrong original after replacement")
					}
					if e := svc.DeleteUnused(ctx, actor, id); !errors.Is(e, media.ErrInUse) {
						t.Fatal("in use", e)
					}
					if e := svc.Detach(ctx, actor, owner, "docs", att); e != nil {
						t.Fatal(e)
					}
					if e := svc.DeleteUnused(ctx, actor, id); e != nil {
						t.Fatal(e)
					}
					w, e := svc.RunNext(ctx, actor)
					if e != nil || !w.Found || w.Job.State != media.JobSucceeded {
						t.Fatal("purge", w.Job.State, e)
					}
					if r, e := svc.Reconcile(ctx, actor, 100); e != nil || r.Failed != 0 {
						t.Fatal("reconcile", r, e)
					}
					ls, e := client.ListObjectsV2(ctx, &s3.ListObjectsV2Input{Bucket: &bucket})
					if e != nil || len(ls.Contents) != 0 {
						t.Fatal("bucket not empty after purge", e)
					}
				})
			}
		}
	}
}
