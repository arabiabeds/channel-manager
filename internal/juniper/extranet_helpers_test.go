package juniper_test

import (
	"bytes"
	"compress/gzip"
	"encoding/xml"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"sort"
	"strings"
	"sync"
	"testing"

	"github.com/arabiabeds/channel-manager/internal/juniper"
)

const (
	nsJP          = "http://www.juniper.es/webservice/2007/"
	nsSOAP        = "http://schemas.xmlsoap.org/soap/envelope/"
	actList       = nsJP + "ExtranetHotelList"
	actRates      = nsJP + "ExtranetHotelRates"
	actUpdate     = nsJP + "ExtranetHotelRatesUpdate"
	testEmail     = "ops@example.invalid"
	plainPassword = "Pl4inSecretPassw0rd"
	// specialPassword has every character XML escapes.
	specialPassword = `p&ss<w>"rd'X9`
)

func fixture(t *testing.T, name string) []byte {
	t.Helper()
	b, err := os.ReadFile("testdata/" + name)
	if err != nil {
		t.Fatal(err)
	}
	return b
}

// captured is one request a scripted server received.
type captured struct {
	Action         string
	AcceptEncoding string
	ContentType    string
	Method         string
	Body           []byte
}

// reply is what a scripted server answers.
type reply struct {
	status int // 0 = 200
	body   string
	gzip   bool
}

// scripted is an httptest server that records requests and answers by SOAPAction.
type scripted struct {
	*httptest.Server
	mu   sync.Mutex
	reqs []captured
	by   map[string]reply // by SOAPAction (unquoted); "" = any
}

func newScripted(t *testing.T, by map[string]reply) *scripted {
	t.Helper()
	s := &scripted{by: by}
	s.Server = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		body, _ := io.ReadAll(r.Body)
		action := strings.Trim(r.Header.Get("SOAPAction"), `"`)
		s.mu.Lock()
		s.reqs = append(s.reqs, captured{Action: action, AcceptEncoding: r.Header.Get("Accept-Encoding"),
			ContentType: r.Header.Get("Content-Type"), Method: r.Method, Body: body})
		rp, ok := s.by[action]
		if !ok {
			rp, ok = s.by[""]
		}
		s.mu.Unlock()
		if !ok {
			http.Error(w, "no scripted answer for "+action, 500)
			return
		}
		status := rp.status
		if status == 0 {
			status = 200
		}
		w.Header().Set("Content-Type", "text/xml; charset=utf-8")
		if rp.gzip {
			w.Header().Set("Content-Encoding", "gzip")
			w.WriteHeader(status)
			zw := gzip.NewWriter(w)
			_, _ = io.WriteString(zw, rp.body)
			_ = zw.Close()
			return
		}
		w.WriteHeader(status)
		_, _ = io.WriteString(w, rp.body)
	}))
	t.Cleanup(s.Close)
	return s
}

func (s *scripted) requests() []captured {
	s.mu.Lock()
	defer s.mu.Unlock()
	return append([]captured(nil), s.reqs...)
}

// docResponses answers the three operations with the documentation's examples.
func docResponses(t *testing.T) map[string]reply {
	return map[string]reply{
		actList:   {body: string(fixture(t, "extranet_hotel_list_response.xml"))},
		actRates:  {body: string(fixture(t, "extranet_hotel_rates_response.xml"))},
		actUpdate: {body: string(fixture(t, "extranet_hotel_rates_update_response_ok.xml"))},
	}
}

// rsEnvelope wraps inner in the documented answer envelope of op.
func rsEnvelope(op, rs, inner string) string {
	return `<?xml version="1.0" encoding="utf-8"?><soap:Envelope xmlns:soap="http://schemas.xmlsoap.org/soap/envelope/" xmlns:xsi="http://www.w3.org/2001/XMLSchema-instance" xmlns:xsd="http://www.w3.org/2001/XMLSchema"><soap:Body><` +
		op + `Response xmlns="http://www.juniper.es/webservice/2007/"><` + rs + ` Url="https://juniper-uat.bookingengine.es" TimeStamp="2019-10-25T11:46:32.7223098+02:00" IntCode="x">` +
		inner + `</` + rs + `></` + op + `Response></soap:Body></soap:Envelope>`
}

func listRS(inner string) string {
	return rsEnvelope("ExtranetHotelList", "ExtranetHotelListRS", inner)
}
func ratesRS(inner string) string { return rsEnvelope("ExtranetHotelRates", "ExtranetRatesRS", inner) }
func updateRS(inner string) string {
	return rsEnvelope("ExtranetHotelRatesUpdate", "ExtranetRatesUpdRS", inner)
}

func errorsXML(code, text string) string {
	var b strings.Builder
	_ = xml.EscapeText(&b, []byte(text))
	return `<Errors><Error Code="` + code + `"><Text>` + b.String() + `</Text></Error></Errors>`
}

// node is one element of a parsed document, in document order.
type node struct {
	Path  string            // /{ns}local/{ns}local...
	Attrs map[string]string // local attribute name -> value (xmlns excluded)
}

func (n node) attrNames() string {
	var k []string
	for a := range n.Attrs {
		k = append(k, a)
	}
	sort.Strings(k)
	return strings.Join(k, ",")
}

// parseNodes flattens an XML document; comments and text are ignored.
func parseNodes(t *testing.T, b []byte) []node {
	t.Helper()
	d := xml.NewDecoder(bytes.NewReader(b))
	var stack []string
	var out []node
	for {
		tok, err := d.Token()
		if err == io.EOF {
			return out
		}
		if err != nil {
			t.Fatalf("not XML: %v\n%s", err, b)
		}
		switch x := tok.(type) {
		case xml.StartElement:
			stack = append(stack, "{"+x.Name.Space+"}"+x.Name.Local)
			n := node{Path: "/" + strings.Join(stack, "/"), Attrs: map[string]string{}}
			for _, a := range x.Attr {
				if a.Name.Space == "xmlns" || a.Name.Local == "xmlns" {
					continue
				}
				n.Attrs[a.Name.Local] = a.Value
			}
			out = append(out, n)
		case xml.EndElement:
			stack = stack[:len(stack)-1]
		}
	}
}

// dropSubtrees removes every node whose path contains one of the given /{ns}local segments below prefix.
func dropSubtrees(nodes []node, under string, names ...string) []node {
	var out []node
	for _, n := range nodes {
		skip := false
		for _, nm := range names {
			if strings.HasPrefix(n.Path, under+"/{"+nsJP+"}"+nm) {
				skip = true
			}
		}
		if !skip {
			out = append(out, n)
		}
	}
	return out
}

// leakForms is every way the password could be shown: raw and XML-escaped.
func leakForms(pw string) []string {
	var b strings.Builder
	_ = xml.EscapeText(&b, []byte(pw))
	forms := []string{pw}
	if b.String() != pw {
		forms = append(forms, b.String())
	}
	return forms
}

// assertNoLeak checks err's message and every error in its Unwrap chain.
func assertNoLeak(t *testing.T, err error, pw string) {
	t.Helper()
	if err == nil {
		t.Fatal("want an error, got nil")
	}
	seen := 0
	for e := err; e != nil && seen < 20; e = errors.Unwrap(e) {
		seen++
		for _, f := range leakForms(pw) {
			if strings.Contains(e.Error(), f) {
				t.Errorf("password (form %q) in error chain link %d (%T): %s", f, seen, e, e.Error())
			}
		}
	}
}

// kindOf returns the Kind of a *juniper.Error, or 0.
func kindOf(err error) juniper.Kind {
	var e *juniper.Error
	if errors.As(err, &e) {
		return e.Kind
	}
	return 0
}

// contract177 is the documentation's contract 177 (ExtranetHotelList example).
func contract177() juniper.Contract {
	rooms := []juniper.RoomType{}
	for _, c := range []int{5, 171, 206, 207, 208, 209} {
		rooms = append(rooms, juniper.RoomType{Code: c})
	}
	return juniper.Contract{Code: 177, Active: true, ModificationsAllowed: true, Currency: "USD",
		Season: juniper.DateRange{From: "2016-03-07", To: "2020-12-31"}, RoomTypes: rooms,
		Boards: []juniper.Board{{Code: 1}, {Code: 2}, {Code: 3}, {Code: 5}}}
}
