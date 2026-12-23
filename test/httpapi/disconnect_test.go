package httpapi_test

import (
	"fmt"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"strings"
	"testing"
	"time"

	"github.com/nicolasvlachos/nvl-media/media"
	"github.com/nicolasvlachos/nvl-media/media/httpmedia"
)

func TestUploadDisconnect(t *testing.T) {
	for _, form := range []bool{false, true} {
		t.Run(fmt.Sprintf("form-%t", form), func(t *testing.T) {
			tmp := t.TempDir()
			s, _, _ := setup(t, nil, nil, func(c *media.Config) { c.TempDir = tmp })
			api := formAPI(t, s, func(o *httpmedia.APIOptions) { o.FormTempDir = tmp })
			done := make(chan struct{})
			server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { defer close(done); api.ServeHTTP(w, r) }))
			defer server.Close()
			path := "/owners/user/" + user.ID + "/slots/documents/uploads"
			ct := "application/pdf"
			payload := "%PDF-1.6\npartial"
			if form {
				ct = "multipart/form-data; boundary=example"
				payload = "--example\r\nContent-Disposition: form-data; name=\"file\"; filename=\"file.pdf\"\r\nContent-Type: application/pdf\r\n\r\n" + payload
			} else {
				path += "?filename=file.pdf"
			}
			conn, e := net.DialTimeout("tcp", strings.TrimPrefix(server.URL, "http://"), 5*time.Second)
			if e != nil {
				t.Fatal(e)
			}
			_, e = fmt.Fprintf(conn, "POST %s HTTP/1.1\r\nHost: localhost\r\nContent-Type: %s\r\nContent-Length: %d\r\n\r\n%s", path, ct, len(payload)+32, payload)
			conn.Close()
			if e != nil {
				t.Fatal(e)
			}
			select {
			case <-done:
			case <-time.After(5 * time.Second):
				t.Fatal("handler did not return after disconnect")
			}
			if items, e := s.ListSlot(ctx, actor, user, "documents"); e != nil || len(items) != 0 {
				t.Fatal("published incomplete body", e)
			}
			if files, e := os.ReadDir(tmp); e != nil || len(files) != 0 {
				t.Fatal("leaked spool", e)
			}
		})
	}
}
