//go:build dbtest

package reader_test

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/arabiabeds/channel-manager/internal/reader"
	"github.com/arabiabeds/channel-manager/internal/store"
)

// e2eDB returns TEST_DATABASE_URL and a connection, dropping schemas
// channel_manager and raw before and after the test. It must only ever point
// at a throwaway database.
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

func TestRunOnceEndToEnd(t *testing.T) {
	url, conn := e2eDB(t)
	ctx, cancel := context.WithTimeout(context.Background(), 60*time.Second)
	defer cancel()

	if err := store.Migrate(ctx, url); err != nil {
		t.Fatalf("Migrate: %v", err)
	}
	if _, err := conn.Exec(ctx, `CREATE SCHEMA IF NOT EXISTS raw;
		CREATE TABLE raw.jpr_bookings (booking_code text PRIMARY KEY, book_date timestamptz, payload text,
		fetched_at timestamptz NOT NULL DEFAULT now())`); err != nil {
		t.Fatalf("create archive: %v", err)
	}
	var hotelID int64
	if err := conn.QueryRow(ctx, `INSERT INTO channel_manager.hotels (name, source, source_hotel_ref, target_hotel_code)
		VALUES ('Test Hotel', 'kwentra', 'tenant-1', 'JP03334W') RETURNING id`).Scan(&hotelID); err != nil {
		t.Fatal(err)
	}

	st, err := store.Open(ctx, url)
	if err != nil {
		t.Fatalf("Open: %v", err)
	}
	defer st.Close()
	r := reader.New(st, discard())

	if err := st.InitBookingCursor(ctx); err != nil {
		t.Fatal(err)
	}
	// The cursor starts at now; move it back so the rows below are after it.
	var start time.Time
	if err := conn.QueryRow(ctx, `SELECT now() - interval '1 hour'`).Scan(&start); err != nil {
		t.Fatal(err)
	}
	if err := st.SetBookingCursor(ctx, start, ""); err != nil {
		t.Fatal(err)
	}

	cancelled := sample(t, "booking_own_contract_cancelled.xml")
	ok := mustReplace(t, cancelled, `Status="CA" LineDate`, `Status="OK" LineDate`)
	ok = mustReplace(t, ok, `LineCancelled="True"`, `LineCancelled="False"`)
	h2h := sample(t, "booking_h2h_one_room.xml")

	upsert := func(code, payload, fetchedAt string) {
		t.Helper()
		if _, err := conn.Exec(ctx, `INSERT INTO raw.jpr_bookings (booking_code, payload, fetched_at)
			VALUES ($1, $2, `+fetchedAt+`)
			ON CONFLICT (booking_code) DO UPDATE SET payload = EXCLUDED.payload, fetched_at = EXCLUDED.fetched_at`,
			code, payload); err != nil {
			t.Fatal(err)
		}
	}
	upsert("63V3F5", ok, "now() - interval '1 minute'")
	upsert("31QJBD", h2h, "now() - interval '50 seconds'")

	if err := r.RunOnce(ctx); err != nil {
		t.Fatalf("first RunOnce: %v", err)
	}

	type res struct {
		seq                                    int
		hotel                                  int64
		status, room, board, contract, checkIn string
		lineID                                 string
		roomIndex                              int
		desiredAt                              time.Time
	}
	get := func(code string) []res {
		t.Helper()
		rows, err := conn.Query(ctx, `SELECT seq, hotel_id, desired_status, desired->>'room_code', desired->>'board_code',
			desired->>'contract_id', desired->>'check_in', line_id, room_index, desired_at
			FROM channel_manager.reservations WHERE booking_code = $1 ORDER BY seq`, code)
		if err != nil {
			t.Fatal(err)
		}
		defer rows.Close()
		var out []res
		for rows.Next() {
			var x res
			if err := rows.Scan(&x.seq, &x.hotel, &x.status, &x.room, &x.board, &x.contract, &x.checkIn, &x.lineID, &x.roomIndex, &x.desiredAt); err != nil {
				t.Fatal(err)
			}
			out = append(out, x)
		}
		if err := rows.Err(); err != nil {
			t.Fatal(err)
		}
		return out
	}

	got := get("63V3F5")
	if len(got) != 1 {
		t.Fatalf("63V3F5 rows = %+v; want 1", got)
	}
	g := got[0]
	if g.seq != 1 || g.status != "active" || g.hotel != hotelID || g.room != "195171" || g.board != "AD" ||
		g.contract != "2778" || g.checkIn != "2026-09-24" || g.lineID != "176076" || g.roomIndex != 0 {
		t.Errorf("row = %+v; want seq 1 active hotel %d room 195171 AD contract 2778 check_in 2026-09-24 line 176076 index 0", g, hotelID)
	}
	if h := get("31QJBD"); len(h) != 0 {
		t.Errorf("h2h booking (hotel not connected) created rows: %+v", h)
	}
	var total int
	if err := conn.QueryRow(ctx, `SELECT count(*) FROM channel_manager.reservations`).Scan(&total); err != nil || total != 1 {
		t.Errorf("reservations count = %d (%v); want 1", total, err)
	}

	// The cancelled version arrives later, still older than 10 s.
	upsert("63V3F5", cancelled, "now() - interval '30 seconds'")
	// A row fetched just now must wait.
	fresh := mustReplace(t, ok, `BookingCode="63V3F5"`, `BookingCode="FRESH1"`)
	upsert("FRESH1", fresh, "now()")

	if err := r.RunOnce(ctx); err != nil {
		t.Fatalf("second RunOnce: %v", err)
	}
	got = get("63V3F5")
	if len(got) != 1 || got[0].status != "cancelled" || got[0].seq != 1 {
		t.Fatalf("after cancel: %+v; want one row, seq 1, cancelled", got)
	}
	if !got[0].desiredAt.After(g.desiredAt) {
		t.Errorf("desired_at did not move: %v -> %v", g.desiredAt, got[0].desiredAt)
	}
	if f := get("FRESH1"); len(f) != 0 {
		t.Errorf("row fetched now() was picked up: %+v", f)
	}
	var freshAt time.Time
	if err := conn.QueryRow(ctx, `SELECT fetched_at FROM raw.jpr_bookings WHERE booking_code = 'FRESH1'`).Scan(&freshAt); err != nil {
		t.Fatal(err)
	}
	curAt, curCode, err := st.BookingCursor(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if !curAt.Before(freshAt) && !(curAt.Equal(freshAt) && curCode < "FRESH1") {
		t.Errorf("cursor (%v, %q) moved past the fresh row (%v, FRESH1)", curAt, curCode, freshAt)
	}
	if curCode != "63V3F5" {
		t.Errorf("cursor code = %q; want 63V3F5 (last processed row)", curCode)
	}
}
