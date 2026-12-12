package juniper_test

import (
	"context"
	"encoding/xml"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/arabiabeds/channel-manager/internal/juniper"
)

const (
	stopSaleSOAPAction = "http://www.juniper.es/webservice/2007/HotelStopSaleUpdate"
	stopSaleOK         = `<soap:Envelope xmlns:soap="http://schemas.xmlsoap.org/soap/envelope/"><soap:Body><HotelStopSaleUpdateResponse xmlns="http://www.juniper.es/webservice/2007/"><HotelStopSaleUpdateRS IntCode="abc" TimeStamp="2026-01-01T00:00:00"/></HotelStopSaleUpdateResponse></soap:Body></soap:Envelope>`
	stopSaleErrors     = `<soap:Envelope xmlns:soap="http://schemas.xmlsoap.org/soap/envelope/"><soap:Body><HotelStopSaleUpdateResponse xmlns="http://www.juniper.es/webservice/2007/"><HotelStopSaleUpdateRS IntCode="abc" TimeStamp="2026-01-01T00:00:00"><Errors><Error Code="IP_NOT_REGISTERED"><Text>not allowed</Text></Error></Errors></HotelStopSaleUpdateRS></HotelStopSaleUpdateResponse></soap:Body></soap:Envelope>`
	stopSaleFault      = `<soap:Envelope xmlns:soap="http://schemas.xmlsoap.org/soap/envelope/"><soap:Body><soap:Fault><faultcode>soap:Server</faultcode><faultstring>Server was unable to process request</faultstring></soap:Fault></soap:Body></soap:Envelope>`
	stopSaleOtherRS    = `<soap:Envelope xmlns:soap="http://schemas.xmlsoap.org/soap/envelope/"><soap:Body><HotelAvailResponse xmlns="http://www.juniper.es/webservice/2007/"><HotelAvailRS IntCode="abc" TimeStamp="2026-01-01T00:00:00"/></HotelAvailResponse></soap:Body></soap:Envelope>`
	stopSaleHTML       = `<!DOCTYPE html><html><head><title>Maintenance</title></head><body><p>Down for maintenance</p></body></html>`

	ssEmail    = `ops&<"desk>@example.invalid`
	ssPassword = `Pw&<"Secret>-4417`
)

// xnode is a generic XML element.
type xnode struct {
	XMLName xml.Name
	Attrs   []xml.Attr `xml:",any,attr"`
	Nodes   []xnode    `xml:",any"`
	Text    string     `xml:",chardata"`
}

// all returns every descendant (and n itself) whose local name is local, in document order.
func (n xnode) all(local string) []xnode {
	var out []xnode
	if n.XMLName.Local == local {
		out = append(out, n)
	}
	for _, c := range n.Nodes {
		out = append(out, c.all(local)...)
	}
	return out
}

// val returns the attribute named name, or else the text of a direct child element named name.
func (n xnode) val(name string) (string, bool) {
	for _, a := range n.Attrs {
		if a.Name.Local == name {
			return a.Value, true
		}
	}
	for _, c := range n.Nodes {
		if c.XMLName.Local == name {
			return strings.TrimSpace(c.Text), true
		}
	}
	return "", false
}

type ssCapture struct {
	Method, SOAPAction string
	Body               []byte
}

type ssServer struct {
	*httptest.Server
	mu   sync.Mutex
	reqs []ssCapture
}

func newSSServer(t *testing.T, status int, body string) *ssServer {
	t.Helper()
	s := &ssServer{}
	s.Server = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		b, _ := io.ReadAll(r.Body)
		s.mu.Lock()
		s.reqs = append(s.reqs, ssCapture{Method: r.Method, SOAPAction: r.Header.Get("SOAPAction"), Body: b})
		s.mu.Unlock()
		if strings.HasPrefix(body, "<!DOCTYPE html") {
			w.Header().Set("Content-Type", "text/html")
		} else {
			w.Header().Set("Content-Type", "text/xml; charset=utf-8")
		}
		w.WriteHeader(status)
		_, _ = io.WriteString(w, body)
	}))
	t.Cleanup(s.Close)
	return s
}

func (s *ssServer) captured() []ssCapture {
	s.mu.Lock()
	defer s.mu.Unlock()
	return append([]ssCapture(nil), s.reqs...)
}

func ssCtx(t *testing.T) context.Context {
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	t.Cleanup(cancel)
	return ctx
}

func sampleReq() juniper.StopSaleRequest {
	return juniper.StopSaleRequest{
		HotelCode: 2261, ContractType: "", Close: true,
		Items: []juniper.StopSaleItem{
			{RoomTypeCode: 195171, Ranges: [][2]string{{"2026-09-24", "2026-09-26"}, {"2026-09-28", "2026-09-28"}}},
			{RoomTypeCode: 195172, Ranges: [][2]string{{"2026-10-01", "2026-10-03"}}},
		},
	}
}

func parseEnvelope(t *testing.T, body []byte) xnode {
	t.Helper()
	var root xnode
	if err := xml.Unmarshal(body, &root); err != nil {
		t.Fatalf("request body is not XML: %v\n%s", err, body)
	}
	return root
}

func mustVal(t *testing.T, n xnode, name, want string) {
	t.Helper()
	got, ok := n.val(name)
	if !ok {
		t.Errorf("<%s> has no %s", n.XMLName.Local, name)
		return
	}
	if got != want {
		t.Errorf("<%s> %s = %q; want %q", n.XMLName.Local, name, got, want)
	}
}

func TestStopSaleRequestShape(t *testing.T) {
	for _, doClose := range []bool{true, false} {
		action := "Open"
		if doClose {
			action = "Close"
		}
		t.Run(action, func(t *testing.T) {
			srv := newSSServer(t, 200, stopSaleOK)
			c := juniper.NewStopSale(srv.URL, ssEmail, ssPassword, srv.Client())
			req := sampleReq()
			req.Close = doClose
			if err := c.Update(ssCtx(t), req); err != nil {
				t.Fatalf("Update: %v", err)
			}
			got := srv.captured()
			if len(got) != 1 {
				t.Fatalf("%d requests; want 1", len(got))
			}
			r := got[0]
			if r.Method != http.MethodPost {
				t.Errorf("method = %s; want POST", r.Method)
			}
			if a := strings.Trim(r.SOAPAction, `"`); a != stopSaleSOAPAction {
				t.Errorf("SOAPAction = %q; want %q", r.SOAPAction, stopSaleSOAPAction)
			}
			root := parseEnvelope(t, r.Body)

			logins := root.all("Login")
			if len(logins) != 1 {
				t.Fatalf("%d Login elements; want 1", len(logins))
			}
			mustVal(t, logins[0], "Email", ssEmail)
			mustVal(t, logins[0], "Password", ssPassword)

			rqs := root.all("HotelStopSaleUpdateRequest")
			if len(rqs) != 1 {
				t.Fatalf("%d HotelStopSaleUpdateRequest elements; want 1", len(rqs))
			}
			mustVal(t, rqs[0], "HotelCode", "2261")
			mustVal(t, rqs[0], "ContractType", "Allotment")

			sales := rqs[0].all("StopSale")
			if len(sales) != len(req.Items) {
				t.Fatalf("%d StopSale elements; want %d", len(sales), len(req.Items))
			}
			for i, s := range sales {
				item := req.Items[i]
				mustVal(t, s, "Action", action)
				mustVal(t, s, "SecuredAllotment", "false")
				mustVal(t, s, "GuaranteeAllotment", "true")
				mustVal(t, s, "ApplyToCheckinDate", "false")
				rts := s.all("RoomType")
				if len(rts) != 1 {
					t.Errorf("StopSale %d: %d RoomType; want 1", i, len(rts))
				} else {
					mustVal(t, rts[0], "Code", map[int]string{0: "195171", 1: "195172"}[i])
				}
				dates := s.all("Date")
				if len(dates) != len(item.Ranges) {
					t.Errorf("StopSale %d: %d Date; want %d", i, len(dates), len(item.Ranges))
					continue
				}
				for j, d := range dates {
					mustVal(t, d, "From", item.Ranges[j][0])
					mustVal(t, d, "To", item.Ranges[j][1])
				}
			}
		})
	}
}

func TestStopSaleContractTypeGiven(t *testing.T) {
	srv := newSSServer(t, 200, stopSaleOK)
	c := juniper.NewStopSale(srv.URL, ssEmail, ssPassword, srv.Client())
	req := sampleReq()
	req.ContractType = "Release"
	if err := c.Update(ssCtx(t), req); err != nil {
		t.Fatalf("Update: %v", err)
	}
	got := srv.captured()
	if len(got) != 1 {
		t.Fatalf("%d requests", len(got))
	}
	rqs := parseEnvelope(t, got[0].Body).all("HotelStopSaleUpdateRequest")
	if len(rqs) != 1 {
		t.Fatalf("%d HotelStopSaleUpdateRequest", len(rqs))
	}
	mustVal(t, rqs[0], "ContractType", "Release")
}

func TestStopSaleFailures(t *testing.T) {
	cases := []struct {
		name    string
		status  int
		body    string
		mention string
	}{
		{"errors block", 200, stopSaleErrors, "IP_NOT_REGISTERED"},
		{"soap fault 500", 500, stopSaleFault, ""},
		{"plain 500", 500, "internal error", ""},
		{"soap fault 200", 200, stopSaleFault, ""},
		{"html page", 200, stopSaleHTML, ""},
		{"other RS", 200, stopSaleOtherRS, ""},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			srv := newSSServer(t, tc.status, tc.body)
			c := juniper.NewStopSale(srv.URL, ssEmail, ssPassword, srv.Client())
			err := c.Update(ssCtx(t), sampleReq())
			if err == nil {
				t.Fatal("Update returned nil; want error")
			}
			if tc.mention != "" && !strings.Contains(err.Error(), tc.mention) {
				t.Errorf("error %q does not mention %s", err, tc.mention)
			}
			if strings.Contains(err.Error(), ssPassword) {
				t.Errorf("error contains the password: %q", err)
			}
		})
	}
}

func TestStopSaleConnectionRefused(t *testing.T) {
	srv := httptest.NewServer(http.NotFoundHandler())
	url := srv.URL
	srv.Close()
	c := juniper.NewStopSale(url, ssEmail, ssPassword, nil)
	err := c.Update(ssCtx(t), sampleReq())
	if err == nil {
		t.Fatal("Update returned nil; want error")
	}
	if strings.Contains(err.Error(), ssPassword) {
		t.Errorf("error contains the password: %q", err)
	}
}

func TestStopSaleEmptyItems(t *testing.T) {
	srv := newSSServer(t, 200, stopSaleOK)
	c := juniper.NewStopSale(srv.URL, ssEmail, ssPassword, srv.Client())
	req := sampleReq()
	req.Items = nil
	err := c.Update(ssCtx(t), req)
	if err == nil {
		t.Error("Update with no items returned nil; want error")
	} else if strings.Contains(err.Error(), ssPassword) {
		t.Errorf("error contains the password: %q", err)
	}
	if n := len(srv.captured()); n != 0 {
		t.Errorf("%d requests sent; want 0", n)
	}
}
