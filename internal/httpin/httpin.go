// Package httpin is the inbound HTTP surface.
package httpin

import (
	"context"
	"net/http"
	"time"
)

// Pinger reports whether the database is reachable.
type Pinger interface {
	Ping(ctx context.Context) error
}

// New returns the HTTP handler: GET /healthz and GET /readyz, and, when hub
// is not nil, POST /hub/events.
func New(p Pinger, hub http.Handler) http.Handler { return NewWithAdmin(p, hub, nil) }

// NewWithAdmin is New plus, when admin is not nil, the admin interface: its
// API on GET and POST /api/ and its app on every other GET path. The routes
// above keep precedence; only a path none of them has reaches admin.
func NewWithAdmin(p Pinger, hub, admin http.Handler) http.Handler {
	mux := http.NewServeMux()
	mux.HandleFunc("GET /healthz", func(w http.ResponseWriter, _ *http.Request) {
		_, _ = w.Write([]byte("ok"))
	})
	mux.HandleFunc("GET /readyz", func(w http.ResponseWriter, r *http.Request) {
		ctx, cancel := context.WithTimeout(r.Context(), 2*time.Second)
		defer cancel()
		if err := p.Ping(ctx); err != nil {
			http.Error(w, "not ready", http.StatusServiceUnavailable)
			return
		}
		_, _ = w.Write([]byte("ok"))
	})
	if hub != nil {
		mux.Handle("POST /hub/events", hub)
	}
	if admin != nil {
		mux.Handle("GET /api/", admin)
		mux.Handle("POST /api/", admin)
		mux.Handle("GET /", admin)
	}
	return mux
}
