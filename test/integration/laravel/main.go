// Command laravel is the complete Laravel Go application that make laravel-host
// tests. Use it only with synthetic files and an empty database.
package main

import (
	"bytes"
	"context"
	"fmt"
	"io"
	"log"
	"net/http"
	"os"
	"path/filepath"
	"time"

	bridge "github.com/nicolasvlachos/nvl-media/adapters/laravel"
	"github.com/nicolasvlachos/nvl-media/media"
	"github.com/nicolasvlachos/nvl-media/media/database/postgres"
	"github.com/nicolasvlachos/nvl-media/media/httpmedia"
	"github.com/nicolasvlachos/nvl-media/media/processor"
	"github.com/nicolasvlachos/nvl-media/media/scanner"
	laravel "go.laravel.com"
	"go.laravel.com/auth"
	"go.laravel.com/config"
	"go.laravel.com/db"
	lpg "go.laravel.com/db/postgres"
	"go.laravel.com/hash"
	"go.laravel.com/queue"
	"go.laravel.com/routing"
	"go.laravel.com/web"
)

type user struct{ digest, remember string }

func (user) AuthIdentifier() string      { return "one" }
func (u user) AuthPassword() string      { return u.digest }
func (u user) AuthRememberToken() string { return u.remember }

type directory struct{ u user }

func (d directory) Find(ctx context.Context, id string) (*user, error) {
	if id == "one" {
		b, e := os.ReadFile(filepath.Join(os.Getenv("LAB_ROOT"), "remember"))
		if e != nil && !os.IsNotExist(e) {
			return nil, e
		}
		d.u.remember = string(b)
		return &d.u, nil
	}
	return nil, nil
}
func (d directory) FindForLogin(ctx context.Context, login string) (*user, error) {
	if login == "editor@media.invalid" {
		return d.Find(ctx, "one")
	}
	return nil, nil
}
func (d directory) FindByEmail(ctx context.Context, email string) (*user, error) {
	return d.FindForLogin(ctx, email)
}
func (d directory) UpdatePassword(context.Context, *user, string) error { return media.ErrForbidden }
func (d directory) UpdateRememberToken(ctx context.Context, u *user, token string) error {
	if err := os.WriteFile(filepath.Join(os.Getenv("LAB_ROOT"), "remember"), []byte(token), 0600); err != nil {
		return err
	}
	u.remember = token
	return nil
}

func main() {
	if len(os.Args) == 2 && os.Args[1] == "fixture-hash" {
		h, err := (hash.Hasher{}).Make(os.Getenv("FIXTURE_PASSWORD"))
		if err != nil {
			log.Fatal(err)
		}
		fmt.Print(h)
		return
	}
	if err := run(); err != nil {
		log.Fatal(err)
	}
}

// Direct CI uses the same harmless rejection marker as the live clamd fixture.
func fixtureScanner() media.Scanner {
	if address := os.Getenv("NVL_TEST_CLAMD"); address != "" {
		return scanner.ClamAV{Network: "tcp", Address: address, MaxBytes: 4 << 20}
	}
	return media.ScannerFunc(func(_ context.Context, r io.Reader) error {
		b, err := io.ReadAll(io.LimitReader(r, (4<<20)+1))
		if err != nil {
			return err
		}
		if bytes.Contains(b, []byte("NVL_SCAN_TEST_MARKER")) {
			return scanner.ErrInfected
		}
		return nil
	})
}

func run() error {
	root, dsn, key := os.Getenv("LAB_ROOT"), os.Getenv("LAB_DSN"), os.Getenv("LAB_ACCESS")
	if !filepath.IsAbs(root) || dsn == "" || len(key) < 32 || os.Getenv("FIXTURE_REDIS") == "" || os.Getenv("FIXTURE_HASH") == "" {
		return fmt.Errorf("run through the disposable integration harness")
	}
	worker := media.Actor{Type: "system", ID: "lab"}
	editor := media.Actor{Type: "user", ID: "one"}
	disks, closeDisks, err := hostDisks(root)
	if err != nil {
		return err
	}
	defer closeDisks()
	tmp := filepath.Join(root, "temp")
	if err = os.MkdirAll(tmp, 0700); err != nil {
		return err
	}
	logo := media.Slot{
		Name: "logos", Disk: "pub", Visibility: media.Public, Reusable: true, MaxFiles: 8, MaxBytes: 4 << 20, MIMEs: []string{"image/png"}, AutoConvert: true,
		Conversions: []media.Conversion{{Label: "square", MaxWidth: 48, MaxHeight: 48, Fit: media.FitCrop, Format: media.PNG, Quality: 90}},
	}
	docs := media.Slot{Name: "docs", Disk: "priv", Visibility: media.Private, MaxFiles: 8, MaxBytes: 4 << 20, MIMEs: []string{"application/pdf"}}
	mc := media.Config{Disks: disks, StagingDisk: "parts", TempDir: tmp, Processor: processor.Image{}, Slots: map[string][]media.Slot{"team": {logo, docs}},
		Auth: media.AuthorizerFunc(func(_ context.Context, a media.Actor, act media.Action, t media.Target) error {
			switch act {
			case media.WorkerAction, media.ReconcileAction, media.PurgeAction, media.ConvertAction:
				if a == worker || (a == editor && act == media.ConvertAction) {
					return nil
				}
			default:
				if a == editor {
					return nil
				}
			}
			return media.ErrForbidden
		}),
		Owners: media.OwnerResolverFunc(func(_ context.Context, o media.OwnerRef) error {
			if o.Type != "team" || (o.ID != "one" && o.ID != "two") {
				return media.ErrNotFound
			}
			return nil
		}),
		Scanner: fixtureScanner(),
	}
	// Exercise upgrades with the original scripts and Laravel's own ledger.
	// Outside migration-only commands the fixture uses the real bridge.
	var historical []db.Migration
	if era := os.Getenv("FIXTURE_SCHEMA"); era != "" {
		if len(os.Args) < 2 || os.Args[1] != "migrate" || (era != "step3" && era != "step4" && era != "step5") {
			return fmt.Errorf("unsupported migration fixture")
		}
		n := 3
		if era == "step4" {
			n = 4
		} else if era == "step5" {
			n = 5
		}
		for _, step := range postgres.Migrations()[:n] {
			historical = append(historical, db.Migration{Name: step.Name, Run: func(ctx context.Context) error { return step.Apply(ctx, db.From(ctx)) }})
		}
	}
	isCatalog := os.Getenv("FIXTURE_CATALOG") == "1"
	registerMedia := historical == nil
	if isCatalog {
		historical = append(historical, setupCatalog(&mc, worker, tmp))
	}
	options := bridge.Options{Factory: bridge.PostgreSQLWithWriterLimit(mc, 1), Migrations: registerMedia, WorkerActor: &worker, ScheduleWorker: true,
		APIBase: "/media/api", DownloadRoute: "/media/download", PublicDownloadRoute: "/media/public", InlineImages: true,
		MaxUploadBytes: 4 << 20, FormTempDir: tmp, MaxJSONBytes: 1 << 16,
		Signing: &bridge.SigningOptions{Secret: []byte(key), MaximumTTL: time.Minute},
		// Use the bridge's real LaravelActor and the web group's CSRF check.
		Mutation: func(r *http.Request) error {
			if !auth.Check(r.Context()) || r.Header.Get("X-Lab-Write") != "yes" {
				return media.ErrForbidden
			}
			return nil
		},
	}
	// Faults are selected at process startup only. The client cannot change
	// policy. Every request still goes through the framework and media routes.
	switch os.Getenv("FIXTURE_API_MODE") {
	case "":
	case "read-only":
		options.Mutation = nil
	case "unavailable":
		options.Factory = func(context.Context) (*media.Service, error) { return nil, fmt.Errorf("synthetic factory failure") }
	case "denied", "hidden", "conflict", "quota":
		fault := map[string]error{"denied": media.ErrForbidden, "hidden": media.ErrNotFound, "conflict": media.ErrConflict, "quota": media.ErrLimit}[os.Getenv("FIXTURE_API_MODE")]
		mc.Auth = media.AuthorizerFunc(func(context.Context, media.Actor, media.Action, media.Target) error { return fault })
		options.Factory = bridge.PostgreSQL(mc)
	default:
		return fmt.Errorf("unknown API fixture")
	}
	p := bridge.Configure(options).WithClientAPI(httpmedia.ClientOptions{
		ProxyBodyBytes: 8 << 20, ScannerBytes: 8 << 20,
		Origins: func(_ context.Context, a media.Actor) ([]media.OwnerRef, error) {
			if a != editor {
				return nil, media.ErrForbidden
			}
			return []media.OwnerRef{{Type: "team", ID: "one"}}, nil
		},
	})
	cfg := config.FromEnv(config.NewEnv(map[string]string{
		"APP_ENV": "production", "APP_NAME": "NVL integration host", "APP_KEY": os.Getenv("APP_KEY"),
		"APP_URL": os.Getenv("FIXTURE_ORIGIN"), "SESSION_DRIVER": "redis", "SESSION_SECURE_COOKIE": "true", "SESSION_COOKIE": "media_fixture_session",
		"REDIS_URL": os.Getenv("FIXTURE_REDIS"), "QUEUE_CONNECTION": "redis", "REDIS_QUEUE": "mediafixture", "CACHE_STORE": "memory", "FEATURE_STORE": "memory",
		"SERVER_HOST": "127.0.0.1", "SERVER_PORT": "18495",
	}))
	cfg.Database.URL = dsn
	app, err := laravel.New(laravel.Options{
		Config: cfg, Migrations: historical, Drivers: []db.Driver{lpg.Driver}, Packages: []laravel.Package{p},
		Users:      []laravel.UserProvider{laravel.Users[user](directory{user{digest: os.Getenv("FIXTURE_HASH")}})},
		Middleware: func(m *laravel.Middleware, _ *config.Config) { m.Web.Append(auth.Session[user]{}) },
		Routes: laravel.Routes{Web: func(r *routing.Router, _ *config.Config) {
			if isCatalog {
				editionRoutes(r, editor)
			}
			r.Post("/login", func(req *web.Request) *web.Response {
				if err := auth.Attempt(req, "editor@media.invalid", req.Header.Get("X-Test-Password"), false); err != nil {
					return web.Fail(err)
				}
				return web.Text("signed-in")
			})
			r.Post("/logout", func(req *web.Request) *web.Response {
				if err := auth.Logout(req); err != nil {
					return web.Fail(err)
				}
				return web.Text("signed-out")
			})
			r.Post("/dispatch", func(req *web.Request) *web.Response {
				if !auth.Check(req.Context()) {
					return web.Text("guest")
				}
				if _, err := queue.Dispatch(req.Context(), bridge.DrainJob{}); err != nil {
					return web.Fail(err)
				}
				return web.Text("queued")
			})
			r.Handle("GET /", http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				w.Header().Set("Content-Type", "text/plain")
				fmt.Fprint(w, "Laravel Go v0.4.0 / NVL integration host")
			}))
		}},
	})
	if err != nil {
		return err
	}
	defer app.Close()
	return app.Run(context.Background())
}
