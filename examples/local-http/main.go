// Run: go run ./examples/local-http
// Isolated synthetic demo; uses an ephemeral in-memory repository and fixture
// scanner. The test HTTP server is loopback-only and closed on completion.
package main

import (
	"bytes"
	"context"
	"crypto/rand"
	"encoding/json"
	"fmt"
	"image"
	"image/png"
	"io"
	"log"
	"mime/multipart"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"

	"github.com/nicolasvlachos/nvl-media/media"
	"github.com/nicolasvlachos/nvl-media/media/database/memory"
	"github.com/nicolasvlachos/nvl-media/media/httpmedia"
	"github.com/nicolasvlachos/nvl-media/media/storage"
)

func main() {
	if e := run(); e != nil {
		log.Fatal(e)
	}
}
func run() error {
	dir, e := os.MkdirTemp("", "nvl-local-example-")
	if e != nil {
		return e
	}
	defer os.RemoveAll(dir)
	disks, e := storage.OpenLocalDisks(map[string]storage.LocalDiskConfig{
		"public":  {Directory: filepath.Join(dir, "public"), Visibility: media.Public, AllowAnonymousRead: true},
		"private": {Directory: filepath.Join(dir, "private"), Visibility: media.Private},
		"staging": {Directory: filepath.Join(dir, "staging"), Visibility: media.Private},
	})
	if e != nil {
		return e
	}
	defer disks.Close()
	owner := media.OwnerRef{Type: "website", ID: "home"}
	actor := media.Actor{Type: "system", ID: "demo"}
	service, e := media.New(media.Config{
		Repo: memory.New(), Disks: disks.Disks, StagingDisk: "staging",
		Auth: media.AuthorizerFunc(func(_ context.Context, a media.Actor, _ media.Action, _ media.Target) error {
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
		Scanner: media.ScannerFunc(func(_ context.Context, r io.Reader) error { _, e := io.Copy(io.Discard, r); return e }), // synthetic fixture only
		Slots:   map[string][]media.Slot{"website": {{Name: "logo", Disk: "public", Folder: "{model_type}/{model_id}/{slot}", Visibility: media.Public, Reusable: true, MaxFiles: 1, MaxBytes: 1 << 20, MIMEs: []string{"image/png"}}}},
	})
	if e != nil {
		return e
	}
	secret := make([]byte, 32)
	if _, e = rand.Read(secret); e != nil {
		return e
	}
	token := fmt.Sprintf("%x", secret)
	resolve := func(r *http.Request) (media.Actor, error) {
		if r.Header.Get("Authorization") != "Bearer "+token {
			return media.Actor{}, media.ErrForbidden
		}
		return actor, nil
	}
	api, e := httpmedia.NewAPI(httpmedia.APIOptions{Service: service, Actor: resolve, Mutation: func(r *http.Request) error { _, e := resolve(r); return e }})
	if e != nil {
		return e
	}
	mux := http.NewServeMux()
	mux.Handle("/api/", http.StripPrefix("/api", api))
	mux.Handle("/public", httpmedia.Handler(httpmedia.Options{Service: service, PublicOnly: true, InlineImages: true,
		OnStreamError: func(_ *http.Request, _ error) { log.Print("media transfer failed") }}))
	server := httptest.NewServer(mux)
	defer server.Close()
	var imageBytes bytes.Buffer
	if e = png.Encode(&imageBytes, image.NewRGBA(image.Rect(0, 0, 20, 20))); e != nil {
		return e
	}
	var form bytes.Buffer
	writer := multipart.NewWriter(&form)
	part, e := writer.CreateFormFile("file", "logo.png")
	if e != nil {
		return e
	}
	if _, e = io.Copy(part, &imageBytes); e != nil {
		return e
	}
	if e = writer.WriteField("mode", "attach"); e != nil {
		return e
	}
	if e = writer.Close(); e != nil {
		return e
	}
	r, e := http.NewRequest("POST", server.URL+"/api/owners/website/home/slots/logo/uploads", &form)
	if e != nil {
		return e
	}
	r.Header.Set("Authorization", "Bearer "+token)
	r.Header.Set("Content-Type", writer.FormDataContentType())
	res, e := server.Client().Do(r)
	if e != nil {
		return e
	}
	var out struct {
		Asset      media.Summary `json:"asset"`
		Attachment struct {
			ID media.AttachmentID `json:"id"`
		} `json:"attachment"`
	}
	e = json.NewDecoder(res.Body).Decode(&out)
	res.Body.Close()
	if e != nil || res.StatusCode != 201 || !out.Attachment.ID.Valid() {
		return fmt.Errorf("upload failed: status %d, %v", res.StatusCode, e)
	}
	url := server.URL + "/public?owner_type=website&owner_id=home&slot=logo&attachment=" + string(out.Attachment.ID)
	r, e = http.NewRequest("GET", url, nil)
	if e != nil {
		return e
	}
	r.Header.Set("Range", "bytes=0-7")
	res, e = server.Client().Do(r)
	if e != nil {
		return e
	}
	b, e := io.ReadAll(res.Body)
	res.Body.Close()
	if e != nil || res.StatusCode != 206 || !bytes.Equal(b, []byte{0x89, 'P', 'N', 'G', 13, 10, 26, 10}) {
		return fmt.Errorf("range delivery failed: status %d, %v", res.StatusCode, e)
	}
	fmt.Printf("Local browser-form upload %s, public attachment %s, byte range returned %d bytes\n", out.Asset.ID, out.Attachment.ID, len(b))
	return nil
}
