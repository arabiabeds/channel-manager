package kwentra_test

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/arabiabeds/channel-manager/internal/kwentra"
)

const (
	invalidTokenBody = `{"detail": "Token is invalid or expired", "code": "token_not_valid"}`
	badCredsBody     = `{"detail": "No active account found with the given credentials"}`
	okReservation    = `{"reservation":{"id":15646,"state":{"name":"Expected"}}}`
)

// kwentraAuth is a small Kwentra auth model: a set of accepted access tokens
// and single-use (rotating) refresh tokens.
type kwentraAuth struct {
	mu        sync.Mutex
	access    map[string]bool
	refresh   map[string]kwentra.Tokens // refresh token -> pair it yields (consumed on use)
	login     *kwentra.Tokens           // nil: credentials refused
	loginCode int                       // non-zero: answer the login with this status
	delay     time.Duration             // added to every refresh
	apiBody   string
}

func (a *kwentraAuth) handle(w http.ResponseWriter, r request) {
	var body map[string]string
	json.Unmarshal(r.Body, &body)
	a.mu.Lock()
	defer a.mu.Unlock()
	switch r.Path {
	case "/api/token/":
		if a.loginCode != 0 {
			reply(w, a.loginCode, `{"detail":"Your password has expired."}`)
			return
		}
		if a.login == nil || body["username"] != username || body["password"] != password {
			reply(w, 401, badCredsBody)
			return
		}
		a.access[a.login.Access] = true
		reply(w, 200, `{"access":"`+a.login.Access+`","refresh":"`+a.login.Refresh+`"}`)
	case "/api/token/refresh/":
		time.Sleep(a.delay)
		p, ok := a.refresh[body["refresh"]]
		if !ok {
			reply(w, 401, invalidTokenBody)
			return
		}
		delete(a.refresh, body["refresh"])
		a.access[p.Access] = true
		reply(w, 200, `{"access":"`+p.Access+`","refresh":"`+p.Refresh+`"}`)
	default:
		if !a.access[r.bearer()] {
			reply(w, 401, invalidTokenBody)
			return
		}
		b := a.apiBody
		if b == "" {
			b = okReservation
		}
		reply(w, 200, b)
	}
}

func (a *kwentraAuth) revoke(access string) {
	a.mu.Lock()
	delete(a.access, access)
	a.mu.Unlock()
}

func newAuth() *kwentraAuth {
	return &kwentraAuth{access: map[string]bool{}, refresh: map[string]kwentra.Tokens{}}
}

func allCarryTenant(t *testing.T, s *server) {
	t.Helper()
	for _, r := range s.requests() {
		if r.query().Get("tenant_id") != "1478" {
			t.Fatalf("%s %s?%s has no tenant_id", r.Method, r.Path, r.RawQuery)
		}
		if r.Method == "POST" && !strings.HasPrefix(r.Header.Get("Content-Type"), "application/json") {
			t.Fatalf("%s %s Content-Type = %q", r.Method, r.Path, r.Header.Get("Content-Type"))
		}
	}
}

func TestNoPairObtainsOneWithPassword(t *testing.T) {
	a := newAuth()
	a.login = &kwentra.Tokens{Access: "acc-SECRET-L", Refresh: "ref-SECRET-L"}
	s := newServer(t, a.handle)
	store := &memStore{}
	if _, err := newClient(t, s.URL, store).GetReservation(context.Background(), 15646); err != nil {
		t.Fatal(err)
	}
	rs := s.requests()
	if len(rs) != 2 || rs[0].Path != "/api/token/" || rs[0].Method != "POST" || rs[1].bearer() != "acc-SECRET-L" {
		t.Fatalf("requests = %+v", rs)
	}
	jsonEqual(t, rs[0].Body, `{"username":"ota_integration","password":"pw-SECRET-p4ss"}`)
	if rs[1].Header.Get("Authorization") != "Bearer acc-SECRET-L" {
		t.Fatalf("Authorization = %q", rs[1].Header.Get("Authorization"))
	}
	if store.get() != *a.login {
		t.Fatalf("stored %+v", store.get())
	}
	allCarryTenant(t, s)
}

func TestRefreshRotatesAndRetriesOnce(t *testing.T) {
	a := newAuth()
	a.refresh[validRefresh] = kwentra.Tokens{Access: "acc-SECRET-2", Refresh: "ref-SECRET-2"}
	a.refresh["ref-SECRET-2"] = kwentra.Tokens{Access: "acc-SECRET-3", Refresh: "ref-SECRET-3"}
	s := newServer(t, a.handle)
	store := validStore() // validAccess is not accepted by the server: expired
	c := newClient(t, s.URL, store)

	if _, err := c.GetReservation(context.Background(), 15646); err != nil {
		t.Fatal(err)
	}
	if got := store.get(); got != (kwentra.Tokens{Access: "acc-SECRET-2", Refresh: "ref-SECRET-2"}) {
		t.Fatalf("stored %+v, want the rotated pair", got)
	}
	a.revoke("acc-SECRET-2")
	if _, err := c.CreateReservation(context.Background(), guideReservation()); err != nil {
		t.Fatal(err)
	}
	if store.get().Refresh != "ref-SECRET-3" {
		t.Fatalf("second refresh did not use the rotated token; stored %+v", store.get())
	}
	var refreshBodies []string
	for _, r := range s.requests() {
		if r.Path == "/api/token/refresh/" {
			refreshBodies = append(refreshBodies, string(r.Body))
		}
	}
	if len(refreshBodies) != 2 {
		t.Fatalf("refreshes = %d, want 2", len(refreshBodies))
	}
	jsonEqual(t, []byte(refreshBodies[0]), `{"refresh":"ref-SECRET-1"}`)
	jsonEqual(t, []byte(refreshBodies[1]), `{"refresh":"ref-SECRET-2"}`)
	if n := s.count("POST", "/api/token/"); n != 0 {
		t.Fatalf("password used %d times", n)
	}
	if n := len(s.apiRequests()); n != 4 {
		t.Fatalf("API requests = %d, want 4 (two calls, each retried once)", n)
	}
	allCarryTenant(t, s)
}

func TestPasswordFallback(t *testing.T) {
	cases := []struct {
		name  string
		store kwentra.Tokens
		wantR int // refresh attempts
	}{
		{"refresh refused", kwentra.Tokens{Access: validAccess, Refresh: validRefresh}, 1},
		{"no refresh token", kwentra.Tokens{Access: validAccess}, 0},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			a := newAuth()
			a.login = &kwentra.Tokens{Access: "acc-SECRET-L", Refresh: "ref-SECRET-L"}
			s := newServer(t, a.handle)
			store := &memStore{t: tc.store}
			if _, err := newClient(t, s.URL, store).GetReservation(context.Background(), 1); err != nil {
				t.Fatal(err)
			}
			if n := s.count("POST", "/api/token/"); n != 1 {
				t.Fatalf("logins = %d, want 1", n)
			}
			if n := s.count("POST", "/api/token/refresh/"); n != tc.wantR {
				t.Fatalf("refreshes = %d, want %d", n, tc.wantR)
			}
			if store.get() != *a.login {
				t.Fatalf("stored %+v", store.get())
			}
		})
	}
}

func TestAuthFailures(t *testing.T) {
	cases := []struct {
		name      string
		setup     func(*kwentraAuth)
		store     kwentra.Tokens
		kind      kwentra.Kind
		message   string
		logins    int
		refreshes int
		apiCalls  int
	}{
		{
			name: "credentials refused after refresh refused", store: kwentra.Tokens{Access: validAccess, Refresh: validRefresh},
			setup: func(*kwentraAuth) {}, kind: kwentra.KindAuth,
			message: "No active account found with the given credentials", logins: 1, refreshes: 1, apiCalls: 1,
		},
		{
			name: "credentials refused with empty store", setup: func(*kwentraAuth) {}, kind: kwentra.KindAuth,
			message: "No active account found with the given credentials", logins: 1, apiCalls: 0,
		},
		{
			name: "password expired", setup: func(a *kwentraAuth) { a.loginCode = 403 }, kind: kwentra.KindPasswordExpired, logins: 1,
		},
		{
			name: "second 401 after a good refresh", store: kwentra.Tokens{Access: validAccess, Refresh: validRefresh},
			setup: func(a *kwentraAuth) {
				a.refresh[validRefresh] = kwentra.Tokens{Access: "acc-SECRET-dead", Refresh: "ref-SECRET-2"}
			},
			kind: kwentra.KindAuth, refreshes: 1, apiCalls: 2,
		},
		{
			name: "password works but API still refuses", store: kwentra.Tokens{Access: validAccess, Refresh: validRefresh},
			setup: func(a *kwentraAuth) { a.login = &kwentra.Tokens{Access: "acc-SECRET-dead", Refresh: "ref-SECRET-L"} },
			kind:  kwentra.KindAuth, logins: 1, refreshes: 1, apiCalls: 2,
		},
	}
	for _, tc := range cases {
		for _, write := range []bool{false, true} {
			name := tc.name + map[bool]string{false: "/read", true: "/write"}[write]
			t.Run(name, func(t *testing.T) {
				a := newAuth()
				tc.setup(a)
				deadAPI := tc.name == "second 401 after a good refresh" || tc.name == "password works but API still refuses"
				s := newServer(t, func(w http.ResponseWriter, r request) {
					if deadAPI && !r.isToken() {
						reply(w, 401, invalidTokenBody)
						return
					}
					a.handle(w, r)
				})
				c := newClient(t, s.URL, &memStore{t: tc.store})
				var err error
				if write {
					_, err = c.CreateReservation(context.Background(), guideReservation())
				} else {
					_, err = c.GetReservation(context.Background(), 1)
				}
				e := wantKind(t, err, tc.kind)
				if tc.message != "" && !strings.Contains(e.Message, tc.message) {
					t.Fatalf("Message = %q, want the server's detail %q", e.Message, tc.message)
				}
				for _, sentinel := range []error{kwentra.ErrRejected, kwentra.ErrAmbiguous, kwentra.ErrUnavailable} {
					if errors.Is(err, sentinel) {
						t.Fatalf("auth error matches %v", sentinel)
					}
				}
				if n := s.count("POST", "/api/token/"); n != tc.logins {
					t.Fatalf("logins = %d, want %d", n, tc.logins)
				}
				if n := s.count("POST", "/api/token/refresh/"); n != tc.refreshes {
					t.Fatalf("refreshes = %d, want %d", n, tc.refreshes)
				}
				if n := len(s.apiRequests()); n != tc.apiCalls {
					t.Fatalf("API calls = %d, want %d", n, tc.apiCalls)
				}
			})
		}
	}
}

// A pair just obtained with the password that is then refused (e.g. expired
// between issue and use) must go through the documented path: refresh and retry once.
func TestFreshPairRefusedIsRefreshed(t *testing.T) {
	a := newAuth()
	a.login = &kwentra.Tokens{Access: "acc-SECRET-L", Refresh: "ref-SECRET-L"}
	a.refresh["ref-SECRET-L"] = kwentra.Tokens{Access: "acc-SECRET-R", Refresh: "ref-SECRET-R"}
	s := newServer(t, func(w http.ResponseWriter, r request) {
		if r.bearer() == "acc-SECRET-L" {
			reply(w, 401, invalidTokenBody)
			return
		}
		a.handle(w, r)
	})
	if _, err := newClient(t, s.URL, &memStore{}).GetReservation(context.Background(), 1); err != nil {
		t.Fatalf("401 after obtaining a pair was not refreshed and retried: %v (logins=%d refreshes=%d)",
			err, s.count("POST", "/api/token/"), s.count("POST", "/api/token/refresh/"))
	}
	if s.count("POST", "/api/token/") != 1 || s.count("POST", "/api/token/refresh/") != 1 {
		t.Fatalf("logins=%d refreshes=%d", s.count("POST", "/api/token/"), s.count("POST", "/api/token/refresh/"))
	}
}

// staleStore hands out an old pair on Load while Replace sees the pair another
// worker already stored.
type staleStore struct {
	memStore
	stale kwentra.Tokens
}

func (s *staleStore) Load(context.Context) (kwentra.Tokens, error) { return s.stale, nil }

func TestAnotherWorkerAlreadyRefreshed(t *testing.T) {
	a := newAuth()
	a.access["acc-SECRET-fresh"] = true
	s := newServer(t, a.handle)
	store := &staleStore{stale: kwentra.Tokens{Access: validAccess, Refresh: validRefresh}}
	store.t = kwentra.Tokens{Access: "acc-SECRET-fresh", Refresh: "ref-SECRET-fresh"}
	if _, err := newClient(t, s.URL, store).GetReservation(context.Background(), 1); err != nil {
		t.Fatal(err)
	}
	rs := s.requests()
	if len(rs) != 2 || rs[0].isToken() || rs[1].isToken() || rs[1].bearer() != "acc-SECRET-fresh" {
		t.Fatalf("requests = %+v; want two API calls, the second with the stored token and no token call", rs)
	}
}

func TestConcurrentExpiryRefreshesOnce(t *testing.T) {
	a := newAuth()
	a.refresh[validRefresh] = kwentra.Tokens{Access: "acc-SECRET-2", Refresh: "ref-SECRET-2"}
	a.delay = 20 * time.Millisecond
	s := newServer(t, a.handle)
	store := validStore()
	c := newClient(t, s.URL, store)
	const n = 24
	var wg sync.WaitGroup
	errs := make(chan error, n)
	for i := 0; i < n; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			_, err := c.GetReservation(context.Background(), 1)
			errs <- err
		}()
	}
	wg.Wait()
	close(errs)
	for err := range errs {
		if err != nil {
			t.Fatal(err)
		}
	}
	if r := s.count("POST", "/api/token/refresh/"); r != 1 {
		t.Fatalf("refreshes = %d, want exactly 1", r)
	}
	if l := s.count("POST", "/api/token/"); l != 0 {
		t.Fatalf("logins = %d", l)
	}
	if store.get().Refresh != "ref-SECRET-2" {
		t.Fatalf("stored %+v", store.get())
	}
}

func TestTokenEndpointRedirectIsWrongTenant(t *testing.T) {
	s := newServer(t, func(w http.ResponseWriter, r request) {
		w.Header().Set("Location", "/accounts/login/")
		w.WriteHeader(http.StatusFound)
	})
	_, err := newClient(t, s.URL, &memStore{}).GetReservation(context.Background(), 1)
	wantKind(t, err, kwentra.KindWrongTenant)
	if errors.Is(err, kwentra.ErrRejected) || errors.Is(err, kwentra.ErrUnavailable) {
		t.Fatal("wrong tenant matches a retry/reject sentinel")
	}
	if n := len(s.requests()); n != 1 {
		t.Fatalf("requests = %d (redirect followed?)", n)
	}
}

func TestTransportErrorsCarryNoSecret(t *testing.T) {
	s := newServer(t, func(http.ResponseWriter, request) {})
	url := s.URL
	s.Close()
	ctx := context.Background()
	for name, store := range map[string]*memStore{"login": {}, "refresh": {t: kwentra.Tokens{Refresh: validRefresh}}, "api": validStore()} {
		c := newClient(t, url, store)
		_, err := c.GetReservation(ctx, 1)
		if err == nil {
			t.Fatalf("%s: no error", name)
		}
		noSecret(t, err)
		err = c.Cancel(ctx, 1, "reason")
		noSecret(t, err)
	}
}

func TestConcurrentEmptyStoreLogsInOnce(t *testing.T) {
	a := newAuth()
	a.login = &kwentra.Tokens{Access: "acc-SECRET-L", Refresh: "ref-SECRET-L"}
	s := newServer(t, func(w http.ResponseWriter, r request) {
		if r.Path == "/api/token/" {
			time.Sleep(20 * time.Millisecond)
		}
		a.handle(w, r)
	})
	c := newClient(t, s.URL, &memStore{})
	var wg sync.WaitGroup
	for i := 0; i < 16; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			if _, err := c.GetReservation(context.Background(), 1); err != nil {
				t.Error(err)
			}
		}()
	}
	wg.Wait()
	if n := s.count("POST", "/api/token/"); n != 1 {
		t.Fatalf("logins = %d, want 1", n)
	}
}

func TestRetryAfter401ResendsTheSameBody(t *testing.T) {
	a := newAuth()
	a.refresh[validRefresh] = kwentra.Tokens{Access: "acc-SECRET-2", Refresh: "ref-SECRET-2"}
	a.apiBody = guideCreateResponse
	s := newServer(t, a.handle)
	if _, err := newClient(t, s.URL, validStore()).CreateReservation(context.Background(), guideReservation()); err != nil {
		t.Fatal(err)
	}
	api := s.apiRequests()
	if len(api) != 2 || string(api[0].Body) != string(api[1].Body) || len(api[0].Body) == 0 {
		t.Fatalf("retried write differs: %d requests", len(api))
	}
	if api[1].bearer() != "acc-SECRET-2" {
		t.Fatalf("retry bearer = %q", api[1].bearer())
	}
}
