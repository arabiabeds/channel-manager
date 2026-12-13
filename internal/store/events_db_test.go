//go:build dbtest

package store_test

import (
	"bytes"
	"crypto/sha256"
	"fmt"
	"math/big"
	"reflect"
	"sort"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/arabiabeds/channel-manager/internal/store"
)

func evOf(id, body string, at time.Time) store.InboundEvent {
	sum := sha256.Sum256([]byte(body))
	return store.InboundEvent{
		Source: "kwentra", SourceEventID: id, BodySHA256: sum[:], HubEventID: "hub-" + id,
		SourceHotelRef: "1478", DataType: "availability", EventTime: at, Body: []byte(body),
	}
}

// saveEv stores an event with a body unique to id and returns it.
func saveEv(t *testing.T, st *store.Store, id string, at time.Time) store.InboundEvent {
	t.Helper()
	ev := evOf(id, `{"event_id":"`+id+`"}`, at)
	if err := st.SaveEvent(ctxT(t), ev); err != nil {
		t.Fatalf("SaveEvent %s: %v", id, err)
	}
	return ev
}

type evRow struct {
	HubEventID, HotelRef, DataType string
	EventTime, AppliedAt           *time.Time
	ReceivedAt                     time.Time
	Body                           []byte
}

func eventRows(t *testing.T, conn *pgx.Conn, id string) []evRow {
	t.Helper()
	rows, err := conn.Query(ctxT(t), `SELECT hub_event_id, coalesce(source_hotel_ref, ''), coalesce(data_type, ''),
		event_time, applied_at, received_at, body FROM channel_manager.inbound_events
		WHERE source_event_id = $1 ORDER BY received_at, body`, id)
	if err != nil {
		t.Fatal(err)
	}
	defer rows.Close()
	var out []evRow
	for rows.Next() {
		var r evRow
		if err := rows.Scan(&r.HubEventID, &r.HotelRef, &r.DataType, &r.EventTime, &r.AppliedAt, &r.ReceivedAt, &r.Body); err != nil {
			t.Fatal(err)
		}
		out = append(out, r)
	}
	if err := rows.Err(); err != nil {
		t.Fatal(err)
	}
	return out
}

func appliedAt(t *testing.T, conn *pgx.Conn, ev store.InboundEvent) *time.Time {
	t.Helper()
	var at *time.Time
	if err := conn.QueryRow(ctxT(t), `SELECT applied_at FROM channel_manager.inbound_events
		WHERE source = $1 AND source_event_id = $2 AND body_sha256 = $3`,
		ev.Source, ev.SourceEventID, ev.BodySHA256).Scan(&at); err != nil {
		t.Fatalf("applied_at of %s: %v", ev.SourceEventID, err)
	}
	return at
}

func countRows(t *testing.T, conn *pgx.Conn, table string) int {
	t.Helper()
	var n int
	if err := conn.QueryRow(ctxT(t), "SELECT count(*) FROM channel_manager."+table).Scan(&n); err != nil {
		t.Fatal(err)
	}
	return n
}

func TestSaveEvent(t *testing.T) {
	url, conn := migrated(t)
	st := openStore(t, url)
	ctx := ctxT(t)
	at := time.Date(2026, 11, 23, 9, 42, 15, 4211000, time.UTC)

	ev := evOf("e1", `{"a":1}`, at)
	ev.HubEventID = "hub-first"
	if err := st.SaveEvent(ctx, ev); err != nil {
		t.Fatalf("SaveEvent: %v", err)
	}
	rows := eventRows(t, conn, "e1")
	if len(rows) != 1 {
		t.Fatalf("%d rows; want 1", len(rows))
	}
	r := rows[0]
	if r.HubEventID != "hub-first" || r.HotelRef != "1478" || r.DataType != "availability" || string(r.Body) != `{"a":1}` {
		t.Errorf("row = %+v", r)
	}
	if r.EventTime == nil || !r.EventTime.Equal(at) {
		t.Errorf("event_time = %v; want %v", r.EventTime, at)
	}
	if r.AppliedAt != nil {
		t.Errorf("applied_at = %v; want NULL", r.AppliedAt)
	}
	if !near(r.ReceivedAt, time.Now()) {
		t.Errorf("received_at = %v; want about now", r.ReceivedAt)
	}

	// Same (source, id, body) again, even with another hub id: nothing new.
	again := ev
	again.HubEventID = "hub-second"
	if err := st.SaveEvent(ctx, again); err != nil {
		t.Fatalf("duplicate SaveEvent: %v; want nil", err)
	}
	rows = eventRows(t, conn, "e1")
	if len(rows) != 1 || rows[0].HubEventID != "hub-first" {
		t.Errorf("after duplicate: rows = %+v; want the first row only", rows)
	}

	// Same id, different body: a second row.
	if err := st.SaveEvent(ctx, evOf("e1", `{"a":2}`, at)); err != nil {
		t.Fatalf("SaveEvent other body: %v", err)
	}
	if n := len(eventRows(t, conn, "e1")); n != 2 {
		t.Errorf("%d rows for e1; want 2", n)
	}

	// Zero event time: NULL.
	if err := st.SaveEvent(ctx, evOf("e2", `{"b":1}`, time.Time{})); err != nil {
		t.Fatalf("SaveEvent zero time: %v", err)
	}
	if rows := eventRows(t, conn, "e2"); len(rows) != 1 || rows[0].EventTime != nil {
		t.Errorf("e2 rows = %+v; want event_time NULL", rows)
	}
}

func TestPendingEventsAndSkip(t *testing.T) {
	url, conn := migrated(t)
	st := openStore(t, url)
	ctx := ctxT(t)
	at := time.Date(2026, 11, 23, 9, 0, 0, 0, time.UTC)

	e1 := saveEv(t, st, "e1", at)
	e2 := saveEv(t, st, "e2", time.Time{})
	e3 := saveEv(t, st, "e3", at)
	e4 := saveEv(t, st, "e4", at)
	exec(t, conn, `UPDATE channel_manager.inbound_events SET received_at = now() - interval '3 min' WHERE source_event_id = 'e1'`)
	exec(t, conn, `UPDATE channel_manager.inbound_events SET received_at = now() - interval '1 min' WHERE source_event_id = 'e2'`)
	exec(t, conn, `UPDATE channel_manager.inbound_events SET received_at = now() - interval '2 min' WHERE source_event_id = 'e3'`)
	exec(t, conn, `UPDATE channel_manager.inbound_events SET received_at = now() - interval '4 min', applied_at = now() WHERE source_event_id = 'e4'`)
	_ = e4

	ids := func(evs []store.InboundEvent) []string {
		var out []string
		for _, e := range evs {
			out = append(out, e.SourceEventID)
		}
		return out
	}
	got, err := st.PendingEvents(ctx, 10)
	if err != nil {
		t.Fatalf("PendingEvents: %v", err)
	}
	if want := []string{"e1", "e3", "e2"}; !reflect.DeepEqual(ids(got), want) {
		t.Fatalf("PendingEvents = %v; want %v", ids(got), want)
	}
	var dbRecv time.Time
	if err := conn.QueryRow(ctx, `SELECT received_at FROM channel_manager.inbound_events WHERE source_event_id='e1'`).Scan(&dbRecv); err != nil {
		t.Fatal(err)
	}
	g1 := got[0]
	if g1.Source != "kwentra" || !bytes.Equal(g1.BodySHA256, e1.BodySHA256) || !bytes.Equal(g1.Body, e1.Body) ||
		g1.SourceHotelRef != "1478" || g1.DataType != "availability" || g1.HubEventID != "hub-e1" {
		t.Errorf("e1 = %+v; want the stored fields", g1)
	}
	if !g1.ReceivedAt.Equal(dbRecv) {
		t.Errorf("e1 ReceivedAt = %v; want %v", g1.ReceivedAt, dbRecv)
	}
	if !g1.EventTime.Equal(at) {
		t.Errorf("e1 EventTime = %v; want %v", g1.EventTime, at)
	}
	if !got[2].EventTime.IsZero() {
		t.Errorf("e2 EventTime = %v; want zero (NULL)", got[2].EventTime)
	}
	if !bytes.Equal(got[2].Body, e2.Body) {
		t.Errorf("e2 Body = %q; want %q", got[2].Body, e2.Body)
	}

	got, err = st.PendingEvents(ctx, 2)
	if err != nil {
		t.Fatalf("PendingEvents(2): %v", err)
	}
	if want := []string{"e1", "e3"}; !reflect.DeepEqual(ids(got), want) {
		t.Errorf("PendingEvents(2) = %v; want %v", ids(got), want)
	}

	// SkipEvent marks exactly that row, not another body of the same id.
	other := evOf("e3", `{"other":"body"}`, at)
	if err := st.SaveEvent(ctx, other); err != nil {
		t.Fatal(err)
	}
	if err := st.SkipEvent(ctx, e3); err != nil {
		t.Fatalf("SkipEvent: %v", err)
	}
	if a := appliedAt(t, conn, e3); a == nil || !near(*a, time.Now()) {
		t.Errorf("e3 applied_at = %v; want about now", a)
	}
	for _, e := range []store.InboundEvent{e1, e2, other} {
		if a := appliedAt(t, conn, e); a != nil {
			t.Errorf("%s (%s) applied_at = %v; want NULL", e.SourceEventID, e.Body, a)
		}
	}
	got, err = st.PendingEvents(ctx, 10)
	if err != nil {
		t.Fatal(err)
	}
	if want := []string{"e1", "e2", "e3"}; !reflect.DeepEqual(ids(got), want) {
		t.Errorf("after skip PendingEvents = %v; want %v (e3 being the other body)", ids(got), want)
	}
}

func TestHotelBySourceRef(t *testing.T) {
	url, conn := migrated(t)
	st := openStore(t, url)
	ctx := ctxT(t)

	enabled := relayHotel(t, conn, "1478", "JP1", `{"channel_id": 7, "country": "SA"}`, []byte{1})
	disabled := insertHotel(t, conn, "2000", "JP2")
	exec(t, conn, `UPDATE channel_manager.hotels SET source_settings = '{"channel_id": 9}' WHERE id = $1`, disabled)

	id, settings, found, err := st.HotelBySourceRef(ctx, "kwentra", "1478")
	if err != nil || !found || id != enabled {
		t.Fatalf("HotelBySourceRef(1478) = %d, %s, %v, %v; want %d found", id, settings, found, err, enabled)
	}
	if !jsonEqual(t, settings, []byte(`{"channel_id":7,"country":"SA"}`)) {
		t.Errorf("settings = %s", settings)
	}

	id, settings, found, err = st.HotelBySourceRef(ctx, "kwentra", "2000")
	if err != nil || !found || id != disabled {
		t.Fatalf("HotelBySourceRef(disabled) = %d, %s, %v, %v; want %d found", id, settings, found, err, disabled)
	}
	if !jsonEqual(t, settings, []byte(`{"channel_id":9}`)) {
		t.Errorf("disabled settings = %s", settings)
	}

	if _, _, found, err := st.HotelBySourceRef(ctx, "kwentra", "9999"); err != nil || found {
		t.Errorf("HotelBySourceRef(unknown) found=%v err=%v; want false, nil", found, err)
	}
}

type availVal struct {
	Avail int
	At    time.Time
}

// availRows returns ari_avail keyed "hotel/room/night".
func availRows(t *testing.T, conn *pgx.Conn) map[string]availVal {
	t.Helper()
	rows, err := conn.Query(ctxT(t), `SELECT hotel_id, source_room_ref, to_char(night, 'YYYY-MM-DD'), avail, event_time
		FROM channel_manager.ari_avail`)
	if err != nil {
		t.Fatal(err)
	}
	defer rows.Close()
	out := map[string]availVal{}
	for rows.Next() {
		var h int64
		var room, night string
		var v availVal
		if err := rows.Scan(&h, &room, &night, &v.Avail, &v.At); err != nil {
			t.Fatal(err)
		}
		out[fmt.Sprintf("%d/%s/%s", h, room, night)] = v
	}
	if err := rows.Err(); err != nil {
		t.Fatal(err)
	}
	return out
}

type rateVal struct {
	Currency string
	Amounts  [9]string // adults_1..6, child_1..3 as numeric text
	At       time.Time
}

// rateRows returns ari_rates keyed "hotel/rate/room/night".
func rateRows(t *testing.T, conn *pgx.Conn) map[string]rateVal {
	t.Helper()
	rows, err := conn.Query(ctxT(t), `SELECT hotel_id, source_rate_ref, source_room_ref, to_char(night, 'YYYY-MM-DD'), currency,
		adults_1::text, adults_2::text, adults_3::text, adults_4::text, adults_5::text, adults_6::text,
		child_1::text, child_2::text, child_3::text, event_time FROM channel_manager.ari_rates`)
	if err != nil {
		t.Fatal(err)
	}
	defer rows.Close()
	out := map[string]rateVal{}
	for rows.Next() {
		var h int64
		var rate, room, night string
		var v rateVal
		a := &v.Amounts
		if err := rows.Scan(&h, &rate, &room, &night, &v.Currency, &a[0], &a[1], &a[2], &a[3], &a[4], &a[5],
			&a[6], &a[7], &a[8], &v.At); err != nil {
			t.Fatal(err)
		}
		out[fmt.Sprintf("%d/%s/%s/%s", h, rate, room, night)] = v
	}
	if err := rows.Err(); err != nil {
		t.Fatal(err)
	}
	return out
}

func numEq(a, b string) bool {
	x, ok1 := new(big.Rat).SetString(a)
	y, ok2 := new(big.Rat).SetString(b)
	return ok1 && ok2 && x.Cmp(y) == 0
}

func apply(t *testing.T, st *store.Store, ev store.InboundEvent, hotel int64, ch store.EventChanges) {
	t.Helper()
	if err := st.ApplyEvent(ctxT(t), ev, hotel, ch); err != nil {
		t.Fatalf("ApplyEvent %s: %v", ev.SourceEventID, err)
	}
}

func nightsOf(from string, n int) []string {
	d, _ := time.Parse("2006-01-02", from)
	out := make([]string, n)
	for i := range out {
		out[i] = d.AddDate(0, 0, i).Format("2006-01-02")
	}
	return out
}

func TestApplyEventAvail(t *testing.T) {
	url, conn := migrated(t)
	st := openStore(t, url)
	h := insertHotel(t, conn, "1478", "JP1")
	T := time.Date(2026, 11, 23, 9, 42, 15, 4211000, time.UTC)
	k := func(room, night string) string { return fmt.Sprintf("%d/%s/%s", h, room, night) }

	ev1 := saveEv(t, st, "a1", T)
	apply(t, st, ev1, h, store.EventChanges{At: T, Avail: []store.EventAvail{
		{RoomRef: "3", From: "2026-12-01", To: "2026-12-04", Avail: 6},
		{RoomRef: "3", From: "2026-12-05", To: "2026-12-05", Avail: 0},
	}})
	want := map[string]availVal{}
	for _, n := range nightsOf("2026-12-01", 4) {
		want[k("3", n)] = availVal{6, T}
	}
	want[k("3", "2026-12-05")] = availVal{0, T}
	checkAvail := func(what string) {
		t.Helper()
		got := availRows(t, conn)
		if len(got) != len(want) {
			t.Errorf("%s: %d rows %v; want %d", what, len(got), got, len(want))
		}
		for key, w := range want {
			g, ok := got[key]
			if !ok || g.Avail != w.Avail || !g.At.Equal(w.At) {
				t.Errorf("%s: %s = %+v (present %v); want %+v", what, key, g, ok, w)
			}
		}
	}
	checkAvail("first event")
	if a := appliedAt(t, conn, ev1); a == nil {
		t.Error("applied_at NULL after ApplyEvent")
	}

	// Later event overwrites only its nights.
	ev2 := saveEv(t, st, "a2", T.Add(time.Hour))
	apply(t, st, ev2, h, store.EventChanges{At: T.Add(time.Hour), Avail: []store.EventAvail{
		{RoomRef: "3", From: "2026-12-02", To: "2026-12-03", Avail: 2},
	}})
	want[k("3", "2026-12-02")] = availVal{2, T.Add(time.Hour)}
	want[k("3", "2026-12-03")] = availVal{2, T.Add(time.Hour)}
	checkAvail("later event")

	// Equal time: nothing changes.
	ev3 := saveEv(t, st, "a3", T.Add(time.Hour))
	apply(t, st, ev3, h, store.EventChanges{At: T.Add(time.Hour), Avail: []store.EventAvail{
		{RoomRef: "3", From: "2026-12-02", To: "2026-12-03", Avail: 9},
	}})
	ev3b := saveEv(t, st, "a3b", T)
	apply(t, st, ev3b, h, store.EventChanges{At: T, Avail: []store.EventAvail{
		{RoomRef: "3", From: "2026-12-01", To: "2026-12-01", Avail: 9},
	}})
	checkAvail("equal-time events")

	// Earlier event: nothing changes, but the event is still marked applied.
	ev4 := saveEv(t, st, "a4", T.Add(-time.Hour))
	apply(t, st, ev4, h, store.EventChanges{At: T.Add(-time.Hour), Avail: []store.EventAvail{
		{RoomRef: "3", From: "2026-12-01", To: "2026-12-05", Avail: 1},
	}})
	checkAvail("earlier event")
	for _, e := range []store.InboundEvent{ev2, ev3, ev3b, ev4} {
		if a := appliedAt(t, conn, e); a == nil {
			t.Errorf("%s applied_at NULL", e.SourceEventID)
		}
	}
}

func TestApplyEventRates(t *testing.T) {
	url, conn := migrated(t)
	st := openStore(t, url)
	h := insertHotel(t, conn, "1478", "JP1")
	T := time.Date(2026, 11, 23, 9, 41, 7, 123456000, time.UTC)
	adults := [6]string{"90", "120.5", "1234567.89", "0.1", "0", "99999999999999999.99"}
	child := [3]string{"0", "15", "25.125"}
	rate := func(room, from, to, cur string, ad [6]string, ch [3]string) store.EventRate {
		return store.EventRate{RateRef: "25", RoomRef: room, From: from, To: to, Currency: cur, Adults: ad, Child: ch}
	}

	ev1 := saveEv(t, st, "r1", T)
	apply(t, st, ev1, h, store.EventChanges{At: T, Rates: []store.EventRate{
		rate("3", "2026-12-01", "2026-12-03", "USD", adults, child),
		rate("4", "2026-12-01", "2026-12-03", "USD", adults, child),
	}})
	type w struct {
		cur string
		am  [9]string
		at  time.Time
	}
	all := func(a [6]string, c [3]string) [9]string {
		return [9]string{a[0], a[1], a[2], a[3], a[4], a[5], c[0], c[1], c[2]}
	}
	want := map[string]w{}
	for _, room := range []string{"3", "4"} {
		for _, n := range nightsOf("2026-12-01", 3) {
			want[fmt.Sprintf("%d/25/%s/%s", h, room, n)] = w{"USD", all(adults, child), T}
		}
	}
	check := func(what string) {
		t.Helper()
		got := rateRows(t, conn)
		if len(got) != len(want) {
			t.Errorf("%s: %d rows; want %d", what, len(got), len(want))
		}
		for key, wv := range want {
			g, ok := got[key]
			if !ok {
				t.Errorf("%s: %s missing", what, key)
				continue
			}
			if g.Currency != wv.cur || !g.At.Equal(wv.at) {
				t.Errorf("%s: %s currency %s at %v; want %s at %v", what, key, g.Currency, g.At, wv.cur, wv.at)
			}
			for i := range wv.am {
				if !numEq(g.Amounts[i], wv.am[i]) {
					t.Errorf("%s: %s amount %d = %s; want %s", what, key, i, g.Amounts[i], wv.am[i])
				}
			}
		}
	}
	check("first event")
	if a := appliedAt(t, conn, ev1); a == nil {
		t.Error("applied_at NULL")
	}

	adults2 := [6]string{"1", "2", "3", "4", "5", "6"}
	child2 := [3]string{"7", "8", "9"}
	ev2 := saveEv(t, st, "r2", T.Add(time.Hour))
	apply(t, st, ev2, h, store.EventChanges{At: T.Add(time.Hour), Rates: []store.EventRate{
		rate("3", "2026-12-02", "2026-12-02", "SAR", adults2, child2),
	}})
	want[fmt.Sprintf("%d/25/3/2026-12-02", h)] = w{"SAR", all(adults2, child2), T.Add(time.Hour)}
	check("later event")

	ev3 := saveEv(t, st, "r3", T.Add(time.Hour))
	ev4 := saveEv(t, st, "r4", T.Add(-time.Hour))
	apply(t, st, ev3, h, store.EventChanges{At: T.Add(time.Hour), Rates: []store.EventRate{
		rate("3", "2026-12-02", "2026-12-02", "EUR", adults, child),
	}})
	apply(t, st, ev4, h, store.EventChanges{At: T.Add(-time.Hour), Rates: []store.EventRate{
		rate("3", "2026-12-01", "2026-12-03", "EUR", adults2, child2),
		rate("4", "2026-12-01", "2026-12-03", "EUR", adults2, child2),
	}})
	check("equal and earlier events")
}

func TestApplyEventAtomic(t *testing.T) {
	url, conn := migrated(t)
	st := openStore(t, url)
	h := insertHotel(t, conn, "1478", "JP1")
	mapRoom(t, conn, h, "A", "3")
	T := time.Date(2026, 11, 23, 9, 0, 0, 0, time.UTC)

	ev := saveEv(t, st, "x1", T)
	if err := st.ApplyEvent(ctxT(t), ev, 987654321, store.EventChanges{At: T, Avail: []store.EventAvail{
		{RoomRef: "3", From: "2026-12-01", To: "2026-12-02", Avail: 1},
	}}); err == nil {
		t.Error("ApplyEvent with an unknown hotel id = nil; want error")
	}
	if n := countRows(t, conn, "ari_avail"); n != 0 {
		t.Errorf("%d ari_avail rows; want 0", n)
	}
	if a := appliedAt(t, conn, ev); a != nil {
		t.Errorf("applied_at = %v; want NULL", a)
	}

	// Valid avail (incl. a stop sale) together with a rate that cannot be stored.
	ev2 := saveEv(t, st, "x2", T)
	if err := st.ApplyEvent(ctxT(t), ev2, h, store.EventChanges{At: T,
		Avail: []store.EventAvail{{RoomRef: "3", From: "2026-12-01", To: "2026-12-02", Avail: 0}},
		Rates: []store.EventRate{{RateRef: "25", RoomRef: "3", From: "2026-12-01", To: "2026-12-02", Currency: "USD",
			Adults: [6]string{"not-a-number", "0", "0", "0", "0", "0"}, Child: [3]string{"0", "0", "0"}}},
	}); err == nil {
		t.Error("ApplyEvent with an unstorable amount = nil; want error")
	}
	for _, tbl := range []string{"ari_avail", "ari_rates", "stop_sale_days"} {
		if n := countRows(t, conn, tbl); n != 0 {
			t.Errorf("%d %s rows after failed ApplyEvent; want 0", n, tbl)
		}
	}
	if a := appliedAt(t, conn, ev2); a != nil {
		t.Errorf("applied_at = %v; want NULL", a)
	}
}

// stopSaleHotel returns a store, conn and a hotel with A,B -> 3 and C -> 4.
func stopSaleHotel(t *testing.T) (*store.Store, *pgx.Conn, int64) {
	t.Helper()
	url, conn := migrated(t)
	st := openStore(t, url)
	h := insertHotel(t, conn, "1478", "JP1")
	mapRoom(t, conn, h, "A", "3")
	mapRoom(t, conn, h, "B", "3")
	mapRoom(t, conn, h, "C", "4")
	return st, conn, h
}

var evSeq int

func applyAvail(t *testing.T, st *store.Store, h int64, at time.Time, items ...store.EventAvail) {
	t.Helper()
	evSeq++
	ev := saveEv(t, st, fmt.Sprintf("ss-%d", evSeq), at)
	apply(t, st, ev, h, store.EventChanges{At: at, Avail: items})
}

// within1s reports whether a and b are less than a second apart.
func within1s(a, b time.Time) bool {
	d := a.Sub(b)
	return d > -time.Second && d < time.Second
}

// TestApplyEventStopSale runs the realistic sequence with every event time in
// the past: changed_at follows the source's event time, not the wall clock.
func TestApplyEventStopSale(t *testing.T) {
	st, conn, h := stopSaleHotel(t)
	now := time.Now().UTC().Truncate(time.Microsecond)
	tClose := now.Add(-4 * time.Hour)
	tOpen := now.Add(-3 * time.Hour)
	tOlder := now.Add(-210 * time.Minute) // between tClose and tOpen
	tReclose := now.Add(-2 * time.Hour)

	applyAvail(t, st, h, tClose,
		store.EventAvail{RoomRef: "3", From: "2026-12-01", To: "2026-12-02", Avail: 0},
		store.EventAvail{RoomRef: "3", From: "2026-12-03", To: "2026-12-03", Avail: 5},
		store.EventAvail{RoomRef: "4", From: "2026-12-01", To: "2026-12-01", Avail: 2},
	)
	rows := ssRows(t, conn)
	want := []string{
		ssKey(h, "A", "2026-12-01"), ssKey(h, "A", "2026-12-02"),
		ssKey(h, "B", "2026-12-01"), ssKey(h, "B", "2026-12-02"),
	}
	sort.Strings(want)
	if got := keysOf(rows); !reflect.DeepEqual(got, want) {
		t.Fatalf("stop_sale_days = %v; want %v", got, want)
	}
	for key, r := range rows {
		if !r.Closed || r.Reason != "availability 0" {
			t.Errorf("%s: closed=%v reason=%q; want closed, 'availability 0'", key, r.Closed, r.Reason)
		}
		if !within1s(r.ChangedAt, tClose) {
			t.Errorf("%s: changed_at = %v; want the event time %v", key, r.ChangedAt, tClose)
		}
	}

	// Pretend the closures were written and retried, then reopen 12-01 with a
	// later (still past) event.
	exec(t, conn, `UPDATE channel_manager.stop_sale_days SET applied_closed = true, attempts = 3,
		next_attempt_at = now() + interval '1 hour'`)
	applyAvail(t, st, h, tOpen,
		store.EventAvail{RoomRef: "3", From: "2026-12-01", To: "2026-12-01", Avail: 4},
		store.EventAvail{RoomRef: "3", From: "2026-12-04", To: "2026-12-04", Avail: 4}, // no stop sale row
	)
	rows = ssRows(t, conn)
	if got := keysOf(rows); !reflect.DeepEqual(got, want) {
		t.Fatalf("after reopen stop_sale_days = %v; want %v (no new rows)", got, want)
	}
	for _, room := range []string{"A", "B"} {
		r := rows[ssKey(h, room, "2026-12-01")]
		if r.Closed || r.Reason != "availability" || r.Attempts != 0 || !near(r.NextAttemptAt, time.Now()) {
			t.Errorf("%s 12-01 after reopen = %+v; want open, 'availability', attempts 0, next now", room, r)
		}
		if !within1s(r.ChangedAt, tOpen) {
			t.Errorf("%s 12-01 reopen changed_at = %v; want the event time %v", room, r.ChangedAt, tOpen)
		}
		r = rows[ssKey(h, room, "2026-12-02")]
		if !r.Closed {
			t.Errorf("%s 12-02 reopened; it was not in the event", room)
		}
	}

	// An older event with avail 0 changes nothing.
	before := ssRows(t, conn)
	applyAvail(t, st, h, tOlder,
		store.EventAvail{RoomRef: "3", From: "2026-12-01", To: "2026-12-01", Avail: 0})
	if got := ssRows(t, conn); !reflect.DeepEqual(got, before) {
		t.Errorf("older avail 0 changed stop_sale_days:\n%v\nwant\n%v", got, before)
	}
	if v := availRows(t, conn)[fmt.Sprintf("%d/3/2026-12-01", h)]; v.Avail != 4 {
		t.Errorf("older avail 0 changed ari_avail: %+v; want 4", v)
	}

	// Avail 0 on an already closed row: unchanged (changed_at stays); on a
	// reopened row: closed again with changed_at = the event time.
	before = ssRows(t, conn)
	applyAvail(t, st, h, tReclose,
		store.EventAvail{RoomRef: "3", From: "2026-12-01", To: "2026-12-02", Avail: 0})
	rows = ssRows(t, conn)
	for _, room := range []string{"A", "B"} {
		k2 := ssKey(h, room, "2026-12-02")
		if !reflect.DeepEqual(rows[k2], before[k2]) {
			t.Errorf("%s: already closed row changed: %+v; was %+v", k2, rows[k2], before[k2])
		}
		if !within1s(rows[k2].ChangedAt, tClose) {
			t.Errorf("%s: changed_at = %v; want still %v", k2, rows[k2].ChangedAt, tClose)
		}
		k1 := ssKey(h, room, "2026-12-01")
		r := rows[k1]
		if !r.Closed || r.Reason != "availability 0" {
			t.Errorf("%s: reopened row not closed again: %+v", k1, r)
		}
		if !within1s(r.ChangedAt, tReclose) {
			t.Errorf("%s: re-close changed_at = %v; want the event time %v", k1, r.ChangedAt, tReclose)
		}
	}
}

// TestApplyEventStopSaleOutOfOrder: the newer avail > 0 arrives first, the
// older avail 0 afterwards.
func TestApplyEventStopSaleOutOfOrder(t *testing.T) {
	st, conn, h := stopSaleHotel(t)
	now := time.Now().UTC().Truncate(time.Microsecond)
	tB, tA := now.Add(-time.Hour), now.Add(-2*time.Hour)
	applyAvail(t, st, h, tB, store.EventAvail{RoomRef: "3", From: "2026-12-10", To: "2026-12-10", Avail: 3})
	applyAvail(t, st, h, tA, store.EventAvail{RoomRef: "3", From: "2026-12-10", To: "2026-12-10", Avail: 0})
	if v := availRows(t, conn)[fmt.Sprintf("%d/3/2026-12-10", h)]; v.Avail != 3 || !v.At.Equal(tB) {
		t.Errorf("ari_avail = %+v; want 3 at %v", v, tB)
	}
	if rows := ssRows(t, conn); len(rows) != 0 {
		t.Errorf("stop_sale_days = %v; want none", keysOf(rows))
	}
}

// TestApplyEventStopSaleClosedElsewhere: closures made by something else at
// wall-clock now are not reopened by past events, only by later ones.
func TestApplyEventStopSaleClosedElsewhere(t *testing.T) {
	st, conn, h := stopSaleHotel(t)
	ctx := ctxT(t)
	past := time.Now().UTC().Truncate(time.Microsecond).Add(-time.Hour)

	// Direct insert, changed_at = now().
	insertSS(t, conn, h, "A", "2026-12-20", true, nil, 0, 0)
	// Overbooking refusal through CloseNights: rows for A and B.
	if err := st.CloseNights(ctx, h, "3", []string{"2026-12-21"}, "BK9-1 overbooking"); err != nil {
		t.Fatalf("CloseNights: %v", err)
	}
	keys := []string{ssKey(h, "A", "2026-12-20"), ssKey(h, "A", "2026-12-21"), ssKey(h, "B", "2026-12-21")}
	closedAt := ssRows(t, conn)

	applyAvail(t, st, h, past, store.EventAvail{RoomRef: "3", From: "2026-12-20", To: "2026-12-21", Avail: 5})
	rows := ssRows(t, conn)
	for _, k := range keys {
		if r := rows[k]; !reflect.DeepEqual(r, closedAt[k]) || !r.Closed {
			t.Errorf("%s after a past event = %+v; want unchanged closed %+v", k, r, closedAt[k])
		}
	}
	for _, n := range []string{"2026-12-20", "2026-12-21"} {
		if v, ok := availRows(t, conn)[fmt.Sprintf("%d/3/%s", h, n)]; !ok || v.Avail != 5 {
			t.Errorf("ari_avail %s = %+v (present %v); want 5", n, v, ok)
		}
	}

	// An event after the closures' changed_at reopens them.
	latest := time.Time{}
	for _, k := range keys {
		if c := closedAt[k].ChangedAt; c.After(latest) {
			latest = c
		}
	}
	later := latest.Add(time.Second).UTC().Truncate(time.Microsecond)
	applyAvail(t, st, h, later, store.EventAvail{RoomRef: "3", From: "2026-12-20", To: "2026-12-21", Avail: 6})
	rows = ssRows(t, conn)
	for _, k := range keys {
		r := rows[k]
		if r.Closed || r.Reason != "availability" {
			t.Errorf("%s after a later event = %+v; want reopened", k, r)
		}
		if !within1s(r.ChangedAt, later) {
			t.Errorf("%s reopen changed_at = %v; want the event time %v", k, r.ChangedAt, later)
		}
	}
}

func TestApplyEventStopSaleUnmappedRoom(t *testing.T) {
	st, conn, h := stopSaleHotel(t)
	applyAvail(t, st, h, time.Now().Add(-time.Hour), store.EventAvail{RoomRef: "9", From: "2026-12-01", To: "2026-12-02", Avail: 0})
	got := availRows(t, conn)
	for _, n := range []string{"2026-12-01", "2026-12-02"} {
		if v, ok := got[fmt.Sprintf("%d/9/%s", h, n)]; !ok || v.Avail != 0 {
			t.Errorf("ari_avail 9/%s = %+v (present %v); want 0", n, v, ok)
		}
	}
	if rows := ssRows(t, conn); len(rows) != 0 {
		t.Errorf("stop_sale_days = %v; want none", keysOf(rows))
	}
}
