package httpapi_test

import (
	"bytes"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"strings"
	"testing"

	"github.com/nicolasvlachos/nvl-media/internal/testkit"
	"github.com/nicolasvlachos/nvl-media/media"
	"github.com/nicolasvlachos/nvl-media/media/httpmedia"
)

func TestHTTPManagementFullLifecycle(t *testing.T) {
	s, _, _ := setup(t, nil, nil, func(c *media.Config) {
		slots := c.Slots["website"]
		slots[0].MaxFiles = 3
		c.Slots["website"] = slots
		c.StagingDisk = "private"
	})
	h := formAPI(t, s)
	scope := "/owners/website/" + website.ID + "/slots/logo"
	invoiceScope := "/owners/invoice/" + invoice.ID + "/slots/logo"
	req := func(method, path, data string, status int) *httptest.ResponseRecorder {
		r := httptest.NewRequest(method, path, strings.NewReader(data))
		if data != "" {
			r.Header.Set("Content-Type", "application/json")
		}
		return serveRequest(t, h, r, status)
	}
	upload := func(name string) media.AssetID {
		r := httptest.NewRequest("POST", scope+"/uploads?mode=asset", picture(t))
		r.Header.Set("Content-Disposition", "attachment; filename="+name)
		w := serveRequest(t, h, r, 201)
		v := testkit.ParseResponse[struct {
			Asset      media.Summary
			Attachment *responseAttachment
		}](t, w)
		if !v.Asset.ID.Valid() || v.Attachment != nil {
			t.Fatalf("invalid asset-only response: %s", w.Body)
		}
		return v.Asset.ID
	}
	a, b := upload("a.png"), upload("b.png")
	if a == b {
		t.Fatal("unexpected dedup")
	}
	attach := func(path string, id media.AssetID, pos int, pin bool) responseAttachment {
		return testkit.ParseResponse[responseAttachment](t, req("POST", path, fmt.Sprintf(`{"asset_id":%q,"position":%d,"pin_revision":%t}`, id, pos, pin), 200))
	}
	x, y := attach(scope+"/attachments", a, 1, true), attach(scope+"/attachments", b, 2, false)
	z := attach(invoiceScope+"/attachments?replace=1", a, 0, false)
	req("POST", scope+"/attachments?replace=bad", fmt.Sprintf(`{"asset_id":%q}`, a), 400)
	req("POST", scope+"/attachments", `{"asset_id":"invalid"}`, 400)
	req("PUT", scope+"/order", fmt.Sprintf(`{"attachment_ids":[%q]}`, x.ID), 409)
	req("PUT", scope+"/order", fmt.Sprintf(`{"attachment_ids":[%q,%q]}`, x.ID, x.ID), 400)
	req("PUT", scope+"/order", fmt.Sprintf(`{"attachment_ids":[%q,%q]}`, y.ID, x.ID), 204)
	order := testkit.ParseResponse[[]responseAttachment](t, req("GET", scope+"/attachments", "", 200))
	if len(order) != 2 || order[0].ID != y.ID || order[0].Position != 0 || order[1].ID != x.ID {
		t.Fatalf("ordering: %+v", order)
	}
	// Full sync retains identity/pin, updates metadata and detaches the omitted item.
	syncResult := testkit.ParseResponse[[]responseAttachment](t, req("PUT", scope+"/attachments", fmt.Sprintf(`{"attachments":[{"asset_id":%q,"position":3,"metadata":{"label":"hero"}}]}`, a), 200))
	if len(syncResult) != 1 || syncResult[0].ID != x.ID || syncResult[0].PinnedRevision != 1 || syncResult[0].Metadata["label"] != "hero" {
		t.Fatalf("sync: %+v", syncResult)
	}
	req("GET", "/assets/"+string(a), "", 200)
	page := testkit.ParseResponse[media.CatalogPage](t, req("GET", "/assets?limit=1", "", 200))
	if len(page.Assets) != 1 || page.Next == "" {
		t.Fatalf("page %+v", page)
	}
	second := testkit.ParseResponse[media.CatalogPage](t, req("GET", "/assets?limit=1&after="+string(page.Next), "", 200))
	if len(second.Assets) != 1 || second.Assets[0].ID == page.Assets[0].ID {
		t.Fatal("cursor repeats asset")
	}
	uses := testkit.ParseResponse[[]responseAttachment](t, req("GET", "/assets/"+string(a)+"/usages", "", 200))
	if len(uses) != 2 {
		t.Fatalf("uses %+v", uses)
	}
	req("POST", "/assets/"+string(a)+"/conversions/missing", "", 400)
	job := testkit.ParseResponse[struct {
		ID media.JobID `json:"job_id"`
	}](t, req("POST", "/assets/"+string(a)+"/conversions/thumb", "", 202))
	next, err := s.RunNext(ctx, actor)
	if err != nil || next.Job.ID != job.ID || next.Job.State != media.JobSucceeded {
		t.Fatalf("job %+v %v", next, err)
	}
	mediaItems := testkit.ParseResponse[[]struct {
		Attachment responseAttachment
		Asset      media.Summary
		Variations []media.VariationSummary
	}](t, req("GET", scope+"/media", "", 200))
	if len(mediaItems) != 1 || len(mediaItems[0].Variations) != 1 || mediaItems[0].Variations[0].Label != "thumb" {
		t.Fatalf("rich media %+v", mediaItems)
	}
	req("DELETE", "/assets/"+string(a), "", 409)
	req("DELETE", scope+"/attachments/"+string(z.ID), "", 404)
	req("DELETE", scope+"/attachments/"+string(x.ID), "", 204)
	req("DELETE", invoiceScope+"/attachments/"+string(z.ID), "", 204)
	req("DELETE", "/assets/"+string(a), "", 204)
	req("DELETE", "/assets/"+string(b), "", 204)
	req("GET", "/assets/"+string(a), "", 404)
	req("GET", "/assets?limit=bad", "", 400)
	req("GET", "/assets?limit=0", "", 400)
	req("GET", "/assets/invalid", "", 400)
	// Endpoint shape and error responses are bounded and non-disclosing.
	req("GET", scope+"/media?bad=1", "", 400)
	req("GET", scope+"/does-not-exist", "", 404)
	session, _, _ := newPDFSession(t, s)
	status := testkit.ParseResponse[struct {
		State    media.UploadState
		Received []int
	}](t, req("GET", "/multipart/"+string(session.ID), "", 200))
	if status.State != media.UploadReceiving || status.Received == nil {
		t.Fatalf("session: %+v", status)
	}
	req("DELETE", "/multipart/"+string(session.ID), "", 204)
	status = testkit.ParseResponse[struct {
		State    media.UploadState
		Received []int
	}](t, req("GET", "/multipart/"+string(session.ID), "", 200))
	if status.State != media.UploadAborted {
		t.Fatalf("abort: %+v", status)
	}
	req("GET", "/multipart/invalid", "", 400)
	req("DELETE", "/multipart/invalid", "", 400)
}
func TestHTTPFormSpoolAuthGuardAndValidation(t *testing.T) {
	s, _, _ := setup(t, nil, nil)
	spool := t.TempDir()
	route := "/owners/user/" + user.ID + "/slots/documents/uploads"
	h := formAPI(t, s, func(o *httpmedia.APIOptions) {
		o.FormTempDir = spool
		o.Actor = func(r *http.Request) (media.Actor, error) {
			if r.Header.Get("Authorization") != "Bearer fixture" {
				return media.Actor{}, media.ErrForbidden
			}
			return actor, nil
		}
		o.Mutation = func(r *http.Request) error {
			if r.Header.Get("X-Guard") != "fixture" {
				return media.ErrForbidden
			}
			return nil
		}
	})
	for _, tc := range []struct {
		auth, guard bool
		want        int
	}{{false, false, 401}, {true, false, 403}, {true, true, 201}} {
		r := formRequest(t, "POST", route, testFormPart{"file", "ok.pdf", "%PDF-1.7\nform"})
		if tc.auth {
			r.Header.Set("Authorization", "Bearer fixture")
		}
		if tc.guard {
			r.Header.Set("X-Guard", "fixture")
		}
		if tc.want != 201 {
			r.Body = panicBody{}
		}
		serveRequest(t, h, r, tc.want)
	}
	entries, err := os.ReadDir(spool)
	if err != nil || len(entries) != 0 {
		t.Fatalf("spool leak %+v %v", entries, err)
	}
	// A conflicting checksum header isn't silently ignored.
	r := formRequest(t, "POST", route+"?mode=replace", testFormPart{"file", "ok.pdf", "%PDF-1.7\nform"}, testFormPart{"sha256", "", strings.Repeat("0", 64)})
	r.Header.Set("Authorization", "Bearer fixture")
	r.Header.Set("X-Guard", "fixture")
	r.Header.Set("X-Content-SHA256", strings.Repeat("0", 64))
	serveRequest(t, h, r, 400)
	// Raw requests still work and the filename source must be unambiguous.
	r = httptest.NewRequest("POST", route+"?filename=", bytes.NewReader([]byte("%PDF-1.7\nx")))
	r.Header.Set("Authorization", "Bearer fixture")
	r.Header.Set("X-Guard", "fixture")
	r.Header.Set("Content-Disposition", "attachment; filename=ok.pdf")
	serveRequest(t, h, r, 400)
}

type panicBody struct{}

func (panicBody) Read([]byte) (int, error) { panic("read before authentication/mutation admission") }
func (panicBody) Close() error             { return nil }
