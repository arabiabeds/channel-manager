//go:build dbtest

// Package e2e_test runs the whole service against fakes: a throwaway
// Postgres, the in-memory Kwentra, a recording Juniper stop sale endpoint and
// the real Push Hub handler. Every loop is driven with RunOnce.
package e2e_test

import (
	"bytes"
	"context"
	"crypto/rand"
	"encoding/base64"
	"encoding/json"
	"encoding/xml"
	"errors"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/arabiabeds/channel-manager/internal/events"
	"github.com/arabiabeds/channel-manager/internal/juniper"
	"github.com/arabiabeds/channel-manager/internal/kwentra"
	"github.com/arabiabeds/channel-manager/internal/kwentra/adapter"
	"github.com/arabiabeds/channel-manager/internal/kwentra/kwentratest"
	"github.com/arabiabeds/channel-manager/internal/onboard"
	"github.com/arabiabeds/channel-manager/internal/reader"
	"github.com/arabiabeds/channel-manager/internal/relay"
	"github.com/arabiabeds/channel-manager/internal/secrets"
	"github.com/arabiabeds/channel-manager/internal/stopsale"
	"github.com/arabiabeds/channel-manager/internal/store"
)

const (
	hubToken        = "hub-Token-e2e-9Qz-0123456789"
	juniperEmail    = "stopsale@example.invalid"
	juniperPassword = "Jp-Pass-e2e-4Rt-unique"
	jpOK            = `<soap:Envelope xmlns:soap="http://schemas.xmlsoap.org/soap/envelope/"><soap:Body><HotelStopSaleUpdateResponse xmlns="http://www.juniper.es/webservice/2007/"><HotelStopSaleUpdateRS IntCode="abc" TimeStamp="2026-01-01T00:00:00"/></HotelStopSaleUpdateResponse></soap:Body></soap:Envelope>`
	overbookingBody = `{"room_nights": ["The applied action is not allowed to avoid overbooking"]}`
)

// ---- database ----

func e2eDB(t *testing.T) (string, *pgx.Conn) {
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
		for _, q := range []string{
			"DROP SCHEMA IF EXISTS channel_manager CASCADE",
			"DROP SCHEMA IF EXISTS raw CASCADE",
			"DROP TABLE IF EXISTS public.goose_db_version",
		} {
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

// ---- logs ----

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

// ---- fake Juniper ----

type xel struct {
	XMLName xml.Name
	Attrs   []xml.Attr `xml:",any,attr"`
	Nodes   []xel      `xml:",any"`
	Text    string     `xml:",chardata"`
}

func (n xel) all(local string) []xel {
	var out []xel
	if n.XMLName.Local == local {
		out = append(out, n)
	}
	for _, c := range n.Nodes {
		out = append(out, c.all(local)...)
	}
	return out
}

func (n xel) val(name string) string {
	for _, a := range n.Attrs {
		if a.Name.Local == name {
			return a.Value
		}
	}
	for _, c := range n.Nodes {
		if c.XMLName.Local == name {
			return strings.TrimSpace(c.Text)
		}
	}
	return ""
}

type jpServer struct {
	*httptest.Server
	mu     sync.Mutex
	bodies [][]byte
}

func newJuniper(t *testing.T) *jpServer {
	t.Helper()
	s := &jpServer{}
	s.Server = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		b, _ := io.ReadAll(r.Body)
		s.mu.Lock()
		s.bodies = append(s.bodies, b)
		s.mu.Unlock()
		w.Header().Set("Content-Type", "text/xml; charset=utf-8")
		_, _ = io.WriteString(w, jpOK)
	}))
	t.Cleanup(s.Close)
	return s
}

func (s *jpServer) got() [][]byte {
	s.mu.Lock()
	defer s.mu.Unlock()
	return append([][]byte(nil), s.bodies...)
}

// stopSale is one StopSale element of a request, flattened.
type stopSale struct {
	Hotel, Action, Room, From, To string
}

func decodeStopSales(t *testing.T, body []byte) []stopSale {
	t.Helper()
	var root xel
	if err := xml.Unmarshal(body, &root); err != nil {
		t.Fatalf("Juniper request is not XML: %v\n%s", err, body)
	}
	var out []stopSale
	for _, rq := range root.all("HotelStopSaleUpdateRequest") {
		for _, s := range rq.all("StopSale") {
			for _, rt := range s.all("RoomType") {
				for _, d := range s.all("Date") {
					out = append(out, stopSale{Hotel: rq.val("HotelCode"), Action: s.val("Action"),
						Room: rt.val("Code"), From: d.val("From"), To: d.val("To")})
				}
			}
		}
	}
	return out
}

// ---- counting transport for the fake Kwentra ----

type countingRT struct {
	n    atomic.Int64
	next http.RoundTripper
}

func (c *countingRT) RoundTrip(r *http.Request) (*http.Response, error) {
	c.n.Add(1)
	return c.next.RoundTrip(r)
}

// ---- samples ----

func sample(t *testing.T, name string) string {
	t.Helper()
	b, err := os.ReadFile(filepath.Join("..", "juniper", "testdata", name))
	if err != nil {
		t.Fatal(err)
	}
	return string(b)
}

func mustReplace(t *testing.T, s, old, new string) string {
	t.Helper()
	if strings.Count(s, old) != 1 {
		t.Fatalf("expected exactly one %q in sample", old)
	}
	return strings.Replace(s, old, new, 1)
}

func kwentraAvail(eventID, eventTime string, counts ...string) string {
	return `{"event_id":"` + eventID + `","tenant_id":1478,"data_type":"availability","event_time":"` + eventTime + `",
 "data":{"tenant_id":1478,"inventory_counts":[` + strings.Join(counts, ",") + `]}}`
}

func count(from, to string, avail int) string {
	return `{"from_date":"` + from + `","to_date":"` + to + `","avail":` + strconv.Itoa(avail) + `,"room_type":3,"channel":7}`
}

// ---- the story ----

func TestDryRun(t *testing.T) {
	url, conn := e2eDB(t)
	ctx, cancel := context.WithTimeout(context.Background(), 120*time.Second)
	defer cancel()

	if err := store.Migrate(ctx, url); err != nil {
		t.Fatalf("Migrate: %v", err)
	}
	if _, err := conn.Exec(ctx, `CREATE SCHEMA IF NOT EXISTS raw;
		CREATE TABLE raw.jpr_bookings (booking_code text PRIMARY KEY, book_date timestamptz, payload text,
		fetched_at timestamptz NOT NULL DEFAULT now())`); err != nil {
		t.Fatalf("create archive: %v", err)
	}
	st, err := store.Open(ctx, url)
	if err != nil {
		t.Fatalf("Open: %v", err)
	}
	defer st.Close()

	key := make([]byte, 32)
	if _, err := rand.Read(key); err != nil {
		t.Fatal(err)
	}
	secretsKey := base64.StdEncoding.EncodeToString(key)
	box, err := secrets.New(secretsKey)
	if err != nil {
		t.Fatal(err)
	}

	logs := &syncBuffer{}
	lg := slog.New(slog.NewJSONHandler(logs, &slog.HandlerOptions{Level: slog.LevelDebug}))

	kw := kwentratest.New()
	defer kw.Close()
	kwClient := kw.Client()
	kwCount := &countingRT{next: kwClient.Transport}
	kwClient = &http.Client{Transport: kwCount, Timeout: 20 * time.Second}

	jp := newJuniper(t)

	rd := reader.New(st, lg)
	rl := relay.New(st, box, map[string]relay.Source{"kwentra": adapter.New(kw.URL, st, box, kwClient)}, lg)
	sw := stopsale.New(st, juniper.NewStopSale(jp.URL, juniperEmail, juniperPassword, jp.Client()), lg)
	evSources := map[string]events.Source{"kwentra": adapter.Events{}}
	hub := events.Handler(st, evSources, hubToken, lg)
	ap := events.NewApplier(st, evSources, lg)

	exec := func(q string, args ...any) {
		t.Helper()
		if _, err := conn.Exec(ctx, q, args...); err != nil {
			t.Fatalf("%s: %v", q, err)
		}
	}
	num := func(q string, args ...any) int {
		t.Helper()
		var n int
		if err := conn.QueryRow(ctx, q, args...).Scan(&n); err != nil {
			t.Fatalf("%s: %v", q, err)
		}
		return n
	}
	runOnce := func(name string, f func(context.Context) error) {
		t.Helper()
		if err := f(ctx); err != nil {
			t.Fatalf("%s.RunOnce: %v", name, err)
		}
	}

	// ---------------------------------------------------------------
	// 1. Onboard through the CSV path.
	csv := "kind,source,source_hotel_ref,name,target_hotel_code,source.channel_id,source.country,target.hotel_id,target_code,source_ref\n" +
		"hotel,kwentra," + strconv.FormatInt(kwentratest.TenantID, 10) + ",Seaside Test Hotel,JP03334W," +
		strconv.FormatInt(kwentratest.ChannelID, 10) + ",SA,2261,,\n" +
		"room,kwentra,1478,,,,,,195171,3\n" +
		"board,kwentra,1478,,,,,,AD,5\n"
	hotels, maps, err := onboard.Parse(strings.NewReader(csv))
	if err != nil {
		t.Fatalf("step 1: Parse: %v", err)
	}
	res, err := st.ImportHotels(ctx, hotels, maps)
	if err != nil {
		t.Fatalf("step 1: ImportHotels: %v", err)
	}
	if want := (store.ImportResult{HotelsCreated: 1, Rooms: 1, Boards: 1}); res != want {
		t.Errorf("step 1: import result = %+v; want %+v", res, want)
	}
	var hotelID int64
	var srcSettings, tgtSettings string
	if err := conn.QueryRow(ctx, `SELECT id, source_settings::text, target_settings::text FROM channel_manager.hotels
		WHERE source = 'kwentra' AND source_hotel_ref = '1478'`).Scan(&hotelID, &srcSettings, &tgtSettings); err != nil {
		t.Fatalf("step 1: hotel not stored: %v", err)
	}
	if srcSettings != `{"country": "SA", "channel_id": 7}` || tgtSettings != `{"hotel_id": 2261}` {
		t.Errorf("step 1: settings = %s / %s", srcSettings, tgtSettings)
	}
	creds, _ := json.Marshal(map[string]string{"username": kwentratest.Username, "password": kwentratest.Password})
	sealed, err := box.Seal(creds, store.CredentialsAAD(hotelID))
	if err != nil {
		t.Fatal(err)
	}
	if err := st.SetHotelCredentials(ctx, hotelID, sealed); err != nil {
		t.Fatalf("step 1: SetHotelCredentials: %v", err)
	}
	enabled := func() bool {
		t.Helper()
		var e bool
		if err := conn.QueryRow(ctx, `SELECT enabled FROM channel_manager.hotels WHERE id = $1`, hotelID).Scan(&e); err != nil {
			t.Fatal(err)
		}
		return e
	}
	if enabled() {
		t.Fatal("step 1: hotel enabled after import; want disabled")
	}

	// ---------------------------------------------------------------
	// 2. A Juniper booking arrives; the hotel is disabled.
	if err := st.InitBookingCursor(ctx); err != nil {
		t.Fatal(err)
	}
	var start time.Time
	if err := conn.QueryRow(ctx, `SELECT now() - interval '1 hour'`).Scan(&start); err != nil {
		t.Fatal(err)
	}
	if err := st.SetBookingCursor(ctx, start, ""); err != nil {
		t.Fatal(err)
	}
	// Each version is older than the reader's 10 s margin and newer than
	// the previous one.
	archive := func(code, payload, age string) {
		t.Helper()
		exec(`INSERT INTO raw.jpr_bookings (booking_code, payload, fetched_at) VALUES ($1, $2, now() - $3::interval)
			ON CONFLICT (booking_code) DO UPDATE SET payload = EXCLUDED.payload, fetched_at = EXCLUDED.fetched_at`,
			code, payload, age)
	}
	cancelled := sample(t, "booking_own_contract_cancelled.xml")
	ok := mustReplace(t, cancelled, `Status="CA" LineDate`, `Status="OK" LineDate`)
	ok = mustReplace(t, ok, `LineCancelled="True"`, `LineCancelled="False"`)
	archive("63V3F5", ok, "5 minutes")
	runOnce("reader", rd.RunOnce)

	type resRow struct {
		status               string
		appliedStatus        *string
		appliedEqDesired     *bool
		sourceRef            *string
		blockedReason        *string
		checkIn, room, board string
	}
	row := func(code string) resRow {
		t.Helper()
		var r resRow
		if err := conn.QueryRow(ctx, `SELECT desired_status, applied_status, applied = desired, source_ref, blocked_reason,
			desired->>'check_in', desired->>'room_code', desired->>'board_code'
			FROM channel_manager.reservations WHERE booking_code = $1 AND seq = 1`, code).
			Scan(&r.status, &r.appliedStatus, &r.appliedEqDesired, &r.sourceRef, &r.blockedReason, &r.checkIn, &r.room, &r.board); err != nil {
			t.Fatalf("reservation %s-1: %v", code, err)
		}
		return r
	}
	if n := num(`SELECT count(*) FROM channel_manager.reservations`); n != 1 {
		t.Fatalf("step 2: %d reservations rows; want 1", n)
	}
	if r := row("63V3F5"); r.status != "active" || r.appliedStatus != nil || r.room != "195171" || r.board != "AD" || r.checkIn != "2026-09-24" {
		t.Errorf("step 2: row = %+v; want desired active, nothing applied, room 195171, AD, check-in 2026-09-24", r)
	}
	runOnce("relay", rl.RunOnce)
	if n := kwCount.n.Load(); n != 0 || len(kw.Reservations()) != 0 {
		t.Errorf("step 2: the fake Kwentra got %d requests and holds %d reservations while the hotel is disabled; want 0/0",
			n, len(kw.Reservations()))
	}
	if r := row("63V3F5"); r.appliedStatus != nil {
		t.Errorf("step 2: applied_status = %v while disabled", *r.appliedStatus)
	}

	// ---------------------------------------------------------------
	// 3. Enable the hotel.
	exec(`UPDATE channel_manager.hotels SET enabled = true WHERE id = $1`, hotelID)
	runOnce("relay", rl.RunOnce)
	reqField := func(rv kwentratest.Reservation, k string) string {
		var m map[string]any
		_ = json.Unmarshal(rv.Request, &m)
		s, _ := m[k].(string)
		return s
	}
	kres := kw.Reservations()
	if len(kres) != 1 {
		t.Fatalf("step 3: fake Kwentra holds %d reservations; want 1: %+v", len(kres), kres)
	}
	first := kres[0]
	if first.VoucherNo != "63V3F5-1" || reqField(first, "arrival_date") != "2026-09-24" || reqField(first, "departure_date") != "2026-09-27" {
		t.Errorf("step 3: reservation voucher %q arrival %q departure %q; want 63V3F5-1 2026-09-24 2026-09-27",
			first.VoucherNo, reqField(first, "arrival_date"), reqField(first, "departure_date"))
	}
	if first.Channel != kwentratest.ChannelID {
		t.Errorf("step 3: channel = %d; want %d", first.Channel, kwentratest.ChannelID)
	}
	r := row("63V3F5")
	if r.appliedStatus == nil || *r.appliedStatus != "active" || r.appliedEqDesired == nil || !*r.appliedEqDesired ||
		r.sourceRef == nil || *r.sourceRef != strconv.FormatInt(first.ID, 10) {
		t.Errorf("step 3: row = %+v; want applied active = desired, source_ref %d", r, first.ID)
	}

	// ---------------------------------------------------------------
	// 4. Date change in Juniper.
	moved := mustReplace(t, ok, `<BeginTravelDate>2026-09-24T00:00:00</BeginTravelDate>`, `<BeginTravelDate>2026-09-25T00:00:00</BeginTravelDate>`)
	moved = mustReplace(t, moved, `<EndTravelDate>2026-09-27T00:00:00</EndTravelDate>`, `<EndTravelDate>2026-09-28T00:00:00</EndTravelDate>`)
	archive("63V3F5", moved, "4 minutes")
	runOnce("reader", rd.RunOnce)
	if r := row("63V3F5"); r.checkIn != "2026-09-25" {
		t.Errorf("step 4: desired check_in = %q after the date change; want 2026-09-25", r.checkIn)
	}
	runOnce("relay", rl.RunOnce)
	kres = kw.Reservations()
	if len(kres) != 1 {
		t.Fatalf("step 4: fake Kwentra holds %d reservations after a date change; want still 1: %+v", len(kres), kres)
	}
	if kres[0].ID != first.ID || reqField(kres[0], "arrival_date") != "2026-09-25" || reqField(kres[0], "departure_date") != "2026-09-28" ||
		kres[0].State != kwentra.StateExpected {
		t.Errorf("step 4: reservation id %d arrival %q departure %q state %q; want id %d 2026-09-25 2026-09-28 %q",
			kres[0].ID, reqField(kres[0], "arrival_date"), reqField(kres[0], "departure_date"), kres[0].State, first.ID, kwentra.StateExpected)
	}
	if r := row("63V3F5"); r.appliedEqDesired == nil || !*r.appliedEqDesired || r.blockedReason != nil {
		t.Errorf("step 4: row = %+v; want the change applied", r)
	}

	// ---------------------------------------------------------------
	// 5. Cancellation in Juniper.
	archive("63V3F5", cancelled, "3 minutes")
	runOnce("reader", rd.RunOnce)
	if r := row("63V3F5"); r.status != "cancelled" {
		t.Errorf("step 5: desired_status = %q; want cancelled", r.status)
	}
	runOnce("relay", rl.RunOnce)
	kres = kw.Reservations()
	if len(kres) != 1 || kres[0].State != kwentra.StateCanceled {
		t.Errorf("step 5: fake Kwentra reservations = %+v; want one %q", kres, kwentra.StateCanceled)
	}
	if r := row("63V3F5"); r.appliedStatus == nil || *r.appliedStatus != "cancelled" {
		t.Errorf("step 5: row = %+v; want applied_status cancelled", r)
	}

	// ---------------------------------------------------------------
	// 6. Availability through the hub endpoint closes a night.
	post := func(body, hubID string) {
		t.Helper()
		req := httptest.NewRequest(http.MethodPost, "/hub/events", strings.NewReader(body))
		req.Header.Set("Authorization", "Bearer "+hubToken)
		req.Header.Set("X-Hub-Source", "kwentra")
		req.Header.Set("X-Hub-Event-Id", hubID)
		rec := httptest.NewRecorder()
		hub.ServeHTTP(rec, req)
		if rec.Code != http.StatusOK {
			t.Fatalf("POST /hub/events %s = %d %s; want 200", hubID, rec.Code, rec.Body)
		}
	}
	type ssRow struct {
		closed  bool
		applied *bool
	}
	ssDay := func(night string) (ssRow, bool) {
		t.Helper()
		var s ssRow
		err := conn.QueryRow(ctx, `SELECT closed, applied_closed FROM channel_manager.stop_sale_days
			WHERE hotel_id = $1 AND target_room_code = '195171' AND night = $2::date`, hotelID, night).Scan(&s.closed, &s.applied)
		if errors.Is(err, pgx.ErrNoRows) {
			return s, false
		}
		if err != nil {
			t.Fatal(err)
		}
		return s, true
	}
	post(kwentraAvail("13702195382051877", "2026-11-23T09:42:15.004211Z",
		count("2026-12-01", "2026-12-04", 4), count("2026-12-05", "2026-12-05", 0)), "hub-e2e-1")
	runOnce("applier", ap.RunOnce)
	if n := num(`SELECT count(*) FROM channel_manager.ari_avail WHERE hotel_id = $1`, hotelID); n != 5 {
		t.Errorf("step 6: %d ari_avail rows; want 5", n)
	}
	if s, found := ssDay("2026-12-05"); !found || !s.closed || s.applied != nil {
		t.Errorf("step 6: stop_sale_days 195171/2026-12-05 = %+v found=%v; want closed, not yet applied", s, found)
	}
	if n := num(`SELECT count(*) FROM channel_manager.stop_sale_days`); n != 1 {
		t.Errorf("step 6: %d stop_sale_days rows; want 1", n)
	}
	runOnce("stopsale", sw.RunOnce)
	bodies := jp.got()
	if len(bodies) != 1 {
		t.Fatalf("step 6: fake Juniper got %d requests; want 1", len(bodies))
	}
	want6 := []stopSale{{Hotel: "2261", Action: "Close", Room: "195171", From: "2026-12-05", To: "2026-12-05"}}
	if got := decodeStopSales(t, bodies[0]); !equalSales(got, want6) {
		t.Errorf("step 6: Juniper request = %+v; want %+v", got, want6)
	}
	if s, _ := ssDay("2026-12-05"); s.applied == nil || !*s.applied {
		t.Errorf("step 6: applied_closed = %v; want true", s.applied)
	}

	// ---------------------------------------------------------------
	// 7. Availability comes back.
	post(kwentraAvail("13702195382051999", "2026-11-23T10:05:00.000001Z",
		count("2026-12-05", "2026-12-05", 2)), "hub-e2e-2")
	runOnce("applier", ap.RunOnce)
	if s, _ := ssDay("2026-12-05"); s.closed {
		t.Errorf("step 7: stop_sale_days 2026-12-05 still closed after avail 2")
	}
	runOnce("stopsale", sw.RunOnce)
	bodies = jp.got()
	if len(bodies) != 2 {
		t.Fatalf("step 7: fake Juniper got %d requests in total; want 2", len(bodies))
	}
	want7 := []stopSale{{Hotel: "2261", Action: "Open", Room: "195171", From: "2026-12-05", To: "2026-12-05"}}
	if got := decodeStopSales(t, bodies[1]); !equalSales(got, want7) {
		t.Errorf("step 7: Juniper request = %+v; want %+v", got, want7)
	}
	if s, _ := ssDay("2026-12-05"); s.closed || s.applied == nil || *s.applied {
		t.Errorf("step 7: row = closed %v applied %v; want false/false", s.closed, s.applied)
	}

	// ---------------------------------------------------------------
	// 8. A second booking that Kwentra refuses for overbooking.
	second := mustReplace(t, ok, `BookingCode="63V3F5"`, `BookingCode="9TQ4XW"`)
	second = mustReplace(t, second, `IdBookLine="176076"`, `IdBookLine="181234"`)
	second = mustReplace(t, second, `<BeginTravelDate>2026-09-24T00:00:00</BeginTravelDate>`, `<BeginTravelDate>2026-12-10T00:00:00</BeginTravelDate>`)
	second = mustReplace(t, second, `<EndTravelDate>2026-09-27T00:00:00</EndTravelDate>`, `<EndTravelDate>2026-12-13T00:00:00</EndTravelDate>`)
	second = mustReplace(t, second, `<name><![CDATA[Fred]]></name>`, `<name><![CDATA[Omar]]></name>`)
	archive("9TQ4XW", second, "2 minutes")
	runOnce("reader", rd.RunOnce)
	if r := row("9TQ4XW"); r.status != "active" || r.checkIn != "2026-12-10" {
		t.Errorf("step 8: row = %+v; want active, check-in 2026-12-10", r)
	}
	kw.FailNext("POST", "/api/reservation/individualreservation/v2/", 400, overbookingBody)
	runOnce("relay", rl.RunOnce)
	if n := len(kw.Reservations()); n != 1 {
		t.Errorf("step 8: fake Kwentra holds %d reservations; want still 1", n)
	}
	if r := row("9TQ4XW"); r.blockedReason == nil || r.appliedStatus != nil {
		t.Errorf("step 8: row = %+v; want blocked, nothing applied", r)
	}
	if n := num(`SELECT count(*) FROM channel_manager.incidents WHERE kind = 'relay_blocked' AND priority = 'high'
		AND hotel_id = $1 AND booking_code = '9TQ4XW' AND seq = 1 AND resolved_at IS NULL`, hotelID); n != 1 {
		t.Errorf("step 8: %d open high relay_blocked incidents for 9TQ4XW-1; want 1", n)
	}
	for _, night := range []string{"2026-12-10", "2026-12-11", "2026-12-12"} {
		if s, found := ssDay(night); !found || !s.closed {
			t.Errorf("step 8: stop_sale_days 195171/%s = %+v found=%v; want closed", night, s, found)
		}
	}
	if s, found := ssDay("2026-12-13"); found {
		t.Errorf("step 8: departure night 2026-12-13 has a stop_sale_days row: %+v", s)
	}
	runOnce("stopsale", sw.RunOnce)
	bodies = jp.got()
	if len(bodies) != 3 {
		t.Fatalf("step 8: fake Juniper got %d requests in total; want 3", len(bodies))
	}
	want8 := []stopSale{{Hotel: "2261", Action: "Close", Room: "195171", From: "2026-12-10", To: "2026-12-12"}}
	if got := decodeStopSales(t, bodies[2]); !equalSales(got, want8) {
		t.Errorf("step 8: Juniper request = %+v; want %+v", got, want8)
	}
	if n := num(`SELECT count(*) FROM channel_manager.stop_sale_days WHERE closed IS DISTINCT FROM applied_closed`); n != 0 {
		t.Errorf("step 8: %d stop_sale_days rows not applied; want 0", n)
	}

	// ---------------------------------------------------------------
	// 9. The end state.
	rows, err := conn.Query(ctx, `SELECT kind || '/' || priority || '/' || coalesce(booking_code, '') || '/' || coalesce(seq::text, '') || ': ' || detail
		FROM channel_manager.incidents WHERE resolved_at IS NULL ORDER BY id`)
	if err != nil {
		t.Fatal(err)
	}
	open, err := pgx.CollectRows(rows, pgx.RowTo[string])
	if err != nil {
		t.Fatal(err)
	}
	if len(open) != 1 || !strings.HasPrefix(open[0], "relay_blocked/high/9TQ4XW/1:") {
		t.Errorf("step 9: open incidents = %q; want only the relay_blocked one of 9TQ4XW-1", open)
	}
	if !enabled() {
		t.Error("step 9: hotel disabled at the end")
	}
	if n := num(`SELECT count(*) FROM channel_manager.inbound_events WHERE applied_at IS NULL`); n != 0 {
		t.Errorf("step 9: %d inbound events not applied", n)
	}
	// A delivery with a token that only extends the real one must be refused
	// and must not echo it into the logs either.
	badReq := httptest.NewRequest(http.MethodPost, "/hub/events", strings.NewReader(`{}`))
	badReq.Header.Set("Authorization", "Bearer "+hubToken+"-wrong")
	badReq.Header.Set("X-Hub-Source", "kwentra")
	badReq.Header.Set("X-Hub-Event-Id", "hub-e2e-bad")
	badRec := httptest.NewRecorder()
	hub.ServeHTTP(badRec, badReq)
	if badRec.Code != http.StatusUnauthorized {
		t.Errorf("step 9: POST with a wrong token = %d; want 401", badRec.Code)
	}

	out := logs.String()
	for name, secret := range map[string]string{
		"Kwentra password": kwentratest.Password,
		"SECRETS_KEY":      secretsKey,
		"hub token":        hubToken,
		"Juniper password": juniperPassword,
	} {
		if strings.Contains(out, secret) {
			t.Errorf("step 9: the %s appears in the logs", name)
		}
	}
	t.Logf("captured %d log lines", strings.Count(out, "\n"))
}

func equalSales(got, want []stopSale) bool {
	if len(got) != len(want) {
		return false
	}
	for i := range got {
		if got[i] != want[i] {
			return false
		}
	}
	return true
}
