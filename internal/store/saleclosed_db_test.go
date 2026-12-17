//go:build dbtest

package store_test

import (
	"reflect"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/arabiabeds/channel-manager/internal/store"
)

// Tests of hotels.sale_closed (the single source of truth for "the sale is
// held closed because the relay was switched off with close") and of the
// no-unnecessary-Open rule (applied_closed / attempts on never-written rows).

func saleClosed(t *testing.T, conn *pgx.Conn, id int64) bool {
	t.Helper()
	var b bool
	if err := conn.QueryRow(ctxT(t), "SELECT sale_closed FROM channel_manager.hotels WHERE id = $1", id).Scan(&b); err != nil {
		t.Fatal(err)
	}
	return b
}

func wantSaleClosed(t *testing.T, conn *pgx.Conn, id int64, want bool, step string) {
	t.Helper()
	if got := saleClosed(t, conn, id); got != want {
		t.Errorf("%s: sale_closed = %v; want %v", step, got, want)
	}
}

// adminSaleClosed returns sale_closed as reported by the three admin read models.
func adminSaleClosed(t *testing.T, st *store.Store, id int64) (list, detail, stopSale bool) {
	t.Helper()
	ctx := ctxT(t)
	hs, err := st.AdminHotels(ctx)
	if err != nil {
		t.Fatal(err)
	}
	for _, h := range hs {
		if h.ID == id {
			list = h.SaleClosed
		}
	}
	d, err := st.AdminHotel(ctx, id)
	if err != nil {
		t.Fatal(err)
	}
	ss, err := st.AdminStopSaleHotels(ctx)
	if err != nil {
		t.Fatal(err)
	}
	for _, h := range ss {
		if h.HotelID == id {
			stopSale = h.SaleClosed
		}
	}
	return list, d.SaleClosed, stopSale
}

func wantAdminSaleClosed(t *testing.T, st *store.Store, id int64, want bool, step string) {
	t.Helper()
	l, d, s := adminSaleClosed(t, st, id)
	if l != want || d != want || s != want {
		t.Errorf("%s: admin sale_closed list/detail/stop-sale = %v/%v/%v; want %v", step, l, d, s, want)
	}
}

func TestSaleClosedDefaultsFalse(t *testing.T) {
	_, conn := migrated(t)
	h := roHotel(t, conn, "1", true, abc...)
	off := admHotel(t, conn, "Off", "2", "JP2", nil, false)
	wantSaleClosed(t, conn, h, false, "new enabled hotel")
	wantSaleClosed(t, conn, off, false, "new disabled hotel")
	_, err := conn.Exec(ctxT(t), "UPDATE channel_manager.hotels SET sale_closed = NULL WHERE id = $1", h)
	wantCode(t, "sale_closed NULL", err, "23502")
}

// Manual switch-off with close_sale sets it in the same call; switch-on
// through the admin API clears it. The admin read models report it.
func TestSaleClosedManualCycle(t *testing.T) {
	url, conn := migrated(t)
	st := openStore(t, url)
	h := roHotel(t, conn, "1", true, abc...)
	other := roHotel(t, conn, "2", true, abc...)

	setEnabled(t, st, h, false, true)
	wantSaleClosed(t, conn, h, true, "after switch-off with close_sale")
	wantAdminSaleClosed(t, st, h, true, "after switch-off with close_sale")
	wantSaleClosed(t, conn, other, false, "other hotel")
	wantAdminSaleClosed(t, st, other, false, "other hotel")

	setEnabled(t, st, h, true, false)
	wantSaleClosed(t, conn, h, false, "after switch-on")
	wantAdminSaleClosed(t, st, h, false, "after switch-on")
	if c := countRelayOffFromNoErr(t, conn, h); c != 0 {
		t.Errorf("%d relay-off nights still closed after switch-on", c)
	}
}

func countRelayOffFromNoErr(t *testing.T, conn *pgx.Conn, h int64) int {
	t.Helper()
	n, _ := countRelayOffFrom(t, conn, h)
	return n
}

// close_sale:false leaves it false, and the sale is then not held: no
// extension, and availability reopens as usual.
func TestSaleClosedFalseWithoutClose(t *testing.T) {
	url, conn := migrated(t)
	st := openStore(t, url)
	h := roHotel(t, conn, "1", true, abc...)
	setEnabled(t, st, h, false, false)
	wantSaleClosed(t, conn, h, false, "after switch-off without close")
	wantAdminSaleClosed(t, st, h, false, "after switch-off without close")
	if err := st.ExtendRelayOffSale(ctxT(t)); err != nil {
		t.Fatal(err)
	}
	if n := len(hotelRows(t, conn, h)); n != 0 {
		t.Errorf("extension wrote %d rows for a hotel switched off without close", n)
	}
	// A second switch-off, now with close_sale, of a hotel already off does not set it.
	setEnabled(t, st, h, false, true)
	wantSaleClosed(t, conn, h, false, "second switch-off with close of an off hotel")
	if err := st.DisableHotel(ctxT(t), h); err != nil {
		t.Fatal(err)
	}
	wantSaleClosed(t, conn, h, false, "DisableHotel of an off hotel")
}

// A switch-off without close of a hotel whose sale is already held closed
// does not release the hold.
func TestSaleClosedSurvivesSecondSwitchOffWithoutClose(t *testing.T) {
	url, conn := migrated(t)
	st := openStore(t, url)
	h := roHotel(t, conn, "1", true, abc...)
	setEnabled(t, st, h, false, true)
	setEnabled(t, st, h, false, false)
	wantSaleClosed(t, conn, h, true, "after a second switch-off without close")
	checkWindow(t, conn, h, []string{"A", "B", "C"}, nil)
}

// The automatic switch-off after a hotel fault sets it.
func TestSaleClosedAutomaticSwitchOff(t *testing.T) {
	url, conn := migrated(t)
	st := openStore(t, url)
	h := roHotel(t, conn, "1", true, abc...)
	if err := st.DisableHotel(ctxT(t), h); err != nil {
		t.Fatal(err)
	}
	wantSaleClosed(t, conn, h, true, "after DisableHotel")
	wantAdminSaleClosed(t, st, h, true, "after DisableHotel")
	setEnabled(t, st, h, true, false)
	wantSaleClosed(t, conn, h, false, "after switch-on")
}

// A hotel without mapped rooms is marked too, at both switch-off paths; rooms
// mapped later are closed by the extension, and the switch-on reopens them.
func TestSaleClosedRoomlessHotel(t *testing.T) {
	for _, path := range []string{"manual", "fault"} {
		t.Run(path, func(t *testing.T) {
			url, conn := migrated(t)
			st := openStore(t, url)
			h := roHotel(t, conn, "1", true)
			if path == "manual" {
				setEnabled(t, st, h, false, true)
			} else if err := st.DisableHotel(ctxT(t), h); err != nil {
				t.Fatal(err)
			}
			wantSaleClosed(t, conn, h, true, "roomless hotel after switch-off")
			wantAdminSaleClosed(t, st, h, true, "roomless hotel after switch-off")
			if n := len(hotelRows(t, conn, h)); n != 0 {
				t.Fatalf("%d rows for a roomless hotel", n)
			}
			mapRoom(t, conn, h, "A", "3")
			if err := st.ExtendRelayOffSale(ctxT(t)); err != nil {
				t.Fatal(err)
			}
			checkWindow(t, conn, h, []string{"A"}, nil)
			setEnabled(t, st, h, true, false)
			wantSaleClosed(t, conn, h, false, "after switch-on")
			for k, r := range hotelRows(t, conn, h) {
				if r.Closed {
					t.Errorf("%s still closed after switch-on: %+v", k, r)
					break
				}
			}
		})
	}
}

// Availability on a room mapped after the switch-off of a roomless hotel is
// held too, before the extension ever ran: the column decides, not the
// presence of relay-off rows.
func TestSaleClosedHoldsAvailabilityOnRoomMappedLater(t *testing.T) {
	url, conn := migrated(t)
	st := openStore(t, url)
	h := roHotel(t, conn, "1", true)
	setEnabled(t, st, h, false, true)
	mapRoom(t, conn, h, "A", "3")
	d := func(i int) string { return day(t, conn, i) }
	t0 := time.Now().Add(-time.Minute)
	applyAvail(t, st, h, t0, store.EventAvail{RoomRef: "3", From: d(5), To: d(5), Avail: 0})
	applyAvail(t, st, h, t0.Add(time.Second), store.EventAvail{RoomRef: "3", From: d(5), To: d(5), Avail: 4})
	if r := hotelRows(t, conn, h)[rk("A", d(5))]; !r.Closed {
		t.Errorf("night reopened by availability while the sale is held closed: %+v", r)
	}
	setEnabled(t, st, h, true, false)
	if r := hotelRows(t, conn, h)[rk("A", d(5))]; r.Closed {
		t.Errorf("night still closed after switch-on with latest availability 4: %+v", r)
	}
}

// A hotel off with sale_closed false (switched off without close) but with
// leftover relay-off rows is not held: availability reopens them.
func TestNotHeldWhenColumnFalseDespiteRelayOffRows(t *testing.T) {
	url, conn := migrated(t)
	st := openStore(t, url)
	h := roHotel(t, conn, "1", true, abc...)
	setEnabled(t, st, h, false, false)
	d := func(i int) string { return day(t, conn, i) }
	insertReason(t, conn, h, "A", d(3), true, store.ReasonRelayOff, time.Now().Add(-time.Hour))
	applyAvail(t, st, h, time.Now(), store.EventAvail{RoomRef: "3", From: d(3), To: d(3), Avail: 2})
	if r := hotelRows(t, conn, h)[rk("A", d(3))]; r.Closed {
		t.Errorf("not held (sale_closed false) yet availability did not reopen: %+v", r)
	}
}

// Switch-on by SQL: both enabled and sale_closed are true until the watcher
// (ReopenRelayOffSale) clears it. Meanwhile the hotel is not held: no
// extension. The watcher reports the hotel once.
func TestSaleClosedSQLSwitchOnThenWatcher(t *testing.T) {
	url, conn := migrated(t)
	st := openStore(t, url)
	ctx := ctxT(t)
	h := roHotel(t, conn, "1", true, [2]string{"A", "3"})
	setEnabled(t, st, h, false, true)
	exec(t, conn, `UPDATE channel_manager.hotels SET enabled = true WHERE id = $1`, h)
	wantSaleClosed(t, conn, h, true, "after SQL switch-on, before the watcher")
	mapRoom(t, conn, h, "N", "4")
	if err := st.ExtendRelayOffSale(ctx); err != nil {
		t.Fatal(err)
	}
	for k := range hotelRows(t, conn, h) {
		if k[:2] == "N/" {
			t.Fatalf("extension closed a new room of a hotel switched on by SQL: %s", k)
		}
	}
	ids, err := st.ReopenRelayOffSale(ctx)
	if err != nil || len(ids) != 1 || ids[0] != h {
		t.Fatalf("ReopenRelayOffSale = %v, %v; want [%d]", ids, err, h)
	}
	wantSaleClosed(t, conn, h, false, "after the watcher")
	wantAdminSaleClosed(t, st, h, false, "after the watcher")
	if c := countRelayOffFromNoErr(t, conn, h); c != 0 {
		t.Errorf("%d relay-off nights still closed", c)
	}
	if ids, err := st.ReopenRelayOffSale(ctx); err != nil || len(ids) != 0 {
		t.Errorf("second watcher pass = %v, %v; want none", ids, err)
	}
}

// A switch-off by SQL leaves Juniper alone and the column false; the watcher
// and the extension do nothing for it.
func TestSaleClosedSQLSwitchOff(t *testing.T) {
	url, conn := migrated(t)
	st := openStore(t, url)
	h := roHotel(t, conn, "1", true, abc...)
	exec(t, conn, `UPDATE channel_manager.hotels SET enabled = false WHERE id = $1`, h)
	if err := st.ExtendRelayOffSale(ctxT(t)); err != nil {
		t.Fatal(err)
	}
	if ids, err := st.ReopenRelayOffSale(ctxT(t)); err != nil || len(ids) != 0 {
		t.Errorf("ReopenRelayOffSale = %v, %v", ids, err)
	}
	wantSaleClosed(t, conn, h, false, "after SQL switch-off")
	if n := len(hotelRows(t, conn, h)); n != 0 {
		t.Errorf("%d rows after a SQL switch-off", n)
	}
}

// A switch-on refused for missing credentials changes nothing: the sale stays
// held closed.
func TestSaleClosedKeptWhenSwitchOnRefused(t *testing.T) {
	url, conn := migrated(t)
	st := openStore(t, url)
	h := roHotel(t, conn, "1", true, abc...)
	setEnabled(t, st, h, false, true)
	exec(t, conn, `UPDATE channel_manager.hotels SET source_credentials_enc = NULL WHERE id = $1`, h)
	if err := st.SetHotelEnabled(ctxT(t), h, true, false); err != store.ErrNoCredentials {
		t.Fatalf("SetHotelEnabled = %v; want ErrNoCredentials", err)
	}
	wantSaleClosed(t, conn, h, true, "after a refused switch-on")
	checkWindow(t, conn, h, []string{"A", "B", "C"}, nil)
}

// ---- no unnecessary Open ----

func TestDueStopSalesNeverWritten(t *testing.T) {
	url, conn := migrated(t)
	st := openStore(t, url)
	h := insertHotel(t, conn, "t-1", "JP1")
	past := -time.Minute
	insertSS(t, conn, h, "A", "2026-09-01", false, nil, 0, past)      // never written, no attempt: settle
	insertSS(t, conn, h, "A", "2026-09-02", false, nil, 2, past)      // a Close may have reached Juniper
	insertSS(t, conn, h, "A", "2026-09-03", false, bp(true), 0, past) // written closed
	insertSS(t, conn, h, "A", "2026-09-04", true, nil, 0, past)       // never written, closed
	insertSS(t, conn, h, "A", "2026-09-05", true, bp(false), 0, past) // written open
	got, err := st.DueStopSales(ctxT(t), 100)
	if err != nil {
		t.Fatal(err)
	}
	want := map[string]bool{"2026-09-01": true, "2026-09-02": false, "2026-09-03": false, "2026-09-04": true, "2026-09-05": false}
	if len(got) != len(want) {
		t.Fatalf("%d due rows; want %d: %+v", len(got), len(want), got)
	}
	for _, r := range got {
		if r.NeverWritten != want[r.Night] {
			t.Errorf("%s: NeverWritten = %v; want %v", r.Night, r.NeverWritten, want[r.Night])
		}
	}
}

func TestStopSalesAppliedOpen(t *testing.T) {
	url, conn := migrated(t)
	st := openStore(t, url)
	h := insertHotel(t, conn, "t-1", "JP1")
	past := -time.Minute
	insertSS(t, conn, h, "A", "2026-09-01", false, nil, 0, past)      // settled without a call
	insertSS(t, conn, h, "A", "2026-09-02", false, bp(true), 3, past) // Open written
	insertSS(t, conn, h, "A", "2026-09-03", true, bp(true), 1, past)  // flipped to closed during the Open
	keys := []store.StopSaleKey{{HotelID: h, RoomCode: "A", Night: "2026-09-01"}, {HotelID: h, RoomCode: "A", Night: "2026-09-02"}, {HotelID: h, RoomCode: "A", Night: "2026-09-03"}}
	if err := st.StopSalesApplied(ctxT(t), keys, false); err != nil {
		t.Fatal(err)
	}
	rows := ssRows(t, conn)
	for _, n := range []string{"2026-09-01", "2026-09-02", "2026-09-03"} {
		r := rows[ssKey(h, "A", n)]
		if r.AppliedClosed == nil || *r.AppliedClosed || r.Attempts != 0 {
			t.Errorf("%s: applied %v attempts %d; want false/0", n, r.AppliedClosed, r.Attempts)
		}
	}
	due, err := st.DueStopSales(ctxT(t), 100)
	if err != nil {
		t.Fatal(err)
	}
	if len(due) != 1 || due[0].Night != "2026-09-03" || !due[0].Closed || due[0].NeverWritten {
		t.Errorf("due = %+v; want only 2026-09-03, closed, not never-written (gets the Close)", due)
	}
}

// Every statement that flips closed keeps attempts on a never-written row
// (a failed write may have reached Juniper) and resets it on a written one.
func TestFlipsKeepAttemptsOnNeverWrittenRows(t *testing.T) {
	type seed struct {
		closed  bool
		applied *bool
		reason  string
	}
	cases := []struct {
		name string
		seed seed
		flip func(t *testing.T, st *store.Store, conn *pgx.Conn, h int64, night string)
		want bool // closed after the flip
	}{
		{"CloseNights", seed{false, nil, "availability"}, func(t *testing.T, st *store.Store, _ *pgx.Conn, h int64, n string) {
			if err := st.CloseNights(ctxT(t), h, "3", []string{n}, "source refused BK"); err != nil {
				t.Fatal(err)
			}
		}, true},
		{"availability 0", seed{false, nil, "availability"}, func(t *testing.T, st *store.Store, _ *pgx.Conn, h int64, n string) {
			applyAvail(t, st, h, time.Now(), store.EventAvail{RoomRef: "3", From: n, To: n, Avail: 0})
		}, true},
		{"availability reopen", seed{true, nil, "availability 0"}, func(t *testing.T, st *store.Store, _ *pgx.Conn, h int64, n string) {
			applyAvail(t, st, h, time.Now(), store.EventAvail{RoomRef: "3", From: n, To: n, Avail: 3})
		}, false},
		{"switch-off", seed{false, nil, "availability"}, func(t *testing.T, st *store.Store, _ *pgx.Conn, h int64, _ string) {
			setEnabled(t, st, h, false, true)
		}, true},
		{"fault switch-off", seed{false, nil, "availability"}, func(t *testing.T, st *store.Store, _ *pgx.Conn, h int64, _ string) {
			if err := st.DisableHotel(ctxT(t), h); err != nil {
				t.Fatal(err)
			}
		}, true},
		// The switch-off leaves an already closed row alone; the switch-on reopens it.
		{"switch-on", seed{true, nil, store.ReasonRelayOff}, func(t *testing.T, st *store.Store, _ *pgx.Conn, h int64, _ string) {
			setEnabled(t, st, h, false, true)
			setEnabled(t, st, h, true, false)
		}, false},
		{"watcher reopen", seed{true, nil, store.ReasonRelayOff}, func(t *testing.T, st *store.Store, conn *pgx.Conn, h int64, _ string) {
			setEnabled(t, st, h, false, true)
			exec(t, conn, "UPDATE channel_manager.hotels SET enabled = true WHERE id = $1", h)
			if _, err := st.ReopenRelayOffSale(ctxT(t)); err != nil {
				t.Fatal(err)
			}
		}, false},
		// Held hotel with an open row in the window (state set by SQL: the
		// switch-off itself would have closed the row).
		{"extension", seed{false, nil, "availability"}, func(t *testing.T, st *store.Store, conn *pgx.Conn, h int64, _ string) {
			setEnabled(t, st, h, false, false)
			exec(t, conn, "UPDATE channel_manager.hotels SET sale_closed = true WHERE id = $1", h)
			if err := st.ExtendRelayOffSale(ctxT(t)); err != nil {
				t.Fatal(err)
			}
		}, true},
	}
	for _, tc := range cases {
		for _, written := range []bool{false, true} {
			name := tc.name + "/never-written"
			if written {
				name = tc.name + "/written"
			}
			t.Run(name, func(t *testing.T) {
				url, conn := migrated(t)
				st := openStore(t, url)
				h := roHotel(t, conn, "1", true, [2]string{"A", "3"})
				night := day(t, conn, 4)
				applied := tc.seed.applied
				if written {
					v := tc.seed.closed
					applied = &v
				}
				exec(t, conn, `INSERT INTO channel_manager.stop_sale_days
					(hotel_id, target_room_code, night, closed, applied_closed, reason, attempts, changed_at, next_attempt_at)
					VALUES ($1, 'A', $2::date, $3, $4, $5, 3, now() - interval '2 hours', now() + interval '1 hour')`,
					h, night, tc.seed.closed, applied, tc.seed.reason)
				tc.flip(t, st, conn, h, night)
				r, ok := hotelRows(t, conn, h)[rk("A", night)]
				if !ok || r.Closed != tc.want {
					t.Fatalf("row after flip = %+v (found %v); want closed %v", r, ok, tc.want)
				}
				wantAttempts := 3
				if written {
					wantAttempts = 0
				}
				if r.Attempts != wantAttempts {
					t.Errorf("attempts = %d; want %d", r.Attempts, wantAttempts)
				}
				if r.NextAttemptAt.After(time.Now().Add(time.Minute)) {
					t.Errorf("next_attempt_at = %v; want due now", r.NextAttemptAt)
				}
				due, err := st.DueStopSales(ctxT(t), 10000)
				if err != nil {
					t.Fatal(err)
				}
				found := false
				for _, d := range due {
					if d.RoomCode == "A" && d.Night == night {
						found = true
						if d.NeverWritten {
							t.Errorf("due row NeverWritten = true; a failed write may have reached Juniper")
						}
					}
				}
				if !found {
					t.Errorf("flipped row not due")
				}
			})
		}
	}
}

// A failed write makes what Juniper holds unknown: StopSalesRetry clears
// applied_closed on every keyed row, whatever it was, and counts the attempt.
func TestStopSalesRetryClearsApplied(t *testing.T) {
	url, conn := migrated(t)
	st := openStore(t, url)
	h := insertHotel(t, conn, "t-1", "JP1")
	past := -time.Minute
	insertSS(t, conn, h, "A", "2026-09-01", false, bp(true), 0, past) // Open failed
	insertSS(t, conn, h, "A", "2026-09-02", true, bp(false), 2, past) // Close failed again
	insertSS(t, conn, h, "A", "2026-09-03", true, nil, 0, past)       // first Close failed
	insertSS(t, conn, h, "A", "2026-09-04", false, bp(true), 0, past) // not keyed
	before := ssRows(t, conn)
	keys := []store.StopSaleKey{{HotelID: h, RoomCode: "A", Night: "2026-09-01"},
		{HotelID: h, RoomCode: "A", Night: "2026-09-02"}, {HotelID: h, RoomCode: "A", Night: "2026-09-03"}}
	if err := st.StopSalesRetry(ctxT(t), keys, 10*time.Minute); err != nil {
		t.Fatal(err)
	}
	after := ssRows(t, conn)
	for n, att := range map[string]int{"2026-09-01": 1, "2026-09-02": 3, "2026-09-03": 1} {
		k := ssKey(h, "A", n)
		r := after[k]
		if r.AppliedClosed != nil || r.Attempts != att || !near(r.NextAttemptAt, time.Now().Add(10*time.Minute)) {
			t.Errorf("%s: %+v; want applied NULL, attempts %d, next ≈ now+10m", n, r, att)
		}
		if r.Closed != before[k].Closed || r.Reason != before[k].Reason || !r.ChangedAt.Equal(before[k].ChangedAt) {
			t.Errorf("%s: closed/reason/changed_at changed: %+v -> %+v", n, before[k], r)
		}
	}
	if k := ssKey(h, "A", "2026-09-04"); !reflect.DeepEqual(after[k], before[k]) {
		t.Errorf("unkeyed row changed: %+v -> %+v", before[k], after[k])
	}
	// Once due again, none of them counts as never written.
	exec(t, conn, `UPDATE channel_manager.stop_sale_days SET next_attempt_at = now() - interval '1 second'`)
	due, err := st.DueStopSales(ctxT(t), 100)
	if err != nil {
		t.Fatal(err)
	}
	var nights []string
	for _, r := range due {
		nights = append(nights, r.Night)
		if r.NeverWritten {
			t.Errorf("%s: NeverWritten after a failed write", r.Night)
		}
	}
	if len(due) != 4 {
		t.Errorf("due = %v; want all four (three unknown, the unkeyed one open vs applied true)", nights)
	}
}

// A flip after a failed write keeps the attempts (state unknown) and the row
// stays due; it is not settled without a call even when it ends open.
func TestFlipAfterFailedWriteStaysUnknown(t *testing.T) {
	url, conn := migrated(t)
	st := openStore(t, url)
	h := roHotel(t, conn, "1", true, [2]string{"A", "3"})
	n := day(t, conn, 3)
	applyAvail(t, st, h, time.Now().Add(-time.Hour), store.EventAvail{RoomRef: "3", From: n, To: n, Avail: 0})
	exec(t, conn, `UPDATE channel_manager.stop_sale_days SET applied_closed = true WHERE hotel_id = $1`, h) // Close written
	applyAvail(t, st, h, time.Now().Add(-30*time.Minute), store.EventAvail{RoomRef: "3", From: n, To: n, Avail: 2})
	key := []store.StopSaleKey{{HotelID: h, RoomCode: "A", Night: n}}
	if err := st.StopSalesRetry(ctxT(t), key, time.Hour); err != nil { // the Open failed
		t.Fatal(err)
	}
	applyAvail(t, st, h, time.Now(), store.EventAvail{RoomRef: "3", From: n, To: n, Avail: 0})
	r := hotelRows(t, conn, h)[rk("A", n)]
	if !r.Closed || r.AppliedClosed != nil || r.Attempts != 1 || r.NextAttemptAt.After(time.Now().Add(time.Minute)) {
		t.Fatalf("row = %+v; want closed, applied NULL, attempts 1, due now", r)
	}
	due, err := st.DueStopSales(ctxT(t), 10)
	if err != nil {
		t.Fatal(err)
	}
	if len(due) != 1 || !due[0].Closed || due[0].NeverWritten {
		t.Errorf("due = %+v; want one Close, not never-written", due)
	}
}

// StopSalesPostpone (a refusal before any Juniper call) only postpones: no
// attempt counted, applied_closed, closed and reason kept.
func TestStopSalesPostpone(t *testing.T) {
	url, conn := migrated(t)
	st := openStore(t, url)
	h := insertHotel(t, conn, "t-1", "JP1")
	past := -time.Minute
	insertSS(t, conn, h, "A", "2026-09-01", false, bp(true), 0, past) // written closed, wanted open
	insertSS(t, conn, h, "A", "2026-09-02", true, nil, 2, past)       // unknown after failed writes
	insertSS(t, conn, h, "A", "2026-09-03", true, nil, 0, past)       // never written
	insertSS(t, conn, h, "A", "2026-09-04", true, bp(false), 1, past) // not keyed
	if err := st.StopSalesPostpone(ctxT(t), nil, time.Hour); err != nil {
		t.Fatalf("empty keys: %v", err)
	}
	before := ssRows(t, conn)
	keys := []store.StopSaleKey{{HotelID: h, RoomCode: "A", Night: "2026-09-01"},
		{HotelID: h, RoomCode: "A", Night: "2026-09-02"}, {HotelID: h, RoomCode: "A", Night: "2026-09-03"}}
	if err := st.StopSalesPostpone(ctxT(t), keys, time.Hour); err != nil {
		t.Fatal(err)
	}
	after := ssRows(t, conn)
	for _, n := range []string{"2026-09-01", "2026-09-02", "2026-09-03"} {
		k := ssKey(h, "A", n)
		b, a := before[k], after[k]
		if !near(a.NextAttemptAt, time.Now().Add(time.Hour)) {
			t.Errorf("%s: next_attempt_at = %v; want ≈ now+1h", n, a.NextAttemptAt)
		}
		b.NextAttemptAt = a.NextAttemptAt
		if !reflect.DeepEqual(a, b) {
			t.Errorf("%s: changed beyond next_attempt_at: %+v -> %+v", n, before[k], after[k])
		}
	}
	if k := ssKey(h, "A", "2026-09-04"); !reflect.DeepEqual(after[k], before[k]) {
		t.Errorf("unkeyed row changed: %+v -> %+v", before[k], after[k])
	}
	due, err := st.DueStopSales(ctxT(t), 100)
	if err != nil {
		t.Fatal(err)
	}
	if len(due) != 1 || due[0].Night != "2026-09-04" {
		t.Errorf("due = %+v; want only the unkeyed row", due)
	}
	// Once due again, the never-written row is still never-written.
	exec(t, conn, `UPDATE channel_manager.stop_sale_days SET next_attempt_at = now() - interval '1 second'`)
	due, _ = st.DueStopSales(ctxT(t), 100)
	for _, r := range due {
		if want := r.Night == "2026-09-03"; r.NeverWritten != want {
			t.Errorf("%s: NeverWritten = %v; want %v", r.Night, r.NeverWritten, want)
		}
	}
}
