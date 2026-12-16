//go:build dbtest

package events_test

import (
	"context"
	"net/http"
	"net/http/httptest"
	"os"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/arabiabeds/channel-manager/internal/events"
	"github.com/arabiabeds/channel-manager/internal/kwentra/adapter"
	"github.com/arabiabeds/channel-manager/internal/store"
)

// e2eDB returns TEST_DATABASE_URL and a connection, dropping schema
// channel_manager before and after. It must only point at a throwaway database.
func e2eDB(t *testing.T) (string, *pgx.Conn) {
	t.Helper()
	url := os.Getenv("TEST_DATABASE_URL")
	if url == "" {
		t.Fatal("TEST_DATABASE_URL is not set; DB tests need a throwaway Postgres (see go test -tags dbtest)")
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
		if _, err := conn.Exec(c, "DROP SCHEMA IF EXISTS channel_manager CASCADE"); err != nil {
			t.Errorf("drop schema: %v", err)
		}
		if _, err := conn.Exec(c, "DROP TABLE IF EXISTS public.goose_db_version"); err != nil {
			t.Errorf("drop public goose table: %v", err)
		}
	}
	drop()
	t.Cleanup(func() {
		drop()
		_ = conn.Close(context.Background())
	})
	return url, conn
}

const e2eAvail = `{"event_id":"13702195382051877","tenant_id":1478,"data_type":"availability","event_time":"2026-11-23T09:42:15.004211Z",
 "data":{"tenant_id":1478,"inventory_counts":[{"from_date":"2026-12-01","to_date":"2026-12-04","avail":6,"room_type":3,"channel":7},{"from_date":"2026-12-05","to_date":"2026-12-05","avail":0,"room_type":3,"channel":7}]}}`

const e2eRates = `{"event_id":"13702195382049516","tenant_id":1478,"data_type":"rate_plans","event_time":"2026-11-23T09:41:07.123456Z",
 "data":{"tenant_id":1478,"rates":[{"id":5521,"rate":25,"room_types":[3,4],"start_date":"2026-12-01","end_date":"2026-12-20","rate_for_1_adult":90.0,"_2_adults":120.0,"_3_adults":150.0,"_4_adults":0.0,"_5_adults":0.0,"_6_adults":0.0,"child_range_1":0.0,"child_range_2":15.0,"child_range_3":25.0,"channels":[2,7],"currency":"USD"}]}}`

const e2eOther = `{"event_id":"13702195382059999","tenant_id":9999,"data_type":"availability","event_time":"2026-11-23T09:43:00.000001Z",
 "data":{"tenant_id":9999,"inventory_counts":[{"from_date":"2026-12-01","to_date":"2026-12-04","avail":0,"room_type":3,"channel":7}]}}`

func TestEndToEnd(t *testing.T) {
	url, conn := e2eDB(t)
	ctx, cancel := context.WithTimeout(context.Background(), 60*time.Second)
	defer cancel()
	if err := store.Migrate(ctx, url); err != nil {
		t.Fatalf("Migrate: %v", err)
	}
	st, err := store.Open(ctx, url)
	if err != nil {
		t.Fatalf("Open: %v", err)
	}
	defer st.Close()

	q := func(sql string, args ...any) int {
		t.Helper()
		var n int
		if err := conn.QueryRow(ctx, sql, args...).Scan(&n); err != nil {
			t.Fatalf("%s: %v", sql, err)
		}
		return n
	}
	var hotel int64
	if err := conn.QueryRow(ctx, `INSERT INTO channel_manager.hotels
		(name, source, source_hotel_ref, target_hotel_code, source_settings)
		VALUES ('Hotel', 'kwentra', '1478', 'JP1', '{"channel_id":7,"country":"SA"}') RETURNING id`).Scan(&hotel); err != nil {
		t.Fatal(err)
	}
	if _, err := conn.Exec(ctx, `INSERT INTO channel_manager.room_maps (hotel_id, target_room_code, source_room_ref)
		VALUES ($1, 'JA', '3')`, hotel); err != nil {
		t.Fatal(err)
	}

	sources := map[string]events.Source{"kwentra": adapter.Events{}}
	h := events.Handler(st, sources, hubToken, discard())
	ap := events.NewApplier(st, sources, discard())
	post := func(body, hubID string) {
		t.Helper()
		r := httptest.NewRequest(http.MethodPost, "/hub/events", strings.NewReader(body))
		r.Header.Set("Authorization", "Bearer "+hubToken)
		r.Header.Set("X-Hub-Source", "kwentra")
		r.Header.Set("X-Hub-Event-Id", hubID)
		rec := httptest.NewRecorder()
		h.ServeHTTP(rec, r)
		if rec.Code != http.StatusOK {
			t.Fatalf("POST %s = %d; want 200", hubID, rec.Code)
		}
	}
	runOnce := func() {
		t.Helper()
		if err := ap.RunOnce(ctx); err != nil {
			t.Fatalf("RunOnce: %v", err)
		}
	}

	post(e2eAvail, "hub-1")
	post(e2eAvail, "hub-2") // redelivery with a new hub id
	if n := q(`SELECT count(*) FROM channel_manager.inbound_events`); n != 1 {
		t.Fatalf("%d inbound_events rows after a redelivery; want 1", n)
	}
	runOnce()
	for _, c := range []struct {
		from, to string
		avail, n int
	}{{"2026-12-01", "2026-12-04", 6, 4}, {"2026-12-05", "2026-12-05", 0, 1}} {
		if n := q(`SELECT count(*) FROM channel_manager.ari_avail WHERE hotel_id = $1 AND source_room_ref = '3'
			AND night BETWEEN $2::date AND $3::date AND avail = $4`, hotel, c.from, c.to, c.avail); n != c.n {
			t.Errorf("ari_avail %s..%s = %d: %d rows; want %d", c.from, c.to, c.avail, n, c.n)
		}
	}
	if n := q(`SELECT count(*) FROM channel_manager.ari_avail`); n != 5 {
		t.Errorf("%d ari_avail rows; want 5", n)
	}
	if n := q(`SELECT count(*) FROM channel_manager.stop_sale_days WHERE hotel_id = $1 AND target_room_code = 'JA'
		AND night = '2026-12-05' AND closed`, hotel); n != 1 {
		t.Errorf("closed stop_sale_days rows for 2026-12-05: %d; want 1", n)
	}
	// changed_at is the source's event time, not the moment it was applied.
	if n := q(`SELECT count(*) FROM channel_manager.stop_sale_days WHERE night = '2026-12-05'
		AND abs(extract(epoch FROM changed_at - '2026-11-23T09:42:15.004211Z'::timestamptz)) < 1`); n != 1 {
		t.Errorf("stop_sale_days 2026-12-05 changed_at is not the event time (%d matching rows)", n)
	}
	if n := q(`SELECT count(*) FROM channel_manager.stop_sale_days`); n != 1 {
		t.Errorf("%d stop_sale_days rows; want 1", n)
	}
	if n := q(`SELECT count(*) FROM channel_manager.inbound_events WHERE source_event_id = '13702195382051877' AND applied_at IS NOT NULL`); n != 1 {
		t.Errorf("availability event applied rows: %d; want 1", n)
	}

	post(e2eRates, "hub-3")
	runOnce()
	for _, room := range []string{"3", "4"} {
		if n := q(`SELECT count(*) FROM channel_manager.ari_rates WHERE hotel_id = $1 AND source_rate_ref = '25'
			AND source_room_ref = $2 AND night BETWEEN '2026-12-01' AND '2026-12-20'
			AND adults_2 = 120 AND child_2 = 15`, hotel, room); n != 20 {
			t.Errorf("ari_rates room %s: %d rows with adults_2 = 120, child_2 = 15; want 20", room, n)
		}
	}
	if n := q(`SELECT count(*) FROM channel_manager.ari_rates`); n != 40 {
		t.Errorf("%d ari_rates rows; want 40", n)
	}

	post(e2eOther, "hub-4")
	runOnce()
	if n := q(`SELECT count(*) FROM channel_manager.inbound_events WHERE applied_at IS NULL`); n != 0 {
		t.Errorf("%d events not applied; want 0", n)
	}
	if n := q(`SELECT count(*) FROM channel_manager.ari_avail`); n != 5 {
		t.Errorf("%d ari_avail rows after the unknown hotel's event; want 5", n)
	}
	if n := q(`SELECT count(*) FROM channel_manager.ari_rates`); n != 40 {
		t.Errorf("%d ari_rates rows after the unknown hotel's event; want 40", n)
	}
	if n := q(`SELECT count(*) FROM channel_manager.incidents`); n != 0 {
		t.Errorf("%d incidents; want 0", n)
	}
}
