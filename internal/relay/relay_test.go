package relay_test

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"reflect"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/arabiabeds/channel-manager/internal/reader"
	"github.com/arabiabeds/channel-manager/internal/relay"
	"github.com/arabiabeds/channel-manager/internal/store"
)

// ---- fakes ----

type call struct {
	Method      string
	Code        string
	Seq         int
	Applied     []byte
	Status      string
	DesiredAt   time.Time
	Reason      string
	Delay       time.Duration
	SourceRef   string
	SourceState []byte
	HotelID     int64
	Limit       int
	Kind        string
	Priority    string
	RoomRef     string
	Nights      []string
}

type fakeStore struct {
	mu    sync.Mutex
	jobs  []store.RelayJob
	calls []call
	fail  map[string]error // method -> error
}

func (s *fakeStore) rec(c call) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.calls = append(s.calls, c)
	return s.fail[c.Method]
}

func (s *fakeStore) DueRelayJobs(_ context.Context, limit int) ([]store.RelayJob, error) {
	if err := s.rec(call{Method: "DueRelayJobs", Limit: limit}); err != nil {
		return nil, err
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	return append([]store.RelayJob(nil), s.jobs...), nil
}

func (s *fakeStore) RelayApplied(_ context.Context, code string, seq int, applied []byte, status, ref string, state []byte) error {
	return s.rec(call{Method: "RelayApplied", Code: code, Seq: seq, Applied: applied, Status: status, SourceRef: ref, SourceState: state})
}

func (s *fakeStore) RelayBlocked(_ context.Context, code string, seq int, at time.Time, reason, ref string, state []byte) error {
	return s.rec(call{Method: "RelayBlocked", Code: code, Seq: seq, DesiredAt: at, Reason: reason, SourceRef: ref, SourceState: state})
}

func (s *fakeStore) RelayRetry(_ context.Context, code string, seq int, delay time.Duration, ref string, state []byte) error {
	return s.rec(call{Method: "RelayRetry", Code: code, Seq: seq, Delay: delay, SourceRef: ref, SourceState: state})
}

func (s *fakeStore) DisableHotel(_ context.Context, id int64) error {
	return s.rec(call{Method: "DisableHotel", HotelID: id})
}

func (s *fakeStore) OpenIncident(_ context.Context, in store.Incident) error {
	return s.rec(call{Method: "OpenIncident", Kind: in.Kind, Priority: in.Priority, HotelID: in.HotelID, Code: in.BookingCode, Seq: in.Seq, Reason: in.Detail})
}

func (s *fakeStore) ResolveIncidents(_ context.Context, kind string, hotelID int64, code string, seq int) error {
	return s.rec(call{Method: "ResolveIncidents", Kind: kind, HotelID: hotelID, Code: code, Seq: seq})
}

func (s *fakeStore) CloseNights(_ context.Context, hotelID int64, roomRef string, nights []string, reason string) error {
	return s.rec(call{Method: "CloseNights", HotelID: hotelID, RoomRef: roomRef, Nights: append([]string(nil), nights...), Reason: reason})
}

func (s *fakeStore) callsOf(method string) []call {
	s.mu.Lock()
	defer s.mu.Unlock()
	var out []call
	for _, c := range s.calls {
		if c.Method == method {
			out = append(out, c)
		}
	}
	return out
}

func (s *fakeStore) forKey(method, code string, seq int) []call {
	var out []call
	for _, c := range s.callsOf(method) {
		if c.Code == code && c.Seq == seq {
			out = append(out, c)
		}
	}
	return out
}

// fakeOpener opens "sealed:<plain>" for the expected aad of the hotel.
type fakeOpener struct {
	mu    sync.Mutex
	calls []struct{ sealed, aad []byte }
	err   error
}

func (o *fakeOpener) Open(sealed, aad []byte) ([]byte, error) {
	o.mu.Lock()
	o.calls = append(o.calls, struct{ sealed, aad []byte }{sealed, aad})
	o.mu.Unlock()
	if o.err != nil {
		return nil, o.err
	}
	p, ok := bytes.CutPrefix(sealed, []byte("sealed:"))
	if !ok {
		return nil, errors.New("not sealed")
	}
	return append([]byte(nil), p...), nil
}

type fakeSource struct {
	mu      sync.Mutex
	jobs    []relay.Job
	results map[string]relay.Result // by voucher
}

func (f *fakeSource) Sync(_ context.Context, j relay.Job) relay.Result {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.jobs = append(f.jobs, j)
	if r, ok := f.results[j.Voucher]; ok {
		return r
	}
	return relay.Result{Outcome: relay.Applied, SourceRef: j.SourceRef, SourceState: j.SourceState}
}

func (f *fakeSource) vouchers() []string {
	f.mu.Lock()
	defer f.mu.Unlock()
	var out []string
	for _, j := range f.jobs {
		out = append(out, j.Voucher)
	}
	return out
}

// syncBuffer is a goroutine-safe log sink.
type syncBuffer struct {
	mu sync.Mutex
	b  bytes.Buffer
}

func (s *syncBuffer) Write(p []byte) (int, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.b.Write(p)
}

func (s *syncBuffer) String() string {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.b.String()
}

func newLogger() (*slog.Logger, *syncBuffer) {
	buf := &syncBuffer{}
	return slog.New(slog.NewJSONHandler(buf, &slog.HandlerOptions{Level: slog.LevelDebug})), buf
}

// records parses the JSON log lines.
func records(t *testing.T, buf *syncBuffer) []map[string]any {
	t.Helper()
	var out []map[string]any
	for _, line := range strings.Split(strings.TrimSpace(buf.String()), "\n") {
		if line == "" {
			continue
		}
		var m map[string]any
		if err := json.Unmarshal([]byte(line), &m); err != nil {
			t.Fatalf("log line not JSON: %s", line)
		}
		out = append(out, m)
	}
	return out
}

// findKey looks for key at any depth (attributes may sit in groups).
func findKey(m map[string]any, key string) (any, bool) {
	for k, v := range m {
		if k == key {
			return v, true
		}
		if sub, ok := v.(map[string]any); ok {
			if x, ok := findKey(sub, key); ok {
				return x, true
			}
		}
	}
	return nil, false
}

// ---- fixtures ----

const credsPlain = `{"username":"ota_integration","password":"Zq9-very-secret-pw"}`

func age(n int) *int { return &n }

func desired() reader.Desired {
	return reader.Desired{
		RoomCode: "DBL", BoardCode: "BB", ContractID: "C1",
		CheckIn: "2027-03-01", CheckOut: "2027-03-04",
		Guests: []reader.Guest{
			{First: "Marwan", Last: "Qaddour", Type: "adult"},
			{First: "Tala", Last: "Qaddour", Type: "child", Age: age(7)},
		},
		Holder:  reader.Holder{First: "Marwan", Last: "Qaddour", Email: "marwan@example.invalid", Phone: "+100000", Country: "SA"},
		NetCost: "850.00", CostCurrency: "SAR", LineRooms: 1,
	}
}

func mustJSON(t *testing.T, v any) []byte {
	t.Helper()
	b, err := json.Marshal(v)
	if err != nil {
		t.Fatal(err)
	}
	return b
}

var baseAt = time.Date(2026, 12, 1, 10, 0, 0, 0, time.UTC)

func job(t *testing.T, code string, seq int, hotel int64) store.RelayJob {
	t.Helper()
	return store.RelayJob{
		BookingCode: code, Seq: seq, HotelID: hotel,
		Source: "kwentra", SourceHotelRef: "1478",
		SourceSettings: []byte(`{"channel_id":7,"country":"SA"}`),
		CredentialsEnc: []byte("sealed:" + credsPlain),
		Desired:        mustJSON(t, desired()),
		DesiredStatus:  "active",
		DesiredAt:      baseAt.Add(time.Duration(seq) * time.Minute),
		SourceRoomRef:  "3", SourceRateRef: "5",
	}
}

type harness struct {
	st  *fakeStore
	src *fakeSource
	box *fakeOpener
	log *syncBuffer
	r   *relay.Relay
}

func newHarness(jobs ...store.RelayJob) *harness {
	h := &harness{
		st:  &fakeStore{jobs: jobs, fail: map[string]error{}},
		src: &fakeSource{results: map[string]relay.Result{}},
		box: &fakeOpener{},
	}
	var lg *slog.Logger
	lg, h.log = newLogger()
	h.r = relay.New(h.st, h.box, map[string]relay.Source{"kwentra": h.src}, lg)
	return h
}

func (h *harness) run(t *testing.T) {
	t.Helper()
	if err := h.r.RunOnce(context.Background()); err != nil {
		t.Fatalf("RunOnce: %v", err)
	}
}

// ---- tests ----

func TestRunOnceAsksOnceWithLimit50AndKeepsOrder(t *testing.T) {
	h := newHarness(job(t, "BKC", 1, 1), job(t, "BKA", 2, 1), job(t, "BKB", 1, 2))
	h.run(t)
	due := h.st.callsOf("DueRelayJobs")
	if len(due) != 1 || due[0].Limit != 50 {
		t.Errorf("DueRelayJobs calls = %+v; want one with limit 50", due)
	}
	if got, want := h.src.vouchers(), []string{"BKC-1", "BKA-2", "BKB-1"}; !reflect.DeepEqual(got, want) {
		t.Errorf("source got %v; want %v", got, want)
	}
}

func TestJobGivenToSource(t *testing.T) {
	j := job(t, "BK100", 3, 42)
	applied := desired()
	applied.CheckOut = "2027-03-03"
	j.Applied = mustJSON(t, applied)
	j.AppliedStatus = "active"
	j.SourceRef = "15646"
	j.SourceState = []byte(`{"profile_id":8812}`)
	j.SourceSettings = []byte(`{"channel_id":7,"country":"SA","manual_rate":false}`)

	bare := job(t, "BK101", 1, 42)
	h := newHarness(j, bare)
	h.run(t)

	if len(h.src.jobs) != 2 {
		t.Fatalf("source got %d jobs; want 2", len(h.src.jobs))
	}
	g := h.src.jobs[0]
	if g.Voucher != "BK100-3" || g.BookingCode != "BK100" || g.HotelID != 42 || g.SourceHotelRef != "1478" {
		t.Errorf("ids: voucher=%q code=%q hotel=%d ref=%q", g.Voucher, g.BookingCode, g.HotelID, g.SourceHotelRef)
	}
	if !bytes.Equal(g.Settings, j.SourceSettings) {
		t.Errorf("Settings = %s; want %s", g.Settings, j.SourceSettings)
	}
	if string(g.Credentials) != credsPlain {
		t.Errorf("Credentials = %q; want the opened bytes", g.Credentials)
	}
	found := false
	for _, c := range h.box.calls {
		if bytes.Equal(c.sealed, j.CredentialsEnc) && bytes.Equal(c.aad, store.CredentialsAAD(42)) {
			found = true
		}
	}
	if !found {
		t.Errorf("Open never called with (CredentialsEnc, CredentialsAAD(42))")
	}
	if !reflect.DeepEqual(g.Desired, desired()) {
		t.Errorf("Desired = %+v", g.Desired)
	}
	if g.Applied == nil || !reflect.DeepEqual(*g.Applied, applied) {
		t.Errorf("Applied = %+v; want %+v", g.Applied, applied)
	}
	if g.DesiredStatus != "active" || g.AppliedStatus != "active" {
		t.Errorf("statuses = %q/%q", g.DesiredStatus, g.AppliedStatus)
	}
	if g.SourceRef != "15646" || string(g.SourceState) != `{"profile_id":8812}` {
		t.Errorf("SourceRef/State = %q/%s", g.SourceRef, g.SourceState)
	}
	if g.RoomRef != "3" || g.RateRef != "5" {
		t.Errorf("RoomRef/RateRef = %q/%q", g.RoomRef, g.RateRef)
	}
	if b := h.src.jobs[1]; b.Applied != nil || b.AppliedStatus != "" || b.SourceRef != "" || b.SourceState != nil {
		t.Errorf("job without applied: Applied=%v AppliedStatus=%q SourceRef=%q SourceState=%s",
			b.Applied, b.AppliedStatus, b.SourceRef, b.SourceState)
	}
}

func TestOutcomeApplied(t *testing.T) {
	j := job(t, "BK1", 1, 1)
	// Desired bytes in an unusual layout: they must be passed through verbatim.
	j.Desired = []byte(" {\"room_code\": \"DBL\",  \"board_code\": \"BB\", \"check_in\": \"2027-03-01\", \"check_out\": \"2027-03-04\"} ")
	j.DesiredStatus = "cancelled"
	h := newHarness(j)
	h.src.results["BK1-1"] = relay.Result{Outcome: relay.Applied, SourceRef: "777", SourceState: []byte(`{"profile_id":5}`)}
	h.run(t)

	got := h.st.forKey("RelayApplied", "BK1", 1)
	if len(got) != 1 {
		t.Fatalf("RelayApplied calls = %+v; want 1", got)
	}
	c := got[0]
	if !bytes.Equal(c.Applied, j.Desired) {
		t.Errorf("applied = %q; want the job's Desired bytes %q", c.Applied, j.Desired)
	}
	if c.Status != "cancelled" || c.SourceRef != "777" || string(c.SourceState) != `{"profile_id":5}` {
		t.Errorf("status/ref/state = %q/%q/%s", c.Status, c.SourceRef, c.SourceState)
	}
	if n := len(h.st.callsOf("RelayBlocked")) + len(h.st.callsOf("RelayRetry")); n != 0 {
		t.Errorf("%d other outcome calls", n)
	}
}

func TestOutcomeBlocked(t *testing.T) {
	j := job(t, "BK1", 2, 1)
	h := newHarness(j)
	h.src.results["BK1-2"] = relay.Result{Outcome: relay.Blocked, Reason: "kwentra overbooking", SourceRef: "9", SourceState: []byte(`{"a":1}`)}
	h.run(t)
	got := h.st.forKey("RelayBlocked", "BK1", 2)
	if len(got) != 1 {
		t.Fatalf("RelayBlocked calls = %+v; want 1", got)
	}
	c := got[0]
	if !c.DesiredAt.Equal(j.DesiredAt) || c.Reason != "kwentra overbooking" || c.SourceRef != "9" || string(c.SourceState) != `{"a":1}` {
		t.Errorf("RelayBlocked = %+v", c)
	}
}

func TestOutcomeRetryBackoff(t *testing.T) {
	want := map[int]time.Duration{0: 30 * time.Second, 1: 60 * time.Second, 3: 4 * time.Minute, 20: time.Hour}
	var jobs []store.RelayJob
	seq := 0
	for attempts := range want {
		seq++
		j := job(t, fmt.Sprintf("A%d", attempts), seq, 1)
		j.Attempts = attempts
		jobs = append(jobs, j)
	}
	h := newHarness(jobs...)
	for _, j := range jobs {
		h.src.results[fmt.Sprintf("%s-%d", j.BookingCode, j.Seq)] = relay.Result{Outcome: relay.Retry, SourceRef: "r-" + j.BookingCode, SourceState: []byte(`{"s":1}`)}
	}
	h.run(t)
	for _, j := range jobs {
		got := h.st.forKey("RelayRetry", j.BookingCode, j.Seq)
		if len(got) != 1 {
			t.Errorf("attempts %d: RelayRetry calls = %+v", j.Attempts, got)
			continue
		}
		if got[0].Delay != want[j.Attempts] {
			t.Errorf("attempts %d: delay = %v; want %v", j.Attempts, got[0].Delay, want[j.Attempts])
		}
		if got[0].SourceRef != "r-"+j.BookingCode || string(got[0].SourceState) != `{"s":1}` {
			t.Errorf("attempts %d: ref/state = %q/%s", j.Attempts, got[0].SourceRef, got[0].SourceState)
		}
	}
}

func TestOutcomeHotelFault(t *testing.T) {
	a := job(t, "H1A", 1, 11)
	b := job(t, "H1B", 1, 11)
	c := job(t, "H2C", 1, 22)
	h := newHarness(a, b, c)
	h.src.results["H1A-1"] = relay.Result{Outcome: relay.HotelFault, Reason: "kwentra auth"}
	h.run(t)

	if d := h.st.callsOf("DisableHotel"); len(d) != 1 || d[0].HotelID != 11 {
		t.Errorf("DisableHotel calls = %+v; want one for 11", d)
	}
	if r := h.st.forKey("RelayRetry", "H1A", 1); len(r) != 1 {
		t.Errorf("RelayRetry for faulting job = %+v; want 1", r)
	}
	if got, want := h.src.vouchers(), []string{"H1A-1", "H2C-1"}; !reflect.DeepEqual(got, want) {
		t.Errorf("source got %v; want %v", got, want)
	}
	if !errorLogWithHotel(t, h.log, 11) {
		t.Errorf("no Error-level log with hotel_id 11; log:\n%s", h.log.String())
	}
}

func errorLogWithHotel(t *testing.T, buf *syncBuffer, id int64) bool {
	t.Helper()
	for _, r := range records(t, buf) {
		if r["level"] != "ERROR" {
			continue
		}
		if v, ok := findKey(r, "hotel_id"); ok && fmt.Sprint(v) == fmt.Sprint(id) {
			return true
		}
	}
	return false
}

func TestNoAdapter(t *testing.T) {
	j := job(t, "BK1", 1, 1)
	j.Source = "othersource"
	h := newHarness(j)
	h.run(t)
	got := h.st.forKey("RelayBlocked", "BK1", 1)
	if len(got) != 1 || !strings.Contains(got[0].Reason, "no adapter for source") {
		t.Errorf("RelayBlocked = %+v; want reason containing 'no adapter for source'", got)
	}
	if len(h.src.jobs) != 0 {
		t.Error("source called")
	}
}

func TestUnmappedRoomAndBoard(t *testing.T) {
	room := job(t, "BKR", 1, 1)
	room.SourceRoomRef = ""
	board := job(t, "BKB", 1, 1)
	board.SourceRateRef = ""
	cxl := job(t, "BKC", 1, 1)
	cxl.DesiredStatus = "cancelled"
	cxl.SourceRoomRef, cxl.SourceRateRef = "", ""
	h := newHarness(room, board, cxl)
	h.run(t)

	if got := h.st.forKey("RelayBlocked", "BKR", 1); len(got) != 1 || !strings.Contains(got[0].Reason, "room DBL is not mapped") {
		t.Errorf("unmapped room: RelayBlocked = %+v", got)
	} else if !got[0].DesiredAt.Equal(room.DesiredAt) {
		t.Errorf("unmapped room: desiredAt = %v; want %v", got[0].DesiredAt, room.DesiredAt)
	}
	if got := h.st.forKey("RelayBlocked", "BKB", 1); len(got) != 1 || !strings.Contains(got[0].Reason, "board BB is not mapped") {
		t.Errorf("unmapped board: RelayBlocked = %+v", got)
	}
	if got, want := h.src.vouchers(), []string{"BKC-1"}; !reflect.DeepEqual(got, want) {
		t.Errorf("source got %v; want %v", got, want)
	}
}

func TestUnreadableDesired(t *testing.T) {
	j := job(t, "BK1", 1, 1)
	j.Desired = []byte(`{"room_code": "DBL", oops`)
	h := newHarness(j)
	h.run(t)
	if got := h.st.forKey("RelayBlocked", "BK1", 1); len(got) != 1 || !strings.Contains(got[0].Reason, "stored desired state is unreadable") {
		t.Errorf("RelayBlocked = %+v", got)
	}
	if len(h.src.jobs) != 0 {
		t.Error("source called")
	}
}

func TestCredentialsCannotBeOpened(t *testing.T) {
	t.Run("open error", func(t *testing.T) {
		h := newHarness(job(t, "BK1", 1, 5))
		h.box.err = errors.New("secrets: decrypt failed")
		h.run(t)
		assertHotelFault(t, h, 5, "BK1")
	})
	t.Run("nil credentials", func(t *testing.T) {
		j := job(t, "BK1", 1, 5)
		j.CredentialsEnc = nil
		h := newHarness(j)
		h.run(t)
		assertHotelFault(t, h, 5, "BK1")
	})
}

func assertHotelFault(t *testing.T, h *harness, hotel int64, code string) {
	t.Helper()
	if d := h.st.callsOf("DisableHotel"); len(d) != 1 || d[0].HotelID != hotel {
		t.Errorf("DisableHotel calls = %+v; want one for %d", d, hotel)
	}
	if r := h.st.forKey("RelayRetry", code, 1); len(r) != 1 {
		t.Errorf("RelayRetry = %+v; want 1 (HotelFault)", r)
	}
	if len(h.src.jobs) != 0 {
		t.Error("source called")
	}
}

func TestStoreErrorsAbortRunOnce(t *testing.T) {
	boom := errors.New("db down")
	cases := []struct {
		method  string
		outcome relay.Outcome
	}{
		{"DueRelayJobs", relay.Applied},
		{"RelayApplied", relay.Applied},
		{"RelayBlocked", relay.Blocked},
		{"RelayRetry", relay.Retry},
		{"DisableHotel", relay.HotelFault},
	}
	for _, tc := range cases {
		t.Run(tc.method, func(t *testing.T) {
			h := newHarness(job(t, "BK1", 1, 1))
			h.src.results["BK1-1"] = relay.Result{Outcome: tc.outcome, Reason: "x"}
			h.st.fail[tc.method] = boom
			if err := h.r.RunOnce(context.Background()); err == nil {
				t.Errorf("RunOnce returned nil with %s failing", tc.method)
			}
		})
	}
}

func TestRunStopsOnCancel(t *testing.T) {
	h := newHarness(job(t, "BK1", 1, 1))
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan struct{})
	go func() { h.r.Run(ctx); close(done) }()
	time.Sleep(200 * time.Millisecond)
	cancel()
	select {
	case <-done:
	case <-time.After(2 * time.Second):
		t.Fatal("Run did not return within 2s of cancellation")
	}
}

func TestLogsCarryNoSecrets(t *testing.T) {
	d := desired()
	desiredJSON := mustJSON(t, d)
	mk := func(code string) store.RelayJob {
		j := job(t, code, 1, 1)
		j.Desired = desiredJSON
		return j
	}
	unmapped := mk("BKU")
	unmapped.SourceRoomRef = ""
	noAdapter := mk("BKN")
	noAdapter.Source = "nosuch"
	badJSON := mk("BKJ")
	badJSON.Desired = []byte(`{"holder":{"first":"Marwan","last":"Qaddour"}, broken`)
	other := mk("BKF")
	other.HotelID = 2
	jobs := []store.RelayJob{mk("BKA"), mk("BKB"), mk("BKR"), unmapped, noAdapter, badJSON, other}
	h := newHarness(jobs...)
	h.src.results["BKB-1"] = relay.Result{Outcome: relay.Blocked, Reason: "kwentra overbooking"}
	h.src.results["BKR-1"] = relay.Result{Outcome: relay.Retry}
	h.src.results["BKF-1"] = relay.Result{Outcome: relay.HotelFault, Reason: "kwentra auth"}
	h.run(t)

	// Opening fails too.
	h2 := newHarness(mk("BKO"))
	h2.box.err = errors.New("secrets: decrypt failed")
	h2.run(t)

	logs := h.log.String() + h2.log.String()
	if logs == "" {
		t.Log("no log output at all")
	}
	for _, bad := range []string{"Zq9-very-secret-pw", credsPlain, "Marwan", "Qaddour", "Tala", string(desiredJSON), "marwan@example.invalid"} {
		if strings.Contains(logs, bad) {
			t.Errorf("log contains %q:\n%s", bad, logs)
		}
	}
}
