// Package mediaweb serves an optional self-contained editor. Nothing is
// mounted automatically. Mount below a trailing slash with http.StripPrefix.
package mediaweb

import (
	"embed"
	"html/template"
	"net/http"
	"regexp"

	"github.com/nicolasvlachos/nvl-media/media"
)

// Options are host configuration. Authorize gates the shell and all scripts.
// Media operations still use their own authenticated, policy-checked routes.
type Options struct {
	APIBase   string
	Owner     media.OwnerRef
	Slot      string
	Authorize func(*http.Request) bool
}

//go:embed manager.html manager.css manager.mjs view.mjs media.mjs transport.mjs
var files embed.FS

func Manager(o Options) (http.Handler, error) {
	if !o.Owner.Valid() || o.Authorize == nil || !regexp.MustCompile(`^(/[A-Za-z0-9_-]+)+$`).MatchString(o.APIBase) || !regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9_-]{0,127}$`).MatchString(o.Slot) {
		return nil, media.ErrInvalid
	}
	page, err := template.ParseFS(files, "manager.html")
	if err != nil {
		return nil, err
	}
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Cache-Control", "private, no-store")
		w.Header().Set("X-Content-Type-Options", "nosniff")
		w.Header().Set("Referrer-Policy", "no-referrer")
		w.Header().Set("Content-Security-Policy", "default-src 'self'; base-uri 'none'; frame-ancestors 'none'; object-src 'none'; form-action 'self'")
		if !o.Authorize(r) {
			http.Error(w, "Forbidden", 403)
			return
		}
		if r.Method != "GET" && r.Method != "HEAD" {
			w.Header().Set("Allow", "GET, HEAD")
			w.WriteHeader(405)
			return
		}
		switch r.URL.Path {
		case "/", "/index.html":
			w.Header().Set("Content-Type", "text/html; charset=utf-8")
			_ = page.Execute(w, o)
			return
		case "/manager.css":
			w.Header().Set("Content-Type", "text/css; charset=utf-8")
		case "/manager.mjs", "/view.mjs", "/media.mjs", "/transport.mjs":
			w.Header().Set("Content-Type", "text/javascript; charset=utf-8")
		default:
			http.NotFound(w, r)
			return
		}
		b, e := files.ReadFile(r.URL.Path[1:])
		if e != nil {
			http.NotFound(w, r)
			return
		}
		_, _ = w.Write(b)
	}), nil
}
