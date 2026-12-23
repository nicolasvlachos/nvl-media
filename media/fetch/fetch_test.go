package fetch

import (
	"context"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"net/netip"
	"net/url"
	"strings"
	"testing"
	"time"

	"github.com/nicolasvlachos/nvl-media/media"
)

func TestPublicAddresses(t *testing.T) {
	for _, v := range []string{"8.8.8.8", "1.1.1.1", "172.32.0.1", "192.169.0.1", "2606:4700:4700::1111", "::ffff:8.8.8.8"} {
		if !Public(netip.MustParseAddr(v)) {
			t.Error("blocked", v)
		}
	}
	for _, v := range []string{"127.0.0.1", "127.8.8.8", "0.0.0.0", "0.1.2.3", "10.0.0.1", "172.16.0.1", "172.31.255.255", "192.168.1.1", "169.254.169.254", "168.63.129.16", "100.64.0.1",
		"100.127.255.255", "192.0.0.1", "192.0.2.1", "198.18.0.1", "198.19.255.255", "198.51.100.1", "203.0.113.1", "224.0.0.1", "240.0.0.1", "255.255.255.255",
		"::", "::1", "::ffff:127.0.0.1", "::ffff:169.254.169.254", "::127.0.0.1", "fe80::1", "fe80::1%eth0", "fc00::1", "fd00:ec2::254", "ff02::1", "64:ff9b::7f00:1", "64:ff9b:1::1",
		"2001::1", "2001:db8::1", "2002:7f00:1::", "3fff::1", "100::1"} {
		if Public(netip.MustParseAddr(v)) {
			t.Error("allowed", v)
		}
	}
	if Public(netip.Addr{}) {
		t.Error("invalid address allowed")
	}
}

func client(t *testing.T, o Options) *Client {
	t.Helper()
	c, e := New(o)
	if e != nil {
		t.Fatal(e)
	}
	return c
}
func local(netip.AddrPort) bool { return true }

func TestInternalAddressesAreBlocked(t *testing.T) {
	hits := 0
	s := httptest.NewServer(http.HandlerFunc(func(http.ResponseWriter, *http.Request) { hits++ }))
	defer s.Close()
	c := client(t, Options{AllowHTTP: true, Timeout: 5 * time.Second})
	port := s.Listener.Addr().(interface{ String() string }).String()
	port = port[strings.LastIndex(port, ":"):]
	for _, raw := range []string{s.URL, "http://localhost" + port, "http://127.0.0.1", "http://localhost", "http://2130706433", "http://0x7f.1", "http://[::1]", "http://[::ffff:127.0.0.1]",
		"http://169.254.169.254/latest/meta-data", "https://10.0.0.1", "https://8.8.8.8:22", "file:///etc/passwd", "ftp://example.com/a", "https://user:pass@example.com/a", "https:///a", "//example.com/a", "a.png"} {
		if _, e := c.Fetch(context.Background(), raw); e == nil || !errors.Is(e, media.ErrForbidden) && !errors.Is(e, media.ErrFetch) {
			t.Error(raw, e)
		}
	}
	// Even an allowed address check at the URL level still dials through Control.
	c.options.AllowAddress = func(ap netip.AddrPort) bool { return !ap.Addr().IsLoopback() }
	if _, e := c.Fetch(context.Background(), s.URL); !errors.Is(e, media.ErrForbidden) {
		t.Error(e)
	}
	if hits != 0 {
		t.Fatal("internal server was reached", hits)
	}
	if _, e := client(t, Options{}).Fetch(context.Background(), "http://example.com/a"); !errors.Is(e, media.ErrForbidden) {
		t.Error("plain HTTP allowed", e)
	}
}

func TestProxySettingsAreIgnored(t *testing.T) {
	hits := 0
	proxy := httptest.NewServer(http.HandlerFunc(func(http.ResponseWriter, *http.Request) { hits++ }))
	defer proxy.Close()
	t.Setenv("HTTP_PROXY", proxy.URL)
	t.Setenv("HTTPS_PROXY", proxy.URL)
	c := client(t, Options{AllowHTTP: true, Timeout: time.Second, AllowAddress: func(netip.AddrPort) bool { return false }})
	if _, e := c.Fetch(context.Background(), "http://192.0.2.1/a"); !errors.Is(e, media.ErrForbidden) || hits != 0 {
		t.Fatal(e, hits)
	}
}

func TestFetch(t *testing.T) {
	var target string
	var referer []string
	s := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		referer = append(referer, r.Referer())
		switch r.URL.Path {
		case "/named":
			w.Header().Set("Content-Disposition", `attachment; filename="..\\up\\photo.png"`)
			_, _ = io.WriteString(w, "body")
		case "/moved":
			http.Redirect(w, r, target, http.StatusFound)
		case "/loop":
			http.Redirect(w, r, "/loop", http.StatusFound)
		case "/packed":
			w.Header().Set("Content-Encoding", "gzip")
		case "/short":
			w.Header().Set("Content-Length", "100")
			_, _ = io.WriteString(w, "short")
		case "/slow":
			w.(http.Flusher).Flush()
			<-r.Context().Done()
		case "/missing":
			http.NotFound(w, r)
		default:
			_, _ = io.WriteString(w, "body")
		}
	}))
	defer s.Close()
	c := client(t, Options{AllowHTTP: true, AllowAddress: local})
	target = s.URL + "/dir/final.jpg?x=1"
	for path, name := range map[string]string{"/named": "photo.png", "/a/plain.gif": "plain.gif", "/moved?signature=secret": "final.jpg"} {
		f, e := c.Fetch(context.Background(), s.URL+path)
		if e != nil {
			t.Fatal(path, e)
		}
		b, e := io.ReadAll(f.Body)
		if closeErr := f.Body.Close(); e != nil || closeErr != nil || string(b) != "body" || f.Filename != name || f.Size != 4 {
			t.Fatal(path, string(b), f.Filename, f.Size, e, closeErr)
		}
	}
	for _, v := range referer {
		if v != "" {
			t.Fatal("previous URL leaked", v)
		}
	}
	for _, path := range []string{"/missing", "/loop", "/packed"} {
		if _, e := c.Fetch(context.Background(), s.URL+path+"?token=hidden"); !errors.Is(e, media.ErrFetch) || strings.Contains(e.Error(), "hidden") || strings.Contains(e.Error(), "127.0.0.1") {
			t.Error(path, e)
		}
	}
	for _, redirect := range []string{"file:///etc/passwd", "https://user:pass@example.com/"} {
		target = redirect
		if _, e := c.Fetch(context.Background(), s.URL+"/moved"); !errors.Is(e, media.ErrForbidden) {
			t.Error(redirect, e)
		}
	}
	f, e := c.Fetch(context.Background(), s.URL+"/short")
	if e != nil {
		t.Fatal(e)
	}
	if _, e = io.ReadAll(f.Body); !errors.Is(e, media.ErrFetch) {
		t.Fatal("truncated file accepted", e)
	}
	f.Body.Close()
	quick := client(t, Options{AllowHTTP: true, AllowAddress: local, Timeout: 100 * time.Millisecond})
	f, e = quick.Fetch(context.Background(), s.URL+"/slow")
	if e != nil {
		t.Fatal(e)
	}
	if _, e = io.ReadAll(f.Body); !errors.Is(e, media.ErrFetch) || !strings.Contains(e.Error(), "timed out") {
		t.Fatal(e)
	}
	f.Body.Close()
	cancelled, cancel := context.WithCancel(context.Background())
	cancel()
	if _, e = c.Fetch(cancelled, s.URL); !errors.Is(e, context.Canceled) {
		t.Fatal(e)
	}
}

func TestHostList(t *testing.T) {
	c := client(t, Options{Hosts: []string{"Files.example.com", ".cdn.test"}})
	for host, want := range map[string]bool{"files.example.com": true, "FILES.example.com.": true, "a.files.example.com": false, "example.com": false,
		"cdn.test": true, "a.b.cdn.test": true, "evilcdn.test": false, "cdn.test.evil.com": false} {
		if got := c.check(&url.URL{Scheme: "https", Host: host}) == nil; got != want {
			t.Error(host, got)
		}
	}
	for _, o := range []Options{{Timeout: -1}, {Timeout: 2 * time.Hour}, {Hosts: []string{""}}, {Hosts: []string{"https://example.com"}}, {Hosts: []string{"."}}} {
		if _, e := New(o); !errors.Is(e, media.ErrInvalid) {
			t.Error(o, e)
		}
	}
}
