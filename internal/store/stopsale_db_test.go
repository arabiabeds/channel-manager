//go:build dbtest

package store_test

import (
	"fmt"
	"reflect"
	"sort"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/arabiabeds/channel-manager/internal/store"
)

type ssRow struct {
	Closed        bool
	AppliedClosed *bool
	Reason        string
	ChangedAt     time.Time
	Attempts      int
	NextAttemptAt time.Time
}

// ssRows returns the stop_sale_days rows keyed "hotel/room/night".
func ssRows(t *testing.T, conn *pgx.Conn) map[string]ssRow {
	t.Helper()
	rows, err := conn.Query(ctxT(t), `SELECT hotel_id, target_room_code, to_char(night, 'YYYY-MM-DD'),
		closed, applied_closed, reason, changed_at, attempts, next_attempt_at FROM channel_manager.stop_sale_days`)
	if err != nil {
		t.Fatal(err)
	}
	defer rows.Close()
	out := map[string]ssRow{}
	for rows.Next() {
		var h int64
		var room, night string
		var r ssRow
		if err := rows.Scan(&h, &room, &night, &r.Closed, &r.AppliedClosed, &r.Reason, &r.ChangedAt, &r.Attempts, &r.NextAttemptAt); err != nil {
			t.Fatal(err)
		}
		out[ssKey(h, room, night)] = r
	}
	if err := rows.Err(); err != nil {
		t.Fatal(err)
	}
	return out
}

func ssKey(h int64, room, night string) string { return fmt.Sprintf("%d/%s/%s", h, room, night) }

func keysOf(m map[string]ssRow) []string {
	var out []string
	for k := range m {
		out = append(out, k)
	}
	sort.Strings(out)
	return out
}

func near(a, b time.Time) bool {
	d := a.Sub(b)
	return d > -time.Minute && d < time.Minute
}

func mapRoom(t *testing.T, conn *pgx.Conn, hotel int64, target, source string) {
	t.Helper()
	exec(t, conn, `INSERT INTO channel_manager.room_maps (hotel_id, target_room_code, source_room_ref) VALUES ($1, $2, $3)`,
		hotel, target, source)
}

// insertSS inserts a stop_sale_days row; next is relative to now().
func insertSS(t *testing.T, conn *pgx.Conn, hotel int64, room, night string, closed bool, applied *bool, attempts int, next time.Duration) {
	t.Helper()
	exec(t, conn, `INSERT INTO channel_manager.stop_sale_days
		(hotel_id, target_room_code, night, closed, applied_closed, reason, attempts, next_attempt_at)
		VALUES ($1, $2, $3::date, $4, $5, 'seed', $6, now() + make_interval(secs => $7))`,
		hotel, room, night, closed, applied, attempts, next.Seconds())
}

func bp(b bool) *bool { return &b }

func TestCloseNights(t *testing.T) {
	url, conn := migrated(t)
	st := openStore(t, url)
	ctx := ctxT(t)
	h1 := insertHotel(t, conn, "t-1", "JP1")
	h2 := insertHotel(t, conn, "t-2", "JP2")
	mapRoom(t, conn, h1, "195171", "r-1")
	mapRoom(t, conn, h1, "195172", "r-1")
	mapRoom(t, conn, h1, "195173", "r-2")
	mapRoom(t, conn, h2, "195171", "r-1")

	nights := []string{"2026-09-24", "2026-09-25"}
	if err := st.CloseNights(ctx, h1, "r-1", nights, "BK1-1 overbooking"); err != nil {
		t.Fatalf("CloseNights: %v", err)
	}
	rows := ssRows(t, conn)
	want := []string{
		ssKey(h1, "195171", "2026-09-24"), ssKey(h1, "195171", "2026-09-25"),
		ssKey(h1, "195172", "2026-09-24"), ssKey(h1, "195172", "2026-09-25"),
	}
	sort.Strings(want)
	if got := keysOf(rows); !reflect.DeepEqual(got, want) {
		t.Fatalf("rows = %v; want %v", got, want)
	}
	for k, r := range rows {
		if !r.Closed || r.AppliedClosed != nil || r.Reason != "BK1-1 overbooking" {
			t.Errorf("%s: closed=%v applied=%v reason=%q", k, r.Closed, r.AppliedClosed, r.Reason)
		}
	}

	// No mapped room: nothing, no error.
	if err := st.CloseNights(ctx, h1, "r-none", nights, "x"); err != nil {
		t.Errorf("CloseNights for unmapped room: %v", err)
	}
	if n := len(ssRows(t, conn)); n != 4 {
		t.Errorf("%d rows after unmapped call; want 4", n)
	}
}

func TestCloseNightsAgainChangesNothing(t *testing.T) {
	url, conn := migrated(t)
	st := openStore(t, url)
	ctx := ctxT(t)
	h := insertHotel(t, conn, "t-1", "JP1")
	mapRoom(t, conn, h, "195171", "r-1")
	if err := st.CloseNights(ctx, h, "r-1", []string{"2026-09-24"}, "first"); err != nil {
		t.Fatal(err)
	}
	exec(t, conn, `UPDATE channel_manager.stop_sale_days SET changed_at = '2026-01-01T00:00:00Z',
		attempts = 3, next_attempt_at = now() + interval '1 day'`)
	before := ssRows(t, conn)
	if err := st.CloseNights(ctx, h, "r-1", []string{"2026-09-24"}, "second"); err != nil {
		t.Fatal(err)
	}
	after := ssRows(t, conn)
	k := ssKey(h, "195171", "2026-09-24")
	b, a := before[k], after[k]
	if !a.ChangedAt.Equal(b.ChangedAt) || a.Attempts != b.Attempts || !a.NextAttemptAt.Equal(b.NextAttemptAt) || !a.Closed {
		t.Errorf("row changed: before %+v after %+v", b, a)
	}
	if len(after) != 1 {
		t.Errorf("%d rows; want 1", len(after))
	}
}

func TestCloseNightsReopenedRow(t *testing.T) {
	url, conn := migrated(t)
	st := openStore(t, url)
	ctx := ctxT(t)
	h := insertHotel(t, conn, "t-1", "JP1")
	mapRoom(t, conn, h, "195171", "r-1")
	exec(t, conn, `INSERT INTO channel_manager.stop_sale_days
		(hotel_id, target_room_code, night, closed, applied_closed, reason, changed_at, attempts, next_attempt_at)
		VALUES ($1, '195171', '2026-09-24', false, true, 'old', '2026-01-01T00:00:00Z', 3, now() + interval '1 day')`, h)
	if err := st.CloseNights(ctx, h, "r-1", []string{"2026-09-24"}, "BK9-1 full"); err != nil {
		t.Fatal(err)
	}
	r := ssRows(t, conn)[ssKey(h, "195171", "2026-09-24")]
	now := time.Now()
	if !r.Closed || r.Reason != "BK9-1 full" || r.Attempts != 0 {
		t.Errorf("row = %+v; want closed, new reason, attempts 0", r)
	}
	if !near(r.ChangedAt, now) {
		t.Errorf("changed_at = %v; want about now", r.ChangedAt)
	}
	if !near(r.NextAttemptAt, now) {
		t.Errorf("next_attempt_at = %v; want about now", r.NextAttemptAt)
	}
}

func TestDueStopSales(t *testing.T) {
	url, conn := migrated(t)
	st := openStore(t, url)
	h1 := relayHotel(t, conn, "t-1", "JP1", `{}`, []byte("sealed"))
	h2 := insertHotel(t, conn, "t-2", "JP2") // disabled
	exec(t, conn, `UPDATE channel_manager.hotels SET target_settings = '{"hotel_id": 2261, "contract_type": "Allotment"}' WHERE id = $1`, h1)
	exec(t, conn, `UPDATE channel_manager.hotels SET target_settings = '{"hotel_id": 3300}' WHERE id = $1`, h2)

	past := -time.Minute
	insertSS(t, conn, h1, "B", "2026-09-02", true, nil, 0, past)       // due
	insertSS(t, conn, h1, "A", "2026-09-03", true, nil, 2, past)       // due
	insertSS(t, conn, h1, "A", "2026-09-01", false, bp(true), 0, past) // due
	insertSS(t, conn, h1, "A", "2026-09-04", true, bp(true), 0, past)  // applied
	insertSS(t, conn, h1, "A", "2026-09-05", false, bp(false), 0, past)
	insertSS(t, conn, h1, "A", "2026-09-06", true, nil, 0, time.Hour) // later
	insertSS(t, conn, h1, "A", "2026-09-07", false, nil, 0, past)     // NULL is distinct from false: due
	insertSS(t, conn, h2, "A", "2026-09-01", true, nil, 0, past)      // disabled hotel: due

	got, err := st.DueStopSales(ctxT(t), 100)
	if err != nil {
		t.Fatalf("DueStopSales: %v", err)
	}
	var keys []string
	for _, r := range got {
		keys = append(keys, ssKey(r.HotelID, r.RoomCode, r.Night))
	}
	want := []string{
		ssKey(h1, "A", "2026-09-01"), ssKey(h1, "A", "2026-09-03"), ssKey(h1, "A", "2026-09-07"),
		ssKey(h1, "B", "2026-09-02"), ssKey(h2, "A", "2026-09-01"),
	}
	if !reflect.DeepEqual(keys, want) {
		t.Fatalf("due = %v; want %v", keys, want)
	}
	for _, r := range got {
		var ts string
		switch r.HotelID {
		case h1:
			ts = `{"hotel_id": 2261, "contract_type": "Allotment"}`
		case h2:
			ts = `{"hotel_id": 3300}`
		}
		if !jsonEqual(t, r.TargetSettings, []byte(ts)) {
			t.Errorf("%s: TargetSettings = %s; want %s", r.RoomCode, r.TargetSettings, ts)
		}
	}
	byKey := map[string]store.StopSaleRow{}
	for _, r := range got {
		byKey[ssKey(r.HotelID, r.RoomCode, r.Night)] = r
	}
	if r := byKey[ssKey(h1, "A", "2026-09-03")]; !r.Closed || r.Attempts != 2 {
		t.Errorf("A/09-03 = %+v; want closed, attempts 2", r)
	}
	if r := byKey[ssKey(h1, "A", "2026-09-01")]; r.Closed || r.Attempts != 0 {
		t.Errorf("A/09-01 = %+v; want open, attempts 0", r)
	}

	got, err = st.DueStopSales(ctxT(t), 3)
	if err != nil {
		t.Fatal(err)
	}
	keys = nil
	for _, r := range got {
		keys = append(keys, ssKey(r.HotelID, r.RoomCode, r.Night))
	}
	if !reflect.DeepEqual(keys, want[:3]) {
		t.Errorf("limit 3: due = %v; want %v", keys, want[:3])
	}
}

func TestStopSalesApplied(t *testing.T) {
	url, conn := migrated(t)
	st := openStore(t, url)
	h := insertHotel(t, conn, "t-1", "JP1")
	past := -time.Minute
	insertSS(t, conn, h, "A", "2026-09-01", true, nil, 2, past)
	insertSS(t, conn, h, "A", "2026-09-02", true, bp(false), 1, past)
	insertSS(t, conn, h, "A", "2026-09-03", false, nil, 4, past) // changed meanwhile
	insertSS(t, conn, h, "A", "2026-09-04", true, nil, 5, past)  // not keyed
	before := ssRows(t, conn)

	keys := []store.StopSaleKey{
		{HotelID: h, RoomCode: "A", Night: "2026-09-01"},
		{HotelID: h, RoomCode: "A", Night: "2026-09-02"},
		{HotelID: h, RoomCode: "A", Night: "2026-09-03"},
	}
	if err := st.StopSalesApplied(ctxT(t), keys, true); err != nil {
		t.Fatalf("StopSalesApplied: %v", err)
	}
	after := ssRows(t, conn)
	// Every keyed row records what was written (Close) with attempts 0,
	// whatever its closed value is now: 09-03 flipped to open meanwhile.
	for _, n := range []string{"2026-09-01", "2026-09-02", "2026-09-03"} {
		r := after[ssKey(h, "A", n)]
		if r.AppliedClosed == nil || !*r.AppliedClosed || r.Attempts != 0 {
			t.Errorf("%s: applied=%v attempts=%d; want true/0", n, r.AppliedClosed, r.Attempts)
		}
	}
	// The flipped row keeps everything else: it stays open, so it stays due.
	{
		k := ssKey(h, "A", "2026-09-03")
		b, a := before[k], after[k]
		b.AppliedClosed, b.Attempts = a.AppliedClosed, a.Attempts
		if !reflect.DeepEqual(a, b) {
			t.Errorf("2026-09-03 changed beyond applied/attempts: %+v -> %+v", before[k], a)
		}
	}
	for _, n := range []string{"2026-09-04"} {
		k := ssKey(h, "A", n)
		if !reflect.DeepEqual(after[k], before[k]) {
			t.Errorf("%s changed: %+v -> %+v", n, before[k], after[k])
		}
	}
	due, err := st.DueStopSales(ctxT(t), 100)
	if err != nil {
		t.Fatal(err)
	}
	var dueNights []string
	for _, r := range due {
		dueNights = append(dueNights, r.Night)
		// 09-03 was written now: it is no longer never-written, so its Open goes out.
		if r.Night == "2026-09-03" && (r.Closed || r.NeverWritten || r.Attempts != 0) {
			t.Errorf("2026-09-03 due row = %+v; want open, written before, attempts 0", r)
		}
	}
	if !reflect.DeepEqual(dueNights, []string{"2026-09-03", "2026-09-04"}) {
		t.Errorf("due after apply = %v; want [2026-09-03 2026-09-04]", dueNights)
	}
}

func TestStopSalesRetry(t *testing.T) {
	url, conn := migrated(t)
	st := openStore(t, url)
	h := insertHotel(t, conn, "t-1", "JP1")
	past := -time.Minute
	insertSS(t, conn, h, "A", "2026-09-01", true, nil, 0, past)
	insertSS(t, conn, h, "B", "2026-09-01", true, nil, 3, past)
	insertSS(t, conn, h, "C", "2026-09-01", true, nil, 1, past) // not keyed
	before := ssRows(t, conn)

	keys := []store.StopSaleKey{{HotelID: h, RoomCode: "A", Night: "2026-09-01"}, {HotelID: h, RoomCode: "B", Night: "2026-09-01"}}
	if err := st.StopSalesRetry(ctxT(t), keys, 10*time.Minute); err != nil {
		t.Fatalf("StopSalesRetry: %v", err)
	}
	after := ssRows(t, conn)
	want := time.Now().Add(10 * time.Minute)
	if r := after[ssKey(h, "A", "2026-09-01")]; r.Attempts != 1 || !near(r.NextAttemptAt, want) {
		t.Errorf("A: %+v; want attempts 1, next ≈ now+10m", r)
	}
	if r := after[ssKey(h, "B", "2026-09-01")]; r.Attempts != 4 || !near(r.NextAttemptAt, want) {
		t.Errorf("B: %+v; want attempts 4, next ≈ now+10m", r)
	}
	k := ssKey(h, "C", "2026-09-01")
	if !reflect.DeepEqual(after[k], before[k]) {
		t.Errorf("C changed: %+v -> %+v", before[k], after[k])
	}
}

func TestMigration0005Schema(t *testing.T) {
	_, conn := migrated(t)
	ctx := ctxT(t)
	h := insertHotel(t, conn, "t-1", "JP1")
	var ts string
	if err := conn.QueryRow(ctx, `SELECT target_settings::text FROM channel_manager.hotels WHERE id = $1`, h).Scan(&ts); err != nil {
		t.Fatal(err)
	}
	if ts != "{}" {
		t.Errorf("target_settings default = %s; want {}", ts)
	}
	for _, bad := range []string{`[]`, `"x"`, `1`} {
		_, err := conn.Exec(ctx, `UPDATE channel_manager.hotels SET target_settings = $1::jsonb WHERE id = $2`, bad, h)
		wantCode(t, "target_settings "+bad, err, "23514")
	}
	if pk := primaryKey(t, conn, "channel_manager.stop_sale_days"); pk != "hotel_id,target_room_code,night" {
		t.Errorf("stop_sale_days primary key = (%s); want (hotel_id,target_room_code,night)", pk)
	}
}
