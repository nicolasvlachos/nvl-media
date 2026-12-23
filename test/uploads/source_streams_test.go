package uploads_test

import (
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"testing"

	"github.com/nicolasvlachos/nvl-media/media"
)

func TestSourceStreams(t *testing.T) {
	for _, n := range []int64{0, 1, 2, 3, 4, 5, 6, 7, 8, 9, 10, 99, 100, 101, 102, 1024, 64 << 20} {
		t.Run(fmt.Sprint(n), func(t *testing.T) {
			dir := t.TempDir()
			s, _, _ := setup(t, nil, nil, func(c *media.Config) { c.TempDir = dir })
			read := &io.LimitedReader{R: syntheticPDF(max(n, 100)), N: n}
			out, e := s.UploadAndAttach(ctx, actor, media.UploadInput{Owner: user, Slot: "documents", Filename: "t.pdf", Body: read}, media.Placement{})
			a := out.Asset
			good := n >= 5 && n <= 100 // Go detects a PDF from the %PDF- prefix.
			if good != (e == nil) || good && a.Size != n {
				t.Errorf("size=%d err=%v", a.Size, e)
			}
			if n > 100 && (!errors.Is(e, media.ErrLimit) || n-read.N != 101) {
				t.Error("wrong boundary", n-read.N, e)
			}
			files, err := os.ReadDir(dir)
			if err != nil || len(files) != 0 {
				t.Fatal("temporary file leak", err)
			}
			page, err := s.ListSlot(ctx, actor, user, "documents")
			if err != nil || (len(page) == 1) != good {
				t.Fatal("publication", err)
			}
		})
	}
	for _, mode := range []string{"final-bytes-with-eof", "final-bytes-with-error", "short", "long", "cancel", "wrong-digest", "negative-length", "empty", "nil-body", "no-temp-dir"} {
		t.Run(mode, func(t *testing.T) {
			dir := t.TempDir()
			s, _, _ := setup(t, nil, nil, func(c *media.Config) { c.TempDir = dir })
			input := media.UploadInput{Owner: user, Slot: "documents", Body: &finalRead{Err: io.EOF}, Filename: "t.pdf"}
			c, cancel := context.WithCancel(ctx)
			defer cancel()
			var want error
			switch mode {
			case "final-bytes-with-error":
				input.Body = &finalRead{Err: io.ErrUnexpectedEOF}
				want = io.ErrUnexpectedEOF
			case "short":
				input.ExpectedSize = 14
				want = media.ErrConflict
			case "long":
				input.ExpectedSize = 12
				want = media.ErrConflict
			case "cancel":
				cancel()
				want = context.Canceled
			case "wrong-digest":
				input.ExpectedSHA256 = fmt.Sprintf("%064d", 0)
				want = media.ErrConflict
			case "negative-length":
				input.ExpectedSize = -1
				want = media.ErrInvalid
			case "empty":
				input.Body = io.LimitReader(syntheticBytes{}, 0)
				want = media.ErrLimit
			case "nil-body":
				input.Body = nil
				want = media.ErrInvalid
			case "no-temp-dir":
				if e := os.Remove(dir); e != nil {
					t.Fatal(e)
				}
				want = os.ErrNotExist
			}
			_, e := s.UploadAndAttach(c, actor, input, media.Placement{})
			if !errors.Is(e, want) {
				t.Errorf("received %v want %v", e, want)
			}
			if mode != "no-temp-dir" {
				files, err := os.ReadDir(dir)
				if err != nil || len(files) != 0 {
					t.Fatal("temporary file leak", err)
				}
			}
			page, err := s.ListSlot(ctx, actor, user, "documents")
			if err != nil || (len(page) == 1) != (want == nil) {
				t.Fatal("publication", err)
			}
		})
	}
}

type observedSource struct {
	io.ReadCloser
	count *int
	mode  string
}

func (r *observedSource) Close() error {
	(*r.count)++
	if e := r.ReadCloser.Close(); e != nil {
		return e
	}
	if r.mode == "close-error" {
		return io.ErrUnexpectedEOF
	}
	return nil
}

func (r *observedSource) Read(b []byte) (int, error) {
	n, e := r.ReadCloser.Read(b)
	if r.mode == "read-error" {
		e = io.ErrUnexpectedEOF
	}
	return n, e
}

// Check both the returned error and independently visible state for each source.
func TestSourceFinish(t *testing.T) {
	for _, op := range []string{"copy", "generate", "relocate", "multipart"} {
		for _, mode := range []string{"ok", "open-error", "read-error", "close-error"} {
			t.Run(op+"/"+mode, func(t *testing.T) {
				var d readInterceptor
				disk := "private"
				if op == "generate" {
					disk = "public"
				}
				tmp := t.TempDir()
				s, _, _ := setup(t, nil, nil, d.Install(disk), func(c *media.Config) { c.StagingDisk = "private"; c.TempDir = tmp })
				var a media.Asset
				var id media.UploadID
				switch op {
				case "generate":
					a = uploadLogo(t, s)
				case "multipart":
					id = stageDocument(t, s)
				default:
					a = uploadPDF(t, s)
				}
				var attached media.Attachment
				if op == "copy" {
					attached = attach(t, s, user, "documents", a.ID)
				}
				opened, closed := 0, 0
				d.Read = func(c context.Context, k string) (io.ReadCloser, error) {
					if opened != 0 || op != "multipart" && k != a.Key {
						return d.Store.Open(c, k)
					}
					opened++
					if mode == "open-error" {
						return nil, io.ErrUnexpectedEOF
					}
					r, e := d.Store.Open(c, k)
					if e != nil {
						return nil, e
					}
					return &observedSource{r, &closed, mode}, nil
				}
				attempt := func() error {
					var e error
					switch op {
					case "generate":
						_, e = s.Generate(ctx, actor, a.ID, "thumb", 1)
					case "copy":
						_, e = s.Copy(ctx, actor, media.DownloadRequest{Owner: user, Slot: "documents", AttachmentID: attached.ID}, media.UploadInput{Owner: other, Slot: "documents", Filename: "another.pdf"}, &media.Placement{})
					case "relocate":
						_, e = s.Relocate(ctx, actor, media.RelocateInput{AssetID: a.ID, Owner: other, Slot: "documents", ExpectedRevision: 1})
					case "multipart":
						_, e = s.CompleteMultipart(ctx, actor, id, &media.Placement{})
					}
					return e
				}
				e := attempt()
				if opened != 1 || mode != "open-error" && closed != 1 || mode == "open-error" && closed != 0 {
					t.Fatal("fixture", opened, closed, e)
				}
				d.Read = nil
				var published bool
				switch op {
				case "relocate":
					v, err := s.ReadAsset(ctx, actor, a.ID)
					if err != nil {
						t.Fatal(err)
					}
					published = v.Revision == 2
				case "generate":
					dl, err := s.OpenDownload(ctx, actor, media.DownloadRequest{Owner: website, Slot: "logo", AssetID: a.ID, Label: "thumb"})
					if err == nil {
						published = true
						dl.Body.Close()
					} else if !errors.Is(err, media.ErrNotFound) {
						t.Fatal(err)
					}
				default:
					owner := user
					if op == "copy" {
						owner = other
					}
					page, err := s.ListSlot(ctx, actor, owner, "documents")
					if err != nil {
						t.Fatal(err)
					}
					published = len(page) > 0
				}
				if (e == nil) != (mode == "ok") || published != (mode == "ok") || mode == "close-error" && !errors.Is(e, io.ErrUnexpectedEOF) {
					t.Fatalf("source %s, error=%v published=%v", mode, e, published)
				}
				if files, err := os.ReadDir(tmp); err != nil || len(files) != 0 {
					t.Fatal("source spool was not cleaned", files, err)
				}
				if mode == "ok" {
					return
				}
				// Remove the injected fault. A failed operation must be retryable
				// immediately without a new revision or a new multipart session.
				if op == "multipart" {
					info, err := s.MultipartStatus(ctx, actor, id)
					if err != nil || info.State != media.UploadReceiving || info.Result != "" {
						t.Fatal("claim was not released", info, err)
					}
				}
				if e := attempt(); e != nil {
					t.Fatal("retry", e)
				}
			})
		}
	}
}
