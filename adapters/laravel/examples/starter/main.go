// Command starter is a loopback-only Laravel Go application. See README.md.
package main

import (
	"context"
	_ "embed"
	"fmt"
	"log"
	"net/http"
	"os"
	"path/filepath"

	bridge "github.com/nicolasvlachos/nvl-media/adapters/laravel"
	"github.com/nicolasvlachos/nvl-media/media"
	"github.com/nicolasvlachos/nvl-media/media/httpmedia"
	"github.com/nicolasvlachos/nvl-media/media/processor"
	"github.com/nicolasvlachos/nvl-media/media/scanner"
	"github.com/nicolasvlachos/nvl-media/media/storage"
	mediaweb "github.com/nicolasvlachos/nvl-media/media/web"
	laravel "go.laravel.com"
	"go.laravel.com/auth"
	"go.laravel.com/config"
	"go.laravel.com/db"
	lpg "go.laravel.com/db/postgres"
	"go.laravel.com/hash"
	"go.laravel.com/routing"
	"go.laravel.com/web"
)

//go:embed login.html
var login string

var (
	product = media.OwnerRef{Type: "product", ID: "studio"}
	editor  = media.Actor{Type: "user", ID: "editor"}
	worker  = media.Actor{Type: "system", ID: "image-worker"}
)

const maxFile = 8 << 20

func policy(_ context.Context, a media.Actor, op media.Action, t media.Target) error {
	if a == worker && (op == media.WorkerAction || op == media.ConvertAction) {
		return nil
	}
	if a != editor || t.Owner != product || t.Asset != nil && t.Asset.Origin != product {
		return media.ErrForbidden
	}
	switch op {
	case media.ViewAction, media.LibraryAction, media.UploadAction, media.AttachAction, media.DetachAction,
		media.ReuseAction, media.DownloadAction, media.UsagesAction, media.ConvertAction:
		return nil
	}
	return media.ErrForbidden
}

func main() {
	if err := run(func(app *laravel.App) error { return app.Run(context.Background()) }); err != nil {
		log.Fatal(err)
	}
}

func run(start func(*laravel.App) error) error {
	root, dsn, key, password, clam := os.Getenv("MEDIA_ROOT"), os.Getenv("DATABASE_URL"), os.Getenv("APP_KEY"), os.Getenv("EDITOR_PASSWORD"), os.Getenv("CLAMD_ADDRESS")
	if !filepath.IsAbs(root) || dsn == "" || key == "" || len(password) < 16 || len(password) > 72 || clam == "" {
		return fmt.Errorf("see starter README for MEDIA_ROOT, DATABASE_URL, APP_KEY, EDITOR_PASSWORD and CLAMD_ADDRESS")
	}
	digest, err := (hash.Hasher{}).Make(password)
	if err != nil {
		return err
	}
	tmp := filepath.Join(root, "tmp")
	if err = os.MkdirAll(tmp, 0700); err != nil {
		return err
	}
	disks, err := storage.OpenLocalDisks(map[string]storage.LocalDiskConfig{"images": {Directory: filepath.Join(root, "images"), Visibility: media.Public}})
	if err != nil {
		return err
	}
	defer disks.Close()
	gallery := media.Slot{Name: "gallery", Disk: "images", Visibility: media.Public, Reusable: true,
		MaxFiles: 12, MaxBytes: maxFile, MIMEs: []string{"image/jpeg", "image/png"},
		Conversions: []media.Conversion{{Label: "preview", MaxWidth: 640, MaxHeight: 420, Format: media.JPEG, Quality: 85}}}
	cfg := media.Config{Disks: disks.Disks, TempDir: tmp, Processor: processor.Image{},
		Scanner: scanner.ClamAV{Network: "tcp", Address: clam, MaxBytes: maxFile},
		Slots:   map[string][]media.Slot{"product": {gallery}}, Auth: media.AuthorizerFunc(policy),
		Owners: media.OwnerResolverFunc(func(_ context.Context, o media.OwnerRef) error {
			if o != product {
				return media.ErrNotFound
			}
			return nil
		})}
	const base = "/media/api"
	p := bridge.Configure(bridge.Options{
		Factory: bridge.PostgreSQLWithWriterLimit(cfg, 1), Migrations: true, WorkerActor: &worker,
		APIBase: base, DownloadRoute: "/media/download", InlineImages: true, FormTempDir: tmp, MaxUploadBytes: maxFile,
		Mutation: func(r *http.Request) error {
			if r.Header.Get("Sec-Fetch-Site") != "same-origin" || auth.ID(r.Context()) != editor.ID {
				return media.ErrForbidden
			}
			return nil
		},
	}).WithClientAPI(httpmedia.ClientOptions{ScannerBytes: maxFile, Origins: func(_ context.Context, a media.Actor) ([]media.OwnerRef, error) {
		if a != editor {
			return nil, media.ErrForbidden
		}
		return []media.OwnerRef{product}, nil
	}})
	manager, err := mediaweb.Manager(mediaweb.Options{APIBase: base, Owner: product, Slot: gallery.Name,
		Authorize: func(r *http.Request) bool { return auth.Check(r.Context()) && auth.ID(r.Context()) == editor.ID }})
	if err != nil {
		return err
	}
	appURL, secure := "http://127.0.0.1:18496", "false"
	if os.Getenv("STARTER_HERD") == "1" {
		appURL, secure = "https://nvl-media.test", "true"
	}
	appConfig := config.FromEnv(config.NewEnv(map[string]string{
		"APP_NAME": "Studio", "APP_ENV": "local", "APP_KEY": key, "APP_URL": appURL,
		"SERVER_HOST": "127.0.0.1", "SERVER_PORT": "18496", "SESSION_COOKIE": "nvl_starter_session",
		"SESSION_DRIVER": "cookie", "SESSION_SECURE_COOKIE": secure, "CACHE_STORE": "memory", "FEATURE_STORE": "memory",
	}))
	appConfig.Database.URL = dsn
	app, err := laravel.New(laravel.Options{
		Config: appConfig, Drivers: []db.Driver{lpg.Driver}, Packages: []laravel.Package{p},
		Users:      []laravel.UserProvider{laravel.Users[user](directory{user{digest: digest}})},
		Middleware: func(m *laravel.Middleware, _ *config.Config) { m.Web.Append(auth.Session[user]{}) },
		Routes: laravel.Routes{Web: func(r *routing.Router, _ *config.Config) {
			r.Get("/", func(req *web.Request) *web.Response {
				if auth.Check(req.Context()) {
					return web.Redirect("/manager/index.html")
				}
				return web.HTML(login)
			})
			r.Post("/login", func(req *web.Request) *web.Response {
				if req.Header.Get("Sec-Fetch-Site") != "same-origin" || auth.Attempt(req, editor.ID, req.PostFormValue("password"), false) != nil {
					return web.Text("Unable to sign in. Return to the sign-in page and try again.").WithStatus(403)
				}
				return web.Redirect("/manager/index.html")
			})
			r.Handle("GET /manager/{file...}", http.StripPrefix("/manager", manager))
		}},
	})
	if err != nil {
		return err
	}
	defer app.Close()
	return start(app)
}
