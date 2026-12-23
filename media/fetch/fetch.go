// Package fetch downloads user-supplied URLs without giving users access to
// the server's own network.
package fetch

import (
	"context"
	"errors"
	"fmt"
	"io"
	"mime"
	"net"
	"net/http"
	"net/netip"
	"net/url"
	"path"
	"slices"
	"strings"
	"syscall"
	"time"

	"github.com/nicolasvlachos/nvl-media/media"
)

type Options struct {
	// Timeout covers the whole download. It defaults to one minute.
	Timeout time.Duration
	// Hosts limits downloads to these names. An entry such as ".example.com"
	// also allows subdomains. Empty allows every public host.
	Hosts []string
	// AllowHTTP permits unencrypted downloads on port 80.
	AllowHTTP bool
	// AllowAddress replaces the rule that only public addresses on the
	// standard port are reachable. It sees the address of every connection.
	AllowAddress func(netip.AddrPort) bool
}

// Client implements media.Fetcher. It ignores proxy settings, because a proxy
// would hide the real destination from the address check.
type Client struct {
	options Options
	http    *http.Client
}

var _ media.Fetcher = (*Client)(nil)

const maxRedirects = 3

var errBlocked = fmt.Errorf("%w: address is not allowed", media.ErrForbidden)

func New(o Options) (*Client, error) {
	if o.Timeout == 0 {
		o.Timeout = time.Minute
	}
	if o.Timeout < 0 || o.Timeout > time.Hour {
		return nil, media.ErrInvalid
	}
	o.Hosts = slices.Clone(o.Hosts)
	for i, h := range o.Hosts {
		h = strings.ToLower(h)
		if strings.Trim(h, ".") == "" || strings.ContainsAny(h, ":/@ ") {
			return nil, fmt.Errorf("%w: host %q", media.ErrInvalid, h)
		}
		o.Hosts[i] = h
	}
	c := &Client{options: o}
	// Checking the address that is actually dialled also covers DNS answers
	// that change between a lookup and the connection.
	dialer := &net.Dialer{Timeout: 10 * time.Second, Control: func(_, address string, _ syscall.RawConn) error {
		ap, err := netip.ParseAddrPort(address)
		if err != nil || !c.reachable(netip.AddrPortFrom(ap.Addr().Unmap(), ap.Port())) {
			return errBlocked
		}
		return nil
	}}
	c.http = &http.Client{
		Transport: &http.Transport{
			DialContext: dialer.DialContext, DisableKeepAlives: true, DisableCompression: true,
			TLSHandshakeTimeout: 10 * time.Second, ResponseHeaderTimeout: 30 * time.Second, MaxResponseHeaderBytes: 64 << 10,
		},
		CheckRedirect: func(r *http.Request, via []*http.Request) error {
			// The previous URL can contain a secret signature.
			r.Header.Del("Referer")
			if len(via) > maxRedirects {
				return errors.New("too many redirects")
			}
			return c.check(r.URL)
		},
	}
	return c, nil
}

func (c *Client) check(u *url.URL) error {
	host := strings.TrimSuffix(strings.ToLower(u.Hostname()), ".")
	if host == "" || u.User != nil || u.Opaque != "" || u.Scheme != "https" && (u.Scheme != "http" || !c.options.AllowHTTP) {
		return fmt.Errorf("%w: URL is not allowed", media.ErrForbidden)
	}
	if port := u.Port(); c.options.AllowAddress == nil && port != "" && port != map[string]string{"https": "443", "http": "80"}[u.Scheme] {
		return errBlocked
	}
	if len(c.options.Hosts) > 0 && !slices.ContainsFunc(c.options.Hosts, func(h string) bool {
		return host == strings.TrimPrefix(h, ".") || strings.HasPrefix(h, ".") && strings.HasSuffix(host, h)
	}) {
		return fmt.Errorf("%w: host is not allowed", media.ErrForbidden)
	}
	return nil
}

func (c *Client) reachable(ap netip.AddrPort) bool {
	if c.options.AllowAddress != nil {
		return c.options.AllowAddress(ap)
	}
	return Public(ap.Addr()) && (ap.Port() == 443 || ap.Port() == 80 && c.options.AllowHTTP)
}

var (
	globalIPv6 = netip.MustParsePrefix("2000::/3")
	reserved   = []netip.Prefix{
		netip.MustParsePrefix("0.0.0.0/8"), netip.MustParsePrefix("100.64.0.0/10"), netip.MustParsePrefix("192.0.0.0/24"),
		netip.MustParsePrefix("192.0.2.0/24"), netip.MustParsePrefix("192.88.99.0/24"), netip.MustParsePrefix("198.18.0.0/15"),
		netip.MustParsePrefix("198.51.100.0/24"), netip.MustParsePrefix("203.0.113.0/24"), netip.MustParsePrefix("240.0.0.0/4"),
		// Azure serves its internal platform endpoint on a public address.
		netip.MustParsePrefix("168.63.129.16/32"),
		// These IPv6 ranges can carry an embedded IPv4 destination or are not routed.
		netip.MustParsePrefix("2001::/23"), netip.MustParsePrefix("2001:db8::/32"), netip.MustParsePrefix("2002::/16"), netip.MustParsePrefix("3fff::/20"),
	}
)

// Public reports whether an address belongs to the public internet. Loopback,
// private, link-local, cloud metadata and reserved ranges do not.
func Public(ip netip.Addr) bool {
	ip = ip.Unmap()
	if !ip.IsValid() || ip.Zone() != "" || !ip.IsGlobalUnicast() || ip.IsPrivate() || ip.Is6() && !globalIPv6.Contains(ip) {
		return false
	}
	return !slices.ContainsFunc(reserved, func(p netip.Prefix) bool { return p.Contains(ip) })
}

// Fetch never includes the URL in an error, because it can contain a secret.
func (c *Client) Fetch(ctx context.Context, raw string) (media.RemoteFile, error) {
	u, err := url.Parse(raw)
	if err != nil {
		return media.RemoteFile{}, fmt.Errorf("%w: URL", media.ErrInvalid)
	}
	if err = c.check(u); err != nil {
		return media.RemoteFile{}, err
	}
	work, cancel := context.WithTimeout(ctx, c.options.Timeout)
	r, err := http.NewRequestWithContext(work, http.MethodGet, u.String(), nil)
	if err != nil {
		cancel()
		return media.RemoteFile{}, fmt.Errorf("%w: URL", media.ErrInvalid)
	}
	r.Header.Set("User-Agent", "nvl-media")
	r.Header.Set("Accept", "*/*")
	resp, err := c.http.Do(r)
	if err != nil {
		cancel()
		return media.RemoteFile{}, failure(ctx, err)
	}
	encoding := resp.Header.Get("Content-Encoding")
	if resp.StatusCode != http.StatusOK || encoding != "" && !strings.EqualFold(encoding, "identity") {
		_ = resp.Body.Close()
		cancel()
		return media.RemoteFile{}, fmt.Errorf("%w: unexpected response, status %d", media.ErrFetch, resp.StatusCode)
	}
	return media.RemoteFile{Body: &body{ctx, resp.Body, cancel}, Filename: filename(resp), Size: max(0, resp.ContentLength)}, nil
}

func failure(ctx context.Context, err error) error {
	switch {
	case ctx.Err() != nil:
		return ctx.Err()
	case errors.Is(err, media.ErrForbidden):
		return errBlocked
	case errors.Is(err, context.DeadlineExceeded):
		return fmt.Errorf("%w: timed out", media.ErrFetch)
	}
	return fmt.Errorf("%w: connection failed", media.ErrFetch)
}

func filename(resp *http.Response) string {
	if _, params, err := mime.ParseMediaType(resp.Header.Get("Content-Disposition")); err == nil && params["filename"] != "" {
		return path.Base(strings.ReplaceAll(params["filename"], `\`, "/"))
	}
	return path.Base(resp.Request.URL.Path)
}

type body struct {
	ctx context.Context
	io.ReadCloser
	cancel context.CancelFunc
}

func (b *body) Read(p []byte) (int, error) {
	n, err := b.ReadCloser.Read(p)
	if err != nil && err != io.EOF {
		err = failure(b.ctx, err)
	}
	return n, err
}
func (b *body) Close() error {
	defer b.cancel()
	return b.ReadCloser.Close()
}
