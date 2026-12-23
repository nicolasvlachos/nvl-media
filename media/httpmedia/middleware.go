package httpmedia

import (
	"context"
	"errors"
	"github.com/nicolasvlachos/nvl-media/media"
	"net/http"
)

type actorKey struct{}

// ActorFromContext returns the verified actor installed by Authenticate.
func ActorFromContext(ctx context.Context) (media.Actor, bool) {
	a, ok := ctx.Value(actorKey{}).(media.Actor)
	return a, ok && a.Valid()
}

// Authenticate rejects unauthenticated/invalid actors before handler work.
func Authenticate(resolve ActorResolver) func(http.Handler) http.Handler {
	return func(next http.Handler) http.Handler {
		return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			if resolve == nil {
				writeError(w, http.StatusUnauthorized, "unauthenticated")
				return
			}
			a, e := resolve(r)
			if e != nil || !a.Valid() {
				writeError(w, http.StatusUnauthorized, "unauthenticated")
				return
			}
			next.ServeHTTP(w, r.WithContext(context.WithValue(r.Context(), actorKey{}, a)))
		})
	}
}

// ContextActor allows a delivery handler nested beneath Authenticate to reuse
// the verified identity without resolving credentials a second time.
func ContextActor(r *http.Request) (media.Actor, error) {
	a, ok := ActorFromContext(r.Context())
	if !ok {
		return media.Actor{}, media.ErrForbidden
	}
	return a, nil
}

// MutationGuard explicitly admits state-changing HTTP requests. Cookie-based
// hosts must supply CSRF verification; token-based hosts must verify that
// the trusted authentication mechanism really uses a non-cookie bearer token.
type MutationGuard func(*http.Request) error

func ProtectMutations(guard MutationGuard) func(http.Handler) http.Handler {
	return func(next http.Handler) http.Handler {
		return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			switch r.Method {
			case http.MethodGet, http.MethodHead:
			default:
				if guard == nil {
					writeError(w, http.StatusMethodNotAllowed, "writes_disabled")
					return
				}
				if e := guard(r); e != nil {
					writeError(w, http.StatusForbidden, "mutation_denied")
					return
				}
			}
			next.ServeHTTP(w, r)
		})
	}
}

// Unavailable sends the management API error contract when a host cannot
// initialize the service. File delivery uses its own response format.
func Unavailable(w http.ResponseWriter, r *http.Request) {
	SecurityHeaders(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		writeError(w, http.StatusServiceUnavailable, "media_unavailable")
	})).ServeHTTP(w, r)
}

func methodError(w http.ResponseWriter, e error) {
	var limit *http.MaxBytesError
	switch {
	case errors.As(e, &limit), errors.Is(e, media.ErrLimit):
		writeError(w, http.StatusRequestEntityTooLarge, "limit_exceeded")
	case errors.Is(e, media.ErrInvalid):
		writeError(w, http.StatusBadRequest, "invalid_request")
	case errors.Is(e, media.ErrForbidden):
		writeError(w, http.StatusForbidden, "forbidden")
	case errors.Is(e, media.ErrNotFound):
		writeError(w, http.StatusNotFound, "not_found")
	case errors.Is(e, media.ErrInUse):
		writeError(w, http.StatusConflict, "asset_in_use")
	case errors.Is(e, media.ErrStale):
		writeError(w, http.StatusConflict, "stale_revision")
	case errors.Is(e, media.ErrConflict), errors.Is(e, media.ErrObjectExists):
		writeError(w, http.StatusConflict, "conflict")
	default:
		writeError(w, http.StatusServiceUnavailable, "media_unavailable")
	}
}
