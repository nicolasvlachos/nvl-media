// Package laravelmedia provides a real Laravel Go package around the
// framework-independent media service. It never silently grants permissions.
package laravelmedia

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"regexp"
	"slices"
	"strings"
	"time"

	"github.com/nicolasvlachos/nvl-media/media"
	"github.com/nicolasvlachos/nvl-media/media/database/postgres"
	"github.com/nicolasvlachos/nvl-media/media/httpmedia"
	laravel "go.laravel.com"
	"go.laravel.com/auth"
	"go.laravel.com/config"
	"go.laravel.com/console"
	"go.laravel.com/db"
	"go.laravel.com/routing"
	"go.laravel.com/schedule"
	"go.laravel.com/web"
)

// Factory is application-scoped. It must not retain request identity and
// should wrap media.ErrInvalid for permanent configuration errors.
type Factory func(context.Context) (*media.Service, error)
type Options struct {
	Service        *media.Service
	Factory        Factory
	Migrations     bool
	WorkerActor    *media.Actor
	ScheduleWorker bool
	// PruneUnusedAfter and PruneRevisionsAfter set the retention period for
	// nvl:media:prune. Zero keeps files. With ScheduleWorker, any positive
	// period also runs the command daily.
	PruneUnusedAfter    time.Duration
	PruneRevisionsAfter time.Duration
	// The package registers a download route only when explicitly configured.
	DownloadRoute string
	Actor         httpmedia.ActorResolver
	Signer        *media.LinkSigner
	// Signing builds a signer against the lazily resolved service.
	Signing *SigningOptions
	// PublicDownloadRoute is separate from authentication and only serves opted-in public attachments.
	PublicDownloadRoute  string
	InlineImages         bool
	InlinePDFs           bool
	OnStreamError        func(*http.Request, error)
	APIBase              string
	Mutation             httpmedia.MutationGuard
	MaxUploadBytes       int64
	MaxFormOverheadBytes int64
	FormTempDir          string
	MaxJSONBytes         int64
	DownloadMiddleware   []web.Middleware
	PublicMiddleware     []web.Middleware
	APIMiddleware        []web.Middleware
}

func (o Options) apiOptions(svc *media.Service, signer *media.LinkSigner) httpmedia.APIOptions {
	return httpmedia.APIOptions{
		Service: svc, Actor: o.Actor, Mutation: o.Mutation, Signer: signer,
		MaxUploadBytes: o.MaxUploadBytes, MaxJSONBytes: o.MaxJSONBytes,
		MaxFormOverheadBytes: o.MaxFormOverheadBytes, FormTempDir: o.FormTempDir,
	}
}

type SigningOptions struct {
	Secret     []byte
	Endpoint   string
	MaximumTTL time.Duration
}
type Package struct {
	options Options
	client  *httpmedia.ClientOptions
}

// WithClientAPI returns an independent registration with four extra read routes.
// Resource URLs use this package's authenticated DownloadRoute.
func (p *Package) WithClientAPI(c httpmedia.ClientOptions) *Package {
	c.DownloadPath = p.options.DownloadRoute
	return &Package{options: p.options, client: &c}
}

func New(service *media.Service) *Package { return Configure(Options{Service: service}) }
func Configure(o Options) *Package {
	if o.WorkerActor != nil {
		a := *o.WorkerActor
		o.WorkerActor = &a
	}
	if o.Signing != nil {
		sign := *o.Signing
		sign.Secret = slices.Clone(sign.Secret)
		o.Signing = &sign
	}
	o.DownloadMiddleware = slices.Clone(o.DownloadMiddleware)
	o.PublicMiddleware = slices.Clone(o.PublicMiddleware)
	o.APIMiddleware = slices.Clone(o.APIMiddleware)
	return &Package{options: o}
}

var _ laravel.Package = (*Package)(nil)

type runtimeService struct {
	client   *httpmedia.ClientOptions
	initGate chan struct{}
	retryAt  time.Time
	backoff  time.Duration
	options  Options
	svc      *media.Service
	signer   *media.LinkSigner
	api      http.Handler
	err      error
}

func (p *Package) Register(app *laravel.Registrar) error {
	if p == nil || (p.options.Service == nil) == (p.options.Factory == nil) {
		return fmt.Errorf("nvl media: configure exactly one service or factory")
	}
	o := p.options
	if p.client != nil && (o.APIBase == "" || p.client.Validate() != nil) {
		return fmt.Errorf("%w: client requires API and download mounts", media.ErrInvalid)
	}
	if o.WorkerActor != nil && !o.WorkerActor.Valid() {
		return fmt.Errorf("nvl media: invalid worker actor")
	}
	if o.ScheduleWorker && o.WorkerActor == nil {
		return fmt.Errorf("nvl media: schedule requires worker actor")
	}
	if o.PruneUnusedAfter < 0 || o.PruneRevisionsAfter < 0 {
		return fmt.Errorf("nvl media: negative retention period")
	}
	prune := o.PruneUnusedAfter > 0 || o.PruneRevisionsAfter > 0
	if prune && o.WorkerActor == nil {
		return fmt.Errorf("nvl media: retention requires worker actor")
	}
	if o.Signer != nil && o.Signing != nil {
		return fmt.Errorf("nvl media: configure signer or signing options, not both")
	}
	if o.Signer != nil && (o.Service == nil || !o.Signer.BoundTo(o.Service)) {
		return fmt.Errorf("nvl media: prebuilt signer requires matching explicit service")
	}
	if o.Signing != nil {
		if o.DownloadRoute == "" {
			return fmt.Errorf("nvl media: signed delivery requires download route")
		}
		if len(o.Signing.Secret) < 32 || len(o.Signing.Secret) > 256 || o.Signing.MaximumTTL < time.Second || o.Signing.MaximumTTL > time.Hour {
			return fmt.Errorf("nvl media: invalid signing options")
		}
	}
	used := map[string]bool{}
	for _, v := range []string{o.DownloadRoute, o.PublicDownloadRoute, o.APIBase} {
		if v == "" {
			continue
		}
		if !routePath.MatchString(v) || used[v] {
			return fmt.Errorf("nvl media: invalid or duplicate route %q", v)
		}
		used[v] = true
	}
	if o.APIBase != "" && (strings.HasPrefix(o.DownloadRoute, o.APIBase+"/") || strings.HasPrefix(o.PublicDownloadRoute, o.APIBase+"/")) {
		return fmt.Errorf("nvl media: API prefix overlaps delivery route")
	}
	if o.Actor == nil {
		o.Actor = LaravelActor("user")
	}
	var limits web.Limits
	if o.APIBase != "" {
		body, uploads, err := o.apiOptions(nil, nil).RequestLimits()
		if err != nil {
			return fmt.Errorf("nvl media: invalid API limits: %w", err)
		}
		limits = web.Limits{Body: body, Uploads: uploads}
	}
	app.Services(&runtimeService{options: o, client: p.client, initGate: make(chan struct{}, 1)})
	if o.Migrations {
		// Run within Laravel's own migration transaction, using its current
		// primary transaction. No nested independent migration transaction.
		for _, m := range postgres.Migrations() {
			app.Migrations(db.Migration{Name: m.Name, Run: func(ctx context.Context) error {
				conn := db.From(ctx)
				if conn.Dialect() != db.Postgres {
					return fmt.Errorf("nvl media migrations require PostgreSQL")
				}
				return m.Apply(ctx, conn)
			}})
		}
	}
	if o.WorkerActor != nil {
		app.Jobs(DrainJob{})
		app.Commands(&drainCommand{}, &reconcileCommand{}, &doctorCommand{}, &rebuildCommand{}, &pruneCommand{unused: o.PruneUnusedAfter, revisions: o.PruneRevisionsAfter})
		if o.ScheduleWorker {
			app.Schedule(func(_ context.Context, s *schedule.Schedule) {
				s.Command("nvl:media:drain").EveryMinute()
				s.Command("nvl:media:reconcile").EveryMinute()
				if prune {
					s.Command("nvl:media:prune").Daily()
				}
			})
		}
	}
	if o.DownloadRoute != "" || o.PublicDownloadRoute != "" || o.APIBase != "" {
		app.Web(func(r *routing.Router, _ *config.Config) {
			if o.DownloadRoute != "" {
				handler := http.HandlerFunc(func(w http.ResponseWriter, req *http.Request) {
					rt, e := resolveRuntime(req.Context())
					if e != nil {
						http.Error(w, "media unavailable", 503)
						return
					}
					httpmedia.Handler(httpmedia.Options{Service: rt.svc, Actor: o.Actor, Signer: rt.signer, InlineImages: o.InlineImages, InlinePDFs: o.InlinePDFs, OnStreamError: o.OnStreamError}).ServeHTTP(w, req)
				})
				r.Handle("GET "+o.DownloadRoute, handler).Middleware(o.DownloadMiddleware...)
				r.Handle("HEAD "+o.DownloadRoute, handler).Middleware(o.DownloadMiddleware...)
			}
			if o.PublicDownloadRoute != "" {
				handler := http.HandlerFunc(func(w http.ResponseWriter, req *http.Request) {
					rt, e := resolveRuntime(req.Context())
					if e != nil {
						http.Error(w, "media unavailable", 503)
						return
					}
					httpmedia.Handler(httpmedia.Options{Service: rt.svc, PublicOnly: true, InlineImages: o.InlineImages, InlinePDFs: o.InlinePDFs, OnStreamError: o.OnStreamError}).ServeHTTP(w, req)
				})
				r.Handle("GET "+o.PublicDownloadRoute, handler).Middleware(o.PublicMiddleware...)
				r.Handle("HEAD "+o.PublicDownloadRoute, handler).Middleware(o.PublicMiddleware...)
			}
			if o.APIBase != "" {
				r.Handle(o.APIBase+"/{media_path...}", http.HandlerFunc(func(w http.ResponseWriter, req *http.Request) {
					rt, e := resolveRuntime(req.Context())
					if e != nil {
						httpmedia.Unavailable(w, req)
						return
					}
					rt.api.ServeHTTP(w, req)
				})).Limits(limits).Middleware(o.APIMiddleware...)
			}
		})
	}

	return nil
}

var routePath = regexp.MustCompile(`^(/[A-Za-z0-9_-]+)+$`)

// Serialize construction, including retries, and publish only a complete
// runtime. Fields used by requests never change after successful publication.
func resolveRuntime(ctx context.Context) (*runtimeService, error) {
	r := laravel.ServicesOf[*runtimeService](ctx)
	// A waiting request may expire without disrupting the application's
	// shared initialization or changing its retry schedule.
	select {
	case r.initGate <- struct{}{}:
		defer func() { <-r.initGate }()
	case <-ctx.Done():
		return nil, ctx.Err()
	}
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	if r.svc != nil {
		return r, nil
	}
	if r.err != nil && (r.retryAt.IsZero() || time.Now().Before(r.retryAt)) {
		return nil, r.err
	}
	r.retryAt = time.Time{}
	o := r.options
	svc := o.Service
	if svc == nil {
		init, cancel := context.WithTimeout(context.WithoutCancel(ctx), 30*time.Second)
		defer cancel()
		svc, r.err = o.Factory(init)
		if r.err != nil {
			if !errors.Is(r.err, media.ErrInvalid) {
				r.backoff = min(30*time.Second, max(time.Second, 2*r.backoff))
				r.retryAt = time.Now().Add(r.backoff)
			}
			return nil, r.err
		}
		if svc == nil {
			r.err = fmt.Errorf("nvl media: factory returned nil")
			return nil, r.err
		}
	}
	signer := o.Signer
	if c := o.Signing; c != nil {
		endpoint := c.Endpoint
		if endpoint == "" {
			endpoint = o.DownloadRoute
		}
		signer, r.err = media.NewLinkSigner(svc, c.Secret, endpoint, c.MaximumTTL)
		if r.err != nil {
			return nil, r.err
		}
	}
	if o.APIBase != "" {
		var handler http.Handler
		var err error
		if r.client != nil {
			handler, err = httpmedia.NewClientAPI(o.apiOptions(svc, signer), *r.client)
		} else {
			handler, err = httpmedia.NewAPI(o.apiOptions(svc, signer))
		}
		if err != nil {
			r.err = err
			return nil, err
		}
		r.api = http.StripPrefix(o.APIBase, handler)
	}
	r.svc, r.signer = svc, signer
	return r, nil
}

// Direct lookups historically accept an already-cancelled app scope as
// a service locator. HTTP handlers always use the live request context.
// A lookup begun with a live context can abandon an in-progress wait.
func applicationRuntime(ctx context.Context) (*runtimeService, error) {
	if ctx.Err() != nil {
		ctx = context.WithoutCancel(ctx)
	}
	return resolveRuntime(ctx)
}

// Resolve lazily constructs one service per application. Non-configuration
// factory failures retry on demand after a bounded exponential delay.
func Resolve(ctx context.Context) (*media.Service, error) {
	r, err := applicationRuntime(ctx)
	if err != nil {
		return nil, err
	}
	return r.svc, nil
}

func ResolveSigner(ctx context.Context) (*media.LinkSigner, error) {
	r, e := applicationRuntime(ctx)
	if e != nil {
		return nil, e
	}
	if r.signer == nil {
		return nil, media.ErrNotFound
	}
	return r.signer, nil
}
func From(ctx context.Context) *media.Service {
	s, e := Resolve(ctx)
	if e != nil {
		panic(e)
	}
	return s
}

// PostgreSQL builds a factory using the Laravel application's primary *sql.DB.
// Relational changes and queued completions enlist in Laravel owner transactions.
func PostgreSQL(c media.Config) Factory { return PostgreSQLWithWriterLimit(c, 0) }

// PostgreSQLWithWriterLimit limits standalone mutations per service. Zero
// disables admission control. Enlisted owner transactions retain their locks.
func PostgreSQLWithWriterLimit(c media.Config, limit int) Factory {
	return func(ctx context.Context) (*media.Service, error) {
		conn := db.From(ctx)
		if conn.Dialect() != db.Postgres {
			return nil, fmt.Errorf("%w: PostgreSQL required", media.ErrInvalid)
		}
		writer := conn.Writer()
		pool := writer.Pool()
		cfg := c
		repo := postgres.New(pool)
		if limit != 0 {
			var err error
			repo, err = postgres.NewWithWriterLimit(pool, limit)
			if err != nil {
				return nil, err
			}
		}
		cfg.Repo = &ownerRepository{Repository: repo, pool: pool, conn: writer, events: c.BeforeCommit != nil}
		return media.New(cfg)
	}
}
func LaravelActor(alias string) httpmedia.ActorResolver {
	return func(r *http.Request) (media.Actor, error) {
		id := auth.ID(r.Context())
		if id == "" || !auth.Check(r.Context()) {
			return media.Actor{}, media.ErrForbidden
		}
		return media.Actor{Type: alias, ID: id}, nil
	}
}

// Marshal only the empty wake-up event. Worker identity is host configuration,
// never a client-controlled field on a queued job.
type DrainJob struct{}

func (DrainJob) JobName() string                  { return "nvl.media.drain" }
func (DrainJob) Handle(ctx context.Context) error { _, e := drain(ctx, 50); return e }
func worker(ctx context.Context) (*media.Service, media.Actor, error) {
	r := laravel.ServicesOf[*runtimeService](ctx)
	if r.options.WorkerActor == nil {
		return nil, media.Actor{}, media.ErrForbidden
	}
	s, e := Resolve(ctx)
	return s, *r.options.WorkerActor, e
}

type drainReport struct {
	succeeded, obsolete, retrying, failed int
}

func drain(ctx context.Context, n int) (drainReport, error) {
	var report drainReport
	s, a, e := worker(ctx)
	if e != nil {
		return report, e
	}
	for i := 0; i < n; i++ {
		result, e := s.RunNext(ctx, a)
		if e != nil {
			return report, e
		}
		if !result.Found {
			break
		}
		switch result.Job.State {
		case media.JobSucceeded:
			if result.Job.FailureCode == "obsolete" {
				report.obsolete++
			} else {
				report.succeeded++
			}
		case media.JobPending:
			report.retrying++
		case media.JobFailed:
			report.failed++
		default:
			return report, fmt.Errorf("nvl media: unexpected job outcome")
		}
	}
	if report.failed > 0 {
		return report, fmt.Errorf("nvl media: %d terminal job failures", report.failed)
	}
	return report, nil
}

type drainCommand struct{}

func (*drainCommand) Name() string        { return "nvl:media:drain" }
func (*drainCommand) Description() string { return "Drain a bounded batch of durable media jobs" }
func (*drainCommand) Run(ctx context.Context, c *console.Console) error {
	r, e := drain(ctx, 100)
	c.Linef("Media jobs succeeded=%d obsolete=%d retrying=%d failed=%d", r.succeeded, r.obsolete, r.retrying, r.failed)
	return e
}

type reconcileCommand struct{}

func (*reconcileCommand) Name() string { return "nvl:media:reconcile" }
func (*reconcileCommand) Description() string {
	return "Recover expired media stages and prune expired upload sessions"
}
func (*reconcileCommand) Run(ctx context.Context, c *console.Console) error {
	s, a, e := worker(ctx)
	if e != nil {
		return e
	}
	pruned, e := s.PruneMultipart(ctx, a, 100)
	if e != nil {
		return e
	}
	out, e := s.Reconcile(ctx, a, 100)
	c.Linef("Pruned %d sessions; examined %d objects, removed %d, failed %d", pruned, out.Examined, out.Removed, out.Failed)
	if e == nil && out.Failed > 0 {
		e = fmt.Errorf("nvl media: object cleanup incomplete")
	}
	return e
}

type doctorCommand struct{}

func (*doctorCommand) Name() string { return "nvl:media:doctor" }
func (*doctorCommand) Description() string {
	return "Check media configuration, repository, storage and supported processor codecs"
}
func (*doctorCommand) Run(ctx context.Context, c *console.Console) error {
	s, a, e := worker(ctx)
	if e != nil {
		return e
	}
	checks, e := s.Doctor(ctx, a)
	if e != nil {
		return e
	}
	ok := true
	for _, v := range checks {
		c.Linef("%s: %t — %s", v.Name, v.Passed, v.Detail)
		ok = ok && v.Passed
	}
	if !ok {
		return fmt.Errorf("nvl media: doctor checks failed")
	}
	return nil
}
