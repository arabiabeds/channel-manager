// Package extranettest is an in-memory Juniper Hotel Extranet for tests: an
// httptest.Server that answers ExtranetHotelList, ExtranetHotelRates and
// ExtranetHotelRatesUpdate for the hotels, contracts and per-night state it
// holds, applies updates, and enforces Juniper's documented rules (one contract
// per update, no parallel update of a contract, dates inside the season, gzip).
// Where Juniper's error code for a rule is not documented it answers with an
// invented code starting with FAKE_ (the Code constants below); a client must
// treat those as unknown codes.
//
// It is an independent implementation: it does not import package juniper.
// It keeps restrictions per room, not per board: the boards of an update are
// validated and then ignored, and so are the WeekDays of a MinimumStay.
package extranettest

import (
	"compress/gzip"
	"encoding/xml"
	"io"
	"net/http"
	"net/http/httptest"
	"strconv"
	"strings"
	"sync"
	"time"
)

const (
	Email    = "extranet@example.invalid"
	Password = "fake-Pw&<\"secret>" // has XML special characters on purpose

	CodeOutsideSeason = "FAKE_OUTSIDE_SEASON" // invented: Juniper's code is not documented
	CodeUnknownCode   = "FAKE_UNKNOWN_CODE"   // invented: unknown contract, room or board code, or read-only contract
	CodeInvalid       = "FAKE_INVALID"        // invented: any other value the fake refuses
	CodeNoCompression = "FAKE_NO_COMPRESSION" // invented: the request did not accept gzip
)

const ns = "http://www.juniper.es/webservice/2007/"

// Hotel is a hotel of the fake.
type Hotel struct {
	Code         int
	JPCode, Name string
	Contracts    []Contract
}

// Contract is a contract of a hotel.
type Contract struct {
	Code                 int
	Name, Currency       string
	Active               bool
	RecommendedPrices    bool
	ReadOnly             bool // answered as ModificationsAllowed="false"
	SeasonFrom, SeasonTo string
	Rooms                []Room
	Boards               []Board
}

// Room is a room type of a contract.
type Room struct {
	Code        int
	Name        string
	PriceByRoom bool
	MaxPaxes    int
}

// Board is a board type of a contract.
type Board struct {
	Code int
	Name string
}

// Night is one room's state on one date.
type Night struct {
	Allotment  bool // an allotment was set
	Base, Used int  // Available = Base - Used
	FreeSales  bool
	StopSale   string // "", "Close" or "OnRequest"
	Release    int
	MinStay    int
	NoCheckin  string // WeekDays of a CheckinDays restriction, "" = none
	NoCheckout string
}

// Request is one request received.
type Request struct {
	Op             string // ExtranetHotelList, ExtranetHotelRates, ExtranetHotelRatesUpdate
	SOAPAction     string
	AcceptEncoding string
	Body           []byte
}

type nightKey struct {
	contract, room int
	date           string
}

type hook struct {
	op     string
	code   string // FailNext
	text   string
	status int // FailNextHTTP when non-zero
	body   string
}

// Server is the fake. Close it when done.
type Server struct {
	*httptest.Server

	mu      sync.Mutex
	hotels  []Hotel
	nights  map[nightKey]Night
	reqs    []Request
	hooks   []hook
	running map[int]int
	hold    chan struct{}
}

// New returns an empty fake.
func New() *Server {
	s := &Server{nights: map[nightKey]Night{}, running: map[int]int{}}
	s.Server = httptest.NewServer(http.HandlerFunc(s.handle))
	return s
}

// AddHotel adds a hotel, replacing one with the same Code.
func (s *Server) AddHotel(h Hotel) {
	s.mu.Lock()
	defer s.mu.Unlock()
	for i := range s.hotels {
		if s.hotels[i].Code == h.Code {
			s.hotels[i] = h
			return
		}
	}
	s.hotels = append(s.hotels, h)
}

// SetNight sets the state of one room on one date.
func (s *Server) SetNight(contract, room int, date string, n Night) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.nights[nightKey{contract, room, date}] = n
}

// Night returns the state of one room on one date; zero when never set.
func (s *Server) Night(contract, room int, date string) Night {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.nights[nightKey{contract, room, date}]
}

// FailNext answers the next request of op ("" = any) with this <Error>, unprocessed.
func (s *Server) FailNext(op, code, text string) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.hooks = append(s.hooks, hook{op: op, code: code, text: text})
}

// FailNextHTTP answers the next request of op ("" = any) with this status and body.
func (s *Server) FailNextHTTP(op string, status int, body string) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.hooks = append(s.hooks, hook{op: op, status: status, body: body})
}

// HoldUpdates makes updates accepted from now on wait, after being counted as
// running, until release is called. release is idempotent.
func (s *Server) HoldUpdates() (release func()) {
	ch := make(chan struct{})
	s.mu.Lock()
	s.hold = ch
	s.mu.Unlock()
	var once sync.Once
	return func() {
		once.Do(func() {
			s.mu.Lock()
			if s.hold == ch {
				s.hold = nil
			}
			s.mu.Unlock()
			close(ch)
		})
	}
}

// Requests returns every request received, in order.
func (s *Server) Requests() []Request {
	s.mu.Lock()
	defer s.mu.Unlock()
	return append([]Request(nil), s.reqs...)
}

// --- request decoding (namespace-agnostic) ---

type xLogin struct {
	Email    string `xml:"Email,attr"`
	Password string `xml:"Password,attr"`
}

type xDate struct {
	From string `xml:"From,attr"`
	To   string `xml:"To,attr"`
}

type xCode struct {
	Code string `xml:"Code,attr"`
}

type xScope struct {
	Dates  []xDate `xml:"Dates>Date"`
	Rooms  []xCode `xml:"RoomTypes>RoomType"`
	Boards []xCode `xml:"Boards>Board"`
}

type xUpdContract struct {
	Code       string    `xml:"Code,attr"`
	Rates      *struct{} `xml:"Rates"`
	Supps      *struct{} `xml:"Supplements"`
	Offers     *struct{} `xml:"Offers"`
	Additional *struct{} `xml:"AdditionalInfo"`
	Allotments []struct {
		xScope
		Total *string `xml:"TotalAvailable,attr"`
		Base  *string `xml:"BaseAllotment,attr"`
		Free  *string `xml:"FreeSales,attr"`
	} `xml:"Allotments>Allotment"`
	StopSales []struct {
		xScope
		Action string `xml:"Action,attr"`
	} `xml:"StopSales>StopSale"`
	Releases []struct {
		xScope
		Days string `xml:"Days,attr"`
	} `xml:"Releases>Release"`
	Restrictions []struct {
		xScope
		Type string `xml:"Type,attr"`
		LoS  *struct {
			MinNights *string `xml:"MinNights,attr"`
		} `xml:"LengthOfStay"`
		Days *struct {
			WeekDays string `xml:"WeekDays,attr"`
		} `xml:"ApplicationDays"`
	} `xml:"Restrictions>Restriction"`
}

type reqEnv struct {
	Body struct {
		List *struct {
			RQ struct {
				Login  xLogin  `xml:"Login"`
				Hotels []xCode `xml:"Hotels>Hotel"`
			} `xml:"HotelListRQ"`
		} `xml:"ExtranetHotelList"`
		Rates *struct {
			RQ struct {
				Login  xLogin `xml:"Login"`
				Hotels []struct {
					Code      string  `xml:"Code,attr"`
					Contracts []xCode `xml:"Contracts>Contract"`
				} `xml:"Hotels>Hotel"`
				Date     *xDate `xml:"Date"`
				Elements *struct {
					Allotments   string `xml:"Allotments,attr"`
					StopSales    string `xml:"StopSales,attr"`
					Releases     string `xml:"Releases,attr"`
					Restrictions string `xml:"Restrictions,attr"`
				} `xml:"Elements"`
			} `xml:"HotelRatesRQ"`
		} `xml:"ExtranetHotelRates"`
		Update *struct {
			RQ struct {
				Login     xLogin         `xml:"Login"`
				Contracts []xUpdContract `xml:"Contracts>Contract"`
			} `xml:"HotelRatesUpdateRQ"`
		} `xml:"ExtranetHotelRatesUpdate"`
	} `xml:"Body"`
}

var rsNames = map[string]string{
	"ExtranetHotelList":        "ExtranetHotelListRS",
	"ExtranetHotelRates":       "ExtranetRatesRS",
	"ExtranetHotelRatesUpdate": "ExtranetRatesUpdRS",
}

// --- answers ---

func esc(s string) string {
	var b strings.Builder
	_ = xml.EscapeText(&b, []byte(s))
	return b.String()
}

func errorsXML(code, text string) string {
	return `<Errors><Error Code="` + esc(code) + `"><Text>` + esc(text) + `</Text></Error></Errors>`
}

func answer(op, inner string) string {
	return `<soap:Envelope xmlns:soap="http://schemas.xmlsoap.org/soap/envelope/"><soap:Body><` + op + `Response xmlns="` + ns + `"><` +
		rsNames[op] + ` Url="http://fake" TimeStamp="` + time.Now().Format(time.RFC3339Nano) + `" IntCode="fake">` + inner +
		`</` + rsNames[op] + `></` + op + `Response></soap:Body></soap:Envelope>`
}

func write(w http.ResponseWriter, gz bool, status int, body string) {
	w.Header().Set("Content-Type", "text/xml; charset=utf-8")
	if !gz {
		w.WriteHeader(status)
		_, _ = io.WriteString(w, body)
		return
	}
	w.Header().Set("Content-Encoding", "gzip")
	w.WriteHeader(status)
	zw := gzip.NewWriter(w)
	_, _ = io.WriteString(zw, body)
	_ = zw.Close()
}

func (s *Server) handle(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		http.Error(w, "POST only", http.StatusMethodNotAllowed)
		return
	}
	body, _ := io.ReadAll(r.Body)
	var env reqEnv
	decodeErr := xml.Unmarshal(body, &env)
	action := strings.Trim(r.Header.Get("SOAPAction"), `"`)
	op := ""
	switch {
	case decodeErr != nil:
	case env.Body.List != nil:
		op = "ExtranetHotelList"
	case env.Body.Rates != nil:
		op = "ExtranetHotelRates"
	case env.Body.Update != nil:
		op = "ExtranetHotelRatesUpdate"
	}
	rsOp := op
	if rsOp == "" {
		rsOp = strings.TrimPrefix(action, ns)
		if _, ok := rsNames[rsOp]; !ok {
			rsOp = "ExtranetHotelList"
		}
	}

	s.mu.Lock()
	s.reqs = append(s.reqs, Request{Op: op, SOAPAction: r.Header.Get("SOAPAction"), AcceptEncoding: r.Header.Get("Accept-Encoding"), Body: body})
	s.mu.Unlock()

	if !strings.Contains(r.Header.Get("Accept-Encoding"), "gzip") {
		write(w, false, 200, answer(rsOp, errorsXML(CodeNoCompression, "the request does not accept gzip")))
		return
	}
	fail := func(code, text string) { write(w, true, 200, answer(rsOp, errorsXML(code, text))) }
	if op == "" {
		fail("UNRECOGNIZED_INTERNAL_ERROR", "Unrecognized internal error")
		return
	}
	if action != ns+op {
		write(w, true, 500, `<soap:Envelope xmlns:soap="http://schemas.xmlsoap.org/soap/envelope/"><soap:Body><soap:Fault><faultcode>soap:Client</faultcode><faultstring>`+
			esc("Server did not recognize the value of HTTP Header SOAPAction: "+r.Header.Get("SOAPAction")+".")+`</faultstring></soap:Fault></soap:Body></soap:Envelope>`)
		return
	}
	if h, ok := s.takeHook(op); ok {
		if h.status != 0 {
			write(w, false, h.status, h.body)
		} else {
			fail(h.code, h.text)
		}
		return
	}
	var login xLogin
	switch op {
	case "ExtranetHotelList":
		login = env.Body.List.RQ.Login
	case "ExtranetHotelRates":
		login = env.Body.Rates.RQ.Login
	default:
		login = env.Body.Update.RQ.Login
	}
	if login.Email != Email || login.Password != Password {
		fail("INVALID_USER_OR_PASSWORD", "Login fails - Invalid user or password")
		return
	}
	var inner, code, text string
	switch op {
	case "ExtranetHotelList":
		inner = s.hotelList(env.Body.List.RQ.Hotels)
	case "ExtranetHotelRates":
		inner, code, text = s.hotelRates(r, env)
	default:
		code, text = s.update(r, env.Body.Update.RQ.Contracts)
	}
	if code != "" {
		fail(code, text)
		return
	}
	write(w, true, 200, answer(op, inner))
}

func (s *Server) takeHook(op string) (hook, bool) {
	s.mu.Lock()
	defer s.mu.Unlock()
	for i, h := range s.hooks {
		if h.op == "" || h.op == op {
			s.hooks = append(s.hooks[:i], s.hooks[i+1:]...)
			return h, true
		}
	}
	return hook{}, false
}

func b2s(b bool) string { return strconv.FormatBool(b) }

func (s *Server) hotelList(want []xCode) string {
	s.mu.Lock()
	defer s.mu.Unlock()
	var b strings.Builder
	b.WriteString(`<Hotels>`)
	for _, h := range s.hotels {
		if len(want) > 0 {
			found := false
			for _, w := range want {
				if w.Code == strconv.Itoa(h.Code) {
					found = true
				}
			}
			if !found {
				continue
			}
		}
		b.WriteString(`<Hotel Code="` + strconv.Itoa(h.Code) + `" JPCode="` + esc(h.JPCode) + `"><Name>` + esc(h.Name) + `</Name><Contracts>`)
		for _, c := range h.Contracts {
			b.WriteString(`<Contract Code="` + strconv.Itoa(c.Code) + `" Active="` + b2s(c.Active) + `" RecommendedPrices="` + b2s(c.RecommendedPrices) +
				`" DirectPayment="false" ExternalCode="" Currency="` + esc(c.Currency) + `" ModificationsAllowed="` + b2s(!c.ReadOnly) + `">`)
			b.WriteString(`<Name>` + esc(c.Name) + `</Name><Season From="` + esc(c.SeasonFrom) + `" To="` + esc(c.SeasonTo) + `"/><RoomTypes>`)
			for _, r := range c.Rooms {
				mp := strconv.Itoa(r.MaxPaxes)
				b.WriteString(`<RoomType Code="` + strconv.Itoa(r.Code) + `" PriceByRoom="` + b2s(r.PriceByRoom) + `" MaxPaxes="` + mp +
					`" MaxAdultAdditionalOrder="0" MaxChildOrder="1"><Name>` + esc(r.Name) + `</Name><Occupancies><Occupancy MinAdults="1" MaxAdults="` + mp +
					`" MinChildren="0" MaxChildren="0"/></Occupancies></RoomType>`)
			}
			b.WriteString(`</RoomTypes><BoardTypes>`)
			for _, bd := range c.Boards {
				b.WriteString(`<BoardType Code="` + strconv.Itoa(bd.Code) + `"><Name>` + esc(bd.Name) + `</Name></BoardType>`)
			}
			b.WriteString(`</BoardTypes></Contract>`)
		}
		b.WriteString(`</Contracts></Hotel>`)
	}
	b.WriteString(`</Hotels>`)
	return b.String()
}

func parseDay(s string) (time.Time, bool) {
	t, err := time.Parse("2006-01-02", s)
	return t, err == nil && t.Format("2006-01-02") == s
}

// days lists the dates from..to inclusive; the caller has validated both.
func days(from, to string) []string {
	f, _ := parseDay(from)
	t, _ := parseDay(to)
	var out []string
	for d := f; !d.After(t); d = d.AddDate(0, 0, 1) {
		out = append(out, d.Format("2006-01-02"))
	}
	return out
}

// run is a stretch of consecutive dates with one value.
type run struct{ from, to, key string }

func runs(dates []string, key func(date string) (string, bool)) []run {
	var out []run
	for _, d := range dates {
		k, ok := key(d)
		if !ok {
			continue
		}
		if n := len(out); n > 0 && out[n-1].key == k && nextDay(out[n-1].to) == d {
			out[n-1].to = d
			continue
		}
		out = append(out, run{d, d, k})
	}
	return out
}

func nextDay(d string) string {
	t, _ := parseDay(d)
	return t.AddDate(0, 0, 1).Format("2006-01-02")
}

func entry(open, attrs string, r run, room int, extra string) string {
	return `<` + open + attrs + `><Dates><Date From="` + r.from + `" To="` + r.to + `"/></Dates>` + extra +
		`<RoomTypes><RoomType Code="` + strconv.Itoa(room) + `"/></RoomTypes>`
}

func (s *Server) hotelRates(_ *http.Request, env reqEnv) (inner, code, text string) {
	rq := env.Body.Rates.RQ
	if len(rq.Hotels) != 1 {
		return "", CodeInvalid, "exactly one Hotel is required"
	}
	if rq.Date == nil {
		return "", CodeInvalid, "Date is required"
	}
	from, to := rq.Date.From, rq.Date.To
	_, okF := parseDay(from)
	_, okT := parseDay(to)
	if !okF || !okT || from > to {
		return "", CodeInvalid, "Date From/To must be valid dates with From <= To"
	}
	flag := func(v string) bool { return rq.Elements == nil || v != "false" }
	var fa, fs, fr, fx bool = true, true, true, true
	if rq.Elements != nil {
		fa, fs, fr, fx = flag(rq.Elements.Allotments), flag(rq.Elements.StopSales), flag(rq.Elements.Releases), flag(rq.Elements.Restrictions)
	}
	hr := rq.Hotels[0]

	s.mu.Lock()
	defer s.mu.Unlock()
	var hotel *Hotel
	for i := range s.hotels {
		if strconv.Itoa(s.hotels[i].Code) == hr.Code {
			hotel = &s.hotels[i]
		}
	}
	if hotel == nil {
		return "", CodeUnknownCode, "unknown hotel " + hr.Code
	}
	var cs []Contract
	if len(hr.Contracts) == 0 {
		for _, c := range hotel.Contracts {
			if !c.ReadOnly { // documentation, FAQ: rates cannot be retrieved from a read-only contract
				cs = append(cs, c)
			}
		}
	}
	for _, want := range hr.Contracts {
		found := false
		for _, c := range hotel.Contracts {
			if strconv.Itoa(c.Code) == want.Code && !c.ReadOnly {
				cs, found = append(cs, c), true
			}
		}
		if !found {
			return "", CodeUnknownCode, "unknown or read-only contract " + want.Code
		}
	}
	var b strings.Builder
	b.WriteString(`<Hotels><Hotel Code="` + esc(hr.Code) + `"><Contracts>`)
	for _, c := range cs {
		f, t := from, to
		if c.SeasonFrom > f {
			f = c.SeasonFrom
		}
		if c.SeasonTo < t {
			t = c.SeasonTo
		}
		var dates []string
		if f <= t {
			dates = days(f, t)
		}
		b.WriteString(`<Contract Code="` + strconv.Itoa(c.Code) + `" Currency="` + esc(c.Currency) + `">`)
		section := func(enabled bool, name string, per func(room int, key func(func(Night) (string, bool)) []run) string) {
			if !enabled {
				return
			}
			var sb strings.Builder
			for _, rm := range c.Rooms {
				sb.WriteString(per(rm.Code, func(f func(Night) (string, bool)) []run {
					return runs(dates, func(d string) (string, bool) { return f(s.nights[nightKey{c.Code, rm.Code, d}]) })
				}))
			}
			if sb.Len() > 0 {
				b.WriteString(`<` + name + `>` + sb.String() + `</` + name + `>`)
			}
		}
		section(fa, "Allotments", func(room int, rs func(func(Night) (string, bool)) []run) string {
			var o strings.Builder
			for _, r := range rs(func(n Night) (string, bool) {
				if !n.Allotment {
					return "", false
				}
				return strconv.Itoa(n.Base) + "," + strconv.Itoa(n.Used) + "," + b2s(n.FreeSales), true
			}) {
				p := strings.Split(r.key, ",")
				base, _ := strconv.Atoi(p[0])
				used, _ := strconv.Atoi(p[1])
				o.WriteString(entry("Allotment", ` BaseAllotment="`+p[0]+`" NormalUsed="`+p[1]+`" ExtraAllotment="0" TotalAvailable="`+strconv.Itoa(base-used)+`" FreeSales="`+p[2]+`"`, r, room, "") + `</Allotment>`)
			}
			return o.String()
		})
		section(fs, "StopSales", func(room int, rs func(func(Night) (string, bool)) []run) string {
			var o strings.Builder
			for _, r := range rs(func(n Night) (string, bool) { return n.StopSale, n.StopSale != "" }) {
				o.WriteString(entry("StopSale", ` Action="`+esc(r.key)+`"`, r, room, "") + `</StopSale>`)
			}
			return o.String()
		})
		section(fr, "Releases", func(room int, rs func(func(Night) (string, bool)) []run) string {
			var o strings.Builder
			for _, r := range rs(func(n Night) (string, bool) { return strconv.Itoa(n.Release), n.Release > 0 }) {
				o.WriteString(entry("Release", ` Days="`+r.key+`"`, r, room, "") + `</Release>`)
			}
			return o.String()
		})
		section(fx, "Restrictions", func(room int, rs func(func(Night) (string, bool)) []run) string {
			var o strings.Builder
			for _, r := range rs(func(n Night) (string, bool) { return strconv.Itoa(n.MinStay), n.MinStay > 0 }) {
				o.WriteString(`<Restriction Type="MinimumStay"><Dates><Date From="` + r.from + `" To="` + r.to + `"/></Dates><LengthOfStay MinNights="` + r.key +
					`"/><RoomTypes><RoomType Code="` + strconv.Itoa(room) + `"/></RoomTypes></Restriction>`)
			}
			for _, typ := range []string{"CheckinDays", "CheckoutDays"} {
				for _, r := range rs(func(n Night) (string, bool) {
					if typ == "CheckinDays" {
						return n.NoCheckin, n.NoCheckin != ""
					}
					return n.NoCheckout, n.NoCheckout != ""
				}) {
					o.WriteString(`<Restriction Type="` + typ + `"><Dates><Date From="` + r.from + `" To="` + r.to + `"/></Dates><RoomTypes><RoomType Code="` +
						strconv.Itoa(room) + `"/></RoomTypes><ApplicationDays WeekDays="` + esc(r.key) + `"/></Restriction>`)
				}
			}
			return o.String()
		})
		b.WriteString(`</Contract>`)
	}
	b.WriteString(`</Contracts></Hotel></Hotels>`)
	return b.String(), "", ""
}

// target is one validated element: the nights it covers.
type target struct {
	rooms []int
	dates []string
}

func atoi(s string) (int, bool) {
	n, err := strconv.Atoi(strings.TrimSpace(s))
	return n, err == nil
}

// resolve validates the dates, rooms and boards of one element against c.
func resolve(c *Contract, sc xScope, label string) (target, string, string) {
	var t target
	if len(sc.Dates) == 0 {
		return t, CodeInvalid, label + ": no Date"
	}
	for _, d := range sc.Dates {
		_, okF := parseDay(d.From)
		_, okT := parseDay(d.To)
		if !okF || !okT || d.From > d.To {
			return t, CodeInvalid, label + ": invalid date range " + d.From + ".." + d.To
		}
		if d.From < c.SeasonFrom || d.To > c.SeasonTo {
			return t, CodeOutsideSeason, label + ": " + d.From + ".." + d.To + " is outside the season " + c.SeasonFrom + ".." + c.SeasonTo
		}
		t.dates = append(t.dates, days(d.From, d.To)...)
	}
	if len(sc.Rooms) == 0 {
		for _, r := range c.Rooms {
			t.rooms = append(t.rooms, r.Code)
		}
	}
	for _, rc := range sc.Rooms {
		n, ok := atoi(rc.Code)
		found := false
		for _, r := range c.Rooms {
			if ok && r.Code == n {
				found = true
			}
		}
		if !found {
			return t, CodeUnknownCode, label + ": room type " + rc.Code + " is not in contract " + strconv.Itoa(c.Code)
		}
		t.rooms = append(t.rooms, n)
	}
	for _, bc := range sc.Boards {
		n, ok := atoi(bc.Code)
		found := false
		for _, b := range c.Boards {
			if ok && b.Code == n {
				found = true
			}
		}
		if !found {
			return t, CodeUnknownCode, label + ": board " + bc.Code + " is not in contract " + strconv.Itoa(c.Code)
		}
	}
	return t, "", ""
}

func (s *Server) update(r *http.Request, contracts []xUpdContract) (code, text string) {
	if len(contracts) != 1 {
		return "JP_ITEMS_MAX", "Max items exceeded"
	}
	uc := contracts[0]
	cc, _ := atoi(uc.Code)

	s.mu.Lock()
	var c *Contract
	for i := range s.hotels {
		for j := range s.hotels[i].Contracts {
			if s.hotels[i].Contracts[j].Code == cc {
				c = &s.hotels[i].Contracts[j]
			}
		}
	}
	if c == nil || c.ReadOnly {
		s.mu.Unlock()
		return CodeUnknownCode, "unknown or read-only contract " + uc.Code
	}
	if s.running[cc] > 0 {
		s.mu.Unlock()
		return "PARALLEL_UPDATE", "Parallel update not allowed. Wait until old requests have finished."
	}
	s.running[cc]++
	hold := s.hold
	s.mu.Unlock()
	defer func() {
		s.mu.Lock()
		s.running[cc]--
		s.mu.Unlock()
	}()
	if hold != nil {
		select {
		case <-hold:
		case <-r.Context().Done():
		}
	}

	s.mu.Lock()
	defer s.mu.Unlock()
	if uc.Rates != nil || uc.Supps != nil || uc.Offers != nil || uc.Additional != nil {
		return CodeInvalid, "rates, supplements, offers and additional info are not modelled by the fake"
	}
	var apply []func()
	set := func(t target, f func(n *Night)) {
		apply = append(apply, func() {
			for _, room := range t.rooms {
				for _, d := range t.dates {
					k := nightKey{cc, room, d}
					n := s.nights[k]
					f(&n)
					s.nights[k] = n
				}
			}
		})
	}
	for i, a := range uc.Allotments {
		label := "allotment " + strconv.Itoa(i+1)
		t, code, text := resolve(c, a.xScope, label)
		if code != "" {
			return code, text
		}
		if a.Total == nil && a.Base == nil && a.Free == nil {
			return CodeInvalid, label + ": TotalAvailable, BaseAllotment or FreeSales is required"
		}
		if a.Total != nil && (a.Base != nil || a.Free != nil) {
			return CodeInvalid, label + ": TotalAvailable cannot be combined with BaseAllotment or FreeSales"
		}
		var total, base int
		var free bool
		var ok bool
		if a.Total != nil {
			if total, ok = atoi(*a.Total); !ok || total < 0 {
				return CodeInvalid, label + ": TotalAvailable " + *a.Total + " is not a non-negative number"
			}
		}
		if a.Base != nil {
			if base, ok = atoi(*a.Base); !ok || base < 0 {
				return CodeInvalid, label + ": BaseAllotment " + *a.Base + " is not a non-negative number"
			}
			for _, room := range t.rooms {
				for _, d := range t.dates {
					if used := s.nights[nightKey{cc, room, d}].Used; base < used {
						return CodeInvalid, label + ": BaseAllotment " + strconv.Itoa(base) + " is below the " + strconv.Itoa(used) + " sold on " + d
					}
				}
			}
		}
		if a.Free != nil {
			v, err := strconv.ParseBool(*a.Free)
			if err != nil {
				return CodeInvalid, label + ": FreeSales " + *a.Free + " is not a boolean"
			}
			free = v
		}
		set(t, func(n *Night) {
			n.Allotment = true
			switch {
			case a.Total != nil:
				n.Base = n.Used + total
			default:
				if a.Base != nil {
					n.Base = base
				}
				if a.Free != nil {
					n.FreeSales = free
				}
			}
		})
	}
	for i, x := range uc.StopSales {
		label := "stop sale " + strconv.Itoa(i+1)
		t, code, text := resolve(c, x.xScope, label)
		if code != "" {
			return code, text
		}
		action := x.Action
		if action != "Close" && action != "Open" && action != "OnRequest" {
			return CodeInvalid, label + ": action \"" + action + "\" is not Close, Open or OnRequest"
		}
		set(t, func(n *Night) {
			if action == "Open" {
				n.StopSale = ""
			} else {
				n.StopSale = action
			}
		})
	}
	for i, x := range uc.Releases {
		label := "release " + strconv.Itoa(i+1)
		t, code, text := resolve(c, x.xScope, label)
		if code != "" {
			return code, text
		}
		d, ok := atoi(x.Days)
		if !ok || d < 0 {
			return CodeInvalid, label + ": Days " + x.Days + " is not a non-negative number"
		}
		set(t, func(n *Night) { n.Release = d })
	}
	for i, x := range uc.Restrictions {
		label := "restriction " + strconv.Itoa(i+1)
		t, code, text := resolve(c, x.xScope, label)
		if code != "" {
			return code, text
		}
		switch x.Type {
		case "MinimumStay":
			if x.LoS == nil || x.LoS.MinNights == nil {
				return CodeInvalid, label + ": LengthOfStay MinNights is required"
			}
			m, ok := atoi(*x.LoS.MinNights)
			if !ok || m < 0 {
				return CodeInvalid, label + ": MinNights " + *x.LoS.MinNights + " is not a non-negative number"
			}
			set(t, func(n *Night) { n.MinStay = m })
		case "CheckinDays", "CheckoutDays":
			if x.Days == nil || !weekDays(x.Days.WeekDays) {
				return CodeInvalid, label + ": ApplicationDays WeekDays must be seven characters of X or -"
			}
			wd, typ := x.Days.WeekDays, x.Type
			if wd == "-------" {
				wd = ""
			}
			set(t, func(n *Night) {
				if typ == "CheckinDays" {
					n.NoCheckin = wd
				} else {
					n.NoCheckout = wd
				}
			})
		default:
			return CodeInvalid, label + ": type \"" + x.Type + "\" is not modelled by the fake"
		}
	}
	for _, f := range apply {
		f()
	}
	return "", ""
}

func weekDays(s string) bool {
	if len(s) != 7 {
		return false
	}
	return strings.Trim(s, "X-") == ""
}
