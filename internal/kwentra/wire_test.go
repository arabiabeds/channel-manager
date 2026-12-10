package kwentra_test

import (
	"context"
	"net/http"
	"strconv"
	"strings"
	"testing"

	"github.com/arabiabeds/channel-manager/internal/kwentra"
)

// okServer answers every API call with body and records it.
func okServer(t *testing.T, body string) *server {
	return newServer(t, func(w http.ResponseWriter, r request) { reply(w, 200, body) })
}

func onlyRequest(t *testing.T, s *server) request {
	t.Helper()
	rs := s.requests()
	if len(rs) != 1 {
		t.Fatalf("server saw %d requests, want 1: %+v", len(rs), rs)
	}
	return rs[0]
}

func checkCommon(t *testing.T, r request, method, path string) {
	t.Helper()
	if r.Method != method || r.Path != path {
		t.Fatalf("request %s %s, want %s %s", r.Method, r.Path, method, path)
	}
	if got := r.query().Get("tenant_id"); got != "1478" {
		t.Fatalf("tenant_id = %q", got)
	}
	if r.bearer() != validAccess {
		t.Fatalf("Authorization = %q", r.Header.Get("Authorization"))
	}
	if method != http.MethodGet && !strings.HasPrefix(r.Header.Get("Content-Type"), "application/json") {
		t.Fatalf("Content-Type = %q", r.Header.Get("Content-Type"))
	}
}

func TestCreateReservationMatchesGuideExample(t *testing.T) {
	s := okServer(t, guideCreateResponse)
	b, err := newClient(t, s.URL, validStore()).CreateReservation(context.Background(), guideReservation())
	if err != nil {
		t.Fatal(err)
	}
	r := onlyRequest(t, s)
	checkCommon(t, r, "POST", "/api/reservation/individualreservation/v2/")
	jsonEqual(t, r.Body, `{
    "arrival_date": "2026-12-01",
    "departure_date": "2026-12-04",
    "check_in_time": "14:00",
    "check_out_time": "12:00",
    "channel": 7,
    "voucher_no": "OTA-123456",
    "country": "AE",
    "purpose_of_stay": "1",
    "name": 8812,
    "other_names": [8813],
    "remarks": "Late arrival, around 23:00. Twin beds if possible.",
    "updated_on": null,
    "room_nights": [
        {
            "from_date": "2026-12-01",
            "to_date": "2026-12-03",
            "room_type": 3,
            "rate": 25,
            "number_of_adults": 2,
            "number_of_children": 1,
            "children": [ { "age": 7, "child_rate": "child" } ]
        }
    ]
}`)
	if b.ID != 15646 || b.ConfirmationNumber != "NOOR-i-000015646" || b.VoucherNo != "OTA-123456" {
		t.Fatalf("booked = %+v", b)
	}
	if b.UpdatedOn != "2026-11-23T11:42:07.512339+04:00" {
		t.Fatalf("UpdatedOn = %q", b.UpdatedOn)
	}
	if len(b.Nights) != 1 || b.Nights[0].Date != "2026-12-01" || b.Nights[0].RoomType != 3 || b.Nights[0].Adults != 2 || b.Nights[0].Children != 1 {
		t.Fatalf("nights = %+v", b.Nights)
	}
}

func TestReservationNightShapes(t *testing.T) {
	cases := []struct {
		name   string
		mutate func(*kwentra.Reservation)
		want   string // the room_nights array
		absent []string
	}{
		{
			name: "no children, default purpose, no other names",
			mutate: func(r *kwentra.Reservation) {
				r.PurposeOfStay, r.OtherNames = "", nil
				r.Nights[0].Children = nil
			},
			want:   `[{"from_date":"2026-12-01","to_date":"2026-12-03","room_type":3,"rate":25,"number_of_adults":2,"number_of_children":0,"children":[]}]`,
			absent: []string{"manual_rate", "rate_amount", "currency"},
		},
		{
			name: "two children, one free",
			mutate: func(r *kwentra.Reservation) {
				r.Nights[0].Children = []kwentra.Child{{Age: 4, Free: true}, {Age: 9}}
			},
			want: `[{"from_date":"2026-12-01","to_date":"2026-12-03","room_type":3,"rate":25,"number_of_adults":2,"number_of_children":2,"children":[{"age":4,"child_rate":"free"},{"age":9,"child_rate":"child"}]}]`,
		},
		{
			name: "manual rate 135.10",
			mutate: func(r *kwentra.Reservation) {
				r.Nights[0].Children = nil
				r.Nights[0].ManualRate = &kwentra.ManualRate{Amount: "135.10", CurrencyID: 2}
			},
			want: `[{"from_date":"2026-12-01","to_date":"2026-12-03","room_type":3,"rate":25,"number_of_adults":2,"number_of_children":0,"children":[],"manual_rate":true,"rate_amount":135.10,"currency":2}]`,
		},
		{
			name: "manual rate 0.1 on one of two ranges",
			mutate: func(r *kwentra.Reservation) {
				r.Nights = []kwentra.NightRange{
					{FromDate: "2026-12-01", ToDate: "2026-12-01", RoomType: 3, Rate: 25, Adults: 1, ManualRate: &kwentra.ManualRate{Amount: "0.1", CurrencyID: 9}},
					{FromDate: "2026-12-02", ToDate: "2026-12-03", RoomType: 4, Rate: 26, Adults: 2},
				}
			},
			want: `[{"from_date":"2026-12-01","to_date":"2026-12-01","room_type":3,"rate":25,"number_of_adults":1,"number_of_children":0,"children":[],"manual_rate":true,"rate_amount":0.1,"currency":9},
			        {"from_date":"2026-12-02","to_date":"2026-12-03","room_type":4,"rate":26,"number_of_adults":2,"number_of_children":0,"children":[]}]`,
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			s := okServer(t, guideCreateResponse)
			res := guideReservation()
			tc.mutate(&res)
			if _, err := newClient(t, s.URL, validStore()).CreateReservation(context.Background(), res); err != nil {
				t.Fatal(err)
			}
			body := onlyRequest(t, s).Body
			var m map[string]jsonRaw
			mustUnmarshal(t, body, &m)
			jsonEqual(t, m["room_nights"], tc.want)
			if string(m["purpose_of_stay"]) != `"1"` && res.PurposeOfStay == "" {
				t.Fatalf("purpose_of_stay = %s, want \"1\"", m["purpose_of_stay"])
			}
			if string(m["updated_on"]) != "null" {
				t.Fatalf("create updated_on = %s, want null", m["updated_on"])
			}
			if res.OtherNames == nil && string(m["other_names"]) != "[]" {
				t.Fatalf("other_names = %s", m["other_names"])
			}
			for _, k := range tc.absent {
				if strings.Contains(string(body), `"`+k+`"`) {
					t.Fatalf("key %q must not be sent: %s", k, body)
				}
			}
			if tc.name == "manual rate 135.10" && !strings.Contains(string(body), `"rate_amount":135.10`) {
				t.Fatalf("rate_amount not byte-exact: %s", body)
			}
		})
	}
}

func TestUpdateReservationMatchesGuideExample(t *testing.T) {
	const stamp = "2026-11-23T11:42:07.512339+04:00"
	s := okServer(t, `{"reservation":{"id":15646,"confirmation_number":"NOOR-i-000015646","voucher_no":"OTA-123456","updated_on":"2026-11-23T12:05:41.118820+04:00","room_nights":[{"date":"2026-12-02","room_type":4,"rate_amount":135.10,"number_of_adults":2,"number_of_children":1}]}}`)
	res := guideReservation()
	res.ArrivalDate, res.DepartureDate = "2026-12-02", "2026-12-05"
	res.Nights[0].FromDate, res.Nights[0].ToDate, res.Nights[0].RoomType = "2026-12-02", "2026-12-04", 4
	b, err := newClient(t, s.URL, validStore()).UpdateReservation(context.Background(), 15646, stamp, res)
	if err != nil {
		t.Fatal(err)
	}
	r := onlyRequest(t, s)
	checkCommon(t, r, "PUT", "/api/reservation/individualreservation/v2/15646/")
	jsonEqual(t, r.Body, `{
    "arrival_date": "2026-12-02",
    "departure_date": "2026-12-05",
    "check_in_time": "14:00",
    "check_out_time": "12:00",
    "channel": 7,
    "voucher_no": "OTA-123456",
    "country": "AE",
    "purpose_of_stay": "1",
    "name": 8812,
    "other_names": [8813],
    "remarks": "Late arrival, around 23:00. Twin beds if possible.",
    "updated_on": "2026-11-23T11:42:07.512339+04:00",
    "room_nights": [
        {
            "from_date": "2026-12-02",
            "to_date": "2026-12-04",
            "room_type": 4,
            "rate": 25,
            "number_of_adults": 2,
            "number_of_children": 1,
            "children": [ { "age": 7, "child_rate": "child" } ]
        }
    ]
}`)
	if !strings.Contains(string(r.Body), `"updated_on":"`+stamp+`"`) {
		t.Fatalf("updated_on not sent byte-for-byte: %s", r.Body)
	}
	if b.UpdatedOn != "2026-11-23T12:05:41.118820+04:00" || b.ID != 15646 {
		t.Fatalf("wrapped update response decoded as %+v", b)
	}
	if len(b.Nights) != 1 || b.Nights[0].RateAmount != "135.10" {
		t.Fatalf("RateAmount went through a float: %+v", b.Nights)
	}
}

func TestUpdateWithoutOtherNamesSendsEmptyList(t *testing.T) {
	s := okServer(t, guideCreateResponse)
	res := guideReservation()
	res.OtherNames = nil
	if _, err := newClient(t, s.URL, validStore()).UpdateReservation(context.Background(), 15646, "x", res); err != nil {
		t.Fatal(err)
	}
	var m map[string]jsonRaw
	mustUnmarshal(t, onlyRequest(t, s).Body, &m)
	if string(m["other_names"]) != "[]" {
		t.Fatalf("other_names = %s, want []", m["other_names"])
	}
}

func TestCancelWire(t *testing.T) {
	s := okServer(t, `{"id":15646,"state":{"name":"Canceled"}}`)
	c := newClient(t, s.URL, validStore())
	if err := c.Cancel(context.Background(), 15646, "Cancelled by the guest on OTA, booking OTA-123456"); err != nil {
		t.Fatal(err)
	}
	r := onlyRequest(t, s)
	checkCommon(t, r, "PATCH", "/api/reservation/individualreservation/15646/change_state/")
	jsonEqual(t, r.Body, `{"state": "Canceled", "reason": "Cancelled by the guest on OTA, booking OTA-123456"}`)

	for _, reason := range []string{"", "   "} {
		err := c.Cancel(context.Background(), 15646, reason)
		wantKind(t, err, kwentra.KindInvalid)
	}
	if n := len(s.requests()); n != 1 {
		t.Fatalf("empty reason sent a request: %d requests", n)
	}
}

func TestCreateProfileWire(t *testing.T) {
	s := newServer(t, func(w http.ResponseWriter, r request) { reply(w, 201, `{ "individual_profile": { "id": 8812 } }`) })
	id, err := newClient(t, s.URL, validStore()).CreateProfile(context.Background(), kwentra.Profile{
		FirstName: "Lina", LastName: "Haddad", Email: "lina.haddad@example.com",
		Mobile: "+971501234567", Nationality: "AE", Gender: "F",
	})
	if err != nil {
		t.Fatal(err)
	}
	if id != 8812 {
		t.Fatalf("id = %d", id)
	}
	r := onlyRequest(t, s)
	checkCommon(t, r, "POST", "/api/core/individualprofile/v3/")
	jsonEqual(t, r.Body, `{"first_name":"Lina","last_name":"Haddad","email":"lina.haddad@example.com","mobile":"+971501234567","nationality":"AE","gender":"F"}`)
}

func TestQueryEncoding(t *testing.T) {
	cases := []struct {
		name    string
		call    func(*kwentra.Client) error
		path    string
		raw     []string // substrings of the raw query
		include []string
	}{
		{
			name: "find by voucher",
			call: func(c *kwentra.Client) error {
				_, err := c.FindByVoucher(context.Background(), 7, "OTA-123456")
				return err
			},
			path:    "/api/reservation/individualreservation/v2/",
			raw:     []string{"filter%7Bvoucher_no%7D=OTA-123456", "filter%7Bchannel%7D=7", "include%5B%5D=confirmation_number", "include%5B%5D=state.name", "tenant_id=1478"},
			include: []string{"confirmation_number", "state.name"},
		},
		{
			name: "channels",
			call: func(c *kwentra.Client) error {
				_, err := c.Channels(context.Background())
				return err
			},
			path:    "/api/core/channelprofile/",
			raw:     []string{"include%5B%5D=name"},
			include: []string{"name"},
		},
		{
			name: "room types",
			call: func(c *kwentra.Client) error {
				_, err := c.RoomTypes(context.Background())
				return err
			},
			path:    "/api/reservation/roomtype/",
			include: []string{"code", "room_type", "description", "roomtypeoccupancy_set"},
		},
		{
			name: "get reservation",
			call: func(c *kwentra.Client) error {
				_, err := c.GetReservation(context.Background(), 15646)
				return err
			},
			path: "/api/reservation/individualreservation/v2/15646/",
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			s := newServer(t, func(w http.ResponseWriter, r request) {
				if strings.HasSuffix(r.Path, "/15646/") {
					reply(w, 200, `{"reservation":{"id":15646}}`)
					return
				}
				reply(w, 200, `{"count":0,"next":null,"previous":null,"results":{"reservations":[],"channel_profiles":[],"room_types":[]}}`)
			})
			if err := tc.call(newClient(t, s.URL, validStore())); err != nil {
				t.Fatal(err)
			}
			r := onlyRequest(t, s)
			checkCommon(t, r, "GET", tc.path)
			for _, sub := range tc.raw {
				if !strings.Contains(r.RawQuery, sub) {
					t.Errorf("raw query %q lacks %q", r.RawQuery, sub)
				}
			}
			if strings.ContainsAny(r.RawQuery, "{}[]") {
				t.Errorf("raw query %q has unencoded braces/brackets", r.RawQuery)
			}
			got := map[string]bool{}
			for _, v := range r.query()["include[]"] {
				got[v] = true
			}
			for _, inc := range tc.include {
				if !got[inc] {
					t.Errorf("include[]=%s missing from %q", inc, r.RawQuery)
				}
			}
		})
	}
}

func TestFindByVoucherEscapesValue(t *testing.T) {
	const voucher = "OTA 1&2=3+4#5"
	s := newServer(t, func(w http.ResponseWriter, r request) {
		reply(w, 200, `{"count":1,"next":null,"previous":null,"results":{"reservations":[{"id":1,"voucher_no":"OTA 1&2=3+4#5","state":"Expected"}]}}`)
	})
	got, err := newClient(t, s.URL, validStore()).FindByVoucher(context.Background(), 7, voucher)
	if err != nil {
		t.Fatal(err)
	}
	q := onlyRequest(t, s).query()
	if q.Get("filter{voucher_no}") != voucher || q.Get("filter{channel}") != "7" {
		t.Fatalf("server decoded filters %v", q)
	}
	if len(got) != 1 || got[0].State != kwentra.StateExpected {
		t.Fatalf("got %+v", got)
	}
}

func TestListPagesWithoutFollowingNext(t *testing.T) {
	other := newServer(t, func(w http.ResponseWriter, r request) { reply(w, 500, `{}`) })
	s := newServer(t, func(w http.ResponseWriter, r request) {
		switch r.query().Get("page") {
		case "1":
			reply(w, 200, `{"count":3,"next":"`+other.URL+`/api/reservation/roomtype/?page=2&tenant_id=1478","previous":null,"results":{"room_types":[{"id":3,"code":"DBL","room_type":"Double","roomtypeoccupancy_set":[{"id":11,"number_of_adults":1,"number_of_children":0},{"id":13,"number_of_adults":2,"number_of_children":1}]},{"id":4}]}}`)
		case "2":
			reply(w, 200, `{"count":3,"next":null,"previous":"x","results":{"room_types":[{"id":5,"code":"STE"}]}}`)
		default:
			reply(w, 404, `{"detail":"Invalid page."}`)
		}
	})
	rts, err := newClient(t, s.URL, validStore()).RoomTypes(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	if len(rts) != 3 || rts[0].ID != 3 || rts[2].ID != 5 || rts[0].Name != "Double" || rts[0].Code != "DBL" {
		t.Fatalf("room types = %+v", rts)
	}
	if o := rts[0].Occupancies; len(o) != 2 || o[0] != (kwentra.Occupancy{Adults: 1}) || o[1] != (kwentra.Occupancy{Adults: 2, Children: 1}) {
		t.Fatalf("occupancies = %+v", rts[0].Occupancies)
	}
	if n := len(other.requests()); n != 0 {
		t.Fatalf("client requested the next URL as given (%d hits on the other host)", n)
	}
	rs := s.requests()
	if len(rs) != 2 {
		t.Fatalf("pages requested = %d, want 2", len(rs))
	}
	for i, r := range rs {
		q := r.query()
		if q.Get("page") != []string{"1", "2"}[i] {
			t.Fatalf("request %d page = %q", i, q.Get("page"))
		}
		if ps, err := strconv.Atoi(q.Get("page_size")); err != nil || ps < 1 || ps > 100 {
			t.Fatalf("page_size = %q (max 100)", q.Get("page_size"))
		}
		if q.Get("tenant_id") != "1478" {
			t.Fatalf("tenant_id missing on page %d", i+1)
		}
	}
}

func TestReservationResponseShapes(t *testing.T) {
	cases := []struct {
		name, body               string
		state, updatedOn, amount string
		id                       int64
	}{
		{"guide wrapped, state object", `{"reservation":{"id":15646,"state":{"name":"Expected"},"updated_on":"2026-11-23T11:42:07.512339+04:00","room_nights":[{"date":"2026-12-01","rate_amount":135.0}]}}`, "Expected", "2026-11-23T11:42:07.512339+04:00", "135.0", 15646},
		{"bare, state string", `{"id":7,"state":"Checked In","updated_on":"2026-11-23T11:42:07.000001Z","room_nights":[{"date":"2026-12-01","rate_amount":0.1}]}`, "Checked In", "2026-11-23T11:42:07.000001Z", "0.1", 7},
		{"no state, high precision amount", `{"reservation":{"id":8,"room_nights":[{"date":"2026-12-01","rate_amount":12345678901234567.89}]}}`, "", "", "12345678901234567.89", 8},
		{"amount as string", `{"id":9,"room_nights":[{"date":"2026-12-01","rate_amount":"135.10"}]}`, "", "", "135.10", 9},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			s := okServer(t, tc.body)
			b, err := newClient(t, s.URL, validStore()).GetReservation(context.Background(), 15646)
			if err != nil {
				t.Fatal(err)
			}
			if b.ID != tc.id || b.State != tc.state || b.UpdatedOn != tc.updatedOn {
				t.Fatalf("got id=%d state=%q updated_on=%q", b.ID, b.State, b.UpdatedOn)
			}
			if len(b.Nights) != 1 || b.Nights[0].RateAmount != tc.amount {
				t.Fatalf("nights = %+v, want amount %s", b.Nights, tc.amount)
			}
		})
	}
}

func TestCreateResponseWrappedOrBare(t *testing.T) {
	for _, body := range []string{guideCreateResponse, `{"reservation":` + guideCreateResponse + `}`} {
		s := okServer(t, body)
		b, err := newClient(t, s.URL, validStore()).CreateReservation(context.Background(), guideReservation())
		if err != nil {
			t.Fatal(err)
		}
		if b.ID != 15646 || b.UpdatedOn != "2026-11-23T11:42:07.512339+04:00" || b.Nights[0].RateAmount != "135.0" {
			t.Fatalf("decoded %+v from %s", b, body)
		}
	}
}

func TestCallerHTTPClientNotMutatedAndRedirectsNotFollowed(t *testing.T) {
	var followed int
	s := newServer(t, func(w http.ResponseWriter, r request) {
		if r.Path == "/accounts/login/" {
			followed++
			reply(w, 200, guideCreateResponse)
			return
		}
		w.Header().Set("Location", "/accounts/login/")
		w.WriteHeader(http.StatusFound)
	})
	follow := func(*http.Request, []*http.Request) error { return nil }
	hc := &http.Client{CheckRedirect: follow, Timeout: 7e9}
	c, err := kwentra.New(kwentra.Config{BaseURL: s.URL, TenantID: tenant, Username: username, Password: password, Tokens: validStore(), HTTPClient: hc})
	if err != nil {
		t.Fatal(err)
	}
	_, err = c.GetReservation(context.Background(), 1)
	wantKind(t, err, kwentra.KindWrongTenant)
	_, err = c.CreateReservation(context.Background(), guideReservation())
	wantKind(t, err, kwentra.KindWrongTenant)
	if followed != 0 {
		t.Fatalf("redirect followed %d times", followed)
	}
	if hc.Timeout != 7e9 || hc.CheckRedirect == nil || hc.Transport != nil || hc.Jar != nil {
		t.Fatalf("caller's http.Client was mutated: %+v", hc)
	}
	// The caller's CheckRedirect must be the original function.
	if hc.CheckRedirect(nil, nil) != nil {
		t.Fatal("caller's CheckRedirect replaced")
	}
}
