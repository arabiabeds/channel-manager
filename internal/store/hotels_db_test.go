//go:build dbtest

package store_test

import (
	"bytes"
	"errors"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"

	"github.com/arabiabeds/channel-manager/internal/store"
)

// migrated returns a connection to a freshly migrated throwaway database.
func migrated(t *testing.T) (string, *pgx.Conn) {
	t.Helper()
	url, conn := dbURL(t)
	if err := store.Migrate(ctxT(t), url); err != nil {
		t.Fatalf("Migrate: %v", err)
	}
	return url, conn
}

// insertHotel inserts a minimal hotel and returns its id.
func insertHotel(t *testing.T, conn *pgx.Conn, ref, code string) int64 {
	t.Helper()
	var id int64
	if err := conn.QueryRow(ctxT(t), `INSERT INTO channel_manager.hotels
		(name, source, source_hotel_ref, target_hotel_code) VALUES ('Hotel', 'kwentra', $1, $2) RETURNING id`,
		ref, code).Scan(&id); err != nil {
		t.Fatalf("insert hotel %s/%s: %v", ref, code, err)
	}
	return id
}

// wantCode fails the test unless err is a Postgres error with the given SQLSTATE.
func wantCode(t *testing.T, what string, err error, code string) {
	t.Helper()
	var pgErr *pgconn.PgError
	if !errors.As(err, &pgErr) || pgErr.Code != code {
		t.Errorf("%s: err = %v; want SQLSTATE %s", what, err, code)
	}
}

func primaryKey(t *testing.T, conn *pgx.Conn, table string) string {
	t.Helper()
	var pk string
	if err := conn.QueryRow(ctxT(t), `SELECT string_agg(a.attname, ',' ORDER BY k.ord)
		FROM pg_index i
		CROSS JOIN LATERAL unnest(i.indkey) WITH ORDINALITY AS k(attnum, ord)
		JOIN pg_attribute a ON a.attrelid = i.indrelid AND a.attnum = k.attnum
		WHERE i.indrelid = $1::regclass AND i.indisprimary`, table).Scan(&pk); err != nil {
		t.Fatal(err)
	}
	return pk
}

func TestHotelsDefaults(t *testing.T) {
	_, conn := migrated(t)
	ctx := ctxT(t)
	id := insertHotel(t, conn, "t-1", "JP1")

	var settings string
	var creds []byte
	var enabled bool
	var created time.Time
	if err := conn.QueryRow(ctx, `SELECT source_settings::text, source_credentials_enc, enabled, created_at
		FROM channel_manager.hotels WHERE id = $1`, id).Scan(&settings, &creds, &enabled, &created); err != nil {
		t.Fatal(err)
	}
	if settings != "{}" {
		t.Errorf("source_settings default = %s; want {}", settings)
	}
	if creds != nil {
		t.Errorf("source_credentials_enc default = %x; want NULL", creds)
	}
	if enabled {
		t.Error("enabled default = true; want false")
	}
	if d := time.Since(created); d < -time.Minute || d > time.Minute {
		t.Errorf("created_at default = %v; want about now", created)
	}

	_, err := conn.Exec(ctx, `INSERT INTO channel_manager.hotels
		(id, name, source, source_hotel_ref, target_hotel_code) VALUES (999, 'H', 'kwentra', 't-x', 'JPX')`)
	if err == nil {
		t.Error("explicit id accepted; want id GENERATED ALWAYS")
	}
}

func TestHotelsColumnChecks(t *testing.T) {
	_, conn := migrated(t)
	ctx := ctxT(t)

	cases := []struct {
		name string
		sql  string
		code string
	}{
		{"name NULL", `INSERT INTO channel_manager.hotels (name, source, source_hotel_ref, target_hotel_code) VALUES (NULL, 'kwentra', 'a', 'A')`, "23502"},
		{"source NULL", `INSERT INTO channel_manager.hotels (name, source, source_hotel_ref, target_hotel_code) VALUES ('H', NULL, 'a', 'A')`, "23502"},
		{"source unknown", `INSERT INTO channel_manager.hotels (name, source, source_hotel_ref, target_hotel_code) VALUES ('H', 'other', 'a', 'A')`, "23514"},
		{"source_hotel_ref NULL", `INSERT INTO channel_manager.hotels (name, source, source_hotel_ref, target_hotel_code) VALUES ('H', 'kwentra', NULL, 'A')`, "23502"},
		{"source_hotel_ref empty", `INSERT INTO channel_manager.hotels (name, source, source_hotel_ref, target_hotel_code) VALUES ('H', 'kwentra', '', 'A')`, "23514"},
		{"target_hotel_code NULL", `INSERT INTO channel_manager.hotels (name, source, source_hotel_ref, target_hotel_code) VALUES ('H', 'kwentra', 'a', NULL)`, "23502"},
		{"target_hotel_code empty", `INSERT INTO channel_manager.hotels (name, source, source_hotel_ref, target_hotel_code) VALUES ('H', 'kwentra', 'a', '')`, "23514"},
		{"source_settings NULL", `INSERT INTO channel_manager.hotels (name, source, source_hotel_ref, target_hotel_code, source_settings) VALUES ('H', 'kwentra', 'a', 'A', NULL)`, "23502"},
		{"source_settings array", `INSERT INTO channel_manager.hotels (name, source, source_hotel_ref, target_hotel_code, source_settings) VALUES ('H', 'kwentra', 'a', 'A', '[]')`, "23514"},
		{"source_settings number", `INSERT INTO channel_manager.hotels (name, source, source_hotel_ref, target_hotel_code, source_settings) VALUES ('H', 'kwentra', 'a', 'A', '1')`, "23514"},
		{"source_settings string", `INSERT INTO channel_manager.hotels (name, source, source_hotel_ref, target_hotel_code, source_settings) VALUES ('H', 'kwentra', 'a', 'A', '"x"')`, "23514"},
		{"source_settings json null", `INSERT INTO channel_manager.hotels (name, source, source_hotel_ref, target_hotel_code, source_settings) VALUES ('H', 'kwentra', 'a', 'A', 'null')`, "23514"},
		{"enabled NULL", `INSERT INTO channel_manager.hotels (name, source, source_hotel_ref, target_hotel_code, enabled) VALUES ('H', 'kwentra', 'a', 'A', NULL)`, "23502"},
	}
	for _, tc := range cases {
		_, err := conn.Exec(ctx, tc.sql)
		wantCode(t, tc.name, err, tc.code)
	}

	if _, err := conn.Exec(ctx, `INSERT INTO channel_manager.hotels
		(name, source, source_hotel_ref, target_hotel_code, source_settings) VALUES ('H', 'kwentra', 'a', 'A', '{"k":"v"}')`); err != nil {
		t.Errorf("object source_settings rejected: %v", err)
	}
}

func TestHotelsUnique(t *testing.T) {
	_, conn := migrated(t)
	ctx := ctxT(t)
	insertHotel(t, conn, "t-1", "JP1")

	ins := func(ref, code string) error {
		_, err := conn.Exec(ctx, `INSERT INTO channel_manager.hotels
			(name, source, source_hotel_ref, target_hotel_code) VALUES ('H', 'kwentra', $1, $2)`, ref, code)
		return err
	}
	wantCode(t, "same (source, source_hotel_ref)", ins("t-1", "JP2"), "23505")
	wantCode(t, "same target_hotel_code", ins("t-2", "JP1"), "23505")
	if err := ins("t-2", "JP2"); err != nil {
		t.Errorf("distinct ref and code rejected: %v", err)
	}
}

func TestHotelsEnabledNeedsCredentials(t *testing.T) {
	_, conn := migrated(t)
	ctx := ctxT(t)

	_, err := conn.Exec(ctx, `INSERT INTO channel_manager.hotels
		(name, source, source_hotel_ref, target_hotel_code, enabled) VALUES ('H', 'kwentra', 'a', 'A', true)`)
	wantCode(t, "insert enabled without credentials", err, "23514")

	if _, err := conn.Exec(ctx, `INSERT INTO channel_manager.hotels
		(name, source, source_hotel_ref, target_hotel_code, source_credentials_enc, enabled)
		VALUES ('H', 'kwentra', 'b', 'B', '\x01', true)`); err != nil {
		t.Errorf("insert enabled with credentials: %v", err)
	}

	id := insertHotel(t, conn, "c", "C")
	_, err = conn.Exec(ctx, `UPDATE channel_manager.hotels SET enabled = true WHERE id = $1`, id)
	wantCode(t, "update enabled without credentials", err, "23514")

	if _, err := conn.Exec(ctx, `UPDATE channel_manager.hotels SET source_credentials_enc = '\x02' WHERE id = $1`, id); err != nil {
		t.Fatalf("set credentials: %v", err)
	}
	if _, err := conn.Exec(ctx, `UPDATE channel_manager.hotels SET enabled = true WHERE id = $1`, id); err != nil {
		t.Errorf("update enabled with credentials: %v", err)
	}
	_, err = conn.Exec(ctx, `UPDATE channel_manager.hotels SET source_credentials_enc = NULL WHERE id = $1`, id)
	wantCode(t, "clear credentials on enabled hotel", err, "23514")
}

func TestRoomMaps(t *testing.T) {
	_, conn := migrated(t)
	ctx := ctxT(t)
	h1 := insertHotel(t, conn, "t-1", "JP1")
	h2 := insertHotel(t, conn, "t-2", "JP2")

	ins := func(hotel int64, target, source string) error {
		_, err := conn.Exec(ctx, `INSERT INTO channel_manager.room_maps
			(hotel_id, target_room_code, source_room_ref) VALUES ($1, $2, $3)`, hotel, target, source)
		return err
	}
	if err := ins(h1, "DBL", "r-1"); err != nil {
		t.Fatalf("first room map: %v", err)
	}
	if err := ins(h1, "DBL-SEA", "r-1"); err != nil {
		t.Errorf("second target code for the same source room rejected: %v", err)
	}
	wantCode(t, "same target_room_code twice for one hotel", ins(h1, "DBL", "r-2"), "23505")
	if err := ins(h2, "DBL", "r-1"); err != nil {
		t.Errorf("same target_room_code under another hotel rejected: %v", err)
	}
	wantCode(t, "unknown hotel_id", ins(h2+1000, "DBL", "r-1"), "23503")
	wantCode(t, "empty target_room_code", ins(h1, "", "r-1"), "23514")
	wantCode(t, "empty source_room_ref", ins(h1, "SGL", ""), "23514")

	if pk := primaryKey(t, conn, "channel_manager.room_maps"); pk != "hotel_id,target_room_code" {
		t.Errorf("room_maps primary key = (%s); want (hotel_id,target_room_code)", pk)
	}
}

func TestRateMaps(t *testing.T) {
	_, conn := migrated(t)
	ctx := ctxT(t)
	h1 := insertHotel(t, conn, "t-1", "JP1")
	h2 := insertHotel(t, conn, "t-2", "JP2")

	ins := func(hotel int64, target, source string) error {
		_, err := conn.Exec(ctx, `INSERT INTO channel_manager.rate_maps
			(hotel_id, target_board_code, source_rate_ref) VALUES ($1, $2, $3)`, hotel, target, source)
		return err
	}
	if err := ins(h1, "SA", "p-1"); err != nil {
		t.Fatalf("first rate map: %v", err)
	}
	wantCode(t, "same target_board_code twice for one hotel", ins(h1, "SA", "p-2"), "23505")
	if err := ins(h2, "SA", "p-1"); err != nil {
		t.Errorf("same target_board_code under another hotel rejected: %v", err)
	}
	wantCode(t, "unknown hotel_id", ins(h2+1000, "AD", "p-1"), "23503")
	wantCode(t, "empty target_board_code", ins(h1, "", "p-1"), "23514")
	wantCode(t, "empty source_rate_ref", ins(h1, "AD", ""), "23514")

	if pk := primaryKey(t, conn, "channel_manager.rate_maps"); pk != "hotel_id,target_board_code" {
		t.Errorf("rate_maps primary key = (%s); want (hotel_id,target_board_code)", pk)
	}
}

func TestDeleteHotelCascades(t *testing.T) {
	_, conn := migrated(t)
	ctx := ctxT(t)
	h1 := insertHotel(t, conn, "t-1", "JP1")
	h2 := insertHotel(t, conn, "t-2", "JP2")
	for _, h := range []int64{h1, h2} {
		if _, err := conn.Exec(ctx, `INSERT INTO channel_manager.room_maps VALUES ($1, 'DBL', 'r-1')`, h); err != nil {
			t.Fatal(err)
		}
		if _, err := conn.Exec(ctx, `INSERT INTO channel_manager.rate_maps VALUES ($1, 'SA', 'p-1')`, h); err != nil {
			t.Fatal(err)
		}
	}
	if _, err := conn.Exec(ctx, `DELETE FROM channel_manager.hotels WHERE id = $1`, h1); err != nil {
		t.Fatalf("delete hotel with maps: %v", err)
	}
	count := func(table string, hotel int64) int {
		var n int
		if err := conn.QueryRow(ctx, "SELECT count(*) FROM channel_manager."+table+" WHERE hotel_id = $1", hotel).Scan(&n); err != nil {
			t.Fatal(err)
		}
		return n
	}
	for _, table := range []string{"room_maps", "rate_maps"} {
		if n := count(table, h1); n != 0 {
			t.Errorf("%s rows of deleted hotel = %d; want 0", table, n)
		}
		if n := count(table, h2); n != 1 {
			t.Errorf("%s rows of other hotel = %d; want 1", table, n)
		}
	}
}

func TestMigrateTwiceKeepsHotels(t *testing.T) {
	url, conn := migrated(t)
	ctx := ctxT(t)
	h := insertHotel(t, conn, "t-1", "JP1")
	if _, err := conn.Exec(ctx, `INSERT INTO channel_manager.room_maps VALUES ($1, 'DBL', 'r-1')`, h); err != nil {
		t.Fatal(err)
	}
	if _, err := conn.Exec(ctx, `INSERT INTO channel_manager.rate_maps VALUES ($1, 'SA', 'p-1')`, h); err != nil {
		t.Fatal(err)
	}
	if err := store.Migrate(ctx, url); err != nil {
		t.Fatalf("second Migrate: %v", err)
	}
	for _, table := range []string{"hotels", "room_maps", "rate_maps"} {
		var n int
		if err := conn.QueryRow(ctx, "SELECT count(*) FROM channel_manager."+table).Scan(&n); err != nil {
			t.Fatal(err)
		}
		if n != 1 {
			t.Errorf("%s rows after second Migrate = %d; want 1", table, n)
		}
	}
}

func TestSetHotelCredentials(t *testing.T) {
	url, conn := migrated(t)
	ctx := ctxT(t)
	h1 := insertHotel(t, conn, "t-1", "JP1")
	h2 := insertHotel(t, conn, "t-2", "JP2")

	st, err := store.Open(ctx, url)
	if err != nil {
		t.Fatalf("Open: %v", err)
	}
	defer st.Close()

	creds := func(id int64) []byte {
		var b []byte
		if err := conn.QueryRow(ctx, `SELECT source_credentials_enc FROM channel_manager.hotels WHERE id = $1`, id).Scan(&b); err != nil {
			t.Fatal(err)
		}
		return b
	}

	if err := st.SetHotelCredentials(ctx, h1, []byte{1, 2, 3}); err != nil {
		t.Fatalf("SetHotelCredentials: %v", err)
	}
	if got := creds(h1); !bytes.Equal(got, []byte{1, 2, 3}) {
		t.Errorf("hotel %d credentials = %x; want 010203", h1, got)
	}
	if got := creds(h2); got != nil {
		t.Errorf("other hotel %d credentials = %x; want NULL", h2, got)
	}

	if err := st.SetHotelCredentials(ctx, h1, []byte{4, 5}); err != nil {
		t.Fatalf("second SetHotelCredentials: %v", err)
	}
	if got := creds(h1); !bytes.Equal(got, []byte{4, 5}) {
		t.Errorf("hotel %d credentials after overwrite = %x; want 0405", h1, got)
	}
	if got := creds(h2); got != nil {
		t.Errorf("other hotel %d credentials after overwrite = %x; want NULL", h2, got)
	}

	err = st.SetHotelCredentials(ctx, h2+1000, []byte{9})
	if !errors.Is(err, store.ErrHotelNotFound) {
		t.Errorf("SetHotelCredentials on missing hotel: err = %v; want ErrHotelNotFound", err)
	}
}
