package httpmedia

import (
	"bytes"
	"io"
	"mime/multipart"
	"net/http/httptest"
	"net/url"
	"os"
	"strings"
	"testing"
)

func FuzzFormEnvelope(f *testing.F) {
	var b bytes.Buffer
	w := multipart.NewWriter(&b)
	if err := w.SetBoundary("nvl-fixture-boundary"); err != nil {
		f.Fatal(err)
	}
	part, err := w.CreateFormFile("file", "image.png")
	if err != nil {
		f.Fatal(err)
	}
	if _, err = io.WriteString(part, "fixture"); err != nil {
		f.Fatal(err)
	}
	if err = w.WriteField("mode", "attach"); err != nil {
		f.Fatal(err)
	}
	if err = w.Close(); err != nil {
		f.Fatal(err)
	}
	f.Add(bytes.Clone(b.Bytes()))
	f.Add([]byte("--nvl-fixture-boundary\r\nContent-Disposition: form-data; name=\"file\"; filename=\"../escape\"\r\n\r\nfile"))
	f.Add([]byte("not multipart"))
	dir := f.TempDir()
	a := api{APIOptions{MaxUploadBytes: 1024, MaxFormOverheadBytes: 2048, MaxJSONBytes: 1024, FormTempDir: dir}}
	f.Fuzz(func(t *testing.T, data []byte) {
		if len(data) > 16<<10 {
			t.Skip()
		}
		r := httptest.NewRequest("POST", "/", bytes.NewReader(data))
		r.ContentLength = -1
		body, err := a.formUpload(httptest.NewRecorder(), r, make(url.Values), "nvl-fixture-boundary", []string{"mode"})
		if err == nil {
			defer body.close()
			if body.size < 1 || body.size > a.o.MaxUploadBytes || strings.ContainsAny(body.filename, "/\\\x00\r\n") || body.temp == nil {
				t.Fatalf("invalid successful upload: %+v", body)
			}
			n, err := io.Copy(io.Discard, body.reader)
			if err != nil || n != body.size {
				t.Fatalf("spool read %d %v", n, err)
			}
			body.close()
		}
		entries, err := os.ReadDir(dir)
		if err != nil || len(entries) != 0 {
			t.Fatalf("temporary files leaked: %v %v", entries, err)
		}
	})
}
func FuzzStrictQuery(f *testing.F) {
	for _, q := range []string{"mode=attach", "mode=attach&mode=replace", "position=1&unknown=2", "x=%", "mode=a;position=2", ""} {
		f.Add(q)
	}
	f.Fuzz(func(t *testing.T, raw string) {
		if len(raw) > 20000 {
			t.Skip()
		}
		values, err := strictQuery(&url.URL{RawQuery: raw}, "mode", "position")
		if err != nil {
			return
		}
		if len(raw) > 16384 {
			t.Fatal("oversized query accepted")
		}
		for key, v := range values {
			if key != "mode" && key != "position" || len(v) != 1 {
				t.Fatalf("unexpected values: %v", values)
			}
		}
	})
}

func TestFormMetadataNulls(t *testing.T) {
	for name, raw := range map[string]string{
		"entry":         "{\"print\":null}",
		"duplicate":     "{\"print\":null,\"print\":\"ok\"}",
		"invalid-space": "{\"print\":\"ok\"}\u00a0",
		"literal":       "{\"print\":\"null\"}",
	} {
		t.Run(name, func(t *testing.T) {
			var m map[string]string
			e := decodeFormObject(raw, &m)
			if (e == nil) != (name == "literal") {
				t.Fatalf("unexpected result %v", e)
			}
		})
	}
}
