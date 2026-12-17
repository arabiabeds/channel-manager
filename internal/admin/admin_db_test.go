//go:build dbtest

package admin_test

import (
	"bytes"
	"context"
	"crypto/rand"
	"crypto/sha256"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"os"
	"strconv"
	"strings"
	"sync"
	"testing"
	"testing/fstest"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/arabiabeds/channel-manager/internal/admin"
	"github.com/arabiabeds/channel-manager/internal/httpin"
	"github.com/arabiabeds/channel-manager/internal/relay"
	"github.com/arabiabeds/channel-manager/internal/secrets"
	"github.com/arabiabeds/channel-manager/internal/store"
)

const password = "admin password for tests"

// adminDB returns TEST_DATABASE_URL and a connection, dropping schema
// channel_manager before and after the test. Throwaway databases only.
func adminDB(t *testing.T) (string, *pgx.Conn) {
	t.Helper()
	url := os.Getenv("TEST_DATABASE_URL")
	if url == "" {
		t.Fatal("TEST_DATABASE_URL is not set; DB tests need a throwaway Postgres")
	}
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	conn, err := pgx.Connect(ctx, url)
	if err != nil {
		t.Fatalf("connect: %v", err)
	}
	drop := func() {
		c, cancel := context.WithTimeout(context.Background(), 10*time.Second)
		defer cancel()
		for _, q := range []string{"DROP SCHEMA IF EXISTS channel_manager CASCADE", "DROP TABLE IF EXISTS public.goose_db_version"} {
			if _, err := conn.Exec(c, q); err != nil {
				t.Errorf("%s: %v", q, err)
			}
		}
	}
	drop()
	t.Cleanup(func() {
		drop()
		_ = conn.Close(context.Background())
	})
	return url, conn
}

type syncBuf struct {
	mu sync.Mutex
	b  bytes.Buffer
}

func (s *syncBuf) Write(p []byte) (int, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.b.Write(p)
}

func (s *syncBuf) String() string {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.b.String()
}

type fx struct {
	conn *pgx.Conn
	st   *store.Store
	box  *secrets.Box
	srv  *httptest.Server
	tok  string
	logs *syncBuf
	ctx  context.Context
}

func newFx(t *testing.T) *fx {
	t.Helper()
	url, conn := adminDB(t)
	ctx, cancel := context.WithTimeout(context.Background(), 60*time.Second)
	t.Cleanup(cancel)
	if err := store.Migrate(ctx, url); err != nil {
		t.Fatalf("Migrate: %v", err)
	}
	st, err := store.Open(ctx, url)
	if err != nil {
		t.Fatalf("Open: %v", err)
	}
	t.Cleanup(st.Close)
	key := make([]byte, 32)
	if _, err := rand.Read(key); err != nil {
		t.Fatal(err)
	}
	box, err := secrets.New(base64.StdEncoding.EncodeToString(key))
	if err != nil {
		t.Fatal(err)
	}
	logs := &syncBuf{}
	lg := slog.New(slog.NewTextHandler(logs, &slog.HandlerOptions{Level: slog.LevelDebug}))
	ui := fstest.MapFS{"index.html": {Data: []byte("<!doctype html>")}}
	h := httpin.NewWithAdmin(st, nil, admin.Handler(st, password, ui, admin.Info{Version: "t"}, lg))
	srv := httptest.NewServer(h)
	t.Cleanup(srv.Close)
	f := &fx{conn: conn, st: st, box: box, srv: srv, logs: logs, ctx: ctx}
	resp, body := f.req(t, "POST", "/api/login", `{"password":"`+password+`"}`)
	if resp.StatusCode != 200 {
		t.Fatalf("login: %d %s", resp.StatusCode, body)
	}
	for _, c := range resp.Cookies() {
		if c.Name == "cm_session" {
			f.tok = c.Value
		}
	}
	if f.tok == "" {
		t.Fatal("no session cookie")
	}
	return f
}

// req sends a request with the session (once signed in) and the header.
func (f *fx) req(t *testing.T, method, path, body string) (*http.Response, []byte) {
	t.Helper()
	var rd io.Reader
	if body != "" {
		rd = strings.NewReader(body)
	}
	r, err := http.NewRequestWithContext(f.ctx, method, f.srv.URL+path, rd)
	if err != nil {
		t.Fatal(err)
	}
	r.Header.Set("X-CM-Request", "1")
	if f.tok != "" {
		r.AddCookie(&http.Cookie{Name: "cm_session", Value: f.tok})
	}
	resp, err := f.srv.Client().Do(r)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = resp.Body.Close() }()
	b, err := io.ReadAll(resp.Body)
	if err != nil {
		t.Fatal(err)
	}
	return resp, b
}

func (f *fx) exec(t *testing.T, sql string, args ...any) {
	t.Helper()
	if _, err := f.conn.Exec(f.ctx, sql, args...); err != nil {
		t.Fatalf("%s: %v", sql, err)
	}
}

func (f *fx) hotel(t *testing.T, name, ref, code string, creds []byte) int64 {
	t.Helper()
	var id int64
	if err := f.conn.QueryRow(f.ctx, `INSERT INTO channel_manager.hotels (name, source, source_hotel_ref, target_hotel_code)
		VALUES ($1, 'kwentra', $2, $3) RETURNING id`, name, ref, code).Scan(&id); err != nil {
		t.Fatal(err)
	}
	if creds != nil {
		sealed, err := f.box.Seal(creds, store.CredentialsAAD(id))
		if err != nil {
			t.Fatal(err)
		}
		f.exec(t, `UPDATE channel_manager.hotels SET source_credentials_enc = $2, enabled = true WHERE id = $1`, id, sealed)
	}
	return id
}

const roomJSON = `{"room_code":"DBL","board_code":"BB","check_in":"2027-01-10","check_out":"2027-01-12","holder":{"first":"Ada","last":"L"}}`

func (f *fx) room(t *testing.T, hotel int64, code string) {
	t.Helper()
	f.exec(t, `INSERT INTO channel_manager.reservations (booking_code, seq, hotel_id, line_id, room_index, desired, desired_status)
		VALUES ($1, 1, $2, 'L1', 0, $3::jsonb, 'active')`, code, hotel, roomJSON)
}

func errCode(t *testing.T, b []byte) string {
	t.Helper()
	var e struct {
		Error struct{ Code string } `json:"error"`
	}
	if err := json.Unmarshal(b, &e); err != nil {
		t.Fatalf("error body %s: %v", b, err)
	}
	return e.Error.Code
}

// recSource is a relay.Source that applies everything and remembers the jobs.
type recSource struct {
	mu   sync.Mutex
	jobs []relay.Job
}

func (s *recSource) Sync(_ context.Context, j relay.Job) relay.Result {
	s.mu.Lock()
	s.jobs = append(s.jobs, j)
	s.mu.Unlock()
	return relay.Result{Outcome: relay.Applied, SourceRef: "SRC-1", SourceState: []byte(`{}`)}
}

// Retrying a blocked room from the interface gets it sent by the real relay
// loop on its next run, and the room's incident is closed by the relay.
func TestRetryFromInterfaceIsSentByRelay(t *testing.T) {
	f := newFx(t)
	h := f.hotel(t, "Alpha", "1", "JP1", []byte(`{"username":"u","password":"p"}`))
	f.room(t, h, "BK1")
	// The relay found the room unmapped and blocked it.
	src := &recSource{}
	rl := relay.New(f.st, f.box, map[string]relay.Source{"kwentra": src}, slog.New(slog.NewTextHandler(io.Discard, nil)))
	if err := rl.RunOnce(f.ctx); err != nil {
		t.Fatal(err)
	}
	resp, body := f.req(t, "GET", "/api/reservations/BK1/1", "")
	if resp.StatusCode != 200 || !strings.Contains(string(body), `"state":"blocked"`) {
		t.Fatalf("before: %d %s; want blocked", resp.StatusCode, body)
	}
	resp, body = f.req(t, "GET", "/api/incidents?status=open", "")
	if !strings.Contains(string(body), `"kind":"relay_blocked"`) {
		t.Fatalf("no relay_blocked incident: %s", body)
	}
	// A further run does nothing while it is blocked.
	if err := rl.RunOnce(f.ctx); err != nil || len(src.jobs) != 0 {
		t.Fatalf("relay sent a blocked room: %v %d", err, len(src.jobs))
	}
	// A person fixes the cause and presses Retry.
	f.exec(t, `INSERT INTO channel_manager.room_maps VALUES ($1, 'DBL', '3')`, h)
	f.exec(t, `INSERT INTO channel_manager.rate_maps VALUES ($1, 'BB', '5')`, h)
	resp, body = f.req(t, "POST", "/api/reservations/BK1/1/retry", "")
	if resp.StatusCode != 200 || !strings.Contains(string(body), `"state":"waiting"`) {
		t.Fatalf("retry: %d %s; want 200 waiting", resp.StatusCode, body)
	}
	if err := rl.RunOnce(f.ctx); err != nil {
		t.Fatal(err)
	}
	if len(src.jobs) != 1 || src.jobs[0].BookingCode != "BK1" || src.jobs[0].RoomRef != "3" {
		t.Fatalf("relay jobs after retry = %+v; want BK1 once", src.jobs)
	}
	resp, body = f.req(t, "GET", "/api/reservations/BK1/1", "")
	if !strings.Contains(string(body), `"state":"sent"`) {
		t.Fatalf("after relay: %s; want sent", body)
	}
	_, body = f.req(t, "GET", "/api/incidents?status=open", "")
	if strings.Contains(string(body), "relay_blocked") {
		t.Errorf("incident still open after the room was sent: %s", body)
	}
	// Nothing is pending now: retry is refused.
	resp, body = f.req(t, "POST", "/api/reservations/BK1/1/retry", "")
	if resp.StatusCode != http.StatusConflict || errCode(t, body) != "nothing_to_retry" {
		t.Fatalf("retry of a sent room: %d %s; want 409 nothing_to_retry", resp.StatusCode, body)
	}
	resp, _ = f.req(t, "POST", "/api/reservations/NOPE/1/retry", "")
	if resp.StatusCode != http.StatusNotFound {
		t.Errorf("retry unknown: %d; want 404", resp.StatusCode)
	}
}

func TestEnableAndResolveOverHTTP(t *testing.T) {
	f := newFx(t)
	bare := f.hotel(t, "Bare", "1", "JP1", nil)
	ready := f.hotel(t, "Ready", "2", "JP2", []byte(`{"u":"x"}`))
	id := strconv.FormatInt(bare, 10)

	resp, body := f.req(t, "POST", "/api/hotels/"+id+"/enabled", `{"enabled":true}`)
	if resp.StatusCode != http.StatusConflict || errCode(t, body) != "no_credentials" {
		t.Fatalf("enable without credentials: %d %s; want 409 no_credentials", resp.StatusCode, body)
	}
	resp, body = f.req(t, "POST", "/api/hotels/"+strconv.FormatInt(ready, 10)+"/enabled", `{"enabled":false,"close_sale":false}`)
	if resp.StatusCode != 200 || !strings.Contains(string(body), `"enabled":false`) {
		t.Fatalf("disable: %d %s", resp.StatusCode, body)
	}
	resp, body = f.req(t, "POST", "/api/hotels/"+strconv.FormatInt(ready, 10)+"/enabled", `{"enabled":true}`)
	if resp.StatusCode != 200 || !strings.Contains(string(body), `"enabled":true`) {
		t.Fatalf("enable: %d %s", resp.StatusCode, body)
	}
	resp, _ = f.req(t, "POST", "/api/hotels/999999/enabled", `{"enabled":false,"close_sale":false}`)
	if resp.StatusCode != http.StatusNotFound {
		t.Errorf("unknown hotel: %d; want 404", resp.StatusCode)
	}

	if err := f.st.OpenIncident(f.ctx, store.Incident{Kind: "hotel_disabled", Priority: "high", HotelID: ready, Detail: "d"}); err != nil {
		t.Fatal(err)
	}
	var inc int64
	if err := f.conn.QueryRow(f.ctx, "SELECT id FROM channel_manager.incidents").Scan(&inc); err != nil {
		t.Fatal(err)
	}
	path := "/api/incidents/" + strconv.FormatInt(inc, 10) + "/resolve"
	if resp, body := f.req(t, "POST", path, ""); resp.StatusCode != http.StatusNoContent {
		t.Fatalf("resolve: %d %s", resp.StatusCode, body)
	}
	if resp, body := f.req(t, "POST", path, ""); resp.StatusCode != http.StatusConflict || errCode(t, body) != "not_open" {
		t.Fatalf("resolve twice: %d %s; want 409 not_open", resp.StatusCode, body)
	}
	if resp, _ := f.req(t, "POST", "/api/incidents/999999/resolve", ""); resp.StatusCode != http.StatusNotFound {
		t.Fatalf("resolve unknown: %d; want 404", resp.StatusCode)
	}
	_, body = f.req(t, "GET", "/api/incidents?status=resolved", "")
	if !strings.Contains(string(body), `"id":`+strconv.FormatInt(inc, 10)) {
		t.Errorf("resolved list lacks the incident: %s", body)
	}
}

func TestUnknownIDsAre404(t *testing.T) {
	f := newFx(t)
	for _, p := range []string{"/api/hotels/999999", "/api/reservations/NOPE/1", "/api/events/kwentra/" + strings.Repeat("ab", 32),
		"/api/events/kwentra/xyz", "/api/stop-sale/999999"} {
		if resp, body := f.req(t, "GET", p, ""); resp.StatusCode != http.StatusNotFound {
			t.Errorf("GET %s: %d %s; want 404", p, resp.StatusCode, body)
		}
	}
}

// Nothing derived from the sealed columns appears in any answer, and the
// log never holds the password or the session token.
func TestNoResponseLeaksSecrets(t *testing.T) {
	f := newFx(t)
	credsPlain := []byte(`{"username":"LEAKUSER","password":"LEAKPASS"}`)
	h := f.hotel(t, "Alpha", "T1", "JP1", credsPlain)
	tokensSealed, err := f.box.Seal([]byte(`{"access":"LEAKACCESS","refresh":"LEAKREFRESH"}`), store.TokensAAD(h))
	if err != nil {
		t.Fatal(err)
	}
	f.exec(t, `UPDATE channel_manager.hotels SET source_tokens_enc = $2 WHERE id = $1`, h, tokensSealed)
	f.exec(t, `INSERT INTO channel_manager.room_maps VALUES ($1, 'DBL', '3')`, h)
	f.room(t, h, "BK1")
	f.exec(t, `UPDATE channel_manager.reservations SET source_state = '{"note":"LEAKSTATE"}' WHERE booking_code = 'BK1'`)
	f.exec(t, `INSERT INTO channel_manager.stop_sale_days (hotel_id, target_room_code, night, closed, reason) VALUES ($1, 'DBL', current_date, true, 'r')`, h)
	if err := f.st.OpenIncident(f.ctx, store.Incident{Kind: "relay_blocked", Priority: "high", HotelID: h, BookingCode: "BK1", Seq: 1, Detail: "d"}); err != nil {
		t.Fatal(err)
	}
	body := []byte(`{"event_id":"e1"}`)
	sum := sha256.Sum256(body)
	if err := f.st.SaveEvent(f.ctx, store.InboundEvent{Source: "kwentra", SourceEventID: "e1", BodySHA256: sum[:], HubEventID: "h",
		SourceHotelRef: "T1", DataType: "availability", Body: body}); err != nil {
		t.Fatal(err)
	}
	var credsSealed []byte
	if err := f.conn.QueryRow(f.ctx, "SELECT source_credentials_enc FROM channel_manager.hotels WHERE id = $1", h).Scan(&credsSealed); err != nil {
		t.Fatal(err)
	}
	hid := strconv.FormatInt(h, 10)
	var all bytes.Buffer
	for _, p := range []string{"/api/session", "/api/overview", "/api/hotels", "/api/hotels/" + hid, "/api/reservations",
		"/api/reservations/BK1/1", "/api/incidents", "/api/events", "/api/events/kwentra/" + hex.EncodeToString(sum[:]),
		"/api/stop-sale", "/api/stop-sale/" + hid} {
		resp, b := f.req(t, "GET", p, "")
		if resp.StatusCode != 200 {
			t.Errorf("GET %s: %d %s", p, resp.StatusCode, b)
		}
		all.Write(b)
	}
	for _, w := range [][2]string{{"/api/hotels/" + hid + "/enabled", `{"enabled":true}`}, {"/api/reservations/BK1/1/retry", ""}} {
		resp, b := f.req(t, "POST", w[0], w[1])
		if resp.StatusCode != 200 {
			t.Errorf("POST %s: %d %s", w[0], resp.StatusCode, b)
		}
		all.Write(b)
	}
	out := all.String()
	if !strings.Contains(out, `"credentials_present":true`) {
		t.Error("credentials_present missing; the crawl did not see the hotel")
	}
	for _, s := range [][]byte{credsSealed, tokensSealed} {
		s256 := sha256.Sum256(s)
		for _, enc := range []string{hex.EncodeToString(s), base64.StdEncoding.EncodeToString(s), base64.RawURLEncoding.EncodeToString(s),
			hex.EncodeToString(s256[:]), hex.EncodeToString(s[:8]), base64.StdEncoding.EncodeToString(s[:9])} {
			if strings.Contains(out, enc) {
				t.Errorf("response contains a form of a sealed column: %q", enc)
			}
		}
	}
	for _, m := range []string{"LEAKUSER", "LEAKPASS", "LEAKACCESS", "LEAKREFRESH", "LEAKSTATE", "source_credentials", "source_tokens", "source_state", password, f.tok} {
		if strings.Contains(out, m) {
			t.Errorf("response contains %q", m)
		}
	}
	// Bad sign-ins and the logout must not log the password or the token.
	f.req(t, "POST", "/api/login", `{"password":"`+password+`x"}`)
	f.req(t, "POST", "/api/logout", "")
	logs := f.logs.String()
	for _, m := range []string{password, f.tok} {
		if strings.Contains(logs, m) {
			t.Errorf("log contains %q", m)
		}
	}
}

func TestReservationFiltersOverHTTP(t *testing.T) {
	f := newFx(t)
	h1 := f.hotel(t, "Alpha", "1", "JP1", []byte(`{}`))
	h2 := f.hotel(t, "Beta", "2", "JP2", []byte(`{}`))
	for i := 0; i < 55; i++ {
		f.exec(t, `INSERT INTO channel_manager.reservations (booking_code, seq, hotel_id, line_id, room_index, desired, desired_status, desired_at)
			VALUES ($1, 1, $2, 'L1', 0, $3::jsonb, 'active', now() - make_interval(mins => $4))`, "PG"+strconv.Itoa(100+i), h1, roomJSON, i)
	}
	f.room(t, h2, "OTHER1")
	f.exec(t, `UPDATE channel_manager.reservations SET applied = desired, applied_status = 'active' WHERE booking_code = 'OTHER1'`)
	type page struct {
		Items []struct {
			BookingCode string `json:"booking_code"`
			HotelID     int64  `json:"hotel_id"`
			State       string `json:"state"`
		} `json:"items"`
		HasMore bool `json:"has_more"`
	}
	get := func(q string) (int, page) {
		resp, b := f.req(t, "GET", "/api/reservations?"+q, "")
		var p page
		if resp.StatusCode == 200 {
			if err := json.Unmarshal(b, &p); err != nil {
				t.Fatal(err)
			}
		}
		return resp.StatusCode, p
	}
	code, p1 := get("hotel=" + strconv.FormatInt(h1, 10))
	if code != 200 || len(p1.Items) != 50 || !p1.HasMore {
		t.Fatalf("page 1: %d, %d items, more=%v; want 50, true", code, len(p1.Items), p1.HasMore)
	}
	_, p2 := get("hotel=" + strconv.FormatInt(h1, 10) + "&page=2")
	if len(p2.Items) != 5 || p2.HasMore {
		t.Fatalf("page 2: %d items, more=%v; want 5, false", len(p2.Items), p2.HasMore)
	}
	seen := map[string]bool{}
	for _, it := range append(p1.Items, p2.Items...) {
		if seen[it.BookingCode] || it.HotelID != h1 {
			t.Fatalf("duplicate or foreign row %+v", it)
		}
		seen[it.BookingCode] = true
	}
	_, p3 := get("hotel=" + strconv.FormatInt(h1, 10) + "&page=3")
	if len(p3.Items) != 0 || p3.HasMore || p3.Items == nil {
		t.Errorf("page 3: %+v; want empty list", p3)
	}
	_, ps := get("state=sent")
	if len(ps.Items) != 1 || ps.Items[0].BookingCode != "OTHER1" {
		t.Errorf("state=sent: %+v", ps.Items)
	}
	_, pq := get("q=pg10&state=waiting&hotel=" + strconv.FormatInt(h1, 10))
	if len(pq.Items) != 10 {
		t.Errorf("q=pg10: %d items; want 10 (PG100..PG109)", len(pq.Items))
	}
	_, pn := get("q=pg10&hotel=" + strconv.FormatInt(h2, 10))
	if len(pn.Items) != 0 {
		t.Errorf("q with other hotel: %d items; want 0", len(pn.Items))
	}
	for _, bad := range []string{"state=nope", "hotel=x", "page=0", "page=-1"} {
		if code, _ := get(bad); code != http.StatusBadRequest {
			t.Errorf("%s: %d; want 400", bad, code)
		}
	}
}
