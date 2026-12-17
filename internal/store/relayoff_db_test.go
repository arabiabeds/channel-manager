//go:build dbtest

package store_test

import (
	"context"
	"errors"
	"fmt"
	"sync"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/arabiabeds/channel-manager/internal/store"
)

// Tests of the relay-off stop sale: switching a hotel off closes its sale in
// Juniper for today and the next 364 nights, the sale is held closed while the
// hotel stays off, and switching on reopens it from the latest availability.

const windowNights = 365 // today + 364

// day returns the database's current_date + off as YYYY-MM-DD. Every window
// computation in the store uses the database's current_date, so the tests do too.
func day(t *testing.T, conn *pgx.Conn, off int) string {
	t.Helper()
	var s string
	if err := conn.QueryRow(ctxT(t), `SELECT to_char(current_date + $1::int, 'YYYY-MM-DD')`, off).Scan(&s); err != nil {
		t.Fatal(err)
	}
	return s
}

// roHotel inserts a hotel: with creds it can be on; enabled sets the switch.
// Rooms A and B map to source room 3, C to source room 4.
func roHotel(t *testing.T, conn *pgx.Conn, ref string, enabled bool, rooms ...[2]string) int64 {
	t.Helper()
	h := admHotel(t, conn, "Hotel "+ref, ref, "JP"+ref, []byte{1}, enabled)
	for _, r := range rooms {
		mapRoom(t, conn, h, r[0], r[1])
	}
	return h
}

var abc = [][2]string{{"A", "3"}, {"B", "3"}, {"C", "4"}}

// hotelRows returns the stop_sale_days rows of one hotel keyed "room/night".
func hotelRows(t *testing.T, conn *pgx.Conn, hotel int64) map[string]ssRow {
	t.Helper()
	out := map[string]ssRow{}
	prefix := fmt.Sprintf("%d/", hotel)
	for k, v := range ssRows(t, conn) {
		if len(k) > len(prefix) && k[:len(prefix)] == prefix {
			out[k[len(prefix):]] = v
		}
	}
	return out
}

func rk(room, night string) string { return room + "/" + night }

func countRelayOff(rows map[string]ssRow) (closed, total int) {
	for _, r := range rows {
		if r.Reason == store.ReasonRelayOff {
			total++
			if r.Closed {
				closed++
			}
		}
	}
	return
}

func isEnabled(t *testing.T, conn *pgx.Conn, id int64) bool {
	t.Helper()
	var e bool
	if err := conn.QueryRow(ctxT(t), "SELECT enabled FROM channel_manager.hotels WHERE id = $1", id).Scan(&e); err != nil {
		t.Fatal(err)
	}
	return e
}

type want struct {
	closed bool
	reason string
}

// checkWindow asserts that every room has a row for each night of the window
// (today..today+364), closed for the relay-off reason unless except says
// otherwise, and no relay-off row the day before today or the day after the window.
func checkWindow(t *testing.T, conn *pgx.Conn, hotel int64, rooms []string, except map[string]want) {
	t.Helper()
	rows := hotelRows(t, conn, hotel)
	first, last := day(t, conn, 0), day(t, conn, windowNights-1)
	bad := 0
	for _, room := range rooms {
		for i, n := range nightsOf(first, windowNights) {
			w, ok := except[rk(room, n)]
			if !ok {
				w = want{true, store.ReasonRelayOff}
			}
			r, found := rows[rk(room, n)]
			if !found || r.Closed != w.closed || r.Reason != w.reason {
				if bad < 5 {
					t.Errorf("night %s (today+%d) room %s = found %v closed %v reason %q; want closed %v reason %q",
						n, i, room, found, r.Closed, r.Reason, w.closed, w.reason)
				}
				bad++
			}
		}
		if r, ok := rows[rk(room, day(t, conn, windowNights))]; ok && r.Reason == store.ReasonRelayOff {
			t.Errorf("room %s: the night after the window has a relay-off row", room)
		}
	}
	if bad > 5 {
		t.Errorf("... %d wrong nights in all", bad)
	}
	if last != nightsOf(first, windowNights)[windowNights-1] {
		t.Fatalf("window computation: %s vs %s", last, nightsOf(first, windowNights)[windowNights-1])
	}
}

func setEnabled(t *testing.T, st *store.Store, id int64, enabled, closeSale bool) {
	t.Helper()
	if err := st.SetHotelEnabled(ctxT(t), id, enabled, closeSale); err != nil {
		t.Fatalf("SetHotelEnabled(%d, %v, %v): %v", id, enabled, closeSale, err)
	}
}

func insertReason(t *testing.T, conn *pgx.Conn, hotel int64, room, night string, closed bool, reason string, changedAt time.Time) {
	t.Helper()
	exec(t, conn, `INSERT INTO channel_manager.stop_sale_days (hotel_id, target_room_code, night, closed, reason, changed_at)
		VALUES ($1, $2, $3::date, $4, $5, $6)`, hotel, room, night, closed, reason, changedAt)
}

// ---- spec 1: switching off with close_sale ----

func TestRelayOffClosesWindowKeepingOtherReasons(t *testing.T) {
	url, conn := migrated(t)
	st := openStore(t, url)
	h := roHotel(t, conn, "1", true, abc...)
	other := roHotel(t, conn, "2", true, [2]string{"X", "3"})
	old := time.Now().Add(-time.Hour)
	avail0, refused := day(t, conn, 5), day(t, conn, 6)
	insertReason(t, conn, h, "A", avail0, true, "availability 0", old)
	insertReason(t, conn, h, "B", refused, true, "source refused BK-1", old)
	insertReason(t, conn, h, "C", day(t, conn, 7), false, "availability", old)  // reopened earlier: must close now
	insertReason(t, conn, h, "A", day(t, conn, -3), false, "availability", old) // past night: untouched

	setEnabled(t, st, h, false, true)

	if isEnabled(t, conn, h) {
		t.Fatal("hotel still on")
	}
	checkWindow(t, conn, h, []string{"A", "B", "C"}, map[string]want{
		rk("A", avail0):  {true, "availability 0"},
		rk("B", refused): {true, "source refused BK-1"},
	})
	rows := hotelRows(t, conn, h)
	for _, room := range []string{"A", "B", "C"} {
		if _, ok := rows[rk(room, day(t, conn, -1))]; ok {
			t.Errorf("room %s: yesterday was written", room)
		}
	}
	if r := rows[rk("A", day(t, conn, -3))]; r.Closed || r.Reason != "availability" {
		t.Errorf("past night changed: %+v", r)
	}
	if r := rows[rk("A", avail0)]; !r.ChangedAt.Equal(old.Truncate(time.Microsecond)) && !within1s(r.ChangedAt, old) {
		t.Errorf("changed_at of a night closed for another reason was rewritten: %v", r.ChangedAt)
	}
	// Every new relay-off row is due for the writer now.
	for k, r := range rows {
		if r.Reason == store.ReasonRelayOff && (r.AppliedClosed != nil || r.Attempts != 0 || r.NextAttemptAt.After(time.Now().Add(time.Minute))) {
			t.Errorf("%s not due: %+v", k, r)
			break
		}
	}
	if n := len(rows); n != 3*windowNights+1 {
		t.Errorf("%d rows; want %d", n, 3*windowNights+1)
	}
	// The other hotel is untouched.
	if n := len(hotelRows(t, conn, other)); n != 0 || !isEnabled(t, conn, other) {
		t.Errorf("other hotel: %d rows, enabled %v; want 0, true", n, isEnabled(t, conn, other))
	}
}

func TestRelayOffWithoutCloseChangesNoRow(t *testing.T) {
	url, conn := migrated(t)
	st := openStore(t, url)
	h := roHotel(t, conn, "1", true, abc...)
	insertReason(t, conn, h, "A", day(t, conn, 2), false, "availability", time.Now().Add(-time.Hour))
	before := hotelRows(t, conn, h)
	setEnabled(t, st, h, false, false)
	if isEnabled(t, conn, h) {
		t.Error("hotel still on")
	}
	after := hotelRows(t, conn, h)
	if len(after) != len(before) || after[rk("A", day(t, conn, 2))] != before[rk("A", day(t, conn, 2))] {
		t.Errorf("rows changed: %v -> %v", before, after)
	}
	// Switching off a hotel that is already off closes nothing, even with close_sale.
	setEnabled(t, st, h, false, true)
	if after2 := hotelRows(t, conn, h); len(after2) != len(before) {
		t.Errorf("second switch-off with close_sale on an off hotel wrote %d rows", len(after2)-len(before))
	}
	if err := st.DisableHotel(ctxT(t), h); err != nil {
		t.Fatal(err)
	}
	if after3 := hotelRows(t, conn, h); len(after3) != len(before) {
		t.Errorf("DisableHotel on an off hotel wrote %d rows", len(after3)-len(before))
	}
}

// spec 4: a hotel that was never on never gets relay-off rows.
func TestNeverLiveHotelGetsNoRelayOffRows(t *testing.T) {
	url, conn := migrated(t)
	st := openStore(t, url)
	bare := admHotel(t, conn, "Bare", "9", "JP9", nil, false) // no credentials: cannot be on
	mapRoom(t, conn, bare, "A", "3")
	ready := roHotel(t, conn, "8", false, [2]string{"A", "3"}) // has credentials, never switched on
	ctx := ctxT(t)
	for _, h := range []int64{bare, ready} {
		setEnabled(t, st, h, false, true)
		setEnabled(t, st, h, false, false)
		if err := st.DisableHotel(ctx, h); err != nil {
			t.Fatal(err)
		}
	}
	if err := st.ExtendRelayOffSale(ctx); err != nil {
		t.Fatal(err)
	}
	if ids, err := st.ReopenRelayOffSale(ctx); err != nil || len(ids) != 0 {
		t.Errorf("ReopenRelayOffSale = %v, %v", ids, err)
	}
	// Availability while off: normal stop sale, no relay-off reason.
	now := time.Now()
	ev := saveEv(t, st, "nl-1", now.Add(-time.Minute))
	apply(t, st, ev, ready, store.EventChanges{At: now.Add(-time.Minute), Avail: []store.EventAvail{{RoomRef: "3", From: day(t, conn, 1), To: day(t, conn, 2), Avail: 0}}})
	ev = saveEv(t, st, "nl-2", now)
	apply(t, st, ev, ready, store.EventChanges{At: now, Avail: []store.EventAvail{{RoomRef: "3", From: day(t, conn, 2), To: day(t, conn, 2), Avail: 4}}})
	if n := len(ssRows(t, conn)); n != 2 {
		t.Errorf("%d stop_sale_days rows; want 2 (availability only)", n)
	}
	rows := hotelRows(t, conn, ready)
	if r := rows[rk("A", day(t, conn, 1))]; !r.Closed || r.Reason != "availability 0" {
		t.Errorf("night 1: %+v", r)
	}
	if r := rows[rk("A", day(t, conn, 2))]; r.Closed || r.Reason != "availability" {
		t.Errorf("night 2 (reopened by availability; not held for a never-live hotel): %+v", r)
	}
	for _, r := range ssRows(t, conn) {
		if r.Reason == store.ReasonRelayOff {
			t.Fatalf("relay-off row for a never-live hotel: %+v", r)
		}
	}
}

// spec 2: the fault path always closes, only if the hotel was on.
func TestDisableHotelClosesSale(t *testing.T) {
	url, conn := migrated(t)
	st := openStore(t, url)
	h := roHotel(t, conn, "1", true, abc...)
	other := roHotel(t, conn, "2", true, [2]string{"A", "3"})
	if err := st.DisableHotel(ctxT(t), h); err != nil {
		t.Fatal(err)
	}
	if isEnabled(t, conn, h) {
		t.Fatal("still on")
	}
	checkWindow(t, conn, h, []string{"A", "B", "C"}, nil)
	if n := len(hotelRows(t, conn, other)); n != 0 {
		t.Errorf("other hotel got %d rows", n)
	}
	if err := st.DisableHotel(ctxT(t), 999999); err != nil {
		t.Errorf("unknown hotel: %v", err)
	}
}

// A hotel without rooms switches off cleanly.
func TestRelayOffHotelWithoutRooms(t *testing.T) {
	url, conn := migrated(t)
	st := openStore(t, url)
	h := roHotel(t, conn, "1", true)
	setEnabled(t, st, h, false, true)
	if isEnabled(t, conn, h) || len(hotelRows(t, conn, h)) != 0 {
		t.Fatal("hotel without rooms: still on or rows written")
	}
	setEnabled(t, st, h, true, false)
	if !isEnabled(t, conn, h) {
		t.Fatal("not on again")
	}
}

// spec 7: a room mapped after a switch-off with close_sale is covered by the
// held-closed window, also when the hotel had no room at the switch-off.
func TestRelayOffRoomMappedLaterOnRoomlessHotel(t *testing.T) {
	url, conn := migrated(t)
	st := openStore(t, url)
	h := roHotel(t, conn, "1", true)
	setEnabled(t, st, h, false, true) // sale is to be closed; there is nothing to close yet
	mapRoom(t, conn, h, "A", "3")
	if err := st.ExtendRelayOffSale(ctxT(t)); err != nil {
		t.Fatal(err)
	}
	checkWindow(t, conn, h, []string{"A"}, nil)
}

// ---- spec 6: switching on ----

func TestRelayOnReopensFromLatestAvailability(t *testing.T) {
	url, conn := migrated(t)
	st := openStore(t, url)
	ctx := ctxT(t)
	h := roHotel(t, conn, "1", true, abc...)
	other := roHotel(t, conn, "2", true, [2]string{"A", "3"})
	old := time.Now().Add(-2 * time.Hour)
	d := func(i int) string { return day(t, conn, i) }
	insertReason(t, conn, h, "A", d(10), true, "source refused BK-9", old) // other reason, no newer availability
	insertReason(t, conn, h, "C", d(11), true, "availability 0", old)      // other reason, no newer availability
	setEnabled(t, st, h, false, true)
	setEnabled(t, st, other, false, true)
	// A past relay-off night (left from a switch-off days ago).
	insertReason(t, conn, h, "A", d(-1), true, store.ReasonRelayOff, old)

	// Availability while held: 0 on nights 0..1 of room 3, 5 on night 2; 0 on night 364 of room 4.
	t1 := time.Now()
	applyAvail(t, st, h, t1, store.EventAvail{RoomRef: "3", From: d(0), To: d(1), Avail: 0},
		store.EventAvail{RoomRef: "3", From: d(2), To: d(2), Avail: 5},
		store.EventAvail{RoomRef: "4", From: d(364), To: d(364), Avail: 0})
	// Later: night 1 of room 3 back to 2 (latest wins), night 0 stays 0.
	applyAvail(t, st, h, t1.Add(time.Second), store.EventAvail{RoomRef: "3", From: d(1), To: d(1), Avail: 2})

	// Held: nothing reopened, availability stored.
	checkWindow(t, conn, h, []string{"A", "B", "C"}, map[string]want{
		rk("A", d(10)): {true, "source refused BK-9"},
		rk("C", d(11)): {true, "availability 0"},
	})
	var nAvail int
	if err := conn.QueryRow(ctx, `SELECT count(*) FROM channel_manager.ari_avail WHERE hotel_id = $1`, h).Scan(&nAvail); err != nil || nAvail != 4 {
		t.Errorf("ari_avail rows = %d (%v); want 4", nAvail, err)
	}

	setEnabled(t, st, h, true, false)

	rows := hotelRows(t, conn, h)
	exp := map[string]want{
		rk("A", d(0)):   {true, "availability 0"},
		rk("B", d(0)):   {true, "availability 0"},
		rk("C", d(0)):   {false, store.ReasonRelayOn},
		rk("A", d(1)):   {false, store.ReasonRelayOn},
		rk("B", d(1)):   {false, store.ReasonRelayOn},
		rk("A", d(2)):   {false, store.ReasonRelayOn},
		rk("A", d(10)):  {true, "source refused BK-9"},
		rk("C", d(11)):  {true, "availability 0"},
		rk("C", d(364)): {true, "availability 0"},
		rk("A", d(364)): {false, store.ReasonRelayOn},
		rk("A", d(-1)):  {true, store.ReasonRelayOff}, // past nights are left alone
	}
	for k, w := range exp {
		if r, ok := rows[k]; !ok || r.Closed != w.closed || r.Reason != w.reason {
			t.Errorf("%s = %+v (found %v); want closed %v reason %q", k, r, ok, w.closed, w.reason)
		}
	}
	for k, r := range rows {
		if _, listed := exp[k]; listed {
			continue
		}
		if r.Closed || r.Reason != store.ReasonRelayOn {
			t.Errorf("%s = closed %v reason %q; want reopened as %q", k, r.Closed, r.Reason, store.ReasonRelayOn)
			break
		}
	}
	// The night that stays closed for availability 0 takes the availability's time,
	// so a newer positive availability reopens it as usual.
	if r := rows[rk("A", d(0))]; !within1s(r.ChangedAt, t1) {
		t.Errorf("changed_at of A/%s = %v; want the availability time %v", d(0), r.ChangedAt, t1)
	}
	applyAvail(t, st, h, t1.Add(2*time.Second), store.EventAvail{RoomRef: "3", From: d(0), To: d(0), Avail: 1})
	if r := hotelRows(t, conn, h)[rk("A", d(0))]; r.Closed {
		t.Errorf("A/%s not reopened by newer availability after the switch-on: %+v", d(0), r)
	}
	// The other hotel stays held.
	c, _ := countRelayOff(hotelRows(t, conn, other))
	if c != windowNights {
		t.Errorf("other hotel: %d relay-off closed nights; want %d", c, windowNights)
	}
	// Switching on again changes nothing.
	before := hotelRows(t, conn, h)
	setEnabled(t, st, h, true, false)
	after := hotelRows(t, conn, h)
	for k, r := range before {
		if after[k].Closed != r.Closed || after[k].Reason != r.Reason {
			t.Errorf("second switch-on changed %s", k)
			break
		}
	}
}

// spec 5: while held, positive availability newer than a night closed for
// another reason does not reopen it; on switch-on the latest availability decides.
func TestHeldSaleAvailabilityNeverReopens(t *testing.T) {
	url, conn := migrated(t)
	st := openStore(t, url)
	h := roHotel(t, conn, "1", true, abc...)
	d := func(i int) string { return day(t, conn, i) }
	t0 := time.Now().Add(-time.Hour)
	applyAvail(t, st, h, t0, store.EventAvail{RoomRef: "3", From: d(3), To: d(4), Avail: 0}) // closes A,B nights 3,4 (availability 0)
	setEnabled(t, st, h, false, true)
	// Newer positive availability for every night of the window and one beyond it.
	applyAvail(t, st, h, time.Now(), store.EventAvail{RoomRef: "3", From: d(0), To: d(400), Avail: 7},
		store.EventAvail{RoomRef: "4", From: d(0), To: d(400), Avail: 7})
	for k, r := range hotelRows(t, conn, h) {
		if !r.Closed {
			t.Errorf("%s reopened while the sale is held closed: %+v", k, r)
		}
	}
	setEnabled(t, st, h, true, false)
	for k, r := range hotelRows(t, conn, h) {
		if r.Closed {
			t.Errorf("%s still closed after switch-on with availability 7: %+v", k, r)
		}
	}
}

// Switched off without close_sale: availability behaves as before.
func TestNotHeldAvailabilityReopens(t *testing.T) {
	url, conn := migrated(t)
	st := openStore(t, url)
	h := roHotel(t, conn, "1", true, abc...)
	d := func(i int) string { return day(t, conn, i) }
	setEnabled(t, st, h, false, false)
	applyAvail(t, st, h, time.Now().Add(-time.Minute), store.EventAvail{RoomRef: "3", From: d(1), To: d(1), Avail: 0})
	applyAvail(t, st, h, time.Now(), store.EventAvail{RoomRef: "3", From: d(1), To: d(1), Avail: 1})
	for k, r := range hotelRows(t, conn, h) {
		if r.Closed || r.Reason != "availability" {
			t.Errorf("%s = %+v; want reopened by availability", k, r)
		}
	}
}

// ---- spec 6, loop path; spec 7, extension ----

func TestReopenRelayOffSaleAfterSQLSwitchOn(t *testing.T) {
	url, conn := migrated(t)
	st := openStore(t, url)
	ctx := ctxT(t)
	h := roHotel(t, conn, "1", true, abc...)
	other := roHotel(t, conn, "2", true, [2]string{"A", "3"})
	setEnabled(t, st, h, false, true)
	setEnabled(t, st, other, false, true)
	if err := st.OpenIncident(ctx, store.Incident{Kind: store.KindRelayOffWaiting, Priority: "high", HotelID: h, Detail: "x"}); err != nil {
		t.Fatal(err)
	}
	if ids, err := st.ReopenRelayOffSale(ctx); err != nil || len(ids) != 0 {
		t.Fatalf("while off: %v %v", ids, err)
	}
	exec(t, conn, `UPDATE channel_manager.hotels SET enabled = true WHERE id = $1`, h)
	ids, err := st.ReopenRelayOffSale(ctx)
	if err != nil || len(ids) != 1 || ids[0] != h {
		t.Fatalf("ReopenRelayOffSale = %v, %v; want [%d]", ids, err, h)
	}
	if c, _ := countRelayOff(hotelRows(t, conn, h)); c != 0 {
		t.Errorf("%d relay-off nights still closed", c)
	}
	if c, _ := countRelayOff(hotelRows(t, conn, other)); c != windowNights {
		t.Errorf("other hotel: %d closed; want %d", c, windowNights)
	}
	var open int
	if err := conn.QueryRow(ctx, `SELECT count(*) FROM channel_manager.incidents WHERE kind = $1 AND resolved_at IS NULL AND hotel_id = $2`,
		store.KindRelayOffWaiting, h).Scan(&open); err != nil || open != 0 {
		t.Errorf("open relay_off_waiting = %d (%v); want 0", open, err)
	}
	if ids, err := st.ReopenRelayOffSale(ctx); err != nil || len(ids) != 0 {
		t.Errorf("second call = %v, %v; want none", ids, err)
	}
}

func TestExtendRelayOffSaleAsDaysPass(t *testing.T) {
	url, conn := migrated(t)
	st := openStore(t, url)
	ctx := ctxT(t)
	h := roHotel(t, conn, "1", true, [2]string{"A", "3"})
	notHeld := roHotel(t, conn, "2", true, [2]string{"A", "3"})
	setEnabled(t, st, h, false, true)
	setEnabled(t, st, notHeld, false, false)
	// Pretend the switch-off was 3 days ago: shift the window back.
	shiftBack3(t, conn, h)
	// Someone reopened one night on purpose.
	exec(t, conn, `UPDATE channel_manager.stop_sale_days SET closed = false, reason = 'manual' WHERE hotel_id = $1 AND night = current_date + 100`, h)
	// A room mapped after the switch-off.
	mapRoom(t, conn, h, "N", "4")
	mapRoom(t, conn, notHeld, "N", "4")

	if err := st.ExtendRelayOffSale(ctx); err != nil {
		t.Fatal(err)
	}
	checkWindowExtended := map[string]want{rk("A", day(t, conn, 100)): {false, "manual"}}
	checkWindow(t, conn, h, []string{"A", "N"}, checkWindowExtended)
	rows := hotelRows(t, conn, h)
	for i := -3; i < 0; i++ {
		if r, ok := rows[rk("A", day(t, conn, i))]; !ok || !r.Closed || r.Reason != store.ReasonRelayOff {
			t.Errorf("past night %d: %+v %v; want left closed", i, r, ok)
		}
		if _, ok := rows[rk("N", day(t, conn, i))]; ok {
			t.Errorf("past night %d written for the new room", i)
		}
	}
	if n := len(hotelRows(t, conn, notHeld)); n != 0 {
		t.Errorf("not-held hotel got %d rows", n)
	}
	// Idempotent.
	before := len(rows)
	if err := st.ExtendRelayOffSale(ctx); err != nil {
		t.Fatal(err)
	}
	if after := len(hotelRows(t, conn, h)); after != before {
		t.Errorf("second extension: %d -> %d rows", before, after)
	}
	// An enabled hotel is never extended.
	setEnabled(t, st, h, true, false)
	exec(t, conn, `DELETE FROM channel_manager.stop_sale_days WHERE hotel_id = $1 AND night > current_date + 300`, h)
	n1 := len(hotelRows(t, conn, h))
	if err := st.ExtendRelayOffSale(ctx); err != nil {
		t.Fatal(err)
	}
	if n2 := len(hotelRows(t, conn, h)); n2 != n1 {
		t.Errorf("enabled hotel extended: %d -> %d", n1, n2)
	}
}

// spec 7: a night that enters the window while the hotel stays off is closed,
// even when it already has an open row from availability (reopened before the
// switch-off; nobody reopened it on purpose while the sale is held closed).
func TestExtendClosesNightReopenedByAvailabilityBeforeSwitchOff(t *testing.T) {
	url, conn := migrated(t)
	st := openStore(t, url)
	h := roHotel(t, conn, "1", true, [2]string{"A", "3"})
	far := day(t, conn, 366) // beyond the window at the switch-off
	applyAvail(t, st, h, time.Now().Add(-2*time.Hour), store.EventAvail{RoomRef: "3", From: far, To: far, Avail: 0})
	applyAvail(t, st, h, time.Now().Add(-time.Hour), store.EventAvail{RoomRef: "3", From: far, To: far, Avail: 4})
	if r := hotelRows(t, conn, h)[rk("A", far)]; r.Closed || r.Reason != "availability" {
		t.Fatalf("setup: %+v", r)
	}
	setEnabled(t, st, h, false, true)
	// Three days pass: shift every row back, so the far night is now today+363.
	shiftBack3(t, conn, h)
	if err := st.ExtendRelayOffSale(ctxT(t)); err != nil {
		t.Fatal(err)
	}
	checkWindow(t, conn, h, []string{"A"}, nil)
}

// ---- spec 8: incidents ----

func TestRelayOffIncidents(t *testing.T) {
	url, conn := migrated(t)
	st := openStore(t, url)
	ctx := ctxT(t)
	off := roHotel(t, conn, "1", true, abc...)
	never := admHotel(t, conn, "Never", "2", "JP2", nil, false)
	on := roHotel(t, conn, "3", true, abc...)
	setEnabled(t, st, off, false, true)
	for i := 1; i <= 3; i++ {
		insertRoom(t, conn, fmt.Sprintf("OFF%d", i), 1, off, roomJSON, "active")
		insertRoom(t, conn, fmt.Sprintf("NEV%d", i), 1, never, roomJSON, "active")
		insertRoom(t, conn, fmt.Sprintf("ON%d", i), 1, on, roomJSON, "active")
	}
	type inc struct {
		hotel    int64
		priority string
		count    int
		detail   string
	}
	open := func() map[int64]inc {
		t.Helper()
		rows, err := conn.Query(ctx, `SELECT hotel_id, priority, count, detail FROM channel_manager.incidents
			WHERE kind = $1 AND resolved_at IS NULL`, store.KindRelayOffWaiting)
		if err != nil {
			t.Fatal(err)
		}
		defer rows.Close()
		out := map[int64]inc{}
		for rows.Next() {
			var i inc
			if err := rows.Scan(&i.hotel, &i.priority, &i.count, &i.detail); err != nil {
				t.Fatal(err)
			}
			if _, dup := out[i.hotel]; dup {
				t.Errorf("two open incidents for hotel %d", i.hotel)
			}
			out[i.hotel] = i
		}
		return out
	}
	for i := 0; i < 3; i++ {
		if err := st.RelayOffIncidents(ctx); err != nil {
			t.Fatal(err)
		}
	}
	got := open()
	if len(got) != 2 || got[off].priority != "high" || got[never].priority != "high" || got[off].count != 1 {
		t.Fatalf("open incidents = %+v; want one high for hotels %d and %d, count 1", got, off, never)
	}
	if _, ok := got[on]; ok {
		t.Error("incident for an enabled hotel")
	}
	var total int
	if err := conn.QueryRow(ctx, `SELECT count(*) FROM channel_manager.incidents`).Scan(&total); err != nil || total != 2 {
		t.Errorf("%d incidents in all; want 2 (none per room)", total)
	}
	// A fourth room updates the same incident.
	insertRoom(t, conn, "OFF4", 1, off, roomJSON, "active")
	if err := st.RelayOffIncidents(ctx); err != nil {
		t.Fatal(err)
	}
	if g := open(); len(g) != 2 || g[off].detail == got[off].detail {
		t.Errorf("incident after a fourth room = %+v", g[off])
	}
	// Switching on resolves it; the never-live hotel's stays.
	setEnabled(t, st, off, true, false)
	if g := open(); len(g) != 1 || g[never].hotel != never {
		t.Errorf("after switch-on: %+v; want only hotel %d", g, never)
	}
	// SQL switch-on resolved by the loop.
	exec(t, conn, `UPDATE channel_manager.hotels SET source_credentials_enc = '\x01', enabled = true WHERE id = $1`, never)
	if err := st.RelayOffIncidents(ctx); err != nil {
		t.Fatal(err)
	}
	if g := open(); len(g) != 0 {
		t.Errorf("after SQL switch-on: %+v; want none", g)
	}
}

// ---- spec 9: concurrency ----

// Concurrent switches, fault switch-offs and loop passes on two hotels never
// leave a mixed state.
func TestRelayOffConcurrentSwitches(t *testing.T) {
	url, conn := migrated(t)
	st := openStore(t, url)
	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Minute)
	defer cancel()
	h1 := roHotel(t, conn, "1", true, abc...)
	h2 := roHotel(t, conn, "2", true, abc...)
	var wg sync.WaitGroup
	errs := make(chan error, 1000)
	for g := 0; g < 8; g++ {
		wg.Add(1)
		go func(g int) {
			defer wg.Done()
			for i := 0; i < 6; i++ {
				h := h1
				if (g+i)%2 == 0 {
					h = h2
				}
				var err error
				switch (g*7 + i) % 5 {
				case 0:
					err = st.SetHotelEnabled(ctx, h, false, true)
				case 1:
					err = st.SetHotelEnabled(ctx, h, true, false)
				case 2:
					err = st.DisableHotel(ctx, h)
				case 3:
					err = st.ExtendRelayOffSale(ctx)
				case 4:
					_, err = st.ReopenRelayOffSale(ctx)
				}
				if err != nil {
					errs <- err
				}
			}
		}(g)
	}
	wg.Wait()
	close(errs)
	for err := range errs {
		t.Errorf("concurrent call: %v", err)
	}
	for _, h := range []int64{h1, h2} {
		c, _ := countRelayOffFrom(t, conn, h)
		if isEnabled(t, conn, h) {
			if c != 0 {
				t.Errorf("hotel %d on with %d relay-off nights closed", h, c)
			}
		} else if c != 0 {
			checkWindow(t, conn, h, []string{"A", "B", "C"}, nil)
		}
	}
}

func countRelayOffFrom(t *testing.T, conn *pgx.Conn, h int64) (int, error) {
	t.Helper()
	var n int
	err := conn.QueryRow(ctxT(t), `SELECT count(*) FROM channel_manager.stop_sale_days
		WHERE hotel_id = $1 AND reason = $2 AND closed AND night >= current_date`, h, store.ReasonRelayOff).Scan(&n)
	if err != nil {
		t.Fatal(err)
	}
	return n, nil
}

// shiftBack3 moves every row of hotel $1 three nights back, as if the
// switch-off had been three days ago (in two steps to keep the key unique).
func shiftBack3(t *testing.T, conn *pgx.Conn, h int64) {
	t.Helper()
	exec(t, conn, `UPDATE channel_manager.stop_sale_days SET night = night - 10000 WHERE hotel_id = $1`, h)
	exec(t, conn, `UPDATE channel_manager.stop_sale_days SET night = night + 9997 WHERE hotel_id = $1`, h)
}

// waitLockWaiters waits until n backends wait on a lock.
func waitLockWaiters(t *testing.T, conn *pgx.Conn, n int) {
	t.Helper()
	deadline := time.Now().Add(10 * time.Second)
	for time.Now().Before(deadline) {
		var got int
		if err := conn.QueryRow(ctxT(t), `SELECT count(*) FROM pg_stat_activity WHERE wait_event_type = 'Lock' AND datname = current_database()`).Scan(&got); err != nil {
			t.Fatal(err)
		}
		if got >= n {
			return
		}
		time.Sleep(10 * time.Millisecond)
	}
	t.Fatalf("fewer than %d backends wait on a lock", n)
}

// spec 5 and 9: an availability event applied while a switch-off with
// close_sale is committing must not reopen any night of the now held sale.
// The switch-off is made to wait on a stop_sale_days row lock held by the
// test, the event then waits on the hotel row, and the test lets both go.
func TestEventDuringSwitchOffDoesNotReopen(t *testing.T) {
	url, conn := migrated(t)
	st := openStore(t, url)
	ctx, cancel := context.WithTimeout(context.Background(), time.Minute)
	defer cancel()
	h := roHotel(t, conn, "1", true, [2]string{"A", "3"})
	d := func(i int) string { return day(t, conn, i) }
	// One existing open row inside the window, so the switch-off's insert
	// meets a row the test can lock.
	insertReason(t, conn, h, "A", d(30), false, "availability", time.Now().Add(-time.Hour))

	lockConn, err := pgx.Connect(ctx, url)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = lockConn.Close(context.Background()) }()
	tx, err := lockConn.Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := tx.Exec(ctx, `SELECT 1 FROM channel_manager.stop_sale_days WHERE hotel_id = $1 AND night = $2::date FOR UPDATE`, h, d(30)); err != nil {
		t.Fatal(err)
	}
	switchDone := make(chan error, 1)
	go func() { switchDone <- st.SetHotelEnabled(ctx, h, false, true) }()
	waitLockWaiters(t, conn, 1)
	// The event happens after the switch-off started.
	var at time.Time
	if err := conn.QueryRow(ctx, `SELECT clock_timestamp()`).Scan(&at); err != nil {
		t.Fatal(err)
	}
	ev := saveEv(t, st, "race-1", at)
	from, to := d(0), d(20)
	eventDone := make(chan error, 1)
	go func() {
		eventDone <- st.ApplyEvent(ctx, ev, h, store.EventChanges{At: at, Avail: []store.EventAvail{{RoomRef: "3", From: from, To: to, Avail: 5}}})
	}()
	waitLockWaiters(t, conn, 2)
	if err := tx.Commit(ctx); err != nil {
		t.Fatal(err)
	}
	if err := <-switchDone; err != nil {
		t.Fatalf("SetHotelEnabled: %v", err)
	}
	if err := <-eventDone; err != nil {
		t.Fatalf("ApplyEvent: %v", err)
	}
	if isEnabled(t, conn, h) {
		t.Fatal("hotel still on")
	}
	var nAvail int
	if err := conn.QueryRow(ctx, `SELECT count(*) FROM channel_manager.ari_avail WHERE hotel_id = $1`, h).Scan(&nAvail); err != nil || nAvail != 21 {
		t.Errorf("ari_avail rows %d (%v); want 21", nAvail, err)
	}
	checkWindow(t, conn, h, []string{"A"}, nil)
}

// The same with the fault switch-off.
func TestEventDuringFaultSwitchOffDoesNotReopen(t *testing.T) {
	url, conn := migrated(t)
	st := openStore(t, url)
	ctx, cancel := context.WithTimeout(context.Background(), time.Minute)
	defer cancel()
	h := roHotel(t, conn, "1", true, [2]string{"A", "3"})
	d := func(i int) string { return day(t, conn, i) }
	insertReason(t, conn, h, "A", d(30), false, "availability", time.Now().Add(-time.Hour))
	lockConn, err := pgx.Connect(ctx, url)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = lockConn.Close(context.Background()) }()
	tx, err := lockConn.Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := tx.Exec(ctx, `SELECT 1 FROM channel_manager.stop_sale_days WHERE hotel_id = $1 AND night = $2::date FOR UPDATE`, h, d(30)); err != nil {
		t.Fatal(err)
	}
	switchDone := make(chan error, 1)
	go func() { switchDone <- st.DisableHotel(ctx, h) }()
	waitLockWaiters(t, conn, 1)
	var at time.Time
	if err := conn.QueryRow(ctx, `SELECT clock_timestamp()`).Scan(&at); err != nil {
		t.Fatal(err)
	}
	ev := saveEv(t, st, "race-2", at)
	from, to := d(0), d(20)
	eventDone := make(chan error, 1)
	go func() {
		eventDone <- st.ApplyEvent(ctx, ev, h, store.EventChanges{At: at, Avail: []store.EventAvail{{RoomRef: "3", From: from, To: to, Avail: 5}}})
	}()
	waitLockWaiters(t, conn, 2)
	if err := tx.Commit(ctx); err != nil {
		t.Fatal(err)
	}
	if err := <-switchDone; err != nil {
		t.Fatalf("DisableHotel: %v", err)
	}
	if err := <-eventDone; err != nil {
		t.Fatalf("ApplyEvent: %v", err)
	}
	checkWindow(t, conn, h, []string{"A"}, nil)
}

// A failing statement in the middle of a switch leaves nothing behind.
func TestSwitchOffIsAtomic(t *testing.T) {
	url, conn := migrated(t)
	st := openStore(t, url)
	h := roHotel(t, conn, "1", true, abc...)
	// Make the relay-off insert fail on one night only.
	exec(t, conn, `ALTER TABLE channel_manager.stop_sale_days ADD CONSTRAINT t_fail CHECK (NOT (target_room_code = 'C' AND night = current_date + 200))`)
	err := st.SetHotelEnabled(ctxT(t), h, false, true)
	if err == nil {
		t.Fatal("SetHotelEnabled succeeded despite the failing insert")
	}
	if errors.Is(err, store.ErrNotFound) {
		t.Fatal(err)
	}
	if !isEnabled(t, conn, h) || len(hotelRows(t, conn, h)) != 0 {
		t.Errorf("partial switch-off: enabled %v, %d rows", isEnabled(t, conn, h), len(hotelRows(t, conn, h)))
	}
	if err := st.DisableHotel(ctxT(t), h); err == nil {
		t.Fatal("DisableHotel succeeded despite the failing insert")
	}
	if !isEnabled(t, conn, h) || len(hotelRows(t, conn, h)) != 0 {
		t.Errorf("partial fault switch-off: enabled %v, %d rows", isEnabled(t, conn, h), len(hotelRows(t, conn, h)))
	}
}

// spec 6: an overbooking refusal recorded while the sale is held closed (a
// relay job that was already running when the hotel was switched off) still
// holds its night closed after the switch-on.
func TestOverbookingWhileHeldStaysClosedAfterSwitchOn(t *testing.T) {
	url, conn := migrated(t)
	st := openStore(t, url)
	h := roHotel(t, conn, "1", true, abc...)
	setEnabled(t, st, h, false, true)
	night := day(t, conn, 3)
	if err := st.CloseNights(ctxT(t), h, "3", []string{night}, "source refused BK-7"); err != nil {
		t.Fatal(err)
	}
	setEnabled(t, st, h, true, false)
	rows := hotelRows(t, conn, h)
	for _, room := range []string{"A", "B"} {
		if r := rows[rk(room, night)]; !r.Closed {
			t.Errorf("%s/%s refused for overbooking while held was reopened by the switch-on: %+v", room, night, r)
		}
	}
}
