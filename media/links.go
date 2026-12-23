package media

import (
	"context"
	"crypto/hmac"
	"crypto/sha256"
	"encoding/base64"
	"encoding/json"
	"net/url"
	"path"
	"strings"
	"time"
)

// LinkSigner produces revision- and owner-bound application bearer grants.
// Each process must share the same secret. Rotate it to revoke all grants.
type LinkSigner struct {
	service    *Service
	secret     []byte
	endpoint   string
	maximumTTL time.Duration
}

type linkClaims struct {
	Request  DownloadRequest `json:"request"`
	Revision Revision        `json:"revision"`
	KeyHash  string          `json:"key_hash"`
	Expires  int64           `json:"expires"`
	// Existing grants contain only whole Unix seconds.
	ExpiresNS int `json:"expires_ns,omitempty"`
}

func NewLinkSigner(s *Service, secret []byte, endpoint string, maximumTTL time.Duration) (*LinkSigner, error) {
	u, e := url.Parse(endpoint)
	if s == nil || len(secret) < 32 || len(secret) > 256 || e != nil || u.User != nil || u.Opaque != "" || u.Host != "" && u.Scheme != "https" || u.Host == "" && !strings.HasPrefix(endpoint, "/") || strings.HasPrefix(endpoint, "//") || u.ForceQuery || u.RawQuery != "" || u.Fragment != "" || u.Path == "" || path.Clean(u.Path) != u.Path || strings.ContainsAny(u.Path, "\\") || maximumTTL < time.Second || maximumTTL > time.Hour {
		return nil, ErrInvalid
	}
	return &LinkSigner{s, append([]byte(nil), secret...), endpoint, maximumTTL}, nil
}

// BoundTo prevents accidentally mounting a signer for another service.
func (l *LinkSigner) BoundTo(s *Service) bool { return l != nil && l.service == s }

func (l *LinkSigner) tag(payload string) string {
	h := hmac.New(sha256.New, l.secret)
	h.Write([]byte("nvl-media-link-v1."))
	h.Write([]byte(payload))
	return base64.RawURLEncoding.EncodeToString(h.Sum(nil))
}

func keyHash(r resolvedDownload) string {
	h := sha256.Sum256([]byte(r.version.Disk + "\x00" + r.key))
	return base64.RawURLEncoding.EncodeToString(h[:])
}

func (l *LinkSigner) Issue(ctx context.Context, actor Actor, in DownloadRequest, ttl time.Duration) (string, error) {
	r, e := l.service.resolveDownload(ctx, &actor, in)
	if e != nil {
		return "", e
	}
	if ttl < time.Second || ttl > l.maximumTTL || ttl > r.disk.maxTTL() {
		return "", ErrInvalid
	}
	if e = l.service.allow(ctx, actor, SignAction, Target{Owner: in.Owner, Slot: in.Slot, Asset: &r.current, Attachment: r.attachment}); e != nil {
		return "", e
	}
	deadline := l.service.now().Add(ttl)
	claims := linkClaims{Request: r.request, Revision: r.version.Revision, KeyHash: keyHash(r), Expires: deadline.Unix(), ExpiresNS: deadline.Nanosecond()}
	b, e := json.Marshal(claims)
	if e != nil {
		return "", e
	}
	payload := base64.RawURLEncoding.EncodeToString(b)
	u, _ := url.Parse(l.endpoint)
	q := u.Query()
	q.Set("grant", payload+"."+l.tag(payload))
	u.RawQuery = q.Encode()
	return u.String(), nil
}

// Open verifies the grant and reloads current canonical scope, visibility,
// revision and exact object. No authorization fallback to another variation.
func (l *LinkSigner) Open(ctx context.Context, grant string) (Download, error) {
	if len(grant) > 8192 {
		return Download{}, ErrForbidden
	}
	p, tag, ok := strings.Cut(grant, ".")
	if !ok || !hmac.Equal([]byte(tag), []byte(l.tag(p))) {
		return Download{}, ErrForbidden
	}
	b, e := base64.RawURLEncoding.DecodeString(p)
	if e != nil {
		return Download{}, ErrForbidden
	}
	var claims linkClaims
	if e = json.Unmarshal(b, &claims); e != nil || claims.ExpiresNS < 0 || claims.ExpiresNS >= 1e9 {
		return Download{}, ErrForbidden
	}
	if !l.service.now().Before(time.Unix(claims.Expires, int64(claims.ExpiresNS))) {
		return Download{}, ErrForbidden
	}
	r, e := l.service.resolveDownload(ctx, nil, claims.Request)
	if e != nil {
		return Download{}, e
	}
	if r.request != claims.Request || r.version.Revision != claims.Revision || keyHash(r) != claims.KeyHash {
		return Download{}, ErrStale
	}
	return openResolved(ctx, r)
}
