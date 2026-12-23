package s3store

import (
	"context"
	"errors"
	"fmt"
	"github.com/nicolasvlachos/nvl-media/media/database/memory"
	"io"
	"net/http"
	"strings"
	"testing"
	"time"

	"github.com/aws/aws-sdk-go-v2/aws"
	"github.com/aws/aws-sdk-go-v2/service/s3"
	"github.com/aws/smithy-go"
	"github.com/nicolasvlachos/nvl-media/media"
)

// Use the SDK's default checksum behavior and retry strategy. All responses
// are synthetic, in process, unauthenticated, and use an invalid fixture host.
func TestSDKResponses(t *testing.T) {
	for _, v := range []struct {
		name   string
		status int
		body   string
		want   error
	}{
		{"ok", 200, "", nil},
		{"xml-existing", 412, "<Error><Code>PreconditionFailed</Code></Error>", media.ErrObjectExists},
		{"xml-concurrent", 409, "<Error><Code>ConditionalRequestConflict</Code></Error>", media.ErrWriteConflict},
		{"no-xml-existing", 412, "", media.ErrObjectExists},
		{"no-xml-concurrent", 409, "", media.ErrWriteConflict},
		{"minimal-existing", 412, "<Error/>", media.ErrObjectExists},
		{"minimal-concurrent", 409, "<Error/>", media.ErrWriteConflict},
		{"retry-then-created", 200, "", nil},
		{"retry-then-existing", 412, "<Error><Code>PreconditionFailed</Code></Error>", media.ErrObjectExists},
	} {
		t.Run(v.name, func(t *testing.T) {
			calls := 0
			retry := strings.HasPrefix(v.name, "retry-")
			client := s3.New(s3.Options{Region: "us-east-1", UsePathStyle: true, BaseEndpoint: aws.String("https://media.invalid"), Credentials: aws.AnonymousCredentials{}, HTTPClient: sdkTransport(func(req *http.Request) (*http.Response, error) {
				calls++
				raw, err := io.ReadAll(req.Body)
				if err != nil || !strings.Contains(string(raw), "content") || req.Header.Get("If-None-Match") != "*" || req.Method != "PUT" {
					t.Fatal("SDK did not replay the conditional body")
				}
				status, body := v.status, v.body
				if retry && calls == 1 {
					status = 503
					body = "<Error><Code>ServiceUnavailable</Code></Error>"
				}
				h := http.Header{}
				if body != "" {
					h.Set("Content-Type", "application/xml")
				}
				return &http.Response{StatusCode: status, Status: fmt.Sprintf("%d %s", status, http.StatusText(status)), Header: h, ContentLength: int64(len(body)), Body: io.NopCloser(strings.NewReader(body)), Request: req}, nil
			})})
			st, e := New(client, "media-fixture")
			if e != nil {
				t.Fatal(e)
			}
			e = st.Put(context.Background(), "photos/example.png", strings.NewReader("content"), 7, "image/png")
			var api smithy.APIError
			code := ""
			if errors.As(e, &api) {
				code = api.ErrorCode()
			}
			t.Logf("HTTP %d calls=%d SDK code=%q contested=%t", v.status, calls, code, errors.Is(e, media.ErrObjectExists) || errors.Is(e, media.ErrWriteConflict))
			n := 1
			if retry {
				n++
			}
			if calls != n || !errors.Is(e, v.want) {
				t.Fatalf("expected %d attempts and %v, got %d attempts, %v", n, v.want, calls, e)
			}
		})
	}
}

func TestSDKCleanup(t *testing.T) {
	for _, tc := range []struct {
		name   string
		status int
		body   string
	}{
		{"modeled", 409, "<Error><Code>ConditionalRequestConflict</Code></Error>"},
		{"bare", 409, ""}, {"generic", 409, "<Error><Code>Conflict</Code></Error>"}, {"existing", 412, ""},
	} {
		t.Run(tc.name, func(t *testing.T) {
			now := time.Now()
			var path string
			deletes := 0
			client := s3.New(s3.Options{Region: "us-east-1", UsePathStyle: true, BaseEndpoint: aws.String("https://media.invalid"), Credentials: aws.AnonymousCredentials{}, HTTPClient: sdkTransport(func(req *http.Request) (*http.Response, error) {
				status, body := tc.status, tc.body
				switch req.Method {
				case "PUT":
					path = req.URL.Path
					if req.Header.Get("If-None-Match") != "*" {
						return nil, errors.New("missing conditional write")
					}
					if _, err := io.Copy(io.Discard, req.Body); err != nil {
						return nil, err
					}
				case "DELETE":
					if req.URL.Path != path {
						t.Fatal("cleanup targeted different key")
					}
					deletes++
					status = 204
					body = ""
				default:
					t.Fatalf("unexpected operation %s", req.Method)
				}
				return &http.Response{StatusCode: status, Status: fmt.Sprintf("%d %s", status, http.StatusText(status)), Header: http.Header{}, ContentLength: int64(len(body)), Body: io.NopCloser(strings.NewReader(body)), Request: req}, nil
			})})
			st, e := New(client, "media-fixture")
			if e != nil {
				t.Fatal(e)
			}
			c := context.Background()
			actor := media.Actor{Type: "test", ID: "one"}
			o := media.OwnerRef{Type: "user", ID: "one"}
			svc, e := media.New(media.Config{Repo: memory.New(), Clock: func() time.Time { return now }, StageTTL: time.Minute,
				Auth: media.AuthorizerFunc(func(_ context.Context, a media.Actor, _ media.Action, _ media.Target) error {
					if a != actor {
						return media.ErrForbidden
					}
					return nil
				}),
				Owners: media.OwnerResolverFunc(func(_ context.Context, v media.OwnerRef) error {
					if v != o {
						return media.ErrNotFound
					}
					return nil
				}),
				Scanner: media.ScannerFunc(func(_ context.Context, r io.Reader) error { _, err := io.Copy(io.Discard, r); return err }),
				Disks:   map[string]media.Disk{"private": {Store: st, AllowPrivate: true, PhysicallyPrivate: true}},
				Slots:   map[string][]media.Slot{"user": {{Name: "docs", Disk: "private", Visibility: media.Private, MaxFiles: 1, MaxBytes: 256, MIMEs: []string{"application/pdf"}}}}})
			if e != nil {
				t.Fatal(e)
			}
			_, e = svc.Upload(c, actor, media.UploadInput{Owner: o, Slot: "docs", Filename: "file.pdf", Body: strings.NewReader("%PDF-1.7\nfirst")})
			if e == nil || path == "" {
				t.Fatalf("expected conditional PUT failure, got %v", e)
			}
			now = now.Add(2 * time.Minute)
			rep, e := svc.Reconcile(c, actor, 1)
			if e != nil {
				t.Fatal(e)
			}
			t.Logf("conditional PUT returned %d, SDK DELETE calls=%d removed=%d", tc.status, deletes, rep.Removed)
			if deletes != 0 || rep.Removed != 0 {
				t.Fatal("cleanup attempted deletion after conditional rejection")
			}
		})
	}
}
