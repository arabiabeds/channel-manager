package httpin_test

import (
	"context"
	"errors"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"

	"github.com/arabiabeds/channel-manager/internal/httpin"
)

type pingFunc func(ctx context.Context) error

func (f pingFunc) Ping(ctx context.Context) error { return f(ctx) }

var (
	pingOK   = pingFunc(func(context.Context) error { return nil })
	pingFail = pingFunc(func(context.Context) error { return errors.New("db down") })
	// pingBlock waits until its context ends, like a DB that never answers.
	pingBlock = pingFunc(func(ctx context.Context) error { <-ctx.Done(); return ctx.Err() })
)

func do(t *testing.T, h http.Handler, method, path string) int {
	t.Helper()
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, httptest.NewRequest(method, path, nil))
	return rec.Code
}

func TestEndpoints(t *testing.T) {
	tests := []struct {
		name   string
		pinger httpin.Pinger
		path   string
		want   int
	}{
		{"healthz ok", pingOK, "/healthz", 200},
		{"healthz pinger fails", pingFail, "/healthz", 200},
		{"healthz pinger blocks", pingBlock, "/healthz", 200},
		{"readyz ok", pingOK, "/readyz", 200},
		{"readyz pinger fails", pingFail, "/readyz", 503},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			if got := do(t, httpin.New(tc.pinger, nil), http.MethodGet, tc.path); got != tc.want {
				t.Fatalf("GET %s = %d; want %d", tc.path, got, tc.want)
			}
		})
	}
}

func TestReadyzBlockingPingTimesOut(t *testing.T) {
	var deadline time.Time
	var hasDeadline bool
	p := pingFunc(func(ctx context.Context) error {
		deadline, hasDeadline = ctx.Deadline()
		<-ctx.Done()
		return ctx.Err()
	})
	h := httpin.New(p, nil)

	done := make(chan int, 1)
	start := time.Now()
	go func() { done <- do(t, h, http.MethodGet, "/readyz") }()
	select {
	case code := <-done:
		if code != http.StatusServiceUnavailable {
			t.Fatalf("readyz with blocking ping = %d; want 503", code)
		}
		if el := time.Since(start); el > 3*time.Second {
			t.Fatalf("readyz took %v; want about 2s", el)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("readyz hung with a blocking pinger")
	}
	if !hasDeadline {
		t.Fatal("Ping context has no deadline")
	}
	if d := deadline.Sub(start); d > 2500*time.Millisecond {
		t.Fatalf("Ping deadline %v after request; want <= ~2s", d)
	}
}

func TestNonGETIsNot200(t *testing.T) {
	methods := []string{http.MethodPost, http.MethodPut, http.MethodDelete, http.MethodPatch, http.MethodOptions}
	for _, path := range []string{"/healthz", "/readyz"} {
		for _, m := range methods {
			t.Run(m+" "+path, func(t *testing.T) {
				if got := do(t, httpin.New(pingOK, nil), m, path); got == http.StatusOK {
					t.Fatalf("%s %s = 200; want non-200", m, path)
				}
			})
		}
	}
}

func TestUnknownPathIs404(t *testing.T) {
	if got := do(t, httpin.New(pingOK, nil), http.MethodGet, "/nope"); got != http.StatusNotFound {
		t.Fatalf("GET /nope = %d; want 404", got)
	}
}
