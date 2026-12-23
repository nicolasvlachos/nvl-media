// Package r2 provides restricted test disks for the opt-in Cloudflare suite.
package r2

import (
	"bufio"
	"context"
	"crypto/sha256"
	"errors"
	"fmt"
	"io"
	"net/http"
	"os"
	"path"
	"path/filepath"
	"regexp"
	"strings"
	"time"

	"github.com/aws/aws-sdk-go-v2/aws"
	"github.com/aws/aws-sdk-go-v2/service/s3"
	"github.com/aws/smithy-go"
	s3store "github.com/nicolasvlachos/nvl-media/adapters/s3"
	"github.com/nicolasvlachos/nvl-media/media"
)

type limited struct {
	store                                          *s3store.Store
	client                                         *s3.Client
	bucket, prefix, dir, endpoint, publicURL, kind string
}

func (s *limited) Check(ctx context.Context) error { return s.store.Check(ctx) }

var noScope = errors.New("outside isolated test scope")

func newLimited(kind string, pathStyle bool) (*limited, error) {
	// Interpret only simple literal MEDIA_R2 settings. No shell expansion or
	// application boot. Neither errors nor test output include provider URLs.
	cfg := map[string]string{}
	f, e := os.Open(os.Getenv("NVL_TEST_R2_ENV"))
	if e != nil {
		return nil, noScope
	}
	defer f.Close()
	lines := bufio.NewScanner(f)
	for lines.Scan() {
		name, v, ok := strings.Cut(lines.Text(), "=")
		if ok && strings.HasPrefix(name, "MEDIA_R2_") {
			cfg[strings.TrimPrefix(name, "MEDIA_R2_")] = strings.Trim(strings.TrimSpace(v), "'\"")
		}
	}
	if lines.Err() != nil {
		return nil, noScope
	}
	dir := os.Getenv("NVL_R2_LEDGER")
	token := os.Getenv("NVL_R2_TOKEN")
	if !filepath.IsAbs(dir) || !regexp.MustCompile("^[0-9a-f]{32}$").MatchString(token) {
		return nil, noScope
	}
	if v, e := os.ReadFile(filepath.Join(dir, "scope")); e != nil || strings.TrimSpace(string(v)) != token {
		return nil, noScope
	}
	ep := strings.TrimSuffix(cfg["ENDPOINT"], "/")
	pub := strings.TrimSuffix(cfg["URL"], "/")
	if !regexp.MustCompile("^https://[a-f0-9]{32}[.]r2[.]cloudflarestorage[.]com$").MatchString(ep) || ep != "https://"+cfg["ACCOUNT_ID"]+".r2.cloudflarestorage.com" || !regexp.MustCompile("^https://pub-[a-zA-Z0-9]+[.]r2[.]dev$").MatchString(pub) {
		return nil, noScope
	}
	if cfg["REGION"] != "auto" || cfg["ACCESS_KEY_ID"] == "" || cfg["SECRET_ACCESS_KEY"] == "" || cfg["USE_PATH_STYLE_ENDPOINT"] != "false" {
		return nil, noScope
	}
	b1, b2 := cfg["BUCKET_NAME"], cfg["PRIVATE_BUCKET_NAME"]
	if b1 != os.Getenv("NVL_TEST_R2_PUBLIC_BUCKET") || b2 != os.Getenv("NVL_TEST_R2_PRIVATE_BUCKET") || b1 == b2 {
		return nil, noScope
	}
	for _, b := range []string{b1, b2} {
		if !regexp.MustCompile("^[a-z0-9-]*test[a-z0-9-]*$").MatchString(b) {
			return nil, noScope
		}
	}
	b := b1
	if kind == "priv" || kind == "parts" {
		b = b2
		pub = ""
	} else if kind != "pub" {
		return nil, noScope
	}
	access, secret := cfg["ACCESS_KEY_ID"], cfg["SECRET_ACCESS_KEY"]
	client := s3.New(s3.Options{BaseEndpoint: &ep, Region: "auto", UsePathStyle: pathStyle, HTTPClient: webClient(),
		Credentials: aws.CredentialsProviderFunc(func(context.Context) (aws.Credentials, error) {
			return aws.Credentials{AccessKeyID: access, SecretAccessKey: secret}, nil
		})})
	st, e := s3store.New(client, b)
	if e != nil {
		return nil, noScope
	}
	return &limited{st, client, b, "nvl-media-tests/" + token + "/" + kind, dir, ep, pub, kind}, nil
}

func webClient() *http.Client {
	return &http.Client{Timeout: 35 * time.Second, CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }}
}

func (s *limited) allowed(k string) bool {
	return strings.HasPrefix(k, s.prefix+"/") && path.Clean(k) == k && !strings.ContainsAny(k, "\r\n\\")
}

func (s *limited) receipt(k string) string {
	return filepath.Join(s.dir, fmt.Sprintf("created-%x", sha256.Sum256([]byte(k))))
}

func (s *limited) Put(c context.Context, k string, r io.Reader, n int64, m string) error {
	if !s.allowed(k) || n < 0 || n > 16<<20 {
		return noScope
	}
	if e := s.store.Put(c, k, r, n, m); e != nil {
		return e
	}
	return os.WriteFile(s.receipt(k), []byte(k), 0600)
}

func (s *limited) Open(c context.Context, k string) (io.ReadCloser, error) {
	if !s.allowed(k) {
		return nil, noScope
	}
	return s.store.Open(c, k)
}

func (s *limited) Delete(c context.Context, k string) error {
	if !s.allowed(k) {
		return noScope
	}
	v, e := os.ReadFile(s.receipt(k))
	if e != nil || string(v) != k {
		return noScope
	}
	return s.store.Delete(c, k)
}

func (s *limited) PresignGet(c context.Context, k string, d time.Duration) (string, error) {
	if !s.allowed(k) || s.kind == "parts" || d > time.Minute {
		return "", noScope
	}
	return s.store.PresignGet(c, k, d)
}

func (s *limited) objects(c context.Context) ([]string, error) {
	p := s.prefix + "/"
	out, e := s.client.ListObjectsV2(c, &s3.ListObjectsV2Input{Bucket: &s.bucket, Prefix: &p, MaxKeys: aws.Int32(200)})
	if e != nil {
		return nil, e
	}
	if aws.ToBool(out.IsTruncated) {
		return nil, noScope
	}
	var ks []string
	for _, o := range out.Contents {
		k := aws.ToString(o.Key)
		if !s.allowed(k) {
			return nil, noScope
		}
		ks = append(ks, k)
	}
	return ks, nil
}

func safeErr(e error) string {
	if e == nil {
		return "ok"
	}
	var api smithy.APIError
	if errors.As(e, &api) && regexp.MustCompile("^[A-Za-z0-9_]{1,48}$").MatchString(api.ErrorCode()) {
		return api.ErrorCode()
	}
	var status interface{ HTTPStatusCode() int }
	if errors.As(e, &status) {
		return fmt.Sprintf("status-%d", status.HTTPStatusCode())
	}
	if errors.Is(e, noScope) {
		return "out-of-scope"
	}
	if errors.Is(e, context.DeadlineExceeded) {
		return "timeout"
	}
	return fmt.Sprintf("%T", e)
}

// Disks builds the test host disks under an isolated run prefix.
func Disks() (map[string]media.Disk, error) {
	out := map[string]media.Disk{}
	for _, kind := range []string{"pub", "priv", "parts"} {
		st, e := newLimited(kind, false)
		if e != nil {
			return nil, e
		}
		out[kind] = media.Disk{Store: st, Prefix: st.prefix, AllowPublic: kind == "pub", AllowAnonymousRead: kind == "pub", AllowPrivate: kind != "pub", PhysicallyPrivate: kind != "pub"}
	}
	return out, nil
}
