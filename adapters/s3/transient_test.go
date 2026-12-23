package s3store

import (
	"errors"
	"fmt"
	"io"
	"net/http"
	"strings"
	"testing"
	"time"

	"github.com/aws/aws-sdk-go-v2/aws"
	"github.com/aws/aws-sdk-go-v2/aws/retry"
	"github.com/aws/aws-sdk-go-v2/service/s3"
	"github.com/nicolasvlachos/nvl-media/media"
)

// Simulate provider outages below the SDK serializer. There are no live requests.
func TestTransientProviderResponses(t *testing.T) {
	for _, method := range []string{"GET", "PUT", "DELETE"} {
		for _, status := range []int{429, 503} {
			for _, recover := range []bool{false, true} {
				t.Run(fmt.Sprintf("%s/%d/recover-%t", method, status, recover), func(t *testing.T) {
					calls := 0
					client := s3.New(s3.Options{Region: "auto", UsePathStyle: true, BaseEndpoint: aws.String("https://media.invalid"), Credentials: aws.AnonymousCredentials{},
						Retryer: retry.NewStandard(func(o *retry.StandardOptions) {
							o.MaxAttempts = 3
							o.Backoff = retry.BackoffDelayerFunc(func(int, error) (time.Duration, error) { return 0, nil })
						}),
						HTTPClient: sdkTransport(func(req *http.Request) (*http.Response, error) {
							calls++
							if req.Method != method || req.URL.Path != "/media-fixture/one.pdf" {
								t.Fatal("request changed")
							}
							if method == "PUT" {
								b, err := io.ReadAll(req.Body)
								if err != nil || !strings.Contains(string(b), "content") || req.Header.Get("If-None-Match") != "*" {
									t.Fatal("lost conditional write on retry")
								}
							}
							code, body := status, "<Error><Code>SlowDown</Code></Error>"
							if recover && calls == 3 {
								code, body = 200, ""
								switch method {
								case "GET":
									body = "content"
								case "DELETE":
									code = 204
								}
							}
							return &http.Response{Request: req, StatusCode: code, Status: fmt.Sprintf("%d %s", code, http.StatusText(code)), Header: http.Header{}, Body: io.NopCloser(strings.NewReader(body)), ContentLength: int64(len(body))}, nil
						})})
					st, e := New(client, "media-fixture")
					if e != nil {
						t.Fatal(e)
					}
					switch method {
					case "GET":
						var r io.ReadCloser
						r, e = st.Open(t.Context(), "one.pdf")
						if e == nil {
							b, err := io.ReadAll(r)
							closeErr := r.Close()
							if err != nil || closeErr != nil || string(b) != "content" {
								t.Fatal("read retry", err, closeErr)
							}
						}
					case "PUT":
						e = st.Put(t.Context(), "one.pdf", strings.NewReader("content"), 7, "application/pdf")
					case "DELETE":
						e = st.Delete(t.Context(), "one.pdf")
					}
					if calls != 3 || (e == nil) != recover || errors.Is(e, media.ErrNotFound) || errors.Is(e, media.ErrObjectExists) {
						t.Fatal(calls, e)
					}
				})
			}
		}
	}
}

func TestWriteReplyLost(t *testing.T) {
	calls := 0
	client := s3.New(s3.Options{Region: "auto", UsePathStyle: true, BaseEndpoint: aws.String("https://media.invalid"), Credentials: aws.AnonymousCredentials{},
		HTTPClient: sdkTransport(func(req *http.Request) (*http.Response, error) {
			calls++
			b, err := io.ReadAll(req.Body)
			if err != nil || req.Method != "PUT" || req.Header.Get("If-None-Match") != "*" || !strings.Contains(string(b), "content") {
				t.Fatal("lost write condition")
			}
			if calls == 1 {
				return nil, io.ErrUnexpectedEOF
			}
			return &http.Response{Request: req, StatusCode: 412, Status: "412 Precondition Failed", Header: http.Header{}, Body: http.NoBody}, nil
		})})
	st, err := New(client, "media-fixture")
	if err != nil {
		t.Fatal(err)
	}
	err = st.Put(t.Context(), "one.pdf", strings.NewReader("content"), 7, "application/pdf")
	if calls != 2 || !errors.Is(err, media.ErrObjectExists) {
		t.Fatal(calls, err)
	}
}
