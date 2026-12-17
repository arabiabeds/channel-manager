//go:build dbtest

package relay_test

import (
	"testing"

	"github.com/arabiabeds/channel-manager/internal/relay"
	"github.com/arabiabeds/channel-manager/internal/store"
)

func (e *e2e) num(t *testing.T, sql string, args ...any) int {
	t.Helper()
	var n int
	if err := e.conn.QueryRow(e.ctx, sql, args...).Scan(&n); err != nil {
		t.Fatalf("%s: %v", sql, err)
	}
	return n
}

// relayOffClosed counts the relay-off nights from today that are closed.
func (e *e2e) relayOffClosed(t *testing.T, hotel int64) int {
	return e.num(t, `SELECT count(*) FROM channel_manager.stop_sale_days
		WHERE hotel_id = $1 AND reason = $2 AND closed AND night BETWEEN current_date AND current_date + 364`, hotel, store.ReasonRelayOff)
}

// spec 2: the HotelFault outcome closes the sale of the hotel, for today and
// the next 364 nights, and the off watch then holds it, raises one incident
// for the waiting room and reopens it after a switch-on by SQL.
func TestFaultClosesSaleAndOffWatchReopens(t *testing.T) {
	e := newE2E(t)
	h := e.hotel(t, "not-the-password")
	e.room(t, h, "BKF")
	e.runOnce(t)
	if e.num(t, `SELECT count(*) FROM channel_manager.hotels WHERE id = $1 AND enabled`, h) != 0 {
		t.Fatal("hotel still on after the fault")
	}
	if n := e.relayOffClosed(t, h); n != 365 {
		t.Fatalf("%d relay-off nights closed after the fault; want 365", n)
	}
	if n := e.num(t, `SELECT count(*) FROM channel_manager.stop_sale_days WHERE hotel_id = $1`, h); n != 365 {
		t.Errorf("%d rows; want 365", n)
	}
	if n := e.num(t, `SELECT count(*) FROM channel_manager.incidents WHERE kind = 'hotel_disabled' AND resolved_at IS NULL`); n != 1 {
		t.Errorf("%d hotel_disabled incidents; want 1", n)
	}

	lg, _ := newLogger()
	w := relay.NewOffWatch(e.st, lg)
	if err := w.RunOnce(e.ctx); err != nil {
		t.Fatal(err)
	}
	if n := e.num(t, `SELECT count(*) FROM channel_manager.incidents WHERE kind = $1 AND resolved_at IS NULL AND hotel_id = $2 AND priority = 'high'`,
		store.KindRelayOffWaiting, h); n != 1 {
		t.Errorf("%d relay_off_waiting incidents; want 1", n)
	}
	if n := e.relayOffClosed(t, h); n != 365 {
		t.Errorf("watch changed the held sale: %d", n)
	}

	// Fix the password and switch on by SQL: the watch reopens.
	e.exec(t, `UPDATE channel_manager.hotels SET enabled = true WHERE id = $1`, h)
	if err := w.RunOnce(e.ctx); err != nil {
		t.Fatal(err)
	}
	if n := e.num(t, `SELECT count(*) FROM channel_manager.stop_sale_days WHERE hotel_id = $1 AND closed AND night >= current_date`, h); n != 0 {
		t.Errorf("%d nights still closed after the SQL switch-on", n)
	}
	if n := e.num(t, `SELECT count(*) FROM channel_manager.stop_sale_days WHERE hotel_id = $1 AND reason = $2`, h, store.ReasonRelayOn); n != 365 {
		t.Errorf("%d relay-on rows; want 365", n)
	}
	if n := e.num(t, `SELECT count(*) FROM channel_manager.incidents WHERE kind = $1 AND resolved_at IS NULL`, store.KindRelayOffWaiting); n != 0 {
		t.Errorf("relay_off_waiting still open")
	}
}

// The fault on one hotel leaves another hotel alone.
func TestFaultOnlyClosesThatHotel(t *testing.T) {
	e := newE2E(t)
	h := e.hotel(t, "not-the-password")
	var other int64
	if err := e.conn.QueryRow(e.ctx, `INSERT INTO channel_manager.hotels
		(name, source, source_hotel_ref, target_hotel_code, source_credentials_enc, enabled)
		VALUES ('Other', 'kwentra', '99', 'JP99', '\x01', true) RETURNING id`).Scan(&other); err != nil {
		t.Fatal(err)
	}
	e.exec(t, `INSERT INTO channel_manager.room_maps VALUES ($1, 'DBL', '3')`, other)
	e.room(t, h, "BKF")
	e.runOnce(t)
	if n := e.relayOffClosed(t, h); n != 365 {
		t.Errorf("faulted hotel: %d; want 365", n)
	}
	if n := e.num(t, `SELECT count(*) FROM channel_manager.stop_sale_days WHERE hotel_id = $1`, other); n != 0 {
		t.Errorf("other hotel: %d rows; want 0", n)
	}
}
