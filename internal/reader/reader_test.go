package reader_test

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"reflect"
	"sort"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/arabiabeds/channel-manager/internal/juniper"
	"github.com/arabiabeds/channel-manager/internal/reader"
	"github.com/arabiabeds/channel-manager/internal/store"
)

// The real store must satisfy the reader's interface.
var _ reader.Store = (*store.Store)(nil)

type syncCall struct {
	code  string
	rooms []store.RoomUpsert
}

type readCall struct {
	at    time.Time
	code  string
	limit int
}

type fakeStore struct {
	incidents    int
	incidentList []store.Incident
	errIncident  error
	mu           sync.Mutex

	hotels map[string]int64
	rows   []store.ArchiveRow // kept sorted by (FetchedAt, BookingCode)

	inited    int
	curAt     time.Time
	curCode   string
	cursorSet []readCall // SetBookingCursor history (limit unused)

	reads []readCall
	syncs []syncCall

	// maxReturn, when > 0, caps the rows one ReadArchive returns.
	maxReturn int

	errHotels, errInit, errCursor, errSetCursor, errRead error
	failSync                                             map[string]error

	onRead func()
}

func newFake() *fakeStore {
	return &fakeStore{hotels: map[string]int64{}, curAt: time.Date(2026, 1, 1, 0, 0, 0, 0, time.UTC)}
}

func (f *fakeStore) add(rows ...store.ArchiveRow) {
	f.rows = append(f.rows, rows...)
	sort.Slice(f.rows, func(i, j int) bool {
		return before(f.rows[i].FetchedAt, f.rows[i].BookingCode, f.rows[j].FetchedAt, f.rows[j].BookingCode)
	})
}

func before(at1 time.Time, c1 string, at2 time.Time, c2 string) bool {
	if !at1.Equal(at2) {
		return at1.Before(at2)
	}
	return c1 < c2
}

func (f *fakeStore) HotelIDsByTargetCode(context.Context) (map[string]int64, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.errHotels != nil {
		return nil, f.errHotels
	}
	m := map[string]int64{}
	for k, v := range f.hotels {
		m[k] = v
	}
	return m, nil
}

func (f *fakeStore) InitBookingCursor(context.Context) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.inited++
	return f.errInit
}

func (f *fakeStore) BookingCursor(context.Context) (time.Time, string, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.errCursor != nil {
		return time.Time{}, "", f.errCursor
	}
	return f.curAt, f.curCode, nil
}

func (f *fakeStore) SetBookingCursor(_ context.Context, at time.Time, code string) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.errSetCursor != nil {
		return f.errSetCursor
	}
	f.curAt, f.curCode = at, code
	f.cursorSet = append(f.cursorSet, readCall{at: at, code: code})
	return nil
}

func (f *fakeStore) ReadArchive(_ context.Context, at time.Time, code string, limit int) ([]store.ArchiveRow, error) {
	f.mu.Lock()
	f.reads = append(f.reads, readCall{at, code, limit})
	var out []store.ArchiveRow
	err := f.errRead
	if err == nil {
		max := limit
		if f.maxReturn > 0 && f.maxReturn < max {
			max = f.maxReturn
		}
		for _, r := range f.rows {
			if len(out) >= max {
				break
			}
			if before(at, code, r.FetchedAt, r.BookingCode) {
				out = append(out, r)
			}
		}
	}
	hook := f.onRead
	f.mu.Unlock()
	if hook != nil {
		hook()
	}
	if err != nil {
		return nil, err
	}
	return out, nil
}

func (f *fakeStore) SyncBooking(_ context.Context, code string, rooms []store.RoomUpsert) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	if err := f.failSync[code]; err != nil {
		return err
	}
	f.syncs = append(f.syncs, syncCall{code, append([]store.RoomUpsert(nil), rooms...)})
	return nil
}

func (f *fakeStore) OpenIncident(_ context.Context, in store.Incident) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.incidents++
	f.incidentList = append(f.incidentList, in)
	return f.errIncident
}

func discard() *slog.Logger { return slog.New(slog.NewTextHandler(io.Discard, nil)) }

// bookingXML builds a minimal booking with one line and one room per hotel
// code given. Names are invented.
func bookingXML(code, first, last string, cancelled bool, hotelCodes ...string) string {
	lc := "False"
	if cancelled {
		lc = "True"
	}
	var s strings.Builder
	s.WriteString(`<Booking Id="1" Status="OK" BookingCode="` + code + `">`)
	s.WriteString(`<Holder><NameHolder><![CDATA[` + first + `]]></NameHolder><LastName><![CDATA[` + last + `]]></LastName>`)
	s.WriteString(`<Country><![CDATA[XX]]></Country><Phone1><![CDATA[5550142]]></Phone1><Email><![CDATA[holder@example.invalid]]></Email></Holder>`)
	s.WriteString(`<Lines><Line IdBookLine="L-` + code + `" Status="OK" LineCancelled="` + lc + `">`)
	s.WriteString(`<CostCurrency>EUR</CostCurrency><NetCostLine>12.34</NetCostLine>`)
	s.WriteString(`<BeginTravelDate>2027-05-01T00:00:00</BeginTravelDate><EndTravelDate>2027-05-03T00:00:00</EndTravelDate><roomlist>`)
	for i, h := range hotelCodes {
		s.WriteString(fmt.Sprintf(`<room><JPCode> %s</JPCode><typeroom>RT%d</typeroom><boardtype type="AD"><![CDATA[BB]]></boardtype>`, h, i))
		s.WriteString(`<paxes><pax><name><![CDATA[` + first + `]]></name><lastname><![CDATA[` + last + ` ]]></lastname><typepax>Adult</typepax></pax></paxes>`)
		s.WriteString(`<contracts><contract id="9" issalescontract="false" type="X"></contract></contracts></room>`)
	}
	s.WriteString(`</roomlist><Paxes><Pax Id="1"><TipPax><![CDATA[0]]></TipPax><Age><![CDATA[33]]></Age></Pax></Paxes></Line></Lines></Booking>`)
	return s.String()
}

var t0 = time.Date(2026, 11, 1, 12, 0, 0, 0, time.UTC)

func row(code string, at time.Time, payload string) store.ArchiveRow {
	return store.ArchiveRow{BookingCode: code, FetchedAt: at, Payload: payload}
}

func wantUpserts(t *testing.T, payload string, hotels map[string]int64) []store.RoomUpsert {
	t.Helper()
	b, err := juniper.ParseBooking([]byte(payload))
	if err != nil {
		t.Fatal(err)
	}
	var out []store.RoomUpsert
	for _, r := range reader.Rooms(b, hotels) {
		j, err := json.Marshal(r.Desired)
		if err != nil {
			t.Fatal(err)
		}
		out = append(out, store.RoomUpsert{HotelID: r.HotelID, LineID: r.LineID, RoomIndex: r.RoomIndex, Status: r.Status, Desired: j})
	}
	return out
}

func jsonEqual(a, b []byte) bool {
	var x, y any
	if json.Unmarshal(a, &x) != nil || json.Unmarshal(b, &y) != nil {
		return false
	}
	return reflect.DeepEqual(x, y)
}

func sameUpserts(got, want []store.RoomUpsert) bool {
	if len(got) != len(want) {
		return false
	}
	for i := range got {
		g, w := got[i], want[i]
		if g.HotelID != w.HotelID || g.LineID != w.LineID || g.RoomIndex != w.RoomIndex || g.Status != w.Status || !jsonEqual(g.Desired, w.Desired) {
			return false
		}
	}
	return true
}

func TestRunOnceSyncsEveryParsedRow(t *testing.T) {
	f := newFake()
	f.hotels = map[string]int64{"JPHOT01": 5, "JPHOT02": 6}
	f.curAt, f.curCode = t0, "AAA"
	payA := bookingXML("BKA", "Ambrosine", "Pettigrew", false, "JPHOT01", "JPNONE", "JPHOT02")
	payB := bookingXML("BKB", "Barnaby", "Quillfeather", true, "JPHOT02")
	payC := bookingXML("BKC", "Cressida", "Thornwick", false, "JPNONE") // no known hotel
	f.add(
		row("OLD", t0.Add(-time.Minute), bookingXML("OLD", "X", "Y", false, "JPHOT01")), // before the cursor
		row("AAA", t0, bookingXML("AAA", "X", "Y", false, "JPHOT01")),                   // at the cursor
		row("BKA", t0, payA),
		row("BKB", t0.Add(time.Second), payB),
		row("BKC", t0.Add(2*time.Second), payC),
	)
	r := reader.New(f, discard())
	if err := r.RunOnce(context.Background()); err != nil {
		t.Fatalf("RunOnce: %v", err)
	}
	if f.inited == 0 {
		t.Error("InitBookingCursor not called")
	}
	if len(f.reads) == 0 || !f.reads[0].at.Equal(t0) || f.reads[0].code != "AAA" {
		t.Errorf("first ReadArchive = %+v; want from stored cursor (%v, AAA)", f.reads, t0)
	}
	for _, rc := range f.reads {
		if rc.limit != 200 {
			t.Errorf("ReadArchive limit = %d; want 200", rc.limit)
		}
	}
	if len(f.syncs) != 3 {
		t.Fatalf("SyncBooking calls = %d; want 3: %+v", len(f.syncs), f.syncs)
	}
	want := map[string][]store.RoomUpsert{
		"BKA": wantUpserts(t, payA, f.hotels),
		"BKB": wantUpserts(t, payB, f.hotels),
		"BKC": nil,
	}
	for i, code := range []string{"BKA", "BKB", "BKC"} {
		c := f.syncs[i]
		if c.code != code {
			t.Errorf("sync %d code = %q; want %q", i, c.code, code)
			continue
		}
		if !sameUpserts(c.rooms, want[code]) {
			t.Errorf("sync %s rooms =\n%+v\nwant\n%+v", code, c.rooms, want[code])
		}
	}
	if n := len(want["BKA"]); n != 2 {
		t.Errorf("sanity: BKA should have 2 known rooms, got %d", n)
	}
	if !f.curAt.Equal(t0.Add(2*time.Second)) || f.curCode != "BKC" {
		t.Errorf("cursor = (%v, %q); want (%v, BKC)", f.curAt, f.curCode, t0.Add(2*time.Second))
	}
}

func TestRunOnceSkipsUnparseable(t *testing.T) {
	f := newFake()
	f.hotels = map[string]int64{"JPHOT01": 5}
	f.add(
		row("GOOD1", t0.Add(1*time.Second), bookingXML("GOOD1", "Ambrosine", "Pettigrew", false, "JPHOT01")),
		row("BAD", t0.Add(2*time.Second), "<Booking BookingCode=\"BAD\"><Holder>"),
		row("GOOD2", t0.Add(3*time.Second), bookingXML("GOOD2", "Barnaby", "Quillfeather", false, "JPHOT01")),
	)
	if err := reader.New(f, discard()).RunOnce(context.Background()); err != nil {
		t.Fatalf("RunOnce: %v", err)
	}
	var codes []string
	for _, c := range f.syncs {
		codes = append(codes, c.code)
	}
	if !reflect.DeepEqual(codes, []string{"GOOD1", "GOOD2"}) {
		t.Errorf("synced %v; want [GOOD1 GOOD2]", codes)
	}
	if !f.curAt.Equal(t0.Add(3*time.Second)) || f.curCode != "GOOD2" {
		t.Errorf("cursor = (%v, %q); want past GOOD2", f.curAt, f.curCode)
	}
}

func TestRunOnceUnparseableLastStillMovesCursor(t *testing.T) {
	f := newFake()
	f.add(
		row("GOOD1", t0.Add(1*time.Second), bookingXML("GOOD1", "Ambrosine", "Pettigrew", false, "JPHOT01")),
		row("BAD", t0.Add(2*time.Second), "not xml at all"),
	)
	if err := reader.New(f, discard()).RunOnce(context.Background()); err != nil {
		t.Fatalf("RunOnce: %v", err)
	}
	if !f.curAt.Equal(t0.Add(2*time.Second)) || f.curCode != "BAD" {
		t.Errorf("cursor = (%v, %q); want (%v, BAD)", f.curAt, f.curCode, t0.Add(2*time.Second))
	}
}

func manyRows(n int) []store.ArchiveRow {
	var rows []store.ArchiveRow
	for i := 0; i < n; i++ {
		code := fmt.Sprintf("B%04d", i)
		// Pairs of rows share a fetched_at to exercise the booking code tie break.
		rows = append(rows, row(code, t0.Add(time.Duration(i/2)*time.Millisecond), bookingXML(code, "Ambrosine", "Pettigrew", false, "JPHOT01")))
	}
	return rows
}

func TestRunOnceBatches(t *testing.T) {
	f := newFake()
	f.hotels = map[string]int64{"JPHOT01": 5}
	rows := manyRows(450)
	f.add(rows...)
	if err := reader.New(f, discard()).RunOnce(context.Background()); err != nil {
		t.Fatalf("RunOnce: %v", err)
	}
	if len(f.syncs) != 450 {
		t.Fatalf("SyncBooking calls = %d; want 450", len(f.syncs))
	}
	for i, c := range f.syncs {
		if c.code != rows[i].BookingCode {
			t.Fatalf("sync %d = %q; want %q (no skips, no repeats)", i, c.code, rows[i].BookingCode)
		}
	}
	if len(f.reads) != 3 {
		t.Errorf("ReadArchive calls = %d; want 3 (200, 200, 50)", len(f.reads))
	}
	last := rows[len(rows)-1]
	if !f.curAt.Equal(last.FetchedAt) || f.curCode != last.BookingCode {
		t.Errorf("cursor = (%v, %q); want (%v, %q)", f.curAt, f.curCode, last.FetchedAt, last.BookingCode)
	}
}

func TestRunOnceShortBatchEndsRun(t *testing.T) {
	f := newFake()
	f.add(manyRows(300)...)
	f.maxReturn = 150 // store hands out fewer rows than asked for
	if err := reader.New(f, discard()).RunOnce(context.Background()); err != nil {
		t.Fatalf("RunOnce: %v", err)
	}
	if len(f.reads) != 1 {
		t.Errorf("ReadArchive calls = %d; want 1 after a short batch", len(f.reads))
	}
	if len(f.syncs) != 150 {
		t.Errorf("SyncBooking calls = %d; want 150", len(f.syncs))
	}
	if f.curCode != "B0149" {
		t.Errorf("cursor code = %q; want B0149", f.curCode)
	}
}

func TestRunOnceSyncErrorKeepsCursorBeforeFailingRow(t *testing.T) {
	for _, failIdx := range []int{0, 1, 199, 250} {
		f := newFake()
		rows := manyRows(300)
		f.add(rows...)
		failing := rows[failIdx]
		f.failSync = map[string]error{failing.BookingCode: errors.New("boom")}
		err := reader.New(f, discard()).RunOnce(context.Background())
		if err == nil {
			t.Errorf("fail at %d: RunOnce returned nil; want error", failIdx)
			continue
		}
		if !before(f.curAt, f.curCode, failing.FetchedAt, failing.BookingCode) {
			t.Errorf("fail at %d: cursor = (%v, %q); want before failing row (%v, %q)", failIdx, f.curAt, f.curCode, failing.FetchedAt, failing.BookingCode)
		}
		for _, s := range f.cursorSet {
			if !before(s.at, s.code, failing.FetchedAt, failing.BookingCode) {
				t.Errorf("fail at %d: cursor was saved at (%v, %q), at or past the failing row", failIdx, s.at, s.code)
			}
		}
	}
}

func TestRunOnceStoreErrors(t *testing.T) {
	boom := errors.New("store down")
	for name, set := range map[string]func(*fakeStore){
		"HotelIDsByTargetCode": func(f *fakeStore) { f.errHotels = boom },
		"InitBookingCursor":    func(f *fakeStore) { f.errInit = boom },
		"BookingCursor":        func(f *fakeStore) { f.errCursor = boom },
		"ReadArchive":          func(f *fakeStore) { f.errRead = boom },
		"SetBookingCursor":     func(f *fakeStore) { f.errSetCursor = boom },
	} {
		f := newFake()
		f.add(row("B1", t0.Add(time.Second), bookingXML("B1", "Ambrosine", "Pettigrew", false, "JPHOT01")))
		set(f)
		if err := reader.New(f, discard()).RunOnce(context.Background()); err == nil {
			t.Errorf("%s fails: RunOnce returned nil; want error", name)
		}
	}
}

// lockedBuffer is a goroutine-safe log sink.
type lockedBuffer struct {
	mu  sync.Mutex
	buf bytes.Buffer
}

func (b *lockedBuffer) Write(p []byte) (int, error) {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.buf.Write(p)
}

func (b *lockedBuffer) String() string {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.buf.String()
}

func TestLogsHoldNoPayload(t *testing.T) {
	const first, last = "Xanthippus", "Gloomsbury"
	var buf lockedBuffer
	log := slog.New(slog.NewJSONHandler(&buf, &slog.HandlerOptions{Level: slog.LevelDebug}))

	f := newFake()
	f.hotels = map[string]int64{"JPHOT01": 5}
	f.add(
		row("LOG1", t0.Add(1*time.Second), bookingXML("LOG1", first, last, false, "JPHOT01")),
		// Unparseable: malformed XML containing the guest name.
		row("LOG2", t0.Add(2*time.Second), `<Booking BookingCode="LOG2"><Holder><NameHolder>`+first+` `+last+`</NameHolder>`),
		// Unparseable: bad date.
		row("LOG3", t0.Add(3*time.Second), strings.Replace(bookingXML("LOG3", first, last, false, "JPHOT01"), "2027-05-01T00:00:00", first, 1)),
		// Wrong root.
		row("LOG4", t0.Add(4*time.Second), `<Guest>`+first+` `+last+`</Guest>`),
		row("LOG5", t0.Add(5*time.Second), bookingXML("LOG5", first, last, true, "JPHOT01")),
	)
	r := reader.New(f, log)
	if err := r.RunOnce(context.Background()); err != nil {
		t.Fatalf("RunOnce: %v", err)
	}
	// Also a failing run.
	f.curAt, f.curCode = t0, ""
	f.failSync = map[string]error{"LOG1": errors.New("sync failed")}
	_ = r.RunOnce(context.Background())

	out := buf.String()
	t.Logf("captured %d bytes of log output", len(out))
	for _, s := range []string{first, last, "holder@example.invalid", "5550142", "<Booking", "CDATA", "NameHolder"} {
		if strings.Contains(out, s) {
			t.Errorf("log contains %q:\n%s", s, out)
		}
	}
}

func TestRunStopsOnCancel(t *testing.T) {
	f := newFake()
	f.add(row("B1", t0.Add(time.Second), bookingXML("B1", "Ambrosine", "Pettigrew", false, "JPHOT01")))
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	firstRead := make(chan struct{})
	var once sync.Once
	f.onRead = func() { once.Do(func() { close(firstRead) }) }

	done := make(chan struct{})
	go func() {
		reader.New(f, discard()).Run(ctx)
		close(done)
	}()
	select {
	case <-firstRead:
	case <-time.After(5 * time.Second):
		t.Fatal("Run did not start a RunOnce within 5s")
	}
	// Let the first RunOnce finish.
	deadline := time.Now().Add(2 * time.Second)
	for {
		f.mu.Lock()
		n := len(f.syncs)
		f.mu.Unlock()
		if n > 0 || time.Now().After(deadline) {
			break
		}
		time.Sleep(10 * time.Millisecond)
	}
	cancel()
	select {
	case <-done:
	case <-time.After(2 * time.Second):
		t.Fatal("Run did not return within 2s of cancel")
	}
}
