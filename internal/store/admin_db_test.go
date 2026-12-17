//go:build dbtest

package store_test

import (
	"bytes"
	"crypto/sha256"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"reflect"
	"sort"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/arabiabeds/channel-manager/internal/store"
)

// admHotel inserts a hotel. creds nil = no credentials (and disabled).
func admHotel(t *testing.T, conn *pgx.Conn, name, ref, code string, creds []byte, enabled bool) int64 {
	t.Helper()
	var id int64
	if err := conn.QueryRow(ctxT(t), `INSERT INTO channel_manager.hotels
		(name, source, source_hotel_ref, target_hotel_code, source_credentials_enc, enabled)
		VALUES ($1, 'kwentra', $2, $3, $4, $5) RETURNING id`, name, ref, code, creds, enabled).Scan(&id); err != nil {
		t.Fatalf("insert hotel %s: %v", name, err)
	}
	return id
}

// admRow returns the whole reservations row as JSON text, without the
// columns listed in except.
func admRow(t *testing.T, conn *pgx.Conn, code string, seq int, except ...string) string {
	t.Helper()
	q := "SELECT (to_jsonb(r)"
	for _, c := range except {
		q += " - '" + c + "'"
	}
	q += ")::text FROM channel_manager.reservations r WHERE booking_code = $1 AND seq = $2"
	var s string
	if err := conn.QueryRow(ctxT(t), q, code, seq).Scan(&s); err != nil {
		t.Fatalf("row %s-%d: %v", code, seq, err)
	}
	return s
}

func admNextAttempt(t *testing.T, conn *pgx.Conn, code string, seq int) (next, dbNow time.Time) {
	t.Helper()
	if err := conn.QueryRow(ctxT(t), `SELECT next_attempt_at, now() FROM channel_manager.reservations
		WHERE booking_code = $1 AND seq = $2`, code, seq).Scan(&next, &dbNow); err != nil {
		t.Fatal(err)
	}
	return next, dbNow
}

// blockRoom parks the room's current version the way RelayBlocked does,
// after a failed try that pushed next_attempt_at into the future.
func blockRoom(t *testing.T, conn *pgx.Conn, code string, seq int) {
	t.Helper()
	exec(t, conn, `UPDATE channel_manager.reservations SET blocked_desired_at = desired_at, blocked_reason = 'room not mapped',
		attempts = 3, next_attempt_at = now() + interval '40 minutes', source_ref = 'SRC-9', source_state = '{"profile_id": 77}',
		applied = '{"room_code":"OLD"}', applied_status = 'active' WHERE booking_code = $1 AND seq = $2`, code, seq)
}

func admKeys(rs []store.AdminReservation) []string {
	out := []string{}
	for _, r := range rs {
		out = append(out, fmt.Sprintf("%s-%d", r.BookingCode, r.Seq))
	}
	return out
}

func sorted(s []string) []string {
	c := append([]string{}, s...)
	sort.Strings(c)
	return c
}

func TestAdminRetryBlockedRoomIsPickedUpByRelay(t *testing.T) {
	url, conn := migrated(t)
	st := openStore(t, url)
	ctx := ctxT(t)
	h := admHotel(t, conn, "H", "1", "JP1", []byte{1, 2, 3}, true)
	insertRoom(t, conn, "BLK", 1, h, roomJSON, "active")
	blockRoom(t, conn, "BLK", 1)
	if isDue(t, st, "BLK-1") {
		t.Fatal("blocked room due before retry")
	}
	r, err := st.AdminReservation(ctx, "BLK", 1)
	if err != nil || r.State != "blocked" {
		t.Fatalf("before retry: state %q err %v; want blocked", r.State, err)
	}
	keep := []string{"blocked_desired_at", "blocked_reason", "next_attempt_at"}
	before := admRow(t, conn, "BLK", 1, keep...)

	if err := st.RetryReservation(ctx, "BLK", 1); err != nil {
		t.Fatalf("RetryReservation: %v", err)
	}

	if !isDue(t, st, "BLK-1") {
		t.Fatal("retried blocked room is not returned by DueRelayJobs")
	}
	if after := admRow(t, conn, "BLK", 1, keep...); after != before {
		t.Errorf("retry changed other columns:\nbefore %s\nafter  %s", before, after)
	}
	rr := readRow(t, conn, "BLK", 1)
	if rr.blockedAt != nil || rr.blockedReason != nil {
		t.Errorf("block not cleared: %v %v", rr.blockedAt, rr.blockedReason)
	}
	if rr.nextAttempt.After(rr.dbNow) {
		t.Errorf("next_attempt_at %v after now %v", rr.nextAttempt, rr.dbNow)
	}
	if rr.attempts != 3 {
		t.Errorf("attempts = %d; want 3 kept", rr.attempts)
	}
	r, err = st.AdminReservation(ctx, "BLK", 1)
	if err != nil || r.State != "waiting" {
		t.Fatalf("after retry: state %q err %v; want waiting", r.State, err)
	}
	// The relay job carries the row's real values.
	jobs, err := st.DueRelayJobs(ctx, 10)
	if err != nil || len(jobs) != 1 {
		t.Fatalf("DueRelayJobs = %v, %v", jobs, err)
	}
	if j := jobs[0]; j.SourceRef != "SRC-9" || j.Attempts != 3 || !jsonEqual(t, j.SourceState, []byte(`{"profile_id":77}`)) {
		t.Errorf("job = %+v", j)
	}
}

func TestAdminRetryBringsDelayedRoomForward(t *testing.T) {
	url, conn := migrated(t)
	st := openStore(t, url)
	h := admHotel(t, conn, "H", "1", "JP1", []byte{1}, true)
	insertRoom(t, conn, "LATER", 1, h, roomJSON, "active")
	exec(t, conn, `UPDATE channel_manager.reservations SET attempts = 5, next_attempt_at = now() + interval '1 hour' WHERE booking_code = 'LATER'`)
	if isDue(t, st, "LATER-1") {
		t.Fatal("delayed room due before retry")
	}
	before := admRow(t, conn, "LATER", 1, "next_attempt_at")
	if err := st.RetryReservation(ctxT(t), "LATER", 1); err != nil {
		t.Fatal(err)
	}
	if !isDue(t, st, "LATER-1") {
		t.Fatal("retried delayed room not due")
	}
	if after := admRow(t, conn, "LATER", 1, "next_attempt_at"); after != before {
		t.Errorf("retry changed other columns:\nbefore %s\nafter  %s", before, after)
	}
}

// A room that is already due keeps its place: next_attempt_at is not moved
// later, so its order in the relay queue does not change.
func TestAdminRetryNeverDelaysADueRoom(t *testing.T) {
	url, conn := migrated(t)
	st := openStore(t, url)
	h := admHotel(t, conn, "H", "1", "JP1", []byte{1}, true)
	insertRoom(t, conn, "DUE", 1, h, roomJSON, "active")
	past := time.Date(2025, 1, 2, 3, 4, 5, 0, time.UTC)
	exec(t, conn, `UPDATE channel_manager.reservations SET next_attempt_at = $1 WHERE booking_code = 'DUE'`, past)
	before := admRow(t, conn, "DUE", 1)
	if err := st.RetryReservation(ctxT(t), "DUE", 1); err != nil {
		t.Fatal(err)
	}
	next, _ := admNextAttempt(t, conn, "DUE", 1)
	if !next.Equal(past) {
		t.Errorf("next_attempt_at moved from %v to %v", past, next)
	}
	if after := admRow(t, conn, "DUE", 1); after != before {
		t.Errorf("retry of a due room changed it:\nbefore %s\nafter  %s", before, after)
	}
	if !isDue(t, st, "DUE-1") {
		t.Error("due room no longer due")
	}
	// A blocked room whose next_attempt_at is in the past keeps that time.
	insertRoom(t, conn, "BLKP", 1, h, roomJSON, "active")
	exec(t, conn, `UPDATE channel_manager.reservations SET next_attempt_at = $1, blocked_desired_at = desired_at, blocked_reason = 'x'
		WHERE booking_code = 'BLKP'`, past)
	if err := st.RetryReservation(ctxT(t), "BLKP", 1); err != nil {
		t.Fatal(err)
	}
	if next, _ := admNextAttempt(t, conn, "BLKP", 1); !next.Equal(past) {
		t.Errorf("blocked room: next_attempt_at moved from %v to %v", past, next)
	}
	if got := dueKeys(t, st, 10); !reflect.DeepEqual(sorted(got), []string{"BLKP-1", "DUE-1"}) {
		t.Errorf("due = %v", got)
	}
}

func TestAdminRetryRefusesRoomWithNothingPending(t *testing.T) {
	url, conn := migrated(t)
	st := openStore(t, url)
	h := admHotel(t, conn, "H", "1", "JP1", []byte{1}, true)
	// Sent: applied equals desired.
	insertRoom(t, conn, "SENT", 1, h, roomJSON, "active")
	exec(t, conn, `UPDATE channel_manager.reservations SET applied = desired, applied_status = 'active',
		next_attempt_at = now() + interval '2 hours', attempts = 0 WHERE booking_code = 'SENT'`)
	// Cancelled at the source; applied JSON is an older version (not pending).
	insertRoom(t, conn, "CXL", 1, h, roomJSON, "cancelled")
	exec(t, conn, `UPDATE channel_manager.reservations SET applied = '{"room_code":"OLD"}', applied_status = 'cancelled' WHERE booking_code = 'CXL'`)
	// Sent but still carrying a stale block from an older version.
	insertRoom(t, conn, "STALE", 1, h, roomJSON, "active")
	exec(t, conn, `UPDATE channel_manager.reservations SET applied = desired, applied_status = 'active',
		blocked_desired_at = desired_at - interval '1 day', blocked_reason = 'old' WHERE booking_code = 'STALE'`)

	for _, code := range []string{"SENT", "CXL", "STALE"} {
		before := admRow(t, conn, code, 1)
		err := st.RetryReservation(ctxT(t), code, 1)
		if !errors.Is(err, store.ErrNothingToRetry) {
			t.Errorf("%s: err = %v; want ErrNothingToRetry", code, err)
		}
		if after := admRow(t, conn, code, 1); after != before {
			t.Errorf("%s: refused retry changed the row:\nbefore %s\nafter  %s", code, before, after)
		}
	}
	for _, k := range []struct {
		code string
		seq  int
	}{{"NOPE", 1}, {"SENT", 2}, {"sent", 1}, {"", 1}} {
		if err := st.RetryReservation(ctxT(t), k.code, k.seq); !errors.Is(err, store.ErrNotFound) {
			t.Errorf("%s-%d: err = %v; want ErrNotFound", k.code, k.seq, err)
		}
	}
	if got := dueKeys(t, st, 10); len(got) != 0 {
		t.Errorf("due after refused retries: %v", got)
	}
}

// Only the addressed room changes.
func TestAdminRetryTouchesOneRoom(t *testing.T) {
	url, conn := migrated(t)
	st := openStore(t, url)
	h := admHotel(t, conn, "H", "1", "JP1", []byte{1}, true)
	insertRoom(t, conn, "BK", 1, h, roomJSON, "active")
	insertRoom(t, conn, "BK", 2, h, roomJSON, "active")
	insertRoom(t, conn, "BK2", 1, h, roomJSON, "active")
	blockRoom(t, conn, "BK", 1)
	blockRoom(t, conn, "BK", 2)
	blockRoom(t, conn, "BK2", 1)
	other1, other2 := admRow(t, conn, "BK", 2), admRow(t, conn, "BK2", 1)
	if err := st.RetryReservation(ctxT(t), "BK", 1); err != nil {
		t.Fatal(err)
	}
	if admRow(t, conn, "BK", 2) != other1 || admRow(t, conn, "BK2", 1) != other2 {
		t.Error("retry of BK-1 changed another room")
	}
	if got := dueKeys(t, st, 10); !reflect.DeepEqual(got, []string{"BK-1"}) {
		t.Errorf("due = %v; want [BK-1]", got)
	}
}

// resFixture builds one room in each state across two hotels.
type resFixture struct {
	h1, h2 int64
	state  map[string]string // key -> expected state
}

func newResFixture(t *testing.T, conn *pgx.Conn) resFixture {
	t.Helper()
	f := resFixture{state: map[string]string{}}
	f.h1 = admHotel(t, conn, "Alpha", "1", "JP1", []byte{1}, true)
	f.h2 = admHotel(t, conn, "Beta", "2", "JP2", []byte{1}, true)
	base := time.Date(2026, 5, 1, 0, 0, 0, 0, time.UTC)
	n := 0
	add := func(code string, hotel int64, status, state, update string) {
		insertRoom(t, conn, code, 1, hotel, roomJSON, status)
		n++
		exec(t, conn, `UPDATE channel_manager.reservations SET desired_at = $2 WHERE booking_code = $1`, code, base.Add(time.Duration(n)*time.Minute))
		if update != "" {
			exec(t, conn, `UPDATE channel_manager.reservations SET `+update+` WHERE booking_code = $1`, code)
		}
		f.state[code+"-1"] = state
	}
	add("AB-100", f.h1, "active", "waiting", "")
	add("ab-200", f.h1, "active", "sent", "applied = desired, applied_status = 'active'")
	add("AB-300", f.h1, "cancelled", "cancelled", "applied = desired, applied_status = 'cancelled'")
	add("XY%1", f.h1, "active", "blocked", "blocked_desired_at = desired_at, blocked_reason = 'x'")
	add("XY_2", f.h2, "active", "waiting", "blocked_desired_at = desired_at - interval '1 hour', blocked_reason = 'older version'")
	add("ZZ-1", f.h2, "cancelled", "waiting", "applied = desired, applied_status = 'active'")
	add("ZZ-2", f.h2, "cancelled", "blocked", "applied = desired, applied_status = 'active', blocked_desired_at = desired_at, blocked_reason = 'x'")
	add("ZZ-3", f.h2, "active", "waiting", "applied = '{\"room_code\":\"OLD\"}', applied_status = 'active', next_attempt_at = now() + interval '1 day'")
	add("ZZ-4", f.h2, "active", "sent", "applied = desired, applied_status = 'active', attempts = 2")
	return f
}

func TestAdminReservationStatesMatchRelay(t *testing.T) {
	url, conn := migrated(t)
	st := openStore(t, url)
	ctx := ctxT(t)
	f := newResFixture(t, conn)

	all, more, err := st.AdminReservations(ctx, store.ReservationFilter{Limit: 100})
	if err != nil || more {
		t.Fatalf("AdminReservations: more=%v err=%v", more, err)
	}
	got := map[string]string{}
	for _, r := range all {
		got[fmt.Sprintf("%s-%d", r.BookingCode, r.Seq)] = r.State
	}
	if !reflect.DeepEqual(got, f.state) {
		t.Errorf("states = %v\nwant     %v", got, f.state)
	}
	// Every room the relay would send now is "waiting"; none is blocked, sent
	// or cancelled.
	for _, k := range dueKeys(t, st, 1000) {
		if f.state[k] != "waiting" {
			t.Errorf("due room %s has state %q", k, f.state[k])
		}
	}
	// Each state filter returns exactly the rooms of that state.
	for _, s := range []string{"sent", "waiting", "blocked", "cancelled"} {
		rs, _, err := st.AdminReservations(ctx, store.ReservationFilter{State: s, Limit: 100})
		if err != nil {
			t.Fatal(err)
		}
		var want []string
		for k, v := range f.state {
			if v == s {
				want = append(want, k)
			}
		}
		if g := sorted(admKeys(rs)); !reflect.DeepEqual(g, sorted(want)) {
			t.Errorf("state=%s: %v; want %v", s, g, sorted(want))
		}
		for _, r := range rs {
			if r.State != s {
				t.Errorf("state=%s returned %s with state %s", s, r.BookingCode, r.State)
			}
		}
	}
	// Overview counts agree with the list.
	o, err := st.AdminOverview(ctx)
	if err != nil {
		t.Fatal(err)
	}
	count := func(s string) int {
		n := 0
		for _, v := range f.state {
			if v == s {
				n++
			}
		}
		return n
	}
	if o.ReservationsWaiting != count("waiting") || o.ReservationsBlocked != count("blocked") {
		t.Errorf("overview waiting/blocked = %d/%d; want %d/%d", o.ReservationsWaiting, o.ReservationsBlocked, count("waiting"), count("blocked"))
	}
	// Per-hotel counts too.
	hs, err := st.AdminHotels(ctx)
	if err != nil {
		t.Fatal(err)
	}
	for _, h := range hs {
		w, b := 0, 0
		for _, r := range all {
			if r.HotelID == h.ID && r.State == "waiting" {
				w++
			}
			if r.HotelID == h.ID && r.State == "blocked" {
				b++
			}
		}
		if h.Waiting != w || h.Blocked != b {
			t.Errorf("hotel %s waiting/blocked = %d/%d; want %d/%d", h.Name, h.Waiting, h.Blocked, w, b)
		}
	}
}

func TestAdminReservationFilters(t *testing.T) {
	url, conn := migrated(t)
	st := openStore(t, url)
	f := newResFixture(t, conn)
	cases := []struct {
		name string
		f    store.ReservationFilter
		want []string
	}{
		{"code any case", store.ReservationFilter{Code: "ab"}, []string{"AB-100-1", "AB-300-1", "ab-200-1"}},
		{"code upper", store.ReservationFilter{Code: "AB-2"}, []string{"ab-200-1"}},
		{"percent is literal", store.ReservationFilter{Code: "%"}, []string{"XY%1-1"}},
		{"underscore is literal", store.ReservationFilter{Code: "_"}, []string{"XY_2-1"}},
		{"backslash", store.ReservationFilter{Code: `\`}, []string{}},
		{"injection", store.ReservationFilter{Code: "' OR '1'='1"}, []string{}},
		{"hotel", store.ReservationFilter{HotelID: f.h2}, []string{"XY_2-1", "ZZ-1-1", "ZZ-2-1", "ZZ-3-1", "ZZ-4-1"}},
		{"unknown hotel", store.ReservationFilter{HotelID: 999999}, []string{}},
		{"hotel and state", store.ReservationFilter{HotelID: f.h2, State: "waiting"}, []string{"XY_2-1", "ZZ-1-1", "ZZ-3-1"}},
		{"hotel state code", store.ReservationFilter{HotelID: f.h2, State: "waiting", Code: "zz"}, []string{"ZZ-1-1", "ZZ-3-1"}},
		{"code and state none", store.ReservationFilter{Code: "AB", State: "blocked"}, []string{}},
		{"code other hotel", store.ReservationFilter{Code: "AB", HotelID: f.h2}, []string{}},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			tc.f.Limit = 100
			rs, more, err := st.AdminReservations(ctxT(t), tc.f)
			if err != nil {
				t.Fatal(err)
			}
			if more {
				t.Error("has_more with everything on one page")
			}
			if g := sorted(admKeys(rs)); !reflect.DeepEqual(g, sorted(tc.want)) {
				t.Errorf("%v; want %v", g, sorted(tc.want))
			}
		})
	}
	// The table survived the injection attempt.
	all, _, _ := st.AdminReservations(ctxT(t), store.ReservationFilter{Limit: 100})
	if len(all) != len(f.state) {
		t.Errorf("%d rows after filters; want %d", len(all), len(f.state))
	}
}

func TestAdminReservationsPaging(t *testing.T) {
	url, conn := migrated(t)
	st := openStore(t, url)
	f := newResFixture(t, conn)
	n := len(f.state) // 9
	all, _, err := st.AdminReservations(ctxT(t), store.ReservationFilter{Limit: 100})
	if err != nil {
		t.Fatal(err)
	}
	// Latest change first.
	for i := 1; i < len(all); i++ {
		if all[i].DesiredAt.After(all[i-1].DesiredAt) {
			t.Fatalf("not latest first at %d", i)
		}
	}
	for _, limit := range []int{1, 2, 4, n - 1, n, n + 1} {
		var pages []string
		for off := 0; ; off += limit {
			rs, more, err := st.AdminReservations(ctxT(t), store.ReservationFilter{Limit: limit, Offset: off})
			if err != nil {
				t.Fatal(err)
			}
			if len(rs) > limit {
				t.Fatalf("limit %d offset %d: %d rows", limit, off, len(rs))
			}
			pages = append(pages, admKeys(rs)...)
			wantMore := off+limit < n
			if more != wantMore {
				t.Errorf("limit %d offset %d: has_more %v; want %v", limit, off, more, wantMore)
			}
			if !more {
				break
			}
			if off > 100 {
				t.Fatal("paging does not end")
			}
		}
		if !reflect.DeepEqual(pages, admKeys(all)) {
			t.Errorf("limit %d: pages %v; want %v", limit, pages, admKeys(all))
		}
	}
	rs, more, err := st.AdminReservations(ctxT(t), store.ReservationFilter{Limit: 5, Offset: 1000})
	if err != nil || len(rs) != 0 || more || rs == nil {
		t.Errorf("past the end: %v %v %v; want empty non-nil, false", rs, more, err)
	}
}

func TestAdminReservationDetail(t *testing.T) {
	url, conn := migrated(t)
	st := openStore(t, url)
	h := admHotel(t, conn, "Alpha", "1", "JP1", []byte{1}, true)
	exec(t, conn, `INSERT INTO channel_manager.room_maps VALUES ($1, 'DBL', '3')`, h)
	insertRoom(t, conn, "D1", 1, h, `{"room_code":"DBL","board_code":"BB","check_in":"2027-01-10","check_out":"2027-01-12","holder":{"first":"Ada","last":"Lovelace"}}`, "active")
	exec(t, conn, `UPDATE channel_manager.reservations SET source_state = '{"secret_profile":"P-1"}' WHERE booking_code = 'D1'`)
	r, err := st.AdminReservation(ctxT(t), "D1", 1)
	if err != nil {
		t.Fatal(err)
	}
	if r.HotelName != "Alpha" || r.Guest != "Ada Lovelace" || r.CheckIn != "2027-01-10" || r.RoomCode != "DBL" || r.BoardCode != "BB" {
		t.Errorf("detail = %+v", r)
	}
	if !r.RoomMapped || r.BoardMapped {
		t.Errorf("mapped room/board = %v/%v; want true/false", r.RoomMapped, r.BoardMapped)
	}
	if r.Desired == nil || r.Applied != nil || r.AppliedStatus != "" || r.State != "waiting" {
		t.Errorf("desired %s applied %s status %q state %q", r.Desired, r.Applied, r.AppliedStatus, r.State)
	}
	b, _ := json.Marshal(r)
	if strings.Contains(string(b), "secret_profile") {
		t.Error("source_state exposed")
	}
	for _, k := range []struct {
		code string
		seq  int
	}{{"D1", 2}, {"d1", 1}, {"NOPE", 1}} {
		if _, err := st.AdminReservation(ctxT(t), k.code, k.seq); !errors.Is(err, store.ErrNotFound) {
			t.Errorf("%s-%d: %v; want ErrNotFound", k.code, k.seq, err)
		}
	}
}

func TestAdminHotelsAndCredentials(t *testing.T) {
	url, conn := migrated(t)
	st := openStore(t, url)
	ctx := ctxT(t)
	creds := []byte("SEALED-CREDS-\x00\x01\x02-MARKER")
	tokens := []byte("SEALED-TOKENS-\x03\x04-MARKER")
	off := admHotel(t, conn, "Zeta", "1", "JP1", nil, false)
	on := admHotel(t, conn, "Alpha", "2", "JP2", creds, true)
	exec(t, conn, `UPDATE channel_manager.hotels SET source_tokens_enc = $2, source_settings = '{"channel_id": 7}',
		target_settings = '{"hotel_id": 2261}' WHERE id = $1`, on, tokens)
	exec(t, conn, `INSERT INTO channel_manager.room_maps VALUES ($1, 'TWN', '4'), ($1, 'DBL', '3')`, on)
	exec(t, conn, `INSERT INTO channel_manager.rate_maps VALUES ($1, 'HB', '9'), ($1, 'BB', '5')`, on)
	exec(t, conn, `INSERT INTO channel_manager.incidents (kind, priority, hotel_id, detail) VALUES
		('a', 'high', $1, 'd'), ('b', 'normal', $1, 'd')`, on)
	exec(t, conn, `INSERT INTO channel_manager.incidents (kind, priority, hotel_id, detail, resolved_at) VALUES ('c', 'high', $1, 'd', now())`, on)

	hs, err := st.AdminHotels(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if len(hs) != 2 || hs[0].Name != "Alpha" || hs[1].Name != "Zeta" {
		t.Fatalf("hotels = %+v; want Alpha, Zeta", hs)
	}
	if !hs[0].CredentialsPresent || hs[1].CredentialsPresent {
		t.Errorf("credentials_present = %v/%v; want true/false", hs[0].CredentialsPresent, hs[1].CredentialsPresent)
	}
	if hs[0].OpenIncidents != 2 || hs[1].OpenIncidents != 0 {
		t.Errorf("open incidents = %d/%d; want 2/0", hs[0].OpenIncidents, hs[1].OpenIncidents)
	}
	if hs[0].SourceSettings != nil || hs[0].TargetSettings != nil {
		t.Error("list carries settings")
	}

	d, err := st.AdminHotel(ctx, on)
	if err != nil {
		t.Fatal(err)
	}
	if want := []store.AdminMap{{"DBL", "3"}, {"TWN", "4"}}; !reflect.DeepEqual(d.Rooms, want) {
		t.Errorf("rooms = %v; want %v", d.Rooms, want)
	}
	if want := []store.AdminMap{{"BB", "5"}, {"HB", "9"}}; !reflect.DeepEqual(d.Boards, want) {
		t.Errorf("boards = %v; want %v", d.Boards, want)
	}
	if !jsonEqual(t, d.SourceSettings, []byte(`{"channel_id":7}`)) || !jsonEqual(t, d.TargetSettings, []byte(`{"hotel_id":2261}`)) {
		t.Errorf("settings = %s / %s", d.SourceSettings, d.TargetSettings)
	}
	d2, err := st.AdminHotel(ctx, off)
	if err != nil {
		t.Fatal(err)
	}
	if d2.Rooms == nil || d2.Boards == nil || len(d2.Rooms)+len(d2.Boards) != 0 {
		t.Errorf("hotel without maps: rooms %v boards %v; want empty lists", d2.Rooms, d2.Boards)
	}
	if _, err := st.AdminHotel(ctx, 999999); !errors.Is(err, store.ErrNotFound) {
		t.Errorf("unknown hotel: %v; want ErrNotFound", err)
	}

	// Nothing derived from the sealed columns leaves the store.
	for name, v := range map[string]any{"list": hs, "detail": d, "detail2": d2} {
		b, _ := json.Marshal(v)
		assertNoSecret(t, name, b, creds, tokens)
	}
}

// assertNoSecret fails when out contains secret in any common encoding.
func assertNoSecret(t *testing.T, what string, out []byte, secrets ...[]byte) {
	t.Helper()
	for _, s := range secrets {
		sum := sha256.Sum256(s)
		for _, enc := range []string{string(s), hex.EncodeToString(s), base64.StdEncoding.EncodeToString(s),
			base64.RawURLEncoding.EncodeToString(s), "\\\\x" + hex.EncodeToString(s), hex.EncodeToString(sum[:]), "MARKER"} {
			if bytes.Contains(out, []byte(enc)) {
				t.Errorf("%s contains a form of a sealed value (%q): %s", what, enc, out)
			}
		}
	}
}

func TestAdminSetHotelEnabled(t *testing.T) {
	url, conn := migrated(t)
	st := openStore(t, url)
	ctx := ctxT(t)
	bare := admHotel(t, conn, "Bare", "1", "JP1", nil, false)
	ready := admHotel(t, conn, "Ready", "2", "JP2", []byte{1}, false)
	enabled := func(id int64) bool {
		var e bool
		if err := conn.QueryRow(ctx, "SELECT enabled FROM channel_manager.hotels WHERE id = $1", id).Scan(&e); err != nil {
			t.Fatal(err)
		}
		return e
	}
	if err := st.SetHotelEnabled(ctx, bare, true, false); !errors.Is(err, store.ErrNoCredentials) {
		t.Errorf("enable without credentials: %v; want ErrNoCredentials", err)
	}
	if enabled(bare) {
		t.Error("hotel without credentials enabled")
	}
	if err := st.SetHotelEnabled(ctx, bare, false, false); err != nil {
		t.Errorf("disable hotel without credentials: %v", err)
	}
	if err := st.SetHotelEnabled(ctx, ready, true, false); err != nil || !enabled(ready) {
		t.Fatalf("enable: %v, enabled=%v", err, enabled(ready))
	}
	if err := st.SetHotelEnabled(ctx, ready, true, false); err != nil || !enabled(ready) {
		t.Errorf("enable twice: %v", err)
	}
	if err := st.SetHotelEnabled(ctx, ready, false, false); err != nil || enabled(ready) {
		t.Errorf("disable: %v, enabled=%v", err, enabled(ready))
	}
	for _, v := range []bool{true, false} {
		if err := st.SetHotelEnabled(ctx, 999999, v, false); !errors.Is(err, store.ErrNotFound) {
			t.Errorf("unknown hotel %v: %v; want ErrNotFound", v, err)
		}
	}
	// Enabling makes the hotel's due rooms visible to the relay, disabling hides them.
	insertRoom(t, conn, "R", 1, ready, roomJSON, "active")
	if isDue(t, st, "R-1") {
		t.Error("room of disabled hotel due")
	}
	if err := st.SetHotelEnabled(ctx, ready, true, false); err != nil {
		t.Fatal(err)
	}
	if !isDue(t, st, "R-1") {
		t.Error("room of enabled hotel not due")
	}
}

type incFixture struct {
	h1, h2                       int64
	openHigh, openNorm, openH2   int64
	resolvedOld, resolvedNew     int64
	noHotel, roomInc, roomIncOld int64
}

func newIncFixture(t *testing.T, conn *pgx.Conn) incFixture {
	t.Helper()
	var f incFixture
	f.h1 = admHotel(t, conn, "Alpha", "1", "JP1", nil, false)
	f.h2 = admHotel(t, conn, "Beta", "2", "JP2", nil, false)
	base := time.Date(2026, 4, 1, 0, 0, 0, 0, time.UTC)
	ins := func(kind, prio string, hotel any, code any, seq any, lastMin int, resolvedMin any) int64 {
		var id int64
		var res any
		if m, ok := resolvedMin.(int); ok {
			res = base.Add(time.Duration(m) * time.Minute)
		}
		if err := conn.QueryRow(ctxT(t), `INSERT INTO channel_manager.incidents
			(kind, priority, hotel_id, booking_code, seq, detail, first_at, last_at, resolved_at)
			VALUES ($1, $2, $3, $4, $5, 'detail', $6, $6, $7) RETURNING id`,
			kind, prio, hotel, code, seq, base.Add(time.Duration(lastMin)*time.Minute), res).Scan(&id); err != nil {
			t.Fatal(err)
		}
		return id
	}
	f.openNorm = ins("n1", "normal", f.h1, nil, nil, 50, nil)
	f.openHigh = ins("h1", "high", f.h1, nil, nil, 10, nil)
	f.openH2 = ins("h2", "high", f.h2, nil, nil, 30, nil)
	f.noHotel = ins("booking_unreadable", "normal", nil, "XX9", nil, 40, nil)
	f.roomInc = ins("relay_blocked", "high", f.h1, "BK1", 2, 20, nil)
	f.roomIncOld = ins("relay_blocked", "high", f.h1, "BK1", 2, 5, 6)
	f.resolvedOld = ins("r1", "normal", f.h1, nil, nil, 1, 100)
	f.resolvedNew = ins("r2", "high", f.h2, nil, nil, 2, 200)
	return f
}

func incIDs(is []store.AdminIncident) []int64 {
	out := []int64{}
	for _, i := range is {
		out = append(out, i.ID)
	}
	return out
}

func TestAdminIncidentFilters(t *testing.T) {
	url, conn := migrated(t)
	st := openStore(t, url)
	f := newIncFixture(t, conn)
	cases := []struct {
		name string
		f    store.IncidentFilter
		want []int64 // in order
	}{
		{"open: high first, latest first", store.IncidentFilter{}, []int64{f.openH2, f.roomInc, f.openHigh, f.openNorm, f.noHotel}},
		{"resolved: latest resolved first", store.IncidentFilter{Resolved: true}, []int64{f.resolvedNew, f.resolvedOld, f.roomIncOld}},
		{"open high", store.IncidentFilter{Priority: "high"}, []int64{f.openH2, f.roomInc, f.openHigh}},
		{"open normal", store.IncidentFilter{Priority: "normal"}, []int64{f.openNorm, f.noHotel}},
		{"resolved high", store.IncidentFilter{Resolved: true, Priority: "high"}, []int64{f.resolvedNew, f.roomIncOld}},
		{"open hotel 1", store.IncidentFilter{HotelID: f.h1}, []int64{f.roomInc, f.openHigh, f.openNorm}},
		{"open hotel 2 normal", store.IncidentFilter{HotelID: f.h2, Priority: "normal"}, []int64{}},
		{"resolved hotel 2", store.IncidentFilter{Resolved: true, HotelID: f.h2}, []int64{f.resolvedNew}},
		{"room any status", store.IncidentFilter{AnyStatus: true, BookingCode: "BK1", Seq: 2}, []int64{f.roomInc, f.roomIncOld}},
		{"room other seq", store.IncidentFilter{AnyStatus: true, BookingCode: "BK1", Seq: 1}, []int64{}},
		{"booking without seq", store.IncidentFilter{AnyStatus: true, BookingCode: "XX9"}, []int64{f.noHotel}},
		{"unknown priority value", store.IncidentFilter{Priority: "x' OR '1'='1"}, []int64{}},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			tc.f.Limit = 100
			is, more, err := st.AdminIncidents(ctxT(t), tc.f)
			if err != nil {
				t.Fatal(err)
			}
			if more {
				t.Error("has_more on a single page")
			}
			if g := incIDs(is); !reflect.DeepEqual(g, tc.want) {
				t.Errorf("ids %v; want %v", g, tc.want)
			}
		})
	}
	// Paging over the open list.
	full, _, _ := st.AdminIncidents(ctxT(t), store.IncidentFilter{Limit: 100})
	var paged []int64
	for off := 0; ; off += 2 {
		is, more, err := st.AdminIncidents(ctxT(t), store.IncidentFilter{Limit: 2, Offset: off})
		if err != nil {
			t.Fatal(err)
		}
		paged = append(paged, incIDs(is)...)
		if more != (off+2 < len(full)) {
			t.Errorf("offset %d: has_more %v", off, more)
		}
		if !more {
			break
		}
	}
	if !reflect.DeepEqual(paged, incIDs(full)) {
		t.Errorf("paged %v; want %v", paged, incIDs(full))
	}
	// Names and nullable subject parts.
	for _, i := range full {
		if i.ID == f.noHotel && (i.HotelID != nil || i.HotelName != "" || i.Seq != 0 || i.BookingCode != "XX9") {
			t.Errorf("incident without hotel = %+v", i)
		}
		if i.ID == f.openH2 && (i.HotelID == nil || *i.HotelID != f.h2 || i.HotelName != "Beta") {
			t.Errorf("incident of Beta = %+v", i)
		}
	}
}

func TestAdminResolveIncident(t *testing.T) {
	url, conn := migrated(t)
	st := openStore(t, url)
	ctx := ctxT(t)
	f := newIncFixture(t, conn)
	resolvedAt := func(id int64) *time.Time {
		var at *time.Time
		if err := conn.QueryRow(ctx, "SELECT resolved_at FROM channel_manager.incidents WHERE id = $1", id).Scan(&at); err != nil {
			t.Fatal(err)
		}
		return at
	}
	if err := st.ResolveIncident(ctx, f.roomInc); err != nil {
		t.Fatalf("resolve open: %v", err)
	}
	first := resolvedAt(f.roomInc)
	if first == nil || time.Since(*first) > time.Minute || time.Since(*first) < -time.Minute {
		t.Fatalf("resolved_at = %v; want about now", first)
	}
	if err := st.ResolveIncident(ctx, f.roomInc); !errors.Is(err, store.ErrNotOpen) {
		t.Errorf("resolve again: %v; want ErrNotOpen", err)
	}
	if again := resolvedAt(f.roomInc); again == nil || !again.Equal(*first) {
		t.Errorf("second resolve moved resolved_at: %v -> %v", first, again)
	}
	old := resolvedAt(f.resolvedOld)
	if err := st.ResolveIncident(ctx, f.resolvedOld); !errors.Is(err, store.ErrNotOpen) {
		t.Errorf("resolve resolved: %v; want ErrNotOpen", err)
	}
	if got := resolvedAt(f.resolvedOld); !got.Equal(*old) {
		t.Errorf("resolved_at changed: %v -> %v", old, got)
	}
	for _, id := range []int64{999999, 0, -1} {
		if err := st.ResolveIncident(ctx, id); !errors.Is(err, store.ErrNotFound) {
			t.Errorf("resolve %d: %v; want ErrNotFound", id, err)
		}
	}
	// Other incidents untouched.
	if resolvedAt(f.openHigh) != nil || resolvedAt(f.noHotel) != nil {
		t.Error("resolve touched another incident")
	}
	// The service can open the same subject again afterwards.
	if err := st.OpenIncident(ctx, store.Incident{Kind: "relay_blocked", Priority: "high", HotelID: f.h1, BookingCode: "BK1", Seq: 2, Detail: "again"}); err != nil {
		t.Fatalf("reopen after resolve: %v", err)
	}
	is, _, _ := st.AdminIncidents(ctx, store.IncidentFilter{BookingCode: "BK1", Seq: 2, Limit: 10})
	if len(is) != 1 || is[0].ID == f.roomInc {
		t.Errorf("open incidents of BK1-2 after reopen = %v", incIDs(is))
	}
}

func TestAdminEvents(t *testing.T) {
	url, conn := migrated(t)
	st := openStore(t, url)
	ctx := ctxT(t)
	h1 := admHotel(t, conn, "Alpha", "T1", "JP1", nil, false)
	h2 := admHotel(t, conn, "Beta", "T2", "JP2", nil, false)
	base := time.Date(2026, 3, 1, 0, 0, 0, 0, time.UTC)
	type ev struct {
		id, ref, typ string
		applied      bool
	}
	evs := []ev{
		{"e1", "T1", "availability", true},
		{"e2", "T1", "rates", false},
		{"e3", "T2", "availability", false},
		{"e4", "UNKNOWN", "availability", false},
		{"e5", "", "", true},
	}
	sums := map[string]string{}
	for i, e := range evs {
		body := []byte(`{"event_id":"` + e.id + `"}`)
		sum := sha256.Sum256(body)
		sums[e.id] = hex.EncodeToString(sum[:])
		if err := st.SaveEvent(ctx, store.InboundEvent{Source: "kwentra", SourceEventID: e.id, BodySHA256: sum[:], HubEventID: "hub-" + e.id,
			SourceHotelRef: e.ref, DataType: e.typ, ReceivedAt: base, Body: body}); err != nil {
			t.Fatal(err)
		}
		exec(t, conn, `UPDATE channel_manager.inbound_events SET received_at = $2 WHERE source_event_id = $1`, e.id, base.Add(time.Duration(i)*time.Minute))
		if e.applied {
			exec(t, conn, `UPDATE channel_manager.inbound_events SET applied_at = now() WHERE source_event_id = $1`, e.id)
		}
	}
	// SaveEvent stores "" as an empty string, not NULL; make e5 truly bare.
	exec(t, conn, `UPDATE channel_manager.inbound_events SET source_hotel_ref = NULL, data_type = NULL WHERE source_event_id = 'e5'`)
	ids := func(es []store.AdminEvent) []string {
		out := []string{}
		for _, e := range es {
			out = append(out, e.SourceEventID)
		}
		return out
	}
	cases := []struct {
		name string
		f    store.EventFilter
		want []string
	}{
		{"all, latest first", store.EventFilter{}, []string{"e5", "e4", "e3", "e2", "e1"}},
		{"hotel 1", store.EventFilter{HotelID: h1}, []string{"e2", "e1"}},
		{"hotel 2", store.EventFilter{HotelID: h2}, []string{"e3"}},
		{"applied yes", store.EventFilter{Applied: "yes"}, []string{"e5", "e1"}},
		{"applied no", store.EventFilter{Applied: "no"}, []string{"e4", "e3", "e2"}},
		{"type", store.EventFilter{DataType: "availability"}, []string{"e4", "e3", "e1"}},
		{"hotel type applied", store.EventFilter{HotelID: h1, DataType: "availability", Applied: "no"}, []string{}},
		{"type injection", store.EventFilter{DataType: "x' OR '1'='1"}, []string{}},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			tc.f.Limit = 50
			es, more, err := st.AdminEvents(ctx, tc.f)
			if err != nil {
				t.Fatal(err)
			}
			if more {
				t.Error("has_more on one page")
			}
			if g := ids(es); !reflect.DeepEqual(g, tc.want) {
				t.Errorf("%v; want %v", g, tc.want)
			}
			for _, e := range es {
				if e.Body != "" {
					t.Error("list carries bodies")
				}
			}
		})
	}
	es, more, _ := st.AdminEvents(ctx, store.EventFilter{Limit: 2, Offset: 2})
	if g := ids(es); !reflect.DeepEqual(g, []string{"e3", "e2"}) || !more {
		t.Errorf("page 2 of 2: %v more=%v", g, more)
	}
	es, more, _ = st.AdminEvents(ctx, store.EventFilter{Limit: 2, Offset: 4})
	if g := ids(es); !reflect.DeepEqual(g, []string{"e1"}) || more {
		t.Errorf("last page: %v more=%v", g, more)
	}

	types, err := st.AdminEventTypes(ctx)
	if err != nil || !reflect.DeepEqual(types, []string{"availability", "rates"}) {
		t.Errorf("types = %v, %v", types, err)
	}

	e, err := st.AdminEvent(ctx, "kwentra", sums["e2"])
	if err != nil {
		t.Fatal(err)
	}
	if e.SourceEventID != "e2" || e.Body != `{"event_id":"e2"}` || e.HotelName != "Alpha" || e.SHA256 != sums["e2"] || e.Size != len(e.Body) {
		t.Errorf("event = %+v", e)
	}
	if e, err := st.AdminEvent(ctx, "kwentra", strings.ToUpper(sums["e1"])); err != nil || e.SourceEventID != "e1" {
		t.Errorf("upper-case hash: %+v %v", e, err)
	}
	for _, k := range [][2]string{
		{"other", sums["e1"]}, {"kwentra", strings.Repeat("00", 32)}, {"kwentra", "zz"}, {"kwentra", sums["e1"][:62]},
		{"kwentra", sums["e1"] + "00"}, {"kwentra", ""},
	} {
		if _, err := st.AdminEvent(ctx, k[0], k[1]); !errors.Is(err, store.ErrNotFound) {
			t.Errorf("AdminEvent(%q, %q): %v; want ErrNotFound", k[0], k[1], err)
		}
	}
}

func TestAdminStopSale(t *testing.T) {
	url, conn := migrated(t)
	st := openStore(t, url)
	ctx := ctxT(t)
	h := admHotel(t, conn, "Alpha", "1", "JP1", []byte{1}, true)
	empty := admHotel(t, conn, "Beta", "2", "JP2", nil, false)
	exec(t, conn, `INSERT INTO channel_manager.room_maps VALUES ($1, 'DBL', '3'), ($1, 'SGL', '1'), ($1, 'TWN', '3')`, h)
	ins := func(room, night string, closed bool, applied any, attempts int) {
		exec(t, conn, `INSERT INTO channel_manager.stop_sale_days (hotel_id, target_room_code, night, closed, applied_closed, reason, attempts)
			VALUES ($1, $2, $3::date, $4, $5, 'r', $6)`, h, room, night, closed, applied, attempts)
	}
	var today time.Time
	if err := conn.QueryRow(ctx, "SELECT current_date::timestamp").Scan(&today); err != nil {
		t.Fatal(err)
	}
	d := func(n int) string { return today.AddDate(0, 0, n).Format(time.DateOnly) }
	ins("DBL", d(-1), true, true, 0)   // past closed: not ahead
	ins("DBL", d(0), true, nil, 0)     // closed ahead, pending
	ins("DBL", d(1), true, true, 0)    // closed ahead, written
	ins("DBL", d(2), false, true, 2)   // reopen pending, failing
	ins("OLD", d(3), true, false, 1)   // unmapped room, pending, failing, ahead
	ins("SGL", d(30), false, false, 0) // open, written

	hs, err := st.AdminStopSaleHotels(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if len(hs) != 2 {
		t.Fatalf("hotels %+v", hs)
	}
	a := hs[0]
	if a.HotelID != h || a.ClosedAhead != 3 || a.Pending != 3 || a.Failing != 2 || a.LastChange == nil || !a.Enabled {
		t.Errorf("Alpha = %+v; want closed_ahead 3, pending 3, failing 2", a)
	}
	if b := hs[1]; b.HotelID != empty || b.ClosedAhead != 0 || b.Pending != 0 || b.Failing != 0 || b.LastChange != nil {
		t.Errorf("Beta = %+v; want zeros", b)
	}
	o, err := st.AdminOverview(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if o.StopSalePending != 3 {
		t.Errorf("overview stop_sale_pending = %d; want 3", o.StopSalePending)
	}

	rooms, days, err := st.AdminStopSaleDays(ctx, h, d(0), d(2))
	if err != nil {
		t.Fatal(err)
	}
	wantRooms := []store.AdminMap{{"DBL", "3"}, {"OLD", ""}, {"SGL", "1"}, {"TWN", "3"}}
	if !reflect.DeepEqual(rooms, wantRooms) {
		t.Errorf("rooms = %v; want %v", rooms, wantRooms)
	}
	var got []string
	for _, x := range days {
		got = append(got, x.RoomCode+"/"+x.Night)
	}
	if want := []string{"DBL/" + d(0), "DBL/" + d(1), "DBL/" + d(2)}; !reflect.DeepEqual(got, want) {
		t.Errorf("days = %v; want %v (inclusive range)", got, want)
	}
	if days[0].AppliedClosed != nil || days[1].AppliedClosed == nil || !*days[1].AppliedClosed {
		t.Errorf("applied_closed = %v / %v", days[0].AppliedClosed, days[1].AppliedClosed)
	}
	if _, days, _ := st.AdminStopSaleDays(ctx, h, d(3), d(3)); len(days) != 1 || days[0].RoomCode != "OLD" {
		t.Errorf("single night = %+v", days)
	}
	if rooms, days, err := st.AdminStopSaleDays(ctx, empty, d(0), d(90)); err != nil || len(rooms) != 0 || len(days) != 0 || days == nil {
		t.Errorf("hotel without rows: %v %v %v", rooms, days, err)
	}
}

func TestAdminOverview(t *testing.T) {
	url, conn := migrated(t)
	st := openStore(t, url)
	ctx := ctxT(t)
	o, err := st.AdminOverview(ctx)
	if err != nil {
		t.Fatalf("empty database: %v", err)
	}
	if o != (store.AdminOverview{}) {
		t.Errorf("empty database overview = %+v; want zeros", o)
	}
	h := admHotel(t, conn, "A", "1", "JP1", []byte{1}, true)
	admHotel(t, conn, "B", "2", "JP2", nil, false)
	insertRoom(t, conn, "W1", 1, h, roomJSON, "active")
	insertRoom(t, conn, "W2", 1, h, roomJSON, "active")
	insertRoom(t, conn, "B1", 1, h, roomJSON, "active")
	blockRoom(t, conn, "B1", 1)
	old := time.Date(2026, 1, 1, 0, 0, 0, 0, time.UTC)
	exec(t, conn, `UPDATE channel_manager.reservations SET desired_at = $1 WHERE booking_code = 'W2'`, old)
	exec(t, conn, `UPDATE channel_manager.reservations SET desired_at = $1::timestamptz - interval '1 day',
		blocked_desired_at = $1::timestamptz - interval '1 day' WHERE booking_code = 'B1'`, old)
	exec(t, conn, `INSERT INTO channel_manager.incidents (kind, priority, detail) VALUES ('a','high','d'), ('b','normal','d')`)
	exec(t, conn, `INSERT INTO channel_manager.incidents (kind, priority, detail, resolved_at) VALUES ('c','high','d', now())`)
	exec(t, conn, `INSERT INTO channel_manager.booking_cursor (fetched_at, booking_code) VALUES ($1, 'BK-77')`, old)
	evAt := time.Date(2026, 2, 2, 0, 0, 0, 0, time.UTC)
	exec(t, conn, `INSERT INTO channel_manager.inbound_events (source, source_event_id, body_sha256, hub_event_id, body, received_at)
		VALUES ('k','e1','\x01','h','\x00', $1), ('k','e2','\x02','h','\x00', $1::timestamptz + interval '1 hour')`, evAt)
	exec(t, conn, `INSERT INTO channel_manager.inbound_events (source, source_event_id, body_sha256, hub_event_id, body, received_at, applied_at)
		VALUES ('k','e0','\x03','h','\x00', $1::timestamptz - interval '1 day', now())`, evAt)

	o, err = st.AdminOverview(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if o.HotelsEnabled != 1 || o.HotelsTotal != 2 || o.ReservationsWaiting != 2 || o.ReservationsBlocked != 1 ||
		o.IncidentsOpen != 2 || o.IncidentsOpenHigh != 1 || o.EventsPending != 2 || o.CursorBookingCode != "BK-77" {
		t.Errorf("overview = %+v", o)
	}
	if o.OldestWaitingAt == nil || !o.OldestWaitingAt.Equal(old) {
		t.Errorf("oldest waiting = %v; want %v (blocked rooms do not count)", o.OldestWaitingAt, old)
	}
	if o.OldestEventAt == nil || !o.OldestEventAt.Equal(evAt) {
		t.Errorf("oldest event = %v; want %v (applied events do not count)", o.OldestEventAt, evAt)
	}
	if o.CursorFetchedAt == nil || !o.CursorFetchedAt.Equal(old) {
		t.Errorf("cursor fetched = %v", o.CursorFetchedAt)
	}
}
