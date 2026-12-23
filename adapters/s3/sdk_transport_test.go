package s3store

import (
	"context"
	"errors"
	"fmt"
	"io"
	"net/http"
	"strings"
	"testing"

	"github.com/aws/aws-sdk-go-v2/aws"
	"github.com/aws/aws-sdk-go-v2/service/s3"
	"github.com/aws/smithy-go"
	"github.com/nicolasvlachos/nvl-media/media"
)

// Exercise the actual SDK serializer and XML response decoder. The transport
// is entirely in process and never makes a network request.
type sdkTransport func(*http.Request) (*http.Response, error)

func (f sdkTransport) Do(r *http.Request) (*http.Response, error) { return f(r) }

func TestSDKContract(t *testing.T) {
	for _, tc := range []struct {
		name, method string
		status       int
		code         string
		want         error
	}{
		{"created", "PUT", 200, "", nil}, {"collision", "PUT", 412, "PreconditionFailed", media.ErrObjectExists}, {"concurrent", "PUT", 409, "ConditionalRequestConflict", media.ErrWriteConflict},
		{"read", "GET", 200, "", nil}, {"missing", "GET", 404, "NoSuchKey", media.ErrNotFound}, {"delete", "DELETE", 204, "", nil}, {"already-absent", "DELETE", 404, "NoSuchKey", nil},
	} {
		t.Run(tc.name, func(t *testing.T) {
			requests := 0
			transport := sdkTransport(func(req *http.Request) (*http.Response, error) {
				requests++
				if req.Method != tc.method || req.URL.Path != "/media-fixture/gallery/logo.png" {
					return nil, fmt.Errorf("unexpected method or key")
				}
				body := ""
				if req.Method == "PUT" {
					data, e := io.ReadAll(req.Body)
					if e != nil {
						return nil, e
					}
					if string(data) != "fixture" || req.Header.Get("If-None-Match") != "*" || req.Header.Get("Content-Type") != "image/png" || req.ContentLength != 7 {
						return nil, fmt.Errorf("exclusive write mismatch, body length=%d", len(data))
					}
				}
				if tc.code != "" {
					body = "<Error><Code>" + tc.code + "</Code><Message>fixture</Message></Error>"
				} else if req.Method == "GET" {
					body = "fixture"
				}
				h := make(http.Header)
				if tc.code != "" {
					h.Set("Content-Type", "application/xml")
				}
				return &http.Response{StatusCode: tc.status, Status: fmt.Sprintf("%d %s", tc.status, http.StatusText(tc.status)), Header: h, ContentLength: int64(len(body)), Body: io.NopCloser(strings.NewReader(body)), Request: req}, nil
			})
			client := s3.New(s3.Options{Region: "us-east-1", UsePathStyle: true, BaseEndpoint: aws.String("https://storage.invalid"), Credentials: aws.AnonymousCredentials{}, HTTPClient: transport, RetryMaxAttempts: 1, RequestChecksumCalculation: aws.RequestChecksumCalculationWhenRequired})
			s, e := New(client, "media-fixture")
			if e != nil {
				t.Fatal(e)
			}
			c := context.Background()
			k := "gallery/logo.png"
			switch tc.method {
			case "PUT":
				e = s.Put(c, k, strings.NewReader("fixture"), 7, "image/png")
			case "GET":
				var reader io.ReadCloser
				reader, e = s.Open(c, k)
				if e == nil {
					defer reader.Close()
					data, err := io.ReadAll(reader)
					if err != nil || string(data) != "fixture" {
						t.Fatal("unexpected body")
					}
				}
			case "DELETE":
				e = s.Delete(c, k)
			}
			if requests != 1 || !errors.Is(e, tc.want) {
				t.Fatalf("requests=%d err=%v want=%v", requests, e, tc.want)
			}
			if e != nil {
				var api smithy.APIError
				if !errors.As(e, &api) || api.ErrorCode() != tc.code {
					t.Fatal("missing service error")
				}
			}
		})
	}
}
