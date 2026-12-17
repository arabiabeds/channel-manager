package extranettest_test

import (
	"bytes"
	"compress/gzip"
	"context"
	"encoding/xml"
	"errors"
	"io"
	"net/http"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/arabiabeds/channel-manager/internal/juniper"
	"github.com/arabiabeds/channel-manager/internal/juniper/extranettest"
)

// The fake is exercised with hand-written requests in the documentation's
// format, so that it is checked independently of package juniper, and with
// the client where the two must agree.

const ns = "http://www.juniper.es/webservice/2007/"

func newFake(t *testing.T) *extranettest.Server {
	t.Helper()
	s := extranettest.New()
	t.Cleanup(s.Close)
	rooms := []extranettest.Room{{Code: 5, Name: "Double", PriceByRoom: true, MaxPaxes: 2}, {Code: 171, Name: "Triple", MaxPaxes: 3}}
	s.AddHotel(extranettest.Hotel{Code: 125, JPCode: "JP046300", Name: "Allsun & Co", Contracts: []extranettest.Contract{
		{Code: 177, Name: "Online", Currency: "USD", Active: true, SeasonFrom: "2026-01-01", SeasonTo: "2026-12-31", Rooms: rooms,
			Boards: []extranettest.Board{{Code: 2, Name: "Bed & Breakfast"}, {Code: 3, Name: "Room Only"}}},
		{Code: 178, Name: "Second", Currency: "EUR", Active: true, SeasonFrom: "2026-01-01", SeasonTo: "2026-12-31", Rooms: rooms},
		{Code: 185, Name: "Offline", Currency: "USD", Active: true, ReadOnly: true, SeasonFrom: "2026-01-01", SeasonTo: "2030-12-31", Rooms: rooms},
	}})
	s.AddHotel(extranettest.Hotel{Code: 200, JPCode: "JP000200", Name: "Other", Contracts: []extranettest.Contract{
		{Code: 300, Name: "Other", Currency: "EUR", Active: true, SeasonFrom: "2026-01-01", SeasonTo: "2026-06-30", Rooms: []extranettest.Room{{Code: 9, Name: "Single", MaxPaxes: 1}}},
	}})
	return s
}

func xmlEsc(s string) string {
	var b strings.Builder
	_ = xml.EscapeText(&b, []byte(s))
	return b.String()
}

func envelope(op, rq, body string) string {
	return `<soapenv:Envelope xmlns:soapenv="http://schemas.xmlsoap.org/soap/envelope/" xmlns="` + ns + `"><soapenv:Header/><soapenv:Body><` + op + `><` + rq +
		` Version="1.1" Language="en"><Login Email="` + xmlEsc(extranettest.Email) + `" Password="` + xmlEsc(extranettest.Password) + `"/>` + body +
		`</` + rq + `></` + op + `></soapenv:Body></soapenv:Envelope>`
}

func updateEnv(contracts string) string {
	return envelope("ExtranetHotelRatesUpdate", "HotelRatesUpdateRQ", `<Contracts>`+contracts+`</Contracts>`)
}

func ratesEnv(hotel, contract int, from, to string) string {
	return envelope("ExtranetHotelRates", "HotelRatesRQ", `<Hotels><Hotel Code="`+itoa(hotel)+`"><Contracts><Contract Code="`+itoa(contract)+
		`"/></Contracts></Hotel></Hotels><Date From="`+from+`" To="`+to+`"/><Elements Rates="false" Allotments="true" StopSales="true" Releases="true" Restrictions="true" Supplements="false" Offers="false" AdditionalInfo="false"/>`)
}

func itoa(n int) string { return strconv.Itoa(n) }

type answer struct {
	status   int
	encoding string
	body     string
}

// post sends a request; gz=false sends Accept-Encoding: identity.
func post(t *testing.T, s *extranettest.Server, action, body string, gz bool) answer {
	t.Helper()
	req, err := http.NewRequest("POST", s.URL+"/WebServiceJPDM/DataManagement.asmx", strings.NewReader(body))
	if err != nil {
		t.Fatal(err)
	}
	req.Header.Set("Content-Type", "text/xml; charset=utf-8")
	req.Header.Set("SOAPAction", `"`+action+`"`)
	if gz {
		req.Header.Set("Accept-Encoding", "gzip,deflate") // the documentation's header
	} else {
		req.Header.Set("Accept-Encoding", "identity")
	}
	resp, err := http.DefaultTransport.RoundTrip(req) // no transparent decompression
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	raw, _ := io.ReadAll(resp.Body)
	a := answer{status: resp.StatusCode, encoding: resp.Header.Get("Content-Encoding")}
	if a.encoding == "gzip" {
		zr, err := gzip.NewReader(bytes.NewReader(raw))
		if err != nil {
			t.Fatalf("gzip header but not gzip: %v", err)
		}
		raw, err = io.ReadAll(zr)
		if err != nil {
			t.Fatal(err)
		}
	}
	a.body = string(raw)
	return a
}

func errCode(t *testing.T, body string) string {
	t.Helper()
	d := xml.NewDecoder(strings.NewReader(body))
	for {
		tok, err := d.Token()
		if err != nil {
			return ""
		}
		if se, ok := tok.(xml.StartElement); ok && se.Name.Local == "Error" {
			for _, a := range se.Attr {
				if a.Name.Local == "Code" {
					return a.Value
				}
			}
		}
	}
}

func update(t *testing.T, s *extranettest.Server, contracts string) string {
	t.Helper()
	a := post(t, s, ns+"ExtranetHotelRatesUpdate", updateEnv(contracts), true)
	if a.status != 200 {
		t.Fatalf("update: HTTP %d %s", a.status, a.body)
	}
	if !strings.Contains(a.body, "ExtranetRatesUpdRS") {
		t.Fatalf("update answer without ExtranetRatesUpdRS: %s", a.body)
	}
	return errCode(t, a.body)
}

func client(s *extranettest.Server) *juniper.Extranet {
	return juniper.NewExtranet(s.URL, extranettest.Email, extranettest.Password, s.Client())
}

func dr(from, to string) []juniper.DateRange { return []juniper.DateRange{{From: from, To: to}} }

func TestFakeCompression(t *testing.T) {
	s := newFake(t)
	a := post(t, s, ns+"ExtranetHotelList", envelope("ExtranetHotelList", "HotelListRQ", ""), true)
	if a.status != 200 || a.encoding != "gzip" || !strings.Contains(a.body, `JPCode="JP046300"`) {
		t.Errorf("gzip request: %d %q %s", a.status, a.encoding, a.body)
	}
	a = post(t, s, ns+"ExtranetHotelList", envelope("ExtranetHotelList", "HotelListRQ", ""), false)
	if a.status != 200 || errCode(t, a.body) != extranettest.CodeNoCompression || !strings.Contains(a.body, "ExtranetHotelListRS") {
		t.Errorf("request without gzip: %d %s", a.status, a.body)
	}
}

func TestFakeLoginAndAction(t *testing.T) {
	s := newFake(t)
	bad := strings.Replace(envelope("ExtranetHotelList", "HotelListRQ", ""), xmlEsc(extranettest.Password), "wrong", 1)
	if a := post(t, s, ns+"ExtranetHotelList", bad, true); errCode(t, a.body) != "INVALID_USER_OR_PASSWORD" {
		t.Errorf("wrong password: %s", a.body)
	}
	// The password has XML special characters: the escaped form is accepted.
	if a := post(t, s, ns+"ExtranetHotelList", envelope("ExtranetHotelList", "HotelListRQ", ""), true); errCode(t, a.body) != "" {
		t.Errorf("right password refused: %s", a.body)
	}
	if a := post(t, s, ns+"ExtranetHotelRates", envelope("ExtranetHotelList", "HotelListRQ", ""), true); a.status != 500 || !strings.Contains(a.body, "soap:Fault") {
		t.Errorf("SOAPAction of another operation: %d %s", a.status, a.body)
	}
	if a := post(t, s, ns+"ExtranetHotelList", "not xml", true); errCode(t, a.body) == "" {
		t.Errorf("garbage accepted: %s", a.body)
	}
	if a := post(t, s, ns+"ExtranetHotelList", `<soapenv:Envelope xmlns:soapenv="http://schemas.xmlsoap.org/soap/envelope/"><soapenv:Body><Nope/></soapenv:Body></soapenv:Envelope>`, true); errCode(t, a.body) == "" {
		t.Errorf("unknown operation accepted: %s", a.body)
	}
	resp, err := http.Get(s.URL)
	if err == nil {
		resp.Body.Close()
		if resp.StatusCode != 405 {
			t.Errorf("GET: %d", resp.StatusCode)
		}
	}
}

func TestFakeHotelList(t *testing.T) {
	s := newFake(t)
	h, err := client(s).HotelList(context.Background(), 125)
	if err != nil {
		t.Fatal(err)
	}
	if h.Name != "Allsun & Co" || len(h.Contracts) != 3 || h.Contracts[2].ModificationsAllowed || !h.Contracts[0].ModificationsAllowed ||
		h.Contracts[0].Season != (juniper.DateRange{From: "2026-01-01", To: "2026-12-31"}) || len(h.Contracts[0].RoomTypes) != 2 ||
		!h.Contracts[0].RoomTypes[0].PriceByRoom || h.Contracts[0].RoomTypes[1].MaxPaxes != 3 || h.Contracts[0].Boards[0].Name != "Bed & Breakfast" {
		t.Errorf("hotel %+v", h)
	}
	if _, err := client(s).HotelList(context.Background(), 999); !errors.Is(err, juniper.ErrNeedsHuman) {
		t.Errorf("unknown hotel: %v", err)
	}
	// No filter: every hotel.
	a := post(t, s, ns+"ExtranetHotelList", envelope("ExtranetHotelList", "HotelListRQ", ""), true)
	if !strings.Contains(a.body, `Code="125"`) || !strings.Contains(a.body, `Code="200"`) {
		t.Errorf("unfiltered list: %s", a.body)
	}
	// AddHotel replaces a hotel with the same code.
	s.AddHotel(extranettest.Hotel{Code: 200, Name: "Renamed"})
	a = post(t, s, ns+"ExtranetHotelList", envelope("ExtranetHotelList", "HotelListRQ", `<Hotels><Hotel Code="200"/></Hotels>`), true)
	if !strings.Contains(a.body, "Renamed") || strings.Count(a.body, "<Hotel ") != 1 {
		t.Errorf("replaced hotel: %s", a.body)
	}
}

// Writes are read back, by the fake's Night and by ExtranetHotelRates.
func TestFakeUpdateAppliesAndReadsBack(t *testing.T) {
	s := newFake(t)
	s.SetNight(177, 5, "2026-03-02", extranettest.Night{Allotment: true, Base: 3, Used: 3})
	code := update(t, s, `<Contract Code="177">
	 <Allotments><Allotment TotalAvailable="2"><Dates><Date From="2026-03-01" To="2026-03-03"/></Dates><RoomTypes><RoomType Code="5"/></RoomTypes></Allotment></Allotments>
	 <StopSales><StopSale Action="Close"><Dates><Date From="2026-03-02" To="2026-03-02"/></Dates><RoomTypes><RoomType Code="5"/></RoomTypes></StopSale>
	            <StopSale Action="OnRequest"><Dates><Date From="2026-03-03" To="2026-03-03"/></Dates><RoomTypes><RoomType Code="5"/></RoomTypes></StopSale></StopSales>
	 <Releases><Release Days="4"><Dates><Date From="2026-03-01" To="2026-03-01"/><Date From="2026-03-03" To="2026-03-03"/></Dates><RoomTypes><RoomType Code="5"/></RoomTypes></Release></Releases>
	 <Restrictions>
	  <Restriction Type="MinimumStay"><Dates><Date From="2026-03-01" To="2026-03-02"/></Dates><LengthOfStay MinNights="3"/><RoomTypes><RoomType Code="5"/></RoomTypes><Boards><Board Code="2"/></Boards><ApplicationDays WeekDays="----X--"/></Restriction>
	  <Restriction Type="CheckinDays"><Dates><Date From="2026-03-01" To="2026-03-01"/></Dates><RoomTypes><RoomType Code="5"/></RoomTypes><ApplicationDays WeekDays="X------"/></Restriction>
	  <Restriction Type="CheckoutDays"><Dates><Date From="2026-03-03" To="2026-03-03"/></Dates><RoomTypes><RoomType Code="5"/></RoomTypes><ApplicationDays WeekDays="-----XX"/></Restriction>
	 </Restrictions></Contract>`)
	if code != "" {
		t.Fatalf("update refused: %s", code)
	}
	want := map[string]extranettest.Night{
		"2026-03-01": {Allotment: true, Base: 2, Release: 4, MinStay: 3, NoCheckin: "X------"},
		"2026-03-02": {Allotment: true, Base: 5, Used: 3, StopSale: "Close", MinStay: 3}, // TotalAvailable 2 + 3 sold
		"2026-03-03": {Allotment: true, Base: 2, StopSale: "OnRequest", Release: 4, NoCheckout: "-----XX"},
	}
	for d, w := range want {
		if n := s.Night(177, 5, d); n != w {
			t.Errorf("Night %s = %+v, want %+v", d, n, w)
		}
	}
	if n := s.Night(177, 171, "2026-03-01"); n != (extranettest.Night{}) {
		t.Errorf("room 171 touched: %+v", n)
	}
	if n := s.Night(178, 5, "2026-03-01"); n != (extranettest.Night{}) {
		t.Errorf("contract 178 touched: %+v", n)
	}

	a, err := client(s).HotelRates(context.Background(), 125, 177, "2026-02-28", "2026-03-04")
	if err != nil {
		t.Fatal(err)
	}
	for d, w := range want {
		n := a.Night(5, d)
		if !n.HasAllotment || n.Base != w.Base || n.Used != w.Used || n.Available != w.Base-w.Used || n.StopSale != w.StopSale || n.Release != w.Release {
			t.Errorf("read back %s: %+v, want %+v", d, n, w)
		}
		var types []string
		for _, r := range n.Restrictions {
			types = append(types, r.Type)
		}
		wantTypes := []string{}
		if w.MinStay > 0 {
			wantTypes = append(wantTypes, "MinimumStay")
		}
		if w.NoCheckin != "" {
			wantTypes = append(wantTypes, "CheckinDays")
		}
		if w.NoCheckout != "" {
			wantTypes = append(wantTypes, "CheckoutDays")
		}
		if strings.Join(types, ",") != strings.Join(wantTypes, ",") {
			t.Errorf("read back %s restrictions %v, want %v", d, n.Restrictions, wantTypes)
		}
	}
	if n := a.Night(5, "2026-02-28"); n.HasAllotment || n.StopSale != "" {
		t.Errorf("night before: %+v", n)
	}

	// Removing: Open, Days 0, MinNights 0, "-------".
	code = update(t, s, `<Contract Code="177">
	 <StopSales><StopSale Action="Open"><Dates><Date From="2026-03-01" To="2026-03-03"/></Dates><RoomTypes><RoomType Code="5"/></RoomTypes></StopSale></StopSales>
	 <Releases><Release Days="0"><Dates><Date From="2026-03-01" To="2026-03-03"/></Dates><RoomTypes><RoomType Code="5"/></RoomTypes></Release></Releases>
	 <Restrictions>
	  <Restriction Type="MinimumStay"><Dates><Date From="2026-03-01" To="2026-03-03"/></Dates><LengthOfStay MinNights="0"/><RoomTypes><RoomType Code="5"/></RoomTypes></Restriction>
	  <Restriction Type="CheckinDays"><Dates><Date From="2026-03-01" To="2026-03-03"/></Dates><RoomTypes><RoomType Code="5"/></RoomTypes><ApplicationDays WeekDays="-------"/></Restriction>
	  <Restriction Type="CheckoutDays"><Dates><Date From="2026-03-01" To="2026-03-03"/></Dates><RoomTypes><RoomType Code="5"/></RoomTypes><ApplicationDays WeekDays="-------"/></Restriction>
	 </Restrictions></Contract>`)
	if code != "" {
		t.Fatalf("removal refused: %s", code)
	}
	for d, w := range want {
		n := s.Night(177, 5, d)
		if n != (extranettest.Night{Allotment: true, Base: w.Base, Used: w.Used}) {
			t.Errorf("after removal %s: %+v", d, n)
		}
	}
	a, _ = client(s).HotelRates(context.Background(), 125, 177, "2026-03-01", "2026-03-03")
	if len(a.StopSales)+len(a.Releases)+len(a.Restrictions) != 0 {
		t.Errorf("removed entries still read: %+v", a)
	}
}

// A missing RoomTypes means every room (documentation), and BaseAllotment / FreeSales work.
func TestFakeUpdateEveryRoomAndOtherAllotmentTypes(t *testing.T) {
	s := newFake(t)
	s.SetNight(177, 171, "2026-04-01", extranettest.Night{Allotment: true, Base: 4, Used: 2})
	if c := update(t, s, `<Contract Code="177"><StopSales><StopSale Action="Close"><Dates><Date From="2026-04-01" To="2026-04-01"/></Dates></StopSale></StopSales></Contract>`); c != "" {
		t.Fatal(c)
	}
	if s.Night(177, 5, "2026-04-01").StopSale != "Close" || s.Night(177, 171, "2026-04-01").StopSale != "Close" {
		t.Error("stop sale without RoomTypes did not close every room")
	}
	if c := update(t, s, `<Contract Code="177"><Allotments><Allotment BaseAllotment="6"><Dates><Date From="2026-04-01" To="2026-04-01"/></Dates><RoomTypes><RoomType Code="171"/></RoomTypes></Allotment></Allotments></Contract>`); c != "" {
		t.Fatal(c)
	}
	if n := s.Night(177, 171, "2026-04-01"); n.Base != 6 || n.Used != 2 {
		t.Errorf("BaseAllotment: %+v", n)
	}
	if c := update(t, s, `<Contract Code="177"><Allotments><Allotment BaseAllotment="1"><Dates><Date From="2026-04-01" To="2026-04-01"/></Dates><RoomTypes><RoomType Code="171"/></RoomTypes></Allotment></Allotments></Contract>`); c == "" {
		t.Error("BaseAllotment below sold accepted (documentation: it cannot be lower than the sold allotment)")
	}
	if c := update(t, s, `<Contract Code="177"><Allotments><Allotment TotalAvailable="1" FreeSales="true"><Dates><Date From="2026-04-01" To="2026-04-01"/></Dates><RoomTypes><RoomType Code="171"/></RoomTypes></Allotment></Allotments></Contract>`); c == "" {
		t.Error("TotalAvailable with FreeSales accepted (documentation: cannot be sent along)")
	}
	if c := update(t, s, `<Contract Code="177"><Allotments><Allotment TotalAvailable="-1"><Dates><Date From="2026-04-01" To="2026-04-01"/></Dates><RoomTypes><RoomType Code="171"/></RoomTypes></Allotment></Allotments></Contract>`); c == "" {
		t.Error("negative TotalAvailable accepted")
	}
	if c := update(t, s, `<Contract Code="177"><Allotments><Allotment FreeSales="true"><Dates><Date From="2026-04-01" To="2026-04-01"/></Dates><RoomTypes><RoomType Code="171"/></RoomTypes></Allotment></Allotments></Contract>`); c != "" {
		t.Fatal(c)
	}
	if n := s.Night(177, 171, "2026-04-01"); !n.FreeSales || n.Base != 6 {
		t.Errorf("FreeSales: %+v", n)
	}
}

// One invalid item anywhere in a request changes nothing.
func TestFakeUpdateIsAtomic(t *testing.T) {
	good := `<Allotments><Allotment TotalAvailable="7"><Dates><Date From="2026-05-01" To="2026-05-02"/></Dates><RoomTypes><RoomType Code="5"/></RoomTypes></Allotment></Allotments>` +
		`<StopSales><StopSale Action="Close"><Dates><Date From="2026-05-01" To="2026-05-01"/></Dates><RoomTypes><RoomType Code="171"/></RoomTypes></StopSale></StopSales>`
	for name, c := range map[string]struct{ body, code string }{
		"unknown room in the last item":  {good + `<Releases><Release Days="2"><Dates><Date From="2026-05-01" To="2026-05-01"/></Dates><RoomTypes><RoomType Code="5"/><RoomType Code="999"/></RoomTypes></Release></Releases>`, extranettest.CodeUnknownCode},
		"out of season in the last item": {good + `<Restrictions><Restriction Type="MinimumStay"><Dates><Date From="2026-12-31" To="2027-01-01"/></Dates><LengthOfStay MinNights="2"/><RoomTypes><RoomType Code="5"/></RoomTypes></Restriction></Restrictions>`, extranettest.CodeOutsideSeason},
		"unknown board":                  {good + `<Restrictions><Restriction Type="MinimumStay"><Dates><Date From="2026-05-01" To="2026-05-01"/></Dates><LengthOfStay MinNights="2"/><RoomTypes><RoomType Code="5"/></RoomTypes><Boards><Board Code="9"/></Boards></Restriction></Restrictions>`, extranettest.CodeUnknownCode},
		"bad action":                     {good + `<StopSales><StopSale Action="close"><Dates><Date From="2026-05-01" To="2026-05-01"/></Dates><RoomTypes><RoomType Code="5"/></RoomTypes></StopSale></StopSales>`, extranettest.CodeInvalid},
		"bad week days":                  {good + `<Restrictions><Restriction Type="CheckinDays"><Dates><Date From="2026-05-01" To="2026-05-01"/></Dates><RoomTypes><RoomType Code="5"/></RoomTypes><ApplicationDays WeekDays="XX"/></Restriction></Restrictions>`, extranettest.CodeInvalid},
		"MinimumStay without nights":     {good + `<Restrictions><Restriction Type="MinimumStay"><Dates><Date From="2026-05-01" To="2026-05-01"/></Dates><RoomTypes><RoomType Code="5"/></RoomTypes></Restriction></Restrictions>`, extranettest.CodeInvalid},
		"negative release":               {good + `<Releases><Release Days="-1"><Dates><Date From="2026-05-01" To="2026-05-01"/></Dates><RoomTypes><RoomType Code="5"/></RoomTypes></Release></Releases>`, extranettest.CodeInvalid},
		"from after to":                  {good + `<Releases><Release Days="1"><Dates><Date From="2026-05-02" To="2026-05-01"/></Dates><RoomTypes><RoomType Code="5"/></RoomTypes></Release></Releases>`, extranettest.CodeInvalid},
		"bad date":                       {good + `<Releases><Release Days="1"><Dates><Date From="2026-5-1" To="2026-05-01"/></Dates><RoomTypes><RoomType Code="5"/></RoomTypes></Release></Releases>`, extranettest.CodeInvalid},
		"no dates":                       {good + `<Releases><Release Days="1"><RoomTypes><RoomType Code="5"/></RoomTypes></Release></Releases>`, extranettest.CodeInvalid},
		"rates are not modelled":         {good + `<Rates><Rate Type="Fixed"/></Rates>`, extranettest.CodeInvalid},
	} {
		s := newFake(t)
		s.SetNight(177, 5, "2026-05-01", extranettest.Night{Allotment: true, Base: 1, Used: 1})
		before := []extranettest.Night{s.Night(177, 5, "2026-05-01"), s.Night(177, 5, "2026-05-02"), s.Night(177, 171, "2026-05-01")}
		got := update(t, s, `<Contract Code="177">`+c.body+`</Contract>`)
		if got != c.code {
			t.Errorf("%s: code %q, want %q", name, got, c.code)
		}
		after := []extranettest.Night{s.Night(177, 5, "2026-05-01"), s.Night(177, 5, "2026-05-02"), s.Night(177, 171, "2026-05-01")}
		for i := range before {
			if before[i] != after[i] {
				t.Errorf("%s: night %d changed by a refused update: %+v -> %+v", name, i, before[i], after[i])
			}
		}
	}
}

func TestFakeUpdateContractRules(t *testing.T) {
	s := newFake(t)
	two := `<Contract Code="177"><Releases><Release Days="1"><Dates><Date From="2026-05-01" To="2026-05-01"/></Dates><RoomTypes><RoomType Code="5"/></RoomTypes></Release></Releases></Contract>` +
		`<Contract Code="178"><Releases><Release Days="1"><Dates><Date From="2026-05-01" To="2026-05-01"/></Dates><RoomTypes><RoomType Code="5"/></RoomTypes></Release></Releases></Contract>`
	if c := update(t, s, two); c != "JP_ITEMS_MAX" {
		t.Errorf("two contracts: %q", c)
	}
	if s.Night(177, 5, "2026-05-01").Release != 0 || s.Night(178, 5, "2026-05-01").Release != 0 {
		t.Error("a JP_ITEMS_MAX request changed something")
	}
	if c := update(t, s, ""); c == "" {
		t.Errorf("no contract accepted")
	}
	if c := update(t, s, `<Contract Code="185"><Releases><Release Days="1"><Dates><Date From="2026-05-01" To="2026-05-01"/></Dates><RoomTypes><RoomType Code="5"/></RoomTypes></Release></Releases></Contract>`); c != extranettest.CodeUnknownCode {
		t.Errorf("read-only contract: %q", c)
	}
	if c := update(t, s, `<Contract Code="999"><Releases><Release Days="1"><Dates><Date From="2026-05-01" To="2026-05-01"/></Dates><RoomTypes><RoomType Code="5"/></RoomTypes></Release></Releases></Contract>`); c != extranettest.CodeUnknownCode {
		t.Errorf("unknown contract: %q", c)
	}
	// Season edges are inside; a day before or after is outside.
	if c := update(t, s, `<Contract Code="300"><Releases><Release Days="1"><Dates><Date From="2026-01-01" To="2026-06-30"/></Dates><RoomTypes><RoomType Code="9"/></RoomTypes></Release></Releases></Contract>`); c != "" {
		t.Errorf("whole season refused: %q", c)
	}
	for _, d := range [][2]string{{"2025-12-31", "2026-01-01"}, {"2026-06-30", "2026-07-01"}, {"2027-01-01", "2027-01-01"}} {
		if c := update(t, s, `<Contract Code="300"><Releases><Release Days="2"><Dates><Date From="`+d[0]+`" To="`+d[1]+`"/></Dates><RoomTypes><RoomType Code="9"/></RoomTypes></Release></Releases></Contract>`); c != extranettest.CodeOutsideSeason {
			t.Errorf("%v: %q, want %s", d, c, extranettest.CodeOutsideSeason)
		}
	}
	if s.Night(300, 9, "2026-06-30").Release != 1 {
		t.Error("refused out-of-season updates changed the in-season part")
	}
}

// The documentation: an offline (read-only) contract can neither be updated
// nor have its rates retrieved.
func TestFakeRatesOfReadOnlyContractRefused(t *testing.T) {
	s := newFake(t)
	a := post(t, s, ns+"ExtranetHotelRates", ratesEnv(125, 185, "2026-03-01", "2026-03-02"), true)
	if errCode(t, a.body) == "" {
		t.Errorf("rates of read-only contract 185 answered without an error (documentation, FAQ: \"you will not be able to send updates for (nor retrieve rates from)\"):\n%s", a.body)
	}
}

func TestFakeRatesRequestChecks(t *testing.T) {
	s := newFake(t)
	for name, c := range map[string]struct {
		env, code string
	}{
		"unknown hotel":    {ratesEnv(999, 177, "2026-03-01", "2026-03-01"), extranettest.CodeUnknownCode},
		"unknown contract": {ratesEnv(125, 999, "2026-03-01", "2026-03-01"), extranettest.CodeUnknownCode},
		"from after to":    {ratesEnv(125, 177, "2026-03-02", "2026-03-01"), extranettest.CodeInvalid},
		"bad date":         {ratesEnv(125, 177, "2026-3-1", "2026-03-01"), extranettest.CodeInvalid},
	} {
		if got := errCode(t, post(t, s, ns+"ExtranetHotelRates", c.env, true).body); got != c.code {
			t.Errorf("%s: %q, want %q", name, got, c.code)
		}
	}
	// Elements switches sections off.
	s.SetNight(177, 5, "2026-03-01", extranettest.Night{Allotment: true, Base: 2, StopSale: "Close", Release: 1, MinStay: 2})
	env := strings.Replace(ratesEnv(125, 177, "2026-03-01", "2026-03-01"), `Allotments="true" StopSales="true"`, `Allotments="false" StopSales="true"`, 1)
	body := post(t, s, ns+"ExtranetHotelRates", env, true).body
	if strings.Contains(body, "<Allotments>") || !strings.Contains(body, "<StopSales>") || !strings.Contains(body, "<Releases>") || !strings.Contains(body, "<Restrictions>") {
		t.Errorf("Elements Allotments=false: %s", body)
	}
}

// Ranges in the answer: consecutive equal nights are merged, clipped to the
// window and the season.
func TestFakeRatesRanges(t *testing.T) {
	s := newFake(t)
	for _, d := range []string{"2026-06-28", "2026-06-29", "2026-06-30"} {
		s.SetNight(300, 9, d, extranettest.Night{Allotment: true, Base: 3})
	}
	s.SetNight(300, 9, "2026-06-27", extranettest.Night{Allotment: true, Base: 4})
	a, err := client(s).HotelRates(context.Background(), 200, 300, "2026-06-01", "2026-07-15")
	if err != nil {
		t.Fatal(err)
	}
	if len(a.Allotments) != 2 || a.Allotments[1].Dates[0] != (juniper.DateRange{From: "2026-06-28", To: "2026-06-30"}) || a.Allotments[0].Base != 4 {
		t.Errorf("allotments %+v", a.Allotments)
	}
	a, err = client(s).HotelRates(context.Background(), 200, 300, "2026-06-29", "2026-06-29")
	if err != nil || len(a.Allotments) != 1 || a.Allotments[0].Dates[0] != (juniper.DateRange{From: "2026-06-29", To: "2026-06-29"}) {
		t.Errorf("window clip: %+v %v", a.Allotments, err)
	}
}

func TestFakeFailNext(t *testing.T) {
	s := newFake(t)
	ex := client(s)
	ct := mustContract(t, ex, 177)
	u := juniper.ExtranetUpdate{Releases: []juniper.Release{{Days: 5, RoomTypes: []int{5}, Dates: dr("2026-05-01", "2026-05-01")}}}

	// Op-specific: a list request is not affected.
	s.FailNext("ExtranetHotelRatesUpdate", "PARALLEL_UPDATE", "Parallel update not allowed.")
	if _, err := ex.HotelList(context.Background(), 125); err != nil {
		t.Errorf("list consumed an update hook: %v", err)
	}
	_, err := ex.UpdateContract(context.Background(), ct, u)
	if !errors.Is(err, juniper.ErrRetry) {
		t.Errorf("FailNext PARALLEL_UPDATE: %v", err)
	}
	if s.Night(177, 5, "2026-05-01").Release != 0 {
		t.Error("an update answered by FailNext was applied (documented: unprocessed)")
	}
	// Consumed once.
	if _, err := ex.UpdateContract(context.Background(), ct, u); err != nil || s.Night(177, 5, "2026-05-01").Release != 5 {
		t.Errorf("after the hook: %v", err)
	}
	// "" = any op; hooks are used in order.
	s.FailNext("", "IP_NOT_REGISTERED", "ip")
	s.FailNext("", "JP_X", "second")
	if _, err := ex.HotelList(context.Background(), 125); !errors.Is(err, juniper.ErrNeedsHuman) {
		t.Errorf("first hook: %v", err)
	}
	if _, err := ex.HotelRates(context.Background(), 125, 177, "2026-05-01", "2026-05-01"); !errors.Is(err, juniper.ErrRejected) {
		t.Errorf("second hook: %v", err)
	}
	if _, err := ex.HotelList(context.Background(), 125); err != nil {
		t.Errorf("hooks not consumed: %v", err)
	}
}

func TestFakeFailNextHTTP(t *testing.T) {
	s := newFake(t)
	ex := client(s)
	ct := mustContract(t, ex, 177)
	s.FailNextHTTP("ExtranetHotelRatesUpdate", 503, "Service Unavailable")
	_, err := ex.UpdateContract(context.Background(), ct, juniper.ExtranetUpdate{
		StopSales: []juniper.StopSaleRange{{Action: "Close", RoomTypes: []int{5}, Dates: dr("2026-05-01", "2026-05-01")}}})
	var je *juniper.Error
	if !errors.As(err, &je) || je.Status != 503 || !errors.Is(err, juniper.ErrRetry) {
		t.Errorf("FailNextHTTP 503: %v", err)
	}
	if s.Night(177, 5, "2026-05-01").StopSale != "" {
		t.Error("an update answered by FailNextHTTP was applied")
	}
	a := post(t, s, ns+"ExtranetHotelList", envelope("ExtranetHotelList", "HotelListRQ", ""), true)
	if a.status != 200 {
		t.Errorf("hook not consumed: %d", a.status)
	}
	s.FailNextHTTP("", 404, "Not Found")
	if a := post(t, s, ns+"ExtranetHotelList", envelope("ExtranetHotelList", "HotelListRQ", ""), true); a.status != 404 || a.body != "Not Found" {
		t.Errorf("FailNextHTTP any: %d %q", a.status, a.body)
	}
}

func mustContract(t *testing.T, ex *juniper.Extranet, code int) juniper.Contract {
	t.Helper()
	h, err := ex.HotelList(context.Background(), 125)
	if err != nil {
		t.Fatal(err)
	}
	for _, c := range h.Contracts {
		if c.Code == code {
			return c
		}
	}
	t.Fatalf("no contract %d", code)
	return juniper.Contract{}
}

// waitRunning polls until n update requests have been received.
func waitUpdates(t *testing.T, s *extranettest.Server, n int) {
	t.Helper()
	deadline := time.Now().Add(5 * time.Second)
	for time.Now().Before(deadline) {
		c := 0
		for _, r := range s.Requests() {
			if r.Op == "ExtranetHotelRatesUpdate" {
				c++
			}
		}
		if c >= n {
			return
		}
		time.Sleep(5 * time.Millisecond)
	}
	t.Fatalf("fewer than %d updates received", n)
}

// No parallel update of one contract; parallel updates of different contracts are fine.
func TestFakeParallelUpdates(t *testing.T) {
	s := newFake(t)
	ex := client(s)
	c177, c178 := mustContract(t, ex, 177), mustContract(t, ex, 178)
	u := func(days int) juniper.ExtranetUpdate {
		return juniper.ExtranetUpdate{Releases: []juniper.Release{{Days: days, RoomTypes: []int{5}, Dates: dr("2026-05-01", "2026-05-01")}}}
	}
	release := s.HoldUpdates()
	var wg sync.WaitGroup
	errs := make([]error, 2)
	wg.Add(2)
	go func() { defer wg.Done(); _, errs[0] = ex.UpdateContract(context.Background(), c177, u(1)) }()
	waitUpdates(t, s, 1)
	go func() { defer wg.Done(); _, errs[1] = ex.UpdateContract(context.Background(), c178, u(2)) }()
	waitUpdates(t, s, 2)

	// A second update of 177 while the first is held.
	_, err := ex.UpdateContract(context.Background(), c177, u(3))
	var je *juniper.Error
	if !errors.As(err, &je) || je.Code != "PARALLEL_UPDATE" || !errors.Is(err, juniper.ErrRetry) {
		t.Errorf("parallel update of 177: %v", err)
	}
	release()
	release() // idempotent
	wg.Wait()
	if errs[0] != nil || errs[1] != nil {
		t.Errorf("held updates: %v / %v", errs[0], errs[1])
	}
	if s.Night(177, 5, "2026-05-01").Release != 1 || s.Night(178, 5, "2026-05-01").Release != 2 {
		t.Errorf("held updates not applied: %+v %+v", s.Night(177, 5, "2026-05-01"), s.Night(178, 5, "2026-05-01"))
	}
	// After the hold, updates run normally and the refused one changed nothing.
	if _, err := ex.UpdateContract(context.Background(), c177, u(4)); err != nil || s.Night(177, 5, "2026-05-01").Release != 4 {
		t.Errorf("after release: %v", err)
	}
}

// Reads are not held and are not refused while an update of the contract runs.
func TestFakeHoldDoesNotBlockReads(t *testing.T) {
	s := newFake(t)
	ex := client(s)
	c177 := mustContract(t, ex, 177)
	release := s.HoldUpdates()
	defer release()
	done := make(chan error, 1)
	go func() {
		_, err := ex.UpdateContract(context.Background(), c177, juniper.ExtranetUpdate{
			StopSales: []juniper.StopSaleRange{{Action: "Close", RoomTypes: []int{5}, Dates: dr("2026-05-01", "2026-05-01")}}})
		done <- err
	}()
	waitUpdates(t, s, 1)
	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
	defer cancel()
	if _, err := ex.HotelRates(ctx, 125, 177, "2026-05-01", "2026-05-01"); err != nil {
		t.Errorf("read during a held update: %v", err)
	}
	if s.Night(177, 5, "2026-05-01").StopSale != "" {
		t.Error("held update applied before release")
	}
	release()
	if err := <-done; err != nil || s.Night(177, 5, "2026-05-01").StopSale != "Close" {
		t.Errorf("released update: %v", err)
	}
}

// A held update whose caller gives up frees the contract.
func TestFakeHoldCallerGivesUp(t *testing.T) {
	s := newFake(t)
	ex := client(s)
	c177 := mustContract(t, ex, 177)
	release := s.HoldUpdates()
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan error, 1)
	go func() {
		_, err := ex.UpdateContract(ctx, c177, juniper.ExtranetUpdate{
			StopSales: []juniper.StopSaleRange{{Action: "Close", RoomTypes: []int{5}, Dates: dr("2026-05-01", "2026-05-01")}}})
		done <- err
	}()
	waitUpdates(t, s, 1)
	cancel()
	if err := <-done; !errors.Is(err, context.Canceled) {
		t.Errorf("cancelled update: %v", err)
	}
	release()
	deadline := time.Now().Add(2 * time.Second)
	var err error
	for time.Now().Before(deadline) {
		_, err = ex.UpdateContract(context.Background(), c177, juniper.ExtranetUpdate{
			Releases: []juniper.Release{{Days: 1, RoomTypes: []int{5}, Dates: dr("2026-05-01", "2026-05-01")}}})
		if err == nil {
			break
		}
		time.Sleep(10 * time.Millisecond)
	}
	if err != nil {
		t.Errorf("contract still busy after the caller gave up: %v", err)
	}
}

// Many goroutines on different contracts and reads at once (run with -race).
func TestFakeConcurrentUse(t *testing.T) {
	s := newFake(t)
	ex := client(s)
	cts := []juniper.Contract{mustContract(t, ex, 177), mustContract(t, ex, 178)}
	var wg sync.WaitGroup
	for i := 0; i < 2; i++ {
		ct := cts[i]
		wg.Add(1)
		go func() {
			defer wg.Done()
			for d := 1; d <= 20; d++ {
				day := "2026-07-" + map[bool]string{true: "0", false: ""}[d < 10] + itoa(d)
				if _, err := ex.UpdateContract(context.Background(), ct, juniper.ExtranetUpdate{
					Allotments: []juniper.AllotmentUpdate{{RoomTypes: []int{5, 171}, Dates: dr(day, day), Available: d}}}); err != nil {
					t.Errorf("contract %d day %s: %v", ct.Code, day, err)
				}
			}
		}()
		wg.Add(1)
		go func() {
			defer wg.Done()
			for j := 0; j < 20; j++ {
				if _, err := ex.HotelRates(context.Background(), 125, ct.Code, "2026-07-01", "2026-07-31"); err != nil {
					t.Errorf("read: %v", err)
				}
				_ = s.Requests()
				_ = s.Night(ct.Code, 5, "2026-07-01")
			}
		}()
	}
	wg.Wait()
	for _, ct := range cts {
		if n := s.Night(ct.Code, 171, "2026-07-20"); n.Base != 20 {
			t.Errorf("contract %d: %+v", ct.Code, n)
		}
	}
}

// Requests records what was received, including the Accept-Encoding and the SOAPAction.
func TestFakeRequestsRecorded(t *testing.T) {
	s := newFake(t)
	_, _ = client(s).HotelList(context.Background(), 125)
	r := s.Requests()
	if len(r) != 1 || r[0].Op != "ExtranetHotelList" || !strings.Contains(r[0].AcceptEncoding, "gzip") ||
		strings.Trim(r[0].SOAPAction, `"`) != ns+"ExtranetHotelList" || !bytes.Contains(r[0].Body, []byte("HotelListRQ")) {
		t.Errorf("requests %+v", r)
	}
	r[0].Op = "changed"
	if s.Requests()[0].Op != "ExtranetHotelList" {
		t.Error("Requests returns the fake's own slice")
	}
}
