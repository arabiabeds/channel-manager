//go:build dbtest

package store_test

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"reflect"
	"strings"
	"sync"
	"testing"
	"time"
	"unicode/utf8"

	"github.com/jackc/pgx/v5"

	"github.com/arabiabeds/channel-manager/internal/store"
)

// relayHotel inserts an enabled hotel with sealed-looking credentials.
func relayHotel(t *testing.T, conn *pgx.Conn, ref, code, settings string, creds []byte) int64 {
	t.Helper()
	var id int64
	if err := conn.QueryRow(ctxT(t), `INSERT INTO channel_manager.hotels
		(name, source, source_hotel_ref, target_hotel_code, source_settings, source_credentials_enc, enabled)
		VALUES ('Hotel', 'kwentra', $1, $2, $3::jsonb, $4, true) RETURNING id`,
		ref, code, settings, creds).Scan(&id); err != nil {
		t.Fatalf("insert hotel %s/%s: %v", ref, code, err)
	}
	return id
}

// insertRoom inserts a reservations row; desired is JSON text.
func insertRoom(t *testing.T, conn *pgx.Conn, code string, seq int, hotel int64, desired, status string) {
	t.Helper()
	if _, err := conn.Exec(ctxT(t), `INSERT INTO channel_manager.reservations
		(booking_code, seq, hotel_id, line_id, room_index, desired, desired_status)
		VALUES ($1, $2, $3, $4, 0, $5::jsonb, $6)`, code, seq, hotel, fmt.Sprintf("L%d", seq), desired, status); err != nil {
		t.Fatalf("insert room %s-%d: %v", code, seq, err)
	}
}

func exec(t *testing.T, conn *pgx.Conn, sql string, args ...any) {
	t.Helper()
	if _, err := conn.Exec(ctxT(t), sql, args...); err != nil {
		t.Fatalf("%s: %v", sql, err)
	}
}

func dueKeys(t *testing.T, st *store.Store, limit int) []string {
	t.Helper()
	jobs, err := st.DueRelayJobs(ctxT(t), limit)
	if err != nil {
		t.Fatalf("DueRelayJobs: %v", err)
	}
	var out []string
	for _, j := range jobs {
		out = append(out, fmt.Sprintf("%s-%d", j.BookingCode, j.Seq))
	}
	return out
}

func isDue(t *testing.T, st *store.Store, key string) bool {
	t.Helper()
	for _, k := range dueKeys(t, st, 1000) {
		if k == key {
			return true
		}
	}
	return false
}

func jsonEqual(t *testing.T, a, b []byte) bool {
	t.Helper()
	var x, y any
	if err := json.Unmarshal(a, &x); err != nil {
		t.Fatalf("unmarshal %s: %v", a, err)
	}
	if err := json.Unmarshal(b, &y); err != nil {
		t.Fatalf("unmarshal %s: %v", b, err)
	}
	return reflect.DeepEqual(x, y)
}

const roomJSON = `{"room_code":"DBL","board_code":"BB","check_in":"2027-01-10","check_out":"2027-01-12"}`

func TestDueRelayJobsSelection(t *testing.T) {
	url, conn := migrated(t)
	st := openStore(t, url)
	h := relayHotel(t, conn, "1", "JP1", "{}", []byte{1})
	off := relayHotel(t, conn, "2", "JP2", "{}", []byte{1})

	// New active row: due.
	insertRoom(t, conn, "NEW", 1, h, roomJSON, "active")
	// Applied equal, same status: not due.
	insertRoom(t, conn, "SAME", 1, h, roomJSON, "active")
	exec(t, conn, `UPDATE channel_manager.reservations SET applied = desired, applied_status = 'active' WHERE booking_code = 'SAME'`)
	// Applied equal but written with another key order: not due.
	insertRoom(t, conn, "ORDER", 1, h, `{"a":1,"b":{"x":1,"y":2}}`, "active")
	exec(t, conn, `UPDATE channel_manager.reservations SET applied = '{"b":{"y":2,"x":1},"a":1}'::jsonb, applied_status = 'active' WHERE booking_code = 'ORDER'`)
	// Cancelled and applied cancelled, JSON differs: not due.
	insertRoom(t, conn, "CXL", 1, h, roomJSON, "cancelled")
	exec(t, conn, `UPDATE channel_manager.reservations SET applied = '{"room_code":"OTHER"}', applied_status = 'cancelled' WHERE booking_code = 'CXL'`)
	// Active with applied JSON different: due.
	insertRoom(t, conn, "DIFF", 1, h, roomJSON, "active")
	exec(t, conn, `UPDATE channel_manager.reservations SET applied = '{"room_code":"OTHER"}', applied_status = 'active' WHERE booking_code = 'DIFF'`)
	// Status differs (applied active, desired cancelled): due.
	insertRoom(t, conn, "TOCXL", 1, h, roomJSON, "cancelled")
	exec(t, conn, `UPDATE channel_manager.reservations SET applied = desired, applied_status = 'active' WHERE booking_code = 'TOCXL'`)
	// Disabled hotel: not returned.
	insertRoom(t, conn, "OFF", 1, off, roomJSON, "active")
	exec(t, conn, `UPDATE channel_manager.hotels SET enabled = false WHERE id = $1`, off)
	// next_attempt_at in the future: not due.
	insertRoom(t, conn, "LATER", 1, h, roomJSON, "active")
	exec(t, conn, `UPDATE channel_manager.reservations SET next_attempt_at = now() + interval '1 hour' WHERE booking_code = 'LATER'`)
	// Blocked at current desired_at: not due.
	insertRoom(t, conn, "BLK", 1, h, roomJSON, "active")
	exec(t, conn, `UPDATE channel_manager.reservations SET blocked_desired_at = desired_at, blocked_reason = 'look' WHERE booking_code = 'BLK'`)

	got := map[string]bool{}
	for _, k := range dueKeys(t, st, 1000) {
		got[k] = true
	}
	want := map[string]bool{"NEW-1": true, "DIFF-1": true, "TOCXL-1": true}
	if !reflect.DeepEqual(got, want) {
		t.Errorf("due = %v; want %v", got, want)
	}

	// Blocked row becomes due when desired_at changes.
	exec(t, conn, `UPDATE channel_manager.reservations SET desired_at = desired_at + interval '1 second' WHERE booking_code = 'BLK'`)
	if !isDue(t, st, "BLK-1") {
		t.Error("blocked row not due after desired_at changed")
	}
}

func TestDueRelayJobsOrderAndLimit(t *testing.T) {
	url, conn := migrated(t)
	st := openStore(t, url)
	h := relayHotel(t, conn, "1", "JP1", "{}", []byte{1})

	insertRoom(t, conn, "B", 2, h, roomJSON, "active")
	insertRoom(t, conn, "B", 1, h, roomJSON, "active")
	insertRoom(t, conn, "A", 1, h, roomJSON, "active")
	insertRoom(t, conn, "C", 1, h, roomJSON, "active")
	base := time.Date(2026, 1, 1, 0, 0, 0, 0, time.UTC)
	exec(t, conn, `UPDATE channel_manager.reservations SET desired_at = $1`, base)
	exec(t, conn, `UPDATE channel_manager.reservations SET desired_at = $1 WHERE booking_code = 'C'`, base.Add(-time.Hour))

	if got, want := dueKeys(t, st, 10), []string{"C-1", "A-1", "B-1", "B-2"}; !reflect.DeepEqual(got, want) {
		t.Errorf("order = %v; want %v", got, want)
	}
	if got, want := dueKeys(t, st, 2), []string{"C-1", "A-1"}; !reflect.DeepEqual(got, want) {
		t.Errorf("limit 2 = %v; want %v", got, want)
	}
}

func TestDueRelayJobsFields(t *testing.T) {
	url, conn := migrated(t)
	st := openStore(t, url)
	creds := []byte{9, 8, 7, 0, 255}
	h := relayHotel(t, conn, "1478", "JP1", `{"channel_id": 7, "country": "SA"}`, creds)
	exec(t, conn, `INSERT INTO channel_manager.room_maps VALUES ($1, 'DBL', '3')`, h)
	exec(t, conn, `INSERT INTO channel_manager.rate_maps VALUES ($1, 'BB', '5')`, h)

	insertRoom(t, conn, "FULL", 1, h, roomJSON, "active")
	at := time.Date(2026, 3, 4, 5, 6, 7, 0, time.UTC)
	exec(t, conn, `UPDATE channel_manager.reservations SET applied = '{"room_code":"OLD"}', applied_status = 'cancelled',
		source_ref = '15646', source_state = '{"profile_id": 8812}', attempts = 2, desired_at = $1
		WHERE booking_code = 'FULL'`, at)
	insertRoom(t, conn, "BARE", 1, h, `{"room_code":"SGL","board_code":"HB"}`, "cancelled")
	exec(t, conn, `UPDATE channel_manager.reservations SET desired_at = $1 WHERE booking_code = 'BARE'`, at.Add(time.Hour))

	jobs, err := st.DueRelayJobs(ctxT(t), 10)
	if err != nil {
		t.Fatal(err)
	}
	if len(jobs) != 2 {
		t.Fatalf("got %d jobs; want 2", len(jobs))
	}
	j := jobs[0]
	if j.BookingCode != "FULL" || j.Seq != 1 || j.HotelID != h {
		t.Errorf("key = %s/%d/%d", j.BookingCode, j.Seq, j.HotelID)
	}
	if j.Source != "kwentra" || j.SourceHotelRef != "1478" {
		t.Errorf("Source/SourceHotelRef = %q/%q", j.Source, j.SourceHotelRef)
	}
	if !jsonEqual(t, j.SourceSettings, []byte(`{"channel_id": 7, "country": "SA"}`)) {
		t.Errorf("SourceSettings = %s", j.SourceSettings)
	}
	if !bytes.Equal(j.CredentialsEnc, creds) {
		t.Errorf("CredentialsEnc = %x; want %x", j.CredentialsEnc, creds)
	}
	if !jsonEqual(t, j.Desired, []byte(roomJSON)) {
		t.Errorf("Desired = %s", j.Desired)
	}
	if j.DesiredStatus != "active" || !j.DesiredAt.Equal(at) {
		t.Errorf("DesiredStatus/At = %q/%v", j.DesiredStatus, j.DesiredAt)
	}
	if j.Applied == nil || !jsonEqual(t, j.Applied, []byte(`{"room_code":"OLD"}`)) {
		t.Errorf("Applied = %s", j.Applied)
	}
	if j.AppliedStatus != "cancelled" || j.SourceRef != "15646" || j.Attempts != 2 {
		t.Errorf("AppliedStatus/SourceRef/Attempts = %q/%q/%d", j.AppliedStatus, j.SourceRef, j.Attempts)
	}
	if j.SourceState == nil || !jsonEqual(t, j.SourceState, []byte(`{"profile_id": 8812}`)) {
		t.Errorf("SourceState = %s", j.SourceState)
	}
	if j.SourceRoomRef != "3" || j.SourceRateRef != "5" {
		t.Errorf("SourceRoomRef/SourceRateRef = %q/%q; want 3/5", j.SourceRoomRef, j.SourceRateRef)
	}

	b := jobs[1]
	if b.BookingCode != "BARE" {
		t.Fatalf("second job = %s", b.BookingCode)
	}
	if b.Applied != nil || b.AppliedStatus != "" || b.SourceRef != "" || b.SourceState != nil || b.Attempts != 0 {
		t.Errorf("NULL fields: Applied=%s AppliedStatus=%q SourceRef=%q SourceState=%s Attempts=%d",
			b.Applied, b.AppliedStatus, b.SourceRef, b.SourceState, b.Attempts)
	}
	if b.SourceRoomRef != "" || b.SourceRateRef != "" {
		t.Errorf("unmapped refs = %q/%q; want empty", b.SourceRoomRef, b.SourceRateRef)
	}
	if b.DesiredStatus != "cancelled" {
		t.Errorf("DesiredStatus = %q", b.DesiredStatus)
	}
}

type relayRow struct {
	applied, sourceState     []byte
	appliedStatus, sourceRef *string
	attempts                 int
	nextAttempt              time.Time
	blockedAt                *time.Time
	blockedReason            *string
	desiredAt                time.Time
	dbNow                    time.Time
}

func readRow(t *testing.T, conn *pgx.Conn, code string, seq int) relayRow {
	t.Helper()
	var r relayRow
	if err := conn.QueryRow(ctxT(t), `SELECT applied, applied_status, source_ref, source_state, attempts,
		next_attempt_at, blocked_desired_at, blocked_reason, desired_at, now()
		FROM channel_manager.reservations WHERE booking_code = $1 AND seq = $2`, code, seq).Scan(
		&r.applied, &r.appliedStatus, &r.sourceRef, &r.sourceState, &r.attempts,
		&r.nextAttempt, &r.blockedAt, &r.blockedReason, &r.desiredAt, &r.dbNow); err != nil {
		t.Fatal(err)
	}
	return r
}

func TestRelayApplied(t *testing.T) {
	url, conn := migrated(t)
	st := openStore(t, url)
	ctx := ctxT(t)
	h := relayHotel(t, conn, "1", "JP1", "{}", []byte{1})
	insertRoom(t, conn, "B1", 1, h, roomJSON, "active")
	exec(t, conn, `UPDATE channel_manager.reservations SET attempts = 4, source_ref = 'old', source_state = '{"x":1}',
		blocked_desired_at = desired_at - interval '1 hour', blocked_reason = 'earlier' WHERE booking_code = 'B1'`)

	if err := st.RelayApplied(ctx, "B1", 1, []byte(roomJSON), "active", "15646", []byte(`{"profile_id": 8812}`)); err != nil {
		t.Fatalf("RelayApplied: %v", err)
	}
	r := readRow(t, conn, "B1", 1)
	if !jsonEqual(t, r.applied, []byte(roomJSON)) {
		t.Errorf("applied = %s", r.applied)
	}
	if r.appliedStatus == nil || *r.appliedStatus != "active" {
		t.Errorf("applied_status = %v", r.appliedStatus)
	}
	if r.sourceRef == nil || *r.sourceRef != "15646" {
		t.Errorf("source_ref = %v", r.sourceRef)
	}
	if !jsonEqual(t, r.sourceState, []byte(`{"profile_id": 8812}`)) {
		t.Errorf("source_state = %s", r.sourceState)
	}
	if r.attempts != 0 || r.blockedAt != nil || r.blockedReason != nil {
		t.Errorf("attempts=%d blocked=%v/%v; want 0 and cleared", r.attempts, r.blockedAt, r.blockedReason)
	}
	if isDue(t, st, "B1-1") {
		t.Error("row due after RelayApplied")
	}

	// Empty ref and nil state are stored as NULL.
	if err := st.RelayApplied(ctx, "B1", 1, []byte(roomJSON), "active", "", nil); err != nil {
		t.Fatal(err)
	}
	r = readRow(t, conn, "B1", 1)
	if r.sourceRef != nil || r.sourceState != nil {
		t.Errorf("source_ref=%v source_state=%s; want NULL", r.sourceRef, r.sourceState)
	}

	// Cancelled: not due either.
	insertRoom(t, conn, "B2", 1, h, roomJSON, "cancelled")
	if err := st.RelayApplied(ctx, "B2", 1, []byte(roomJSON), "cancelled", "", nil); err != nil {
		t.Fatal(err)
	}
	if r := readRow(t, conn, "B2", 1); r.appliedStatus == nil || *r.appliedStatus != "cancelled" {
		t.Errorf("applied_status = %v; want cancelled", r.appliedStatus)
	}
	if isDue(t, st, "B2-1") {
		t.Error("cancelled row due after RelayApplied")
	}
}

func TestRelayBlocked(t *testing.T) {
	url, conn := migrated(t)
	st := openStore(t, url)
	ctx := ctxT(t)
	h := relayHotel(t, conn, "1", "JP1", "{}", []byte{1})
	insertRoom(t, conn, "B1", 1, h, roomJSON, "active")
	exec(t, conn, `UPDATE channel_manager.reservations SET attempts = 5, source_ref = 'keep' WHERE booking_code = 'B1'`)
	desiredAt := readRow(t, conn, "B1", 1).desiredAt

	reason := strings.Repeat("ğü", 300) + "é" // 601 runes, 2 bytes each
	if err := st.RelayBlocked(ctx, "B1", 1, desiredAt, reason, "", nil); err != nil {
		t.Fatalf("RelayBlocked: %v", err)
	}
	r := readRow(t, conn, "B1", 1)
	if r.blockedAt == nil || !r.blockedAt.Equal(desiredAt) {
		t.Errorf("blocked_desired_at = %v; want %v", r.blockedAt, desiredAt)
	}
	if r.blockedReason == nil {
		t.Fatal("blocked_reason NULL")
	}
	if got := *r.blockedReason; utf8.RuneCountInString(got) != 500 || !utf8.ValidString(got) || got != string([]rune(reason)[:500]) {
		t.Errorf("blocked_reason: %d runes, valid=%v; want the first 500 runes", utf8.RuneCountInString(got), utf8.ValidString(got))
	}
	if r.attempts != 0 {
		t.Errorf("attempts = %d; want 0", r.attempts)
	}
	if r.sourceRef == nil || *r.sourceRef != "keep" {
		t.Errorf("source_ref = %v; want keep (not overwritten by empty)", r.sourceRef)
	}
	if isDue(t, st, "B1-1") {
		t.Error("row due after RelayBlocked")
	}

	short := "room DBL is not mapped"
	if err := st.RelayBlocked(ctx, "B1", 1, desiredAt, short, "15700", []byte(`{"profile_id": 1}`)); err != nil {
		t.Fatal(err)
	}
	r = readRow(t, conn, "B1", 1)
	if r.blockedReason == nil || *r.blockedReason != short {
		t.Errorf("blocked_reason = %v; want %q", r.blockedReason, short)
	}
	if r.sourceRef == nil || *r.sourceRef != "15700" {
		t.Errorf("source_ref = %v; want 15700", r.sourceRef)
	}
	if !jsonEqual(t, r.sourceState, []byte(`{"profile_id": 1}`)) {
		t.Errorf("source_state = %s", r.sourceState)
	}
}

func TestRelayRetry(t *testing.T) {
	url, conn := migrated(t)
	st := openStore(t, url)
	ctx := ctxT(t)
	h := relayHotel(t, conn, "1", "JP1", "{}", []byte{1})
	insertRoom(t, conn, "B1", 1, h, roomJSON, "active")
	exec(t, conn, `UPDATE channel_manager.reservations SET attempts = 2, source_ref = 'keep' WHERE booking_code = 'B1'`)

	if err := st.RelayRetry(ctx, "B1", 1, 10*time.Minute, "", nil); err != nil {
		t.Fatalf("RelayRetry: %v", err)
	}
	r := readRow(t, conn, "B1", 1)
	if r.attempts != 3 {
		t.Errorf("attempts = %d; want 3", r.attempts)
	}
	if d := r.nextAttempt.Sub(r.dbNow); d < 10*time.Minute-15*time.Second || d > 10*time.Minute+time.Second {
		t.Errorf("next_attempt_at - now() = %v; want about 10m", d)
	}
	if r.sourceRef == nil || *r.sourceRef != "keep" {
		t.Errorf("source_ref = %v; want keep", r.sourceRef)
	}
	if isDue(t, st, "B1-1") {
		t.Error("row due right after RelayRetry with a 10m delay")
	}
}

func TestDisableHotel(t *testing.T) {
	url, conn := migrated(t)
	st := openStore(t, url)
	h := relayHotel(t, conn, "1", "JP1", "{}", []byte{1})
	other := relayHotel(t, conn, "2", "JP2", "{}", []byte{1})
	if err := st.DisableHotel(ctxT(t), h); err != nil {
		t.Fatalf("DisableHotel: %v", err)
	}
	for id, want := range map[int64]bool{h: false, other: true} {
		var enabled bool
		if err := conn.QueryRow(ctxT(t), `SELECT enabled FROM channel_manager.hotels WHERE id = $1`, id).Scan(&enabled); err != nil {
			t.Fatal(err)
		}
		if enabled != want {
			t.Errorf("hotel %d enabled = %v; want %v", id, enabled, want)
		}
	}
}

func TestHotelTokens(t *testing.T) {
	url, conn := migrated(t)
	st := openStore(t, url)
	ctx := ctxT(t)
	h := insertHotel(t, conn, "1", "JP1")

	got, err := st.HotelTokens(ctx, h)
	if err != nil || got != nil {
		t.Fatalf("HotelTokens on NULL = %x, %v; want nil, nil", got, err)
	}
	if _, err := st.HotelTokens(ctx, h+100); !errors.Is(err, store.ErrHotelNotFound) {
		t.Errorf("HotelTokens(unknown) err = %v; want ErrHotelNotFound", err)
	}

	var seen [][]byte
	if err := st.ReplaceHotelTokens(ctx, h, func(cur []byte) ([]byte, error) {
		seen = append(seen, cur)
		return []byte("sealed-1"), nil
	}); err != nil {
		t.Fatalf("ReplaceHotelTokens: %v", err)
	}
	if len(seen) != 1 || seen[0] != nil {
		t.Errorf("fn saw %q; want nil", seen)
	}
	if got, err := st.HotelTokens(ctx, h); err != nil || string(got) != "sealed-1" {
		t.Errorf("HotelTokens = %q, %v; want sealed-1", got, err)
	}

	boom := errors.New("boom")
	err = st.ReplaceHotelTokens(ctx, h, func(cur []byte) ([]byte, error) {
		if string(cur) != "sealed-1" {
			t.Errorf("fn saw %q; want sealed-1", cur)
		}
		return []byte("never"), fmt.Errorf("wrapped: %w", boom)
	})
	if !errors.Is(err, boom) {
		t.Errorf("ReplaceHotelTokens err = %v; want errors.Is boom", err)
	}
	if got, _ := st.HotelTokens(ctx, h); string(got) != "sealed-1" {
		t.Errorf("after failing fn HotelTokens = %q; want sealed-1 unchanged", got)
	}
}

func TestReplaceHotelTokensSerializes(t *testing.T) {
	url, conn := migrated(t)
	st := openStore(t, url)
	ctx := ctxT(t)
	h := insertHotel(t, conn, "1", "JP1")
	if err := st.ReplaceHotelTokens(ctx, h, func([]byte) ([]byte, error) { return []byte("0"), nil }); err != nil {
		t.Fatal(err)
	}

	var mu sync.Mutex
	var seen []string
	entered := make(chan struct{})
	var once sync.Once
	fn := func(cur []byte) ([]byte, error) {
		mu.Lock()
		seen = append(seen, string(cur))
		mu.Unlock()
		once.Do(func() { close(entered) })
		time.Sleep(300 * time.Millisecond)
		return append(append([]byte{}, cur...), 'x'), nil
	}
	var wg sync.WaitGroup
	errs := make([]error, 2)
	wg.Add(1)
	go func() { defer wg.Done(); errs[0] = st.ReplaceHotelTokens(ctx, h, fn) }()
	<-entered
	wg.Add(1)
	go func() { defer wg.Done(); errs[1] = st.ReplaceHotelTokens(ctx, h, fn) }()
	wg.Wait()
	for i, err := range errs {
		if err != nil {
			t.Errorf("call %d: %v", i, err)
		}
	}
	if got, _ := st.HotelTokens(ctx, h); string(got) != "0xx" {
		t.Errorf("final value = %q; want 0xx (second fn must see the first's result)", got)
	}
	if !reflect.DeepEqual(seen, []string{"0", "0x"}) {
		t.Errorf("fn saw %q; want [0 0x]", seen)
	}
}
