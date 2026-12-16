package relay_test

import (
	"reflect"
	"strings"
	"testing"

	"github.com/arabiabeds/channel-manager/internal/relay"
)

// indexOf returns the position in the call log of the first call matching
// method/code/seq, or -1.
func (s *fakeStore) indexOf(method, code string, seq int) int {
	s.mu.Lock()
	defer s.mu.Unlock()
	for i, c := range s.calls {
		if c.Method == method && c.Code == code && c.Seq == seq {
			return i
		}
	}
	return -1
}

func (s *fakeStore) incidentsOf(kind string) []call {
	var out []call
	for _, c := range s.callsOf("OpenIncident") {
		if c.Kind == kind {
			out = append(out, c)
		}
	}
	return out
}

func TestBlockedOpensIncident(t *testing.T) {
	act := job(t, "BKA", 1, 7)
	cxl := job(t, "BKC", 2, 8)
	cxl.DesiredStatus = "cancelled"
	h := newHarness(act, cxl)
	h.src.results["BKA-1"] = relay.Result{Outcome: relay.Blocked, Reason: "kwentra overbooking"}
	h.src.results["BKC-2"] = relay.Result{Outcome: relay.Blocked, Reason: "kwentra state not allowed"}
	h.run(t)

	cases := []struct {
		code     string
		seq      int
		hotel    int64
		priority string
		reason   string
	}{
		{"BKA", 1, 7, "high", "kwentra overbooking"},
		{"BKC", 2, 8, "normal", "kwentra state not allowed"},
	}
	for _, tc := range cases {
		got := h.st.forKey("OpenIncident", tc.code, tc.seq)
		if len(got) != 1 {
			t.Errorf("%s-%d: OpenIncident calls = %+v; want 1", tc.code, tc.seq, got)
			continue
		}
		c := got[0]
		if c.Kind != "relay_blocked" || c.Priority != tc.priority || c.HotelID != tc.hotel || c.Reason != tc.reason {
			t.Errorf("%s-%d: OpenIncident = kind %q priority %q hotel %d detail %q; want relay_blocked/%s/%d/%q",
				tc.code, tc.seq, c.Kind, c.Priority, c.HotelID, c.Reason, tc.priority, tc.hotel, tc.reason)
		}
		b, i := h.st.indexOf("RelayBlocked", tc.code, tc.seq), h.st.indexOf("OpenIncident", tc.code, tc.seq)
		if b < 0 || i < b {
			t.Errorf("%s-%d: OpenIncident (at %d) not after RelayBlocked (at %d)", tc.code, tc.seq, i, b)
		}
	}
}

func TestRelayOwnBlocksOpenIncident(t *testing.T) {
	noAdapter := job(t, "BKN", 1, 3)
	noAdapter.Source = "othersource"
	room := job(t, "BKR", 1, 3)
	room.SourceRoomRef = ""
	board := job(t, "BKB", 1, 3)
	board.SourceRateRef = ""
	bad := job(t, "BKJ", 1, 3)
	bad.Desired = []byte(`{"room_code": "DBL", oops`)
	badCxl := job(t, "BKK", 1, 3)
	badCxl.Desired = []byte(`{"room_code": "DBL", oops`)
	badCxl.DesiredStatus = "cancelled"
	h := newHarness(noAdapter, room, board, bad, badCxl)
	h.run(t)

	for _, tc := range []struct {
		code, priority string
	}{{"BKN", "high"}, {"BKR", "high"}, {"BKB", "high"}, {"BKJ", "high"}, {"BKK", "normal"}} {
		blocked := h.st.forKey("RelayBlocked", tc.code, 1)
		if len(blocked) != 1 {
			t.Errorf("%s: RelayBlocked = %+v; want 1", tc.code, blocked)
			continue
		}
		got := h.st.forKey("OpenIncident", tc.code, 1)
		if len(got) != 1 {
			t.Errorf("%s: OpenIncident calls = %+v; want 1", tc.code, got)
			continue
		}
		c := got[0]
		if c.Kind != "relay_blocked" || c.Priority != tc.priority || c.HotelID != 3 || c.Reason != blocked[0].Reason {
			t.Errorf("%s: OpenIncident = %+v; want relay_blocked/%s/hotel 3/detail %q", tc.code, c, tc.priority, blocked[0].Reason)
		}
		if b, i := h.st.indexOf("RelayBlocked", tc.code, 1), h.st.indexOf("OpenIncident", tc.code, 1); i < b {
			t.Errorf("%s: OpenIncident before RelayBlocked", tc.code)
		}
	}
}

func TestBlockedCloseNights(t *testing.T) {
	full := job(t, "BKF", 4, 9)
	full.SourceRoomRef = "33"
	none := job(t, "BKE", 1, 9)
	h := newHarness(full, none)
	h.src.results["BKF-4"] = relay.Result{Outcome: relay.Blocked, Reason: "kwentra overbooking", CloseNights: []string{"2027-03-01", "2027-03-02"}}
	h.src.results["BKE-1"] = relay.Result{Outcome: relay.Blocked, Reason: "kwentra past date"}
	h.run(t)

	got := h.st.callsOf("CloseNights")
	if len(got) != 1 {
		t.Fatalf("CloseNights calls = %+v; want exactly 1 (for BKF-4)", got)
	}
	c := got[0]
	if c.HotelID != 9 || c.RoomRef != "33" || !reflect.DeepEqual(c.Nights, []string{"2027-03-01", "2027-03-02"}) {
		t.Errorf("CloseNights(%d, %q, %v); want (9, \"33\", [2027-03-01 2027-03-02])", c.HotelID, c.RoomRef, c.Nights)
	}
	if !strings.Contains(c.Reason, "BKF-4") {
		t.Errorf("CloseNights reason = %q; want it to contain BKF-4", c.Reason)
	}
}

func TestAppliedResolvesIncident(t *testing.T) {
	j := job(t, "BKA", 3, 12)
	h := newHarness(j)
	h.run(t)
	got := h.st.callsOf("ResolveIncidents")
	if len(got) != 1 {
		t.Fatalf("ResolveIncidents calls = %+v; want 1", got)
	}
	c := got[0]
	if c.Kind != "relay_blocked" || c.HotelID != 12 || c.Code != "BKA" || c.Seq != 3 {
		t.Errorf("ResolveIncidents(%q, %d, %q, %d); want (relay_blocked, 12, BKA, 3)", c.Kind, c.HotelID, c.Code, c.Seq)
	}
	if a, r := h.st.indexOf("RelayApplied", "BKA", 3), h.st.indexOf("ResolveIncidents", "BKA", 3); a < 0 || r < a {
		t.Errorf("ResolveIncidents (at %d) not after RelayApplied (at %d)", r, a)
	}
}

func TestHotelFaultOpensIncident(t *testing.T) {
	h := newHarness(job(t, "BKH", 1, 21))
	h.src.results["BKH-1"] = relay.Result{Outcome: relay.HotelFault, Reason: "kwentra auth"}
	h.run(t)
	got := h.st.incidentsOf("hotel_disabled")
	if len(got) != 1 {
		t.Fatalf("hotel_disabled incidents = %+v; want 1 (all OpenIncident: %+v)", got, h.st.callsOf("OpenIncident"))
	}
	c := got[0]
	if c.Priority != "high" || c.HotelID != 21 || c.Reason != "kwentra auth" {
		t.Errorf("OpenIncident = %+v; want high/hotel 21/detail 'kwentra auth'", c)
	}
}
