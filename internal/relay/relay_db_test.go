//go:build dbtest

package relay_test

import (
	"context"
	"crypto/rand"
	"encoding/base64"
	"encoding/json"
	"os"
	"strconv"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/arabiabeds/channel-manager/internal/kwentra"
	"github.com/arabiabeds/channel-manager/internal/kwentra/adapter"
	"github.com/arabiabeds/channel-manager/internal/kwentra/kwentratest"
	"github.com/arabiabeds/channel-manager/internal/relay"
	"github.com/arabiabeds/channel-manager/internal/secrets"
	"github.com/arabiabeds/channel-manager/internal/store"
)

// e2eDB returns TEST_DATABASE_URL and a connection, dropping schema
// channel_manager before and after the test. Throwaway databases only.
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
		for _, q := range []string{"DROP SCHEMA IF EXISTS channel_manager CASCADE", "DROP TABLE IF EXISTS public.goose_db_version"} {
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

type e2e struct {
	conn *pgx.Conn
	st   *store.Store
	box  *secrets.Box
	srv  *kwentratest.Server
	r    *relay.Relay
	ctx  context.Context
}

func newE2E(t *testing.T) *e2e {
	t.Helper()
	url, conn := e2eDB(t)
	ctx, cancel := context.WithTimeout(context.Background(), 60*time.Second)
	t.Cleanup(cancel)
	if err := store.Migrate(ctx, url); err != nil {
		t.Fatalf("Migrate: %v", err)
	}
	st, err := store.Open(ctx, url)
	if err != nil {
		t.Fatalf("Open: %v", err)
	}
	t.Cleanup(st.Close)
	key := make([]byte, 32)
	if _, err := rand.Read(key); err != nil {
		t.Fatal(err)
	}
	box, err := secrets.New(base64.StdEncoding.EncodeToString(key))
	if err != nil {
		t.Fatal(err)
	}
	srv := kwentratest.New()
	t.Cleanup(srv.Close)
	ad := adapter.New(srv.URL, st, box, srv.Client())
	lg, _ := newLogger()
	return &e2e{conn: conn, st: st, box: box, srv: srv, ctx: ctx,
		r: relay.New(st, box, map[string]relay.Source{"kwentra": ad}, lg)}
}

func (e *e2e) exec(t *testing.T, sql string, args ...any) {
	t.Helper()
	if _, err := e.conn.Exec(e.ctx, sql, args...); err != nil {
		t.Fatalf("%s: %v", sql, err)
	}
}

// hotel inserts an enabled Kwentra hotel with sealed credentials and maps.
func (e *e2e) hotel(t *testing.T, password string) int64 {
	t.Helper()
	var id int64
	settings := `{"channel_id": ` + strconv.FormatInt(kwentratest.ChannelID, 10) + `, "country": "SA"}`
	if err := e.conn.QueryRow(e.ctx, `INSERT INTO channel_manager.hotels
		(name, source, source_hotel_ref, target_hotel_code, source_settings)
		VALUES ('Test Hotel', 'kwentra', $1, 'JP000001', $2::jsonb) RETURNING id`,
		strconv.FormatInt(kwentratest.TenantID, 10), settings).Scan(&id); err != nil {
		t.Fatal(err)
	}
	creds, _ := json.Marshal(map[string]string{"username": kwentratest.Username, "password": password})
	sealed, err := e.box.Seal(creds, store.CredentialsAAD(id))
	if err != nil {
		t.Fatal(err)
	}
	e.exec(t, `UPDATE channel_manager.hotels SET source_credentials_enc = $1, enabled = true WHERE id = $2`, sealed, id)
	e.exec(t, `INSERT INTO channel_manager.room_maps VALUES ($1, 'DBL', '3')`, id)
	e.exec(t, `INSERT INTO channel_manager.rate_maps VALUES ($1, 'BB', '5')`, id)
	return id
}

func (e *e2e) room(t *testing.T, hotel int64, code string) {
	t.Helper()
	b, _ := json.Marshal(desired())
	e.exec(t, `INSERT INTO channel_manager.reservations
		(booking_code, seq, hotel_id, line_id, room_index, desired, desired_status)
		VALUES ($1, 1, $2, 'L1', 0, $3::jsonb, 'active')`, code, hotel, string(b))
}

func (e *e2e) runOnce(t *testing.T) {
	t.Helper()
	if err := e.r.RunOnce(e.ctx); err != nil {
		t.Fatalf("RunOnce: %v", err)
	}
}

func TestEndToEnd(t *testing.T) {
	e := newE2E(t)
	h := e.hotel(t, kwentratest.Password)
	e.room(t, h, "BKE2E")

	e.runOnce(t)
	rs := e.srv.Reservations()
	if len(rs) != 1 || rs[0].VoucherNo != "BKE2E-1" {
		t.Fatalf("fake reservations = %+v; want one with voucher BKE2E-1", rs)
	}
	var same bool
	var status, ref *string
	var blocked *string
	if err := e.conn.QueryRow(e.ctx, `SELECT applied = desired, applied_status, source_ref, blocked_reason
		FROM channel_manager.reservations WHERE booking_code = 'BKE2E' AND seq = 1`).Scan(&same, &status, &ref, &blocked); err != nil {
		t.Fatal(err)
	}
	if !same || status == nil || *status != "active" {
		t.Errorf("applied = desired: %v, applied_status = %v; want true, active (blocked_reason %v)", same, status, blocked)
	}
	if ref == nil || *ref != strconv.FormatInt(rs[0].ID, 10) {
		t.Errorf("source_ref = %v; want %d", ref, rs[0].ID)
	}
	var tokens []byte
	if err := e.conn.QueryRow(e.ctx, `SELECT source_tokens_enc FROM channel_manager.hotels WHERE id = $1`, h).Scan(&tokens); err != nil {
		t.Fatal(err)
	}
	if tokens == nil {
		t.Error("hotels.source_tokens_enc is NULL after a relay run")
	}

	// Nothing to do the second time.
	updated := rs[0].UpdatedOn
	e.runOnce(t)
	rs = e.srv.Reservations()
	if len(rs) != 1 || rs[0].UpdatedOn != updated {
		t.Errorf("second RunOnce changed the fake: %+v", rs)
	}

	// Cancel.
	e.exec(t, `UPDATE channel_manager.reservations SET desired_status = 'cancelled', desired_at = desired_at + interval '1 second'
		WHERE booking_code = 'BKE2E'`)
	e.runOnce(t)
	if r := e.srv.Reservations(); len(r) != 1 || r[0].State != kwentra.StateCanceled {
		t.Errorf("fake reservations = %+v; want one Canceled", r)
	}
	if err := e.conn.QueryRow(e.ctx, `SELECT applied_status FROM channel_manager.reservations WHERE booking_code = 'BKE2E'`).Scan(&status); err != nil {
		t.Fatal(err)
	}
	if status == nil || *status != "cancelled" {
		t.Errorf("applied_status = %v; want cancelled", status)
	}
}

func TestEndToEndWrongPasswordDisablesHotel(t *testing.T) {
	e := newE2E(t)
	h := e.hotel(t, "not-the-password")
	e.room(t, h, "BKBAD")
	e.runOnce(t)
	var enabled bool
	if err := e.conn.QueryRow(e.ctx, `SELECT enabled FROM channel_manager.hotels WHERE id = $1`, h).Scan(&enabled); err != nil {
		t.Fatal(err)
	}
	if enabled {
		t.Error("hotel still enabled after a wrong password")
	}
	if n := len(e.srv.Reservations()); n != 0 {
		t.Errorf("%d reservations created", n)
	}
}
