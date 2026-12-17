//go:build dbtest

package e2e_test

import (
	"context"
	"crypto/rand"
	"encoding/base64"
	"encoding/json"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"sort"
	"strconv"
	"strings"
	"testing"
	"testing/fstest"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/arabiabeds/channel-manager/internal/admin"
	"github.com/arabiabeds/channel-manager/internal/events"
	"github.com/arabiabeds/channel-manager/internal/httpin"
	"github.com/arabiabeds/channel-manager/internal/juniper"
	"github.com/arabiabeds/channel-manager/internal/kwentra/adapter"
	"github.com/arabiabeds/channel-manager/internal/kwentra/kwentratest"
	"github.com/arabiabeds/channel-manager/internal/reader"
	"github.com/arabiabeds/channel-manager/internal/relay"
	"github.com/arabiabeds/channel-manager/internal/secrets"
	"github.com/arabiabeds/channel-manager/internal/stopsale"
	"github.com/arabiabeds/channel-manager/internal/store"
)

// The relay-off cycle through the real components: admin API (or the relay's
// fault path), Push Hub handler and applier, off watch and stop sale writer
// against a recording Juniper. Every loop is driven with RunOnce.

const adminPassword = "admin-pass-e2e-0123"

type roEnv struct {
	t     *testing.T
	ctx   context.Context
	conn  *pgx.Conn
	st    *store.Store
	box   *secrets.Box
	kw    *kwentratest.Server
	jp    *jpServer
	rl    *relay.Relay
	sw    *stopsale.Writer
	ap    *events.Applier
	hub   http.Handler
	ow    *relay.OffWatch
	web   *httptest.Server
	tok   string
	evSeq int
	seen  int // Juniper requests already looked at
}

func newRoEnv(t *testing.T) *roEnv {
	t.Helper()
	url, conn := e2eDB(t)
	ctx, cancel := context.WithTimeout(context.Background(), 120*time.Second)
	t.Cleanup(cancel)
	if err := store.Migrate(ctx, url); err != nil {
		t.Fatal(err)
	}
	st, err := store.Open(ctx, url)
	if err != nil {
		t.Fatal(err)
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
	lg := slog.New(slog.NewTextHandler(io.Discard, nil))
	kw := kwentratest.New()
	t.Cleanup(kw.Close)
	jp := newJuniper(t)
	evSources := map[string]events.Source{"kwentra": adapter.Events{}}
	e := &roEnv{t: t, ctx: ctx, conn: conn, st: st, box: box, kw: kw, jp: jp,
		rl:  relay.New(st, box, map[string]relay.Source{"kwentra": adapter.New(kw.URL, st, box, kw.Client())}, lg),
		sw:  stopsale.New(st, juniper.NewStopSale(jp.URL, juniperEmail, juniperPassword, jp.Client()), lg),
		ap:  events.NewApplier(st, evSources, lg),
		hub: events.Handler(st, evSources, hubToken, lg),
		ow:  relay.NewOffWatch(st, lg),
	}
	ui := fstest.MapFS{"index.html": {Data: []byte("<!doctype html>")}}
	e.web = httptest.NewServer(httpin.NewWithAdmin(st, e.hub, admin.Handler(st, adminPassword, ui, admin.Info{Version: "t"}, lg)))
	t.Cleanup(e.web.Close)
	resp := e.post("/api/login", `{"password":"`+adminPassword+`"}`)
	for _, c := range resp.Cookies() {
		if c.Name == "cm_session" {
			e.tok = c.Value
		}
	}
	if e.tok == "" {
		t.Fatal("no session")
	}
	return e
}

func (e *roEnv) post(path, body string) *http.Response {
	e.t.Helper()
	r, err := http.NewRequestWithContext(e.ctx, "POST", e.web.URL+path, strings.NewReader(body))
	if err != nil {
		e.t.Fatal(err)
	}
	r.Header.Set("X-CM-Request", "1")
	if e.tok != "" {
		r.AddCookie(&http.Cookie{Name: "cm_session", Value: e.tok})
	}
	resp, err := e.web.Client().Do(r)
	if err != nil {
		e.t.Fatal(err)
	}
	_, _ = io.Copy(io.Discard, resp.Body)
	_ = resp.Body.Close()
	return resp
}

func (e *roEnv) exec(q string, args ...any) {
	e.t.Helper()
	if _, err := e.conn.Exec(e.ctx, q, args...); err != nil {
		e.t.Fatalf("%s: %v", q, err)
	}
}

func (e *roEnv) num(q string, args ...any) int {
	e.t.Helper()
	var n int
	if err := e.conn.QueryRow(e.ctx, q, args...).Scan(&n); err != nil {
		e.t.Fatalf("%s: %v", q, err)
	}
	return n
}

func (e *roEnv) day(off int) string {
	e.t.Helper()
	var s string
	if err := e.conn.QueryRow(e.ctx, `SELECT to_char(current_date + $1::int, 'YYYY-MM-DD')`, off).Scan(&s); err != nil {
		e.t.Fatal(err)
	}
	return s
}

// hotel inserts an enabled hotel with sealed credentials for password.
func (e *roEnv) hotel(ref, code string, jpHotel int, password string, rooms map[string]string) int64 {
	e.t.Helper()
	var id int64
	if err := e.conn.QueryRow(e.ctx, `INSERT INTO channel_manager.hotels
		(name, source, source_hotel_ref, target_hotel_code, source_settings, target_settings)
		VALUES ('H'||$1, 'kwentra', $1, $2, $3::jsonb, $4::jsonb) RETURNING id`, ref, code,
		fmt.Sprintf(`{"channel_id": %d, "country": "SA"}`, kwentratest.ChannelID),
		fmt.Sprintf(`{"hotel_id": %d}`, jpHotel)).Scan(&id); err != nil {
		e.t.Fatal(err)
	}
	e.seal(id, password)
	e.exec(`UPDATE channel_manager.hotels SET enabled = true WHERE id = $1`, id)
	for target, source := range rooms {
		e.exec(`INSERT INTO channel_manager.room_maps VALUES ($1, $2, $3)`, id, target, source)
	}
	e.exec(`INSERT INTO channel_manager.rate_maps VALUES ($1, 'BB', '5')`, id)
	return id
}

func (e *roEnv) seal(id int64, password string) {
	e.t.Helper()
	creds, _ := json.Marshal(map[string]string{"username": kwentratest.Username, "password": password})
	sealed, err := e.box.Seal(creds, store.CredentialsAAD(id))
	if err != nil {
		e.t.Fatal(err)
	}
	e.exec(`UPDATE channel_manager.hotels SET source_credentials_enc = $2 WHERE id = $1`, id, sealed)
}

// avail posts one availability event of tenant ref through the hub and applies it.
func (e *roEnv) avail(tenant string, at time.Time, counts ...string) {
	e.t.Helper()
	e.evSeq++
	body := `{"event_id":"ro-` + strconv.Itoa(e.evSeq) + `","tenant_id":` + tenant + `,"data_type":"availability","event_time":"` +
		at.UTC().Format(time.RFC3339Nano) + `","data":{"tenant_id":` + tenant + `,"inventory_counts":[` + strings.Join(counts, ",") + `]}}`
	r, err := http.NewRequestWithContext(e.ctx, "POST", e.web.URL+"/hub/events", strings.NewReader(body))
	if err != nil {
		e.t.Fatal(err)
	}
	r.Header.Set("Authorization", "Bearer "+hubToken)
	r.Header.Set("X-Hub-Source", "kwentra")
	r.Header.Set("X-Hub-Event-Id", "hub-ro-"+strconv.Itoa(e.evSeq))
	resp, err := e.web.Client().Do(r)
	if err != nil {
		e.t.Fatal(err)
	}
	_ = resp.Body.Close()
	if resp.StatusCode != 200 {
		e.t.Fatalf("hub POST: %d", resp.StatusCode)
	}
	if err := e.ap.RunOnce(e.ctx); err != nil {
		e.t.Fatalf("applier: %v", err)
	}
}

// dbNow is the database's clock: event times are compared with now() there.
func (e *roEnv) dbNow() time.Time {
	e.t.Helper()
	var at time.Time
	if err := e.conn.QueryRow(e.ctx, `SELECT clock_timestamp()`).Scan(&at); err != nil {
		e.t.Fatal(err)
	}
	return at
}

func cnt(room, from, to string, avail int) string {
	return `{"from_date":"` + from + `","to_date":"` + to + `","avail":` + strconv.Itoa(avail) + `,"room_type":` + room + `,"channel":7}`
}

// write runs the stop sale writer once and returns the new Juniper requests' stop sales.
func (e *roEnv) write() (calls int, sales []stopSale) {
	e.t.Helper()
	if err := e.sw.RunOnce(e.ctx); err != nil {
		e.t.Fatalf("writer: %v", err)
	}
	got := e.jp.got()
	for _, b := range got[e.seen:] {
		sales = append(sales, decodeStopSales(e.t, b)...)
	}
	calls = len(got) - e.seen
	e.seen = len(got)
	sort.Slice(sales, func(i, j int) bool { return fmt.Sprint(sales[i]) < fmt.Sprint(sales[j]) })
	return calls, sales
}

type nightState struct {
	closed  bool
	applied *bool
	reason  string
}

// state returns every stop_sale_days row of the hotel keyed "room/night".
func (e *roEnv) state(hotel int64) map[string]nightState {
	e.t.Helper()
	rows, err := e.conn.Query(e.ctx, `SELECT target_room_code, to_char(night, 'YYYY-MM-DD'), closed, applied_closed, reason
		FROM channel_manager.stop_sale_days WHERE hotel_id = $1`, hotel)
	if err != nil {
		e.t.Fatal(err)
	}
	defer rows.Close()
	out := map[string]nightState{}
	for rows.Next() {
		var room, night string
		var s nightState
		if err := rows.Scan(&room, &night, &s.closed, &s.applied, &s.reason); err != nil {
			e.t.Fatal(err)
		}
		out[room+"/"+night] = s
	}
	return out
}

func wantSales(t *testing.T, what string, got, want []stopSale) {
	t.Helper()
	sort.Slice(want, func(i, j int) bool { return fmt.Sprint(want[i]) < fmt.Sprint(want[j]) })
	if !equalSales(got, want) {
		t.Errorf("%s: Juniper stop sales =\n%v\nwant\n%v", what, got, want)
	}
}

// checkFinal asserts the exact closed and applied value of every night of
// the window for each room, and that nothing is left to write.
func checkFinal(t *testing.T, e *roEnv, hotel int64, rooms []string, closedAt map[string]bool) {
	t.Helper()
	st := e.state(hotel)
	bad := 0
	for _, room := range rooms {
		for i := 0; i < 365; i++ {
			k := room + "/" + e.day(i)
			s, ok := st[k]
			want := closedAt[k]
			if !ok || s.closed != want || s.applied == nil || *s.applied != want {
				if bad < 5 {
					t.Errorf("%s (today+%d): found %v closed %v applied %v reason %q; want closed and applied %v", k, i, ok, s.closed, s.applied, s.reason, want)
				}
				bad++
			}
		}
	}
	if bad > 5 {
		t.Errorf("... %d wrong nights", bad)
	}
}

// TestRelayOffCycleThroughAdmin: on, off with close, availability while off,
// on again, with the writer sending after every step.
func TestRelayOffCycleThroughAdmin(t *testing.T) {
	e := newRoEnv(t)
	tenant := strconv.FormatInt(kwentratest.TenantID, 10)
	h := e.hotel(tenant, "JP1", 2261, kwentratest.Password, map[string]string{"195171": "3", "195172": "3", "195180": "4"})
	other := e.hotel("2000", "JP2", 3300, kwentratest.Password, map[string]string{"300": "3"})
	rooms := []string{"195171", "195172", "195180"}
	d := e.day

	// Before: availability 0 on night 5 (room 3) and 6 (room 4), an
	// overbooking refusal on night 8 (room 3), and a past night closed.
	t0 := time.Now().Add(-2 * time.Hour)
	e.avail(tenant, t0, cnt("3", d(5), d(5), 0), cnt("4", d(6), d(6), 0), cnt("3", d(-2), d(-2), 0))
	if err := e.st.CloseNights(e.ctx, h, "3", []string{d(8)}, "source refused BK-1"); err != nil {
		t.Fatal(err)
	}
	if n := len(e.jp.got()); n != 0 {
		t.Fatalf("%d Juniper requests before the writer ran (writes off = nothing sent)", n)
	}
	calls, _ := e.write()
	if calls != 1 {
		t.Fatalf("before: %d calls; want 1", calls)
	}

	// Off with close_sale.
	if r := e.post("/api/hotels/"+strconv.FormatInt(h, 10)+"/enabled", `{"enabled":false,"close_sale":true}`); r.StatusCode != 200 {
		t.Fatalf("switch-off: %d", r.StatusCode)
	}
	calls, sales := e.write()
	if calls != 1 {
		t.Errorf("switch-off: %d Juniper calls; want 1 for the whole window", calls)
	}
	wantSales(t, "switch-off", sales, []stopSale{
		{"2261", "Close", "195171", d(0), d(4)}, {"2261", "Close", "195171", d(6), d(7)}, {"2261", "Close", "195171", d(9), d(364)},
		{"2261", "Close", "195172", d(0), d(4)}, {"2261", "Close", "195172", d(6), d(7)}, {"2261", "Close", "195172", d(9), d(364)},
		{"2261", "Close", "195180", d(0), d(5)}, {"2261", "Close", "195180", d(7), d(364)},
	})

	// While off: a waiting reservation and availability for both hotels.
	b, _ := json.Marshal(reader.Desired{RoomCode: "195171", BoardCode: "BB", CheckIn: d(40), CheckOut: d(42), LineRooms: 1,
		Holder: reader.Holder{First: "A", Last: "B", Country: "SA"}, Guests: []reader.Guest{{First: "A", Last: "B", Type: "adult"}},
		NetCost: "100", CostCurrency: "SAR"})
	e.exec(`INSERT INTO channel_manager.reservations (booking_code, seq, hotel_id, line_id, room_index, desired, desired_status)
		VALUES ('BKRO', 1, $1, 'L1', 0, $2::jsonb, 'active')`, h, string(b))
	t1 := e.dbNow().Add(time.Second)
	e.avail(tenant, t1, cnt("3", d(0), d(2), 4), cnt("3", d(5), d(5), 6), cnt("3", d(8), d(8), 3),
		cnt("4", d(1), d(1), 0), cnt("4", d(6), d(6), 2), cnt("3", d(-2), d(-2), 5))
	e.avail("2000", t1, cnt("3", d(3), d(3), 0))
	e.avail("2000", t1.Add(time.Second), cnt("3", d(3), d(3), 1), cnt("3", d(4), d(4), 0))
	if err := e.ow.RunOnce(e.ctx); err != nil {
		t.Fatal(err)
	}
	if err := e.rl.RunOnce(e.ctx); err != nil {
		t.Fatal(err)
	}
	if n := len(e.kw.Reservations()); n != 0 {
		t.Errorf("%d reservations sent while the relay is off", n)
	}
	if n := e.num(`SELECT count(*) FROM channel_manager.ari_avail WHERE hotel_id = $1`, h); n != 8 {
		t.Errorf("%d ari_avail rows; want 8 (stored while off)", n)
	}
	if n := e.num(`SELECT count(*) FROM channel_manager.incidents WHERE kind = $1 AND resolved_at IS NULL AND hotel_id = $2`, store.KindRelayOffWaiting, h); n != 1 {
		t.Errorf("%d relay_off_waiting incidents; want 1", n)
	}
	calls, sales = e.write()
	// The other hotel works as before. Night 3 was closed and reopened before
	// the writer ran: Juniper was never told it is closed, so no Open is sent
	// for it; it is settled without a call.
	wantSales(t, "while off", sales, []stopSale{
		{"3300", "Close", "300", d(4), d(4)},
	})
	if calls != 1 {
		t.Errorf("while off: %d calls; want 1 (other hotel's Close only)", calls)
	}
	if s := e.state(other)["300/"+d(3)]; s.closed || s.applied == nil || *s.applied {
		t.Errorf("other hotel night 3 not settled as open: %+v", s)
	}

	// On again.
	if r := e.post("/api/hotels/"+strconv.FormatInt(h, 10)+"/enabled", `{"enabled":true}`); r.StatusCode != 200 {
		t.Fatalf("switch-on: %d", r.StatusCode)
	}
	calls, sales = e.write()
	if calls != 1 {
		t.Errorf("switch-on: %d calls; want 1", calls)
	}
	wantSales(t, "switch-on", sales, []stopSale{
		{"2261", "Open", "195171", d(0), d(364)}, {"2261", "Open", "195172", d(0), d(364)},
		{"2261", "Open", "195180", d(0), d(0)}, {"2261", "Open", "195180", d(2), d(364)},
	})
	checkFinal(t, e, h, rooms, map[string]bool{"195180/" + d(1): true})
	if s := e.state(h)["195171/"+d(-2)]; !s.closed {
		t.Errorf("past night reopened: %+v", s)
	}
	if n := e.num(`SELECT count(*) FROM channel_manager.incidents WHERE kind = $1 AND resolved_at IS NULL`, store.KindRelayOffWaiting); n != 0 {
		t.Errorf("relay_off_waiting still open")
	}
	os := e.state(other)
	if s := os["300/"+d(3)]; s.closed {
		t.Errorf("other hotel night 3: %+v", s)
	}
	if s := os["300/"+d(4)]; !s.closed || s.applied == nil || !*s.applied {
		t.Errorf("other hotel night 4: %+v", s)
	}
	if len(os) != 2 {
		t.Errorf("other hotel: %d rows; want 2", len(os))
	}
	// Nothing left.
	if calls, _ := e.write(); calls != 0 {
		t.Errorf("%d more calls after everything was written", calls)
	}
}

// TestRelayOffCycleThroughFault: the relay's fault switches the hotel off and
// closes the sale; availability while off; fixed credentials and a switch-on
// by SQL picked up by the off watch.
func TestRelayOffCycleThroughFault(t *testing.T) {
	e := newRoEnv(t)
	tenant := strconv.FormatInt(kwentratest.TenantID, 10)
	h := e.hotel(tenant, "JP1", 2261, "wrong-password", map[string]string{"195171": "3", "195180": "4"})
	rooms := []string{"195171", "195180"}
	d := e.day
	t0 := time.Now().Add(-time.Hour)
	e.avail(tenant, t0, cnt("4", d(10), d(10), 0))
	if err := e.st.CloseNights(e.ctx, h, "3", []string{d(0)}, "source refused BK-0"); err != nil {
		t.Fatal(err)
	}
	b, _ := json.Marshal(reader.Desired{RoomCode: "195171", BoardCode: "BB", CheckIn: d(40), CheckOut: d(42), LineRooms: 1,
		Holder: reader.Holder{First: "A", Last: "B", Country: "SA"}, Guests: []reader.Guest{{First: "A", Last: "B", Type: "adult"}},
		NetCost: "100", CostCurrency: "SAR"})
	e.exec(`INSERT INTO channel_manager.reservations (booking_code, seq, hotel_id, line_id, room_index, desired, desired_status)
		VALUES ('BKF', 1, $1, 'L1', 0, $2::jsonb, 'active')`, h, string(b))
	if calls, _ := e.write(); calls != 1 {
		t.Fatalf("before: %d calls; want 1", calls)
	}
	if err := e.rl.RunOnce(e.ctx); err != nil {
		t.Fatal(err)
	}
	if e.num(`SELECT count(*) FROM channel_manager.hotels WHERE id = $1 AND enabled`, h) != 0 {
		t.Fatal("hotel not switched off by the fault")
	}
	calls, sales := e.write()
	if calls != 1 {
		t.Errorf("fault: %d calls; want 1", calls)
	}
	wantSales(t, "fault", sales, []stopSale{
		{"2261", "Close", "195171", d(1), d(364)},
		{"2261", "Close", "195180", d(0), d(9)}, {"2261", "Close", "195180", d(11), d(364)},
	})

	// While off: availability that would reopen night 0 (overbooking) and 10 (availability 0).
	e.avail(tenant, e.dbNow().Add(time.Second), cnt("3", d(0), d(0), 2), cnt("4", d(10), d(10), 5), cnt("4", d(364), d(364), 0))
	if err := e.ow.RunOnce(e.ctx); err != nil {
		t.Fatal(err)
	}
	if calls, sales := e.write(); calls != 0 {
		t.Errorf("while off: %d calls %v; want none", calls, sales)
	}

	// Fix and switch on by SQL; the off watch reopens.
	e.seal(h, kwentratest.Password)
	e.exec(`UPDATE channel_manager.hotels SET enabled = true WHERE id = $1`, h)
	if err := e.ow.RunOnce(e.ctx); err != nil {
		t.Fatal(err)
	}
	calls, sales = e.write()
	if calls != 1 {
		t.Errorf("switch-on: %d calls; want 1", calls)
	}
	wantSales(t, "switch-on", sales, []stopSale{
		{"2261", "Open", "195171", d(0), d(364)},
		{"2261", "Open", "195180", d(0), d(363)},
	})
	checkFinal(t, e, h, rooms, map[string]bool{"195180/" + d(364): true})
	e.exec(`UPDATE channel_manager.reservations SET next_attempt_at = now() WHERE booking_code = 'BKF'`) // skip the fault delay
	if err := e.rl.RunOnce(e.ctx); err != nil {
		t.Fatal(err)
	}
	if n := len(e.kw.Reservations()); n != 1 {
		t.Errorf("%d reservations after the switch-on; want 1", n)
	}
}

// spec 10: a hotel with many rooms goes out in a bounded number of calls in
// one writer run.
func TestRelayOffLargeHotelOneRun(t *testing.T) {
	e := newRoEnv(t)
	rooms := map[string]string{}
	for i := 0; i < 20; i++ {
		rooms[strconv.Itoa(500000+i)] = "3"
	}
	h := e.hotel(strconv.FormatInt(kwentratest.TenantID, 10), "JP1", 2261, kwentratest.Password, rooms)
	if r := e.post("/api/hotels/"+strconv.FormatInt(h, 10)+"/enabled", `{"enabled":false,"close_sale":true}`); r.StatusCode != 200 {
		t.Fatalf("switch-off: %d", r.StatusCode)
	}
	calls, sales := e.write()
	if calls > 4 { // 7300 rows, 2000 per batch
		t.Errorf("%d calls for 20 rooms; want at most 4", calls)
	}
	if n := e.num(`SELECT count(*) FROM channel_manager.stop_sale_days WHERE hotel_id = $1 AND applied_closed IS DISTINCT FROM closed`, h); n != 0 {
		t.Errorf("%d nights left unwritten after one run", n)
	}
	nights := 0
	for _, s := range sales {
		a, _ := time.Parse("2006-01-02", s.From)
		b, _ := time.Parse("2006-01-02", s.To)
		nights += int(b.Sub(a).Hours()/24) + 1
	}
	if nights != 20*365 {
		t.Errorf("Juniper got %d nights; want %d", nights, 20*365)
	}
}
