package reader_test

import (
	"bytes"
	"encoding/json"
	"reflect"
	"strconv"
	"testing"

	"github.com/arabiabeds/channel-manager/internal/juniper"
	"github.com/arabiabeds/channel-manager/internal/reader"
)

func intp(i int) *int { return &i }

func lp(typ string, age *int) juniper.LinePax { return juniper.LinePax{Type: typ, Age: age} }

func rp(first, last, typ string) juniper.RoomPax {
	return juniper.RoomPax{First: first, Last: last, Type: typ}
}

func ageStr(a *int) string {
	if a == nil {
		return "nil"
	}
	return strconv.Itoa(*a)
}

// All names are invented.
func twoLineBooking() juniper.Booking {
	return juniper.Booking{
		Code:   "RDR001",
		Status: "OK",
		Holder: juniper.Holder{First: "Ottoline", Last: "Brackwater", Email: "ob@example.invalid", Phone: "5550199", Country: "XX"},
		Lines: []juniper.Line{
			{
				ID: "L1", Status: "OK", CheckIn: "2027-03-01", CheckOut: "2027-03-04", NetCost: "300.00", CostCurrency: "EUR",
				Paxes: []juniper.LinePax{lp("adult", intp(40)), lp("adult", intp(38)), lp("child", intp(9))},
				Rooms: []juniper.Room{
					{HotelCode: "JPOTHER", RoomCode: "X1", BoardCode: "SA", Paxes: []juniper.RoomPax{rp("Ottoline", "Brackwater", "adult")}},
					{HotelCode: "JPKNOWN", RoomCode: "R2", BoardCode: "AD", CostContractID: "77",
						Paxes: []juniper.RoomPax{rp("Fennick", "Brackwater", "adult"), rp("Tibbet", "Brackwater", "child")}},
				},
			},
			{
				ID: "L2", Status: "OK", CheckIn: "2027-03-02", CheckOut: "2027-03-03", NetCost: "80.10", CostCurrency: "USD",
				Rooms: []juniper.Room{
					{HotelCode: "JPKNOWN2", RoomCode: "R5", BoardCode: "MP", Paxes: []juniper.RoomPax{rp("Wilmot", "Dashgrove", "adult")}},
				},
			},
		},
	}
}

func TestRoomsFiltersAndIndexes(t *testing.T) {
	b := twoLineBooking()
	got := reader.Rooms(b, map[string]int64{"JPKNOWN": 11, "JPKNOWN2": 22, "JPUNUSED": 33})
	if len(got) != 2 {
		t.Fatalf("len = %d; want 2: %+v", len(got), got)
	}
	if got[0].HotelID != 11 || got[0].LineID != "L1" || got[0].RoomIndex != 1 {
		t.Errorf("room 0 = HotelID %d LineID %q RoomIndex %d; want 11 L1 1", got[0].HotelID, got[0].LineID, got[0].RoomIndex)
	}
	if got[1].HotelID != 22 || got[1].LineID != "L2" || got[1].RoomIndex != 0 {
		t.Errorf("room 1 = HotelID %d LineID %q RoomIndex %d; want 22 L2 0", got[1].HotelID, got[1].LineID, got[1].RoomIndex)
	}

	if r := reader.Rooms(b, map[string]int64{}); len(r) != 0 {
		t.Errorf("no known hotels: got %d rooms; want 0", len(r))
	}
	if r := reader.Rooms(b, nil); len(r) != 0 {
		t.Errorf("nil map: got %d rooms; want 0", len(r))
	}
}

func TestRoomsStatus(t *testing.T) {
	for _, tc := range []struct {
		status    string
		cancelled bool
		want      string
	}{
		{"OK", false, "active"},
		{"OK", true, "cancelled"},
		{"CA", true, "cancelled"},
		{"CA", false, ""},
		{"RQ", false, ""},
		{"", false, ""},
		{"ok", false, ""},
	} {
		b := twoLineBooking()
		b.Lines[0].Status, b.Lines[0].Cancelled = tc.status, tc.cancelled
		got := reader.Rooms(b, map[string]int64{"JPKNOWN": 1})
		if len(got) != 1 {
			t.Fatalf("len = %d; want 1", len(got))
		}
		if got[0].Status != tc.want {
			t.Errorf("Status %q Cancelled %v -> %q; want %q", tc.status, tc.cancelled, got[0].Status, tc.want)
		}
	}
}

func TestRoomsDesired(t *testing.T) {
	b := twoLineBooking()
	got := reader.Rooms(b, map[string]int64{"JPKNOWN": 11})
	if len(got) != 1 {
		t.Fatalf("len = %d; want 1", len(got))
	}
	d := got[0].Desired
	want := reader.Desired{
		RoomCode: "R2", BoardCode: "AD", ContractID: "77", CheckIn: "2027-03-01", CheckOut: "2027-03-04",
		Guests: []reader.Guest{
			{First: "Fennick", Last: "Brackwater", Type: "adult", Age: intp(38)},
			{First: "Tibbet", Last: "Brackwater", Type: "child", Age: intp(9)},
		},
		Holder:  reader.Holder{First: "Ottoline", Last: "Brackwater", Email: "ob@example.invalid", Phone: "5550199", Country: "XX"},
		NetCost: "300.00", CostCurrency: "EUR", LineRooms: 2,
	}
	if !reflect.DeepEqual(d, want) {
		t.Errorf("Desired =\n%+v\nwant\n%+v", d, want)
	}
}

func guestAges(gs []reader.Guest) []string {
	var out []string
	for _, g := range gs {
		out = append(out, ageStr(g.Age))
	}
	return out
}

func TestRoomsGuestAges(t *testing.T) {
	known := map[string]int64{"JPOTHER": 1, "JPKNOWN": 2}
	for _, tc := range []struct {
		name  string
		paxes []juniper.LinePax
		want  [][]string // per returned room
	}{
		{"match across rooms", []juniper.LinePax{lp("adult", intp(40)), lp("adult", intp(38)), lp("child", intp(9))},
			[][]string{{"40"}, {"38", "9"}}},
		{"line age nil kept nil", []juniper.LinePax{lp("adult", intp(40)), lp("adult", nil), lp("child", intp(9))},
			[][]string{{"40"}, {"nil", "9"}}},
		{"count lower", []juniper.LinePax{lp("adult", intp(40)), lp("adult", intp(38))},
			[][]string{{"nil"}, {"nil", "nil"}}},
		{"count higher", []juniper.LinePax{lp("adult", intp(40)), lp("adult", intp(38)), lp("child", intp(9)), lp("baby", intp(1))},
			[][]string{{"nil"}, {"nil", "nil"}}},
		{"type mismatch", []juniper.LinePax{lp("adult", intp(40)), lp("child", intp(9)), lp("adult", intp(38))},
			[][]string{{"nil"}, {"nil", "nil"}}},
		{"unknown type mismatch", []juniper.LinePax{lp("adult", intp(40)), lp("", intp(38)), lp("child", intp(9))},
			[][]string{{"nil"}, {"nil", "nil"}}},
		{"no line paxes", nil,
			[][]string{{"nil"}, {"nil", "nil"}}},
	} {
		b := twoLineBooking()
		b.Lines[0].Paxes = tc.paxes
		got := reader.Rooms(b, known)
		if len(got) != 2 {
			t.Fatalf("%s: len = %d; want 2", tc.name, len(got))
		}
		for i := range tc.want {
			if g := guestAges(got[i].Desired.Guests); !reflect.DeepEqual(g, tc.want[i]) {
				t.Errorf("%s: room %d ages = %v; want %v", tc.name, i, g, tc.want[i])
			}
		}
	}
}

// Ages for a known room come from line paxes even when an earlier room of the
// line belongs to an unknown hotel (all rooms of the line are flattened).
func TestRoomsGuestAgesCountUnknownHotelRooms(t *testing.T) {
	b := twoLineBooking()
	got := reader.Rooms(b, map[string]int64{"JPKNOWN": 2})
	if len(got) != 1 {
		t.Fatalf("len = %d; want 1", len(got))
	}
	if g := guestAges(got[0].Desired.Guests); !reflect.DeepEqual(g, []string{"38", "9"}) {
		t.Errorf("ages = %v; want [38 9]", g)
	}
}

// Ages are decided per line: a mismatch in one line leaves other lines alone.
func TestRoomsGuestAgesPerLine(t *testing.T) {
	b := twoLineBooking()
	b.Lines[0].Paxes = b.Lines[0].Paxes[:1] // mismatch on L1
	b.Lines[1].Paxes = []juniper.LinePax{lp("adult", intp(61))}
	got := reader.Rooms(b, map[string]int64{"JPKNOWN": 2, "JPKNOWN2": 3})
	if len(got) != 2 {
		t.Fatalf("len = %d; want 2", len(got))
	}
	if g := guestAges(got[0].Desired.Guests); !reflect.DeepEqual(g, []string{"nil", "nil"}) {
		t.Errorf("L1 ages = %v; want [nil nil]", g)
	}
	if g := guestAges(got[1].Desired.Guests); !reflect.DeepEqual(g, []string{"61"}) {
		t.Errorf("L2 ages = %v; want [61]", g)
	}
}

func TestRoomsEmptyRoomGuests(t *testing.T) {
	b := twoLineBooking()
	b.Lines[1].Rooms[0].Paxes = nil
	got := reader.Rooms(b, map[string]int64{"JPKNOWN2": 3})
	if len(got) != 1 {
		t.Fatalf("len = %d; want 1", len(got))
	}
	if got[0].Desired.Guests == nil {
		t.Error("Guests is nil; want empty non-nil slice")
	}
	j, err := json.Marshal(got[0].Desired)
	if err != nil {
		t.Fatal(err)
	}
	if !bytes.Contains(j, []byte(`"guests":[]`)) {
		t.Errorf("JSON = %s; want \"guests\":[]", j)
	}
}

// jsonKeys returns the keys of a JSON object in document order.
func jsonKeys(t *testing.T, raw []byte) []string {
	t.Helper()
	dec := json.NewDecoder(bytes.NewReader(raw))
	if tok, err := dec.Token(); err != nil || tok != json.Delim('{') {
		t.Fatalf("not an object: %s", raw)
	}
	var keys []string
	for dec.More() {
		tok, err := dec.Token()
		if err != nil {
			t.Fatal(err)
		}
		keys = append(keys, tok.(string))
		var skip json.RawMessage
		if err := dec.Decode(&skip); err != nil {
			t.Fatal(err)
		}
	}
	return keys
}

func TestDesiredJSON(t *testing.T) {
	b := twoLineBooking()
	b.Lines[0].Paxes = nil // ages unknown
	got := reader.Rooms(b, map[string]int64{"JPKNOWN": 2})
	if len(got) != 1 {
		t.Fatalf("len = %d; want 1", len(got))
	}
	raw, err := json.Marshal(got[0].Desired)
	if err != nil {
		t.Fatal(err)
	}
	wantKeys := []string{"room_code", "board_code", "contract_id", "check_in", "check_out", "guests", "holder", "net_cost", "cost_currency", "line_rooms"}
	if k := jsonKeys(t, raw); !reflect.DeepEqual(k, wantKeys) {
		t.Errorf("keys = %v; want %v", k, wantKeys)
	}
	var top map[string]json.RawMessage
	if err := json.Unmarshal(raw, &top); err != nil {
		t.Fatal(err)
	}
	if k := jsonKeys(t, top["holder"]); !reflect.DeepEqual(k, []string{"first", "last", "email", "phone", "country"}) {
		t.Errorf("holder keys = %v", k)
	}
	var guests []json.RawMessage
	if err := json.Unmarshal(top["guests"], &guests); err != nil || len(guests) != 2 {
		t.Fatalf("guests = %s (%v)", top["guests"], err)
	}
	for _, g := range guests {
		if k := jsonKeys(t, g); !reflect.DeepEqual(k, []string{"first", "last", "type", "age"}) {
			t.Errorf("guest keys = %v", k)
		}
		if !bytes.Contains(g, []byte(`"age":null`)) {
			t.Errorf("guest %s: want \"age\":null", g)
		}
	}
	if string(top["line_rooms"]) != "2" {
		t.Errorf("line_rooms = %s; want 2", top["line_rooms"])
	}
}
