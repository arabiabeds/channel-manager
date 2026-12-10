package kwentra

import (
	"encoding/json"
	"regexp"
	"sort"
	"strings"
	"time"
	"unicode/utf8"
)

// Reservation states as Kwentra names them.
const (
	StateExpected   = "Expected"
	StateCheckedIn  = "Checked In"
	StateCheckedOut = "Checked Out"
	StateCanceled   = "Canceled"
	StateNoShow     = "No Show"
)

// Channel is a sales channel of the hotel.
type Channel struct {
	ID   int64
	Name string
}

// Occupancy is one adult/child combination a room type accepts.
type Occupancy struct{ Adults, Children int }

// RoomType is a room type of the hotel.
type RoomType struct {
	ID          int64
	Code        string
	Name        string
	Description string
	Occupancies []Occupancy
}

// Profile is a guest profile. date_of_birth and telephone are deliberately
// absent: their pair is unique in Kwentra and causes 400s.
type Profile struct {
	FirstName, LastName string // required, at most 100 characters
	Email               string // at most 60
	Mobile              string // at most 30
	Nationality         string // ISO alpha-2
	Gender              string // "M" or "F"
}

// Child is one child of a night range.
type Child struct {
	Age  int
	Free bool // true: child_rate "free", else "child"
}

// ManualRate prices a night with our own amount (the hotel must allow it).
type ManualRate struct {
	Amount     string // plain non-negative decimal, sent as a JSON number
	CurrencyID int64  // the hotel's currency ID, not an ISO code
}

// NightRange is a run of nights with one room type, rate and occupancy.
type NightRange struct {
	FromDate, ToDate string // ToDate is the LAST NIGHT, inclusive (not the departure day)
	RoomType, Rate   int64
	Adults           int
	Children         []Child
	ManualRate       *ManualRate // nil = Kwentra prices the night
}

// Reservation is a create/replace request.
type Reservation struct {
	ArrivalDate, DepartureDate string // YYYY-MM-DD
	CheckInTime, CheckOutTime  string // HH:MM, required by Kwentra
	Channel                    int64
	VoucherNo                  string // required here (max 100): our idempotency key
	Country                    string // ISO alpha-2
	PurposeOfStay              string // "" = "1"
	Name                       int64  // lead guest profile id
	OtherNames                 []int64
	Remarks                    string
	Nights                     []NightRange // required, non-empty
}

// BookedNight is one night as Kwentra priced it.
type BookedNight struct {
	Date       string
	RoomType   int64
	RateAmount string // decimal as sent, never through a float
	Adults     int
	Children   int
}

// Booked is a reservation as Kwentra returns it.
type Booked struct {
	ID                         int64
	ConfirmationNumber         string
	VoucherNo                  string
	State                      string // "" when the answer carried none
	UpdatedOn                  string // byte for byte as returned: send it back verbatim
	ArrivalDate, DepartureDate string
	Nights                     []BookedNight
	Raw                        json.RawMessage // the reservation object as returned
}

// ---- validation ----

var (
	dateRe   = regexp.MustCompile(`^\d{4}-\d{2}-\d{2}$`)
	timeRe   = regexp.MustCompile(`^([01]\d|2[0-3]):[0-5]\d$`)
	amountRe = regexp.MustCompile(`^(0|[1-9][0-9]*)(\.[0-9]+)?$`)
	alpha2Re = regexp.MustCompile(`^[A-Za-z]{2}$`)
)

func parseDate(field, s string) (time.Time, *Error) {
	if dateRe.MatchString(s) {
		if t, err := time.Parse("2006-01-02", s); err == nil {
			return t, nil
		}
	}
	return time.Time{}, invalid("%s must be YYYY-MM-DD, got %q", field, s)
}

func (p Profile) validate() *Error {
	switch {
	case strings.TrimSpace(p.FirstName) == "" || strings.TrimSpace(p.LastName) == "":
		return invalid("profile: FirstName and LastName are required")
	case utf8.RuneCountInString(p.FirstName) > 100 || utf8.RuneCountInString(p.LastName) > 100:
		return invalid("profile: names are at most 100 characters")
	case utf8.RuneCountInString(p.Email) > 60:
		return invalid("profile: Email is at most 60 characters")
	case utf8.RuneCountInString(p.Mobile) > 30:
		return invalid("profile: Mobile is at most 30 characters")
	case p.Nationality != "" && !alpha2Re.MatchString(p.Nationality):
		return invalid("profile: Nationality must be an ISO alpha-2 code")
	case p.Gender != "" && p.Gender != "M" && p.Gender != "F":
		return invalid("profile: Gender must be M or F")
	}
	return nil
}

func (r Reservation) validate() *Error {
	arr, e := parseDate("ArrivalDate", r.ArrivalDate)
	if e != nil {
		return e
	}
	dep, e := parseDate("DepartureDate", r.DepartureDate)
	if e != nil {
		return e
	}
	switch {
	case dep.Before(arr):
		return invalid("DepartureDate is before ArrivalDate")
	case !timeRe.MatchString(r.CheckInTime) || !timeRe.MatchString(r.CheckOutTime):
		return invalid("CheckInTime and CheckOutTime are required as HH:MM")
	case r.Channel <= 0:
		return invalid("Channel is required")
	case r.VoucherNo == "":
		return invalid("VoucherNo is required")
	case utf8.RuneCountInString(r.VoucherNo) > 100:
		return invalid("VoucherNo is at most 100 characters")
	case !alpha2Re.MatchString(r.Country):
		return invalid("Country must be an ISO alpha-2 code")
	case r.purpose() != "1" && r.purpose() != "2" && r.purpose() != "3":
		return invalid("PurposeOfStay must be 1, 2 or 3")
	case r.Name <= 0:
		return invalid("Name (lead guest profile id) is required")
	case len(r.Nights) == 0:
		return invalid("Nights is required")
	}
	type span struct{ from, to time.Time }
	spans := make([]span, 0, len(r.Nights))
	for i, n := range r.Nights {
		from, e := parseDate("Nights.FromDate", n.FromDate)
		if e != nil {
			return e
		}
		to, e := parseDate("Nights.ToDate", n.ToDate)
		if e != nil {
			return e
		}
		switch {
		case to.Before(from):
			return invalid("night range %d: ToDate is before FromDate", i)
		case n.RoomType <= 0 || n.Rate <= 0:
			return invalid("night range %d: RoomType and Rate are required", i)
		case n.Adults < 1:
			return invalid("night range %d: Adults must be at least 1", i)
		}
		for _, c := range n.Children {
			if c.Age < 0 {
				return invalid("night range %d: child age must not be negative", i)
			}
		}
		if m := n.ManualRate; m != nil {
			if !amountRe.MatchString(m.Amount) {
				return invalid("night range %d: ManualRate.Amount must be a plain non-negative decimal", i)
			}
			if m.CurrencyID <= 0 {
				return invalid("night range %d: ManualRate.CurrencyID is required", i)
			}
		}
		spans = append(spans, span{from, to})
	}
	// The ranges must cover arrival..departure-1 exactly once (a same-day stay: that one day).
	last := dep.AddDate(0, 0, -1)
	if dep.Equal(arr) {
		last = arr
	}
	sort.Slice(spans, func(i, j int) bool { return spans[i].from.Before(spans[j].from) })
	next := arr
	for _, s := range spans {
		if !s.from.Equal(next) {
			return invalid("Nights must cover each night from ArrivalDate to the day before DepartureDate exactly once")
		}
		next = s.to.AddDate(0, 0, 1)
	}
	if !next.Equal(last.AddDate(0, 0, 1)) {
		return invalid("Nights must cover each night from ArrivalDate to the day before DepartureDate exactly once")
	}
	return nil
}

func (r Reservation) purpose() string {
	if r.PurposeOfStay == "" {
		return "1"
	}
	return r.PurposeOfStay
}

// ---- wire ----

type wireChild struct {
	Age       int    `json:"age"`
	ChildRate string `json:"child_rate"`
}

type wireNight struct {
	FromDate         string      `json:"from_date"`
	ToDate           string      `json:"to_date"`
	RoomType         int64       `json:"room_type"`
	Rate             int64       `json:"rate"`
	NumberOfAdults   int         `json:"number_of_adults"`
	NumberOfChildren int         `json:"number_of_children"`
	Children         []wireChild `json:"children"`
	ManualRate       bool        `json:"manual_rate,omitempty"`
	RateAmount       json.Number `json:"rate_amount,omitempty"`
	Currency         int64       `json:"currency,omitempty"`
}

type wireReservation struct {
	ArrivalDate   string      `json:"arrival_date"`
	DepartureDate string      `json:"departure_date"`
	CheckInTime   string      `json:"check_in_time"`
	CheckOutTime  string      `json:"check_out_time"`
	Channel       int64       `json:"channel"`
	VoucherNo     string      `json:"voucher_no"`
	Country       string      `json:"country"`
	PurposeOfStay string      `json:"purpose_of_stay"`
	Name          int64       `json:"name"`
	OtherNames    []int64     `json:"other_names"`
	Remarks       string      `json:"remarks"`
	UpdatedOn     *string     `json:"updated_on"` // nil = null
	RoomNights    []wireNight `json:"room_nights"`
}

func (r Reservation) wire(updatedOn *string) wireReservation {
	w := wireReservation{
		ArrivalDate: r.ArrivalDate, DepartureDate: r.DepartureDate,
		CheckInTime: r.CheckInTime, CheckOutTime: r.CheckOutTime,
		Channel: r.Channel, VoucherNo: r.VoucherNo, Country: strings.ToUpper(r.Country),
		PurposeOfStay: r.purpose(), Name: r.Name, OtherNames: r.OtherNames, Remarks: r.Remarks,
		UpdatedOn: updatedOn,
	}
	if w.OtherNames == nil {
		w.OtherNames = []int64{}
	}
	for _, n := range r.Nights {
		wn := wireNight{
			FromDate: n.FromDate, ToDate: n.ToDate, RoomType: n.RoomType, Rate: n.Rate,
			NumberOfAdults: n.Adults, NumberOfChildren: len(n.Children), Children: []wireChild{},
		}
		for _, c := range n.Children {
			rate := "child"
			if c.Free {
				rate = "free"
			}
			wn.Children = append(wn.Children, wireChild{Age: c.Age, ChildRate: rate})
		}
		if m := n.ManualRate; m != nil {
			wn.ManualRate, wn.RateAmount, wn.Currency = true, json.Number(m.Amount), m.CurrencyID
		}
		w.RoomNights = append(w.RoomNights, wn)
	}
	return w
}

type wireOccupancy struct {
	Adults   int `json:"number_of_adults"`
	Children int `json:"number_of_children"`
}

// decodeBooked reads a reservation object, bare or wrapped as {"reservation":{...}}.
func decodeBooked(b []byte) (Booked, error) {
	var wrap struct {
		Reservation json.RawMessage `json:"reservation"`
	}
	if err := json.Unmarshal(b, &wrap); err != nil {
		return Booked{}, err
	}
	raw := json.RawMessage(b)
	if len(wrap.Reservation) > 0 && string(wrap.Reservation) != "null" {
		raw = wrap.Reservation
	}
	return decodeBookedObject(raw)
}

func decodeBookedObject(raw json.RawMessage) (Booked, error) {
	var w struct {
		ID                 json.Number     `json:"id"`
		ConfirmationNumber string          `json:"confirmation_number"`
		VoucherNo          string          `json:"voucher_no"`
		State              json.RawMessage `json:"state"`
		UpdatedOn          json.RawMessage `json:"updated_on"`
		ArrivalDate        string          `json:"arrival_date"`
		DepartureDate      string          `json:"departure_date"`
		RoomNights         []struct {
			Date     string      `json:"date"`
			RoomType json.Number `json:"room_type"`
			Amount   json.Number `json:"rate_amount"`
			Adults   json.Number `json:"number_of_adults"`
			Children json.Number `json:"number_of_children"`
		} `json:"room_nights"`
	}
	if err := json.Unmarshal(raw, &w); err != nil {
		return Booked{}, err
	}
	b := Booked{
		ConfirmationNumber: w.ConfirmationNumber, VoucherNo: w.VoucherNo,
		ArrivalDate: w.ArrivalDate, DepartureDate: w.DepartureDate, Raw: append(json.RawMessage(nil), raw...),
	}
	b.ID, _ = w.ID.Int64()
	b.State = lenientName(w.State)
	json.Unmarshal(w.UpdatedOn, &b.UpdatedOn) // null or absent: ""
	for _, n := range w.RoomNights {
		bn := BookedNight{Date: n.Date, RateAmount: n.Amount.String()}
		bn.RoomType, _ = n.RoomType.Int64()
		a, _ := n.Adults.Int64()
		c, _ := n.Children.Int64()
		bn.Adults, bn.Children = int(a), int(c)
		b.Nights = append(b.Nights, bn)
	}
	return b, nil
}

// lenientName reads a state given as a plain string, an object with "name", or nothing.
func lenientName(raw json.RawMessage) string {
	var s string
	if json.Unmarshal(raw, &s) == nil {
		return s
	}
	var o struct {
		Name string `json:"name"`
	}
	if json.Unmarshal(raw, &o) == nil {
		return o.Name
	}
	return ""
}
