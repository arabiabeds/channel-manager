package admin

import (
	"bytes"
	"context"
	"crypto/tls"
	"encoding/json"
	"errors"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"testing/fstest"
	"time"

	"github.com/arabiabeds/channel-manager/internal/store"
)

const testPassword = "correct horse battery staple"

// fakeStore records what the handlers asked for. Every method returns err
// when set, else the canned values.
type fakeStore struct {
	mu    sync.Mutex
	calls []string
	err   error

	resFilter   store.ReservationFilter
	incFilters  []store.IncidentFilter
	evFilter    store.EventFilter
	enabledArgs []any
	retryArgs   []any
	resolveArgs []int64
	stopArgs    []any
	eventArgs   []string
	hotel       store.AdminHotelDetail
}

func (f *fakeStore) rec(name string) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.calls = append(f.calls, name)
	return f.err
}

func (f *fakeStore) called(name string) bool {
	f.mu.Lock()
	defer f.mu.Unlock()
	for _, c := range f.calls {
		if c == name {
			return true
		}
	}
	return false
}

func (f *fakeStore) writes() []string {
	f.mu.Lock()
	defer f.mu.Unlock()
	var out []string
	for _, c := range f.calls {
		switch c {
		case "SetHotelEnabled", "RetryReservation", "ResolveIncident":
			out = append(out, c)
		}
	}
	return out
}

func (f *fakeStore) AdminOverview(context.Context) (store.AdminOverview, error) {
	return store.AdminOverview{HotelsTotal: 3}, f.rec("AdminOverview")
}
func (f *fakeStore) AdminHotels(context.Context) ([]store.AdminHotel, error) {
	return []store.AdminHotel{{ID: 1, Name: "H"}}, f.rec("AdminHotels")
}
func (f *fakeStore) AdminHotel(_ context.Context, id int64) (store.AdminHotelDetail, error) {
	h := f.hotel
	h.ID = id
	return h, f.rec("AdminHotel")
}
func (f *fakeStore) SetHotelEnabled(_ context.Context, id int64, enabled, closeSale bool) error {
	f.mu.Lock()
	f.enabledArgs = []any{id, enabled, closeSale}
	f.mu.Unlock()
	return f.rec("SetHotelEnabled")
}
func (f *fakeStore) AdminReservations(_ context.Context, fl store.ReservationFilter) ([]store.AdminReservation, bool, error) {
	f.mu.Lock()
	f.resFilter = fl
	f.mu.Unlock()
	return []store.AdminReservation{}, false, f.rec("AdminReservations")
}
func (f *fakeStore) AdminReservation(_ context.Context, code string, seq int) (store.AdminReservation, error) {
	return store.AdminReservation{BookingCode: code, Seq: seq}, f.rec("AdminReservation")
}
func (f *fakeStore) RetryReservation(_ context.Context, code string, seq int) error {
	f.mu.Lock()
	f.retryArgs = []any{code, seq}
	f.mu.Unlock()
	return f.rec("RetryReservation")
}
func (f *fakeStore) AdminIncidents(_ context.Context, fl store.IncidentFilter) ([]store.AdminIncident, bool, error) {
	f.mu.Lock()
	f.incFilters = append(f.incFilters, fl)
	f.mu.Unlock()
	return []store.AdminIncident{}, false, f.rec("AdminIncidents")
}
func (f *fakeStore) ResolveIncident(_ context.Context, id int64) error {
	f.mu.Lock()
	f.resolveArgs = append(f.resolveArgs, id)
	f.mu.Unlock()
	return f.rec("ResolveIncident")
}
func (f *fakeStore) AdminEvents(_ context.Context, fl store.EventFilter) ([]store.AdminEvent, bool, error) {
	f.mu.Lock()
	f.evFilter = fl
	f.mu.Unlock()
	return []store.AdminEvent{}, false, f.rec("AdminEvents")
}
func (f *fakeStore) AdminEventTypes(context.Context) ([]string, error) {
	return []string{}, f.rec("AdminEventTypes")
}
func (f *fakeStore) AdminEvent(_ context.Context, source, sha string) (store.AdminEvent, error) {
	f.mu.Lock()
	f.eventArgs = []string{source, sha}
	f.mu.Unlock()
	return store.AdminEvent{Source: source}, f.rec("AdminEvent")
}
func (f *fakeStore) AdminStopSaleHotels(context.Context) ([]store.AdminStopSaleHotel, error) {
	return []store.AdminStopSaleHotel{}, f.rec("AdminStopSaleHotels")
}
func (f *fakeStore) AdminStopSaleDays(_ context.Context, id int64, from, to string) ([]store.AdminMap, []store.AdminStopSaleDay, error) {
	f.mu.Lock()
	f.stopArgs = []any{id, from, to}
	f.mu.Unlock()
	return []store.AdminMap{}, []store.AdminStopSaleDay{}, f.rec("AdminStopSaleDays")
}

// fakeClock is a settable clock for sessions.now.
type fakeClock struct {
	mu sync.Mutex
	t  time.Time
}

func (c *fakeClock) now() time.Time {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.t
}

func (c *fakeClock) add(d time.Duration) {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.t = c.t.Add(d)
}

// syncBuffer is a goroutine-safe log sink.
type syncBuffer struct {
	mu sync.Mutex
	b  bytes.Buffer
}

func (s *syncBuffer) Write(p []byte) (int, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.b.Write(p)
}

func (s *syncBuffer) String() string {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.b.String()
}

type env struct {
	h    http.Handler
	st   *fakeStore
	logs *syncBuffer
}

var testUI = fstest.MapFS{
	"index.html":         {Data: []byte("<!doctype html><title>cm</title>")},
	"favicon.svg":        {Data: []byte("<svg/>")},
	"assets/app-abc.js":  {Data: []byte("console.log(1)")},
	"assets/app-abc.css": {Data: []byte("body{}")},
}

// newEnv builds the real Handler on a fake store.
func newEnv(t *testing.T) *env {
	t.Helper()
	st := &fakeStore{}
	logs := &syncBuffer{}
	log := slog.New(slog.NewTextHandler(logs, &slog.HandlerOptions{Level: slog.LevelDebug}))
	h := Handler(st, testPassword, testUI, Info{Version: "test"}, log)
	return &env{h: h, st: st, logs: logs}
}

// clockEnv serves the real login, logout and session handlers on sessions
// whose clock the test controls. Handler builds its sessions with time.Now
// and does not expose them, so time-dependent behaviour is driven through
// the same api methods Handler routes to.
type clockEnv struct {
	*env
	clock *fakeClock
}

func newClockEnv(t *testing.T) *clockEnv {
	t.Helper()
	clock := &fakeClock{t: time.Date(2026, 6, 1, 12, 0, 0, 0, time.UTC)}
	ses := newSessions(testPassword)
	ses.now = clock.now
	st := &fakeStore{}
	logs := &syncBuffer{}
	a := &api{st: st, ses: ses, info: Info{Version: "test"}, log: slog.New(slog.NewTextHandler(logs, nil))}
	mux := http.NewServeMux()
	mux.HandleFunc("POST /api/login", a.login)
	mux.HandleFunc("POST /api/logout", a.logout)
	mux.HandleFunc("GET /api/session", a.authed(a.session))
	return &clockEnv{env: &env{h: mux, st: st, logs: logs}, clock: clock}
}

type reqOpt func(*http.Request)

func withCookie(tok string) reqOpt {
	return func(r *http.Request) { r.AddCookie(&http.Cookie{Name: cookieName, Value: tok}) }
}

func withCSRF() reqOpt { return func(r *http.Request) { r.Header.Set("X-CM-Request", "1") } }

func withHeader(k, v string) reqOpt { return func(r *http.Request) { r.Header.Set(k, v) } }

func fromAddr(a string) reqOpt { return func(r *http.Request) { r.RemoteAddr = a } }

func (e *env) do(method, target, body string, opts ...reqOpt) *httptest.ResponseRecorder {
	var rd io.Reader
	if body != "" {
		rd = strings.NewReader(body)
	}
	r := httptest.NewRequest(method, target, rd)
	for _, o := range opts {
		o(r)
	}
	w := httptest.NewRecorder()
	e.h.ServeHTTP(w, r)
	return w
}

func sessionCookie(t *testing.T, w *httptest.ResponseRecorder) *http.Cookie {
	t.Helper()
	for _, c := range w.Result().Cookies() {
		if c.Name == cookieName {
			return c
		}
	}
	return nil
}

func (e *env) login(t *testing.T, opts ...reqOpt) string {
	t.Helper()
	w := e.do(http.MethodPost, "/api/login", `{"password":"`+testPassword+`"}`, append([]reqOpt{withCSRF()}, opts...)...)
	if w.Code != http.StatusOK {
		t.Fatalf("login = %d %s", w.Code, w.Body)
	}
	c := sessionCookie(t, w)
	if c == nil || c.Value == "" {
		t.Fatal("login set no session cookie")
	}
	return c.Value
}

func errCode(t *testing.T, w *httptest.ResponseRecorder) string {
	t.Helper()
	var body struct {
		Error struct{ Code string } `json:"error"`
	}
	if err := json.Unmarshal(w.Body.Bytes(), &body); err != nil {
		t.Fatalf("error body %q: %v", w.Body, err)
	}
	return body.Error.Code
}

func TestLoginSetsHardenedCookie(t *testing.T) {
	cases := []struct {
		name       string
		opts       []reqOpt
		wantSecure bool
	}{
		{"plain http", nil, false},
		{"direct tls", []reqOpt{func(r *http.Request) { r.TLS = &tls.ConnectionState{} }}, true},
		{"proxy https", []reqOpt{withHeader("X-Forwarded-Proto", "https")}, true},
		{"proxy HTTPS upper case", []reqOpt{withHeader("X-Forwarded-Proto", "HTTPS")}, true},
		{"proxy chain first https", []reqOpt{withHeader("X-Forwarded-Proto", " https , http")}, true},
		{"proxy http", []reqOpt{withHeader("X-Forwarded-Proto", "http")}, false},
		{"proxy chain first http", []reqOpt{withHeader("X-Forwarded-Proto", "http, https")}, false},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			e := newEnv(t)
			opts := append([]reqOpt{withCSRF()}, tc.opts...)
			w := e.do(http.MethodPost, "/api/login", `{"password":"`+testPassword+`"}`, opts...)
			if w.Code != http.StatusOK {
				t.Fatalf("login = %d %s", w.Code, w.Body)
			}
			c := sessionCookie(t, w)
			if c == nil {
				t.Fatal("no session cookie")
			}
			if !c.HttpOnly {
				t.Error("cookie not HttpOnly")
			}
			if c.SameSite != http.SameSiteStrictMode {
				t.Errorf("SameSite = %v; want Strict", c.SameSite)
			}
			if c.Secure != tc.wantSecure {
				t.Errorf("Secure = %v; want %v", c.Secure, tc.wantSecure)
			}
			if c.Path != "/" {
				t.Errorf("Path = %q; want /", c.Path)
			}
			if c.MaxAge <= 0 || time.Duration(c.MaxAge)*time.Second > sessionTTL {
				t.Errorf("MaxAge = %d; want 1..%v", c.MaxAge, sessionTTL)
			}
			if len(c.Value) < 32 {
				t.Errorf("token %d chars; want at least 32", len(c.Value))
			}
			if strings.Contains(w.Body.String(), c.Value) {
				t.Error("token echoed in the response body")
			}
		})
	}
}

func TestLoginTokensAreDistinct(t *testing.T) {
	e := newEnv(t)
	seen := map[string]bool{}
	for i := 0; i < 50; i++ {
		tok := e.login(t)
		if seen[tok] {
			t.Fatalf("token repeated after %d logins", i)
		}
		seen[tok] = true
	}
}

func TestLoginRefusals(t *testing.T) {
	cases := []struct {
		name   string
		body   string
		opts   []reqOpt
		status int
		code   string
	}{
		{"wrong password", `{"password":"wrong password!"}`, []reqOpt{withCSRF()}, 401, "wrong_password"},
		{"empty password", `{"password":""}`, []reqOpt{withCSRF()}, 401, "wrong_password"},
		{"no password field", `{}`, []reqOpt{withCSRF()}, 401, "wrong_password"},
		{"password prefix", `{"password":"` + testPassword[:len(testPassword)-1] + `"}`, []reqOpt{withCSRF()}, 401, "wrong_password"},
		{"password plus suffix", `{"password":"` + testPassword + ` "}`, []reqOpt{withCSRF()}, 401, "wrong_password"},
		{"password wrong type", `{"password":123}`, []reqOpt{withCSRF()}, 400, "validation"},
		{"not json", `password=` + testPassword, []reqOpt{withCSRF()}, 400, "validation"},
		{"no body", ``, []reqOpt{withCSRF()}, 400, "validation"},
		{"right password, no csrf header", `{"password":"` + testPassword + `"}`, nil, 403, "csrf"},
		{"right password, csrf header 0", `{"password":"` + testPassword + `"}`, []reqOpt{withHeader("X-CM-Request", "0")}, 403, "csrf"},
		{"right password, csrf header true", `{"password":"` + testPassword + `"}`, []reqOpt{withHeader("X-CM-Request", "true")}, 403, "csrf"},
		{"right password, csrf header empty", `{"password":"` + testPassword + `"}`, []reqOpt{withHeader("X-CM-Request", "")}, 403, "csrf"},
		{"right password, csrf header ' 1'", `{"password":"` + testPassword + `"}`, []reqOpt{withHeader("X-CM-Request", " 1")}, 403, "csrf"},
		{"oversized body", `{"password":"` + testPassword + `","pad":"` + strings.Repeat("x", 8<<10) + `"}`, []reqOpt{withCSRF()}, 400, "validation"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			e := newEnv(t)
			w := e.do(http.MethodPost, "/api/login", tc.body, tc.opts...)
			if w.Code != tc.status {
				t.Fatalf("status = %d %s; want %d", w.Code, w.Body, tc.status)
			}
			if got := errCode(t, w); got != tc.code {
				t.Errorf("code = %q; want %q", got, tc.code)
			}
			if c := sessionCookie(t, w); c != nil && c.Value != "" {
				t.Error("refused login set a session cookie")
			}
		})
	}
}

func TestLoginRateLimitAndRecovery(t *testing.T) {
	e := newClockEnv(t)
	attacker := fromAddr("203.0.113.7:4444")
	for i := 0; i < maxFailures; i++ {
		w := e.do(http.MethodPost, "/api/login", `{"password":"nope nope nope"}`, withCSRF(), attacker)
		if w.Code != http.StatusUnauthorized {
			t.Fatalf("failure %d: status %d; want 401", i+1, w.Code)
		}
	}
	// Now even the right password is refused from that address, other port too.
	w := e.do(http.MethodPost, "/api/login", `{"password":"`+testPassword+`"}`, withCSRF(), fromAddr("203.0.113.7:5555"))
	if w.Code != http.StatusTooManyRequests {
		t.Fatalf("after %d failures: status %d; want 429", maxFailures, w.Code)
	}
	if c := sessionCookie(t, w); c != nil && c.Value != "" {
		t.Fatal("rate-limited login set a cookie")
	}
	// Another address is not affected.
	if w := e.do(http.MethodPost, "/api/login", `{"password":"`+testPassword+`"}`, withCSRF(), fromAddr("198.51.100.1:1")); w.Code != 200 {
		t.Fatalf("other address: %d; want 200", w.Code)
	}
	// Just before the window ends: still limited.
	e.clock.add(failWindow - time.Second)
	if w := e.do(http.MethodPost, "/api/login", `{"password":"`+testPassword+`"}`, withCSRF(), attacker); w.Code != http.StatusTooManyRequests {
		t.Fatalf("inside the window: %d; want 429", w.Code)
	}
	// After the window: recovered.
	e.clock.add(2 * time.Second)
	if w := e.do(http.MethodPost, "/api/login", `{"password":"`+testPassword+`"}`, withCSRF(), attacker); w.Code != 200 {
		t.Fatalf("after the window: %d %s; want 200", w.Code, w.Body)
	}
}

// Failures are a sliding window: spreading them out keeps only the recent ones.
func TestLoginRateLimitSlidingWindow(t *testing.T) {
	e := newClockEnv(t)
	a := fromAddr("203.0.113.9:1")
	for i := 0; i < maxFailures-1; i++ {
		e.do(http.MethodPost, "/api/login", `{"password":"nope nope nope"}`, withCSRF(), a)
	}
	e.clock.add(failWindow + time.Second) // the first four age out
	for i := 0; i < maxFailures-1; i++ {
		if w := e.do(http.MethodPost, "/api/login", `{"password":"nope nope nope"}`, withCSRF(), a); w.Code != 401 {
			t.Fatalf("fresh failure %d: %d; want 401", i+1, w.Code)
		}
	}
	if w := e.do(http.MethodPost, "/api/login", `{"password":"`+testPassword+`"}`, withCSRF(), a); w.Code != 200 {
		t.Fatalf("4 recent failures: %d; want 200", w.Code)
	}
}

// X-Forwarded-For must not let a client pick its own rate-limit bucket.
func TestLoginRateLimitIgnoresForwardedFor(t *testing.T) {
	e := newEnv(t)
	a := fromAddr("203.0.113.10:1")
	for i := 0; i < maxFailures; i++ {
		e.do(http.MethodPost, "/api/login", `{"password":"nope nope nope"}`, withCSRF(), a,
			withHeader("X-Forwarded-For", "10.0.0."+string(rune('1'+i))))
	}
	w := e.do(http.MethodPost, "/api/login", `{"password":"`+testPassword+`"}`, withCSRF(), a, withHeader("X-Forwarded-For", "10.9.9.9"))
	if w.Code != http.StatusTooManyRequests {
		t.Fatalf("status %d; want 429 (X-Forwarded-For must not reset the budget)", w.Code)
	}
}

// slowBody blocks its first Read until release is closed, and reports on
// started that the handler has begun reading (i.e. has passed the limit check).
type slowBody struct {
	r       io.Reader
	started chan<- struct{}
	release <-chan struct{}
	once    sync.Once
}

func (b *slowBody) Read(p []byte) (int, error) {
	b.once.Do(func() {
		b.started <- struct{}{}
		<-b.release
	})
	return b.r.Read(p)
}

// The limit must cap the number of passwords tried per address. A client
// that opens many requests and sends their bodies only after all of them have
// passed the limit check gets every guess evaluated.
func TestLoginRateLimitHoldsForConcurrentSlowBodies(t *testing.T) {
	e := newEnv(t)
	const n = 40
	started := make(chan struct{}, n)
	release := make(chan struct{})
	codes := make(chan int, n)
	var wg sync.WaitGroup
	for i := 0; i < n; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			body := &slowBody{r: strings.NewReader(`{"password":"guess guess guess"}`), started: started, release: release}
			r := httptest.NewRequest(http.MethodPost, "/api/login", body)
			r.Header.Set("X-CM-Request", "1")
			r.RemoteAddr = "203.0.113.50:1234"
			w := httptest.NewRecorder()
			e.h.ServeHTTP(w, r)
			codes <- w.Code
		}()
	}
	timeout := time.After(10 * time.Second)
	for i := 0; i < n; i++ {
		select {
		case <-started:
		case <-timeout:
			// Fewer than n reached the body: the limit was checked atomically
			// with the read, which is fine; release and judge by codes.
			i = n
		}
	}
	close(release)
	wg.Wait()
	close(codes)
	evaluated := 0
	for c := range codes {
		if c == http.StatusUnauthorized {
			evaluated++
		}
	}
	if evaluated > maxFailures {
		t.Errorf("%d passwords from one address were checked; the limit is %d per %v", evaluated, maxFailures, failWindow)
	}
}

func TestConcurrentLoginsAndRequests(t *testing.T) {
	e := newEnv(t)
	var wg sync.WaitGroup
	toks := make(chan string, 64)
	for i := 0; i < 32; i++ {
		wg.Add(1)
		go func(i int) {
			defer wg.Done()
			addr := fromAddr("192.0.2." + string(rune('0'+i%10)) + ":1")
			if i%4 == 0 {
				e.do(http.MethodPost, "/api/login", `{"password":"wrong wrong wrong"}`, withCSRF(), addr)
				return
			}
			w := e.do(http.MethodPost, "/api/login", `{"password":"`+testPassword+`"}`, withCSRF(), fromAddr("192.0.2.200:1"))
			if c := sessionCookie(t, w); c != nil {
				toks <- c.Value
				if r := e.do(http.MethodGet, "/api/session", "", withCookie(c.Value)); r.Code != 200 {
					t.Errorf("session right after login: %d", r.Code)
				}
				e.do(http.MethodPost, "/api/logout", "", withCSRF(), withCookie(c.Value))
			}
		}(i)
	}
	wg.Wait()
	close(toks)
	seen := map[string]bool{}
	for tok := range toks {
		if seen[tok] {
			t.Error("two concurrent logins got the same token")
		}
		seen[tok] = true
		if r := e.do(http.MethodGet, "/api/session", "", withCookie(tok)); r.Code != 401 {
			t.Errorf("token valid after logout: %d", r.Code)
		}
	}
}

func TestLogoutEndsSession(t *testing.T) {
	e := newEnv(t)
	tok := e.login(t)
	other := e.login(t)
	if w := e.do(http.MethodGet, "/api/session", "", withCookie(tok)); w.Code != 200 {
		t.Fatalf("session before logout: %d", w.Code)
	}
	// Logout is a state change: it needs the header too.
	if w := e.do(http.MethodPost, "/api/logout", "", withCookie(tok)); w.Code != http.StatusForbidden {
		t.Fatalf("logout without header: %d; want 403", w.Code)
	}
	if w := e.do(http.MethodGet, "/api/session", "", withCookie(tok)); w.Code != 200 {
		t.Fatalf("session after refused logout: %d; want 200", w.Code)
	}
	w := e.do(http.MethodPost, "/api/logout", "", withCSRF(), withCookie(tok))
	if w.Code != http.StatusNoContent {
		t.Fatalf("logout: %d", w.Code)
	}
	c := sessionCookie(t, w)
	if c == nil || c.MaxAge >= 0 || c.Value != "" || !c.HttpOnly || c.SameSite != http.SameSiteStrictMode {
		t.Errorf("logout cookie = %+v; want an expiring, empty, HttpOnly, Strict cookie", c)
	}
	// Replaying the old cookie after logout must fail everywhere.
	for _, p := range []string{"/api/session", "/api/overview", "/api/hotels"} {
		if w := e.do(http.MethodGet, p, "", withCookie(tok)); w.Code != http.StatusUnauthorized {
			t.Errorf("GET %s with logged-out token: %d; want 401", p, w.Code)
		}
	}
	if w := e.do(http.MethodPost, "/api/incidents/1/resolve", "", withCSRF(), withCookie(tok)); w.Code != http.StatusUnauthorized {
		t.Errorf("write with logged-out token: %d; want 401", w.Code)
	}
	// Another browser's session is not affected.
	if w := e.do(http.MethodGet, "/api/session", "", withCookie(other)); w.Code != 200 {
		t.Errorf("other session after logout: %d; want 200", w.Code)
	}
	// Logging out with no or an unknown cookie is harmless.
	if w := e.do(http.MethodPost, "/api/logout", "", withCSRF()); w.Code != http.StatusNoContent {
		t.Errorf("logout without cookie: %d", w.Code)
	}
}

func TestSessionExpires(t *testing.T) {
	e := newClockEnv(t)
	tok := e.login(t)
	e.clock.add(sessionTTL - time.Second)
	if w := e.do(http.MethodGet, "/api/session", "", withCookie(tok)); w.Code != 200 {
		t.Fatalf("just before expiry: %d; want 200", w.Code)
	}
	e.clock.add(time.Second)
	if w := e.do(http.MethodGet, "/api/session", "", withCookie(tok)); w.Code != http.StatusUnauthorized {
		t.Fatalf("at expiry: %d; want 401", w.Code)
	}
	// Using it does not extend it, and it stays dead.
	e.clock.add(-time.Hour)
	if w := e.do(http.MethodGet, "/api/session", "", withCookie(tok)); w.Code != http.StatusUnauthorized {
		t.Fatalf("expired token came back: %d; want 401", w.Code)
	}
}

// A token the client chose (session fixation) is never accepted, and login
// does not adopt the cookie the browser already had.
func TestNoSessionFixation(t *testing.T) {
	e := newEnv(t)
	planted := strings.Repeat("a", 64)
	if w := e.do(http.MethodGet, "/api/session", "", withCookie(planted)); w.Code != 401 {
		t.Fatalf("planted token: %d; want 401", w.Code)
	}
	w := e.do(http.MethodPost, "/api/login", `{"password":"`+testPassword+`"}`, withCSRF(), withCookie(planted))
	c := sessionCookie(t, w)
	if w.Code != 200 || c == nil {
		t.Fatalf("login: %d", w.Code)
	}
	if c.Value == planted {
		t.Fatal("login kept the client-chosen token")
	}
	if w := e.do(http.MethodGet, "/api/session", "", withCookie(planted)); w.Code != 401 {
		t.Fatalf("planted token after login: %d; want 401", w.Code)
	}
}

type route struct{ method, path string }

var apiRoutes = []route{
	{"GET", "/api/session"},
	{"GET", "/api/overview"},
	{"GET", "/api/hotels"},
	{"GET", "/api/hotels/1"},
	{"POST", "/api/hotels/1/enabled"},
	{"GET", "/api/reservations"},
	{"GET", "/api/reservations/ABC/1"},
	{"POST", "/api/reservations/ABC/1/retry"},
	{"GET", "/api/incidents"},
	{"POST", "/api/incidents/1/resolve"},
	{"GET", "/api/events"},
	{"GET", "/api/events/kwentra/" + strings.Repeat("ab", 32)},
	{"GET", "/api/stop-sale"},
	{"GET", "/api/stop-sale/1"},
}

func TestEveryRouteNeedsSession(t *testing.T) {
	cookies := map[string][]reqOpt{
		"no cookie":     nil,
		"empty cookie":  {withCookie("")},
		"bogus cookie":  {withCookie("deadbeef")},
		"other name":    {func(r *http.Request) { r.AddCookie(&http.Cookie{Name: "session", Value: "x"}) }},
		"password used": {withCookie(testPassword)},
	}
	for name, opts := range cookies {
		for _, rt := range apiRoutes {
			t.Run(name+" "+rt.method+" "+rt.path, func(t *testing.T) {
				e := newEnv(t)
				o := append([]reqOpt{withCSRF()}, opts...)
				w := e.do(rt.method, rt.path, `{"enabled":true}`, o...)
				if w.Code != http.StatusUnauthorized {
					t.Fatalf("status %d; want 401", w.Code)
				}
				if len(e.st.calls) != 0 {
					t.Fatalf("store called without a session: %v", e.st.calls)
				}
			})
		}
	}
}

func TestWritesNeedCSRFHeader(t *testing.T) {
	for _, rt := range apiRoutes {
		if rt.method != "POST" {
			continue
		}
		t.Run(rt.path, func(t *testing.T) {
			e := newEnv(t)
			tok := e.login(t)
			for _, v := range []string{"", "0", "true", "yes", "11", "1 "} {
				opts := []reqOpt{withCookie(tok)}
				if v != "" {
					opts = append(opts, withHeader("X-CM-Request", v))
				}
				w := e.do(http.MethodPost, rt.path, `{"enabled":true}`, opts...)
				if w.Code != http.StatusForbidden {
					t.Errorf("X-CM-Request %q: %d; want 403", v, w.Code)
				}
			}
			if ws := e.st.writes(); len(ws) != 0 {
				t.Fatalf("writes without header: %v", ws)
			}
			// With the header the write goes through.
			w := e.do(http.MethodPost, rt.path, `{"enabled":true}`, withCookie(tok), withCSRF())
			if w.Code >= 300 {
				t.Fatalf("with header: %d %s", w.Code, w.Body)
			}
		})
	}
}

// Write endpoints must not be reachable with another method or a path
// variant that skips the header check.
func TestWritesCannotBypassHeaderCheck(t *testing.T) {
	writes := []string{"/api/hotels/1/enabled", "/api/reservations/ABC/1/retry", "/api/incidents/1/resolve"}
	variants := func(p string) []string {
		return []string{
			p, p + "/", "/" + p, p + "?x=1", strings.Replace(p, "/api/", "/api//", 1),
			strings.Replace(p, "/api/", "/api/./", 1), strings.Replace(p, "/api/", "/x/../api/", 1),
			strings.ToUpper(p), strings.Replace(p, "/api/", "/%61pi/", 1),
		}
	}
	methods := []string{"GET", "HEAD", "PUT", "PATCH", "DELETE", "OPTIONS", "post", "Post", "TRACE"}
	for _, p := range writes {
		for _, v := range variants(p) {
			for _, m := range append(methods, "POST") {
				t.Run(m+" "+v, func(t *testing.T) {
					e := newEnv(t)
					tok := e.login(t)
					r := httptest.NewRequest(http.MethodGet, "/", strings.NewReader(`{"enabled":true}`))
					r.Method = m
					r.RequestURI = v
					u, err := r.URL.Parse(v)
					if err != nil {
						t.Skipf("unparsable %q", v)
					}
					r.URL = u
					r.AddCookie(&http.Cookie{Name: cookieName, Value: tok})
					w := httptest.NewRecorder()
					e.h.ServeHTTP(w, r)
					if ws := e.st.writes(); len(ws) != 0 {
						t.Fatalf("%s %s without X-CM-Request reached %v (status %d)", m, v, ws, w.Code)
					}
				})
			}
		}
	}
}

func TestSetEnabledBody(t *testing.T) {
	cases := []struct {
		body   string
		status int
		want   []any
	}{
		{`{"enabled":true}`, 200, []any{int64(7), true, false}},
		// The switch-off must say whether to close the sale (spec 3).
		{`{"enabled":false,"close_sale":true}`, 200, []any{int64(7), false, true}},
		{`{"enabled":false,"close_sale":false}`, 200, []any{int64(7), false, false}},
		{`{"enabled":false}`, 400, nil},
		{`{"enabled":true,"close_sale":true}`, 400, nil},
		{`{"enabled":true,"close_sale":false}`, 400, nil},
		{`{"close_sale":true}`, 400, nil},
		{`{"close_sale":false}`, 400, nil},
		{`{"enabled":false,"close_sale":"true"}`, 400, nil},
		{`{"enabled":false,"close_sale":1}`, 400, nil},
		{`{}`, 400, nil},
		{`{"enabled":null}`, 400, nil},
		{`{"enabled":"true"}`, 400, nil},
		{`{"enabled":1}`, 400, nil},
		{`[true]`, 400, nil},
		{``, 400, nil},
		{`{"enabled":true,"pad":"` + strings.Repeat("x", 8<<10) + `"}`, 400, nil},
	}
	for _, tc := range cases {
		name := tc.body
		if len(name) > 40 {
			name = name[:40]
		}
		t.Run(name, func(t *testing.T) {
			e := newEnv(t)
			tok := e.login(t)
			w := e.do(http.MethodPost, "/api/hotels/7/enabled", tc.body, withCookie(tok), withCSRF())
			if w.Code != tc.status {
				t.Fatalf("status %d %s; want %d", w.Code, w.Body, tc.status)
			}
			if tc.want == nil {
				if e.st.called("SetHotelEnabled") {
					t.Fatal("store written on a bad body")
				}
				return
			}
			if got := e.st.enabledArgs; got[0] != tc.want[0] || got[1] != tc.want[1] || got[2] != tc.want[2] {
				t.Fatalf("SetHotelEnabled%v; want %v", got, tc.want)
			}
		})
	}
}

func TestStoreErrorsMapToReadableAnswers(t *testing.T) {
	cases := []struct {
		err    error
		status int
		code   string
	}{
		{store.ErrNotFound, 404, "not_found"},
		{store.ErrNoCredentials, 409, "no_credentials"},
		{store.ErrNothingToRetry, 409, "nothing_to_retry"},
		{store.ErrNotOpen, 409, "not_open"},
		{errors.New("pq: secret-ish internal detail"), 500, "internal"},
	}
	reqs := []route{
		{"POST", "/api/hotels/1/enabled"},
		{"POST", "/api/reservations/ABC/1/retry"},
		{"POST", "/api/incidents/1/resolve"},
		{"GET", "/api/hotels/1"},
		{"GET", "/api/reservations/ABC/1"},
	}
	for _, tc := range cases {
		for _, rt := range reqs {
			t.Run(tc.err.Error()+" "+rt.path, func(t *testing.T) {
				e := newEnv(t)
				tok := e.login(t)
				e.st.err = tc.err
				w := e.do(rt.method, rt.path, `{"enabled":true}`, withCookie(tok), withCSRF())
				if w.Code != tc.status {
					t.Fatalf("status %d %s; want %d", w.Code, w.Body, tc.status)
				}
				if got := errCode(t, w); got != tc.code {
					t.Errorf("code %q; want %q", got, tc.code)
				}
				if strings.Contains(w.Body.String(), "secret-ish") {
					t.Error("internal error text in the response")
				}
			})
		}
	}
}

func TestPathIDsAreValidated(t *testing.T) {
	for _, p := range []string{
		"/api/hotels/0", "/api/hotels/-1", "/api/hotels/abc", "/api/hotels/1.5", "/api/hotels/99999999999999999999",
		"/api/reservations/ABC/0", "/api/reservations/ABC/-1", "/api/reservations/ABC/x",
		"/api/stop-sale/0", "/api/stop-sale/x",
		"/api/nope", "/api/hotels/1/nope",
	} {
		t.Run(p, func(t *testing.T) {
			e := newEnv(t)
			tok := e.login(t)
			w := e.do(http.MethodGet, p, "", withCookie(tok))
			if w.Code != http.StatusNotFound {
				t.Fatalf("status %d; want 404", w.Code)
			}
			if len(e.st.calls) != 0 {
				t.Fatalf("store called: %v", e.st.calls)
			}
		})
	}
	for _, p := range []string{"/api/hotels/0/enabled", "/api/hotels/x/enabled", "/api/incidents/0/resolve",
		"/api/incidents/x/resolve", "/api/reservations/ABC/0/retry"} {
		t.Run("POST "+p, func(t *testing.T) {
			e := newEnv(t)
			tok := e.login(t)
			w := e.do(http.MethodPost, p, `{"enabled":true}`, withCookie(tok), withCSRF())
			if w.Code != http.StatusNotFound {
				t.Fatalf("status %d; want 404", w.Code)
			}
			if ws := e.st.writes(); len(ws) != 0 {
				t.Fatalf("store written: %v", ws)
			}
		})
	}
}

func TestReservationFilters(t *testing.T) {
	cases := []struct {
		query  string
		status int
		want   store.ReservationFilter
	}{
		{"", 200, store.ReservationFilter{Limit: pageSize}},
		{"state=sent", 200, store.ReservationFilter{State: "sent", Limit: pageSize}},
		{"state=waiting", 200, store.ReservationFilter{State: "waiting", Limit: pageSize}},
		{"state=blocked", 200, store.ReservationFilter{State: "blocked", Limit: pageSize}},
		{"state=cancelled", 200, store.ReservationFilter{State: "cancelled", Limit: pageSize}},
		{"state=Blocked", 400, store.ReservationFilter{}},
		{"state=active", 400, store.ReservationFilter{}},
		{"state=blocked'--", 400, store.ReservationFilter{}},
		{"hotel=3&state=blocked&q=+ab12+&page=3", 200, store.ReservationFilter{State: "blocked", HotelID: 3, Code: "ab12", Limit: pageSize, Offset: 2 * pageSize}},
		{"q=%25_'", 200, store.ReservationFilter{Code: "%_'", Limit: pageSize}},
		{"hotel=0", 400, store.ReservationFilter{}},
		{"hotel=-2", 400, store.ReservationFilter{}},
		{"hotel=x", 400, store.ReservationFilter{}},
		{"hotel=1%20OR%201=1", 400, store.ReservationFilter{}},
		{"page=0", 400, store.ReservationFilter{}},
		{"page=-1", 400, store.ReservationFilter{}},
		{"page=x", 400, store.ReservationFilter{}},
		{"page=1.5", 400, store.ReservationFilter{}},
		{"page=10001", 400, store.ReservationFilter{}},
		{"page=99999999999999999999", 400, store.ReservationFilter{}},
		{"page=1", 200, store.ReservationFilter{Limit: pageSize}},
		{"page=10000", 200, store.ReservationFilter{Limit: pageSize, Offset: 9999 * pageSize}},
	}
	for _, tc := range cases {
		t.Run(tc.query, func(t *testing.T) {
			e := newEnv(t)
			tok := e.login(t)
			w := e.do(http.MethodGet, "/api/reservations?"+tc.query, "", withCookie(tok))
			if w.Code != tc.status {
				t.Fatalf("status %d %s; want %d", w.Code, w.Body, tc.status)
			}
			if tc.status != 200 {
				if e.st.called("AdminReservations") {
					t.Fatal("bad filter reached the store")
				}
				return
			}
			if e.st.resFilter != tc.want {
				t.Fatalf("filter %+v; want %+v", e.st.resFilter, tc.want)
			}
			var body map[string]json.RawMessage
			if err := json.Unmarshal(w.Body.Bytes(), &body); err != nil {
				t.Fatal(err)
			}
			if _, ok := body["items"]; !ok {
				t.Error("no items")
			}
			if _, ok := body["has_more"]; !ok {
				t.Error("no has_more")
			}
		})
	}
}

func TestIncidentFilters(t *testing.T) {
	cases := []struct {
		query  string
		status int
		want   store.IncidentFilter
	}{
		{"", 200, store.IncidentFilter{Limit: pageSize}},
		{"status=open", 200, store.IncidentFilter{Limit: pageSize}},
		{"status=resolved", 200, store.IncidentFilter{Resolved: true, Limit: pageSize}},
		{"status=resolved&priority=high&hotel=4&page=2", 200, store.IncidentFilter{Resolved: true, Priority: "high", HotelID: 4, Limit: pageSize, Offset: pageSize}},
		{"priority=normal", 200, store.IncidentFilter{Priority: "normal", Limit: pageSize}},
		{"status=all", 400, store.IncidentFilter{}},
		{"status=OPEN", 400, store.IncidentFilter{}},
		{"priority=urgent", 400, store.IncidentFilter{}},
		{"priority=High", 400, store.IncidentFilter{}},
		{"hotel=abc", 400, store.IncidentFilter{}},
		{"page=0", 400, store.IncidentFilter{}},
	}
	for _, tc := range cases {
		t.Run(tc.query, func(t *testing.T) {
			e := newEnv(t)
			tok := e.login(t)
			w := e.do(http.MethodGet, "/api/incidents?"+tc.query, "", withCookie(tok))
			if w.Code != tc.status {
				t.Fatalf("status %d %s; want %d", w.Code, w.Body, tc.status)
			}
			if tc.status != 200 {
				if e.st.called("AdminIncidents") {
					t.Fatal("bad filter reached the store")
				}
				return
			}
			if len(e.st.incFilters) != 1 || e.st.incFilters[0] != tc.want {
				t.Fatalf("filters %+v; want %+v", e.st.incFilters, tc.want)
			}
		})
	}
}

func TestEventFilters(t *testing.T) {
	cases := []struct {
		query  string
		status int
		want   store.EventFilter
	}{
		{"", 200, store.EventFilter{Limit: pageSize}},
		{"applied=yes", 200, store.EventFilter{Applied: "yes", Limit: pageSize}},
		{"applied=no&type=ari&hotel=2&page=2", 200, store.EventFilter{Applied: "no", DataType: "ari", HotelID: 2, Limit: pageSize, Offset: pageSize}},
		{"applied=true", 400, store.EventFilter{}},
		{"applied=YES", 400, store.EventFilter{}},
		{"hotel=-1", 400, store.EventFilter{}},
		{"page=abc", 400, store.EventFilter{}},
	}
	for _, tc := range cases {
		t.Run(tc.query, func(t *testing.T) {
			e := newEnv(t)
			tok := e.login(t)
			w := e.do(http.MethodGet, "/api/events?"+tc.query, "", withCookie(tok))
			if w.Code != tc.status {
				t.Fatalf("status %d %s; want %d", w.Code, w.Body, tc.status)
			}
			if tc.status != 200 {
				if e.st.called("AdminEvents") {
					t.Fatal("bad filter reached the store")
				}
				return
			}
			if e.st.evFilter != tc.want {
				t.Fatalf("filter %+v; want %+v", e.st.evFilter, tc.want)
			}
		})
	}
}

func TestStopSaleDaysRange(t *testing.T) {
	cases := []struct {
		query    string
		status   int
		from, to string
	}{
		{"from=2027-02-01", 200, "2027-02-01", "2027-02-28"},
		{"from=2027-02-01&days=1", 200, "2027-02-01", "2027-02-01"},
		{"from=2027-12-30&days=5", 200, "2027-12-30", "2028-01-03"},
		{"from=2028-02-28&days=2", 200, "2028-02-28", "2028-02-29"},
		{"from=2027-01-01&days=92", 200, "2027-01-01", "2027-04-02"},
		{"from=2027-01-01&days=93", 400, "", ""},
		{"from=2027-01-01&days=0", 400, "", ""},
		{"from=2027-01-01&days=-3", 400, "", ""},
		{"from=2027-01-01&days=x", 400, "", ""},
		{"from=2027-13-01", 400, "", ""},
		{"from=2027-02-30", 400, "", ""},
		{"from=01/02/2027", 400, "", ""},
		{"from=2027-01-01'--", 400, "", ""},
	}
	for _, tc := range cases {
		t.Run(tc.query, func(t *testing.T) {
			e := newEnv(t)
			tok := e.login(t)
			w := e.do(http.MethodGet, "/api/stop-sale/5?"+tc.query, "", withCookie(tok))
			if w.Code != tc.status {
				t.Fatalf("status %d %s; want %d", w.Code, w.Body, tc.status)
			}
			if tc.status != 200 {
				if e.st.called("AdminStopSaleDays") {
					t.Fatal("bad range reached the store")
				}
				return
			}
			if got := e.st.stopArgs; got[0] != int64(5) || got[1] != tc.from || got[2] != tc.to {
				t.Fatalf("AdminStopSaleDays%v; want [5 %s %s]", got, tc.from, tc.to)
			}
		})
	}
	// Unknown hotel: 404, not an empty grid.
	e := newEnv(t)
	tok := e.login(t)
	e.st.err = store.ErrNotFound
	if w := e.do(http.MethodGet, "/api/stop-sale/5", "", withCookie(tok)); w.Code != 404 {
		t.Fatalf("unknown hotel: %d; want 404", w.Code)
	}
}

func TestResponsesAreHardened(t *testing.T) {
	e := newEnv(t)
	tok := e.login(t)
	for _, rt := range []route{{"GET", "/api/overview"}, {"GET", "/api/nope"}, {"GET", "/"}, {"GET", "/hotels/3"}} {
		w := e.do(rt.method, rt.path, "", withCookie(tok))
		h := w.Header()
		if h.Get("X-Frame-Options") != "DENY" || h.Get("X-Content-Type-Options") != "nosniff" ||
			!strings.Contains(h.Get("Content-Security-Policy"), "frame-ancestors 'none'") {
			t.Errorf("%s: missing hardening headers: %v", rt.path, h)
		}
		if strings.HasPrefix(rt.path, "/api/") && h.Get("Cache-Control") != "no-store" {
			t.Errorf("%s: Cache-Control %q; want no-store", rt.path, h.Get("Cache-Control"))
		}
	}
}

func TestSPA(t *testing.T) {
	e := newEnv(t)
	cases := []struct {
		path   string
		status int
		body   string
	}{
		{"/", 200, "<!doctype html>"},
		{"/hotels/3", 200, "<!doctype html>"},
		{"/index.html", 200, "<!doctype html>"},
		{"/favicon.svg", 200, "<svg/>"},
		{"/assets/app-abc.js", 200, "console.log"},
		{"/assets/missing.js", 404, ""},
		{"/../../../../etc/passwd", 200, "<!doctype html>"},
		{"/assets/../index.html", 200, "<!doctype html>"},
	}
	for _, tc := range cases {
		t.Run(tc.path, func(t *testing.T) {
			r := httptest.NewRequest(http.MethodGet, "/", nil)
			r.URL.Path = tc.path
			w := httptest.NewRecorder()
			e.h.ServeHTTP(w, r)
			if w.Code != tc.status {
				t.Fatalf("status %d; want %d", w.Code, tc.status)
			}
			if !strings.Contains(w.Body.String(), tc.body) {
				t.Fatalf("body %q; want %q", w.Body, tc.body)
			}
			if strings.Contains(w.Body.String(), "root:") {
				t.Fatal("served a file outside the app")
			}
		})
	}
	if w := e.do(http.MethodPost, "/hotels", ""); w.Code != http.StatusMethodNotAllowed {
		t.Errorf("POST to the app: %d; want 405", w.Code)
	}
}

// Neither the password nor a session token may reach the log, whatever happens.
func TestSecretsNotLogged(t *testing.T) {
	e := newEnv(t)
	tok := e.login(t)
	e.do(http.MethodPost, "/api/login", `{"password":"almost-`+testPassword+`"}`, withCSRF())
	e.do(http.MethodGet, "/api/session", "", withCookie(tok))
	e.do(http.MethodPost, "/api/hotels/1/enabled", `{"enabled":true}`, withCookie(tok), withCSRF())
	e.do(http.MethodPost, "/api/reservations/ABC/1/retry", ``, withCookie(tok), withCSRF())
	e.do(http.MethodPost, "/api/incidents/1/resolve", ``, withCookie(tok), withCSRF())
	e.st.err = errors.New("boom")
	e.do(http.MethodGet, "/api/overview", "", withCookie(tok))
	e.do(http.MethodPost, "/api/logout", "", withCookie(tok), withCSRF())
	logs := e.logs.String()
	if logs == "" {
		t.Fatal("nothing logged; the test cannot see the log")
	}
	for _, secret := range []string{testPassword, "almost-", tok} {
		if strings.Contains(logs, secret) {
			t.Errorf("log contains %q:\n%s", secret, logs)
		}
	}
}

func TestOverviewAsksForHighIncidents(t *testing.T) {
	e := newEnv(t)
	tok := e.login(t)
	w := e.do(http.MethodGet, "/api/overview", "", withCookie(tok))
	if w.Code != 200 {
		t.Fatalf("overview: %d", w.Code)
	}
	if len(e.st.incFilters) != 1 || e.st.incFilters[0].Priority != "high" || e.st.incFilters[0].Resolved || e.st.incFilters[0].AnyStatus {
		t.Fatalf("overview incident filter %+v; want open high", e.st.incFilters)
	}
	var body map[string]json.RawMessage
	if err := json.Unmarshal(w.Body.Bytes(), &body); err != nil {
		t.Fatal(err)
	}
	for _, k := range []string{"hotels_total", "high_incidents", "version", "stop_sale_writes", "hub_events"} {
		if _, ok := body[k]; !ok {
			t.Errorf("overview lacks %q: %s", k, w.Body)
		}
	}
}

func TestReservationDetailIncidentsAreOfThatRoom(t *testing.T) {
	e := newEnv(t)
	tok := e.login(t)
	if w := e.do(http.MethodGet, "/api/reservations/AB%2FC/2", "", withCookie(tok)); w.Code != 404 && w.Code != 200 {
		t.Fatalf("encoded slash: %d", w.Code)
	}
	e = newEnv(t)
	tok = e.login(t)
	if w := e.do(http.MethodGet, "/api/reservations/XYZ9/2", "", withCookie(tok)); w.Code != 200 {
		t.Fatalf("detail: %d", w.Code)
	}
	if len(e.st.incFilters) != 1 {
		t.Fatalf("incident queries %d; want 1", len(e.st.incFilters))
	}
	f := e.st.incFilters[0]
	if !f.AnyStatus || f.BookingCode != "XYZ9" || f.Seq != 2 {
		t.Fatalf("incident filter %+v; want any status of XYZ9-2", f)
	}
}

func TestRetryPassesKey(t *testing.T) {
	e := newEnv(t)
	tok := e.login(t)
	w := e.do(http.MethodPost, "/api/reservations/ABC123/3/retry", "", withCookie(tok), withCSRF())
	if w.Code != 200 {
		t.Fatalf("retry: %d %s", w.Code, w.Body)
	}
	if got := e.st.retryArgs; got[0] != "ABC123" || got[1] != 3 {
		t.Fatalf("RetryReservation%v", got)
	}
}

func TestEventDetailPassesKey(t *testing.T) {
	e := newEnv(t)
	tok := e.login(t)
	sha := strings.Repeat("0f", 32)
	if w := e.do(http.MethodGet, "/api/events/kwentra/"+sha, "", withCookie(tok)); w.Code != 200 {
		t.Fatalf("event: %d", w.Code)
	}
	if got := e.st.eventArgs; got[0] != "kwentra" || got[1] != sha {
		t.Fatalf("AdminEvent%v", got)
	}
}

// Once the remembered-address table is full, unseen addresses share a single
// budget; it must still be a limit, and the table must not grow without bound.
func TestFailureTableIsBounded(t *testing.T) {
	clock := &fakeClock{t: time.Date(2026, 6, 1, 0, 0, 0, 0, time.UTC)}
	s := newSessions(testPassword)
	s.now = clock.now
	for i := 0; i < maxFailHosts+500; i++ {
		s.fail("h" + itoa(i))
	}
	if n := len(s.failures); n > maxFailHosts+1 {
		t.Fatalf("failure table holds %d addresses; bound is %d", n, maxFailHosts)
	}
	clock.add(failWindow + time.Second)
	s.fail("fresh")
	if n := len(s.failures); n > 2 {
		t.Fatalf("expired addresses kept: %d", n)
	}
	if s.limited("fresh") {
		t.Fatal("one failure limited a fresh address")
	}
}

func itoa(i int) string {
	b := []byte{}
	if i == 0 {
		return "0"
	}
	for i > 0 {
		b = append([]byte{byte('0' + i%10)}, b...)
		i /= 10
	}
	return string(b)
}
