package httpapi_test

import (
	"fmt"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/nicolasvlachos/nvl-media/media"
)

func TestCompletionShape(t *testing.T) {
	for _, tc := range []struct {
		name, body   string
		status, rows int
	}{
		{"bare-null", "null", 400, 0}, {"empty-object", "{}", 200, 0}, {"explicit-null", `{"placement":null}`, 200, 0}, {"attached", `{"placement":{}}`, 200, 1},
		{"array", "[]", 400, 0}, {"wrong-field", `{"attachments":[]}`, 400, 0}, {"negative", `{"placement":{"position":-1}}`, 400, 0},
		{"upper-position", `{"placement":{"position":2147483647}}`, 200, 1}, {"overflow-position", `{"placement":{"position":2147483648}}`, 400, 0},
	} {
		t.Run(tc.name, func(t *testing.T) {
			s, _, _ := setup(t, nil, nil, func(c *media.Config) { c.StagingDisk = "private" })
			id := stageDocument(t, s)
			r := httptest.NewRequest("POST", "/multipart/"+string(id)+"/complete", strings.NewReader(tc.body))
			r.Header.Set("Content-Type", "application/json")
			w := httptest.NewRecorder()
			formAPI(t, s).ServeHTTP(w, r)
			info, err := s.MultipartStatus(ctx, actor, id)
			if err != nil {
				t.Fatal(err)
			}
			listed, err := s.ListSlot(ctx, actor, user, "documents")
			if err != nil {
				t.Fatal(err)
			}
			want := media.UploadReceiving
			if tc.status == 200 {
				want = media.UploadFinished
			}
			if w.Code != tc.status || info.State != want || len(listed) != tc.rows {
				t.Fatalf("HTTP %d state=%s attachments=%d, expected %d %s %d", w.Code, info.State, len(listed), tc.status, want, tc.rows)
			}
		})
	}
}

func TestPatchShape(t *testing.T) {
	for _, tc := range []struct {
		name, body string
		status     int
	}{
		{"bare-null", "null", 400}, {"omitted", "{}", 200}, {"nullable-tags", `{"tags":null}`, 200}, {"array", "[]", 400}, {"empty-tags", `{"tags":[]}`, 200}, {"unknown", `{"words":[]}`, 400},
	} {
		t.Run(tc.name, func(t *testing.T) {
			now := time.Now()
			s, _, _ := setup(t, nil, nil, func(c *media.Config) { c.Clock = func() time.Time { return now } })
			orig, err := s.Upload(ctx, actor, media.UploadInput{Owner: website, Slot: "logo", Filename: "logo.png", Body: picture(t), Presentation: media.Presentation{Tags: []string{"test"}}})
			if err != nil {
				t.Fatal(err)
			}
			now = now.Add(time.Hour)
			r := httptest.NewRequest("PATCH", fmt.Sprintf("/assets/%s", orig.ID), strings.NewReader(tc.body))
			r.Header.Set("Content-Type", "application/json")
			w := httptest.NewRecorder()
			formAPI(t, s).ServeHTTP(w, r)
			got, err := s.ReadAsset(ctx, actor, orig.ID)
			if err != nil {
				t.Fatal(err)
			}
			changed := !got.UpdatedAt.Equal(orig.UpdatedAt)
			if w.Code != tc.status || (tc.status != 200 && changed) {
				t.Fatalf("HTTP %d expected %d, UpdatedAt changed=%t", w.Code, tc.status, changed)
			}
			if (tc.name == "empty-tags") != (len(got.Presentation.Tags) == 0) {
				t.Fatal("unexpected tags after patch")
			}
		})
	}
}
