package adapter_test

import (
	"math/big"
	"reflect"
	"strings"
	"testing"
	"time"

	"github.com/arabiabeds/channel-manager/internal/events"
	"github.com/arabiabeds/channel-manager/internal/kwentra/adapter"
)

var _ events.Source = adapter.Events{}

const availBody = `{"event_id":"13702195382051877","tenant_id":1478,"data_type":"availability","event_time":"2026-11-23T09:42:15.004211Z",
 "data":{"tenant_id":1478,"inventory_counts":[{"from_date":"2026-12-01","to_date":"2026-12-04","avail":6,"room_type":3,"channel":7},{"from_date":"2026-12-05","to_date":"2026-12-05","avail":0,"room_type":3,"channel":7}]}}`

const ratesBody = `{"event_id":"13702195382049516","tenant_id":1478,"data_type":"rate_plans","event_time":"2026-11-23T09:41:07.123456Z",
 "data":{"tenant_id":1478,"rates":[{"id":5521,"rate":25,"room_types":[3,4],"start_date":"2026-12-01","end_date":"2026-12-20","rate_for_1_adult":90.0,"_2_adults":120.0,"_3_adults":150.0,"_4_adults":0.0,"_5_adults":0.0,"_6_adults":0.0,"child_range_1":0.0,"child_range_2":15.0,"child_range_3":25.0,"channels":[2,7],"currency":"USD"}]}}`

const settings7 = `{"channel_id": 7, "country": "SA"}`

func TestEventsEnvelope(t *testing.T) {
	cases := []struct {
		name string
		body string
		want events.Envelope
	}{
		{"availability", availBody, events.Envelope{EventID: "13702195382051877", HotelRef: "1478", DataType: "availability",
			EventTime: time.Date(2026, 11, 23, 9, 42, 15, 4211000, time.UTC)}},
		{"rate_plans", ratesBody, events.Envelope{EventID: "13702195382049516", HotelRef: "1478", DataType: "rate_plans",
			EventTime: time.Date(2026, 11, 23, 9, 41, 7, 123456000, time.UTC)}},
		{"numeric event id", `{"event_id":13702195382051877,"tenant_id":1478,"data_type":"availability"}`,
			events.Envelope{EventID: "13702195382051877", HotelRef: "1478", DataType: "availability"}},
		{"small numeric event id", `{"event_id":42,"tenant_id":1478,"data_type":"availability"}`,
			events.Envelope{EventID: "42", HotelRef: "1478", DataType: "availability"}},
		{"large tenant id", `{"event_id":"e","tenant_id":9007199254740993,"data_type":"x"}`,
			events.Envelope{EventID: "e", HotelRef: "9007199254740993", DataType: "x"}},
		{"bad event time", `{"event_id":"e","tenant_id":1,"data_type":"x","event_time":"yesterday"}`,
			events.Envelope{EventID: "e", HotelRef: "1", DataType: "x"}},
		{"no event time", `{"event_id":"e","tenant_id":1,"data_type":"x"}`,
			events.Envelope{EventID: "e", HotelRef: "1", DataType: "x"}},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			got, err := adapter.Events{}.Envelope([]byte(tc.body))
			if err != nil {
				t.Fatalf("Envelope: %v", err)
			}
			if !got.EventTime.Equal(tc.want.EventTime) || got.EventTime.IsZero() != tc.want.EventTime.IsZero() {
				t.Errorf("EventTime = %v; want %v", got.EventTime, tc.want.EventTime)
			}
			got.EventTime, tc.want.EventTime = time.Time{}, time.Time{}
			if got != tc.want {
				t.Errorf("Envelope = %+v; want %+v", got, tc.want)
			}
		})
	}
}

func TestEventsEnvelopeErrors(t *testing.T) {
	for name, body := range map[string]string{
		"not json":          `not json`,
		"array":             `[{"event_id":"e","tenant_id":1}]`,
		"string":            `"e"`,
		"null":              `null`,
		"empty":             ``,
		"missing event_id":  `{"tenant_id":1478,"data_type":"availability"}`,
		"missing tenant_id": `{"event_id":"e","data_type":"availability"}`,
	} {
		t.Run(name, func(t *testing.T) {
			if env, err := (adapter.Events{}).Envelope([]byte(body)); err == nil {
				t.Errorf("Envelope(%s) = %+v, nil; want error", body, env)
			}
		})
	}
}

func changes(t *testing.T, body, settings string) events.Changes {
	t.Helper()
	ch, err := adapter.Events{}.Changes([]byte(body), []byte(settings))
	if err != nil {
		t.Fatalf("Changes: %v", err)
	}
	return ch
}

func TestEventsChannelIDRequired(t *testing.T) {
	for _, body := range []string{availBody, ratesBody} {
		for _, s := range []string{`{}`, `{"country":"SA"}`, `{"channel_id":0}`, `{"channel_id":-7}`} {
			if _, err := (adapter.Events{}).Changes([]byte(body), []byte(s)); err == nil {
				t.Errorf("Changes with settings %s on %.60s: nil error; want error", s, body)
			}
		}
	}
}

func TestEventsAvailability(t *testing.T) {
	body := `{"event_id":"1","tenant_id":1478,"data_type":"availability","data":{"tenant_id":1478,"inventory_counts":[
		{"from_date":"2026-12-01","to_date":"2026-12-04","avail":6,"room_type":3,"channel":7},
		{"from_date":"2026-12-01","to_date":"2026-12-04","avail":9,"room_type":3,"channel":2},
		{"from_date":"2026-12-05","to_date":"2026-12-05","avail":0,"room_type":3,"channel":7},
		{"from_date":"2026-12-06","to_date":"2026-12-07","avail":-1,"channel":8}]}}`
	ch := changes(t, body, settings7)
	want := []events.AvailChange{
		{RoomRef: "3", From: "2026-12-01", To: "2026-12-04", Avail: 6},
		{RoomRef: "3", From: "2026-12-05", To: "2026-12-05", Avail: 0},
	}
	if !reflect.DeepEqual(ch.Avail, want) {
		t.Errorf("Avail = %+v; want %+v", ch.Avail, want)
	}
	if len(ch.Rates) != 0 {
		t.Errorf("Rates = %+v; want none", ch.Rates)
	}

	ch = changes(t, availBody, settings7)
	if !reflect.DeepEqual(ch.Avail, want) {
		t.Errorf("sample body: Avail = %+v; want %+v", ch.Avail, want)
	}
}

func TestEventsAvailabilityErrors(t *testing.T) {
	mk := func(item string) string {
		return `{"event_id":"1","tenant_id":1478,"data_type":"availability","data":{"tenant_id":1478,"inventory_counts":[
			{"from_date":"2026-12-01","to_date":"2026-12-04","avail":6,"room_type":3,"channel":7},` + item + `]}}`
	}
	for name, item := range map[string]string{
		"negative avail":    `{"from_date":"2026-12-01","to_date":"2026-12-01","avail":-1,"room_type":3,"channel":7}`,
		"missing from_date": `{"to_date":"2026-12-01","avail":1,"room_type":3,"channel":7}`,
		"missing to_date":   `{"from_date":"2026-12-01","avail":1,"room_type":3,"channel":7}`,
		"missing room_type": `{"from_date":"2026-12-01","to_date":"2026-12-01","avail":1,"channel":7}`,
	} {
		t.Run(name, func(t *testing.T) {
			if ch, err := (adapter.Events{}).Changes([]byte(mk(item)), []byte(settings7)); err == nil {
				t.Errorf("Changes = %+v, nil; want error", ch)
			}
		})
	}
}

// ratEq reports whether the decimal string s is numerically equal to want.
func ratEq(s, want string) bool {
	a, ok1 := new(big.Rat).SetString(s)
	b, ok2 := new(big.Rat).SetString(want)
	return ok1 && ok2 && a.Cmp(b) == 0
}

func checkRate(t *testing.T, got events.RateChange, rate, room, from, to, cur string, adults [6]string, child [3]string) {
	t.Helper()
	if got.RateRef != rate || got.RoomRef != room || got.From != from || got.To != to || got.Currency != cur {
		t.Errorf("rate = %+v; want rate %s room %s %s..%s %s", got, rate, room, from, to, cur)
	}
	for i := range adults {
		if !ratEq(got.Adults[i], adults[i]) {
			t.Errorf("room %s Adults[%d] = %q; want %s", room, i, got.Adults[i], adults[i])
		}
	}
	for i := range child {
		if !ratEq(got.Child[i], child[i]) {
			t.Errorf("room %s Child[%d] = %q; want %s", room, i, got.Child[i], child[i])
		}
	}
}

func TestEventsRatePlans(t *testing.T) {
	ch := changes(t, ratesBody, settings7)
	if len(ch.Avail) != 0 {
		t.Errorf("Avail = %+v; want none", ch.Avail)
	}
	if len(ch.Rates) != 2 {
		t.Fatalf("Rates = %+v; want 2", ch.Rates)
	}
	adults := [6]string{"90", "120", "150", "0", "0", "0"}
	child := [3]string{"0", "15", "25"}
	rooms := []string{ch.Rates[0].RoomRef, ch.Rates[1].RoomRef}
	if !(rooms[0] == "3" && rooms[1] == "4") && !(rooms[0] == "4" && rooms[1] == "3") {
		t.Errorf("rooms = %v; want 3 and 4", rooms)
	}
	for _, r := range ch.Rates {
		checkRate(t, r, "25", r.RoomRef, "2026-12-01", "2026-12-20", "USD", adults, child)
	}
}

func TestEventsRatePlansChannelFilterAndPrecision(t *testing.T) {
	body := `{"event_id":"1","tenant_id":1478,"data_type":"rate_plans","data":{"tenant_id":1478,"rates":[
		{"id":1,"rate":30,"room_types":[5],"start_date":"2026-12-01","end_date":"2026-12-02","rate_for_1_adult":11,"channels":[2,8],"currency":"EUR"},
		{"id":2,"rate":31,"room_types":[6],"start_date":"2026-12-03","end_date":"2026-12-04",
		 "rate_for_1_adult":1234567.89,"_2_adults":0.1,"_3_adults":0.3,"_4_adults":99999999999999999.99,
		 "child_range_2":12.345,"channels":[7],"currency":"SAR"}]}}`
	ch := changes(t, body, settings7)
	if len(ch.Rates) != 1 {
		t.Fatalf("Rates = %+v; want only the channel 7 item", ch.Rates)
	}
	got := ch.Rates[0]
	checkRate(t, got, "31", "6", "2026-12-03", "2026-12-04", "SAR",
		[6]string{"1234567.89", "0.1", "0.3", "99999999999999999.99", "0", "0"},
		[3]string{"0", "12.345", "0"})
}

func TestEventsRatePlansErrors(t *testing.T) {
	full := map[string]string{
		"rate": `"rate":31`, "rooms": `"room_types":[6]`, "start": `"start_date":"2026-12-03"`,
		"end": `"end_date":"2026-12-04"`, "cur": `"currency":"SAR"`,
	}
	mk := func(drop string, replace string) string {
		parts := []string{`"id":2`, `"rate_for_1_adult":10`, `"channels":[7]`}
		for k, v := range full {
			if k == drop {
				if replace != "" {
					parts = append(parts, replace)
				}
				continue
			}
			parts = append(parts, v)
		}
		return `{"event_id":"1","tenant_id":1478,"data_type":"rate_plans","data":{"tenant_id":1478,"rates":[{` +
			strings.Join(parts, ",") + `}]}}`
	}
	cases := map[string]string{
		"missing rate":       mk("rate", ""),
		"missing currency":   mk("cur", ""),
		"missing start_date": mk("start", ""),
		"missing end_date":   mk("end", ""),
		"empty room_types":   mk("rooms", `"room_types":[]`),
	}
	// Sanity: the complete item is accepted.
	if ch := changes(t, mk("", ""), settings7); len(ch.Rates) != 1 {
		t.Fatalf("complete item: Rates = %+v; want 1", ch.Rates)
	}
	for name, body := range cases {
		t.Run(name, func(t *testing.T) {
			if ch, err := (adapter.Events{}).Changes([]byte(body), []byte(settings7)); err == nil {
				t.Errorf("Changes = %+v, nil; want error", ch)
			}
		})
	}
}

func TestEventsOtherDataType(t *testing.T) {
	body := `{"event_id":"1","tenant_id":1478,"data_type":"reservations","data":{"tenant_id":1478,"whatever":[1,2]}}`
	for _, s := range []string{settings7, `{}`} {
		ch, err := adapter.Events{}.Changes([]byte(body), []byte(s))
		if err != nil {
			t.Errorf("settings %s: Changes error %v; want nil", s, err)
		}
		if len(ch.Avail) != 0 || len(ch.Rates) != 0 {
			t.Errorf("settings %s: Changes = %+v; want empty", s, ch)
		}
	}
}
