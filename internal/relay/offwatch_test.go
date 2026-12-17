package relay_test

import (
	"context"
	"errors"
	"reflect"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/arabiabeds/channel-manager/internal/relay"
	"github.com/arabiabeds/channel-manager/internal/store"
)

// The real store must satisfy the watch's interface.
var _ relay.OffStore = (*store.Store)(nil)

type offStore struct {
	mu       sync.Mutex
	calls    []string
	reopened []int64
	fail     map[string]error
}

func (s *offStore) rec(name string) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.calls = append(s.calls, name)
	return s.fail[name]
}

func (s *offStore) got() []string {
	s.mu.Lock()
	defer s.mu.Unlock()
	return append([]string(nil), s.calls...)
}

func (s *offStore) ReopenRelayOffSale(context.Context) ([]int64, error) {
	return s.reopened, s.rec("Reopen")
}
func (s *offStore) RelayOffIncidents(context.Context) error  { return s.rec("Incidents") }
func (s *offStore) ExtendRelayOffSale(context.Context) error { return s.rec("Extend") }

func TestOffWatchRunOnceOrderAndHourlyExtension(t *testing.T) {
	st := &offStore{reopened: []int64{4, 9}}
	lg, buf := newLogger()
	w := relay.NewOffWatch(st, lg)
	ctx := context.Background()
	for i := 0; i < 3; i++ {
		if err := w.RunOnce(ctx); err != nil {
			t.Fatal(err)
		}
	}
	want := []string{"Reopen", "Incidents", "Extend", "Reopen", "Incidents", "Reopen", "Incidents"}
	if got := st.got(); !reflect.DeepEqual(got, want) {
		t.Errorf("calls = %v; want %v (extension once, on the first pass)", got, want)
	}
	n := 0
	for _, r := range records(t, buf) {
		if r["hotel_id"] != nil && strings.Contains(r["msg"].(string), "reopened") {
			n++
		}
	}
	if n != 6 {
		t.Errorf("%d reopen log lines; want 6 (2 hotels x 3 passes)", n)
	}
}

func TestOffWatchErrors(t *testing.T) {
	boom := errors.New("db down")
	cases := []struct {
		fail string
		want []string
	}{
		{"Reopen", []string{"Reopen"}},
		{"Incidents", []string{"Reopen", "Incidents"}},
		{"Extend", []string{"Reopen", "Incidents", "Extend"}},
	}
	for _, tc := range cases {
		t.Run(tc.fail, func(t *testing.T) {
			st := &offStore{fail: map[string]error{tc.fail: boom}}
			lg, _ := newLogger()
			w := relay.NewOffWatch(st, lg)
			if err := w.RunOnce(context.Background()); !errors.Is(err, boom) {
				t.Fatalf("RunOnce = %v; want %v", err, boom)
			}
			if got := st.got(); !reflect.DeepEqual(got, tc.want) {
				t.Errorf("calls = %v; want %v", got, tc.want)
			}
		})
	}
	// A failed extension is tried again on the next pass.
	st := &offStore{fail: map[string]error{"Extend": boom}}
	lg, _ := newLogger()
	w := relay.NewOffWatch(st, lg)
	_ = w.RunOnce(context.Background())
	st.mu.Lock()
	st.fail = nil
	st.mu.Unlock()
	if err := w.RunOnce(context.Background()); err != nil {
		t.Fatal(err)
	}
	if got := st.got(); len(got) != 6 || got[5] != "Extend" {
		t.Errorf("calls = %v; want the extension retried", got)
	}
}

func TestOffWatchRunStopsOnCancel(t *testing.T) {
	st := &offStore{}
	lg, _ := newLogger()
	w := relay.NewOffWatch(st, lg)
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan struct{})
	go func() { w.Run(ctx); close(done) }()
	time.Sleep(100 * time.Millisecond)
	cancel()
	select {
	case <-done:
	case <-time.After(2 * time.Second):
		t.Fatal("Run did not return within 2s of cancellation")
	}
	if got := st.got(); len(got) < 2 || got[0] != "Reopen" {
		t.Errorf("calls = %v; want a pass at start", got)
	}
}
