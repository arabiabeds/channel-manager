package kwentra_test

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"net/url"
	"reflect"
	"strings"
	"sync"
	"testing"

	"github.com/arabiabeds/channel-manager/internal/kwentra"
)

// Secrets used by every test; no error string may contain "SECRET".
const (
	tenant       = 1478
	username     = "ota_integration"
	password     = "pw-SECRET-p4ss"
	validAccess  = "acc-SECRET-1"
	validRefresh = "ref-SECRET-1"
)

// memStore is a TokenStore guarded by a real mutex.
type memStore struct {
	mu       sync.Mutex
	t        kwentra.Tokens
	replaces int
}

func (m *memStore) Load(context.Context) (kwentra.Tokens, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	return m.t, nil
}

func (m *memStore) Replace(_ context.Context, fn func(kwentra.Tokens) (kwentra.Tokens, error)) (kwentra.Tokens, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	t, err := fn(m.t)
	if err != nil {
		return kwentra.Tokens{}, err
	}
	m.t = t
	m.replaces++
	return t, nil
}

func (m *memStore) get() kwentra.Tokens {
	m.mu.Lock()
	defer m.mu.Unlock()
	return m.t
}

type jsonRaw = json.RawMessage

func mustUnmarshal(t *testing.T, b []byte, v any) {
	t.Helper()
	if err := json.Unmarshal(b, v); err != nil {
		t.Fatalf("unmarshal %s: %v", b, err)
	}
}

func validStore() *memStore {
	return &memStore{t: kwentra.Tokens{Access: validAccess, Refresh: validRefresh}}
}

// request is one raw request as the server received it.
type request struct {
	Method, Path, RawQuery string
	Header                 http.Header
	Body                   []byte
}

func (r request) query() url.Values {
	v, _ := url.ParseQuery(r.RawQuery)
	return v
}

func (r request) bearer() string { return strings.TrimPrefix(r.Header.Get("Authorization"), "Bearer ") }

func (r request) isToken() bool { return strings.HasPrefix(r.Path, "/api/token/") }

// server records every raw request and hands it to h.
type server struct {
	*httptest.Server
	mu   sync.Mutex
	reqs []request
}

func newServer(t *testing.T, h func(w http.ResponseWriter, r request)) *server {
	t.Helper()
	s := &server{}
	s.Server = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, hr *http.Request) {
		b, _ := io.ReadAll(hr.Body)
		r := request{Method: hr.Method, Path: hr.URL.Path, RawQuery: hr.URL.RawQuery, Header: hr.Header.Clone(), Body: b}
		s.mu.Lock()
		s.reqs = append(s.reqs, r)
		s.mu.Unlock()
		h(w, r)
	}))
	t.Cleanup(s.Close)
	return s
}

func (s *server) requests() []request {
	s.mu.Lock()
	defer s.mu.Unlock()
	return append([]request(nil), s.reqs...)
}

func (s *server) count(method, path string) int {
	n := 0
	for _, r := range s.requests() {
		if r.Method == method && r.Path == path {
			n++
		}
	}
	return n
}

// apiRequests are the requests that are not to a token endpoint.
func (s *server) apiRequests() []request {
	var out []request
	for _, r := range s.requests() {
		if !r.isToken() {
			out = append(out, r)
		}
	}
	return out
}

func reply(w http.ResponseWriter, status int, body string) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(status)
	io.WriteString(w, body)
}

func newClient(t *testing.T, base string, store kwentra.TokenStore) *kwentra.Client {
	t.Helper()
	c, err := kwentra.New(kwentra.Config{BaseURL: base, TenantID: tenant, Username: username, Password: password, Tokens: store})
	if err != nil {
		t.Fatalf("New: %v", err)
	}
	return c
}

func asError(t *testing.T, err error) *kwentra.Error {
	t.Helper()
	var e *kwentra.Error
	if !errors.As(err, &e) {
		t.Fatalf("error %v (%T) is not *kwentra.Error", err, err)
	}
	return e
}

func wantKind(t *testing.T, err error, k kwentra.Kind) *kwentra.Error {
	t.Helper()
	if err == nil {
		t.Fatalf("got nil error, want kind %v", k)
	}
	e := asError(t, err)
	if e.Kind != k {
		t.Fatalf("kind = %v, want %v (err: %v)", e.Kind, k, err)
	}
	noSecret(t, err)
	return e
}

// noSecret fails if any representation of err or its chain carries a secret.
func noSecret(t *testing.T, err error) {
	t.Helper()
	for e := err; e != nil; e = errors.Unwrap(e) {
		for _, s := range []string{e.Error(), fmt.Sprintf("%+v", e), fmt.Sprintf("%#v", e)} {
			if strings.Contains(s, "SECRET") {
				t.Fatalf("error leaks a secret: %s", s)
			}
		}
	}
}

// jsonEqual compares two JSON documents structurally, keeping number literals
// as written (so 135.10 != 135.1).
func jsonEqual(t *testing.T, got []byte, want string) {
	t.Helper()
	dec := func(b []byte) any {
		d := json.NewDecoder(bytes.NewReader(b))
		d.UseNumber()
		var v any
		if err := d.Decode(&v); err != nil {
			t.Fatalf("decode %s: %v", b, err)
		}
		return v
	}
	g, w := dec(got), dec([]byte(want))
	if !reflect.DeepEqual(g, w) {
		t.Fatalf("body mismatch\n got: %s\nwant: %s", got, want)
	}
}

// guideReservation is the create example of the guide ("Creating a reservation").
func guideReservation() kwentra.Reservation {
	return kwentra.Reservation{
		ArrivalDate: "2026-12-01", DepartureDate: "2026-12-04",
		CheckInTime: "14:00", CheckOutTime: "12:00",
		Channel: 7, VoucherNo: "OTA-123456", Country: "AE", PurposeOfStay: "1",
		Name: 8812, OtherNames: []int64{8813},
		Remarks: "Late arrival, around 23:00. Twin beds if possible.",
		Nights: []kwentra.NightRange{{
			FromDate: "2026-12-01", ToDate: "2026-12-03", RoomType: 3, Rate: 25, Adults: 2,
			Children: []kwentra.Child{{Age: 7}},
		}},
	}
}

// Guide create response (bare).
const guideCreateResponse = `{
    "id": 15646,
    "confirmation_number": "NOOR-i-000015646",
    "arrival_date": "2026-12-01",
    "departure_date": "2026-12-04",
    "channel": 7,
    "voucher_no": "OTA-123456",
    "updated_on": "2026-11-23T11:42:07.512339+04:00",
    "room_nights": [
        { "date": "2026-12-01", "room_type": 3, "rate_amount": 135.0, "number_of_adults": 2, "number_of_children": 1 }
    ]
}`
