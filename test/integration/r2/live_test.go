package r2

import (
	"bytes"
	"context"
	"encoding/xml"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/nicolasvlachos/nvl-media/media"
	"github.com/nicolasvlachos/nvl-media/media/database/memory"
)

func read(st *limited, c context.Context, k string, want []byte) error {
	body, e := st.Open(c, k)
	if e != nil {
		return e
	}
	raw, e := io.ReadAll(io.LimitReader(body, int64(len(want)+1)))
	if e = errors.Join(e, body.Close()); e != nil {
		return e
	}
	if !bytes.Equal(raw, want) {
		return errors.New("body mismatch")
	}
	return nil
}

func get(st *limited, c context.Context, uri, span string, want []byte, expect int) (int, bool) {
	u, e := url.Parse(uri)
	if e != nil || u.Scheme != "https" || u.User != nil {
		return -1, false
	}
	root := "https://" + u.Host
	if root != st.endpoint && root != st.publicURL && root != "https://"+st.bucket+"."+strings.TrimPrefix(st.endpoint, "https://") {
		return -2, false
	}
	if !strings.Contains(u.Path, "/"+st.prefix+"/") {
		return -3, false
	}
	req, e := http.NewRequestWithContext(c, "GET", uri, nil)
	if e != nil {
		return -4, false
	}
	if span != "" {
		req.Header.Set("Range", span)
	}
	res, e := webClient().Do(req)
	if e != nil {
		return 0, false
	}
	defer res.Body.Close()
	b, e := io.ReadAll(io.LimitReader(res.Body, 16<<20))
	if e != nil {
		return res.StatusCode, false
	}
	if expect == 400 {
		var resp struct{ Code, Message string }
		e := xml.Unmarshal(b, &resp)
		msg := strings.ToLower(resp.Message)
		return res.StatusCode, e == nil && res.StatusCode == 400 && resp.Code == "InvalidArgument" && (strings.Contains(msg, "authorization") || strings.Contains(msg, "authentication")) && !bytes.Contains(b, want)
	}
	if expect == 403 {
		return res.StatusCode, res.StatusCode == 403 && !bytes.Contains(b, want)
	}
	return res.StatusCode, res.StatusCode == expect && bytes.Equal(b, want)
}

func TestR2(t *testing.T) {
	for _, kind := range []string{"pub", "priv"} {
		t.Run(kind, func(t *testing.T) {
			st, err := newLimited(kind, false)
			if err != nil {
				t.Fatal(safeErr(err))
			}
			exercise(t, st)
		})
	}
}

func exercise(t *testing.T, st *limited) {
	c, cancel := context.WithTimeout(t.Context(), 8*time.Minute)
	defer cancel()
	check := func(test string, ok bool, detail string) bool {
		return t.Run(test, func(t *testing.T) {
			if !ok {
				t.Fatal(detail)
			}
		})
	}
	for _, n := range []int{0, 1, 32767, 32768, 32769, 65535, 65536, 65537, 1 << 20, 5<<20 + 1} {
		k := st.prefix + "/bytes-" + strconv.Itoa(n) + ".bin"
		want := bytes.Repeat([]byte{77}, n)
		e := st.Put(c, k, bytes.NewReader(want), int64(n), "application/octet-stream")
		if e == nil {
			e = read(st, c, k, want)
		}
		if !check(fmt.Sprintf("roundtrip-%d", n), e == nil, safeErr(e)) {
			continue
		}
		if n == 0 || n == 65536 {
			e := st.Put(c, k, bytes.NewReader([]byte("second")), 6, "text/plain")
			check(fmt.Sprintf("exclusive-%d", n), errors.Is(e, media.ErrObjectExists) && read(st, c, k, want) == nil, safeErr(e))
		}
		if e = st.Delete(c, k); e != nil {
			check(fmt.Sprintf("delete-%d", n), false, safeErr(e))
			continue
		}
		body, e := st.Open(c, k)
		if body != nil {
			body.Close()
		}
		check(fmt.Sprintf("post-delete-%d", n), errors.Is(e, media.ErrNotFound), safeErr(e))
		if n == 1 {
			e = st.Delete(c, k)
			check("delete-twice", e == nil, safeErr(e))
		}
	}
	for i, key := range []string{"space here.pdf", "literal+plus.pdf", "a%20b.pdf", "alpha#beta.pdf", "test?name.pdf", "Αθήνα/δοκιμή.pdf", "café.pdf", "cafe\u0301.pdf", "東京/文書.pdf"} {
		k := st.prefix + "/names/" + key
		want := []byte("%PDF-1.6 synthetic " + key)
		e := st.Put(c, k, bytes.NewReader(want), int64(len(want)), "application/pdf")
		if e == nil {
			e = read(st, c, k, want)
		}
		if !check(fmt.Sprintf("utf8-and-escaping-%d", i), e == nil, safeErr(e)) {
			continue
		}
		link, e := st.PresignGet(c, k, time.Minute)
		code, ok := get(st, c, link, "", want, 200)
		check(fmt.Sprintf("signed-name-%d", i), e == nil && ok, fmt.Sprint(code))
		if e := st.Delete(c, k); e != nil {
			check(fmt.Sprintf("delete-name-%d", i), false, safeErr(e))
		}
	}
	k := st.prefix + "/contested.bin"
	var wg sync.WaitGroup
	var errs [4]error
	start := make(chan struct{})
	for i := range errs {
		wg.Add(1)
		go func() {
			defer wg.Done()
			<-start
			errs[i] = st.Put(c, k, bytes.NewReader([]byte{byte(i)}), 1, "application/octet-stream")
		}()
	}
	close(start)
	wg.Wait()
	win, conflicts, winner := 0, 0, 0
	for i, e := range errs {
		if e == nil {
			win++
			winner = i
		} else if errors.Is(e, media.ErrObjectExists) || errors.Is(e, media.ErrWriteConflict) {
			conflicts++
		}
	}
	check("one-writer", win == 1 && conflicts == 3 && read(st, c, k, []byte{byte(winner)}) == nil, fmt.Sprintf("winners=%d conflicts=%d", win, conflicts))
	if win == 1 {
		e := st.Delete(c, k)
		check("delete-winner", e == nil, safeErr(e))
	}
	ps, e := newLimited(st.kind, true)
	if e != nil {
		t.Fatal(safeErr(e))
	}
	k = st.prefix + "/path-style.txt"
	e = ps.Put(c, k, strings.NewReader("synthetic"), 9, "text/plain")
	if e == nil {
		e = read(st, c, k, []byte("synthetic"))
	}
	if check("path-style", e == nil, safeErr(e)) {
		e = st.Delete(c, k)
		check("cross-style-delete", e == nil, safeErr(e))
	}
	actor := media.Actor{Type: "user", ID: "test"}
	owner := media.OwnerRef{Type: "user", ID: "test"}
	public := st.kind == "pub"
	vis := media.Private
	if public {
		vis = media.Public
	}
	svc, e := media.New(media.Config{Repo: memory.New(), Auth: media.AuthorizerFunc(func(_ context.Context, a media.Actor, _ media.Action, _ media.Target) error {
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
		Scanner: media.ScannerFunc(func(_ context.Context, r io.Reader) error { _, e := io.Copy(io.Discard, r); return e }),
		Disks:   map[string]media.Disk{"disk": {Store: st, Prefix: st.prefix, AllowPublic: public, AllowPrivate: !public, AllowAnonymousRead: public, PhysicallyPrivate: !public, AllowProviderLinks: true, MaximumTTL: time.Minute, PublicBaseURL: st.publicURL}},
		Slots:   map[string][]media.Slot{"user": {{Name: "docs", Disk: "disk", Visibility: vis, MaxFiles: 2, MaxBytes: 1 << 20, MIMEs: []string{"application/pdf"}}}}})
	if !check("service-config", e == nil, safeErr(e)) {
		return
	}
	raw := []byte("%PDF-1.6 synthetic provider test\n")
	u, e := svc.UploadAndAttach(c, actor, media.UploadInput{Owner: owner, Slot: "docs", Filename: "file.pdf", Body: bytes.NewReader(raw)}, media.Placement{PinRevision: true})
	if !check("upload-and-pin", e == nil, safeErr(e)) {
		return
	}
	req := media.DownloadRequest{Owner: owner, Slot: "docs", AttachmentID: u.Attachment.ID}
	link, e := svc.ProviderURL(c, actor, req, 8*time.Second)
	code, ok := get(st, c, link, "", raw, 200)
	check("provider-url", e == nil && ok, fmt.Sprint(code))
	code, ok = get(st, c, link, "bytes=2-6", raw[2:7], 206)
	check("provider-range", ok, fmt.Sprint(code))
	plain, _, _ := strings.Cut(link, "?")
	code, ok = get(st, c, plain, "", raw, 400)
	check("anonymous-s3", ok, fmt.Sprint(code))
	direct, e := svc.DirectURL(c, actor, req)
	if public {
		code, ok = get(st, c, direct, "", raw, 200)
		check("public-delivery", e == nil && ok, fmt.Sprint(code))
	} else {
		check("no-public-link", errors.Is(e, media.ErrForbidden) && direct == "", "private")
	}
	_, e = svc.ProviderURL(c, actor, req, time.Minute+time.Second)
	check("ttl-cap", errors.Is(e, media.ErrForbidden), safeErr(e))
	time.Sleep(10 * time.Second)
	code, ok = get(st, c, link, "", raw, 403)
	check("real-expiry", ok && read(st, c, u.Asset.Key, raw) == nil, fmt.Sprint(code))
	e = svc.Detach(c, actor, owner, "docs", u.Attachment.ID)
	if e == nil {
		e = svc.DeleteUnused(c, actor, u.Asset.ID)
	}
	w, ew := svc.RunNext(c, actor)
	check("purge", e == nil && ew == nil && w.Found && w.Job.State == media.JobSucceeded, safeErr(errors.Join(e, ew)))
	keys, e := st.objects(c)
	check("empty-after-purge", e == nil && len(keys) == 0, fmt.Sprintf("objects=%d", len(keys)))
}
