package adapter_test

import (
	"bytes"
	"context"
	"crypto/rand"
	"encoding/base64"
	"encoding/json"
	"fmt"
	"net/http"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/arabiabeds/channel-manager/internal/kwentra"
	"github.com/arabiabeds/channel-manager/internal/kwentra/adapter"
	"github.com/arabiabeds/channel-manager/internal/kwentra/kwentratest"
	"github.com/arabiabeds/channel-manager/internal/reader"
	"github.com/arabiabeds/channel-manager/internal/relay"
	"github.com/arabiabeds/channel-manager/internal/secrets"
	"github.com/arabiabeds/channel-manager/internal/store"
)

// ---- plumbing ----

// memTokens is an in-memory adapter.TokenStore.
type memTokens struct {
	mu sync.Mutex
	m  map[int64][]byte
}

func (m *memTokens) HotelTokens(_ context.Context, id int64) ([]byte, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	return m.m[id], nil
}

func (m *memTokens) ReplaceHotelTokens(_ context.Context, id int64, fn func([]byte) ([]byte, error)) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	v, err := fn(m.m[id])
	if err != nil {
		return err
	}
	m.m[id] = v
	return nil
}

func (m *memTokens) get(id int64) []byte {
	m.mu.Lock()
	defer m.mu.Unlock()
	return m.m[id]
}

func (m *memTokens) set(id int64, v []byte) {
	m.mu.Lock()
	m.m[id] = v
	m.mu.Unlock()
}

// recorder counts the requests the adapter sends (method + path).
type recorder struct {
	mu   sync.Mutex
	reqs []string
	next http.RoundTripper
}

func (r *recorder) RoundTrip(req *http.Request) (*http.Response, error) {
	r.mu.Lock()
	r.reqs = append(r.reqs, req.Method+" "+req.URL.Path)
	r.mu.Unlock()
	return r.next.RoundTrip(req)
}

func (r *recorder) reset() {
	r.mu.Lock()
	r.reqs = nil
	r.mu.Unlock()
}

// writes are the non-token POST/PUT/PATCH/DELETE requests.
func (r *recorder) writes() []string {
	r.mu.Lock()
	defer r.mu.Unlock()
	var out []string
	for _, q := range r.reqs {
		if strings.HasPrefix(q, "GET ") || strings.Contains(q, "/api/token/") {
			continue
		}
		out = append(out, q)
	}
	return out
}

// reservationCalls are requests to reservation endpoints of any method.
func (r *recorder) reservationCalls() []string {
	r.mu.Lock()
	defer r.mu.Unlock()
	var out []string
	for _, q := range r.reqs {
		if strings.Contains(q, "/api/reservation/individualreservation/") {
			out = append(out, q)
		}
	}
	return out
}

func (r *recorder) count(prefix string) int {
	r.mu.Lock()
	defer r.mu.Unlock()
	n := 0
	for _, q := range r.reqs {
		if strings.HasPrefix(q, prefix) {
			n++
		}
	}
	return n
}

type env struct {
	srv    *kwentratest.Server
	tokens *memTokens
	box    *secrets.Box
	rec    *recorder
	a      *adapter.Adapter
}

func newEnv(t *testing.T) *env {
	t.Helper()
	srv := kwentratest.New()
	t.Cleanup(srv.Close)
	key := make([]byte, 32)
	if _, err := rand.Read(key); err != nil {
		t.Fatal(err)
	}
	box, err := secrets.New(base64.StdEncoding.EncodeToString(key))
	if err != nil {
		t.Fatal(err)
	}
	base := srv.Client()
	rec := &recorder{next: base.Transport}
	hc := &http.Client{Transport: rec, Timeout: 10 * time.Second}
	tokens := &memTokens{m: map[int64][]byte{}}
	return &env{srv: srv, tokens: tokens, box: box, rec: rec, a: adapter.New(srv.URL, tokens, box, hc)}
}

func (e *env) sync(t *testing.T, j relay.Job) relay.Result {
	t.Helper()
	ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
	defer cancel()
	return e.a.Sync(ctx, j)
}

const hotelID int64 = 31

func age(n int) *int { return &n }

func baseDesired() reader.Desired {
	return reader.Desired{
		RoomCode: "DBL", BoardCode: "BB", ContractID: "C9",
		CheckIn: "2027-03-01", CheckOut: "2027-03-04",
		Guests: []reader.Guest{
			{First: "Samir", Last: "Haddad", Type: "adult"},
			{First: "Rana", Last: "Haddad", Type: "adult"},
			{First: "Yusuf", Last: "Haddad", Type: "child", Age: age(8)},
			{First: "Nour", Last: "Haddad", Type: "baby", Age: age(1)},
		},
		Holder:  reader.Holder{First: "Karim", Last: "Nasser", Email: "karim@example.invalid", Phone: "+10000000", Country: "ae"},
		NetCost: "850.00", CostCurrency: "SAR", LineRooms: 1,
	}
}

func settingsJSON(extra string) []byte {
	s := fmt.Sprintf(`{"channel_id": %d, "country": "SA"`, kwentratest.ChannelID)
	if extra != "" {
		s += ", " + extra
	}
	return []byte(s + "}")
}

func credsJSON(user, pass string) []byte {
	b, _ := json.Marshal(map[string]string{"username": user, "password": pass})
	return b
}

func newJob(d reader.Desired) relay.Job {
	return relay.Job{
		HotelID:        hotelID,
		SourceHotelRef: strconv.FormatInt(kwentratest.TenantID, 10),
		Settings:       settingsJSON(""),
		Credentials:    credsJSON(kwentratest.Username, kwentratest.Password),
		Voucher:        "BK7001-1",
		BookingCode:    "BK7001",
		Desired:        d,
		DesiredStatus:  "active",
		RoomRef:        "3",
		RateRef:        "5",
	}
}

// next builds the follow-up job after a result (as the relay would store it).
func next(j relay.Job, r relay.Result, applied bool) relay.Job {
	j.SourceRef, j.SourceState = r.SourceRef, r.SourceState
	if applied {
		d := j.Desired
		d.Guests = append([]reader.Guest(nil), d.Guests...)
		j.Applied, j.AppliedStatus = &d, j.DesiredStatus
	}
	// The next job's Desired must not share its slice with Applied.
	j.Desired.Guests = append([]reader.Guest(nil), j.Desired.Guests...)
	return j
}

func request(t *testing.T, r kwentratest.Reservation) map[string]any {
	t.Helper()
	dec := json.NewDecoder(bytes.NewReader(r.Request))
	dec.UseNumber()
	var m map[string]any
	if err := dec.Decode(&m); err != nil {
		t.Fatalf("stored request not JSON: %v", err)
	}
	return m
}

func nights(t *testing.T, req map[string]any) []map[string]any {
	t.Helper()
	raw, _ := req["room_nights"].([]any)
	var out []map[string]any
	for _, x := range raw {
		m, _ := x.(map[string]any)
		out = append(out, m)
	}
	return out
}

func numStr(v any) string { return fmt.Sprint(v) }

func wantOutcome(t *testing.T, r relay.Result, want relay.Outcome) {
	t.Helper()
	if r.Outcome != want {
		t.Fatalf("Outcome = %v (reason %q); want %v", r.Outcome, r.Reason, want)
	}
}

func onlyReservation(t *testing.T, srv *kwentratest.Server) kwentratest.Reservation {
	t.Helper()
	rs := srv.Reservations()
	if len(rs) != 1 {
		t.Fatalf("server has %d reservations; want 1", len(rs))
	}
	return rs[0]
}

// ---- mapping ----

func TestCreateMapsRoom(t *testing.T) {
	e := newEnv(t)
	j := newJob(baseDesired())
	r := e.sync(t, j)
	wantOutcome(t, r, relay.Applied)

	res := onlyReservation(t, e.srv)
	if r.SourceRef != strconv.FormatInt(res.ID, 10) {
		t.Errorf("SourceRef = %q; want %d", r.SourceRef, res.ID)
	}
	if res.VoucherNo != "BK7001-1" || res.Channel != kwentratest.ChannelID {
		t.Errorf("voucher/channel = %q/%d", res.VoucherNo, res.Channel)
	}
	req := request(t, res)
	checks := map[string]string{
		"arrival_date": "2027-03-01", "departure_date": "2027-03-04",
		"check_in_time": "14:00", "check_out_time": "12:00",
		"voucher_no": "BK7001-1", "channel": strconv.FormatInt(kwentratest.ChannelID, 10),
		"remarks": "ArabiaBeds BK7001", "country": "AE",
	}
	for k, want := range checks {
		if got := numStr(req[k]); got != want {
			t.Errorf("%s = %q; want %q", k, got, want)
		}
	}
	ns := nights(t, req)
	if len(ns) != 1 {
		t.Fatalf("room_nights = %v; want one range", req["room_nights"])
	}
	n := ns[0]
	if numStr(n["from_date"]) != "2027-03-01" || numStr(n["to_date"]) != "2027-03-03" {
		t.Errorf("range = %v..%v; want 2027-03-01..2027-03-03", n["from_date"], n["to_date"])
	}
	if numStr(n["room_type"]) != "3" || numStr(n["rate"]) != "5" {
		t.Errorf("room_type/rate = %v/%v; want 3/5", n["room_type"], n["rate"])
	}
	if numStr(n["number_of_adults"]) != "2" {
		t.Errorf("adults = %v; want 2", n["number_of_adults"])
	}
	kids, _ := n["children"].([]any)
	var ages []string
	for _, k := range kids {
		m, _ := k.(map[string]any)
		ages = append(ages, numStr(m["age"]))
	}
	if strings.Join(ages, ",") != "8,1" {
		t.Errorf("children ages = %v; want [8 1]", ages)
	}
	if mr, ok := n["manual_rate"]; ok && mr != false {
		t.Errorf("manual_rate = %v; want none", mr)
	}
	if _, ok := n["rate_amount"]; ok {
		t.Errorf("rate_amount sent without manual rate: %v", n["rate_amount"])
	}

	// Lead profile.
	ps := e.srv.Profiles()
	if len(ps) != 1 {
		t.Fatalf("profiles = %d; want 1", len(ps))
	}
	p := ps[0]
	if p["first_name"] != "Samir" || p["last_name"] != "Haddad" {
		t.Errorf("profile name = %v %v; want Samir Haddad", p["first_name"], p["last_name"])
	}
	for k, v := range p {
		lk := strings.ToLower(k)
		if (strings.Contains(lk, "mail") || strings.Contains(lk, "phone") || strings.Contains(lk, "mobile")) && v != "" && v != nil {
			t.Errorf("profile carries %s = %v; want no email/phone", k, v)
		}
	}
	var st map[string]any
	if err := json.Unmarshal(r.SourceState, &st); err != nil {
		t.Fatalf("SourceState %q: %v", r.SourceState, err)
	}
	if st["lead"] != "Samir Haddad" {
		t.Errorf("SourceState lead = %v; want Samir Haddad", st["lead"])
	}
	if numStr(st["profile_id"]) != numStr(req["name"]) || numStr(st["profile_id"]) == "<nil>" {
		t.Errorf("SourceState profile_id = %v; reservation name = %v", st["profile_id"], req["name"])
	}
}

func TestSettingsTimesAndCountryFallback(t *testing.T) {
	e := newEnv(t)
	d := baseDesired()
	d.Holder.Country = "SAU" // not two letters
	j := newJob(d)
	j.Settings = []byte(fmt.Sprintf(`{"channel_id": %d, "country": "jo", "check_in_time": "15:30", "check_out_time": "11:00"}`, kwentratest.ChannelID))
	wantOutcome(t, e.sync(t, j), relay.Applied)
	req := request(t, onlyReservation(t, e.srv))
	if req["check_in_time"] != "15:30" || req["check_out_time"] != "11:00" {
		t.Errorf("times = %v/%v; want 15:30/11:00", req["check_in_time"], req["check_out_time"])
	}
	if req["country"] != "JO" {
		t.Errorf("country = %v; want JO (settings)", req["country"])
	}
}

func TestLeadGuestChoice(t *testing.T) {
	t.Run("first adult with both names", func(t *testing.T) {
		e := newEnv(t)
		d := baseDesired()
		d.Guests = []reader.Guest{
			{First: "", Last: "Haddad", Type: "adult"},
			{First: "Yusuf", Last: "Haddad", Type: "child", Age: age(8)},
			{First: "Rana", Last: "Haddad", Type: "adult"},
		}
		wantOutcome(t, e.sync(t, newJob(d)), relay.Applied)
		if ps := e.srv.Profiles(); len(ps) != 1 || ps[0]["first_name"] != "Rana" || ps[0]["last_name"] != "Haddad" {
			t.Errorf("profiles = %v; want Rana Haddad", ps)
		}
	})
	t.Run("holder when no adult has names", func(t *testing.T) {
		e := newEnv(t)
		d := baseDesired()
		d.Guests = []reader.Guest{{Type: "adult"}, {First: "Rana", Type: "adult"}}
		r := e.sync(t, newJob(d))
		wantOutcome(t, r, relay.Applied)
		if ps := e.srv.Profiles(); len(ps) != 1 || ps[0]["first_name"] != "Karim" || ps[0]["last_name"] != "Nasser" {
			t.Errorf("profiles = %v; want Karim Nasser", ps)
		}
		if !strings.Contains(string(r.SourceState), "Karim Nasser") {
			t.Errorf("SourceState = %s; want lead Karim Nasser", r.SourceState)
		}
	})
	t.Run("no name at all", func(t *testing.T) {
		e := newEnv(t)
		d := baseDesired()
		d.Guests = []reader.Guest{{Type: "adult"}}
		d.Holder.First, d.Holder.Last = "", ""
		r := e.sync(t, newJob(d))
		wantOutcome(t, r, relay.Blocked)
		if !strings.Contains(r.Reason, "no guest name") {
			t.Errorf("Reason = %q", r.Reason)
		}
		if c := e.rec.reservationCalls(); len(c) != 0 {
			t.Errorf("reservation calls before block: %v", c)
		}
	})
}

func TestBlockedMappings(t *testing.T) {
	cases := []struct {
		name   string
		mutate func(*relay.Job)
		reason string
	}{
		{"room ref not numeric", func(j *relay.Job) { j.RoomRef = "DBL" }, "room/rate mapping is not a Kwentra id"},
		{"rate ref zero", func(j *relay.Job) { j.RateRef = "0" }, "room/rate mapping is not a Kwentra id"},
		{"rate ref negative", func(j *relay.Job) { j.RateRef = "-5" }, "room/rate mapping is not a Kwentra id"},
		{"no adult", func(j *relay.Job) {
			j.Desired.Guests = []reader.Guest{{First: "Yusuf", Last: "Haddad", Type: "child", Age: age(8)}}
		}, "no adult in room"},
		{"child age unknown", func(j *relay.Job) {
			j.Desired.Guests = append(j.Desired.Guests, reader.Guest{First: "Lea", Last: "Haddad", Type: "child"})
		}, "child age unknown"},
		{"baby age unknown", func(j *relay.Job) {
			j.Desired.Guests = append(j.Desired.Guests, reader.Guest{First: "Lea", Last: "Haddad", Type: "baby"})
		}, "child age unknown"},
		{"same day", func(j *relay.Job) { j.Desired.CheckOut = j.Desired.CheckIn }, "no nights"},
		{"check-out before check-in", func(j *relay.Job) { j.Desired.CheckOut = "2027-02-27" }, "no nights"},
		{"cost currency differs", func(j *relay.Job) {
			j.Settings = settingsJSON(`"manual_rate": true, "currency": "SAR", "currency_id": 3`)
			j.Desired.CostCurrency = "USD"
		}, "cost currency"},
		{"net cost not a number", func(j *relay.Job) {
			j.Settings = settingsJSON(`"manual_rate": true, "currency": "SAR", "currency_id": 3`)
			j.Desired.NetCost = "abc"
		}, "net cost unreadable"},
		{"net cost negative", func(j *relay.Job) {
			j.Settings = settingsJSON(`"manual_rate": true, "currency": "SAR", "currency_id": 3`)
			j.Desired.NetCost = "-10.00"
		}, "net cost unreadable"},
		{"net cost exponent", func(j *relay.Job) {
			j.Settings = settingsJSON(`"manual_rate": true, "currency": "SAR", "currency_id": 3`)
			j.Desired.NetCost = "1e3"
		}, "net cost unreadable"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			e := newEnv(t)
			j := newJob(baseDesired())
			tc.mutate(&j)
			r := e.sync(t, j)
			wantOutcome(t, r, relay.Blocked)
			if !strings.Contains(r.Reason, tc.reason) {
				t.Errorf("Reason = %q; want it to contain %q", r.Reason, tc.reason)
			}
			if c := e.rec.reservationCalls(); len(c) != 0 {
				t.Errorf("reservation calls reached the server: %v", c)
			}
			if n := len(e.srv.Reservations()); n != 0 {
				t.Errorf("%d reservations created", n)
			}
		})
	}
}

func TestManualRate(t *testing.T) {
	cases := []struct {
		name, net, cur   string
		rooms            int
		checkOut         string
		want             string
		settingsCurrency string
	}{
		{"three nights one room", "850.00", "SAR", 1, "2027-03-04", "283.33", "SAR"},
		{"two rooms two nights", "100", "sar", 2, "2027-03-03", "25.00", "SAR"},
		{"settings currency lower case", "90", "SAR", 1, "2027-03-04", "30.00", "sar"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			e := newEnv(t)
			d := baseDesired()
			d.NetCost, d.CostCurrency, d.LineRooms, d.CheckOut = tc.net, tc.cur, tc.rooms, tc.checkOut
			j := newJob(d)
			j.Settings = settingsJSON(fmt.Sprintf(`"manual_rate": true, "currency": %q, "currency_id": 3`, tc.settingsCurrency))
			wantOutcome(t, e.sync(t, j), relay.Applied)
			ns := nights(t, request(t, onlyReservation(t, e.srv)))
			if len(ns) != 1 {
				t.Fatalf("ranges = %d", len(ns))
			}
			n := ns[0]
			if n["manual_rate"] != true {
				t.Errorf("manual_rate = %v; want true", n["manual_rate"])
			}
			if numStr(n["rate_amount"]) != tc.want {
				t.Errorf("rate_amount = %v; want %s", n["rate_amount"], tc.want)
			}
			if numStr(n["currency"]) != "3" {
				t.Errorf("currency = %v; want 3", n["currency"])
			}
		})
	}
}

func TestHotelFaultSettings(t *testing.T) {
	const pw = "Pw-Unique-7731"
	good := func() relay.Job {
		j := newJob(baseDesired())
		j.Credentials = credsJSON(kwentratest.Username, pw)
		return j
	}
	cases := []struct {
		name   string
		mutate func(*relay.Job)
	}{
		{"settings not JSON", func(j *relay.Job) { j.Settings = []byte(`{`) }},
		{"channel_id missing", func(j *relay.Job) { j.Settings = []byte(`{"country": "SA"}`) }},
		{"channel_id zero", func(j *relay.Job) { j.Settings = []byte(`{"channel_id": 0, "country": "SA"}`) }},
		{"country missing", func(j *relay.Job) { j.Settings = []byte(`{"channel_id": 7}`) }},
		{"country alpha-3", func(j *relay.Job) { j.Settings = []byte(`{"channel_id": 7, "country": "SAU"}`) }},
		{"manual rate without currency", func(j *relay.Job) {
			j.Settings = settingsJSON(`"manual_rate": true, "currency_id": 3`)
		}},
		{"manual rate without currency_id", func(j *relay.Job) {
			j.Settings = settingsJSON(`"manual_rate": true, "currency": "SAR"`)
		}},
		{"manual rate currency_id zero", func(j *relay.Job) {
			j.Settings = settingsJSON(`"manual_rate": true, "currency": "SAR", "currency_id": 0`)
		}},
		{"credentials not JSON", func(j *relay.Job) { j.Credentials = []byte("password=" + pw) }},
		{"username missing", func(j *relay.Job) { j.Credentials = credsJSON("", pw) }},
		{"password missing", func(j *relay.Job) { j.Credentials = credsJSON(kwentratest.Username, "") }},
		{"hotel ref not a number", func(j *relay.Job) { j.SourceHotelRef = "abc" }},
		{"hotel ref zero", func(j *relay.Job) { j.SourceHotelRef = "0" }},
		{"hotel ref negative", func(j *relay.Job) { j.SourceHotelRef = "-1478" }},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			e := newEnv(t)
			j := good()
			tc.mutate(&j)
			r := e.sync(t, j)
			wantOutcome(t, r, relay.HotelFault)
			if strings.Contains(r.Reason, pw) {
				t.Errorf("Reason contains the password: %q", r.Reason)
			}
		})
	}
}

// ---- flow ----

func TestSameJobAgainDoesNothing(t *testing.T) {
	e := newEnv(t)
	j := newJob(baseDesired())
	r := e.sync(t, j)
	wantOutcome(t, r, relay.Applied)
	before := onlyReservation(t, e.srv)

	e.rec.reset()
	r2 := e.sync(t, next(j, r, true))
	wantOutcome(t, r2, relay.Applied)
	if w := e.rec.writes(); len(w) != 0 {
		t.Errorf("write calls on an unchanged job: %v", w)
	}
	after := onlyReservation(t, e.srv)
	if after.UpdatedOn != before.UpdatedOn {
		t.Error("reservation was updated")
	}
	if r2.SourceRef != r.SourceRef {
		t.Errorf("SourceRef = %q; want %q", r2.SourceRef, r.SourceRef)
	}
	if len(e.srv.Profiles()) != 1 {
		t.Errorf("profiles = %d; want 1", len(e.srv.Profiles()))
	}
}

func TestUpdateExisting(t *testing.T) {
	e := newEnv(t)
	j := newJob(baseDesired())
	r := e.sync(t, j)
	wantOutcome(t, r, relay.Applied)
	id := onlyReservation(t, e.srv).ID

	// Dates change, same lead: update in place, profile reused.
	j2 := next(j, r, true)
	j2.Desired.CheckIn, j2.Desired.CheckOut = "2027-03-05", "2027-03-07"
	r2 := e.sync(t, j2)
	wantOutcome(t, r2, relay.Applied)
	res := onlyReservation(t, e.srv)
	if res.ID != id || r2.SourceRef != strconv.FormatInt(id, 10) {
		t.Errorf("id = %d, SourceRef = %q; want %d", res.ID, r2.SourceRef, id)
	}
	req := request(t, res)
	if req["arrival_date"] != "2027-03-05" || req["departure_date"] != "2027-03-07" {
		t.Errorf("dates = %v..%v; want 2027-03-05..2027-03-07", req["arrival_date"], req["departure_date"])
	}
	if ns := nights(t, req); len(ns) != 1 || ns[0]["to_date"] != "2027-03-06" {
		t.Errorf("room_nights = %v", req["room_nights"])
	}
	if n := len(e.srv.Profiles()); n != 1 {
		t.Errorf("profiles = %d; want 1 (lead unchanged)", n)
	}

	// Lead changes: a new profile.
	j3 := next(j2, r2, true)
	j3.Desired.Guests[0] = reader.Guest{First: "Fadi", Last: "Khoury", Type: "adult"}
	r3 := e.sync(t, j3)
	wantOutcome(t, r3, relay.Applied)
	if onlyReservation(t, e.srv).ID != id {
		t.Error("lead change created another reservation")
	}
	ps := e.srv.Profiles()
	if len(ps) != 2 || ps[1]["first_name"] != "Fadi" || ps[1]["last_name"] != "Khoury" {
		t.Errorf("profiles = %v; want a second one for Fadi Khoury", ps)
	}
	if !strings.Contains(string(r3.SourceState), "Fadi Khoury") {
		t.Errorf("SourceState = %s", r3.SourceState)
	}
	if req := request(t, onlyReservation(t, e.srv)); numStr(req["name"]) == numStr(request(t, res)["name"]) {
		t.Errorf("reservation name still the old profile %v", req["name"])
	}
}

func TestAdoptByVoucher(t *testing.T) {
	e := newEnv(t)
	j := newJob(baseDesired())
	e.srv.DropNext("POST", "/api/reservation/individualreservation/v2/")
	r := e.sync(t, j)
	wantOutcome(t, r, relay.Retry)
	if len(e.srv.Reservations()) != 1 {
		t.Fatalf("dropped create did not take effect at the fake")
	}

	// Next try with SourceRef "" (the outcome was unknown).
	j2 := next(j, r, false)
	j2.SourceRef = ""
	j2.Desired.CheckOut = "2027-03-05"
	r2 := e.sync(t, j2)
	wantOutcome(t, r2, relay.Applied)
	res := onlyReservation(t, e.srv)
	if r2.SourceRef != strconv.FormatInt(res.ID, 10) {
		t.Errorf("SourceRef = %q; want %d", r2.SourceRef, res.ID)
	}
	if request(t, res)["departure_date"] != "2027-03-05" {
		t.Errorf("adopted reservation not updated: %v", request(t, res)["departure_date"])
	}
}

func TestCreateFailedWith5xx(t *testing.T) {
	e := newEnv(t)
	j := newJob(baseDesired())
	e.srv.FailNext("POST", "/api/reservation/individualreservation/v2/", 502, `{"detail":"Bad gateway"}`)
	r := e.sync(t, j)
	wantOutcome(t, r, relay.Retry)
	r2 := e.sync(t, next(j, r, false))
	wantOutcome(t, r2, relay.Applied)
	n := 0
	for _, x := range e.srv.Reservations() {
		if x.VoucherNo == j.Voucher {
			n++
		}
	}
	if n != 1 {
		t.Errorf("%d reservations with voucher %s; want 1", n, j.Voucher)
	}
}

func TestDroppedCreateNoDuplicate(t *testing.T) {
	e := newEnv(t)
	j := newJob(baseDesired())
	e.srv.DropNext("POST", "/api/reservation/individualreservation/v2/")
	r := e.sync(t, j)
	wantOutcome(t, r, relay.Retry)
	r2 := e.sync(t, next(j, r, false))
	wantOutcome(t, r2, relay.Applied)
	res := onlyReservation(t, e.srv)
	if r2.SourceRef != strconv.FormatInt(res.ID, 10) {
		t.Errorf("SourceRef = %q; want %d", r2.SourceRef, res.ID)
	}
}

func TestStaleSourceRef(t *testing.T) {
	t.Run("nothing found", func(t *testing.T) {
		e := newEnv(t)
		j := newJob(baseDesired())
		j.SourceRef = "999999"
		r := e.sync(t, j)
		wantOutcome(t, r, relay.Applied)
		res := onlyReservation(t, e.srv)
		if r.SourceRef != strconv.FormatInt(res.ID, 10) {
			t.Errorf("SourceRef = %q; want %d", r.SourceRef, res.ID)
		}
	})
	t.Run("found by voucher", func(t *testing.T) {
		e := newEnv(t)
		j := newJob(baseDesired())
		r := e.sync(t, j)
		wantOutcome(t, r, relay.Applied)
		j2 := next(j, r, true)
		j2.SourceRef = "999999"
		j2.Desired.CheckOut = "2027-03-06"
		r2 := e.sync(t, j2)
		wantOutcome(t, r2, relay.Applied)
		res := onlyReservation(t, e.srv)
		if r2.SourceRef != strconv.FormatInt(res.ID, 10) {
			t.Errorf("SourceRef = %q; want %d", r2.SourceRef, res.ID)
		}
	})
}

func TestCancelled(t *testing.T) {
	t.Run("nothing at kwentra", func(t *testing.T) {
		e := newEnv(t)
		j := newJob(baseDesired())
		j.DesiredStatus = "cancelled"
		r := e.sync(t, j)
		wantOutcome(t, r, relay.Applied)
		if w := e.rec.writes(); len(w) != 0 {
			t.Errorf("write calls: %v", w)
		}
		if n := len(e.srv.Reservations()); n != 0 {
			t.Errorf("%d reservations", n)
		}
	})
	t.Run("expected then already canceled", func(t *testing.T) {
		e := newEnv(t)
		j := newJob(baseDesired())
		r := e.sync(t, j)
		wantOutcome(t, r, relay.Applied)

		j2 := next(j, r, true)
		j2.DesiredStatus = "cancelled"
		r2 := e.sync(t, j2)
		wantOutcome(t, r2, relay.Applied)
		if st := onlyReservation(t, e.srv).State; st != kwentra.StateCanceled {
			t.Errorf("state = %q; want Canceled", st)
		}

		// Already canceled (e.g. the row was reset): no call.
		e.rec.reset()
		j3 := next(j2, r2, false)
		j3.AppliedStatus = "active"
		r3 := e.sync(t, j3)
		wantOutcome(t, r3, relay.Applied)
		if w := e.rec.writes(); len(w) != 0 {
			t.Errorf("write calls on an already canceled reservation: %v", w)
		}
	})
}

func TestOtherStatesBlock(t *testing.T) {
	for _, status := range []string{"cancelled", "active"} {
		t.Run(status, func(t *testing.T) {
			e := newEnv(t)
			j := newJob(baseDesired())
			r := e.sync(t, j)
			wantOutcome(t, r, relay.Applied)
			id := onlyReservation(t, e.srv).ID
			e.srv.SetState(id, kwentra.StateCheckedIn)

			j2 := next(j, r, true)
			j2.DesiredStatus = status
			j2.Desired.CheckOut = "2027-03-05"
			r2 := e.sync(t, j2)
			wantOutcome(t, r2, relay.Blocked)
			if !strings.Contains(r2.Reason, "Checked In") {
				t.Errorf("Reason = %q; want it to name the state", r2.Reason)
			}
			if r2.SourceRef != strconv.FormatInt(id, 10) {
				t.Errorf("SourceRef = %q; want %d", r2.SourceRef, id)
			}
		})
	}
	t.Run("active while canceled", func(t *testing.T) {
		e := newEnv(t)
		j := newJob(baseDesired())
		r := e.sync(t, j)
		wantOutcome(t, r, relay.Applied)
		id := onlyReservation(t, e.srv).ID
		e.srv.SetState(id, kwentra.StateCanceled)

		j2 := next(j, r, false)
		j2.AppliedStatus = "cancelled"
		r2 := e.sync(t, j2)
		wantOutcome(t, r2, relay.Blocked)
		if !strings.Contains(strings.ToLower(r2.Reason), "reactivat") {
			t.Errorf("Reason = %q; want it to mention reactivation", r2.Reason)
		}
	})
}

func TestRefusedCreate(t *testing.T) {
	cases := []struct {
		name, body, kind string
	}{
		{"overbooking", `{"room_nights": ["The applied action is not allowed to avoid overbooking"], "overbooking": [{"date": "2027-03-01", "room_type": 3, "overbooking_by": 1}]}`, "overbooking"},
		{"rate not linked", `{"error": ["The selected channel is not covered by the selected rate code BAR"]}`, "rate not linked"},
		{"past date", `{"arrival_date": ["Arrival date can't be before audit date"]}`, "past date"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			e := newEnv(t)
			e.srv.FailNext("POST", "/api/reservation/individualreservation/v2/", 400, tc.body)
			r := e.sync(t, newJob(baseDesired()))
			wantOutcome(t, r, relay.Blocked)
			if !strings.HasPrefix(r.Reason, "kwentra ") || !strings.Contains(r.Reason, tc.kind) {
				t.Errorf("Reason = %q; want 'kwentra ' prefix naming %q", r.Reason, tc.kind)
			}
			if n := e.rec.count("POST /api/reservation/individualreservation/v2/"); n != 1 {
				t.Errorf("create sent %d times; want 1", n)
			}
			if n := len(e.srv.Reservations()); n != 0 {
				t.Errorf("%d reservations", n)
			}
			// A profile was created before the refusal: the result keeps it.
			if len(e.srv.Profiles()) != 1 {
				t.Fatalf("profiles = %d; want 1 created before the refused create", len(e.srv.Profiles()))
			}
			var st map[string]any
			if err := json.Unmarshal(r.SourceState, &st); err != nil || numStr(st["profile_id"]) != "8812" {
				t.Errorf("SourceState = %s; want the created profile (8812)", r.SourceState)
			}
		})
	}
}

func TestAuthFailure(t *testing.T) {
	e := newEnv(t)
	j := newJob(baseDesired())
	const pw = "Wrong-Pass-5519"
	j.Credentials = credsJSON(kwentratest.Username, pw)
	r := e.sync(t, j)
	wantOutcome(t, r, relay.HotelFault)
	if strings.Contains(r.Reason, pw) {
		t.Errorf("Reason contains the password: %q", r.Reason)
	}
}

func TestUnavailableReadRetries(t *testing.T) {
	t.Run("existing reservation keeps ref", func(t *testing.T) {
		e := newEnv(t)
		j := newJob(baseDesired())
		r := e.sync(t, j)
		wantOutcome(t, r, relay.Applied)
		j2 := next(j, r, true)
		j2.Desired.CheckOut = "2027-03-05"
		e.srv.FailNext("GET", "/individualreservation/v2/"+r.SourceRef+"/", 503, `{"detail":"Service unavailable"}`)
		r2 := e.sync(t, j2)
		wantOutcome(t, r2, relay.Retry)
		if r2.SourceRef != r.SourceRef {
			t.Errorf("SourceRef = %q; want %q kept", r2.SourceRef, r.SourceRef)
		}
		if !bytes.Contains(r2.SourceState, []byte("profile_id")) {
			t.Errorf("SourceState = %s; want the known profile kept", r2.SourceState)
		}
	})
	t.Run("voucher lookup", func(t *testing.T) {
		e := newEnv(t)
		e.srv.FailNext("GET", "/individualreservation/v2/", 500, `{"detail":"Server error"}`)
		r := e.sync(t, newJob(baseDesired()))
		wantOutcome(t, r, relay.Retry)
	})
}

func TestTokens(t *testing.T) {
	e := newEnv(t)
	j := newJob(baseDesired())
	r := e.sync(t, j)
	wantOutcome(t, r, relay.Applied)

	sealed := e.tokens.get(hotelID)
	if sealed == nil {
		t.Fatal("no tokens stored")
	}
	plain, err := e.box.Open(sealed, store.TokensAAD(hotelID))
	if err != nil {
		t.Fatalf("stored tokens do not open with TokensAAD: %v", err)
	}
	var tk map[string]any
	if err := json.Unmarshal(plain, &tk); err != nil {
		t.Fatalf("tokens not JSON: %v", err)
	}
	if s, _ := tk["access"].(string); s == "" {
		t.Errorf("access missing: %v", tk)
	}
	if s, _ := tk["refresh"].(string); s == "" {
		t.Errorf("refresh missing: %v", tk)
	}

	j2 := next(j, r, true)
	j2.Desired.CheckOut = "2027-03-05"
	wantOutcome(t, e.sync(t, j2), relay.Applied)
	if n := e.srv.Logins(); n != 1 {
		t.Errorf("logins = %d; want 1", n)
	}
}

func TestUnreadableStoredTokens(t *testing.T) {
	e := newEnv(t)
	e.tokens.set(hotelID, []byte("garbage that does not open"))
	r := e.sync(t, newJob(baseDesired()))
	wantOutcome(t, r, relay.Applied)
	if n := e.srv.Logins(); n != 1 {
		t.Errorf("logins = %d; want 1", n)
	}
	if _, err := e.box.Open(e.tokens.get(hotelID), store.TokensAAD(hotelID)); err != nil {
		t.Errorf("tokens after fresh login do not open: %v", err)
	}
}
