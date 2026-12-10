//go:build dbtest

package store_test

import (
	"context"
	"encoding/json"
	"fmt"
	"reflect"
	"sync"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/arabiabeds/channel-manager/internal/store"
)

// withArchive creates raw.jpr_bookings (normally owned by data-sync) and
// drops schema raw when the test ends.
func withArchive(t *testing.T, conn *pgx.Conn) {
	t.Helper()
	drop := func() {
		c, cancel := context.WithTimeout(context.Background(), 10*time.Second)
		defer cancel()
		if _, err := conn.Exec(c, "DROP SCHEMA IF EXISTS raw CASCADE"); err != nil {
			t.Errorf("drop schema raw: %v", err)
		}
	}
	drop()
	if _, err := conn.Exec(ctxT(t), `CREATE SCHEMA IF NOT EXISTS raw;
		CREATE TABLE raw.jpr_bookings (booking_code text PRIMARY KEY, book_date timestamptz, payload text,
		fetched_at timestamptz NOT NULL DEFAULT now())`); err != nil {
		t.Fatalf("create raw.jpr_bookings: %v", err)
	}
	// Registered after dbURL's cleanup, so it runs before the connection closes.
	t.Cleanup(drop)
}

func openStore(t *testing.T, url string) *store.Store {
	t.Helper()
	st, err := store.Open(ctxT(t), url)
	if err != nil {
		t.Fatalf("Open: %v", err)
	}
	t.Cleanup(st.Close)
	return st
}

func TestReservationsSchema(t *testing.T) {
	_, conn := migrated(t)
	ctx := ctxT(t)
	h := insertHotel(t, conn, "t-1", "JP1")

	// booking_cursor: at most one row.
	_, err := conn.Exec(ctx, `INSERT INTO channel_manager.booking_cursor (fetched_at, booking_code) VALUES (now(), '')`)
	if err != nil {
		t.Fatalf("first cursor row: %v", err)
	}
	_, err = conn.Exec(ctx, `INSERT INTO channel_manager.booking_cursor (fetched_at, booking_code) VALUES (now(), 'X')`)
	if err == nil {
		t.Error("second booking_cursor row accepted")
	}
	_, err = conn.Exec(ctx, `INSERT INTO channel_manager.booking_cursor (id, fetched_at, booking_code) VALUES (false, now(), 'X')`)
	if err == nil {
		t.Error("second booking_cursor row (id=false) accepted")
	}

	if pk := primaryKey(t, conn, "channel_manager.reservations"); pk != "booking_code,seq" {
		t.Errorf("reservations primary key = (%s); want (booking_code,seq)", pk)
	}

	ins := func(code string, seq int, hotel int64, line string, idx int, status string) error {
		_, err := conn.Exec(ctx, `INSERT INTO channel_manager.reservations
			(booking_code, seq, hotel_id, line_id, room_index, desired, desired_status)
			VALUES ($1, $2, $3, $4, $5, '{}', $6)`, code, seq, hotel, line, idx, status)
		return err
	}
	if err := ins("B1", 1, h, "L1", 0, "active"); err != nil {
		t.Fatalf("valid row: %v", err)
	}
	if err := ins("B1", 2, h, "L1", 1, "cancelled"); err != nil {
		t.Fatalf("valid cancelled row: %v", err)
	}
	wantCode(t, "duplicate (booking_code, seq)", ins("B1", 1, h, "L2", 0, "active"), "23505")
	wantCode(t, "duplicate (booking_code, line_id, room_index)", ins("B1", 3, h, "L1", 0, "active"), "23505")
	wantCode(t, "seq 0", ins("B2", 0, h, "L1", 0, "active"), "23514")
	wantCode(t, "seq -1", ins("B2", -1, h, "L1", 0, "active"), "23514")
	wantCode(t, "room_index -1", ins("B2", 1, h, "L1", -1, "active"), "23514")
	wantCode(t, "desired_status pending", ins("B2", 1, h, "L1", 0, "pending"), "23514")
	wantCode(t, "desired_status empty", ins("B2", 1, h, "L1", 0, ""), "23514")
	wantCode(t, "unknown hotel", ins("B2", 1, h+1000, "L1", 0, "active"), "23503")
	if err := ins("B2", 1, h, "L1", 0, "active"); err != nil {
		t.Errorf("same line/room in another booking rejected: %v", err)
	}

	_, err = conn.Exec(ctx, `DELETE FROM channel_manager.hotels WHERE id = $1`, h)
	wantCode(t, "delete hotel with reservations", err, "23503")

	h2 := insertHotel(t, conn, "t-2", "JP2")
	if _, err := conn.Exec(ctx, `DELETE FROM channel_manager.hotels WHERE id = $1`, h2); err != nil {
		t.Errorf("delete hotel without reservations: %v", err)
	}
}

func TestBookingCursor(t *testing.T) {
	url, _ := migrated(t)
	st := openStore(t, url)
	ctx := ctxT(t)

	if err := st.InitBookingCursor(ctx); err != nil {
		t.Fatalf("InitBookingCursor: %v", err)
	}
	at, code, err := st.BookingCursor(ctx)
	if err != nil {
		t.Fatalf("BookingCursor: %v", err)
	}
	if d := time.Since(at); d < -time.Minute || d > time.Minute {
		t.Errorf("initial cursor at %v; want about now", at)
	}
	if code != "" {
		t.Errorf("initial cursor code = %q; want empty", code)
	}

	time.Sleep(20 * time.Millisecond)
	if err := st.InitBookingCursor(ctx); err != nil {
		t.Fatalf("second InitBookingCursor: %v", err)
	}
	at2, code2, err := st.BookingCursor(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if !at2.Equal(at) || code2 != code {
		t.Errorf("second Init changed cursor: (%v, %q) -> (%v, %q)", at, code, at2, code2)
	}

	want := time.Date(2025, 7, 8, 9, 10, 11, 123456000, time.UTC)
	if err := st.SetBookingCursor(ctx, want, "ABC123"); err != nil {
		t.Fatalf("SetBookingCursor: %v", err)
	}
	got, gotCode, err := st.BookingCursor(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if !got.Equal(want) || gotCode != "ABC123" {
		t.Errorf("BookingCursor = (%v, %q); want (%v, ABC123)", got, gotCode, want)
	}

	if err := st.InitBookingCursor(ctx); err != nil {
		t.Fatalf("Init after Set: %v", err)
	}
	got, gotCode, err = st.BookingCursor(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if !got.Equal(want) || gotCode != "ABC123" {
		t.Errorf("Init after Set changed cursor to (%v, %q)", got, gotCode)
	}

	// A non-UTC zone and another microsecond value.
	loc := time.FixedZone("X", 3*3600)
	want = time.Date(2026, 12, 31, 23, 59, 59, 999999000, loc)
	if err := st.SetBookingCursor(ctx, want, "ZZZ"); err != nil {
		t.Fatal(err)
	}
	if got, gotCode, err = st.BookingCursor(ctx); err != nil || !got.Equal(want) || gotCode != "ZZZ" {
		t.Errorf("BookingCursor = (%v, %q, %v); want (%v, ZZZ)", got, gotCode, err, want)
	}
}

func TestHotelIDsByTargetCode(t *testing.T) {
	url, conn := migrated(t)
	st := openStore(t, url)
	ctx := ctxT(t)

	got, err := st.HotelIDsByTargetCode(ctx)
	if err != nil {
		t.Fatalf("HotelIDsByTargetCode (empty): %v", err)
	}
	if len(got) != 0 {
		t.Errorf("empty table -> %v; want empty", got)
	}

	a := insertHotel(t, conn, "t-1", "JPA0001")
	b := insertHotel(t, conn, "t-2", "JPB0002")
	if _, err := conn.Exec(ctx, `UPDATE channel_manager.hotels SET source_credentials_enc = '\x01', enabled = true WHERE id = $1`, b); err != nil {
		t.Fatal(err)
	}
	got, err = st.HotelIDsByTargetCode(ctx)
	if err != nil {
		t.Fatal(err)
	}
	want := map[string]int64{"JPA0001": a, "JPB0002": b}
	if !reflect.DeepEqual(got, want) {
		t.Errorf("HotelIDsByTargetCode = %v; want %v", got, want)
	}
}

func TestReadArchive(t *testing.T) {
	url, conn := dbURL(t)
	ctx := ctxT(t)
	if err := store.Migrate(ctx, url); err != nil {
		t.Fatal(err)
	}
	withArchive(t, conn)
	st := openStore(t, url)

	var base time.Time
	if err := conn.QueryRow(ctx, `SELECT date_trunc('second', now()) - interval '1 hour'`).Scan(&base); err != nil {
		t.Fatal(err)
	}
	insert := func(code string, at time.Time, payload string) {
		t.Helper()
		if _, err := conn.Exec(ctx, `INSERT INTO raw.jpr_bookings (booking_code, payload, fetched_at) VALUES ($1, $2, $3)`, code, payload, at); err != nil {
			t.Fatal(err)
		}
	}
	insertSQL := func(code, expr string) {
		t.Helper()
		if _, err := conn.Exec(ctx, `INSERT INTO raw.jpr_bookings (booking_code, payload, fetched_at) VALUES ($1, 'p', `+expr+`)`, code); err != nil {
			t.Fatal(err)
		}
	}
	insert("B2", base, "payload-b2")
	insert("B1", base, "payload-b1")
	insert("A0", base.Add(time.Second+123456*time.Microsecond), "payload-a0")
	insert("C9", base.Add(-time.Hour), "payload-old")
	insertSQL("OLD20S", "now() - interval '20 seconds'")
	insertSQL("RECENT5", "now() - interval '5 seconds'")
	insertSQL("NOW", "now()")
	insertSQL("FUTURE", "now() + interval '1 minute'")

	codes := func(rows []store.ArchiveRow) []string {
		var out []string
		for _, r := range rows {
			out = append(out, r.BookingCode)
		}
		return out
	}

	rows, err := st.ReadArchive(ctx, base.Add(-time.Second), "", 100)
	if err != nil {
		t.Fatalf("ReadArchive: %v", err)
	}
	if got := codes(rows); !reflect.DeepEqual(got, []string{"B1", "B2", "A0", "OLD20S"}) {
		t.Errorf("rows = %v; want [B1 B2 A0 OLD20S]", got)
	}
	if len(rows) >= 3 {
		if rows[0].Payload != "payload-b1" || !rows[0].FetchedAt.Equal(base) {
			t.Errorf("row 0 = %+v; want payload-b1 at %v", rows[0], base)
		}
		if !rows[2].FetchedAt.Equal(base.Add(time.Second + 123456*time.Microsecond)) {
			t.Errorf("row 2 fetched_at = %v; want microsecond precision", rows[2].FetchedAt)
		}
	}

	// Strictly after the pair.
	rows, err = st.ReadArchive(ctx, base, "B1", 100)
	if err != nil {
		t.Fatal(err)
	}
	if got := codes(rows); !reflect.DeepEqual(got, []string{"B2", "A0", "OLD20S"}) {
		t.Errorf("after (base, B1) = %v; want [B2 A0 OLD20S]", got)
	}
	rows, err = st.ReadArchive(ctx, base, "B2", 100)
	if err != nil {
		t.Fatal(err)
	}
	if got := codes(rows); !reflect.DeepEqual(got, []string{"A0", "OLD20S"}) {
		t.Errorf("after (base, B2) = %v; want [A0 OLD20S]", got)
	}
	// A code that sorts before both at the same time keeps both.
	rows, err = st.ReadArchive(ctx, base, "A", 2)
	if err != nil {
		t.Fatal(err)
	}
	if got := codes(rows); !reflect.DeepEqual(got, []string{"B1", "B2"}) {
		t.Errorf("after (base, A) limit 2 = %v; want [B1 B2]", got)
	}

	// Paging with limit 1 neither skips nor repeats.
	at, code := base.Add(-2*time.Hour), ""
	var paged []string
	for i := 0; i < 20; i++ {
		rows, err := st.ReadArchive(ctx, at, code, 1)
		if err != nil {
			t.Fatal(err)
		}
		if len(rows) > 1 {
			t.Fatalf("limit 1 returned %d rows", len(rows))
		}
		if len(rows) == 0 {
			break
		}
		paged = append(paged, rows[0].BookingCode)
		at, code = rows[0].FetchedAt, rows[0].BookingCode
	}
	if !reflect.DeepEqual(paged, []string{"C9", "B1", "B2", "A0", "OLD20S"}) {
		t.Errorf("paged = %v; want [C9 B1 B2 A0 OLD20S]", paged)
	}
	// Paging with limit 2.
	at, code, paged = base.Add(-2*time.Hour), "", nil
	for i := 0; i < 20; i++ {
		rows, err := st.ReadArchive(ctx, at, code, 2)
		if err != nil {
			t.Fatal(err)
		}
		if len(rows) > 2 {
			t.Fatalf("limit 2 returned %d rows", len(rows))
		}
		if len(rows) == 0 {
			break
		}
		paged = append(paged, codes(rows)...)
		last := rows[len(rows)-1]
		at, code = last.FetchedAt, last.BookingCode
	}
	if !reflect.DeepEqual(paged, []string{"C9", "B1", "B2", "A0", "OLD20S"}) {
		t.Errorf("paged by 2 = %v; want [C9 B1 B2 A0 OLD20S]", paged)
	}
}

// ---- SyncBooking ----

type resRow struct {
	Seq       int
	HotelID   int64
	Desired   string
	Status    string
	DesiredAt time.Time
}

func reservations(t *testing.T, conn *pgx.Conn, code string) map[string]resRow {
	t.Helper()
	rows, err := conn.Query(ctxT(t), `SELECT line_id, room_index, seq, hotel_id, desired::text, desired_status, desired_at
		FROM channel_manager.reservations WHERE booking_code = $1`, code)
	if err != nil {
		t.Fatal(err)
	}
	defer rows.Close()
	out := map[string]resRow{}
	for rows.Next() {
		var line string
		var idx int
		var r resRow
		if err := rows.Scan(&line, &idx, &r.Seq, &r.HotelID, &r.Desired, &r.Status, &r.DesiredAt); err != nil {
			t.Fatal(err)
		}
		out[fmt.Sprintf("%s/%d", line, idx)] = r
	}
	if err := rows.Err(); err != nil {
		t.Fatal(err)
	}
	return out
}

func sameJSON(t *testing.T, a, b string) bool {
	t.Helper()
	var x, y any
	if err := json.Unmarshal([]byte(a), &x); err != nil {
		t.Fatalf("bad JSON %q: %v", a, err)
	}
	if err := json.Unmarshal([]byte(b), &y); err != nil {
		t.Fatalf("bad JSON %q: %v", b, err)
	}
	return reflect.DeepEqual(x, y)
}

func ru(hotel int64, line string, idx int, status, desired string) store.RoomUpsert {
	return store.RoomUpsert{HotelID: hotel, LineID: line, RoomIndex: idx, Status: status, Desired: []byte(desired)}
}

func syncOK(t *testing.T, st *store.Store, code string, rooms []store.RoomUpsert) {
	t.Helper()
	if err := st.SyncBooking(ctxT(t), code, rooms); err != nil {
		t.Fatalf("SyncBooking(%s): %v", code, err)
	}
	// Give the next call a later now().
	time.Sleep(5 * time.Millisecond)
}

func syncSetup(t *testing.T) (*store.Store, *pgx.Conn, int64, int64) {
	url, conn := migrated(t)
	st := openStore(t, url)
	h1 := insertHotel(t, conn, "t-1", "JPH0001")
	h2 := insertHotel(t, conn, "t-2", "JPH0002")
	return st, conn, h1, h2
}

const (
	dA = `{"room_code":"R1","board_code":"AD","guests":[{"first":"Ambrosine","age":null}]}`
	dB = `{"room_code":"R2","board_code":"SA","guests":[]}`
	dC = `{"room_code":"R3","board_code":"MP","guests":[]}`
)

func TestSyncBookingInsertsActiveInOrder(t *testing.T) {
	st, conn, h1, h2 := syncSetup(t)
	syncOK(t, st, "BK1", []store.RoomUpsert{
		ru(h2, "L2", 0, "active", dA),
		ru(h1, "L1", 0, "cancelled", dB),
		ru(h1, "L1", 1, "active", dB),
		ru(h1, "L1", 2, "", dC),
		ru(h1, "L1", 3, "active", dC),
	})
	got := reservations(t, conn, "BK1")
	if len(got) != 3 {
		t.Fatalf("rows = %v; want 3 (active only)", got)
	}
	for key, w := range map[string]struct {
		seq     int
		hotel   int64
		desired string
	}{"L2/0": {1, h2, dA}, "L1/1": {2, h1, dB}, "L1/3": {3, h1, dC}} {
		r, ok := got[key]
		if !ok {
			t.Errorf("row %s missing", key)
			continue
		}
		if r.Seq != w.seq || r.HotelID != w.hotel || r.Status != "active" || !sameJSON(t, r.Desired, w.desired) {
			t.Errorf("row %s = %+v; want seq %d hotel %d active desired %s", key, r, w.seq, w.hotel, w.desired)
		}
	}
}

func TestSyncBookingNewNonActiveCreatesNothing(t *testing.T) {
	st, conn, h1, _ := syncSetup(t)
	syncOK(t, st, "BK1", []store.RoomUpsert{ru(h1, "L1", 0, "cancelled", dA), ru(h1, "L1", 1, "", dB)})
	if got := reservations(t, conn, "BK1"); len(got) != 0 {
		t.Errorf("rows = %v; want none", got)
	}
}

func TestSyncBookingUnchanged(t *testing.T) {
	st, conn, h1, _ := syncSetup(t)
	syncOK(t, st, "BK1", []store.RoomUpsert{ru(h1, "L1", 0, "active", dA)})
	before := reservations(t, conn, "BK1")["L1/0"]

	reordered := ` { "guests" : [ { "age" : null , "first" : "Ambrosine" } ] ,
		"board_code":"AD",   "room_code" : "R1" } `
	syncOK(t, st, "BK1", []store.RoomUpsert{ru(h1, "L1", 0, "active", reordered)})
	syncOK(t, st, "BK1", []store.RoomUpsert{ru(h1, "L1", 0, "active", dA)})
	after := reservations(t, conn, "BK1")["L1/0"]
	if !after.DesiredAt.Equal(before.DesiredAt) || after.Status != "active" || after.Seq != 1 || !sameJSON(t, after.Desired, dA) {
		t.Errorf("unchanged sync modified row: %+v -> %+v", before, after)
	}

	// Same for a cancelled row that stays cancelled.
	syncOK(t, st, "BK1", []store.RoomUpsert{ru(h1, "L1", 0, "cancelled", dA)})
	c1 := reservations(t, conn, "BK1")["L1/0"]
	syncOK(t, st, "BK1", []store.RoomUpsert{ru(h1, "L1", 0, "cancelled", reordered)})
	c2 := reservations(t, conn, "BK1")["L1/0"]
	if !c2.DesiredAt.Equal(c1.DesiredAt) || c2.Status != "cancelled" {
		t.Errorf("unchanged cancelled sync modified row: %+v -> %+v", c1, c2)
	}
}

func TestSyncBookingChanges(t *testing.T) {
	st, conn, h1, h2 := syncSetup(t)
	syncOK(t, st, "BK1", []store.RoomUpsert{ru(h1, "L1", 0, "active", dA), ru(h1, "L1", 1, "active", dB)})
	r0 := reservations(t, conn, "BK1")

	// Desired changes; incoming hotel id differs and must be ignored.
	syncOK(t, st, "BK1", []store.RoomUpsert{ru(h2, "L1", 0, "active", dC), ru(h1, "L1", 1, "active", dB)})
	r1 := reservations(t, conn, "BK1")
	a := r1["L1/0"]
	if !sameJSON(t, a.Desired, dC) || a.Status != "active" || a.Seq != 1 || a.HotelID != h1 || !a.DesiredAt.After(r0["L1/0"].DesiredAt) {
		t.Errorf("after desired change: %+v (before %+v); want desired %s, seq 1, hotel %d, desired_at later", a, r0["L1/0"], dC, h1)
	}
	if b := r1["L1/1"]; !b.DesiredAt.Equal(r0["L1/1"].DesiredAt) {
		t.Errorf("untouched room changed: %+v -> %+v", r0["L1/1"], b)
	}

	// Status to cancelled, same desired.
	syncOK(t, st, "BK1", []store.RoomUpsert{ru(h1, "L1", 0, "cancelled", dC), ru(h1, "L1", 1, "active", dB)})
	r2 := reservations(t, conn, "BK1")
	if a := r2["L1/0"]; a.Status != "cancelled" || !sameJSON(t, a.Desired, dC) || a.Seq != 1 || !a.DesiredAt.After(r1["L1/0"].DesiredAt) {
		t.Errorf("after cancel: %+v; want cancelled, desired kept, seq 1, desired_at later", a)
	}

	// Status to cancelled with changed desired.
	syncOK(t, st, "BK1", []store.RoomUpsert{ru(h1, "L1", 0, "cancelled", dC), ru(h2, "L1", 1, "cancelled", dA)})
	r3 := reservations(t, conn, "BK1")
	if b := r3["L1/1"]; b.Status != "cancelled" || !sameJSON(t, b.Desired, dA) || b.Seq != 2 || b.HotelID != h1 || !b.DesiredAt.After(r2["L1/1"].DesiredAt) {
		t.Errorf("after cancel+change: %+v; want cancelled, desired %s, seq 2, hotel %d, desired_at later", b, dA, h1)
	}

	// Cancelled room comes back active: same seq.
	syncOK(t, st, "BK1", []store.RoomUpsert{ru(h1, "L1", 0, "active", dC), ru(h1, "L1", 1, "active", dA)})
	r4 := reservations(t, conn, "BK1")
	if a := r4["L1/0"]; a.Status != "active" || a.Seq != 1 || !a.DesiredAt.After(r3["L1/0"].DesiredAt) {
		t.Errorf("reactivated: %+v; want active, seq 1, desired_at later", a)
	}
	if b := r4["L1/1"]; b.Status != "active" || b.Seq != 2 {
		t.Errorf("reactivated: %+v; want active, seq 2", b)
	}
	if len(r4) != 2 {
		t.Errorf("rows = %d; want 2", len(r4))
	}
}

func TestSyncBookingEmptyStatusLeavesRow(t *testing.T) {
	st, conn, h1, _ := syncSetup(t)
	syncOK(t, st, "BK1", []store.RoomUpsert{ru(h1, "L1", 0, "active", dA)})
	before := reservations(t, conn, "BK1")["L1/0"]
	syncOK(t, st, "BK1", []store.RoomUpsert{ru(h1, "L1", 0, "", dB)})
	after := reservations(t, conn, "BK1")["L1/0"]
	if after != before {
		t.Errorf("status \"\" changed row: %+v -> %+v", before, after)
	}

	// Also for a cancelled row.
	syncOK(t, st, "BK1", []store.RoomUpsert{ru(h1, "L1", 0, "cancelled", dA)})
	before = reservations(t, conn, "BK1")["L1/0"]
	syncOK(t, st, "BK1", []store.RoomUpsert{ru(h1, "L1", 0, "", dB)})
	if after := reservations(t, conn, "BK1")["L1/0"]; after != before {
		t.Errorf("status \"\" changed cancelled row: %+v -> %+v", before, after)
	}
}

func TestSyncBookingAbsentRoomsCancelled(t *testing.T) {
	st, conn, h1, _ := syncSetup(t)
	syncOK(t, st, "BK1", []store.RoomUpsert{ru(h1, "L1", 0, "active", dA), ru(h1, "L1", 1, "active", dB), ru(h1, "L2", 0, "active", dC)})
	syncOK(t, st, "OTHER", []store.RoomUpsert{ru(h1, "L1", 0, "active", dA)})
	r0 := reservations(t, conn, "BK1")

	syncOK(t, st, "BK1", []store.RoomUpsert{ru(h1, "L1", 0, "active", dA)})
	r1 := reservations(t, conn, "BK1")
	if a := r1["L1/0"]; a != r0["L1/0"] {
		t.Errorf("present room changed: %+v -> %+v", r0["L1/0"], a)
	}
	for _, k := range []string{"L1/1", "L2/0"} {
		g := r1[k]
		if g.Status != "cancelled" || g.Desired != r0[k].Desired || g.Seq != r0[k].Seq || !g.DesiredAt.After(r0[k].DesiredAt) {
			t.Errorf("absent %s = %+v; want cancelled, desired kept, desired_at later (before %+v)", k, g, r0[k])
		}
	}

	// Already-cancelled absent rows are untouched.
	syncOK(t, st, "BK1", []store.RoomUpsert{ru(h1, "L1", 0, "active", dA)})
	r2 := reservations(t, conn, "BK1")
	for _, k := range []string{"L1/1", "L2/0"} {
		if r2[k] != r1[k] {
			t.Errorf("already-cancelled absent %s changed: %+v -> %+v", k, r1[k], r2[k])
		}
	}

	otherBefore := reservations(t, conn, "OTHER")

	// Empty slice cancels every active row of the booking.
	syncOK(t, st, "BK1", []store.RoomUpsert{})
	r3 := reservations(t, conn, "BK1")
	if a := r3["L1/0"]; a.Status != "cancelled" || !a.DesiredAt.After(r2["L1/0"].DesiredAt) || a.Desired != r2["L1/0"].Desired {
		t.Errorf("empty slice: L1/0 = %+v; want cancelled", a)
	}
	for _, k := range []string{"L1/1", "L2/0"} {
		if r3[k] != r2[k] {
			t.Errorf("empty slice changed already-cancelled %s", k)
		}
	}
	if o := reservations(t, conn, "OTHER"); !reflect.DeepEqual(o, otherBefore) {
		t.Errorf("other booking changed: %+v -> %+v", otherBefore, o)
	}

	// nil slice too.
	syncOK(t, st, "OTHER", nil)
	if o := reservations(t, conn, "OTHER")["L1/0"]; o.Status != "cancelled" {
		t.Errorf("nil slice: OTHER L1/0 = %+v; want cancelled", o)
	}
	if r4 := reservations(t, conn, "BK1"); !reflect.DeepEqual(r4, r3) {
		t.Errorf("nil slice for OTHER changed BK1")
	}

	// Syncing a booking with no rows at all is fine.
	syncOK(t, st, "NONE", nil)
	if n := reservations(t, conn, "NONE"); len(n) != 0 {
		t.Errorf("NONE rows = %v", n)
	}
}

func TestSyncBookingSeqNeverReused(t *testing.T) {
	for _, cancel := range []string{"L1/0", "L1/1"} {
		t.Run("cancel "+cancel, func(t *testing.T) {
			st, conn, h1, _ := syncSetup(t)
			syncOK(t, st, "BK1", []store.RoomUpsert{ru(h1, "L1", 0, "active", dA), ru(h1, "L1", 1, "active", dB)})
			keep := ru(h1, "L1", 0, "active", dA)
			if cancel == "L1/0" {
				keep = ru(h1, "L1", 1, "active", dB)
			}
			syncOK(t, st, "BK1", []store.RoomUpsert{keep})
			if r := reservations(t, conn, "BK1")[cancel]; r.Status != "cancelled" {
				t.Fatalf("%s = %+v; want cancelled", cancel, r)
			}
			syncOK(t, st, "BK1", []store.RoomUpsert{keep, ru(h1, "L1", 2, "active", dC)})
			got := reservations(t, conn, "BK1")
			if r := got["L1/2"]; r.Seq != 3 {
				t.Errorf("new room seq = %d; want 3 (rows %+v)", r.Seq, got)
			}
			if len(got) != 3 {
				t.Errorf("rows = %d; want 3", len(got))
			}
		})
	}

	// Also when the cancelled room is cancelled via an explicit status.
	st, conn, h1, _ := syncSetup(t)
	syncOK(t, st, "BK2", []store.RoomUpsert{ru(h1, "L1", 0, "active", dA), ru(h1, "L1", 1, "active", dB)})
	syncOK(t, st, "BK2", []store.RoomUpsert{ru(h1, "L1", 0, "active", dA), ru(h1, "L1", 1, "cancelled", dB), ru(h1, "L1", 2, "active", dC)})
	if r := reservations(t, conn, "BK2")["L1/2"]; r.Seq != 3 {
		t.Errorf("BK2 new room seq = %d; want 3", r.Seq)
	}
}

func TestSyncBookingConcurrent(t *testing.T) {
	st, conn, h1, _ := syncSetup(t)
	for i := 0; i < 25; i++ {
		code := fmt.Sprintf("CONC%02d", i)
		rooms := []store.RoomUpsert{ru(h1, "L1", 0, "active", dA), ru(h1, "L1", 1, "active", dB)}
		var wg sync.WaitGroup
		start := make(chan struct{})
		errs := make([]error, 2)
		for g := 0; g < 2; g++ {
			wg.Add(1)
			go func(g int) {
				defer wg.Done()
				<-start
				errs[g] = st.SyncBooking(ctxT(t), code, rooms)
			}(g)
		}
		close(start)
		wg.Wait()
		for g, err := range errs {
			if err != nil {
				t.Errorf("%s goroutine %d: %v", code, g, err)
			}
		}
		got := reservations(t, conn, code)
		if len(got) != 2 || got["L1/0"].Seq != 1 || got["L1/1"].Seq != 2 {
			t.Errorf("%s rows = %+v; want 2 rows with seq 1 and 2", code, got)
		}
	}
}
