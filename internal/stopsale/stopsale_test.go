package stopsale_test

import (
	"context"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"reflect"
	"sort"
	"sync"
	"testing"
	"time"

	"github.com/arabiabeds/channel-manager/internal/juniper"
	"github.com/arabiabeds/channel-manager/internal/stopsale"
	"github.com/arabiabeds/channel-manager/internal/store"
)

// The real store must satisfy the writer's interface.
var _ stopsale.Store = (*store.Store)(nil)

// ---- fakes ----

type keyedCall struct {
	Keys   []store.StopSaleKey
	Closed bool
	Delay  time.Duration
}

type resolveCall struct {
	Kind        string
	HotelID     int64
	BookingCode string
	Seq         int
}

type fakeStore struct {
	mu        sync.Mutex
	rows      []store.StopSaleRow
	limits    []int
	applied   []keyedCall
	retries   []keyedCall
	postpones []keyedCall
	incidents []store.Incident
	resolves  []resolveCall
	fail      map[string]error
}

func newStore(rows ...store.StopSaleRow) *fakeStore {
	return &fakeStore{rows: rows, fail: map[string]error{}}
}

func (s *fakeStore) DueStopSales(_ context.Context, limit int) ([]store.StopSaleRow, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.limits = append(s.limits, limit)
	if err := s.fail["DueStopSales"]; err != nil {
		return nil, err
	}
	return append([]store.StopSaleRow(nil), s.rows...), nil
}

func (s *fakeStore) StopSalesApplied(_ context.Context, keys []store.StopSaleKey, closed bool) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.applied = append(s.applied, keyedCall{Keys: append([]store.StopSaleKey(nil), keys...), Closed: closed})
	return s.fail["StopSalesApplied"]
}

func (s *fakeStore) StopSalesRetry(_ context.Context, keys []store.StopSaleKey, delay time.Duration) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.retries = append(s.retries, keyedCall{Keys: append([]store.StopSaleKey(nil), keys...), Delay: delay})
	return s.fail["StopSalesRetry"]
}

func (s *fakeStore) StopSalesPostpone(_ context.Context, keys []store.StopSaleKey, delay time.Duration) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.postpones = append(s.postpones, keyedCall{Keys: append([]store.StopSaleKey(nil), keys...), Delay: delay})
	return s.fail["StopSalesPostpone"]
}

func (s *fakeStore) OpenIncident(_ context.Context, in store.Incident) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.incidents = append(s.incidents, in)
	return s.fail["OpenIncident"]
}

func (s *fakeStore) ResolveIncidents(_ context.Context, kind string, hotelID int64, code string, seq int) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.resolves = append(s.resolves, resolveCall{kind, hotelID, code, seq})
	return s.fail["ResolveIncidents"]
}

type fakeUpdater struct {
	mu   sync.Mutex
	reqs []juniper.StopSaleRequest
	errs map[int]error // by HotelCode
}

func (u *fakeUpdater) Update(_ context.Context, req juniper.StopSaleRequest) error {
	u.mu.Lock()
	defer u.mu.Unlock()
	u.reqs = append(u.reqs, req)
	return u.errs[req.HotelCode]
}

func (u *fakeUpdater) find(t *testing.T, hotelCode int, closeIt bool) juniper.StopSaleRequest {
	t.Helper()
	var out []juniper.StopSaleRequest
	for _, r := range u.reqs {
		if r.HotelCode == hotelCode && r.Close == closeIt {
			out = append(out, r)
		}
	}
	if len(out) != 1 {
		t.Fatalf("%d Updates for hotel code %d close=%v; want 1 (all: %+v)", len(out), hotelCode, closeIt, u.reqs)
	}
	return out[0]
}

func discard() *slog.Logger { return slog.New(slog.NewTextHandler(io.Discard, nil)) }

// ---- fixtures ----

const settings2261 = `{"hotel_id": 2261, "contract_type": "Allotment"}`

func ssr(hotel int64, settings, room, night string, closed bool, attempts int) store.StopSaleRow {
	return store.StopSaleRow{HotelID: hotel, TargetSettings: []byte(settings), RoomCode: room, Night: night, Closed: closed, Attempts: attempts}
}

func keyOf(r store.StopSaleRow) store.StopSaleKey {
	return store.StopSaleKey{HotelID: r.HotelID, RoomCode: r.RoomCode, Night: r.Night}
}

func keysOf(rows ...store.StopSaleRow) []store.StopSaleKey {
	var out []store.StopSaleKey
	for _, r := range rows {
		out = append(out, keyOf(r))
	}
	return sortKeys(out)
}

func sortKeys(k []store.StopSaleKey) []store.StopSaleKey {
	k = append([]store.StopSaleKey(nil), k...)
	sort.Slice(k, func(i, j int) bool {
		return fmt.Sprint(k[i]) < fmt.Sprint(k[j])
	})
	return k
}

// callFor returns the single keyed call whose keys belong to hotel (and, for
// applied calls, the given closed value).
func callsFor(calls []keyedCall, hotel int64) []keyedCall {
	var out []keyedCall
	for _, c := range calls {
		if len(c.Keys) > 0 && c.Keys[0].HotelID == hotel {
			out = append(out, c)
		}
	}
	return out
}

func runOnce(t *testing.T, st *fakeStore, up *fakeUpdater) {
	t.Helper()
	if err := stopsale.New(st, up, discard()).RunOnce(context.Background()); err != nil {
		t.Fatalf("RunOnce: %v", err)
	}
}

// ---- tests ----

func TestGroupsIntoOneUpdatePerHotel(t *testing.T) {
	h1 := []store.StopSaleRow{
		ssr(1, settings2261, "195171", "2026-09-30", true, 0),
		ssr(1, settings2261, "195171", "2026-10-01", true, 0),
		ssr(1, settings2261, "195172", "2026-09-24", true, 0),
		ssr(1, settings2261, "195172", "2026-09-25", true, 0),
		ssr(1, settings2261, "195172", "2026-09-26", true, 0),
		ssr(1, settings2261, "195172", "2026-09-28", true, 0),
	}
	h2 := []store.StopSaleRow{ssr(2, `{"hotel_id": 3300}`, "400", "2026-11-05", true, 0)}
	st := newStore(append(append([]store.StopSaleRow(nil), h1...), h2...)...)
	up := &fakeUpdater{}
	runOnce(t, st, up)

	if !reflect.DeepEqual(st.limits, []int{2000}) {
		t.Errorf("DueStopSales limits = %v; want [2000]", st.limits)
	}
	if len(up.reqs) != 2 {
		t.Fatalf("%d Updates; want 2: %+v", len(up.reqs), up.reqs)
	}
	r1 := up.find(t, 2261, true)
	want1 := juniper.StopSaleRequest{
		HotelCode: 2261, ContractType: "Allotment", Close: true,
		Items: []juniper.StopSaleItem{
			{RoomTypeCode: 195171, Ranges: [][2]string{{"2026-09-30", "2026-10-01"}}},
			{RoomTypeCode: 195172, Ranges: [][2]string{{"2026-09-24", "2026-09-26"}, {"2026-09-28", "2026-09-28"}}},
		},
	}
	if !reflect.DeepEqual(r1, want1) {
		t.Errorf("hotel 1 Update =\n%+v\nwant\n%+v", r1, want1)
	}
	r2 := up.find(t, 3300, true)
	want2 := juniper.StopSaleRequest{
		HotelCode: 3300, ContractType: "", Close: true,
		Items: []juniper.StopSaleItem{{RoomTypeCode: 400, Ranges: [][2]string{{"2026-11-05", "2026-11-05"}}}},
	}
	if !reflect.DeepEqual(r2, want2) {
		t.Errorf("hotel 2 Update =\n%+v\nwant\n%+v", r2, want2)
	}

	for hotel, rows := range map[int64][]store.StopSaleRow{1: h1, 2: h2} {
		a := callsFor(st.applied, hotel)
		if len(a) != 1 {
			t.Errorf("hotel %d: StopSalesApplied calls = %+v; want 1", hotel, a)
			continue
		}
		if !a[0].Closed || !reflect.DeepEqual(sortKeys(a[0].Keys), keysOf(rows...)) {
			t.Errorf("hotel %d: StopSalesApplied(%v, %v); want (%v, true)", hotel, a[0].Keys, a[0].Closed, keysOf(rows...))
		}
		found := false
		for _, r := range st.resolves {
			if r == (resolveCall{"stop_sale_failed", hotel, "", 0}) {
				found = true
			}
		}
		if !found {
			t.Errorf("hotel %d: no ResolveIncidents(stop_sale_failed, %d, \"\", 0); got %+v", hotel, hotel, st.resolves)
		}
	}
	if len(st.retries) != 0 || len(st.incidents) != 0 {
		t.Errorf("retries %+v incidents %+v; want none", st.retries, st.incidents)
	}
}

func TestCloseAndOpenForOneHotel(t *testing.T) {
	cl := []store.StopSaleRow{ssr(1, settings2261, "195171", "2026-09-24", true, 0), ssr(1, settings2261, "195171", "2026-09-25", true, 0)}
	op := []store.StopSaleRow{ssr(1, settings2261, "195171", "2026-09-27", false, 0), ssr(1, settings2261, "195172", "2026-09-27", false, 0)}
	st := newStore(cl[0], cl[1], op[0], op[1])
	up := &fakeUpdater{}
	runOnce(t, st, up)
	if len(up.reqs) != 2 {
		t.Fatalf("%d Updates; want 2", len(up.reqs))
	}
	c := up.find(t, 2261, true)
	if want := []juniper.StopSaleItem{{RoomTypeCode: 195171, Ranges: [][2]string{{"2026-09-24", "2026-09-25"}}}}; !reflect.DeepEqual(c.Items, want) {
		t.Errorf("Close items = %+v; want %+v", c.Items, want)
	}
	o := up.find(t, 2261, false)
	if want := []juniper.StopSaleItem{
		{RoomTypeCode: 195171, Ranges: [][2]string{{"2026-09-27", "2026-09-27"}}},
		{RoomTypeCode: 195172, Ranges: [][2]string{{"2026-09-27", "2026-09-27"}}},
	}; !reflect.DeepEqual(o.Items, want) {
		t.Errorf("Open items = %+v; want %+v", o.Items, want)
	}
	if len(st.applied) != 2 {
		t.Fatalf("StopSalesApplied calls = %+v; want 2", st.applied)
	}
	for _, a := range st.applied {
		want := keysOf(op...)
		if a.Closed {
			want = keysOf(cl...)
		}
		if !reflect.DeepEqual(sortKeys(a.Keys), want) {
			t.Errorf("StopSalesApplied(%v, %v); want keys %v", a.Keys, a.Closed, want)
		}
	}
}

func TestUpdateErrorRetriesWithBackoff(t *testing.T) {
	boom := errors.New("juniper: IP_NOT_REGISTERED: not allowed")
	failing := []store.StopSaleRow{
		ssr(1, settings2261, "195171", "2026-09-24", true, 0),
		ssr(1, settings2261, "195171", "2026-09-25", true, 2),
	}
	ok := ssr(2, `{"hotel_id": 3300}`, "400", "2026-11-05", true, 0)
	st := newStore(failing[0], failing[1], ok)
	up := &fakeUpdater{errs: map[int]error{2261: boom}}
	runOnce(t, st, up)

	if len(up.reqs) != 2 {
		t.Errorf("%d Updates; want 2 (other group still processed)", len(up.reqs))
	}
	want := store.Incident{Kind: "stop_sale_failed", Priority: "high", HotelID: 1, Detail: boom.Error()}
	if len(st.incidents) != 1 || st.incidents[0] != want {
		t.Errorf("incidents = %+v; want [%+v]", st.incidents, want)
	}
	r := callsFor(st.retries, 1)
	if len(r) != 1 || r[0].Delay != 4*time.Minute || !reflect.DeepEqual(sortKeys(r[0].Keys), keysOf(failing...)) {
		t.Errorf("StopSalesRetry = %+v; want keys %v, 4m", r, keysOf(failing...))
	}
	if a := callsFor(st.applied, 1); len(a) != 0 {
		t.Errorf("StopSalesApplied called for failing hotel: %+v", a)
	}
	if a := callsFor(st.applied, 2); len(a) != 1 {
		t.Errorf("StopSalesApplied for hotel 2 = %+v; want 1", a)
	}
}

func TestBackoffTable(t *testing.T) {
	want := map[int]time.Duration{0: 60 * time.Second, 1: 2 * time.Minute, 2: 4 * time.Minute, 10: time.Hour, 40: time.Hour}
	var rows []store.StopSaleRow
	errs := map[int]error{}
	hotel := int64(0)
	byHotel := map[int64]int{}
	for attempts := range want {
		hotel++
		code := 5000 + int(hotel)
		s := fmt.Sprintf(`{"hotel_id": %d}`, code)
		rows = append(rows, ssr(hotel, s, "100", "2026-09-01", true, 0), ssr(hotel, s, "100", "2026-09-02", true, attempts))
		errs[code] = errors.New("juniper down")
		byHotel[hotel] = attempts
	}
	sort.Slice(rows, func(i, j int) bool { return rows[i].HotelID < rows[j].HotelID })
	st := newStore(rows...)
	runOnce(t, st, &fakeUpdater{errs: errs})
	for h, attempts := range byHotel {
		r := callsFor(st.retries, h)
		if len(r) != 1 || r[0].Delay != want[attempts] {
			t.Errorf("max attempts %d: retries = %+v; want delay %v", attempts, r, want[attempts])
		}
	}
}

func TestBadSettingsOrRoomCode(t *testing.T) {
	cases := []struct {
		name     string
		settings string
		rooms    []string
	}{
		{"no hotel_id", `{}`, []string{"100"}},
		{"zero hotel_id", `{"hotel_id": 0}`, []string{"100"}},
		{"negative hotel_id", `{"hotel_id": -4}`, []string{"100"}},
		{"not json", `not json`, []string{"100"}},
		{"letters room code", settings2261, []string{"DBL"}},
		{"zero room code", settings2261, []string{"0"}},
		{"negative room code", settings2261, []string{"-7"}},
		{"one bad room among good", settings2261, []string{"100", "DBL"}},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			var bad []store.StopSaleRow
			for _, room := range tc.rooms {
				bad = append(bad, ssr(1, tc.settings, room, "2026-09-24", true, 0))
			}
			good := ssr(2, `{"hotel_id": 3300}`, "400", "2026-11-05", true, 0)
			st := newStore(append(bad, good)...)
			up := &fakeUpdater{}
			runOnce(t, st, up)
			for _, r := range up.reqs {
				if r.HotelCode != 3300 {
					t.Errorf("Update sent for the bad group: %+v", r)
				}
			}
			if len(up.reqs) != 1 {
				t.Errorf("%d Updates; want 1 (the good group)", len(up.reqs))
			}
			if len(st.incidents) != 1 || st.incidents[0].Kind != "stop_sale_failed" || st.incidents[0].Priority != "high" || st.incidents[0].HotelID != 1 {
				t.Errorf("incidents = %+v; want one stop_sale_failed/high for hotel 1", st.incidents)
			}
			// Refused before any call: postponed by 1h, no attempt counted,
			// applied_closed kept (StopSalesPostpone, not StopSalesRetry).
			r := callsFor(st.postpones, 1)
			if len(r) != 1 || r[0].Delay != time.Hour || !reflect.DeepEqual(sortKeys(r[0].Keys), keysOf(bad...)) {
				t.Errorf("StopSalesPostpone = %+v; want keys %v, 1h", r, keysOf(bad...))
			}
			if rr := callsFor(st.retries, 1); len(rr) != 0 {
				t.Errorf("StopSalesRetry for a refusal without a call: %+v", rr)
			}
			if a := callsFor(st.applied, 1); len(a) != 0 {
				t.Errorf("StopSalesApplied for bad group: %+v", a)
			}
		})
	}
}

func TestStoreErrorsFailRunOnce(t *testing.T) {
	boom := errors.New("db down")
	cases := []struct {
		method string
		upErr  error
	}{
		{"DueStopSales", nil},
		{"StopSalesApplied", nil},
		{"ResolveIncidents", nil},
		{"OpenIncident", errors.New("juniper down")},
		{"StopSalesRetry", errors.New("juniper down")},
		{"StopSalesPostpone", nil}, // with invalid settings, below
	}
	for _, tc := range cases {
		t.Run(tc.method, func(t *testing.T) {
			settings := settings2261
			if tc.method == "StopSalesPostpone" {
				settings = `{}`
			}
			st := newStore(ssr(1, settings, "100", "2026-09-24", true, 0))
			st.fail[tc.method] = boom
			up := &fakeUpdater{errs: map[int]error{2261: tc.upErr}}
			if err := stopsale.New(st, up, discard()).RunOnce(context.Background()); err == nil {
				t.Errorf("RunOnce returned nil with %s failing", tc.method)
			}
		})
	}
}

func TestRunStopsOnCancel(t *testing.T) {
	st := newStore(ssr(1, settings2261, "100", "2026-09-24", true, 0))
	w := stopsale.New(st, &fakeUpdater{}, discard())
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan struct{})
	go func() { w.Run(ctx); close(done) }()
	time.Sleep(200 * time.Millisecond)
	cancel()
	select {
	case <-done:
	case <-time.After(2 * time.Second):
		t.Fatal("Run did not return within 2s of cancellation")
	}
}
