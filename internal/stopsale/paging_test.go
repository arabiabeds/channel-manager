package stopsale_test

import (
	"context"
	"errors"
	"fmt"
	"sort"
	"sync"
	"testing"
	"time"

	"github.com/arabiabeds/channel-manager/internal/stopsale"
	"github.com/arabiabeds/channel-manager/internal/store"
)

// pagingStore serves the due rows in order, limit at a time, and drops a row
// from the due set once it is applied or postponed, like the real store.
type pagingStore struct {
	mu        sync.Mutex
	due       []store.StopSaleRow
	fetches   int
	applied   int
	retried   int
	postponed int
}

func (s *pagingStore) DueStopSales(_ context.Context, limit int) ([]store.StopSaleRow, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.fetches++
	if s.fetches > 1000 {
		return nil, errors.New("too many fetches")
	}
	n := min(limit, len(s.due))
	return append([]store.StopSaleRow(nil), s.due[:n]...), nil
}

func (s *pagingStore) drop(keys []store.StopSaleKey) {
	gone := map[store.StopSaleKey]bool{}
	for _, k := range keys {
		gone[k] = true
	}
	var rest []store.StopSaleRow
	for _, r := range s.due {
		if !gone[keyOf(r)] {
			rest = append(rest, r)
		}
	}
	s.due = rest
}

func (s *pagingStore) StopSalesApplied(_ context.Context, keys []store.StopSaleKey, _ bool) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.applied += len(keys)
	s.drop(keys)
	return nil
}

func (s *pagingStore) StopSalesRetry(_ context.Context, keys []store.StopSaleKey, _ time.Duration) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.retried += len(keys)
	s.drop(keys)
	return nil
}

func (s *pagingStore) StopSalesPostpone(_ context.Context, keys []store.StopSaleKey, _ time.Duration) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.postponed += len(keys)
	s.drop(keys)
	return nil
}

func (s *pagingStore) OpenIncident(context.Context, store.Incident) error { return nil }
func (s *pagingStore) ResolveIncidents(context.Context, string, int64, string, int) error {
	return nil
}

// window returns 365 consecutive nights for each room of a hotel, sorted as
// DueStopSales sorts them.
func window(hotel int64, settings string, rooms int, closed bool) []store.StopSaleRow {
	start := time.Date(2026, 12, 17, 0, 0, 0, 0, time.UTC)
	var out []store.StopSaleRow
	for r := 0; r < rooms; r++ {
		for i := 0; i < 365; i++ {
			out = append(out, ssr(hotel, settings, fmt.Sprint(100000+r), start.AddDate(0, 0, i).Format("2006-01-02"), closed, 0))
		}
	}
	sort.SliceStable(out, func(i, j int) bool {
		if out[i].HotelID != out[j].HotelID {
			return out[i].HotelID < out[j].HotelID
		}
		if out[i].RoomCode != out[j].RoomCode {
			return out[i].RoomCode < out[j].RoomCode
		}
		return out[i].Night < out[j].Night
	})
	return out
}

// spec 10: one RunOnce writes a hotel's whole relay-off window (12 rooms x
// 365 nights) in a few calls with one range per room and call.
func TestRunOnceWritesWholeWindowInFewCalls(t *testing.T) {
	st := &pagingStore{due: window(1, settings2261, 12, true)}
	up := &fakeUpdater{}
	runPaging(t, st, up)
	if len(st.due) != 0 || st.applied != 12*365 {
		t.Fatalf("after one RunOnce: %d rows still due, %d applied; want 0, %d", len(st.due), st.applied, 12*365)
	}
	// 4380 rows; with batches of 2000 that is three calls.
	if len(up.reqs) > 3 {
		t.Errorf("%d Juniper calls for one hotel's window; want at most 3", len(up.reqs))
	}
	nights := 0
	for _, r := range up.reqs {
		if !r.Close || r.HotelCode != 2261 {
			t.Errorf("unexpected request %+v", r)
		}
		for _, it := range r.Items {
			if len(it.Ranges) != 1 {
				t.Errorf("room %d: %d ranges in one call; want 1 (consecutive nights)", it.RoomTypeCode, len(it.Ranges))
			}
			for _, rg := range it.Ranges {
				a, _ := time.Parse("2006-01-02", rg[0])
				b, _ := time.Parse("2006-01-02", rg[1])
				nights += int(b.Sub(a).Hours()/24) + 1
			}
		}
	}
	if nights != 12*365 {
		t.Errorf("ranges cover %d nights; want %d", nights, 12*365)
	}
}

// A failing Juniper postpones the rows and RunOnce still ends.
func TestRunOnceEndsWhenJuniperFails(t *testing.T) {
	st := &pagingStore{due: append(window(1, settings2261, 8, true), window(2, `{"hotel_id": 3300}`, 8, true)...)}
	up := &fakeUpdater{errs: map[int]error{2261: errors.New("juniper down")}}
	runPaging(t, st, up)
	if len(st.due) != 0 || st.applied != 8*365 || st.retried != 8*365 {
		t.Errorf("due %d applied %d retried %d", len(st.due), st.applied, st.retried)
	}
	if st.fetches > 4 {
		t.Errorf("%d fetches", st.fetches)
	}
}

func runPaging(t *testing.T, st *pagingStore, up *fakeUpdater) {
	t.Helper()
	if err := stopsale.New(st, up, discard()).RunOnce(context.Background()); err != nil {
		t.Fatalf("RunOnce: %v", err)
	}
}

// Refused rows (invalid settings) are postponed, not retried, and RunOnce
// still ends.
func TestRunOnceEndsWhenSettingsAreRefused(t *testing.T) {
	st := &pagingStore{due: append(window(1, `{}`, 8, true), window(2, `{"hotel_id": 3300}`, 8, true)...)}
	up := &fakeUpdater{}
	runPaging(t, st, up)
	if len(st.due) != 0 || st.applied != 8*365 || st.postponed != 8*365 || st.retried != 0 {
		t.Errorf("due %d applied %d postponed %d retried %d", len(st.due), st.applied, st.postponed, st.retried)
	}
	for _, r := range up.reqs {
		if r.HotelCode != 3300 {
			t.Errorf("request for the refused hotel: %+v", r.HotelCode)
		}
	}
}
