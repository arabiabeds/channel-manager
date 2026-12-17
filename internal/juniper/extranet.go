package juniper

import (
	"context"
	"encoding/xml"
	"errors"
	"net/http"
	"strconv"
	"strings"
	"time"

	jk "github.com/arabiabeds/go-kit/juniper"
)

const (
	actionHotelList   = "http://www.juniper.es/webservice/2007/ExtranetHotelList"
	actionHotelRates  = "http://www.juniper.es/webservice/2007/ExtranetHotelRates"
	actionRatesUpdate = "http://www.juniper.es/webservice/2007/ExtranetHotelRatesUpdate"
)

// Extranet calls the Juniper Hotel Extranet API (binding HotelExtranetTransactions).
// It holds no state and is safe for concurrent use, but Juniper refuses two
// ExtranetHotelRatesUpdate calls for the same contract at the same time
// (PARALLEL_UPDATE, KindBusy): callers send one contract's updates one after another.
type Extranet struct {
	cl              *jk.Client
	email, password string
}

// NewExtranet returns an Extranet; httpClient may be nil. Compression: the
// standard transport sends Accept-Encoding: gzip and decompresses the answer, which
// is what Juniper requires; an httpClient whose transport disables compression breaks that.
func NewExtranet(url, email, password string, httpClient *http.Client) *Extranet {
	return &Extranet{
		cl:    jk.New(jk.Config{URL: url, Timeout: 60 * time.Second, HTTPClient: httpClient}),
		email: email, password: password,
	}
}

// envelope wraps the request body (after Login) of operation op / request element rq.
func (c *Extranet) envelope(op, rq, body string) []byte {
	var b strings.Builder
	b.WriteString(`<soapenv:Envelope xmlns:soapenv="http://schemas.xmlsoap.org/soap/envelope/" xmlns="http://www.juniper.es/webservice/2007/"><soapenv:Header/><soapenv:Body><`)
	b.WriteString(op + `><` + rq + ` Version="1.1" Language="en"><Login Email="`)
	b.WriteString(jk.XMLText(c.email))
	b.WriteString(`" Password="`)
	b.WriteString(jk.XMLText(c.password))
	b.WriteString(`"/>` + body + `</` + rq + `></` + op + `></soapenv:Body></soapenv:Envelope>`)
	return []byte(b.String())
}

// call sends the envelope and returns the body of an answer that holds rsName
// and no <Errors>. op is the label of Error.Op.
func (c *Extranet) call(ctx context.Context, op, action string, envelope []byte, rsName string) ([]byte, error) {
	resp, err := c.cl.Call(ctx, action, envelope)
	if err != nil {
		return nil, classifyTransport(ctx, op, c.password, err)
	}
	if err := jk.FindErrors(resp.Body, op); err != nil {
		var je *jk.JPDMError
		if errors.As(err, &je) {
			return nil, classifyJPDM(op, c.password, je)
		}
		return nil, &Error{Kind: KindUnavailable, Op: op, Message: redact(err.Error(), c.password)}
	}
	if !hasElement(resp.Body, rsName) {
		return nil, &Error{Kind: KindUnavailable, Op: op, Message: "unexpected answer"}
	}
	return resp.Body, nil
}

func undecodable(op, password string, err error) *Error {
	return &Error{Kind: KindUnavailable, Op: op, Message: redact("unreadable answer: "+err.Error(), password)}
}

type xDate struct {
	From string `xml:"From,attr"`
	To   string `xml:"To,attr"`
}

type xCode struct {
	Code int `xml:"Code,attr"`
}

type xScope struct {
	Dates []xDate `xml:"Dates>Date"`
	Rooms []xCode `xml:"RoomTypes>RoomType"`
}

func (s xScope) rooms() []int {
	var out []int
	for _, r := range s.Rooms {
		out = append(out, r.Code)
	}
	return out
}

func (s xScope) dates() []DateRange {
	var out []DateRange
	for _, d := range s.Dates {
		out = append(out, DateRange{From: d.From, To: d.To})
	}
	return out
}

type xHotelList struct {
	Hotels []struct {
		Code         int    `xml:"Code,attr"`
		JPCode       string `xml:"JPCode,attr"`
		ExternalCode string `xml:"ExternalCode,attr"`
		Name         string `xml:"Name"`
		Contracts    []struct {
			Code                 int    `xml:"Code,attr"`
			Active               bool   `xml:"Active,attr"`
			RecommendedPrices    bool   `xml:"RecommendedPrices,attr"`
			DirectPayment        bool   `xml:"DirectPayment,attr"`
			ExternalCode         string `xml:"ExternalCode,attr"`
			Currency             string `xml:"Currency,attr"`
			ModificationsAllowed *bool  `xml:"ModificationsAllowed,attr"`
			Name                 string `xml:"Name"`
			Season               xDate  `xml:"Season"`
			AllowModificationsTo string `xml:"AllowModificationsTo"`
			RoomTypes            []struct {
				Code                    int    `xml:"Code,attr"`
				ExternalCode            string `xml:"ExternalCode,attr"`
				AdditionalFrom          int    `xml:"AdditionalFrom,attr"`
				PriceByRoom             bool   `xml:"PriceByRoom,attr"`
				MaxPaxes                int    `xml:"MaxPaxes,attr"`
				MaxAdultAdditionalOrder int    `xml:"MaxAdultAdditionalOrder,attr"`
				MaxChildOrder           int    `xml:"MaxChildOrder,attr"`
				Name                    string `xml:"Name"`
				Occupancies             []struct {
					MinAdults   int `xml:"MinAdults,attr"`
					MaxAdults   int `xml:"MaxAdults,attr"`
					MinChildren int `xml:"MinChildren,attr"`
					MaxChildren int `xml:"MaxChildren,attr"`
				} `xml:"Occupancies>Occupancy"`
			} `xml:"RoomTypes>RoomType"`
			Boards []struct {
				Code int    `xml:"Code,attr"`
				Name string `xml:"Name"`
			} `xml:"BoardTypes>BoardType"`
		} `xml:"Contracts>Contract"`
	} `xml:"Body>ExtranetHotelListResponse>ExtranetHotelListRS>Hotels>Hotel"`
}

// HotelList reads one hotel, its contracts, room types and boards.
func (c *Extranet) HotelList(ctx context.Context, hotelCode int) (ExtranetHotel, error) {
	const op = "hotel list"
	if hotelCode <= 0 {
		return ExtranetHotel{}, &Error{Kind: KindInvalid, Op: op, Message: "hotel code " + strconv.Itoa(hotelCode) + " is not positive"}
	}
	body := `<Hotels><Hotel Code="` + strconv.Itoa(hotelCode) + `"/></Hotels>`
	resp, err := c.call(ctx, op, actionHotelList, c.envelope("ExtranetHotelList", "HotelListRQ", body), "ExtranetHotelListRS")
	if err != nil {
		return ExtranetHotel{}, err
	}
	var doc xHotelList
	if err := xml.Unmarshal(resp, &doc); err != nil {
		return ExtranetHotel{}, undecodable(op, c.password, err)
	}
	for _, h := range doc.Hotels {
		if h.Code != hotelCode {
			continue
		}
		out := ExtranetHotel{Code: h.Code, JPCode: h.JPCode, ExternalCode: h.ExternalCode, Name: strings.TrimSpace(h.Name)}
		for _, x := range h.Contracts {
			ct := Contract{
				Code: x.Code, Name: strings.TrimSpace(x.Name), Active: x.Active, Currency: x.Currency,
				RecommendedPrices: x.RecommendedPrices, DirectPayment: x.DirectPayment,
				ModificationsAllowed: x.ModificationsAllowed == nil || *x.ModificationsAllowed,
				ExternalCode:         x.ExternalCode,
				Season:               DateRange{From: x.Season.From, To: x.Season.To},
				AllowModificationsTo: strings.TrimSpace(x.AllowModificationsTo),
			}
			for _, r := range x.RoomTypes {
				rt := RoomType{
					Code: r.Code, Name: strings.TrimSpace(r.Name), ExternalCode: r.ExternalCode, PriceByRoom: r.PriceByRoom,
					AdditionalFrom: r.AdditionalFrom, MaxPaxes: r.MaxPaxes,
					MaxAdultAdditionalOrder: r.MaxAdultAdditionalOrder, MaxChildOrder: r.MaxChildOrder,
				}
				for _, o := range r.Occupancies {
					rt.Occupancies = append(rt.Occupancies, Occupancy{o.MinAdults, o.MaxAdults, o.MinChildren, o.MaxChildren})
				}
				ct.RoomTypes = append(ct.RoomTypes, rt)
			}
			for _, b := range x.Boards {
				ct.Boards = append(ct.Boards, Board{Code: b.Code, Name: strings.TrimSpace(b.Name)})
			}
			out.Contracts = append(out.Contracts, ct)
		}
		return out, nil
	}
	return ExtranetHotel{}, &Error{Kind: KindMapping, Op: op, Message: "hotel " + strconv.Itoa(hotelCode) + " is not visible to this account"}
}

type xRates struct {
	Hotels []struct {
		Code      int `xml:"Code,attr"`
		Contracts []struct {
			Code       int    `xml:"Code,attr"`
			Currency   string `xml:"Currency,attr"`
			Allotments []struct {
				xScope
				Base      int  `xml:"BaseAllotment,attr"`
				Used      int  `xml:"NormalUsed,attr"`
				Extra     int  `xml:"ExtraAllotment,attr"`
				Available int  `xml:"TotalAvailable,attr"`
				FreeSales bool `xml:"FreeSales,attr"`
			} `xml:"Allotments>Allotment"`
			StopSales []struct {
				xScope
				Action string `xml:"Action,attr"`
			} `xml:"StopSales>StopSale"`
			Releases []struct {
				xScope
				Days int `xml:"Days,attr"`
			} `xml:"Releases>Release"`
			Restrictions []struct {
				xScope
				Type         string `xml:"Type,attr"`
				LengthOfStay struct {
					MinNights int `xml:"MinNights,attr"`
				} `xml:"LengthOfStay"`
				Boards []xCode `xml:"Boards>Board"`
				Days   struct {
					WeekDays string `xml:"WeekDays,attr"`
				} `xml:"ApplicationDays"`
			} `xml:"Restrictions>Restriction"`
		} `xml:"Contracts>Contract"`
	} `xml:"Body>ExtranetHotelRatesResponse>ExtranetRatesRS>Hotels>Hotel"`
}

// HotelRates reads allotment, stop sales, releases and restrictions of one
// contract for the dates from..to (YYYY-MM-DD, inclusive). Rates, supplements,
// offers and additional info are not requested.
func (c *Extranet) HotelRates(ctx context.Context, hotelCode, contractCode int, from, to string) (ContractARI, error) {
	const op = "hotel rates"
	bad := func(msg string) (ContractARI, error) {
		return ContractARI{}, &Error{Kind: KindInvalid, Op: op, Message: msg}
	}
	switch {
	case hotelCode <= 0:
		return bad("hotel code " + strconv.Itoa(hotelCode) + " is not positive")
	case contractCode <= 0:
		return bad("contract code " + strconv.Itoa(contractCode) + " is not positive")
	case !validDate(from) || !validDate(to):
		return bad("dates " + from + ".." + to + " are not YYYY-MM-DD")
	case from > to:
		return bad("dates " + from + ".." + to + " end before they start")
	}
	h, ct := strconv.Itoa(hotelCode), strconv.Itoa(contractCode)
	body := `<Hotels><Hotel Code="` + h + `"><Contracts><Contract Code="` + ct + `"/></Contracts></Hotel></Hotels>` +
		`<Date From="` + from + `" To="` + to + `"/>` +
		`<Elements Rates="false" Allotments="true" StopSales="true" Releases="true" Restrictions="true" Supplements="false" Offers="false" AdditionalInfo="false"/>`
	resp, err := c.call(ctx, op, actionHotelRates, c.envelope("ExtranetHotelRates", "HotelRatesRQ", body), "ExtranetRatesRS")
	if err != nil {
		return ContractARI{}, err
	}
	var doc xRates
	if err := xml.Unmarshal(resp, &doc); err != nil {
		return ContractARI{}, undecodable(op, c.password, err)
	}
	for _, hx := range doc.Hotels {
		if hx.Code != hotelCode {
			continue
		}
		for _, x := range hx.Contracts {
			if x.Code != contractCode {
				continue
			}
			out := ContractARI{HotelCode: hotelCode, ContractCode: contractCode, Currency: x.Currency}
			for _, a := range x.Allotments {
				out.Allotments = append(out.Allotments, Allotment{RoomTypes: a.rooms(), Dates: a.dates(),
					Base: a.Base, Used: a.Used, Extra: a.Extra, Available: a.Available, FreeSales: a.FreeSales})
			}
			for _, s := range x.StopSales {
				out.StopSales = append(out.StopSales, StopSaleRange{Action: s.Action, RoomTypes: s.rooms(), Dates: s.dates()})
			}
			for _, r := range x.Releases {
				out.Releases = append(out.Releases, Release{Days: r.Days, RoomTypes: r.rooms(), Dates: r.dates()})
			}
			for _, r := range x.Restrictions {
				rr := Restriction{Type: r.Type, MinNights: r.LengthOfStay.MinNights, WeekDays: r.Days.WeekDays, RoomTypes: r.rooms(), Dates: r.dates()}
				for _, b := range r.Boards {
					rr.Boards = append(rr.Boards, b.Code)
				}
				out.Restrictions = append(out.Restrictions, rr)
			}
			return out, nil
		}
	}
	return ContractARI{}, &Error{Kind: KindMapping, Op: op, Message: "contract " + ct + " of hotel " + h + " is not visible to this account"}
}

func writeScope(b *strings.Builder, dates []DateRange, rooms []int, between func()) {
	b.WriteString(`<Dates>`)
	for _, d := range dates {
		b.WriteString(`<Date From="` + jk.XMLText(d.From) + `" To="` + jk.XMLText(d.To) + `"/>`)
	}
	b.WriteString(`</Dates>`)
	if between != nil {
		between()
	}
	b.WriteString(`<RoomTypes>`)
	for _, r := range rooms {
		b.WriteString(`<RoomType Code="` + strconv.Itoa(r) + `"/>`)
	}
	b.WriteString(`</RoomTypes>`)
}

// updateBody builds <Contracts> in the element order of the documentation's
// request (the server is .NET XmlSerializer, so order matters).
func updateBody(contractCode int, u ExtranetUpdate) string {
	var b strings.Builder
	b.WriteString(`<Contracts><Contract Code="` + strconv.Itoa(contractCode) + `">`)
	if len(u.Allotments) > 0 {
		b.WriteString(`<Allotments>`)
		for _, a := range u.Allotments {
			b.WriteString(`<Allotment TotalAvailable="` + strconv.Itoa(a.Available) + `">`)
			writeScope(&b, a.Dates, a.RoomTypes, nil)
			b.WriteString(`</Allotment>`)
		}
		b.WriteString(`</Allotments>`)
	}
	if len(u.StopSales) > 0 {
		b.WriteString(`<StopSales>`)
		for _, s := range u.StopSales {
			b.WriteString(`<StopSale Action="` + jk.XMLText(s.Action) + `">`)
			writeScope(&b, s.Dates, s.RoomTypes, nil)
			b.WriteString(`</StopSale>`)
		}
		b.WriteString(`</StopSales>`)
	}
	if len(u.Releases) > 0 {
		b.WriteString(`<Releases>`)
		for _, r := range u.Releases {
			b.WriteString(`<Release Days="` + strconv.Itoa(r.Days) + `">`)
			writeScope(&b, r.Dates, r.RoomTypes, nil)
			b.WriteString(`</Release>`)
		}
		b.WriteString(`</Releases>`)
	}
	if len(u.Restrictions) > 0 {
		b.WriteString(`<Restrictions>`)
		for _, r := range u.Restrictions {
			b.WriteString(`<Restriction Type="` + jk.XMLText(r.Type) + `">`)
			writeScope(&b, r.Dates, r.RoomTypes, func() {
				if r.Type == RestrictionMinimumStay {
					b.WriteString(`<LengthOfStay MinNights="` + strconv.Itoa(r.MinNights) + `"/>`)
				}
			})
			if len(r.Boards) > 0 {
				b.WriteString(`<Boards>`)
				for _, x := range r.Boards {
					b.WriteString(`<Board Code="` + strconv.Itoa(x) + `"/>`)
				}
				b.WriteString(`</Boards>`)
			}
			if r.WeekDays != "" {
				b.WriteString(`<ApplicationDays WeekDays="` + jk.XMLText(r.WeekDays) + `"/>`)
			}
			b.WriteString(`</Restriction>`)
		}
		b.WriteString(`</Restrictions>`)
	}
	b.WriteString(`</Contract></Contracts>`)
	return b.String()
}

// UpdateContract writes allotment, stop sales, releases and restrictions of one
// contract. contract is that contract as read with HotelList: the update is
// checked against it (Contract.Check) before anything is sent, so codes the
// contract does not have and dates outside its season never reach Juniper.
// One call is one contract, as Juniper requires (JP_ITEMS_MAX). Warnings in
// a successful answer are returned.
func (c *Extranet) UpdateContract(ctx context.Context, contract Contract, u ExtranetUpdate) ([]Warning, error) {
	if err := u.validate(); err != nil {
		return nil, err
	}
	if err := contract.Check(u); err != nil {
		return nil, err
	}
	env := c.envelope("ExtranetHotelRatesUpdate", "HotelRatesUpdateRQ", updateBody(contract.Code, u))
	resp, err := c.call(ctx, updateOp, actionRatesUpdate, env, "ExtranetRatesUpdRS")
	if err != nil {
		return nil, err
	}
	// The write succeeded: an unreadable <Warnings> block is ignored.
	var doc struct {
		Warnings []jk.Message `xml:"Body>ExtranetHotelRatesUpdateResponse>ExtranetRatesUpdRS>Warnings>Warning"`
	}
	_ = xml.Unmarshal(resp, &doc)
	var out []Warning
	for _, w := range doc.Warnings {
		out = append(out, Warning{Code: w.Code, Text: w.Text})
	}
	return out, nil
}
