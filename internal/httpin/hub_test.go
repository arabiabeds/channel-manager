package httpin_test

import (
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/arabiabeds/channel-manager/internal/httpin"
)

func TestHubRouteWithHandler(t *testing.T) {
	var hits int
	hub := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		hits++
		w.WriteHeader(http.StatusAccepted)
	})
	h := httpin.New(pingOK, hub)

	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, httptest.NewRequest(http.MethodPost, "/hub/events", strings.NewReader(`{}`)))
	if hits != 1 || rec.Code != http.StatusAccepted {
		t.Fatalf("POST /hub/events: hub hits = %d, status = %d; want 1, 202", hits, rec.Code)
	}
	for _, p := range []string{"/healthz", "/readyz"} {
		if got := do(t, h, http.MethodGet, p); got != http.StatusOK {
			t.Errorf("GET %s = %d with hub handler; want 200", p, got)
		}
	}
}

func TestHubRouteWithoutHandler(t *testing.T) {
	h := httpin.New(pingOK, nil)
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, httptest.NewRequest(http.MethodPost, "/hub/events", strings.NewReader(`{}`)))
	if rec.Code >= 200 && rec.Code < 300 {
		t.Fatalf("POST /hub/events without hub handler = %d; want non-2xx", rec.Code)
	}
	for _, p := range []string{"/healthz", "/readyz"} {
		if got := do(t, h, http.MethodGet, p); got != http.StatusOK {
			t.Errorf("GET %s = %d without hub handler; want 200", p, got)
		}
	}
}
