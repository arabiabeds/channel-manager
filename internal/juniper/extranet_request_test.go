package juniper_test

import (
	"context"
	"encoding/xml"
	"strings"
	"testing"

	"github.com/arabiabeds/channel-manager/internal/juniper"
)

// Requests are compared with the documentation's request examples (testdata
// fixtures, checked verbatim against the documentation): element names,
// namespaces, element order and attribute names.

func lastReq(t *testing.T, s *scripted) captured {
	t.Helper()
	r := s.requests()
	if len(r) == 0 {
		t.Fatal("no request received")
	}
	return r[len(r)-1]
}

func assertHeaders(t *testing.T, c captured, action string) {
	t.Helper()
	if c.Method != "POST" {
		t.Errorf("method %s, want POST", c.Method)
	}
	if c.Action != action {
		t.Errorf("SOAPAction %q, want %q", c.Action, action)
	}
	if !strings.Contains(c.AcceptEncoding, "gzip") {
		t.Errorf("Accept-Encoding %q does not accept gzip (documentation FAQ: compression is mandatory)", c.AcceptEncoding)
	}
	if !strings.HasPrefix(c.ContentType, "text/xml") {
		t.Errorf("Content-Type %q", c.ContentType)
	}
}

func assertLogin(t *testing.T, nodes []node, rq string, email, pw string) {
	t.Helper()
	found := false
	for _, n := range nodes {
		if strings.HasSuffix(n.Path, "{"+nsJP+"}"+rq) {
			if n.Attrs["Version"] != "1.1" || n.Attrs["Language"] != "en" || len(n.Attrs) != 2 {
				t.Errorf("%s attributes %v, want Version=1.1 Language=en", rq, n.Attrs)
			}
		}
		if strings.HasSuffix(n.Path, "{"+nsJP+"}"+rq+"/{"+nsJP+"}Login") {
			found = true
			if n.Attrs["Email"] != email || n.Attrs["Password"] != pw || len(n.Attrs) != 2 {
				t.Errorf("Login attributes %v, want Email=%q Password=%q", n.Attrs, email, pw)
			}
		}
	}
	if !found {
		t.Error("no Login element")
	}
}

func TestExtranetRequestHotelListMatchesDocumentation(t *testing.T) {
	srv := newScripted(t, docResponses(t))
	ex := juniper.NewExtranet(srv.URL, testEmail, specialPassword, srv.Client())
	if _, err := ex.HotelList(context.Background(), 125); err != nil {
		t.Fatal(err)
	}
	c := lastReq(t, srv)
	assertHeaders(t, c, actList)
	got := parseNodes(t, c.Body)
	doc := parseNodes(t, fixture(t, "extranet_hotel_list_request.xml"))
	// The documentation's example has no Hotels filter; the client adds
	// Hotels/Hotel@Code (documented) after Login. Everything else is the same.
	if len(got) != len(doc)+2 {
		t.Fatalf("got %d elements, want the documentation's %d + Hotels/Hotel:\n%v", len(got), len(doc), got)
	}
	for i := range doc {
		if got[i].Path != doc[i].Path || got[i].attrNames() != doc[i].attrNames() {
			t.Errorf("element %d: got %s [%s], documentation %s [%s]", i, got[i].Path, got[i].attrNames(), doc[i].Path, doc[i].attrNames())
		}
	}
	rq := "/{" + nsSOAP + "}Envelope/{" + nsSOAP + "}Body/{" + nsJP + "}ExtranetHotelList/{" + nsJP + "}HotelListRQ"
	if got[len(doc)].Path != rq+"/{"+nsJP+"}Hotels" || got[len(doc)+1].Path != rq+"/{"+nsJP+"}Hotels/{"+nsJP+"}Hotel" ||
		got[len(doc)+1].Attrs["Code"] != "125" || len(got[len(doc)+1].Attrs) != 1 {
		t.Errorf("hotel filter: %v", got[len(doc):])
	}
	assertLogin(t, got, "HotelListRQ", testEmail, specialPassword)
}

func TestExtranetRequestHotelRatesMatchesDocumentation(t *testing.T) {
	srv := newScripted(t, docResponses(t))
	ex := juniper.NewExtranet(srv.URL, testEmail, specialPassword, srv.Client())
	if _, err := ex.HotelRates(context.Background(), 125, 177, "2019-10-10", "2019-10-10"); err != nil {
		t.Fatal(err)
	}
	c := lastReq(t, srv)
	assertHeaders(t, c, actRates)
	got := parseNodes(t, c.Body)
	doc := parseNodes(t, fixture(t, "extranet_hotel_rates_request.xml"))
	if len(got) != len(doc) {
		t.Fatalf("got %d elements, documentation %d:\n%v", len(got), len(doc), got)
	}
	for i := range doc {
		if got[i].Path != doc[i].Path || got[i].attrNames() != doc[i].attrNames() {
			t.Errorf("element %d: got %s [%s], documentation %s [%s]", i, got[i].Path, got[i].attrNames(), doc[i].Path, doc[i].attrNames())
		}
		if strings.HasSuffix(doc[i].Path, "}Hotel") || strings.HasSuffix(doc[i].Path, "}Contract") || strings.HasSuffix(doc[i].Path, "}Date") {
			for k, v := range doc[i].Attrs {
				if got[i].Attrs[k] != v {
					t.Errorf("%s@%s = %q, want %q", got[i].Path, k, got[i].Attrs[k], v)
				}
			}
		}
		if strings.HasSuffix(got[i].Path, "}Elements") {
			want := map[string]string{"Rates": "false", "Allotments": "true", "StopSales": "true", "Releases": "true",
				"Restrictions": "true", "Supplements": "false", "Offers": "false", "AdditionalInfo": "false"}
			for k, v := range want {
				if got[i].Attrs[k] != v {
					t.Errorf("Elements@%s = %q, want %q", k, got[i].Attrs[k], v)
				}
			}
		}
	}
	assertLogin(t, got, "HotelRatesRQ", testEmail, specialPassword)
}

// The documentation's update example, restricted to what the client writes
// (Rates, Supplements, Offers and AdditionalInfo removed), must have the same
// elements in the same order as the client's request for the same values.
func TestExtranetRequestUpdateMatchesDocumentation(t *testing.T) {
	srv := newScripted(t, docResponses(t))
	ex := juniper.NewExtranet(srv.URL, testEmail, specialPassword, srv.Client())
	h, err := ex.HotelList(context.Background(), 125)
	if err != nil {
		t.Fatal(err)
	}
	d := []juniper.DateRange{{From: "2019-10-10", To: "2019-10-10"}}
	_, err = ex.UpdateContract(context.Background(), h.Contracts[0], juniper.ExtranetUpdate{
		Allotments:   []juniper.AllotmentUpdate{{RoomTypes: []int{171}, Dates: d, Available: 4}},
		StopSales:    []juniper.StopSaleRange{{Action: juniper.StopSaleOnRequest, RoomTypes: []int{171}, Dates: d}},
		Releases:     []juniper.Release{{Days: 3, RoomTypes: []int{171}, Dates: d}},
		Restrictions: []juniper.Restriction{{Type: juniper.RestrictionMinimumStay, MinNights: 5, WeekDays: "----X--", RoomTypes: []int{171}, Boards: []int{2}, Dates: d}},
	})
	if err != nil {
		t.Fatal(err)
	}
	c := lastReq(t, srv)
	assertHeaders(t, c, actUpdate)
	got := parseNodes(t, c.Body)
	contract := "/{" + nsSOAP + "}Envelope/{" + nsSOAP + "}Body/{" + nsJP + "}ExtranetHotelRatesUpdate/{" + nsJP + "}HotelRatesUpdateRQ/{" + nsJP + "}Contracts/{" + nsJP + "}Contract"
	doc := dropSubtrees(parseNodes(t, fixture(t, "extranet_hotel_rates_update_request.xml")), contract, "Rates", "Supplements", "Offers", "AdditionalInfo")
	if len(got) != len(doc) {
		t.Fatalf("got %d elements, documentation %d\ngot: %v\ndoc: %v", len(got), len(doc), got, doc)
	}
	for i := range doc {
		if got[i].Path != doc[i].Path {
			t.Errorf("element %d: got %s, documentation %s", i, got[i].Path, doc[i].Path)
			continue
		}
		switch {
		case strings.HasSuffix(got[i].Path, "}Login"), strings.HasSuffix(got[i].Path, "}HotelRatesUpdateRQ"):
		case strings.HasSuffix(got[i].Path, "}Allotment"):
			// The documentation's example uses FreeSales; the client writes TotalAvailable,
			// the type the documentation recommends, which must be sent alone.
			if got[i].Attrs["TotalAvailable"] != "4" || len(got[i].Attrs) != 1 {
				t.Errorf("Allotment attributes %v, want only TotalAvailable=4", got[i].Attrs)
			}
		default:
			if got[i].attrNames() != doc[i].attrNames() {
				t.Errorf("%s attributes [%s], documentation [%s]", got[i].Path, got[i].attrNames(), doc[i].attrNames())
			}
			for k, v := range doc[i].Attrs {
				if got[i].Attrs[k] != v {
					t.Errorf("%s@%s = %q, documentation %q", got[i].Path, k, got[i].Attrs[k], v)
				}
			}
		}
	}
	assertLogin(t, got, "HotelRatesUpdateRQ", testEmail, specialPassword)
}

// One contract per request, several entries of each kind and several date ranges
// keep their order; the dates are sent as given (yyyy-MM-dd).
func TestExtranetRequestUpdateSeveralEntries(t *testing.T) {
	srv := newScripted(t, docResponses(t))
	ex := juniper.NewExtranet(srv.URL, testEmail, plainPassword, srv.Client())
	ct := contract177()
	_, err := ex.UpdateContract(context.Background(), ct, juniper.ExtranetUpdate{
		Restrictions: []juniper.Restriction{
			{Type: juniper.RestrictionCheckinDays, WeekDays: "X-----X", RoomTypes: []int{5}, Dates: []juniper.DateRange{{From: "2020-01-01", To: "2020-01-31"}}},
			{Type: juniper.RestrictionCheckoutDays, WeekDays: "-------", RoomTypes: []int{5, 171}, Dates: []juniper.DateRange{{From: "2020-02-01", To: "2020-02-02"}}},
		},
		StopSales: []juniper.StopSaleRange{
			{Action: juniper.StopSaleClose, RoomTypes: []int{5, 171}, Dates: []juniper.DateRange{{From: "2020-01-01", To: "2020-01-03"}, {From: "2020-03-01", To: "2020-03-01"}}},
			{Action: juniper.StopSaleOpen, RoomTypes: []int{206}, Dates: []juniper.DateRange{{From: "2020-12-31", To: "2020-12-31"}}},
		},
		Allotments: []juniper.AllotmentUpdate{{RoomTypes: []int{5}, Dates: []juniper.DateRange{{From: "2016-03-07", To: "2016-03-07"}}, Available: 0}},
		Releases:   []juniper.Release{{Days: 0, RoomTypes: []int{209}, Dates: []juniper.DateRange{{From: "2020-06-01", To: "2020-06-30"}}}},
	})
	if err != nil {
		t.Fatal(err)
	}
	var doc struct {
		Contracts []struct {
			Code       string `xml:"Code,attr"`
			Allotments []struct {
				Total string `xml:"TotalAvailable,attr"`
			} `xml:"Allotments>Allotment"`
			StopSales []struct {
				Action string `xml:"Action,attr"`
				Dates  []struct {
					From string `xml:"From,attr"`
					To   string `xml:"To,attr"`
				} `xml:"Dates>Date"`
				Rooms []struct {
					Code string `xml:"Code,attr"`
				} `xml:"RoomTypes>RoomType"`
			} `xml:"StopSales>StopSale"`
			Releases []struct {
				Days string `xml:"Days,attr"`
			} `xml:"Releases>Release"`
			Restrictions []struct {
				Type   string    `xml:"Type,attr"`
				LoS    *struct{} `xml:"LengthOfStay"`
				Boards *struct{} `xml:"Boards"`
				Days   struct {
					WeekDays string `xml:"WeekDays,attr"`
				} `xml:"ApplicationDays"`
			} `xml:"Restrictions>Restriction"`
		} `xml:"Body>ExtranetHotelRatesUpdate>HotelRatesUpdateRQ>Contracts>Contract"`
	}
	body := lastReq(t, srv).Body
	if err := xml.Unmarshal(body, &doc); err != nil {
		t.Fatal(err)
	}
	if len(doc.Contracts) != 1 || doc.Contracts[0].Code != "177" {
		t.Fatalf("contracts %+v, want exactly 177", doc.Contracts)
	}
	k := doc.Contracts[0]
	if len(k.Allotments) != 1 || k.Allotments[0].Total != "0" {
		t.Errorf("allotments %+v (TotalAvailable 0 must be sent, it is how an allotment is emptied)", k.Allotments)
	}
	if len(k.StopSales) != 2 || k.StopSales[0].Action != "Close" || k.StopSales[1].Action != "Open" ||
		len(k.StopSales[0].Dates) != 2 || k.StopSales[0].Dates[1].From != "2020-03-01" || len(k.StopSales[0].Rooms) != 2 || k.StopSales[0].Rooms[1].Code != "171" {
		t.Errorf("stop sales %+v", k.StopSales)
	}
	if len(k.Releases) != 1 || k.Releases[0].Days != "0" {
		t.Errorf("releases %+v (Days 0 removes a release and must be sent)", k.Releases)
	}
	if len(k.Restrictions) != 2 || k.Restrictions[0].Type != "CheckinDays" || k.Restrictions[0].Days.WeekDays != "X-----X" ||
		k.Restrictions[1].Days.WeekDays != "-------" || k.Restrictions[0].LoS != nil || k.Restrictions[0].Boards != nil {
		t.Errorf("restrictions %+v", k.Restrictions)
	}
	if strings.Contains(string(body), "<Rates") || strings.Contains(string(body), "<Supplements") || strings.Contains(string(body), "<Offers") {
		t.Errorf("update sends rates, supplements or offers:\n%s", body)
	}
}

// A MinimumStay of 0 nights removes the restriction: LengthOfStay MinNights="0" must be sent.
func TestExtranetRequestMinimumStayZeroIsSent(t *testing.T) {
	srv := newScripted(t, docResponses(t))
	ex := juniper.NewExtranet(srv.URL, testEmail, plainPassword, srv.Client())
	_, err := ex.UpdateContract(context.Background(), contract177(), juniper.ExtranetUpdate{
		Restrictions: []juniper.Restriction{{Type: juniper.RestrictionMinimumStay, MinNights: 0, RoomTypes: []int{5}, Dates: []juniper.DateRange{{From: "2020-01-01", To: "2020-01-01"}}}},
	})
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(lastReq(t, srv).Body), `<LengthOfStay MinNights="0"/>`) {
		t.Errorf("MinNights 0 not sent:\n%s", lastReq(t, srv).Body)
	}
}

// Characters XML escapes in the email and password are escaped: the request
// stays well-formed and Juniper reads back exactly the credentials.
func TestExtranetRequestEscapesCredentials(t *testing.T) {
	srv := newScripted(t, docResponses(t))
	email := `a&b<c>"d'@example.invalid`
	ex := juniper.NewExtranet(srv.URL, email, specialPassword, srv.Client())
	if _, err := ex.HotelList(context.Background(), 125); err != nil {
		t.Fatal(err)
	}
	assertLogin(t, parseNodes(t, lastReq(t, srv).Body), "HotelListRQ", email, specialPassword)
}

// Nothing is sent for requests that fail local checks.
func TestExtranetReadsValidateLocally(t *testing.T) {
	srv := newScripted(t, docResponses(t))
	ex := juniper.NewExtranet(srv.URL, testEmail, plainPassword, srv.Client())
	ctx := context.Background()
	cases := []struct {
		name            string
		hotel, contract int
		from, to        string
	}{
		{"from after to", 125, 177, "2019-10-11", "2019-10-10"},
		{"bad from", 125, 177, "2019-10-1", "2019-10-10"},
		{"impossible date", 125, 177, "2019-02-29", "2019-03-01"},
		{"datetime", 125, 177, "2019-10-10T00:00:00", "2019-10-10"},
		{"hotel zero", 0, 177, "2019-10-10", "2019-10-10"},
		{"contract negative", 125, -1, "2019-10-10", "2019-10-10"},
	}
	for _, c := range cases {
		_, err := ex.HotelRates(ctx, c.hotel, c.contract, c.from, c.to)
		if kindOf(err) != juniper.KindInvalid {
			t.Errorf("%s: err %v, want KindInvalid", c.name, err)
		}
	}
	if _, err := ex.HotelList(ctx, 0); kindOf(err) != juniper.KindInvalid {
		t.Errorf("HotelList(0): %v", err)
	}
	if n := len(srv.requests()); n != 0 {
		t.Errorf("%d requests sent for invalid reads", n)
	}
}

func TestExtranetURL(t *testing.T) {
	for in, want := range map[string]string{
		"https://xml-uat.bookingengine.es/WebServiceJPDM/JPDataManagement.asmx":       "https://xml-uat.bookingengine.es/WebServiceJPDM/DataManagement.asmx",
		"https://user:secret@host.example:8443/x/y.asmx?pw=secret#frag":               "https://host.example:8443/WebServiceJPDM/DataManagement.asmx",
		"http://juniper-uat.bookingengine.es/WebServiceJPDM/DataManagement.asmx?WSDL": "http://juniper-uat.bookingengine.es/WebServiceJPDM/DataManagement.asmx",
	} {
		got, err := juniper.ExtranetURL(in)
		if err != nil || got != want {
			t.Errorf("ExtranetURL(%q) = %q, %v; want %q", in, got, err, want)
		}
	}
	for _, bad := range []string{"", "ftp://h/x", "/relative/path", "https://", "::"} {
		if got, err := juniper.ExtranetURL(bad); err == nil {
			t.Errorf("ExtranetURL(%q) = %q, want an error", bad, got)
		}
	}
	if _, err := juniper.ExtranetURL("https://u:topsecret@h/x"); err != nil {
		t.Fatal(err)
	}
	if _, err := juniper.ExtranetURL("https://u:topsecret@[::1"); err != nil && strings.Contains(err.Error(), "topsecret") {
		t.Errorf("ExtranetURL error shows the URL's password: %v", err)
	}
}
