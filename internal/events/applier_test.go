package events_test

import (
	"context"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"reflect"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/arabiabeds/channel-manager/internal/events"
	"github.com/arabiabeds/channel-manager/internal/store"
)

type hotelRec struct {
	id       int64
	settings []byte
}

type applyCall struct {
	ev      store.InboundEvent
	hotelID int64
	ch      store.EventChanges
}

// fakeApplyStore hands out scripted batches and records every call.
type fakeApplyStore struct {
	mu        sync.Mutex
	batches   [][]store.InboundEvent
	limits    []int
	hotels    map[string]hotelRec // key source+"/"+ref
	lookups   []string
	applied   []applyCall
	skipped   []store.InboundEvent
	incidents []store.Incident

	pendingErr, applyErr, skipErr, hotelErr, incErr error
}

func (f *fakeApplyStore) PendingEvents(_ context.Context, limit int) ([]store.InboundEvent, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.limits = append(f.limits, limit)
	if f.pendingErr != nil {
		return nil, f.pendingErr
	}
	if len(f.batches) == 0 {
		return nil, nil
	}
	b := f.batches[0]
	f.batches = f.batches[1:]
	return b, nil
}

func (f *fakeApplyStore) ApplyEvent(_ context.Context, ev store.InboundEvent, hotelID int64, ch store.EventChanges) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.applied = append(f.applied, applyCall{ev, hotelID, ch})
	return f.applyErr
}

func (f *fakeApplyStore) SkipEvent(_ context.Context, ev store.InboundEvent) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.skipped = append(f.skipped, ev)
	return f.skipErr
}

func (f *fakeApplyStore) HotelBySourceRef(_ context.Context, source, ref string) (int64, []byte, bool, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.lookups = append(f.lookups, source+"/"+ref)
	if f.hotelErr != nil {
		return 0, nil, false, f.hotelErr
	}
	h, ok := f.hotels[source+"/"+ref]
	return h.id, h.settings, ok, nil
}

func (f *fakeApplyStore) OpenIncident(_ context.Context, in store.Incident) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.incidents = append(f.incidents, in)
	return f.incErr
}

func discard() *slog.Logger { return slog.New(slog.NewTextHandler(io.Discard, nil)) }

var (
	recvAt  = time.Date(2026, 11, 23, 10, 0, 0, 0, time.UTC)
	eventAt = time.Date(2026, 11, 23, 9, 42, 15, 4211000, time.UTC)
)

func inEv(id string) store.InboundEvent {
	return store.InboundEvent{
		Source: "kwentra", SourceEventID: id, BodySHA256: []byte{1, 2},
		HubEventID: "hub-" + id, SourceHotelRef: "1478", DataType: "availability",
		EventTime: eventAt, ReceivedAt: recvAt, Body: []byte(`{"event_id":"` + id + `"}`),
	}
}

func applierEnv(src *fakeSource, evs ...store.InboundEvent) (*fakeApplyStore, *events.Applier) {
	st := &fakeApplyStore{
		batches: [][]store.InboundEvent{evs},
		hotels:  map[string]hotelRec{"kwentra/1478": {id: 11, settings: []byte(`{"channel_id":7}`)}},
	}
	return st, events.NewApplier(st, map[string]events.Source{"kwentra": src}, discard())
}

func runOnce(t *testing.T, a *events.Applier) {
	t.Helper()
	if err := a.RunOnce(context.Background()); err != nil {
		t.Fatalf("RunOnce: %v", err)
	}
}

func goodChanges() events.Changes {
	return events.Changes{
		Avail: []events.AvailChange{
			{RoomRef: "3", From: "2026-12-01", To: "2026-12-04", Avail: 6},
			{RoomRef: "3", From: "2026-12-05", To: "2026-12-05", Avail: 0},
		},
		Rates: []events.RateChange{{
			RateRef: "25", RoomRef: "4", From: "2026-12-01", To: "2026-12-20", Currency: "USD",
			Adults: [6]string{"90", "120", "150", "0", "0", "0"}, Child: [3]string{"0", "15", "25"},
		}},
	}
}

func TestApplierBatches(t *testing.T) {
	mk := func(n int, prefix string) []store.InboundEvent {
		out := make([]store.InboundEvent, n)
		for i := range out {
			out[i] = inEv(fmt.Sprintf("%s-%d", prefix, i))
			out[i].SourceHotelRef = "unknown"
		}
		return out
	}
	cases := []struct {
		name  string
		sizes []int
		calls int
	}{
		{"short first batch", []int{30}, 1},
		{"empty first batch", []int{0}, 1},
		{"full then short", []int{100, 100, 30}, 3},
		{"full then empty", []int{100, 0}, 2},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			st := &fakeApplyStore{hotels: map[string]hotelRec{}}
			total := 0
			for i, n := range tc.sizes {
				st.batches = append(st.batches, mk(n, fmt.Sprint(i)))
				total += n
			}
			// One more full batch that must never be read.
			st.batches = append(st.batches, mk(100, "extra"))
			a := events.NewApplier(st, map[string]events.Source{"kwentra": &fakeSource{}}, discard())
			runOnce(t, a)
			if len(st.limits) != tc.calls {
				t.Errorf("PendingEvents called %d times; want %d", len(st.limits), tc.calls)
			}
			for _, l := range st.limits {
				if l != 100 {
					t.Errorf("PendingEvents limit = %d; want 100", l)
				}
			}
			if len(st.skipped) != total {
				t.Errorf("skipped %d events; want %d", len(st.skipped), total)
			}
		})
	}
}

func TestApplierNoAdapter(t *testing.T) {
	src := &fakeSource{changes: goodChanges()}
	ev := inEv("e1")
	ev.Source = "nosuch"
	st, a := applierEnv(src, ev)
	st.hotels["nosuch/1478"] = hotelRec{id: 11}
	runOnce(t, a)
	if len(st.skipped) != 1 || st.skipped[0].SourceEventID != "e1" {
		t.Errorf("skipped = %+v; want e1", st.skipped)
	}
	if len(st.applied) != 0 || len(st.incidents) != 0 || len(st.lookups) != 0 {
		t.Errorf("applied=%d incidents=%d lookups=%v; want nothing else", len(st.applied), len(st.incidents), st.lookups)
	}
	if n := len(src.changesCalls()); n != 0 {
		t.Errorf("Changes called %d times", n)
	}
}

func TestApplierUnknownHotel(t *testing.T) {
	src := &fakeSource{changes: goodChanges()}
	ev := inEv("e1")
	ev.SourceHotelRef = "9999"
	st, a := applierEnv(src, ev)
	runOnce(t, a)
	if len(st.skipped) != 1 {
		t.Errorf("skipped %d; want 1", len(st.skipped))
	}
	if len(st.applied) != 0 || len(st.incidents) != 0 {
		t.Errorf("applied=%d incidents=%d; want 0", len(st.applied), len(st.incidents))
	}
	if n := len(src.changesCalls()); n != 0 {
		t.Errorf("Changes called %d times; want 0", n)
	}
	if !reflect.DeepEqual(st.lookups, []string{"kwentra/9999"}) {
		t.Errorf("lookups = %v; want [kwentra/9999]", st.lookups)
	}
}

func checkUnreadable(t *testing.T, st *fakeApplyStore, ev store.InboundEvent) {
	t.Helper()
	if len(st.applied) != 0 {
		t.Errorf("ApplyEvent called %d times; want 0", len(st.applied))
	}
	if len(st.incidents) != 1 {
		t.Fatalf("incidents = %+v; want 1", st.incidents)
	}
	in := st.incidents[0]
	if in.Kind != "event_unreadable" || in.Priority != "high" || in.HotelID != 11 {
		t.Errorf("incident = %+v; want kind event_unreadable, priority high, hotel 11", in)
	}
	if !strings.Contains(in.Detail, ev.Source) || !strings.Contains(in.Detail, ev.SourceEventID) {
		t.Errorf("incident detail %q does not mention source %q and event id %q", in.Detail, ev.Source, ev.SourceEventID)
	}
	if len(st.skipped) != 1 || st.skipped[0].SourceEventID != ev.SourceEventID {
		t.Errorf("skipped = %+v; want the event", st.skipped)
	}
}

func TestApplierChangesError(t *testing.T) {
	src := &fakeSource{chErr: errors.New("bad item")}
	ev := inEv("ev-unreadable-77")
	st, a := applierEnv(src, ev)
	runOnce(t, a)
	checkUnreadable(t, st, ev)
}

func TestApplierApplies(t *testing.T) {
	src := &fakeSource{changes: goodChanges()}
	ev := inEv("e1")
	st, a := applierEnv(src, ev)
	runOnce(t, a)
	calls := src.changesCalls()
	if len(calls) != 1 || string(calls[0].body) != string(ev.Body) || string(calls[0].settings) != `{"channel_id":7}` {
		t.Errorf("Changes calls = %q; want body and hotel settings", calls)
	}
	if len(st.applied) != 1 {
		t.Fatalf("ApplyEvent called %d times; want 1", len(st.applied))
	}
	got := st.applied[0]
	if got.ev.SourceEventID != "e1" || got.hotelID != 11 {
		t.Errorf("ApplyEvent(ev %q, hotel %d); want e1, 11", got.ev.SourceEventID, got.hotelID)
	}
	wantAvail := []store.EventAvail{
		{RoomRef: "3", From: "2026-12-01", To: "2026-12-04", Avail: 6},
		{RoomRef: "3", From: "2026-12-05", To: "2026-12-05", Avail: 0},
	}
	wantRates := []store.EventRate{{
		RateRef: "25", RoomRef: "4", From: "2026-12-01", To: "2026-12-20", Currency: "USD",
		Adults: [6]string{"90", "120", "150", "0", "0", "0"}, Child: [3]string{"0", "15", "25"},
	}}
	if !reflect.DeepEqual(got.ch.Avail, wantAvail) {
		t.Errorf("Avail = %+v; want %+v", got.ch.Avail, wantAvail)
	}
	if !reflect.DeepEqual(got.ch.Rates, wantRates) {
		t.Errorf("Rates = %+v; want %+v", got.ch.Rates, wantRates)
	}
	if !got.ch.At.Equal(eventAt) {
		t.Errorf("At = %v; want event time %v", got.ch.At, eventAt)
	}
	if len(st.incidents) != 0 {
		t.Errorf("incidents = %+v", st.incidents)
	}
}

func TestApplierAtFallsBackToReceivedAt(t *testing.T) {
	src := &fakeSource{changes: goodChanges()}
	ev := inEv("e1")
	ev.EventTime = time.Time{}
	st, a := applierEnv(src, ev)
	runOnce(t, a)
	if len(st.applied) != 1 {
		t.Fatalf("ApplyEvent called %d times; want 1", len(st.applied))
	}
	if at := st.applied[0].ch.At; !at.Equal(recvAt) {
		t.Errorf("At = %v; want received_at %v", at, recvAt)
	}
}

func TestApplierInvalidChanges(t *testing.T) {
	avail := func(from, to string) events.Changes {
		return events.Changes{Avail: []events.AvailChange{
			{RoomRef: "3", From: "2026-12-01", To: "2026-12-02", Avail: 1}, // a valid one first
			{RoomRef: "3", From: from, To: to, Avail: 1},
		}}
	}
	rate := func(from, to string) events.Changes {
		return events.Changes{Rates: []events.RateChange{{RateRef: "25", RoomRef: "3", From: from, To: to, Currency: "USD",
			Adults: [6]string{"1", "0", "0", "0", "0", "0"}, Child: [3]string{"0", "0", "0"}}}}
	}
	// 1100 nights inclusive: 2026-01-01 + 1099 days.
	last1100 := time.Date(2026, 1, 1, 0, 0, 0, 0, time.UTC).AddDate(0, 0, 1099).Format("2006-01-02")
	last1101 := time.Date(2026, 1, 1, 0, 0, 0, 0, time.UTC).AddDate(0, 0, 1100).Format("2006-01-02")
	cases := []struct {
		name string
		ch   events.Changes
	}{
		{"avail bad from", avail("2026-13-01", "2026-12-02")},
		{"avail bad to", avail("2026-12-01", "2026-02-30")},
		{"avail empty from", avail("", "2026-12-02")},
		{"avail garbage to", avail("2026-12-01", "tomorrow")},
		{"avail datetime", avail("2026-12-01T00:00:00Z", "2026-12-02")},
		{"avail to before from", avail("2026-12-05", "2026-12-04")},
		{"avail 1101 nights", avail("2026-01-01", last1101)},
		{"rate bad from", rate("2026/12/01", "2026-12-02")},
		{"rate to before from", rate("2026-12-05", "2026-12-01")},
		{"rate 1101 nights", rate("2026-01-01", last1101)},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			src := &fakeSource{changes: tc.ch}
			ev := inEv("ev-invalid-5")
			st, a := applierEnv(src, ev)
			runOnce(t, a)
			checkUnreadable(t, st, ev)
		})
	}
	for _, tc := range []struct {
		name string
		ch   events.Changes
	}{
		{"avail exactly 1100 nights", avail("2026-01-01", last1100)},
		{"rate exactly 1100 nights", rate("2026-01-01", last1100)},
		{"single night", avail("2026-12-01", "2026-12-01")},
	} {
		t.Run(tc.name, func(t *testing.T) {
			src := &fakeSource{changes: tc.ch}
			st, a := applierEnv(src, inEv("e1"))
			runOnce(t, a)
			if len(st.applied) != 1 || len(st.incidents) != 0 {
				t.Errorf("applied=%d incidents=%+v; want applied once, no incident", len(st.applied), st.incidents)
			}
		})
	}
}

func TestApplierStoreErrors(t *testing.T) {
	boom := errors.New("store down")
	cases := []struct {
		name  string
		set   func(*fakeApplyStore)
		chErr error
		ref   string
	}{
		{"PendingEvents", func(f *fakeApplyStore) { f.pendingErr = boom }, nil, "1478"},
		{"HotelBySourceRef", func(f *fakeApplyStore) { f.hotelErr = boom }, nil, "1478"},
		{"ApplyEvent", func(f *fakeApplyStore) { f.applyErr = boom }, nil, "1478"},
		{"SkipEvent", func(f *fakeApplyStore) { f.skipErr = boom }, nil, "9999"},
		{"OpenIncident", func(f *fakeApplyStore) { f.incErr = boom }, errors.New("bad"), "1478"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			src := &fakeSource{changes: goodChanges(), chErr: tc.chErr}
			ev := inEv("e1")
			ev.SourceHotelRef = tc.ref
			st, a := applierEnv(src, ev)
			tc.set(st)
			if err := a.RunOnce(context.Background()); err == nil {
				t.Error("RunOnce = nil; want error")
			}
		})
	}
}

func TestApplierRunStopsOnCancel(t *testing.T) {
	st := &fakeApplyStore{hotels: map[string]hotelRec{}}
	a := events.NewApplier(st, map[string]events.Source{"kwentra": &fakeSource{}}, discard())
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan struct{})
	go func() {
		a.Run(ctx)
		close(done)
	}()
	time.Sleep(200 * time.Millisecond)
	cancel()
	select {
	case <-done:
	case <-time.After(2 * time.Second):
		t.Fatal("Run did not return within 2 s of cancellation")
	}
}
