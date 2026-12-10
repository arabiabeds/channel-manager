//go:build dbtest

package store_test

import (
	"context"
	"errors"
	"os"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"

	"github.com/arabiabeds/channel-manager/internal/store"
)

// dbURL returns TEST_DATABASE_URL and drops schema channel_manager before
// and after the test. It must only ever point at a throwaway database.
func dbURL(t *testing.T) (string, *pgx.Conn) {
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

func ctxT(t *testing.T) context.Context {
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	t.Cleanup(cancel)
	return ctx
}

func regclass(t *testing.T, conn *pgx.Conn, name string) bool {
	t.Helper()
	var found bool
	if err := conn.QueryRow(ctxT(t), "SELECT to_regclass($1) IS NOT NULL", name).Scan(&found); err != nil {
		t.Fatal(err)
	}
	return found
}

func TestMigrate(t *testing.T) {
	url, conn := dbURL(t)
	ctx := ctxT(t)

	if err := store.Migrate(ctx, url); err != nil {
		t.Fatalf("Migrate: %v", err)
	}
	if !regclass(t, conn, "channel_manager.inbound_events") {
		t.Fatal("channel_manager.inbound_events missing")
	}
	if !regclass(t, conn, "channel_manager.goose_db_version") {
		t.Error("goose version table not at channel_manager.goose_db_version")
	}
	if regclass(t, conn, "public.goose_db_version") {
		t.Error("goose version table created in public")
	}

	countVersions := func() int {
		var n int
		if err := conn.QueryRow(ctx, "SELECT count(*) FROM channel_manager.goose_db_version").Scan(&n); err != nil {
			t.Fatal(err)
		}
		return n
	}
	before := countVersions()
	if _, err := conn.Exec(ctx, `INSERT INTO channel_manager.inbound_events
		(source, source_event_id, body_sha256, hub_event_id, body) VALUES ('s','e','\x01','h','\x00')`); err != nil {
		t.Fatal(err)
	}
	if err := store.Migrate(ctx, url); err != nil {
		t.Fatalf("second Migrate: %v", err)
	}
	if after := countVersions(); after != before {
		t.Errorf("second Migrate changed version rows: %d -> %d", before, after)
	}
	var n int
	if err := conn.QueryRow(ctx, "SELECT count(*) FROM channel_manager.inbound_events").Scan(&n); err != nil || n != 1 {
		t.Errorf("data after second Migrate: n=%d err=%v; want 1 row kept", n, err)
	}
}

func TestMigrateWithExistingSchema(t *testing.T) {
	url, conn := dbURL(t)
	if _, err := conn.Exec(ctxT(t), "CREATE SCHEMA channel_manager"); err != nil {
		t.Fatal(err)
	}
	if err := store.Migrate(ctxT(t), url); err != nil {
		t.Fatalf("Migrate on existing empty schema: %v", err)
	}
}

func TestInboundEventsTable(t *testing.T) {
	url, conn := dbURL(t)
	ctx := ctxT(t)
	if err := store.Migrate(ctx, url); err != nil {
		t.Fatalf("Migrate: %v", err)
	}

	ins := func(source, id string, sha []byte) error {
		_, err := conn.Exec(ctx, `INSERT INTO channel_manager.inbound_events
			(source, source_event_id, body_sha256, hub_event_id, body) VALUES ($1,$2,$3,'hub-1',$4)`,
			source, id, sha, []byte(`{"x":1}`))
		return err
	}
	if err := ins("kwentra", "ev-1", []byte{1}); err != nil {
		t.Fatalf("first insert: %v", err)
	}
	if err := ins("kwentra", "ev-1", []byte{2}); err != nil {
		t.Fatalf("row differing only in body_sha256 rejected: %v", err)
	}
	if err := ins("other", "ev-1", []byte{1}); err != nil {
		t.Fatalf("row differing only in source rejected: %v", err)
	}
	err := ins("kwentra", "ev-1", []byte{1})
	var pgErr *pgconn.PgError
	if !errors.As(err, &pgErr) || pgErr.Code != "23505" {
		t.Fatalf("exact key repeat: err = %v; want unique violation 23505", err)
	}

	var recv time.Time
	var hotel, dtype *string
	var evTime, applied *time.Time
	if err := conn.QueryRow(ctx, `SELECT received_at, source_hotel_ref, data_type, event_time, applied_at
		FROM channel_manager.inbound_events WHERE source='kwentra' AND body_sha256='\x02'`).
		Scan(&recv, &hotel, &dtype, &evTime, &applied); err != nil {
		t.Fatal(err)
	}
	if d := time.Since(recv); d < -time.Minute || d > time.Minute {
		t.Errorf("received_at default = %v; want about now", recv)
	}
	if hotel != nil || dtype != nil || evTime != nil || applied != nil {
		t.Error("optional columns not NULL when omitted")
	}

	// NOT NULL columns.
	for _, q := range []string{
		`INSERT INTO channel_manager.inbound_events (source, source_event_id, body_sha256, body) VALUES ('a','b','\x01','\x00')`,
		`INSERT INTO channel_manager.inbound_events (source, source_event_id, body_sha256, hub_event_id) VALUES ('a','c','\x01','h')`,
	} {
		_, err := conn.Exec(ctx, q)
		if !errors.As(err, &pgErr) || pgErr.Code != "23502" {
			t.Errorf("%s: err = %v; want not_null_violation 23502", q, err)
		}
	}

	// Nullability from the catalog.
	wantNullable := map[string]bool{
		"source": false, "source_event_id": false, "body_sha256": false, "hub_event_id": false, "body": false,
		"received_at": false, "source_hotel_ref": true, "data_type": true, "event_time": true, "applied_at": true,
	}
	rows, err := conn.Query(ctx, `SELECT column_name, is_nullable = 'YES' FROM information_schema.columns
		WHERE table_schema='channel_manager' AND table_name='inbound_events'`)
	if err != nil {
		t.Fatal(err)
	}
	seen := 0
	for rows.Next() {
		var col string
		var nullable bool
		if err := rows.Scan(&col, &nullable); err != nil {
			t.Fatal(err)
		}
		if w, ok := wantNullable[col]; ok {
			seen++
			if w != nullable {
				t.Errorf("column %s nullable=%v; want %v", col, nullable, w)
			}
		}
	}
	if err := rows.Err(); err != nil {
		t.Fatal(err)
	}
	if seen != len(wantNullable) {
		t.Errorf("found %d of %d expected columns", seen, len(wantNullable))
	}

	// Primary key is exactly (source, source_event_id, body_sha256), in order.
	var pk string
	if err := conn.QueryRow(ctx, `SELECT string_agg(a.attname, ',' ORDER BY k.ord)
		FROM pg_index i
		CROSS JOIN LATERAL unnest(i.indkey) WITH ORDINALITY AS k(attnum, ord)
		JOIN pg_attribute a ON a.attrelid = i.indrelid AND a.attnum = k.attnum
		WHERE i.indrelid = 'channel_manager.inbound_events'::regclass AND i.indisprimary`).Scan(&pk); err != nil {
		t.Fatal(err)
	}
	if pk != "source,source_event_id,body_sha256" {
		t.Errorf("primary key = (%s); want (source,source_event_id,body_sha256)", pk)
	}
}

func TestOpen(t *testing.T) {
	url, _ := dbURL(t)
	st, err := store.Open(ctxT(t), url)
	if err != nil {
		t.Fatalf("Open: %v", err)
	}
	defer st.Close()
	if err := st.Ping(ctxT(t)); err != nil {
		t.Fatalf("Ping: %v", err)
	}
}

func TestOpenUnreachable(t *testing.T) {
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	st, err := store.Open(ctx, "postgres://u:p@127.0.0.1:1/db?sslmode=disable&connect_timeout=3")
	if err == nil {
		st.Close()
		t.Fatal("Open on an unreachable address returned a store")
	}
	if st != nil {
		t.Fatal("Open returned a store together with an error")
	}
}
