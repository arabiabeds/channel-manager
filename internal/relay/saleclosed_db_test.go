//go:build dbtest

package relay_test

import (
	"testing"

	"github.com/arabiabeds/channel-manager/internal/relay"
)

func (e *e2e) saleClosed(t *testing.T, id int64) bool {
	t.Helper()
	var b bool
	if err := e.conn.QueryRow(e.ctx, `SELECT sale_closed FROM channel_manager.hotels WHERE id = $1`, id).Scan(&b); err != nil {
		t.Fatal(err)
	}
	return b
}

// The automatic switch-off after a hotel fault sets hotels.sale_closed; the
// watcher keeps it while the hotel is off and clears it after a switch-on by
// SQL. (A roomless hotel cannot reach the fault through the relay, which
// needs a mapped room; its fault path is tested on Store.DisableHotel.)
func TestFaultSetsSaleClosedAndWatcherClearsIt(t *testing.T) {
	e := newE2E(t)
	h := e.hotel(t, "not-the-password")
	if e.saleClosed(t, h) {
		t.Fatal("sale_closed true before the fault")
	}
	e.room(t, h, "BKF")
	e.runOnce(t)
	if e.num(t, `SELECT count(*) FROM channel_manager.hotels WHERE id = $1 AND enabled`, h) != 0 {
		t.Fatal("hotel still on after the fault")
	}
	if !e.saleClosed(t, h) {
		t.Error("sale_closed false after the automatic switch-off")
	}
	lg, _ := newLogger()
	w := relay.NewOffWatch(e.st, lg)
	if err := w.RunOnce(e.ctx); err != nil {
		t.Fatal(err)
	}
	if !e.saleClosed(t, h) {
		t.Error("watcher cleared sale_closed of a hotel that is still off")
	}
	e.exec(t, `UPDATE channel_manager.hotels SET enabled = true WHERE id = $1`, h)
	if !e.saleClosed(t, h) {
		t.Error("SQL switch-on changed sale_closed by itself")
	}
	if err := w.RunOnce(e.ctx); err != nil {
		t.Fatal(err)
	}
	if e.saleClosed(t, h) {
		t.Error("sale_closed still true after the watcher picked up the SQL switch-on")
	}
}
