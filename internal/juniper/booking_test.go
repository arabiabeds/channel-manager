package juniper_test

import (
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"testing"

	"github.com/arabiabeds/channel-manager/internal/juniper"
)

func readSample(t *testing.T, name string) []byte {
	t.Helper()
	b, err := os.ReadFile(filepath.Join("testdata", name))
	if err != nil {
		t.Fatal(err)
	}
	return b
}

func mustParse(t *testing.T, payload []byte) juniper.Booking {
	t.Helper()
	b, err := juniper.ParseBooking(payload)
	if err != nil {
		t.Fatalf("ParseBooking: %v", err)
	}
	return b
}

func intp(i int) *int { return &i }

func lp(typ string, age *int) juniper.LinePax { return juniper.LinePax{Type: typ, Age: age} }

func rp(first, last, typ string) juniper.RoomPax {
	return juniper.RoomPax{First: first, Last: last, Type: typ}
}

func ageString(a *int) string {
	if a == nil {
		return "nil"
	}
	return strconv.Itoa(*a)
}

func TestParseSampleH2HOneRoom(t *testing.T) {
	b := mustParse(t, readSample(t, "booking_h2h_one_room.xml"))

	if b.Code != "31QJBD" {
		t.Errorf("Code = %q; want 31QJBD", b.Code)
	}
	if b.Status != "OK" {
		t.Errorf("Status = %q; want OK", b.Status)
	}
	wantHolder := juniper.Holder{First: "Jane", Last: "Smith", Email: "guest@example.com", Phone: "0000000000", Country: "SA"}
	if b.Holder != wantHolder {
		t.Errorf("Holder = %+v; want %+v", b.Holder, wantHolder)
	}
	if len(b.Lines) != 1 {
		t.Fatalf("len(Lines) = %d; want 1", len(b.Lines))
	}
	l := b.Lines[0]
	if l.ID != "108594" || l.Status != "OK" || l.Cancelled {
		t.Errorf("line = ID %q Status %q Cancelled %v; want 108594 OK false", l.ID, l.Status, l.Cancelled)
	}
	if l.CheckIn != "2026-06-06" || l.CheckOut != "2026-06-07" {
		t.Errorf("dates = %q..%q; want 2026-06-06..2026-06-07", l.CheckIn, l.CheckOut)
	}
	if l.NetCost != "49.34" || l.CostCurrency != "USD" {
		t.Errorf("cost = %q %q; want 49.34 USD", l.NetCost, l.CostCurrency)
	}
	wantPax := []juniper.LinePax{lp("adult", intp(30)), lp("adult", intp(30)), lp("baby", intp(1)), lp("child", intp(4))}
	checkLinePaxes(t, l.Paxes, wantPax)

	if len(l.Rooms) != 1 {
		t.Fatalf("len(Rooms) = %d; want 1", len(l.Rooms))
	}
	r := l.Rooms[0]
	if r.HotelCode != "JP02628K" || r.RoomCode != "119458" || r.BoardCode != "SA" || r.CostContractID != "" {
		t.Errorf("room = %+v; want HotelCode JP02628K RoomCode 119458 BoardCode SA CostContractID \"\"", r)
	}
	wantRoomPax := []juniper.RoomPax{
		rp("Jane", "Smith", "adult"), rp("Jane", "SmithA", "adult"), rp("Jane", "SmithB", "baby"), rp("Jane", "SmithC", "child"),
	}
	checkRoomPaxes(t, r.Paxes, wantRoomPax)
}

func TestParseSampleOwnContractCancelled(t *testing.T) {
	b := mustParse(t, readSample(t, "booking_own_contract_cancelled.xml"))

	if b.Code != "63V3F5" {
		t.Errorf("Code = %q; want 63V3F5", b.Code)
	}
	if b.Status != "CaC" {
		t.Errorf("Status = %q; want CaC", b.Status)
	}
	if len(b.Lines) != 1 {
		t.Fatalf("len(Lines) = %d; want 1", len(b.Lines))
	}
	l := b.Lines[0]
	if l.ID != "176076" || !l.Cancelled {
		t.Errorf("line = ID %q Cancelled %v; want 176076 true", l.ID, l.Cancelled)
	}
	if l.Status != "CA" {
		t.Errorf("line Status = %q; want CA", l.Status)
	}
	if l.CheckIn != "2026-09-24" || l.CheckOut != "2026-09-27" {
		t.Errorf("dates = %q..%q; want 2026-09-24..2026-09-27", l.CheckIn, l.CheckOut)
	}
	if l.CostCurrency != "EUR" || l.NetCost != "510.00" {
		t.Errorf("cost = %q %q; want 510.00 EUR", l.NetCost, l.CostCurrency)
	}
	if len(l.Rooms) != 1 {
		t.Fatalf("len(Rooms) = %d; want 1", len(l.Rooms))
	}
	r := l.Rooms[0]
	if r.HotelCode != "JP03334W" || r.RoomCode != "195171" || r.BoardCode != "AD" || r.CostContractID != "2778" {
		t.Errorf("room = %+v; want HotelCode JP03334W RoomCode 195171 BoardCode AD CostContractID 2778", r)
	}
	for i, p := range r.Paxes {
		if p.Type != "adult" {
			t.Errorf("room pax %d Type = %q; want adult", i, p.Type)
		}
		if p.Last != strings.TrimSpace(p.Last) || p.First != strings.TrimSpace(p.First) {
			t.Errorf("room pax %d not trimmed: %q %q", i, p.First, p.Last)
		}
	}
	if len(r.Paxes) != 2 {
		t.Errorf("len(room paxes) = %d; want 2", len(r.Paxes))
	}
}

func checkLinePaxes(t *testing.T, got, want []juniper.LinePax) {
	t.Helper()
	if len(got) != len(want) {
		t.Fatalf("len(line paxes) = %d; want %d", len(got), len(want))
	}
	for i := range want {
		if got[i].Type != want[i].Type || ageString(got[i].Age) != ageString(want[i].Age) {
			t.Errorf("line pax %d = {%q %s}; want {%q %s}", i, got[i].Type, ageString(got[i].Age), want[i].Type, ageString(want[i].Age))
		}
	}
}

func checkRoomPaxes(t *testing.T, got, want []juniper.RoomPax) {
	t.Helper()
	if len(got) != len(want) {
		t.Fatalf("len(room paxes) = %d; want %d", len(got), len(want))
	}
	for i := range want {
		if got[i] != want[i] {
			t.Errorf("room pax %d = %+v; want %+v", i, got[i], want[i])
		}
	}
}

// Synthetic payloads. All names are invented.

type xPax struct{ tip, age string }

type xRoomPax struct{ name, last, typ string }

type xContract struct{ id, sales string }

type xRoom struct {
	hotelcode, jp, typeroom, board string
	paxes                          []xRoomPax
	contracts                      []xContract
}

type xLine struct {
	id, status, cancelled, begin, end, net, cur string
	paxes                                       []xPax
	rooms                                       []xRoom
	extra                                       string // raw XML inside the line
}

type xBooking struct {
	code, status                  string
	first, last, email, phone, cc string
	lines                         []xLine
}

func cdata(s string) string { return "<![CDATA[" + s + "]]>" }

func (b xBooking) xml() []byte {
	var s strings.Builder
	s.WriteString(`<Booking Id="1" Status="` + b.status + `" BookingCode="` + b.code + `">`)
	s.WriteString(`<Customer Id="1"><Name>` + cdata("Customer Agency") + `</Name></Customer>`)
	s.WriteString(`<Holder><NameHolder>` + cdata(b.first) + `</NameHolder><LastName>` + cdata(b.last) + `</LastName>`)
	s.WriteString(`<City ZIP="1">` + cdata("Nowhere") + `</City><Country>` + cdata(b.cc) + `</Country>`)
	s.WriteString(`<Phone1>` + cdata(b.phone) + `</Phone1><Phone2>` + cdata("") + `</Phone2><Email>` + cdata(b.email) + `</Email></Holder>`)
	s.WriteString(`<Lines>`)
	for _, l := range b.lines {
		s.WriteString(`<Line IdBookLine="` + l.id + `" Status="` + l.status + `" LineCancelled="` + l.cancelled + `">`)
		s.WriteString(`<CostCurrency>` + l.cur + `</CostCurrency><NetCostLine>` + l.net + `</NetCostLine>`)
		s.WriteString(`<BeginTravelDate>` + l.begin + `</BeginTravelDate><EndTravelDate>` + l.end + `</EndTravelDate>`)
		s.WriteString(`<roomlist>`)
		for _, r := range l.rooms {
			s.WriteString(`<room><hotelcode>` + cdata(r.hotelcode) + `</hotelcode><JPCode>` + r.jp + `</JPCode>`)
			s.WriteString(`<typeroom>` + r.typeroom + `</typeroom><boardtype type="` + r.board + `">` + cdata("Board") + `</boardtype><paxes>`)
			for _, p := range r.paxes {
				s.WriteString(`<pax><name>` + cdata(p.name) + `</name><lastname>` + cdata(p.last) + `</lastname><typepax>` + p.typ + `</typepax></pax>`)
			}
			s.WriteString(`</paxes><contracts>`)
			for _, c := range r.contracts {
				s.WriteString(`<contract id="` + c.id + `" issalescontract="` + c.sales + `" type="X"><name>` + cdata("C") + `</name></contract>`)
			}
			s.WriteString(`</contracts></room>`)
		}
		s.WriteString(`</roomlist>`)
		s.WriteString(l.extra)
		s.WriteString(`<Paxes>`)
		for i, p := range l.paxes {
			s.WriteString(`<Pax Id="` + strconv.Itoa(i+1) + `"><Name>` + cdata("Someone") + `</Name><TipPax>` + cdata(p.tip) + `</TipPax><Age>` + cdata(p.age) + `</Age></Pax>`)
		}
		s.WriteString(`</Paxes></Line>`)
	}
	s.WriteString(`</Lines></Booking>`)
	return []byte(s.String())
}

func baseBooking() xBooking {
	return xBooking{
		code: "TST001", status: "OK",
		first: "Zebulonia", last: "Quarkwhistle", email: "zq.invented@example.invalid", phone: "5550100", cc: "XX",
		lines: []xLine{{
			id: "900001", status: "OK", cancelled: "False",
			begin: "2027-01-10T00:00:00", end: "2027-01-12T00:00:00", net: "100.50", cur: "EUR",
			paxes: []xPax{{"0", "41"}, {"1", "7"}},
			rooms: []xRoom{{
				hotelcode: "111", jp: "JPAAA01", typeroom: "R1", board: "AD",
				paxes: []xRoomPax{{"Zebulonia", "Quarkwhistle", "Adult"}, {"Pimbleton", "Quarkwhistle", "Child"}},
			}},
		}},
	}
}

func TestParseTrimsEveryString(t *testing.T) {
	x := baseBooking()
	x.code = "TST001"
	x.first, x.last, x.email, x.phone, x.cc = "  Zebulonia ", "\tQuarkwhistle\n", " zq.invented@example.invalid ", " 5550100 ", " XX "
	l := &x.lines[0]
	l.net, l.cur = " 100.50 ", " EUR "
	l.paxes = []xPax{{" 0 ", " 41 "}, {" 1 ", " 7 "}}
	r := &l.rooms[0]
	r.jp, r.typeroom, r.board = " JPAAA01 ", " R1 ", "AD"
	r.paxes = []xRoomPax{{" Zebulonia ", "Quarkwhistle ", " Adult "}, {"Pimbleton ", " Quarkwhistle", "Child "}}
	r.contracts = []xContract{{" 55 ", "false"}}
	b := mustParse(t, x.xml())

	want := juniper.Holder{First: "Zebulonia", Last: "Quarkwhistle", Email: "zq.invented@example.invalid", Phone: "5550100", Country: "XX"}
	if b.Holder != want {
		t.Errorf("Holder = %+v; want %+v", b.Holder, want)
	}
	gl := b.Lines[0]
	if gl.NetCost != "100.50" || gl.CostCurrency != "EUR" {
		t.Errorf("cost = %q %q; want trimmed", gl.NetCost, gl.CostCurrency)
	}
	checkLinePaxes(t, gl.Paxes, []juniper.LinePax{lp("adult", intp(41)), lp("child", intp(7))})
	gr := gl.Rooms[0]
	if gr.HotelCode != "JPAAA01" || gr.RoomCode != "R1" || gr.CostContractID != "55" {
		t.Errorf("room = %+v; want trimmed values", gr)
	}
	checkRoomPaxes(t, gr.Paxes, []juniper.RoomPax{rp("Zebulonia", "Quarkwhistle", "adult"), rp("Pimbleton", "Quarkwhistle", "child")})
}

func TestParseLineCancelled(t *testing.T) {
	for _, tc := range []struct {
		attr string
		want bool
	}{
		{"True", true}, {"true", true}, {"TRUE", true}, {"tRuE", true},
		{"False", false}, {"false", false}, {"", false}, {"yes", false},
	} {
		x := baseBooking()
		x.lines[0].cancelled = tc.attr
		b := mustParse(t, x.xml())
		if b.Lines[0].Cancelled != tc.want {
			t.Errorf("LineCancelled=%q: Cancelled = %v; want %v", tc.attr, b.Lines[0].Cancelled, tc.want)
		}
	}
}

func TestParseLinePaxTypesAndAges(t *testing.T) {
	x := baseBooking()
	x.lines[0].paxes = []xPax{{"0", "30"}, {"1", "4"}, {"2", "1"}, {"3", "50"}, {"", "20"}, {"0", ""}, {"0", "abc"}, {"1", "4.5"}}
	b := mustParse(t, x.xml())
	checkLinePaxes(t, b.Lines[0].Paxes, []juniper.LinePax{
		lp("adult", intp(30)), lp("child", intp(4)), lp("baby", intp(1)), lp("", intp(50)), lp("", intp(20)),
		lp("adult", nil), lp("adult", nil), lp("child", nil),
	})
}

func TestParseLinePaxesOnlyDirectChild(t *testing.T) {
	x := baseBooking()
	// A <Paxes> block nested in another element of the line must not count.
	x.lines[0].extra = `<Other><Paxes><Pax Id="99"><TipPax>` + cdata("0") + `</TipPax><Age>` + cdata("99") + `</Age></Pax></Paxes></Other>`
	b := mustParse(t, x.xml())
	checkLinePaxes(t, b.Lines[0].Paxes, []juniper.LinePax{lp("adult", intp(41)), lp("child", intp(7))})
	// The room's lowercase <paxes> are not line paxes either (checked by the count above).
}

func TestParseRoomsInOrderAndJPCode(t *testing.T) {
	x := baseBooking()
	x.lines[0].rooms = []xRoom{
		{hotelcode: "777", jp: "JPZZZ09", typeroom: "R9", board: "SA", contracts: []xContract{{"1", "true"}, {"2", "false"}, {"3", "false"}}},
		{hotelcode: "JPAAA01", jp: "JPBBB02", typeroom: "R2", board: "MP", contracts: []xContract{{"4", "true"}}},
		{hotelcode: "888", jp: "JPCCC03", typeroom: "R3", board: "AD"},
	}
	b := mustParse(t, x.xml())
	rooms := b.Lines[0].Rooms
	if len(rooms) != 3 {
		t.Fatalf("len(Rooms) = %d; want 3", len(rooms))
	}
	want := []juniper.Room{
		{HotelCode: "JPZZZ09", RoomCode: "R9", BoardCode: "SA", CostContractID: "2"},
		{HotelCode: "JPBBB02", RoomCode: "R2", BoardCode: "MP", CostContractID: ""},
		{HotelCode: "JPCCC03", RoomCode: "R3", BoardCode: "AD", CostContractID: ""},
	}
	for i := range want {
		g := rooms[i]
		if g.HotelCode != want[i].HotelCode || g.RoomCode != want[i].RoomCode || g.BoardCode != want[i].BoardCode || g.CostContractID != want[i].CostContractID {
			t.Errorf("room %d = %+v; want %+v", i, g, want[i])
		}
		if len(g.Paxes) != 0 {
			t.Errorf("room %d paxes = %v; want none", i, g.Paxes)
		}
	}
}

func TestParseDates(t *testing.T) {
	for _, tc := range []struct{ begin, end, wantIn, wantOut string }{
		{"2027-01-10T00:00:00", "2027-01-12T00:00:00", "2027-01-10", "2027-01-12"},
		{"2027-01-10", "2027-01-12", "2027-01-10", "2027-01-12"},
		{" 2028-02-29T13:45:00 ", "2028-03-01T00:00:00+02:00", "2028-02-29", "2028-03-01"},
	} {
		x := baseBooking()
		x.lines[0].begin, x.lines[0].end = tc.begin, tc.end
		b, err := juniper.ParseBooking(x.xml())
		if err != nil {
			t.Errorf("dates %q/%q: %v", tc.begin, tc.end, err)
			continue
		}
		if l := b.Lines[0]; l.CheckIn != tc.wantIn || l.CheckOut != tc.wantOut {
			t.Errorf("dates %q/%q -> %q/%q; want %q/%q", tc.begin, tc.end, l.CheckIn, l.CheckOut, tc.wantIn, tc.wantOut)
		}
	}
}

// secrets are the invented guest data that no error may contain.
var secrets = []string{"Zebulonia", "Quarkwhistle", "Pimbleton", "zq.invented@example.invalid", "5550100"}

func TestParseErrors(t *testing.T) {
	good := baseBooking().xml()
	cases := map[string][]byte{
		"empty":            nil,
		"truncated":        good[:len(good)/2],
		"not xml":          []byte("Zebulonia Quarkwhistle zq.invented@example.invalid"),
		"mismatched close": []byte(strings.Replace(string(good), "</Lines>", "</Linez>", 1)),
		"wrong root":       []byte(strings.Replace(strings.Replace(string(good), "<Booking ", "<Reservation ", 1), "</Booking>", "</Reservation>", 1)),
	}
	x := baseBooking()
	x.code = ""
	cases["empty code"] = x.xml()
	x.code = "   "
	cases["blank code"] = x.xml()
	for _, d := range []struct{ name, begin, end string }{
		{"empty begin", "", "2027-01-12T00:00:00"},
		{"empty end", "2027-01-10T00:00:00", ""},
		{"bad begin format", "10/01/2027", "2027-01-12T00:00:00"},
		{"bad end format", "2027-01-10T00:00:00", "12/01/2027"},
		{"begin month 13", "2027-13-10T00:00:00", "2027-01-12T00:00:00"},
		{"end day 30 Feb", "2027-01-10T00:00:00", "2027-02-30T00:00:00"},
		{"short begin", "2027-01", "2027-01-12T00:00:00"},
		{"begin text", "Zebulonia", "2027-01-12T00:00:00"},
	} {
		x := baseBooking()
		x.lines[0].begin, x.lines[0].end = d.begin, d.end
		cases[d.name] = x.xml()
	}
	// A bad date on the second line only.
	x = baseBooking()
	second := x.lines[0]
	second.id = "900002"
	second.begin = "not-a-date"
	x.lines = append(x.lines, second)
	cases["bad date second line"] = x.xml()

	for name, payload := range cases {
		_, err := juniper.ParseBooking(payload)
		if err == nil {
			t.Errorf("%s: ParseBooking returned no error", name)
			continue
		}
		for _, s := range secrets {
			if strings.Contains(err.Error(), s) {
				t.Errorf("%s: error %q contains payload content %q", name, err, s)
			}
		}
	}
}

func TestParseBaseBookingIsValid(t *testing.T) {
	// Guards the error cases above: the unmodified template must parse.
	b := mustParse(t, baseBooking().xml())
	if b.Code != "TST001" || len(b.Lines) != 1 || len(b.Lines[0].Rooms) != 1 {
		t.Fatalf("unexpected parse of template: %+v", b)
	}
}
