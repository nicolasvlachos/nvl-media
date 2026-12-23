package main

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"os"

	"github.com/jackc/pgx/v5/pgconn"
	bridge "github.com/nicolasvlachos/nvl-media/adapters/laravel"
	"github.com/nicolasvlachos/nvl-media/media"
	"github.com/nicolasvlachos/nvl-media/media/processor"
	"go.laravel.com/db"
	"go.laravel.com/routing"
)

// An edition freezes a cover in the archive and queues the private manuscript.
// The authenticated editor and the two owner references belong to this sample app.
func setupCatalog(mc *media.Config, worker media.Actor, temp string) db.Migration {
	cover := media.Slot{Name: "covers", Disk: "pub", Visibility: media.Public, Reusable: true, MaxFiles: 4, MaxBytes: 4 << 20, MIMEs: []string{"image/png"}}
	for _, format := range []media.ImageFormat{media.JPEG, media.PNG, media.WebP, media.AVIF} {
		cover.Conversions = append(cover.Conversions, media.Conversion{Label: string(format), Format: format, Fit: media.FitCrop, MaxWidth: 36, MaxHeight: 24, Quality: 88})
	}
	mc.Slots["team"] = append(mc.Slots["team"], cover)
	mc.Processor = processor.Magick{Executable: os.Getenv("NVL_TEST_MAGICK"), TempDir: temp, PolicyDir: os.Getenv("NVL_MAGICK_POLICY")}
	policy := mc.Auth
	mc.Auth = media.AuthorizerFunc(func(ctx context.Context, a media.Actor, act media.Action, t media.Target) error {
		if a == worker && act == media.MultipartAction && t.Owner == (media.OwnerRef{Type: "team", ID: "one"}) && t.Slot == "docs" {
			return nil
		}
		return policy.Authorize(ctx, a, act, t)
	})
	return db.Migration{Name: "2026_12_21_000001_catalog_editions", Run: func(ctx context.Context) error {
		_, err := db.From(ctx).ExecContext(ctx, "CREATE TABLE lab_editions (edition text PRIMARY KEY, cover uuid NOT NULL UNIQUE, job uuid NOT NULL UNIQUE)")
		return err
	}}
}

func editionRoutes(r *routing.Router, editor media.Actor) {
	r.Handle("POST /catalog/editions", http.HandlerFunc(func(w http.ResponseWriter, req *http.Request) {
		a, err := bridge.LaravelActor("user")(req)
		if err != nil || a != editor || req.Header.Get("X-Lab-Write") != "yes" {
			w.WriteHeader(403)
			return
		}
		edition := req.Header.Get("X-Edition")
		asset, err := media.ParseAssetID(req.Header.Get("X-Cover"))
		upload := media.UploadID(req.Header.Get("X-Manuscript"))
		if err != nil || !upload.Valid() || (edition != "spring" && edition != "summer") {
			w.WriteHeader(400)
			return
		}
		svc, err := bridge.Resolve(req.Context())
		if err != nil {
			w.WriteHeader(503)
			return
		}
		var pin media.Attachment
		var job media.JobID
		w.Header().Set("Cache-Control", "private, no-store")
		err = db.Transaction(req.Context(), func(tx context.Context) error {
			var err error
			pin, err = svc.Attach(tx, a, media.AttachInput{Owner: media.OwnerRef{Type: "team", ID: "two"}, Slot: "covers", Collection: edition, AssetID: asset, PinRevision: true})
			if err != nil {
				return err
			}
			job, err = svc.QueueMultipartCompletion(tx, a, upload, media.Placement{Collection: edition, PinRevision: true})
			if err != nil {
				return err
			}
			_, err = db.From(tx).ExecContext(tx, "INSERT INTO lab_editions(edition,cover,job) VALUES($1,$2,$3)", edition, pin.ID, job)
			return err
		})
		if err != nil {
			var pg *pgconn.PgError
			if errors.As(err, &pg) && pg.Code == "23505" {
				w.WriteHeader(409)
				return
			}
			if errors.Is(err, media.ErrConflict) {
				w.WriteHeader(422)
				return
			}
			w.WriteHeader(503)
			return
		}
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(201)
		_ = json.NewEncoder(w).Encode(map[string]any{"cover": pin.ID, "revision": pin.PinnedRevision, "job": job})
	}))
}
