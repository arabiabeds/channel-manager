//go:build dbtest

package stopsale_test

import (
	"context"
	"crypto/sha256"
	"errors"
	"fmt"
	"sync"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/arabiabeds/channel-manager/internal/juniper"
	"github.com/arabiabeds/channel-manager/internal/stopsale"
	"github.com/arabiabeds/channel-manager/internal/store"
)

// The no-unnecessary-Open rule and the flip-during-write case, with the real
// store and a recording Juniper.

type hookUpdater struct {
	mu   sync.Mutex
	reqs []juniper.StopSaleRequest
	err  error
	hook func() // runs inside the next Update, then is cleared
}

func (u *hookUpdater) Update(_ context.Context, req juniper.StopSaleRequest) error {
	u.mu.Lock()
	h := u.hook
	u.hook = nil
	u.reqs = append(u.reqs, req)
	err := u.err
	u.mu.Unlock()
	if h != nil {
		h()
	}
	return err
}

func (u *hookUpdater) take() []juniper.StopSaleRequest {
	u.mu.Lock()
	defer u.mu.Unlock()
	r := u.reqs
	u.reqs = nil
	return r
}

type noOpenEnv struct {
	t     *testing.T
	ctx   context.Context
	conn  *pgx.Conn
	st    *store.Store
	up    *hookUpdater
	w     *stopsale.Writer
	hotel int64
	evSeq int
}

func newNoOpenEnv(t *testing.T) *noOpenEnv {
	t.Helper()
	url, conn := e2eDB(t)
	ctx, cancel := context.WithTimeout(context.Background(), 60*time.Second)
	t.Cleanup(cancel)
	if err := store.Migrate(ctx, url); err != nil {
		t.Fatal(err)
	}
	st, err := store.Open(ctx, url)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(st.Close)
	e := &noOpenEnv{t: t, ctx: ctx, conn: conn, st: st, up: &hookUpdater{}}
	e.w = stopsale.New(st, e.up, discard())
	if err := conn.QueryRow(ctx, `INSERT INTO channel_manager.hotels
		(name, source, source_hotel_ref, target_hotel_code, target_settings)
		VALUES ('Hotel', 'kwentra', 't-77', 'JP77', '{"hotel_id": 2261}') RETURNING id`).Scan(&e.hotel); err != nil {
		t.Fatal(err)
	}
	if _, err := conn.Exec(ctx, `INSERT INTO channel_manager.room_maps (hotel_id, target_room_code, source_room_ref) VALUES ($1, '100', '3')`, e.hotel); err != nil {
		t.Fatal(err)
	}
	return e
}

func (e *noOpenEnv) night(off int) string {
	e.t.Helper()
	var s string
	if err := e.conn.QueryRow(e.ctx, `SELECT to_char(current_date + $1::int, 'YYYY-MM-DD')`, off).Scan(&s); err != nil {
		e.t.Fatal(err)
	}
	return s
}

// avail applies an availability event for source room 3 on one night, with
// an event time newer than any before.
func (e *noOpenEnv) avail(night string, n int) {
	e.t.Helper()
	e.evSeq++
	at := time.Now().Add(time.Duration(e.evSeq) * time.Millisecond)
	id := fmt.Sprintf("no-%d", e.evSeq)
	body := `{"event_id":"` + id + `"}`
	sum := sha256.Sum256([]byte(body))
	ev := store.InboundEvent{Source: "kwentra", SourceEventID: id, BodySHA256: sum[:], HubEventID: "hub-" + id,
		SourceHotelRef: "t-77", DataType: "availability", EventTime: at, Body: []byte(body)}
	if err := e.st.SaveEvent(e.ctx, ev); err != nil {
		e.t.Fatal(err)
	}
	if err := e.st.ApplyEvent(e.ctx, ev, e.hotel, store.EventChanges{At: at,
		Avail: []store.EventAvail{{RoomRef: "3", From: night, To: night, Avail: n}}}); err != nil {
		e.t.Fatal(err)
	}
}

func (e *noOpenEnv) run() []juniper.StopSaleRequest {
	e.t.Helper()
	if err := e.w.RunOnce(e.ctx); err != nil {
		e.t.Fatalf("RunOnce: %v", err)
	}
	return e.up.take()
}

type rowState struct {
	closed   bool
	applied  *bool
	attempts int
}

func (e *noOpenEnv) row(night string) rowState {
	e.t.Helper()
	var r rowState
	if err := e.conn.QueryRow(e.ctx, `SELECT closed, applied_closed, attempts FROM channel_manager.stop_sale_days
		WHERE hotel_id = $1 AND target_room_code = '100' AND night = $2::date`, e.hotel, night).Scan(&r.closed, &r.applied, &r.attempts); err != nil {
		e.t.Fatal(err)
	}
	return r
}

func (e *noOpenEnv) makeDue() {
	e.t.Helper()
	if _, err := e.conn.Exec(e.ctx, `UPDATE channel_manager.stop_sale_days SET next_attempt_at = now() WHERE hotel_id = $1`, e.hotel); err != nil {
		e.t.Fatal(err)
	}
}

func wantOne(t *testing.T, what string, reqs []juniper.StopSaleRequest, closeIt bool, night string) {
	t.Helper()
	if len(reqs) != 1 || reqs[0].Close != closeIt || len(reqs[0].Items) != 1 ||
		len(reqs[0].Items[0].Ranges) != 1 || reqs[0].Items[0].Ranges[0] != [2]string{night, night} {
		t.Errorf("%s: requests = %+v; want one %s of %s", what, reqs, map[bool]string{true: "Close", false: "Open"}[closeIt], night)
	}
}

// Closed and reopened before the writer ran: no call at all, the row is
// settled as written open and nothing stays due.
func TestWriterNoOpenForNeverWrittenNight(t *testing.T) {
	e := newNoOpenEnv(t)
	n := e.night(3)
	e.avail(n, 0)
	e.avail(n, 2)
	if reqs := e.run(); len(reqs) != 0 {
		t.Errorf("requests = %+v; want none", reqs)
	}
	if r := e.row(n); r.closed || r.applied == nil || *r.applied || r.attempts != 0 {
		t.Errorf("row = %+v; want open, applied false, attempts 0", r)
	}
	if reqs := e.run(); len(reqs) != 0 {
		t.Errorf("second run: %+v; want none", reqs)
	}
}

// A Close that failed may have reached Juniper: when the night is reopened
// its Open is sent.
func TestWriterOpensAfterFailedClose(t *testing.T) {
	e := newNoOpenEnv(t)
	n := e.night(3)
	e.avail(n, 0)
	e.up.err = errors.New("juniper: timeout")
	wantOne(t, "failing Close", e.run(), true, n)
	if r := e.row(n); !r.closed || r.applied != nil || r.attempts != 1 {
		t.Fatalf("after failed Close: %+v; want closed, applied NULL, attempts 1", r)
	}
	e.up.err = nil
	e.avail(n, 2)
	if r := e.row(n); r.closed || r.attempts != 1 {
		t.Fatalf("after reopen: %+v; want open with attempts kept at 1", r)
	}
	wantOne(t, "reopen after failed Close", e.run(), false, n)
	if r := e.row(n); r.closed || r.applied == nil || *r.applied || r.attempts != 0 {
		t.Errorf("after Open: %+v; want open, applied false, attempts 0", r)
	}
}

// The same with two failed attempts and a reopen before the retry is due:
// the reopen makes the row due now and the Open goes out.
func TestWriterOpensAfterFailedCloseBeforeRetryDue(t *testing.T) {
	e := newNoOpenEnv(t)
	n := e.night(4)
	e.avail(n, 0)
	e.up.err = errors.New("juniper down")
	e.run()
	e.makeDue()
	e.run()
	if r := e.row(n); r.attempts != 2 {
		t.Fatalf("attempts = %d; want 2", r.attempts)
	}
	e.up.err = nil
	e.avail(n, 5)
	wantOne(t, "reopen", e.run(), false, n)
}

// A night closed, written, reopened and written open, then closed and
// reopened again before the writer ran: Juniper was told it is open, so the
// last two flips need no call.
func TestWriterNoCallAfterRoundTripOnWrittenOpenNight(t *testing.T) {
	e := newNoOpenEnv(t)
	n := e.night(5)
	e.avail(n, 0)
	wantOne(t, "close", e.run(), true, n)
	e.avail(n, 1)
	wantOne(t, "open", e.run(), false, n)
	e.avail(n, 0)
	e.avail(n, 1)
	if reqs := e.run(); len(reqs) != 0 {
		t.Errorf("requests = %+v; want none (closed and reopened since the last Open)", reqs)
	}
}

// The row flips to open while its Close is being written: the Close is
// recorded, the row stays due and the next run sends the Open.
func TestWriterFlipDuringClose(t *testing.T) {
	e := newNoOpenEnv(t)
	n := e.night(6)
	e.avail(n, 0)
	e.up.hook = func() { e.avail(n, 3) }
	wantOne(t, "close", e.run(), true, n)
	if r := e.row(n); r.closed || r.applied == nil || !*r.applied || r.attempts != 0 {
		t.Fatalf("after Close with flip: %+v; want open, applied true, attempts 0", r)
	}
	wantOne(t, "open after flip", e.run(), false, n)
	if r := e.row(n); r.closed || r.applied == nil || *r.applied {
		t.Errorf("final: %+v; want open, applied false", r)
	}
	if reqs := e.run(); len(reqs) != 0 {
		t.Errorf("third run: %+v; want none", reqs)
	}
}

// The row flips back to closed while its Open is being written: the next
// run sends the Close.
func TestWriterFlipDuringOpen(t *testing.T) {
	e := newNoOpenEnv(t)
	n := e.night(7)
	e.avail(n, 0)
	wantOne(t, "close", e.run(), true, n)
	e.avail(n, 2)
	e.up.hook = func() { e.avail(n, 0) }
	wantOne(t, "open", e.run(), false, n)
	if r := e.row(n); !r.closed || r.applied == nil || *r.applied {
		t.Fatalf("after Open with flip: %+v; want closed, applied false", r)
	}
	wantOne(t, "close after flip", e.run(), true, n)
	if r := e.row(n); !r.closed || r.applied == nil || !*r.applied {
		t.Errorf("final: %+v; want closed, applied true", r)
	}
}

// Beyond the approved specification, the same reasoning applied to a night
// that was written open before: its Close fails (it may still have reached
// Juniper, e.g. a timeout after Juniper applied it), then the night is
// reopened before the retry. The row ends closed=false, applied_closed=false
// and is not due, so no Open is ever sent and Juniper may stay closed.
func TestWriterOpensAfterFailedCloseOnWrittenOpenNight(t *testing.T) {
	e := newNoOpenEnv(t)
	n := e.night(8)
	e.avail(n, 0)
	wantOne(t, "close", e.run(), true, n)
	e.avail(n, 1)
	wantOne(t, "open", e.run(), false, n)
	e.avail(n, 0)
	e.up.err = errors.New("juniper: timeout")
	wantOne(t, "failing Close", e.run(), true, n)
	e.up.err = nil
	e.avail(n, 2)
	reqs := e.run()
	if len(reqs) == 0 {
		t.Errorf("no Open after a failed Close that may have reached Juniper (row %+v)", e.row(n))
	} else {
		wantOne(t, "reopen after failed Close", reqs, false, n)
	}
}

// The oversell direction: a night written closed is reopened, the Open fails
// (it may have reached Juniper), and the night closes again before the
// retry. Juniper may now hold it open, so the Close must be sent.
func TestWriterClosesAfterFailedOpen(t *testing.T) {
	e := newNoOpenEnv(t)
	n := e.night(9)
	e.avail(n, 0)
	wantOne(t, "close", e.run(), true, n)
	e.avail(n, 2)
	e.up.err = errors.New("juniper: timeout")
	wantOne(t, "failing Open", e.run(), false, n)
	if r := e.row(n); r.closed || r.applied != nil || r.attempts != 1 {
		t.Fatalf("after failed Open: %+v; want open, applied NULL, attempts 1", r)
	}
	e.up.err = nil
	e.avail(n, 0)
	if r := e.row(n); !r.closed || r.applied != nil || r.attempts != 1 {
		t.Fatalf("after closing again: %+v; want closed, applied NULL, attempts kept at 1", r)
	}
	wantOne(t, "Close after failed Open", e.run(), true, n)
	if r := e.row(n); !r.closed || r.applied == nil || !*r.applied || r.attempts != 0 {
		t.Errorf("final: %+v; want closed, applied true, attempts 0", r)
	}
	if reqs := e.run(); len(reqs) != 0 {
		t.Errorf("further run: %+v; want none", reqs)
	}
}

// The same when the night closes again during the failing Open itself.
func TestWriterClosesAfterFailedOpenWithFlipDuringWrite(t *testing.T) {
	e := newNoOpenEnv(t)
	n := e.night(10)
	e.avail(n, 0)
	wantOne(t, "close", e.run(), true, n)
	e.avail(n, 2)
	e.up.err = errors.New("juniper: timeout")
	e.up.hook = func() { e.avail(n, 0) }
	wantOne(t, "failing Open", e.run(), false, n)
	e.up.err = nil
	e.makeDue()
	wantOne(t, "Close after failed Open", e.run(), true, n)
}

// Repeated failures keep the row due and its Juniper state unknown; it is
// never treated as never-written. The first success records the written
// value and resets attempts. Meanwhile the admin read models count the row
// as pending and failing, not applied.
func TestWriterRepeatedFailuresThenSuccess(t *testing.T) {
	e := newNoOpenEnv(t)
	n := e.night(11)
	e.avail(n, 0)
	wantOne(t, "close", e.run(), true, n)
	e.avail(n, 3)
	e.up.err = errors.New("juniper down")
	for i := 1; i <= 3; i++ {
		e.makeDue()
		wantOne(t, fmt.Sprintf("failing Open %d", i), e.run(), false, n)
		if r := e.row(n); r.closed || r.applied != nil || r.attempts != i {
			t.Fatalf("after failure %d: %+v; want open, applied NULL, attempts %d", i, r, i)
		}
	}
	if reqs := e.run(); len(reqs) != 0 {
		t.Errorf("run before the retry is due: %+v; want none", reqs)
	}
	e.makeDue()
	due, err := e.st.DueStopSales(e.ctx, 100)
	if err != nil {
		t.Fatal(err)
	}
	if len(due) != 1 || due[0].Night != n || due[0].NeverWritten || due[0].Attempts != 3 {
		t.Errorf("due = %+v; want the night, not never-written, attempts 3", due)
	}

	hs, err := e.st.AdminStopSaleHotels(e.ctx)
	if err != nil {
		t.Fatal(err)
	}
	if len(hs) != 1 || hs[0].Pending != 1 || hs[0].Failing != 1 {
		t.Errorf("AdminStopSaleHotels = %+v; want pending 1, failing 1", hs)
	}
	o, err := e.st.AdminOverview(e.ctx)
	if err != nil {
		t.Fatal(err)
	}
	if o.StopSalePending != 1 {
		t.Errorf("overview stop_sale_pending = %d; want 1", o.StopSalePending)
	}
	_, days, err := e.st.AdminStopSaleDays(e.ctx, e.hotel, n, n)
	if err != nil {
		t.Fatal(err)
	}
	if len(days) != 1 || days[0].AppliedClosed != nil || days[0].Attempts != 3 || days[0].Closed {
		t.Errorf("AdminStopSaleDays = %+v; want open, applied_closed null, attempts 3", days)
	}

	e.up.err = nil
	wantOne(t, "successful Open", e.run(), false, n)
	if r := e.row(n); r.closed || r.applied == nil || *r.applied || r.attempts != 0 {
		t.Errorf("after success: %+v; want open, applied false, attempts 0", r)
	}
	if hs, _ := e.st.AdminStopSaleHotels(e.ctx); len(hs) != 1 || hs[0].Pending != 0 || hs[0].Failing != 0 {
		t.Errorf("AdminStopSaleHotels after success = %+v; want pending 0, failing 0", hs)
	}
}

// A failed Close of a never-written night that is then reopened goes out as
// an Open (attempts > 0: not never-written), and a failed write that is not
// followed by any flip is retried with the same value.
func TestWriterRetriesSameValueAfterFailure(t *testing.T) {
	e := newNoOpenEnv(t)
	n := e.night(12)
	e.avail(n, 0)
	e.up.err = errors.New("juniper down")
	wantOne(t, "failing Close", e.run(), true, n)
	e.up.err = nil
	e.makeDue()
	wantOne(t, "retried Close", e.run(), true, n)
	if r := e.row(n); !r.closed || r.applied == nil || !*r.applied || r.attempts != 0 {
		t.Errorf("final: %+v; want closed, applied true, attempts 0", r)
	}
}

// A write refused before any Juniper call (invalid target_settings) cannot
// have reached Juniper. A night closed and reopened meanwhile was never told
// anything, so once the settings are fixed no Open may be sent for it.
func TestWriterNoOpenAfterValidationFailureWithoutCall(t *testing.T) {
	e := newNoOpenEnv(t)
	if _, err := e.conn.Exec(e.ctx, `UPDATE channel_manager.hotels SET target_settings = '{}' WHERE id = $1`, e.hotel); err != nil {
		t.Fatal(err)
	}
	n := e.night(13)
	e.avail(n, 0)
	if reqs := e.run(); len(reqs) != 0 {
		t.Fatalf("requests with invalid settings: %+v", reqs)
	}
	e.avail(n, 2)
	if _, err := e.conn.Exec(e.ctx, `UPDATE channel_manager.hotels SET target_settings = '{"hotel_id": 2261}' WHERE id = $1`, e.hotel); err != nil {
		t.Fatal(err)
	}
	e.makeDue()
	if reqs := e.run(); len(reqs) != 0 {
		t.Errorf("requests = %+v; want none: no write ever reached Juniper for this night (row %+v)", reqs, e.row(n))
	}
}

// A refused row with a known state (written closed, then wanted open) keeps
// that state and is sent normally once the settings are fixed; the
// refusal raises the incident and counts no attempt.
func TestWriterRefusedKnownRowSentAfterFix(t *testing.T) {
	e := newNoOpenEnv(t)
	n := e.night(14)
	e.avail(n, 0)
	wantOne(t, "close", e.run(), true, n)
	if _, err := e.conn.Exec(e.ctx, `UPDATE channel_manager.hotels SET target_settings = '{}' WHERE id = $1`, e.hotel); err != nil {
		t.Fatal(err)
	}
	e.avail(n, 2)
	if reqs := e.run(); len(reqs) != 0 {
		t.Fatalf("requests with invalid settings: %+v", reqs)
	}
	if r := e.row(n); r.closed || r.applied == nil || !*r.applied || r.attempts != 0 {
		t.Fatalf("after refusal: %+v; want open, applied true (kept), attempts 0", r)
	}
	var open int
	if err := e.conn.QueryRow(e.ctx, `SELECT count(*) FROM channel_manager.incidents
		WHERE kind = 'stop_sale_failed' AND priority = 'high' AND hotel_id = $1 AND resolved_at IS NULL`, e.hotel).Scan(&open); err != nil || open != 1 {
		t.Errorf("open stop_sale_failed = %d (%v); want 1", open, err)
	}
	if reqs := e.run(); len(reqs) != 0 {
		t.Errorf("run before the postponement ends: %+v; want none", reqs)
	}
	if _, err := e.conn.Exec(e.ctx, `UPDATE channel_manager.hotels SET target_settings = '{"hotel_id": 2261}' WHERE id = $1`, e.hotel); err != nil {
		t.Fatal(err)
	}
	e.makeDue()
	wantOne(t, "Open after fix", e.run(), false, n)
	if r := e.row(n); r.closed || r.applied == nil || *r.applied || r.attempts != 0 {
		t.Errorf("final: %+v; want open, applied false, attempts 0", r)
	}
	if err := e.conn.QueryRow(e.ctx, `SELECT count(*) FROM channel_manager.incidents
		WHERE kind = 'stop_sale_failed' AND hotel_id = $1 AND resolved_at IS NULL`, e.hotel).Scan(&open); err != nil || open != 0 {
		t.Errorf("stop_sale_failed still open after a successful write: %d (%v)", open, err)
	}
}
