package httpin_test

import (
	"bufio"
	"context"
	"fmt"
	"io"
	"log/slog"
	"net"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"testing/fstest"
	"time"

	"github.com/arabiabeds/channel-manager/internal/admin"
	"github.com/arabiabeds/channel-manager/internal/httpin"
	"github.com/arabiabeds/channel-manager/internal/store"
)

// tagged answers with a fixed status and records that it was reached.
type tagged struct {
	mu   sync.Mutex
	hits []string
	code int
}

func (h *tagged) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	h.mu.Lock()
	h.hits = append(h.hits, r.Method+" "+r.URL.Path)
	h.mu.Unlock()
	w.WriteHeader(h.code)
}

func (h *tagged) count() int {
	h.mu.Lock()
	defer h.mu.Unlock()
	return len(h.hits)
}

func serve(h http.Handler, method, target string) int {
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, httptest.NewRequest(method, target, strings.NewReader(`{}`)))
	return rec.Code
}

// Without an admin handler, NewWithAdmin answers every request exactly as
// New does, and nothing exists under /api/.
func TestNoAdminRoutesAsBefore(t *testing.T) {
	methods := []string{"GET", "HEAD", "POST", "PUT", "DELETE", "PATCH", "OPTIONS"}
	paths := []string{"/healthz", "/readyz", "/hub/events", "/", "/index.html", "/api/", "/api/login", "/api/session",
		"/api/hotels", "/api/hotels/1/enabled", "/assets/x.js", "/nope", "//healthz", "/healthz/"}
	for _, withHub := range []bool{false, true} {
		for _, m := range methods {
			for _, p := range paths {
				hubA := &tagged{code: http.StatusAccepted}
				hubB := &tagged{code: http.StatusAccepted}
				var ha, hb http.Handler
				if withHub {
					ha, hb = hubA, hubB
				}
				old := serve(httpin.New(pingOK, ha), m, p)
				got := serve(httpin.NewWithAdmin(pingOK, hb, nil), m, p)
				if got != old {
					t.Errorf("hub=%v %s %s: NewWithAdmin(nil) = %d; New = %d", withHub, m, p, got, old)
				}
				if strings.HasPrefix(p, "/api/") && got >= 200 && got < 300 {
					t.Errorf("hub=%v %s %s = %d without admin; want nothing under /api/", withHub, m, p, got)
				}
			}
		}
	}
}

// With an admin handler, the service's own routes keep precedence and the
// admin handler only gets GET and POST /api/... and GET on other paths.
func TestAdminRouting(t *testing.T) {
	hub := &tagged{code: http.StatusAccepted}
	ui := &tagged{code: http.StatusTeapot}
	h := httpin.NewWithAdmin(pingOK, hub, ui)

	if got := serve(h, "GET", "/healthz"); got != 200 {
		t.Errorf("GET /healthz = %d", got)
	}
	if got := serve(h, "GET", "/readyz"); got != 200 {
		t.Errorf("GET /readyz = %d", got)
	}
	if got := serve(httpin.NewWithAdmin(pingFail, hub, ui), "GET", "/readyz"); got != 503 {
		t.Errorf("GET /readyz with failing DB = %d; want 503", got)
	}
	if got := serve(h, "POST", "/hub/events"); got != http.StatusAccepted || hub.count() != 1 {
		t.Errorf("POST /hub/events = %d, hub hits %d; want the hub", got, hub.count())
	}
	if ui.count() != 0 {
		t.Fatalf("admin reached by service routes: %v", ui.hits)
	}

	for _, c := range []struct {
		method, path string
		admin        bool
	}{
		{"GET", "/api/session", true},
		{"POST", "/api/login", true},
		{"HEAD", "/api/session", true},
		{"GET", "/", true},
		{"GET", "/hotels/3", true},
		{"PUT", "/api/hotels/1/enabled", false},
		{"DELETE", "/api/incidents/1", false},
		{"PATCH", "/api/hotels/1/enabled", false},
		{"POST", "/", false},
		{"POST", "/hotels", false},
		{"PUT", "/", false},
	} {
		before := ui.count()
		got := serve(h, c.method, c.path)
		reached := ui.count() > before
		if reached != c.admin {
			t.Errorf("%s %s: admin reached = %v (status %d); want %v", c.method, c.path, reached, got, c.admin)
		}
		if !c.admin && got >= 200 && got < 300 {
			t.Errorf("%s %s = %d; want non-2xx", c.method, c.path, got)
		}
	}

	// Without a hub, POST /hub/events must not fall through to the admin app.
	ui2 := &tagged{code: http.StatusTeapot}
	h2 := httpin.NewWithAdmin(pingOK, nil, ui2)
	if got := serve(h2, "POST", "/hub/events"); (got >= 200 && got < 300) || ui2.count() != 0 {
		t.Errorf("POST /hub/events without hub, with admin = %d, admin hits %d; want non-2xx, 0", got, ui2.count())
	}
}

// writeStore is an admin.Store whose writes are counted. Reads that the
// tests below never reach are left to the embedded nil interface.
type writeStore struct {
	admin.Store
	mu     sync.Mutex
	writes []string
}

func (s *writeStore) note(w string) {
	s.mu.Lock()
	s.writes = append(s.writes, w)
	s.mu.Unlock()
}

func (s *writeStore) n() int {
	s.mu.Lock()
	defer s.mu.Unlock()
	return len(s.writes)
}

func (s *writeStore) SetHotelEnabled(context.Context, int64, bool, bool) error {
	s.note("enabled")
	return store.ErrNotFound
}

func (s *writeStore) RetryReservation(context.Context, string, int) error {
	s.note("retry")
	return store.ErrNotFound
}

func (s *writeStore) ResolveIncident(context.Context, int64) error {
	s.note("resolve")
	return store.ErrNotFound
}

// Over a real listener, raw request lines that try to reach a write without
// X-CM-Request (other methods, unclean paths, absolute-form targets) never
// reach the store.
func TestWriteHeaderCheckOverTheWire(t *testing.T) {
	const pw = "a long enough admin password"
	st := &writeStore{}
	ui := fstest.MapFS{"index.html": {Data: []byte("<!doctype html>")}}
	h := httpin.NewWithAdmin(pingOK, nil, admin.Handler(st, pw, ui, admin.Info{}, slog.New(slog.NewTextHandler(io.Discard, nil))))
	srv := httptest.NewServer(h)
	defer srv.Close()

	// Sign in properly.
	req, _ := http.NewRequest("POST", srv.URL+"/api/login", strings.NewReader(`{"password":"`+pw+`"}`))
	req.Header.Set("X-CM-Request", "1")
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	_ = resp.Body.Close()
	var tok string
	for _, c := range resp.Cookies() {
		if c.Name == "cm_session" {
			tok = c.Value
		}
	}
	if resp.StatusCode != 200 || tok == "" {
		t.Fatalf("login: %d, token %q", resp.StatusCode, tok)
	}

	// With the header the write reaches the store (the stub says 404).
	req, _ = http.NewRequest("POST", srv.URL+"/api/incidents/1/resolve", nil)
	req.Header.Set("X-CM-Request", "1")
	req.AddCookie(&http.Cookie{Name: "cm_session", Value: tok})
	resp, err = http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	_ = resp.Body.Close()
	if st.n() != 1 {
		t.Fatalf("control write not reached: %d writes, status %d", st.n(), resp.StatusCode)
	}

	host := strings.TrimPrefix(srv.URL, "http://")
	targets := []string{
		"/api/incidents/1/resolve", "/api/incidents/1/resolve/", "//api/incidents/1/resolve", "/api//incidents/1/resolve",
		"/api/./incidents/1/resolve", "/x/../api/incidents/1/resolve", "/api/incidents/1/resolve?a=b",
		"/%61pi/incidents/1/resolve", "/api/incidents/%31/resolve", "/API/incidents/1/resolve",
		"http://" + host + "/api/incidents/1/resolve", "/api/hotels/1/enabled", "/api/reservations/A/1/retry",
		"/api/incidents/1/resolve#x", "/api/incidents/1/resolve;x",
	}
	methods := []string{"POST", "post", "PUT", "PATCH", "DELETE", "GET", "OPTIONS", "PROPFIND"}
	for _, m := range methods {
		for _, tgt := range targets {
			before := st.n()
			status := rawRequest(t, host, m, tgt, tok, `{"enabled":true}`)
			if st.n() != before {
				t.Errorf("%s %s without X-CM-Request reached the store (status %d)", m, tgt, status)
			}
		}
	}
}

// rawRequest sends one request line exactly as given and returns the status.
func rawRequest(t *testing.T, host, method, target, tok, body string) int {
	t.Helper()
	c, err := net.DialTimeout("tcp", host, 5*time.Second)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = c.Close() }()
	_ = c.SetDeadline(time.Now().Add(5 * time.Second))
	fmt.Fprintf(c, "%s %s HTTP/1.1\r\nHost: %s\r\nCookie: cm_session=%s\r\nContent-Type: application/json\r\nContent-Length: %d\r\nConnection: close\r\n\r\n%s",
		method, target, host, tok, len(body), body)
	resp, err := http.ReadResponse(bufio.NewReader(c), nil)
	if err != nil {
		return 0
	}
	_ = resp.Body.Close()
	return resp.StatusCode
}
