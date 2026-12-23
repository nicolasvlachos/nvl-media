package httpapi_test

import (
	"bytes"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/nicolasvlachos/nvl-media/media"
	"github.com/nicolasvlachos/nvl-media/media/httpmedia"
)

func TestHTTPManagementAPI(t *testing.T) {
	s, _, _ := setup(t, nil, nil, func(c *media.Config) {
		c.StagingDisk = "private"
		sl := c.Slots["user"]
		sl[0].MaxBytes = 1024
		c.Slots["user"] = sl
	})
	signer, e := media.NewLinkSigner(s, bytes.Repeat([]byte{7}, 32), "/download", time.Minute)
	if e != nil {
		t.Fatal(e)
	}
	resolver := func(r *http.Request) (media.Actor, error) {
		if r.Header.Get("Authorization") != "Bearer fixture" {
			return media.Actor{}, media.ErrForbidden
		}
		return actor, nil
	}
	h, e := httpmedia.NewAPI(httpmedia.APIOptions{Service: s, Actor: resolver, Mutation: func(r *http.Request) error {
		if r.Header.Get("X-Mutation") != "valid" {
			return media.ErrForbidden
		}
		return nil
	}, Signer: signer, MaxUploadBytes: 1024, MaxJSONBytes: 2048})
	if e != nil {
		t.Fatal(e)
	}
	req := func(method, path, kind, body string, auth, guard bool) *httptest.ResponseRecorder {
		t.Helper()
		r := httptest.NewRequest(method, path, strings.NewReader(body))
		if kind != "" {
			r.Header.Set("Content-Type", kind)
		}
		if auth {
			r.Header.Set("Authorization", "Bearer fixture")
		}
		if guard {
			r.Header.Set("X-Mutation", "valid")
		}
		w := httptest.NewRecorder()
		h.ServeHTTP(w, r)
		return w
	}
	expects := func(w *httptest.ResponseRecorder, status int) {
		t.Helper()
		if w.Code != status {
			t.Fatalf("expected %d, got %d: %s", status, w.Code, w.Body.String())
		}
	}
	scope := "/owners/user/" + user.ID + "/slots/documents"
	expects(req("GET", scope, "", "", false, false), 401)
	expects(req("POST", scope+"/uploads?filename=one.pdf", "application/pdf", "%PDF-1.7\na", true, false), 403)
	expects(req("GET", scope, "", "", true, false), 200)
	expects(req("GET", scope+"?unknown=true", "", "", true, false), 400)
	w := req("POST", scope+"/uploads?filename=one.pdf", "application/octet-stream", "%PDF-1.7\nfirst", true, true)
	expects(w, 201)
	if strings.Contains(w.Body.String(), "object_key") || strings.Contains(w.Body.String(), "\"Disk\"") || strings.Contains(w.Body.String(), "\"Key\"") {
		t.Fatal("physical storage leaked")
	}
	var u struct {
		Asset      media.Summary `json:"asset"`
		Attachment struct {
			ID media.AttachmentID `json:"id"`
		} `json:"attachment"`
	}
	if e = json.Unmarshal(w.Body.Bytes(), &u); e != nil || !u.Asset.ID.Valid() || !u.Attachment.ID.Valid() {
		t.Fatalf("bad response %s %v", w.Body, e)
	}
	original := u.Asset.ID
	expects(req("DELETE", "/assets/"+string(original), "", "", true, true), 409)
	expects(req("PATCH", "/assets/"+string(original), "application/json", `{"filename":"good.pdf","actor":{"id":"admin"}}`, true, true), 400)
	expects(req("PATCH", "/assets/"+string(original), "application/json", `{"tags":["document"]} {}`, true, true), 400)
	expects(req("PATCH", "/assets/"+string(original), "application/json", `{"tags":["document"]}`, true, true), 200)
	expects(req("POST", scope+"/uploads?filename=huge.pdf", "application/pdf", strings.Repeat("x", 1025), true, true), 413)
	expects(req("POST", scope+"/uploads?filename=two.pdf&mode=replace", "application/pdf", "%PDF-1.7\nsecond", true, true), 201)
	expects(req("DELETE", "/assets/"+string(original), "", "", true, true), 204)
	w = req("GET", scope+"/attachments", "", "", true, false)
	expects(w, 200)
	var list []struct {
		ID      media.AttachmentID `json:"id"`
		AssetID media.AssetID      `json:"asset_id"`
	}
	if e = json.Unmarshal(w.Body.Bytes(), &list); e != nil || len(list) != 1 || list[0].AssetID == original {
		t.Fatalf("atomic replacement failed: %s", w.Body)
	}
	w = req("POST", scope+"/links", "application/json", fmt.Sprintf(`{"attachment_id":%q,"ttl_seconds":30}`, list[0].ID), true, true)
	expects(w, 200)
	var link map[string]string
	if e = json.Unmarshal(w.Body.Bytes(), &link); e != nil {
		t.Fatal(e)
	}
	download := httpmedia.Handler(httpmedia.Options{Service: s, Signer: signer, Actor: resolver})
	response := httptest.NewRecorder()
	download.ServeHTTP(response, httptest.NewRequest("GET", link["url"], nil))
	if response.Code != 200 || response.Body.String() != "%PDF-1.7\nsecond" {
		t.Fatalf("signed download %d %q", response.Code, response.Body.String())
	}
	expects(req("PUT", scope+"/attachments", "application/json", `{}`, true, true), 400)
	expects(req("PUT", scope+"/attachments", "application/json", `{"attachments":[]}`, true, true), 200)
	w = req("GET", scope+"/attachments", "", "", true, false)
	expects(w, 200)
	if strings.TrimSpace(w.Body.String()) != "[]" {
		t.Fatal(w.Body)
	}
	// All multipart paths are authenticated, guarded and return no raw staging key.
	pdf := "%PDF-1.7\npart"
	sum := sha256.Sum256([]byte(pdf))
	digest := hex.EncodeToString(sum[:])
	w = req("POST", scope+"/multipart", "application/json", fmt.Sprintf(`{"filename":"part.pdf","size":%d,"part_size":65536,"sha256":%q,"ttl_seconds":120}`, len(pdf), digest), true, true)
	expects(w, 201)
	var session struct {
		ID media.UploadID `json:"id"`
	}
	if e = json.Unmarshal(w.Body.Bytes(), &session); e != nil || !session.ID.Valid() {
		t.Fatalf("session %s", w.Body)
	}
	part := httptest.NewRequest("PUT", "/multipart/"+string(session.ID)+"/parts/1", strings.NewReader(pdf))
	part.Header.Set("Authorization", "Bearer fixture")
	part.Header.Set("X-Mutation", "valid")
	part.Header.Set("X-Content-SHA256", digest)
	w = httptest.NewRecorder()
	h.ServeHTTP(w, part)
	expects(w, 200)
	expects(req("POST", "/multipart/"+string(session.ID)+"/complete", "application/json", `{"placement":{}}`, true, true), 200)
	// Read-only API is safe by default.
	readOnly, e := httpmedia.NewAPI(httpmedia.APIOptions{Service: s, Actor: resolver})
	if e != nil {
		t.Fatal(e)
	}
	r := httptest.NewRequest("DELETE", "/assets/"+string(original), nil)
	r.Header.Set("Authorization", "Bearer fixture")
	w = httptest.NewRecorder()
	readOnly.ServeHTTP(w, r)
	expects(w, 405)
}

func TestAtomicUploadReplaceRollback(t *testing.T) {
	s, _, _ := setup(t, nil, nil)
	a, e := s.UploadAndAttach(ctx, actor, media.UploadInput{Owner: user, Slot: "documents", Filename: "first.pdf", Body: strings.NewReader("%PDF-1.7\nfirst")}, media.Placement{})
	if e != nil {
		t.Fatal(e)
	}
	_, e = s.UploadAndReplaceSingle(ctx, actor, media.UploadInput{Owner: user, Slot: "documents", Filename: "invalid.pdf", Body: strings.NewReader("invalid")}, media.Placement{})
	if e == nil {
		t.Fatal("invalid source accepted")
	}
	d, e := s.OpenDownload(ctx, actor, media.DownloadRequest{Owner: user, Slot: "documents", AttachmentID: a.Attachment.ID})
	if e != nil {
		t.Fatal(e)
	}
	b, e := io.ReadAll(d.Body)
	d.Body.Close()
	if e != nil || string(b) != "%PDF-1.7\nfirst" {
		t.Fatalf("old document lost: %q %v", b, e)
	}
}

func TestHTTPReplaceSourceVerifiesDigest(t *testing.T) {
	s, _, _ := setup(t, nil, nil)
	a := uploadPDF(t, s)
	h, err := httpmedia.NewAPI(httpmedia.APIOptions{Service: s, Actor: func(*http.Request) (media.Actor, error) { return actor, nil }, Mutation: func(*http.Request) error { return nil }})
	if err != nil {
		t.Fatal(err)
	}
	body := "%PDF-1.7\nnew version"
	request := func(digest string) int {
		r := httptest.NewRequest("PUT", "/assets/"+string(a.ID)+"/source?filename=next.pdf&expected_revision=1", strings.NewReader(body))
		r.Header.Set("X-Content-SHA256", digest)
		w := httptest.NewRecorder()
		h.ServeHTTP(w, r)
		return w.Code
	}
	if status := request(strings.Repeat("0", 64)); status != 409 {
		t.Fatalf("bad checksum accepted: %d", status)
	}
	sum := sha256.Sum256([]byte(body))
	if status := request(hex.EncodeToString(sum[:])); status != 200 {
		t.Fatalf("valid replacement: %d", status)
	}
}
