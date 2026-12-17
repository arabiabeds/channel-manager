package main_test

import (
	"strings"
	"testing"

	"github.com/arabiabeds/channel-manager/internal/juniper/extranettest"
)

// The built binary: exit codes, stderr and that nothing is written.
func TestBinaryJuniperHotel(t *testing.T) {
	bin := buildBinary(t)
	srv := extranettest.New()
	defer srv.Close()
	srv.AddHotel(extranettest.Hotel{Code: 125, JPCode: "JP046300", Name: "H", Contracts: []extranettest.Contract{{
		Code: 177, Name: "C", Currency: "USD", Active: true, SeasonFrom: "2026-01-01", SeasonTo: "2026-12-31",
		Rooms: []extranettest.Room{{Code: 5, Name: "Double", MaxPaxes: 2}}, Boards: []extranettest.Board{{Code: 2, Name: "BB"}},
	}}})
	srv.SetNight(177, 5, "2026-03-01", extranettest.Night{Allotment: true, Base: 6, Used: 1, StopSale: "Close"})
	env := []string{"JUNIPER_DM_URL=" + srv.URL + "/WebServiceJPDM/JPDataManagement.asmx", "JUNIPER_EMAIL=" + extranettest.Email, "JUNIPER_PASSWORD=" + extranettest.Password}

	r := run(t, bin, env, "juniper-hotel", "125", "2026-03-01", "2026-03-02")
	if r.code != 0 || !strings.Contains(r.output, "contract 177") || !strings.Contains(r.output, "Close") {
		t.Errorf("ok run: exit %d\n%s", r.code, r.output)
	}

	r = run(t, bin, env[:2], "juniper-hotel", "125", "2026-03-01", "2026-03-02")
	if r.code == 0 || !strings.Contains(r.output, "JUNIPER_PASSWORD") {
		t.Errorf("missing password env: exit %d\n%s", r.code, r.output)
	}
	r = run(t, bin, env, "juniper-hotel", "125", "2026-03-02", "2026-03-01")
	if r.code == 0 {
		t.Errorf("from after to: exit 0\n%s", r.output)
	}

	srv.FailNext("ExtranetHotelList", "INVALID_USER_OR_PASSWORD", "Login fails "+extranettest.Password)
	r = run(t, bin, env, "juniper-hotel", "125", "2026-03-01", "2026-03-02")
	if r.code == 0 || strings.Contains(r.output, extranettest.Password) || strings.Contains(r.output, "secret") {
		t.Errorf("login failure: exit %d\n%s", r.code, r.output)
	}
	srv.FailNextHTTP("ExtranetHotelRates", 500, `<Login Email="x" Password="fake-Pw&amp;&lt;&quot;secret&gt;"/>`)
	r = run(t, bin, env, "juniper-hotel", "125", "2026-03-01", "2026-03-02")
	if r.code == 0 || strings.Contains(r.output, "secret") {
		t.Errorf("rates failure echoing the request: exit %d, output shows the password:\n%s", r.code, r.output)
	}
	for _, q := range srv.Requests() {
		if q.Op == "ExtranetHotelRatesUpdate" {
			t.Errorf("binary sent an update: %s", q.Body)
		}
	}
}
