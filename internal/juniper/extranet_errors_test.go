package juniper_test

import (
	"context"
	"errors"
	"net"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/arabiabeds/channel-manager/internal/juniper"
)

var sentinels = []error{juniper.ErrRetry, juniper.ErrNeedsHuman, juniper.ErrRejected}

// assertClass checks the Kind and that exactly one sentinel matches.
func assertClass(t *testing.T, name string, err error, kind juniper.Kind, sentinel error) {
	t.Helper()
	if err == nil {
		t.Errorf("%s: no error", name)
		return
	}
	if k := kindOf(err); k != kind {
		t.Errorf("%s: kind %v, want %v (%v)", name, k, kind, err)
	}
	for _, s := range sentinels {
		if errors.Is(err, s) != (s == sentinel) {
			t.Errorf("%s: errors.Is(%v) = %t (%v)", name, s, errors.Is(err, s), err)
		}
	}
}

func juniperError(code, text string) map[string]reply {
	return map[string]reply{"": {body: updateRS(errorsXML(code, text))}}
}

// Juniper answers HTTP 200 with <Errors>; the code decides the class.
func TestExtranetErrorCodes(t *testing.T) {
	cases := []struct {
		code     string
		kind     juniper.Kind
		sentinel error
	}{
		{"PARALLEL_UPDATE", juniper.KindBusy, juniper.ErrRetry},
		{"IP_NOT_REGISTERED", juniper.KindAccess, juniper.ErrNeedsHuman},
		{"INVALID_USER_OR_PASSWORD", juniper.KindAccess, juniper.ErrNeedsHuman},
		{"JP_ITEMS_MAX", juniper.KindRejected, juniper.ErrRejected},
		{"JP_ZEROPRICE_NOT_VALID", juniper.KindRejected, juniper.ErrRejected},
		{"SOMETHING_NEW", juniper.KindRejected, juniper.ErrRejected},
		{"FAKE_OUTSIDE_SEASON", juniper.KindRejected, juniper.ErrRejected},
		{"", juniper.KindRejected, juniper.ErrRejected},
	}
	for _, c := range cases {
		srv := newScripted(t, juniperError(c.code, "text of "+c.code))
		ex := juniper.NewExtranet(srv.URL, testEmail, plainPassword, srv.Client())
		_, err := ex.UpdateContract(context.Background(), contract177(), juniper.ExtranetUpdate{
			Releases: []juniper.Release{{Days: 1, RoomTypes: []int{5}, Dates: []juniper.DateRange{{From: "2020-01-01", To: "2020-01-01"}}}}})
		assertClass(t, c.code, err, c.kind, c.sentinel)
		var je *juniper.Error
		if errors.As(err, &je) && (je.Code != c.code || je.Op != "rates update" || !strings.Contains(je.Error(), strings.TrimSpace("text of "+c.code))) {
			t.Errorf("%s: error %+v / %q", c.code, je, je.Error())
		}
		// Reads classify the same way.
		_, err = ex.HotelList(context.Background(), 125)
		assertClass(t, c.code+" (list)", err, c.kind, c.sentinel)
	}
}

// The documentation's own error answers.
func TestExtranetErrorDocumentationFixtures(t *testing.T) {
	for file, want := range map[string]struct {
		kind juniper.Kind
		s    error
		code string
	}{
		"extranet_hotel_rates_update_response_error.xml": {juniper.KindRejected, juniper.ErrRejected, "JP_ZEROPRICE_NOT_VALID"},
		"extranet_certification_parallel_updates.xml":    {juniper.KindBusy, juniper.ErrRetry, "PARALLEL_UPDATE"},
		"extranet_read_booking_response_error.xml":       {juniper.KindAccess, juniper.ErrNeedsHuman, "INVALID_USER_OR_PASSWORD"},
	} {
		srv := newScripted(t, map[string]reply{"": {body: string(fixture(t, file))}})
		ex := juniper.NewExtranet(srv.URL, testEmail, plainPassword, srv.Client())
		_, err := ex.UpdateContract(context.Background(), contract177(), juniper.ExtranetUpdate{
			Releases: []juniper.Release{{Days: 1, RoomTypes: []int{5}, Dates: []juniper.DateRange{{From: "2020-01-01", To: "2020-01-01"}}}}})
		assertClass(t, file, err, want.kind, want.s)
		var je *juniper.Error
		if errors.As(err, &je) && je.Code != want.code {
			t.Errorf("%s: code %q", file, je.Code)
		}
	}
}

// Several errors: access wins over everything.
func TestExtranetErrorSeveralCodes(t *testing.T) {
	body := updateRS(`<Errors><Error Code="JP_ZEROPRICE_NOT_VALID"><Text>a</Text></Error><Error Code="IP_NOT_REGISTERED"><Text>b</Text></Error></Errors>`)
	srv := newScripted(t, map[string]reply{"": {body: body}})
	_, err := juniper.NewExtranet(srv.URL, testEmail, plainPassword, srv.Client()).HotelList(context.Background(), 125)
	assertClass(t, "rejected+ip", err, juniper.KindAccess, juniper.ErrNeedsHuman)
}

// Errors in the documented attribute and chardata shapes are found too.
func TestExtranetErrorShapes(t *testing.T) {
	for name, errs := range map[string]string{
		"Text attribute": `<Errors><Error Code="PARALLEL_UPDATE" Text="busy"/></Errors>`,
		"chardata":       `<Errors><Error Code="PARALLEL_UPDATE">busy</Error></Errors>`,
	} {
		srv := newScripted(t, map[string]reply{"": {body: updateRS(errs)}})
		_, err := juniper.NewExtranet(srv.URL, testEmail, plainPassword, srv.Client()).HotelList(context.Background(), 125)
		assertClass(t, name, err, juniper.KindBusy, juniper.ErrRetry)
	}
}

func TestExtranetErrorHTTPStatus(t *testing.T) {
	for _, c := range []struct {
		status   int
		kind     juniper.Kind
		sentinel error
	}{
		{500, juniper.KindUnavailable, juniper.ErrRetry},
		{502, juniper.KindUnavailable, juniper.ErrRetry},
		{503, juniper.KindUnavailable, juniper.ErrRetry},
		{504, juniper.KindUnavailable, juniper.ErrRetry},
		{408, juniper.KindUnavailable, juniper.ErrRetry},
		{429, juniper.KindUnavailable, juniper.ErrRetry},
		{401, juniper.KindAccess, juniper.ErrNeedsHuman},
		{403, juniper.KindAccess, juniper.ErrNeedsHuman},
		{404, juniper.KindAccess, juniper.ErrNeedsHuman},
	} {
		srv := newScripted(t, map[string]reply{"": {status: c.status, body: "status body"}})
		_, err := juniper.NewExtranet(srv.URL, testEmail, plainPassword, srv.Client()).HotelRates(context.Background(), 125, 177, "2026-01-01", "2026-01-02")
		assertClass(t, http.StatusText(c.status), err, c.kind, c.sentinel)
		var je *juniper.Error
		if errors.As(err, &je) && je.Status != c.status {
			t.Errorf("%d: Status %d", c.status, je.Status)
		}
	}
	// A 500 SOAP fault (e.g. an unknown SOAPAction) is HTTP 500: retry.
	fault := `<soap:Envelope xmlns:soap="http://schemas.xmlsoap.org/soap/envelope/"><soap:Body><soap:Fault><faultcode>soap:Server</faultcode><faultstring>Server was unable to process request.</faultstring></soap:Fault></soap:Body></soap:Envelope>`
	srv := newScripted(t, map[string]reply{"": {status: 500, body: fault}})
	_, err := juniper.NewExtranet(srv.URL, testEmail, plainPassword, srv.Client()).HotelList(context.Background(), 125)
	assertClass(t, "500 fault", err, juniper.KindUnavailable, juniper.ErrRetry)
	if err != nil && !strings.Contains(err.Error(), "Server was unable to process request.") {
		t.Errorf("fault text missing: %v", err)
	}
}

func TestExtranetErrorTransport(t *testing.T) {
	// Connection refused.
	l, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	addr := l.Addr().String()
	_ = l.Close()
	_, err = juniper.NewExtranet("http://"+addr+"/WebServiceJPDM/DataManagement.asmx", testEmail, plainPassword, nil).HotelList(context.Background(), 125)
	assertClass(t, "refused", err, juniper.KindUnavailable, juniper.ErrRetry)
	assertNoLeak(t, err, plainPassword)

	// Connection closed mid-answer.
	hj := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		c, _, _ := w.(http.Hijacker).Hijack()
		_, _ = c.Write([]byte("HTTP/1.1 200 OK\r\nContent-Length: 1000\r\n\r\n<soap:Envelope"))
		_ = c.Close()
	}))
	defer hj.Close()
	_, err = juniper.NewExtranet(hj.URL, testEmail, plainPassword, hj.Client()).HotelList(context.Background(), 125)
	assertClass(t, "cut", err, juniper.KindUnavailable, juniper.ErrRetry)

	// A timeout of the HTTP client (not of the caller's context) is a retry.
	slow := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		select {
		case <-r.Context().Done():
		case <-time.After(2 * time.Second):
		}
	}))
	defer slow.Close()
	cl := slow.Client()
	cl.Timeout = 100 * time.Millisecond
	_, err = juniper.NewExtranet(slow.URL, testEmail, plainPassword, cl).HotelList(context.Background(), 125)
	assertClass(t, "client timeout", err, juniper.KindUnavailable, juniper.ErrRetry)
}

// A cancelled or expired caller context is returned as such.
func TestExtranetCallerContext(t *testing.T) {
	block := make(chan struct{})
	slow := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		select {
		case <-r.Context().Done():
		case <-block:
		}
	}))
	defer slow.Close()
	defer close(block)
	ex := juniper.NewExtranet(slow.URL, testEmail, plainPassword, slow.Client())

	ctx, cancel := context.WithCancel(context.Background())
	go func() { time.Sleep(50 * time.Millisecond); cancel() }()
	_, err := ex.HotelList(ctx, 125)
	if !errors.Is(err, context.Canceled) {
		t.Errorf("cancelled: %v (%T)", err, err)
	}
	for _, s := range sentinels {
		if errors.Is(err, s) {
			t.Errorf("cancelled context matches %v", s)
		}
	}

	ctx2, cancel2 := context.WithTimeout(context.Background(), 50*time.Millisecond)
	defer cancel2()
	_, err = ex.UpdateContract(ctx2, contract177(), juniper.ExtranetUpdate{
		Releases: []juniper.Release{{Days: 1, RoomTypes: []int{5}, Dates: []juniper.DateRange{{From: "2020-01-01", To: "2020-01-01"}}}}})
	if !errors.Is(err, context.DeadlineExceeded) {
		t.Errorf("deadline: %v (%T)", err, err)
	}

	// Already cancelled before the call.
	ctx3, cancel3 := context.WithCancel(context.Background())
	cancel3()
	_, err = ex.HotelRates(ctx3, 125, 177, "2026-01-01", "2026-01-01")
	if !errors.Is(err, context.Canceled) {
		t.Errorf("pre-cancelled: %v", err)
	}
}

func TestExtranetKindString(t *testing.T) {
	for k, s := range map[juniper.Kind]string{juniper.KindInvalid: "invalid", juniper.KindBusy: "busy", juniper.Kind(99): "Kind(99)"} {
		if k.String() != s {
			t.Errorf("%d: %q", k, k.String())
		}
	}
	var unknown error = &juniper.Error{Kind: juniper.Kind(99)}
	for _, s := range sentinels {
		if errors.Is(unknown, s) {
			t.Errorf("unknown kind matches %v", s)
		}
	}
}

// --- the password never appears in an error ---

// leakServers answers every request in a way that could carry the password.
func leakAnswers(pw string) map[string]map[string]reply {
	esc := leakForms(pw)[len(leakForms(pw))-1]
	return map[string]map[string]reply{
		"error text":                  {"": {body: updateRS(errorsXML("JP_X", "Login "+pw+" refused"))}},
		"error text, escaped echo":    {"": {body: updateRS(errorsXML("JP_X", `<Login Password="`+esc+`"/> is invalid`))}},
		"error code":                  {"": {body: updateRS(`<Errors><Error Code="` + esc + `"><Text>x</Text></Error></Errors>`)}},
		"200 soap fault":              {"": {body: `<soap:Envelope xmlns:soap="http://schemas.xmlsoap.org/soap/envelope/"><soap:Body><soap:Fault><faultcode>soap:Client</faultcode><faultstring>bad ` + esc + `</faultstring></soap:Fault></soap:Body></soap:Envelope>`}},
		"500 soap fault":              {"": {status: 500, body: `<soap:Envelope xmlns:soap="http://schemas.xmlsoap.org/soap/envelope/"><soap:Body><soap:Fault><faultcode>soap:Client</faultcode><faultstring>bad ` + esc + `</faultstring></soap:Fault></soap:Body></soap:Envelope>`}},
		"500 plain body raw":          {"": {status: 500, body: "request was Password=" + pw}},
		"500 echo of the request XML": {"": {status: 500, body: `<html><pre>&lt;Login Email="x" Password="` + esc + `"/&gt;</pre></html>`}},
		"500 echo, xml-escaped":       {"": {status: 500, body: `<Login Password="` + esc + `"/>`}},
		"404 body":                    {"": {status: 404, body: pw}},
		"error text cut at 500":       {"": {body: updateRS(errorsXML("JP_X", strings.Repeat("x", 495)+pw))}},
		"500 body cut at 500":         {"": {status: 500, body: strings.Repeat("x", 495) + pw}},
		"fault string cut at 500":     {"": {body: `<soap:Envelope xmlns:soap="http://schemas.xmlsoap.org/soap/envelope/"><soap:Body><soap:Fault><faultcode>c</faultcode><faultstring>` + strings.Repeat("x", 495) + esc + `</faultstring></soap:Fault></soap:Body></soap:Envelope>`}},
		"unreadable answer":           {"": {body: listRS(`<Hotels><Hotel Code="` + esc + `"/></Hotels>`)}},
		"warning on an error":         {"": {body: updateRS(`<Warnings><Warning Code="W"><Text>` + esc + `</Text></Warning></Warnings>` + errorsXML("JP_X", "x"))}},
	}
}

// runLeak calls the three operations against every leaking answer and
// passes each error to check.
func runLeak(t *testing.T, check func(t *testing.T, err error, pw string)) {
	for _, pw := range []string{plainPassword, specialPassword} {
		for name, by := range leakAnswers(pw) {
			srv := newScripted(t, by)
			ex := juniper.NewExtranet(srv.URL, testEmail, pw, srv.Client())
			_, err := ex.HotelList(context.Background(), 125)
			t.Run(name+"/list/"+pw, func(t *testing.T) { check(t, err, pw) })
			_, err = ex.HotelRates(context.Background(), 125, 177, "2026-01-01", "2026-01-01")
			t.Run(name+"/rates/"+pw, func(t *testing.T) { check(t, err, pw) })
			_, err = ex.UpdateContract(context.Background(), contract177(), juniper.ExtranetUpdate{
				Releases: []juniper.Release{{Days: 1, RoomTypes: []int{5}, Dates: []juniper.DateRange{{From: "2020-01-01", To: "2020-01-01"}}}}})
			t.Run(name+"/update/"+pw, func(t *testing.T) { check(t, err, pw) })
		}
	}
}

// The message of the returned error (what logs and the subcommand print).
func TestExtranetPasswordNeverInErrorMessage(t *testing.T) {
	runLeak(t, func(t *testing.T, err error, pw string) {
		if err == nil {
			t.Fatal("no error")
		}
		for _, f := range leakForms(pw) {
			if strings.Contains(err.Error(), f) {
				t.Errorf("password (form %q) in the error message: %s", f, err.Error())
			}
		}
	})
}

// Every error reachable with errors.Unwrap / errors.As (a caller may log
// the *jk.HTTPError or *jk.Fault it finds there).
func TestExtranetPasswordNeverInUnwrappedCause(t *testing.T) {
	runLeak(t, assertNoLeak)
}

// A partial password is still a leak: no 8-character piece of it may appear.
func TestExtranetPasswordNoPartialLeakAtExcerptCut(t *testing.T) {
	pw := plainPassword
	for name, by := range map[string]map[string]reply{
		"500 body":     {"": {status: 500, body: strings.Repeat("x", 490) + pw}},
		"fault string": {"": {body: `<soap:Envelope xmlns:soap="http://schemas.xmlsoap.org/soap/envelope/"><soap:Body><soap:Fault><faultcode>c</faultcode><faultstring>` + strings.Repeat("x", 490) + pw + `</faultstring></soap:Fault></soap:Body></soap:Envelope>`}},
		"error text":   {"": {body: updateRS(errorsXML("JP_X", strings.Repeat("x", 490)+pw))}},
	} {
		srv := newScripted(t, by)
		_, err := juniper.NewExtranet(srv.URL, testEmail, pw, srv.Client()).HotelList(context.Background(), 125)
		if err == nil {
			t.Fatalf("%s: no error", name)
		}
		for e := err; e != nil; e = errors.Unwrap(e) {
			if strings.Contains(e.Error(), pw[:8]) {
				t.Errorf("%s: a piece of the password (%q) is in %T: ...%s", name, pw[:8], e, tail(e.Error(), 40))
			}
		}
	}
}

func tail(s string, n int) string {
	if len(s) <= n {
		return s
	}
	return s[len(s)-n:]
}

// The local validation errors never contain the password either (they don't
// see it, but the contract and update come from callers).
func TestExtranetPasswordNotInWrongLogin(t *testing.T) {
	srv := newScripted(t, map[string]reply{"": {body: string(fixture(t, "extranet_read_booking_response_error.xml"))}})
	_, err := juniper.NewExtranet(srv.URL, testEmail, plainPassword, srv.Client()).HotelList(context.Background(), 125)
	assertClass(t, "login", err, juniper.KindAccess, juniper.ErrNeedsHuman)
	assertNoLeak(t, err, plainPassword)
}
