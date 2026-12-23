package httpapi_test

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"mime/multipart"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/nicolasvlachos/nvl-media/media"
	"github.com/nicolasvlachos/nvl-media/media/httpmedia"
	"github.com/nicolasvlachos/nvl-media/media/scanner"
)

type testFormPart struct{ name, filename, value string }

func formRequest(t *testing.T, method, path string, parts ...testFormPart) *http.Request {
	t.Helper()
	var b bytes.Buffer
	w := multipart.NewWriter(&b)
	for _, p := range parts {
		if p.filename != "" {
			file, err := w.CreateFormFile(p.name, p.filename)
			if err != nil {
				t.Fatal(err)
			}
			if _, err = io.WriteString(file, p.value); err != nil {
				t.Fatal(err)
			}
		} else if err := w.WriteField(p.name, p.value); err != nil {
			t.Fatal(err)
		}
	}
	if err := w.Close(); err != nil {
		t.Fatal(err)
	}
	r := httptest.NewRequest(method, path, &b)
	r.Header.Set("Content-Type", w.FormDataContentType())
	return r
}

func TestHTTPFormUploadAndReplacement(t *testing.T) {
	s, _, _ := setup(t, nil, nil)
	h := formAPI(t, s)
	route := "/owners/user/" + user.ID + "/slots/documents/uploads"
	data := "%PDF-1.7\nform upload\n"
	sum := sha256.Sum256([]byte(data))
	digest := hex.EncodeToString(sum[:])
	r := formRequest(t, "POST", route, testFormPart{"collection", "", "legal"}, testFormPart{"file", "document.pdf", data}, testFormPart{"pin_revision", "", "true"}, testFormPart{"sha256", "", digest}, testFormPart{"metadata", "", `{"category":"tax"}`}, testFormPart{"presentation", "", `{"tags":["tax"],"translations":{"en":{"title":"File"}}}`})
	r.ContentLength = -1 // browser may stream chunked
	w := serveRequest(t, h, r, 201)
	var out struct {
		Asset      media.Summary `json:"asset"`
		Attachment struct {
			ID             media.AttachmentID
			Collection     string
			PinnedRevision media.Revision `json:"pinned_revision"`
			Metadata       map[string]string
		}
	}
	if err := json.Unmarshal(w.Body.Bytes(), &out); err != nil {
		t.Fatal(err)
	}
	if !out.Asset.ID.Valid() || !out.Attachment.ID.Valid() || out.Asset.Size != int64(len(data)) || out.Attachment.Collection != "legal" || out.Attachment.PinnedRevision != 1 || out.Attachment.Metadata["category"] != "tax" || len(out.Asset.Presentation.Tags) != 1 {
		t.Fatalf("bad form result: %s", w.Body)
	}
	// Source replacement is also a form; pin remains the old version.
	newData := "%PDF-1.7\nnew form version"
	r = formRequest(t, "PUT", "/assets/"+string(out.Asset.ID)+"/source", testFormPart{"file", "new.pdf", newData}, testFormPart{"expected_revision", "", "1"})
	serveRequest(t, h, r, 200)
	d, err := s.OpenDownload(ctx, actor, media.DownloadRequest{Owner: user, Slot: "documents", AttachmentID: out.Attachment.ID})
	if err != nil {
		t.Fatal(err)
	}
	got, err := io.ReadAll(d.Body)
	d.Body.Close()
	if err != nil || string(got) != data {
		t.Fatalf("old pin changed: %q %v", got, err)
	}
	// An ordinary browser form may use query mode or a form field, never both.
	r = formRequest(t, "POST", route+"?mode=replace", testFormPart{"file", "next.pdf", newData})
	serveRequest(t, h, r, 201)
	items, err := s.ListSlot(ctx, actor, user, "documents")
	if err != nil || len(items) != 1 || items[0].ID == out.Attachment.ID {
		t.Fatalf("replacement failed: %+v %v", items, err)
	}
}
func TestHTTPFormRejectsInvalidInputsBeforePublication(t *testing.T) {
	const data = "%PDF-1.7\nvalid file"
	cases := []struct {
		name, query string
		parts       []testFormPart
		status      int
	}{
		{"missing_file", "", []testFormPart{{"mode", "", "attach"}}, 400},
		{"wrong_file_field", "", []testFormPart{{"document", "file.pdf", data}}, 400},
		{"duplicate_file", "", []testFormPart{{"file", "file.pdf", data}, {"file", "extra.pdf", data}}, 400},
		{"unknown_after_file", "", []testFormPart{{"file", "file.pdf", data}, {"visibility", "", "public"}}, 400},
		{"field_duplicate", "", []testFormPart{{"file", "file.pdf", data}, {"mode", "", "attach"}, {"mode", "", "asset"}}, 400},
		{"query_duplicate", "?mode=attach", []testFormPart{{"file", "file.pdf", data}, {"mode", "", "attach"}}, 400},
		{"query_filename", "?filename=file.pdf", []testFormPart{{"file", "file.pdf", data}}, 400},
		{"unsafe_filename", "", []testFormPart{{"file", "../file.pdf", data}}, 400},
		{"empty_file", "", []testFormPart{{"file", "file.pdf", ""}}, 413},
		{"large_file", "", []testFormPart{{"file", "file.pdf", strings.Repeat("x", 129)}}, 413},
		{"bad_checksum", "", []testFormPart{{"file", "file.pdf", data}, {"sha256", "", strings.Repeat("0", 64)}}, 409},
		{"bad_metadata", "", []testFormPart{{"file", "file.pdf", data}, {"metadata", "", `{"key":7}`}}, 400},
		{"unknown_presentation", "", []testFormPart{{"file", "file.pdf", data}, {"presentation", "", `{"private":false}`}}, 400},
		{"unattached_metadata", "", []testFormPart{{"file", "file.pdf", data}, {"mode", "", "asset"}, {"metadata", "", `{"key":"v"}`}}, 400},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			s, _, _ := setup(t, nil, nil)
			spool := t.TempDir()
			h := formAPI(t, s, func(o *httpmedia.APIOptions) { o.MaxUploadBytes = 128; o.FormTempDir = spool })
			path := "/owners/user/" + user.ID + "/slots/documents/uploads" + tc.query
			r := formRequest(t, "POST", path, tc.parts...)
			r.ContentLength = -1
			serveRequest(t, h, r, tc.status)
			list, err := s.ListSlot(ctx, actor, user, "documents")
			if err != nil || len(list) != 0 {
				t.Fatalf("invalid form published attachment %+v %v", list, err)
			}
			entries, err := os.ReadDir(spool)
			if err != nil || len(entries) != 0 {
				t.Fatalf("spool leaked: %+v %v", entries, err)
			}
		})
	}
}
func TestHTTPFormFramingAndEnvelopeLimits(t *testing.T) {
	s, _, _ := setup(t, nil, nil, func(c *media.Config) { c.StagingDisk = "private" })
	spool := t.TempDir()
	h := formAPI(t, s, func(o *httpmedia.APIOptions) {
		o.MaxUploadBytes = 128
		o.MaxFormOverheadBytes = 1024
		o.FormTempDir = spool
	})
	path := "/owners/user/" + user.ID + "/slots/documents/uploads"
	r := formRequest(t, "POST", path, testFormPart{"file", "doc.pdf", "%PDF-1.7\nokay"})
	encoded, err := io.ReadAll(r.Body)
	r.Body.Close()
	if err != nil {
		t.Fatal(err)
	}
	for _, tc := range []struct {
		name   string
		data   []byte
		status int
	}{
		{"truncated", encoded[:len(encoded)-12], 400},
		{"epilogue_over_limit", append(bytes.Clone(encoded), bytes.Repeat([]byte("x"), 1300)...), 413},
	} {
		t.Run(tc.name, func(t *testing.T) {
			req := httptest.NewRequest("POST", path, bytes.NewReader(tc.data))
			req.Header.Set("Content-Type", r.Header.Get("Content-Type"))
			req.ContentLength = -1
			serveRequest(t, h, req, tc.status)
		})
	}
	// A forged Content-Length smaller than the consumed request must not publish.
	req := httptest.NewRequest("POST", path, bytes.NewReader(encoded))
	req.Header.Set("Content-Type", r.Header.Get("Content-Type"))
	req.ContentLength = int64(len(encoded) - 1)
	serveRequest(t, h, req, 400)
	entries, err := os.ReadDir(spool)
	if err != nil || len(entries) != 0 {
		t.Fatalf("spool leaked: %v %v", entries, err)
	}
	v, err := s.ListSlot(ctx, actor, user, "documents")
	if err != nil || len(v) != 0 {
		t.Fatalf("broken envelope published: %v %v", v, err)
	}
	// Empty boundary is malformed.
	req = httptest.NewRequest("POST", path, strings.NewReader("x"))
	req.Header.Set("Content-Type", "multipart/form-data")
	serveRequest(t, h, req, 400)
	// A multipart body is not accepted by resumable raw chunk endpoints.
	session, body, digest := newPDFSession(t, s)
	r = formRequest(t, "PUT", fmt.Sprintf("/multipart/%s/parts/1", session.ID), testFormPart{"file", "part.pdf", body})
	r.Header.Set("X-Content-SHA256", digest)
	r.ContentLength = -1
	serveRequest(t, h, r, 400)
}

func TestHTTPFormScannerRejectionPreservesPrior(t *testing.T) {
	var scanErr error
	s, _, _ := setup(t, nil, media.ScannerFunc(func(_ context.Context, r io.Reader) error {
		if scanErr != nil {
			return scanErr
		}
		_, err := io.Copy(io.Discard, r)
		return err
	}))
	initial, err := s.UploadAndAttach(ctx, actor, media.UploadInput{Owner: user, Slot: "documents", Filename: "prior.pdf", Body: strings.NewReader("%PDF-1.7\nprior")}, media.Placement{})
	if err != nil {
		t.Fatal(err)
	}
	spool := t.TempDir()
	h := formAPI(t, s, func(o *httpmedia.APIOptions) { o.FormTempDir = spool })
	path := "/owners/user/" + user.ID + "/slots/documents/uploads?mode=replace"
	for _, tc := range []struct {
		err    error
		status int
	}{{scanner.ErrInfected, 403}, {scanner.ErrUnverified, 503}} {
		scanErr = tc.err
		serveRequest(t, h, formRequest(t, "POST", path, testFormPart{"file", "later.pdf", "%PDF-1.7\nlater"}), tc.status)
		list, err := s.ListSlot(ctx, actor, user, "documents")
		if err != nil || len(list) != 1 || list[0].ID != initial.Attachment.ID {
			t.Fatalf("prior placement changed: %+v %v", list, err)
		}
		entries, err := os.ReadDir(spool)
		if err != nil || len(entries) != 0 {
			t.Fatalf("rejected spool leaked: %v %v", entries, err)
		}
	}
}

func TestHTTPFormIndependentLimitsAndFileHeader(t *testing.T) {
	s, _, _ := setup(t, nil, nil, func(c *media.Config) { sl := c.Slots["user"]; sl[0].MaxBytes = 1024; c.Slots["user"] = sl })
	spool := t.TempDir()
	h := formAPI(t, s, func(o *httpmedia.APIOptions) {
		o.MaxUploadBytes = 128
		o.MaxFormOverheadBytes = 1024
		o.MaxJSONBytes = 128
		o.FormTempDir = spool
	})
	path := "/owners/user/" + user.ID + "/slots/documents/uploads"
	data := "%PDF-1.7\n" + strings.Repeat("x", 128-len("%PDF-1.7\n"))
	sum := sha256.Sum256([]byte(data))
	r := formRequest(t, "POST", path, testFormPart{"file", "über.pdf", data})
	r.Header.Set("X-Content-SHA256", hex.EncodeToString(sum[:]))
	// An exact-size file is accepted despite MIME envelope overhead.
	w := serveRequest(t, h, r, 201)
	if !strings.Contains(w.Body.String(), "über.pdf") {
		t.Fatalf("unicode filename lost: %s", w.Body)
	}
	// A JSON form field has its own cap, independent of maximum file size.
	r = formRequest(t, "POST", path+"?mode=replace", testFormPart{"file", "doc.pdf", "%PDF-1.7\nnew"}, testFormPart{"metadata", "", `{"value":"` + strings.Repeat("x", 150) + `"}`})
	serveRequest(t, h, r, 413)
	// An oversized epilogue can be below the gross file+overhead limit.
	h = formAPI(t, s, func(o *httpmedia.APIOptions) {
		o.MaxUploadBytes = 1 << 20
		o.MaxFormOverheadBytes = 1024
		o.FormTempDir = spool
	})
	r = formRequest(t, "POST", path+"?mode=replace", testFormPart{"file", "doc.pdf", "%PDF-1.7\nnew"})
	raw, err := io.ReadAll(r.Body)
	r.Body.Close()
	if err != nil {
		t.Fatal(err)
	}
	raw = append(raw, bytes.Repeat([]byte("x"), 1100)...)
	oversized := httptest.NewRequest("POST", path+"?mode=replace", bytes.NewReader(raw))
	oversized.Header.Set("Content-Type", r.Header.Get("Content-Type"))
	serveRequest(t, h, oversized, 413)
	// Transfer encoding is rejected instead of silently decoding a different file.
	raw = []byte("--boundary\r\nContent-Disposition: form-data; name=\"file\"; filename=\"doc.pdf\"\r\nContent-Transfer-Encoding: quoted-printable\r\n\r\n%PDF-1.7\r\n--boundary--\r\n")
	r = httptest.NewRequest("POST", path+"?mode=replace", bytes.NewReader(raw))
	r.Header.Set("Content-Type", "multipart/form-data; boundary=boundary")
	serveRequest(t, h, r, 400)
	// Configuration and spool errors remain sanitized, leaving old attachment.
	if _, err = httpmedia.NewAPI(httpmedia.APIOptions{Service: s, Actor: func(*http.Request) (media.Actor, error) { return actor, nil }, MaxFormOverheadBytes: 1}); !errors.Is(err, media.ErrInvalid) {
		t.Fatalf("unsafe form limit accepted: %v", err)
	}
	h = formAPI(t, s, func(o *httpmedia.APIOptions) { o.FormTempDir = filepath.Join(spool, "missing") })
	serveRequest(t, h, formRequest(t, "POST", path+"?mode=replace", testFormPart{"file", "doc.pdf", "%PDF-1.7\nnew"}), 503)
	items, err := s.ListSlotMedia(ctx, actor, user, "documents")
	if err != nil || len(items) != 1 || items[0].Asset.Filename != "über.pdf" {
		t.Fatalf("failed form changed existing media: %+v %v", items, err)
	}
	entries, err := os.ReadDir(spool)
	if err != nil || len(entries) != 0 {
		t.Fatalf("spool leak %+v %v", entries, err)
	}
}
