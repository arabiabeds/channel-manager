package juniper

import (
	"errors"
	"net/url"
	"strconv"
	"time"
)

// DateRange is From..To, YYYY-MM-DD, both inclusive.
type DateRange struct{ From, To string }

// ExtranetHotel is one hotel of ExtranetHotelList.
type ExtranetHotel struct {
	Code         int    // internal hotel code (Hotel@Code); hotels.target_settings.hotel_id
	JPCode       string // hotels.target_hotel_code
	ExternalCode string
	Name         string
	Contracts    []Contract
}

// Contract is one contract of a hotel.
type Contract struct {
	Code              int
	Name              string
	Active            bool // false = not on sale
	Currency          string
	RecommendedPrices bool // the contract takes Recommended prices besides Cost
	DirectPayment     bool
	// ModificationsAllowed is false for a read-only (offline/FIT) contract.
	// Juniper omits the attribute when the account sees no offline contracts,
	// which means every contract may be modified, so absent reads as true.
	ModificationsAllowed bool
	ExternalCode         string
	Season               DateRange // the only dates that may be updated
	AllowModificationsTo string    // YYYY-MM-DD as sent; meaning not documented beyond "maximum date in which modifications are allowed"
	RoomTypes            []RoomType
	Boards               []Board
}

// RoomType is a room of a contract and how it is priced.
type RoomType struct {
	Code                    int
	Name                    string
	ExternalCode            string
	PriceByRoom             bool // true: priced per room; false: per person
	AdditionalFrom          int  // 0 = not sent; from this adult on, adults are priced as additional
	MaxPaxes                int
	MaxAdultAdditionalOrder int
	MaxChildOrder           int
	Occupancies             []Occupancy
}

// Occupancy is a combination of adults and children a room type takes.
type Occupancy struct{ MinAdults, MaxAdults, MinChildren, MaxChildren int }

// Board is a board type of a contract. Its Code is Juniper's internal number,
// not the letter code (SA, AD) of bookings and rate_maps.
type Board struct {
	Code int
	Name string
}

// ContractARI is what ExtranetHotelRates returned for one contract. Each entry
// covers its Dates for its RoomTypes; an empty RoomTypes means every room type.
type ContractARI struct {
	HotelCode, ContractCode int
	Currency                string
	Allotments              []Allotment
	StopSales               []StopSaleRange
	Releases                []Release
	Restrictions            []Restriction
}

// Allotment as read.
type Allotment struct {
	RoomTypes []int
	Dates     []DateRange
	Base      int  // BaseAllotment: total rooms, sold or not
	Used      int  // NormalUsed: sold
	Extra     int  // ExtraAllotment: set by hand in Juniper only
	Available int  // TotalAvailable: still for sale
	FreeSales bool // no limit
}

// StopSaleRange closes, reopens or puts on request room types for dates. Read and written.
type StopSaleRange struct {
	Action    string // StopSaleClose, StopSaleOpen (write only), StopSaleOnRequest
	RoomTypes []int
	Dates     []DateRange
}

// Release is the number of days before arrival a room stops being sold. Days 0 removes it. Read and written.
type Release struct {
	Days      int
	RoomTypes []int
	Dates     []DateRange
}

// Restriction is a MinimumStay, CheckinDays or CheckoutDays rule. Read and written.
// WeekDays is seven characters Monday..Sunday, X = applies, - = does not:
// for CheckinDays/CheckoutDays the X days are the days check-in/check-out is NOT
// allowed ("-------" removes it); for MinimumStay the X days are the stay days
// the rule applies to ("" = every day). MinNights 0 removes a MinimumStay.
type Restriction struct {
	Type      string
	MinNights int
	WeekDays  string
	RoomTypes []int
	Boards    []int // empty = every board
	Dates     []DateRange
}

const (
	StopSaleClose     = "Close"
	StopSaleOpen      = "Open"
	StopSaleOnRequest = "OnRequest"

	RestrictionMinimumStay  = "MinimumStay"
	RestrictionCheckinDays  = "CheckinDays"
	RestrictionCheckoutDays = "CheckoutDays"
)

// ExtranetUpdate is one ExtranetHotelRatesUpdate for one contract. Rates,
// supplements and offers are not supported.
type ExtranetUpdate struct {
	Allotments   []AllotmentUpdate
	StopSales    []StopSaleRange
	Releases     []Release
	Restrictions []Restriction
}

// AllotmentUpdate sets the rooms still for sale (TotalAvailable): Juniper sets the
// base allotment to sold + Available. It is the type Juniper recommends.
type AllotmentUpdate struct {
	RoomTypes []int
	Dates     []DateRange
	Available int
}

// Warning is one <Warning> of a successful update.
type Warning struct{ Code, Text string }

const updateOp = "rates update"

func invalidf(msg string) *Error { return &Error{Kind: KindInvalid, Op: updateOp, Message: msg} }

func validDate(s string) bool {
	t, err := time.Parse("2006-01-02", s)
	return err == nil && t.Format("2006-01-02") == s
}

// checkTarget validates the room types and dates every element has.
func checkTarget(name string, i int, rooms []int, dates []DateRange) error {
	label := name + " " + strconv.Itoa(i+1) + ": "
	if len(rooms) == 0 {
		return invalidf(label + "no room types (an empty list would change every room type)")
	}
	for _, r := range rooms {
		if r <= 0 {
			return invalidf(label + "room type code " + strconv.Itoa(r) + " is not positive")
		}
	}
	if len(dates) == 0 {
		return invalidf(label + "no dates")
	}
	for _, d := range dates {
		if !validDate(d.From) || !validDate(d.To) {
			return invalidf(label + "date range " + d.From + ".." + d.To + " is not YYYY-MM-DD")
		}
		if d.From > d.To {
			return invalidf(label + "date range " + d.From + ".." + d.To + " ends before it starts")
		}
	}
	return nil
}

func validWeekDays(s string) bool {
	if len(s) != 7 {
		return false
	}
	for _, c := range s {
		if c != 'X' && c != '-' {
			return false
		}
	}
	return true
}

func (u ExtranetUpdate) validate() error {
	if len(u.Allotments)+len(u.StopSales)+len(u.Releases)+len(u.Restrictions) == 0 {
		return invalidf("nothing to update")
	}
	for i, a := range u.Allotments {
		if err := checkTarget("allotment", i, a.RoomTypes, a.Dates); err != nil {
			return err
		}
		if a.Available < 0 {
			return invalidf("allotment " + strconv.Itoa(i+1) + ": available " + strconv.Itoa(a.Available) + " is negative")
		}
	}
	for i, s := range u.StopSales {
		if err := checkTarget("stop sale", i, s.RoomTypes, s.Dates); err != nil {
			return err
		}
		switch s.Action {
		case StopSaleClose, StopSaleOpen, StopSaleOnRequest:
		default:
			return invalidf("stop sale " + strconv.Itoa(i+1) + ": action \"" + s.Action + "\" is not Close, Open or OnRequest")
		}
	}
	for i, r := range u.Releases {
		if err := checkTarget("release", i, r.RoomTypes, r.Dates); err != nil {
			return err
		}
		if r.Days < 0 {
			return invalidf("release " + strconv.Itoa(i+1) + ": days " + strconv.Itoa(r.Days) + " is negative")
		}
	}
	for i, r := range u.Restrictions {
		label := "restriction " + strconv.Itoa(i+1) + ": "
		if err := checkTarget("restriction", i, r.RoomTypes, r.Dates); err != nil {
			return err
		}
		for _, b := range r.Boards {
			if b <= 0 {
				return invalidf(label + "board code " + strconv.Itoa(b) + " is not positive")
			}
		}
		if r.MinNights < 0 {
			return invalidf(label + "min nights " + strconv.Itoa(r.MinNights) + " is negative")
		}
		switch r.Type {
		case RestrictionMinimumStay:
		case RestrictionCheckinDays, RestrictionCheckoutDays:
			if r.MinNights != 0 {
				return invalidf(label + "min nights is only for MinimumStay")
			}
			if r.WeekDays == "" {
				return invalidf(label + r.Type + " needs week days")
			}
		default:
			return invalidf(label + "type \"" + r.Type + "\" is not MinimumStay, CheckinDays or CheckoutDays")
		}
		if r.WeekDays != "" && !validWeekDays(r.WeekDays) {
			return invalidf(label + "week days \"" + r.WeekDays + "\" is not seven characters of X or -")
		}
	}
	return nil
}

// Check reports whether u can be sent for this contract: a read-only contract, or a
// room or board code the contract does not have, is KindMapping; a date outside the
// season is KindOutsideSeason. It assumes u passed validation (UpdateContract
// validates first).
func (c Contract) Check(u ExtranetUpdate) error {
	cs := strconv.Itoa(c.Code)
	if !c.ModificationsAllowed {
		return &Error{Kind: KindMapping, Op: updateOp, Message: "contract " + cs + " is read-only"}
	}
	rooms := map[int]bool{}
	for _, r := range c.RoomTypes {
		rooms[r.Code] = true
	}
	boards := map[int]bool{}
	for _, b := range c.Boards {
		boards[b.Code] = true
	}
	var ranges []DateRange
	var roomCodes, boardCodes []int
	for _, a := range u.Allotments {
		roomCodes, ranges = append(roomCodes, a.RoomTypes...), append(ranges, a.Dates...)
	}
	for _, s := range u.StopSales {
		roomCodes, ranges = append(roomCodes, s.RoomTypes...), append(ranges, s.Dates...)
	}
	for _, r := range u.Releases {
		roomCodes, ranges = append(roomCodes, r.RoomTypes...), append(ranges, r.Dates...)
	}
	for _, r := range u.Restrictions {
		roomCodes, ranges = append(roomCodes, r.RoomTypes...), append(ranges, r.Dates...)
		boardCodes = append(boardCodes, r.Boards...)
	}
	for _, r := range roomCodes {
		if !rooms[r] {
			return &Error{Kind: KindMapping, Op: updateOp, Message: "room type " + strconv.Itoa(r) + " is not in contract " + cs}
		}
	}
	for _, b := range boardCodes {
		if !boards[b] {
			return &Error{Kind: KindMapping, Op: updateOp, Message: "board " + strconv.Itoa(b) + " is not in contract " + cs}
		}
	}
	if !validDate(c.Season.From) || !validDate(c.Season.To) {
		return &Error{Kind: KindOutsideSeason, Op: updateOp, Message: "the season of contract " + cs + " is unknown"}
	}
	for _, d := range ranges {
		if d.From < c.Season.From || d.To > c.Season.To {
			return &Error{Kind: KindOutsideSeason, Op: updateOp, Message: d.From + ".." + d.To + " is outside the season " +
				c.Season.From + ".." + c.Season.To + " of contract " + cs}
		}
	}
	return nil
}

// Night is the state of one room type on one date, from a ContractARI.
type Night struct {
	Date                         string
	HasAllotment                 bool
	Base, Used, Extra, Available int
	FreeSales                    bool
	StopSale                     string        // "" = none, else the Action read
	Release                      int           // 0 = none
	Restrictions                 []Restriction // every restriction covering this room and date, any board, as read
}

func covers(rooms []int, dates []DateRange, room int, date string) bool {
	if len(rooms) > 0 {
		found := false
		for _, r := range rooms {
			if r == room {
				found = true
				break
			}
		}
		if !found {
			return false
		}
	}
	for _, d := range dates {
		if d.From <= date && date <= d.To {
			return true
		}
	}
	return false
}

// Night returns room type roomType on date. Where entries overlap, the last one
// read wins (allotment, stop sale, release); restrictions are all listed.
func (a ContractARI) Night(roomType int, date string) Night {
	n := Night{Date: date}
	for _, x := range a.Allotments {
		if covers(x.RoomTypes, x.Dates, roomType, date) {
			n.HasAllotment, n.Base, n.Used, n.Extra, n.Available, n.FreeSales = true, x.Base, x.Used, x.Extra, x.Available, x.FreeSales
		}
	}
	for _, x := range a.StopSales {
		if covers(x.RoomTypes, x.Dates, roomType, date) {
			n.StopSale = x.Action
		}
	}
	for _, x := range a.Releases {
		if covers(x.RoomTypes, x.Dates, roomType, date) {
			n.Release = x.Days
		}
	}
	for _, x := range a.Restrictions {
		if covers(x.RoomTypes, x.Dates, roomType, date) {
			n.Restrictions = append(n.Restrictions, x)
		}
	}
	return n
}

// ExtranetURL derives the Extranet endpoint from the JPDM URL used for stop sales:
// same scheme and host, path /WebServiceJPDM/DataManagement.asmx (the endpoint the
// documentation names for the HotelExtranetTransactions binding). Query and
// fragment are dropped.
func ExtranetURL(dmURL string) (string, error) {
	u, err := url.Parse(dmURL)
	if err != nil {
		return "", errors.New("juniper extranet: JPDM URL does not parse")
	}
	if u.Scheme != "http" && u.Scheme != "https" {
		return "", errors.New("juniper extranet: JPDM URL scheme is not http or https")
	}
	if u.Host == "" {
		return "", errors.New("juniper extranet: JPDM URL has no host")
	}
	return (&url.URL{Scheme: u.Scheme, Host: u.Host, Path: "/WebServiceJPDM/DataManagement.asmx"}).String(), nil
}
