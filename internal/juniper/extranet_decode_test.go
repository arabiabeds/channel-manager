package juniper_test

import (
	"context"
	"errors"
	"reflect"
	"strings"
	"testing"

	"github.com/arabiabeds/channel-manager/internal/juniper"
)

// The documentation's ExtranetHotelList example decodes field by field.
func TestExtranetDecodeHotelListDocumentationExample(t *testing.T) {
	srv := newScripted(t, docResponses(t))
	ex := juniper.NewExtranet(srv.URL, testEmail, plainPassword, srv.Client())
	h, err := ex.HotelList(context.Background(), 125)
	if err != nil {
		t.Fatal(err)
	}
	if h.Code != 125 || h.JPCode != "JP046300" || h.Name != "APARTAMENTOS ALLSUN PIL-LARI PLAYA" || h.ExternalCode != "" {
		t.Errorf("hotel %+v", h)
	}
	if len(h.Contracts) != 1 {
		t.Fatalf("contracts %+v", h.Contracts)
	}
	c := h.Contracts[0]
	if c.Code != 177 || c.Name != "General extranet contract" || !c.Active || !c.RecommendedPrices || c.DirectPayment ||
		c.Currency != "USD" || !c.ModificationsAllowed || c.Season != (juniper.DateRange{From: "2016-03-07", To: "2020-12-31"}) ||
		c.AllowModificationsTo != "2022-04-25" {
		t.Errorf("contract %+v", c)
	}
	wantRooms := []juniper.RoomType{
		{Code: 5, Name: "Double", PriceByRoom: true, MaxPaxes: 2, MaxChildOrder: 1, Occupancies: []juniper.Occupancy{{2, 2, 0, 0}, {1, 1, 1, 1}}},
		{Code: 171, Name: "Triple [PER|ADI]", AdditionalFrom: 2, MaxPaxes: 3, MaxAdultAdditionalOrder: 2, MaxChildOrder: 1, Occupancies: []juniper.Occupancy{{2, 3, 0, 1}}},
		{Code: 206, Name: "Triple [PER]", MaxPaxes: 3, MaxChildOrder: 1, Occupancies: []juniper.Occupancy{{2, 3, 0, 1}}},
		{Code: 207, Name: "Triple [ROO]", PriceByRoom: true, MaxPaxes: 3, MaxChildOrder: 1, Occupancies: []juniper.Occupancy{{2, 3, 0, 1}}},
		{Code: 208, Name: "Triple [ROO|ADI]", PriceByRoom: true, AdditionalFrom: 3, MaxPaxes: 3, MaxAdultAdditionalOrder: 1, MaxChildOrder: 1, Occupancies: []juniper.Occupancy{{2, 3, 0, 1}}},
		{Code: 209, Name: "Bigger Room (Pricing Testing)", PriceByRoom: true, AdditionalFrom: 3, MaxPaxes: 15, MaxAdultAdditionalOrder: 2, MaxChildOrder: 2, Occupancies: []juniper.Occupancy{{1, 10, 0, 10}}},
	}
	if !reflect.DeepEqual(c.RoomTypes, wantRooms) {
		t.Errorf("rooms\n got %+v\nwant %+v", c.RoomTypes, wantRooms)
	}
	wantBoards := []juniper.Board{{1, "Half Board"}, {2, "Bed & Breakfast"}, {3, "Room Only"}, {5, "All Inclusive"}}
	if !reflect.DeepEqual(c.Boards, wantBoards) {
		t.Errorf("boards %+v", c.Boards)
	}
}

// Several hotels (a filter Juniper ignored), several contracts, the FAQ's
// offline contract, a contract without ModificationsAllowed, odd spacing and
// missing optional attributes.
func TestExtranetDecodeHotelListSeveralContracts(t *testing.T) {
	inner := `<Hotels>
	 <Hotel Code = "124" JPCode = "JP000001"><Name>Other</Name><Contracts><Contract Code = "1" Active = "true" RecommendedPrices = "false" DirectPayment = "false" Currency = "EUR"><Name>x</Name><Season From = "2020-01-01" To = "2020-12-31"/></Contract></Contracts></Hotel>
	 <Hotel Code = "125" JPCode = "JP046300" ExternalCode = "EXT-9">
	  <Name>  Spaced Name  </Name>
	  <Contracts>
	   <Contract Code = "185" Active = "true" RecommendedPrices = "false" DirectPayment = "false" ExternalCode = "" Currency = "USD" ModificationsAllowed = "false">
	    <Name>General supplier contracto</Name>
	    <Season From = "2020-01-29" To = "2030-12-31"/>
	    <ChildrenAges FirstRangeFrom = "2" FirstRangeTo = "7" SecondRangeTo = "17"/>
	    <AllowModificationsTo>2028-04-08</AllowModificationsTo>
	    <RoomTypes><RoomType Code = "7" PriceByRoom = "true"><Name>Single</Name></RoomType></RoomTypes>
	   </Contract>
	   <Contract Code = "177" Active = "false" RecommendedPrices = "true" DirectPayment = "true" ExternalCode = "C-177" Currency = "USD">
	    <Name>General extranet contract</Name>
	    <Season From = "2016-03-07" To = "2026-12-31"/>
	    <RoomTypes>
	     <RoomType Code = "5" PriceByRoom = "true" ExternalCode = "DBL"><Name>Double</Name><Occupancies><Occupancy MinAdults = "1" MaxAdults = "2" MinChildren = "0" MaxChildren = "1"/></Occupancies></RoomType>
	    </RoomTypes>
	    <BoardTypes><BoardType Code = "3"><Name>Room Only</Name></BoardType></BoardTypes>
	   </Contract>
	  </Contracts>
	 </Hotel>
	</Hotels>`
	srv := newScripted(t, map[string]reply{actList: {body: listRS(inner)}})
	ex := juniper.NewExtranet(srv.URL, testEmail, plainPassword, srv.Client())
	h, err := ex.HotelList(context.Background(), 125)
	if err != nil {
		t.Fatal(err)
	}
	if h.Code != 125 || h.ExternalCode != "EXT-9" || h.Name != "Spaced Name" || len(h.Contracts) != 2 {
		t.Fatalf("hotel %+v", h)
	}
	off, on := h.Contracts[0], h.Contracts[1]
	if off.Code != 185 || off.ModificationsAllowed || off.AllowModificationsTo != "2028-04-08" || len(off.RoomTypes) != 1 || off.RoomTypes[0].MaxPaxes != 0 || len(off.Boards) != 0 {
		t.Errorf("offline contract %+v", off)
	}
	if on.Code != 177 || !on.ModificationsAllowed || on.Active || !on.DirectPayment || on.ExternalCode != "C-177" || on.AllowModificationsTo != "" ||
		on.RoomTypes[0].ExternalCode != "DBL" || on.RoomTypes[0].Occupancies[0] != (juniper.Occupancy{1, 2, 0, 1}) || on.Boards[0] != (juniper.Board{3, "Room Only"}) {
		t.Errorf("online contract %+v", on)
	}

	// A hotel the account does not see is a mapping problem (needs a person).
	_, err = ex.HotelList(context.Background(), 999)
	if kindOf(err) != juniper.KindMapping || !errors.Is(err, juniper.ErrNeedsHuman) {
		t.Errorf("unknown hotel: %v", err)
	}
	// An empty list too.
	srv2 := newScripted(t, map[string]reply{actList: {body: listRS(`<Hotels/>`)}})
	_, err = juniper.NewExtranet(srv2.URL, testEmail, plainPassword, srv2.Client()).HotelList(context.Background(), 125)
	if kindOf(err) != juniper.KindMapping {
		t.Errorf("empty list: %v", err)
	}
}

// The documentation's ExtranetHotelRates example (attributes written Code = "177").
func TestExtranetDecodeHotelRatesDocumentationExample(t *testing.T) {
	srv := newScripted(t, docResponses(t))
	ex := juniper.NewExtranet(srv.URL, testEmail, plainPassword, srv.Client())
	a, err := ex.HotelRates(context.Background(), 125, 177, "2019-10-10", "2019-10-10")
	if err != nil {
		t.Fatal(err)
	}
	if a.HotelCode != 125 || a.ContractCode != 177 || a.Currency != "USD" {
		t.Errorf("ari %+v", a)
	}
	d := []juniper.DateRange{{From: "2019-10-10", To: "2019-10-10"}}
	wantAllot := []juniper.Allotment{
		{RoomTypes: []int{171}, Dates: d, Base: 10, Available: 10},
		{RoomTypes: []int{184}, Dates: d, Base: 15, Available: 15},
	}
	if !reflect.DeepEqual(a.Allotments, wantAllot) {
		t.Errorf("allotments %+v", a.Allotments)
	}
	if !reflect.DeepEqual(a.StopSales, []juniper.StopSaleRange{{Action: "Close", RoomTypes: []int{184}, Dates: d}}) {
		t.Errorf("stop sales %+v", a.StopSales)
	}
	if !reflect.DeepEqual(a.Releases, []juniper.Release{{Days: 1, RoomTypes: []int{171}, Dates: d}}) {
		t.Errorf("releases %+v", a.Releases)
	}
	// Supplements and offers carry their own LengthOfStay, Boards and RoomTypes: they must not leak into restrictions.
	wantR := []juniper.Restriction{{Type: "MinimumStay", MinNights: 3, WeekDays: "----X--", RoomTypes: []int{171}, Boards: []int{2}, Dates: d}}
	if !reflect.DeepEqual(a.Restrictions, wantR) {
		t.Errorf("restrictions %+v", a.Restrictions)
	}
	n := a.Night(184, "2019-10-10")
	if !n.HasAllotment || n.Available != 15 || n.StopSale != "Close" || n.Release != 0 || len(n.Restrictions) != 0 {
		t.Errorf("night 184 %+v", n)
	}
	if n := a.Night(171, "2019-10-11"); n.HasAllotment || n.StopSale != "" || n.Release != 0 || n.Restrictions != nil {
		t.Errorf("night outside every range %+v", n)
	}
	if n := a.Night(5, "2019-10-10"); n.HasAllotment || n.StopSale != "" {
		t.Errorf("night of a room without entries %+v", n)
	}
}

func ratesBody(contracts string) string {
	return ratesRS(`<Hotels><Hotel Code = "125"><Contracts>` + contracts + `</Contracts></Hotel></Hotels>`)
}

// Per-night state from ranges: overlaps, range edges, a range partly outside
// the requested window, entries without RoomTypes (every room), several dates
// per entry, several rooms per entry, another contract in the same answer.
func TestExtranetDecodeNightsFromRanges(t *testing.T) {
	body := ratesBody(`
	<Contract Code = "176" Currency = "EUR"><Allotments><Allotment BaseAllotment = "99" TotalAvailable = "99"><Dates><Date From = "2026-03-01" To = "2026-03-31"/></Dates><RoomTypes><RoomType Code = "5"/></RoomTypes></Allotment></Allotments></Contract>
	<Contract Code = "177" Currency = "USD">
	 <Allotments>
	  <Allotment BaseAllotment = "10" NormalUsed = "2" ExtraAllotment = "1" TotalAvailable = "9" FreeSales = "false">
	   <Dates><Date From = "2026-02-25" To = "2026-03-03"/><Date From = "2026-03-10" To = "2026-03-10"/></Dates>
	   <RoomTypes><RoomType Code = "5"/><RoomType Code = "171"/></RoomTypes>
	  </Allotment>
	  <Allotment BaseAllotment = "4" TotalAvailable = "4">
	   <Dates><Date From = "2026-03-03" To = "2026-03-04"/></Dates>
	   <RoomTypes><RoomType Code = "5"/></RoomTypes>
	  </Allotment>
	  <Allotment FreeSales = "true">
	   <Dates><Date From = "2026-03-20" To = "2026-03-20"/></Dates>
	  </Allotment>
	 </Allotments>
	 <StopSales>
	  <StopSale Action = "Close"><Dates><Date From = "2026-03-02" To = "2026-03-05"/></Dates></StopSale>
	  <StopSale Action = "OnRequest"><Dates><Date From = "2026-03-05" To = "2026-03-06"/></Dates><RoomTypes><RoomType Code = "171"/></RoomTypes></StopSale>
	 </StopSales>
	 <Releases>
	  <Release Days = "2"><Dates><Date From = "2026-03-01" To = "2026-03-01"/></Dates><RoomTypes><RoomType Code = "5"/></RoomTypes></Release>
	 </Releases>
	 <Restrictions>
	  <Restriction Type = "CheckinDays"><Dates><Date From = "2026-03-01" To = "2026-03-07"/></Dates><RoomTypes><RoomType Code = "5"/></RoomTypes><ApplicationDays WeekDays = "X------"/></Restriction>
	  <Restriction Type = "MinimumStay"><Dates><Date From = "2026-03-07" To = "2026-03-09"/></Dates><LengthOfStay MinNights = "2"/></Restriction>
	  <Restriction Type = "CheckoutDays"><Dates><Date From = "2026-03-07" To = "2026-03-07"/></Dates><RoomTypes><RoomType Code = "171"/></RoomTypes><Boards><Board Code = "1"/><Board Code = "3"/></Boards><ApplicationDays WeekDays = "-----XX"/></Restriction>
	 </Restrictions>
	</Contract>`)
	srv := newScripted(t, map[string]reply{actRates: {body: body}})
	ex := juniper.NewExtranet(srv.URL, testEmail, plainPassword, srv.Client())
	a, err := ex.HotelRates(context.Background(), 125, 177, "2026-03-01", "2026-03-31")
	if err != nil {
		t.Fatal(err)
	}
	if a.Currency != "USD" || len(a.Allotments) != 3 {
		t.Fatalf("picked the wrong contract: %+v", a)
	}
	type want struct {
		room                 int
		date                 string
		has                  bool
		base, used, extra, a int
		free                 bool
		stop                 string
		release              int
		restrictions         int
	}
	for _, w := range []want{
		{5, "2026-02-28", true, 10, 2, 1, 9, false, "", 0, 0},            // range partly before the window
		{5, "2026-03-01", true, 10, 2, 1, 9, false, "", 2, 1},            // first day of window, release edge
		{5, "2026-03-02", true, 10, 2, 1, 9, false, "Close", 0, 1},       // stop sale start edge, no RoomTypes = all
		{5, "2026-03-03", true, 4, 0, 0, 4, false, "Close", 0, 1},        // overlap: last allotment wins
		{171, "2026-03-03", true, 10, 2, 1, 9, false, "Close", 0, 0},     // second allotment is room 5 only
		{5, "2026-03-04", true, 4, 0, 0, 4, false, "Close", 0, 1},        // end edge
		{5, "2026-03-05", false, 0, 0, 0, 0, false, "Close", 0, 1},       // OnRequest is room 171 only
		{171, "2026-03-05", false, 0, 0, 0, 0, false, "OnRequest", 0, 0}, // overlap: last stop sale wins
		{171, "2026-03-06", false, 0, 0, 0, 0, false, "OnRequest", 0, 0},
		{171, "2026-03-07", false, 0, 0, 0, 0, false, "", 0, 0 + 2}, // MinimumStay (all rooms) + CheckoutDays
		{5, "2026-03-07", false, 0, 0, 0, 0, false, "", 0, 2},       // CheckinDays + MinimumStay
		{5, "2026-03-10", true, 10, 2, 1, 9, false, "", 0, 0},       // second Date of the same entry
		{171, "2026-03-11", false, 0, 0, 0, 0, false, "", 0, 0},
		{206, "2026-03-20", true, 0, 0, 0, 0, true, "", 0, 0}, // FreeSales, every room
	} {
		n := a.Night(w.room, w.date)
		got := want{w.room, w.date, n.HasAllotment, n.Base, n.Used, n.Extra, n.Available, n.FreeSales, n.StopSale, n.Release, len(n.Restrictions)}
		if got != w {
			t.Errorf("Night(%d, %s)\n got %+v\nwant %+v", w.room, w.date, got, w)
		}
	}
	n := a.Night(171, "2026-03-07")
	var types []string
	for _, r := range n.Restrictions {
		types = append(types, r.Type)
	}
	if strings.Join(types, ",") != "MinimumStay,CheckoutDays" || n.Restrictions[1].WeekDays != "-----XX" ||
		!reflect.DeepEqual(n.Restrictions[1].Boards, []int{1, 3}) || n.Restrictions[0].MinNights != 2 || n.Restrictions[0].RoomTypes != nil {
		t.Errorf("restrictions on 171 2026-03-07: %+v", n.Restrictions)
	}
}

// A contract the answer does not hold is a mapping problem; an empty contract is no data, not an error.
func TestExtranetDecodeRatesContractMissingOrEmpty(t *testing.T) {
	srv := newScripted(t, map[string]reply{actRates: {body: ratesBody(`<Contract Code = "177" Currency = "USD"/>`)}})
	ex := juniper.NewExtranet(srv.URL, testEmail, plainPassword, srv.Client())
	a, err := ex.HotelRates(context.Background(), 125, 177, "2026-03-01", "2026-03-02")
	if err != nil || a.ContractCode != 177 || len(a.Allotments)+len(a.StopSales)+len(a.Releases)+len(a.Restrictions) != 0 {
		t.Errorf("empty contract: %+v, %v", a, err)
	}
	_, err = ex.HotelRates(context.Background(), 125, 178, "2026-03-01", "2026-03-02")
	if kindOf(err) != juniper.KindMapping || !errors.Is(err, juniper.ErrNeedsHuman) {
		t.Errorf("missing contract: %v", err)
	}
	_, err = ex.HotelRates(context.Background(), 126, 177, "2026-03-01", "2026-03-02")
	if kindOf(err) != juniper.KindMapping {
		t.Errorf("missing hotel: %v", err)
	}
}

// Answers that are not the expected one are retried, not read as "no data".
func TestExtranetDecodeUnexpectedAnswers(t *testing.T) {
	for name, body := range map[string]string{
		"empty body":     "",
		"html":           "<html><body>maintenance</body></html>",
		"other response": updateRS(""),
		"truncated":      listRS(`<Hotels><Hotel Code="125">`)[:200],
		"not xml":        "OK",
	} {
		srv := newScripted(t, map[string]reply{"": {body: body}})
		ex := juniper.NewExtranet(srv.URL, testEmail, plainPassword, srv.Client())
		_, err := ex.HotelList(context.Background(), 125)
		if kindOf(err) != juniper.KindUnavailable || !errors.Is(err, juniper.ErrRetry) {
			t.Errorf("%s: %v, want KindUnavailable", name, err)
		}
	}
}

// Compression: requests accept gzip, gzip answers are decoded (also with the
// default http.Client, nil).
func TestExtranetGzipAnswers(t *testing.T) {
	by := docResponses(t)
	for k, v := range by {
		v.gzip = true
		by[k] = v
	}
	by[actUpdate] = reply{gzip: true, body: updateRS(`<Warnings><Warning Code="WARN_X"><Text>something</Text></Warning></Warnings>`)}
	srv := newScripted(t, by)
	for name, ex := range map[string]*juniper.Extranet{
		"srv client": juniper.NewExtranet(srv.URL, testEmail, plainPassword, srv.Client()),
		"nil client": juniper.NewExtranet(srv.URL, testEmail, plainPassword, nil),
	} {
		h, err := ex.HotelList(context.Background(), 125)
		if err != nil || len(h.Contracts) != 1 {
			t.Errorf("%s: list %v", name, err)
		}
		a, err := ex.HotelRates(context.Background(), 125, 177, "2019-10-10", "2019-10-10")
		if err != nil || a.Night(171, "2019-10-10").Available != 10 {
			t.Errorf("%s: rates %v", name, err)
		}
		w, err := ex.UpdateContract(context.Background(), contract177(), juniper.ExtranetUpdate{
			StopSales: []juniper.StopSaleRange{{Action: "Close", RoomTypes: []int{5}, Dates: []juniper.DateRange{{From: "2020-01-01", To: "2020-01-01"}}}}})
		if err != nil || len(w) != 1 || w[0] != (juniper.Warning{Code: "WARN_X", Text: "something"}) {
			t.Errorf("%s: update %v %v (warnings are not errors and are returned)", name, w, err)
		}
	}
	for _, r := range srv.requests() {
		if !strings.Contains(r.AcceptEncoding, "gzip") {
			t.Errorf("request without Accept-Encoding gzip: %q", r.AcceptEncoding)
		}
	}
}

// Warnings next to data do not make a read fail.
func TestExtranetWarningsAreNotErrors(t *testing.T) {
	srv := newScripted(t, map[string]reply{actRates: {body: ratesRS(`<Warnings><Warning Code="W"><Text>t</Text></Warning></Warnings><Hotels><Hotel Code="125"><Contracts><Contract Code="177" Currency="USD"/></Contracts></Hotel></Hotels>`)}})
	ex := juniper.NewExtranet(srv.URL, testEmail, plainPassword, srv.Client())
	if _, err := ex.HotelRates(context.Background(), 125, 177, "2026-01-01", "2026-01-01"); err != nil {
		t.Errorf("warning made the read fail: %v", err)
	}
}
