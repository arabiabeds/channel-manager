package main

import (
	"bytes"
	"context"
	"encoding/xml"
	"io"
	"os"
	"strings"
	"testing"

	"github.com/arabiabeds/channel-manager/internal/juniper"
	"github.com/arabiabeds/channel-manager/internal/juniper/extranettest"
)

func hotelFake(t *testing.T) *extranettest.Server {
	t.Helper()
	srv := extranettest.New()
	t.Cleanup(srv.Close)
	rooms := []extranettest.Room{{Code: 5, Name: "Double", PriceByRoom: true, MaxPaxes: 2}, {Code: 171, Name: "Triple", MaxPaxes: 3}}
	srv.AddHotel(extranettest.Hotel{Code: 125, JPCode: "JP046300", Name: "ALLSUN PIL-LARI PLAYA", Contracts: []extranettest.Contract{
		{Code: 177, Name: "General extranet contract", Currency: "USD", Active: true, RecommendedPrices: true,
			SeasonFrom: "2026-01-01", SeasonTo: "2026-12-31", Rooms: rooms, Boards: []extranettest.Board{{Code: 2, Name: "Bed & Breakfast"}, {Code: 3, Name: "Room Only"}}},
		{Code: 178, Name: "Offline", Currency: "USD", ReadOnly: true, SeasonFrom: "2026-01-01", SeasonTo: "2026-12-31", Rooms: rooms},
		{Code: 179, Name: "Next year", Currency: "EUR", Active: true, SeasonFrom: "2027-01-01", SeasonTo: "2027-12-31", Rooms: rooms[:1], Boards: []extranettest.Board{{Code: 3, Name: "Room Only"}}},
	}})
	for _, d := range []string{"2026-03-01", "2026-03-02", "2026-03-03"} {
		srv.SetNight(177, 171, d, extranettest.Night{Allotment: true, Base: 10, Used: 2, Release: 1})
	}
	srv.SetNight(177, 5, "2026-03-02", extranettest.Night{Allotment: true, Base: 4, StopSale: "Close", MinStay: 3, NoCheckin: "----X--"})
	return srv
}

func noUpdates(t *testing.T, srv *extranettest.Server) {
	t.Helper()
	for _, r := range srv.Requests() {
		if r.Op == "ExtranetHotelRatesUpdate" || bytes.Contains(r.Body, []byte("HotelRatesUpdateRQ")) {
			t.Errorf("juniper-hotel sent an update: %s", r.Body)
		}
	}
}

func escaped(s string) string {
	var b strings.Builder
	_ = xml.EscapeText(&b, []byte(s))
	return b.String()
}

func assertNoPassword(t *testing.T, where, s string) {
	t.Helper()
	for _, f := range []string{extranettest.Password, escaped(extranettest.Password)} {
		if strings.Contains(s, f) {
			t.Errorf("password (form %q) in %s:\n%s", f, where, s)
		}
	}
}

// row finds the nights-table row of room for the stretch starting at from.
func row(out, room, from string) []string {
	for _, l := range strings.Split(out, "\n") {
		f := strings.Fields(l)
		if len(f) >= 3 && f[0] == room && f[1] == from {
			return f
		}
	}
	return nil
}

func TestJuniperHotelOutputForMapping(t *testing.T) {
	srv := hotelFake(t)
	ex := juniper.NewExtranet(srv.URL, extranettest.Email, extranettest.Password, srv.Client())
	var out bytes.Buffer
	if err := juniperHotel(context.Background(), []string{"125", "2026-02-28", "2026-03-04"}, ex, &out); err != nil {
		t.Fatalf("juniperHotel: %v\n%s", err, out.String())
	}
	o := out.String()
	for _, want := range []string{
		"hotel 125 JP046300 ALLSUN PIL-LARI PLAYA",
		"contract 177 General extranet contract", "contract 178 Offline", "contract 179 Next year",
		"writable=true", "writable=false", "season=2026-01-01..2026-12-31", "currency=USD",
		"2 Bed & Breakfast", "3 Room Only", "per room", "per person",
	} {
		if !strings.Contains(o, want) {
			t.Errorf("output lacks %q", want)
		}
	}
	// Room 171: allotment 10 base, 2 used, 8 available, release 1, on 03-01..03-03.
	if f := row(o, "171", "2026-03-01"); len(f) < 10 || f[2] != "2026-03-03" || f[3] != "8" || f[4] != "10" || f[5] != "2" || f[7] != "-" || f[8] != "1" {
		t.Errorf("row 171 2026-03-01: %v\n%s", f, o)
	}
	// Room 5: stop sale and allotment on 03-02 only.
	if f := row(o, "5", "2026-03-02"); len(f) < 10 || f[2] != "2026-03-02" || f[3] != "4" || f[7] != "Close" || !strings.Contains(strings.Join(f[9:], " "), "MinimumStay 3") {
		t.Errorf("row 5 2026-03-02: %v\n%s", f, o)
	}
	if f := row(o, "5", "2026-02-28"); len(f) < 10 || f[2] != "2026-03-01" || f[3] != "-" || f[7] != "-" {
		t.Errorf("row 5 2026-02-28: %v\n%s", f, o)
	}
	if !strings.Contains(o, "read-only contract") {
		t.Error("no read-only line")
	}
	if !strings.Contains(o, "outside the season") {
		t.Error("contract 179 (season 2027) not reported as outside the window")
	}
	noUpdates(t, srv)
	// Only contract 177 was read; 178 (read-only) and 179 (outside) were not.
	rates := 0
	for _, r := range srv.Requests() {
		if r.Op == "ExtranetHotelRates" {
			rates++
			if !bytes.Contains(r.Body, []byte(`<Contract Code="177"/>`)) {
				t.Errorf("rates read for another contract: %s", r.Body)
			}
		}
	}
	if rates != 1 {
		t.Errorf("%d rates requests, want 1", rates)
	}
}

// A window partly outside a contract's season is clipped to the season.
func TestJuniperHotelClipsToSeason(t *testing.T) {
	srv := hotelFake(t)
	ex := juniper.NewExtranet(srv.URL, extranettest.Email, extranettest.Password, srv.Client())
	var out bytes.Buffer
	if err := juniperHotel(context.Background(), []string{"125", "2026-12-30", "2027-01-02"}, ex, &out); err != nil {
		t.Fatalf("%v\n%s", err, out.String())
	}
	var dates []string
	for _, r := range srv.Requests() {
		if r.Op == "ExtranetHotelRates" {
			var d struct {
				Date struct {
					From string `xml:"From,attr"`
					To   string `xml:"To,attr"`
				} `xml:"Body>ExtranetHotelRates>HotelRatesRQ>Date"`
				Contract struct {
					Code string `xml:"Code,attr"`
				} `xml:"Body>ExtranetHotelRates>HotelRatesRQ>Hotels>Hotel>Contracts>Contract"`
			}
			_ = xml.Unmarshal(r.Body, &d)
			dates = append(dates, d.Contract.Code+":"+d.Date.From+".."+d.Date.To)
		}
	}
	if strings.Join(dates, " ") != "177:2026-12-30..2026-12-31 179:2027-01-01..2027-01-02" {
		t.Errorf("rates windows %v", dates)
	}
	noUpdates(t, srv)
}

func TestJuniperHotelArguments(t *testing.T) {
	srv := hotelFake(t)
	ex := juniper.NewExtranet(srv.URL, extranettest.Email, extranettest.Password, srv.Client())
	for _, args := range [][]string{
		nil,
		{"125"},
		{"125", "2026-03-01"},
		{"125", "2026-03-01", "2026-03-02", "extra"},
		{"x", "2026-03-01", "2026-03-02"},
		{"0", "2026-03-01", "2026-03-02"},
		{"-125", "2026-03-01", "2026-03-02"},
		{"125", "2026-3-1", "2026-03-02"},
		{"125", "2026-03-01", "2026-02-30"},
		{"125", "01/03/2026", "02/03/2026"},
		{"125", "2026-03-02", "2026-03-01"}, // from after to
		{"125", "2026-01-01", "2027-01-02"}, // 367 nights
		{"125", "2020-01-01", "2030-01-01"},
	} {
		var out bytes.Buffer
		if err := juniperHotel(context.Background(), args, ex, &out); err == nil {
			t.Errorf("%v accepted", args)
		}
	}
	if n := len(srv.Requests()); n != 0 {
		t.Errorf("%d requests sent for invalid arguments", n)
	}
	// 366 nights is the maximum and is accepted.
	var out bytes.Buffer
	if err := juniperHotel(context.Background(), []string{"125", "2026-01-01", "2027-01-01"}, ex, &out); err != nil {
		t.Errorf("366 nights refused: %v", err)
	}
	noUpdates(t, srv)
}

// Errors from Juniper: the hotel list fails -> error; a contract's rates fail ->
// the others are still printed and the command fails. No password anywhere.
func TestJuniperHotelErrorsHideThePassword(t *testing.T) {
	srv := hotelFake(t)
	ex := juniper.NewExtranet(srv.URL, extranettest.Email, extranettest.Password, srv.Client())

	srv.FailNext("ExtranetHotelList", "INVALID_USER_OR_PASSWORD", "Login fails for password "+extranettest.Password)
	var out bytes.Buffer
	err := juniperHotel(context.Background(), []string{"125", "2026-03-01", "2026-03-02"}, ex, &out)
	if err == nil {
		t.Fatal("list failure not returned")
	}
	assertNoPassword(t, "list error", err.Error())
	assertNoPassword(t, "output", out.String())

	for name, fail := range map[string]func(){
		"juniper error": func() {
			srv.FailNext("ExtranetHotelRates", "JP_X", "bad request "+extranettest.Password)
		},
		"HTTP 500 echoing the request": func() {
			srv.FailNextHTTP("ExtranetHotelRates", 500, `<Login Email="x" Password="`+escaped(extranettest.Password)+`"/>`)
		},
		"HTTP 500 raw": func() {
			srv.FailNextHTTP("ExtranetHotelRates", 500, "Password="+extranettest.Password)
		},
	} {
		fail()
		out.Reset()
		err := juniperHotel(context.Background(), []string{"125", "2026-03-01", "2026-03-02"}, ex, &out)
		if err == nil {
			t.Errorf("%s: rates failure not reported", name)
			continue
		}
		if !strings.Contains(out.String(), "contract 178") || !strings.Contains(out.String(), "error:") {
			t.Errorf("%s: output\n%s", name, out.String())
		}
		assertNoPassword(t, name+" error", err.Error())
		assertNoPassword(t, name+" output", out.String())
	}
	noUpdates(t, srv)
}

func TestJuniperHotelUnknownHotel(t *testing.T) {
	srv := hotelFake(t)
	ex := juniper.NewExtranet(srv.URL, extranettest.Email, extranettest.Password, srv.Client())
	var out bytes.Buffer
	err := juniperHotel(context.Background(), []string{"999", "2026-03-01", "2026-03-02"}, ex, &out)
	if err == nil || !strings.Contains(err.Error(), "999") {
		t.Errorf("unknown hotel: %v", err)
	}
}

// runJuniperHotel: environment checks before anything else, then the endpoint
// derived from JUNIPER_DM_URL, the real client and gzip.
func TestRunJuniperHotelEnvironment(t *testing.T) {
	srv := hotelFake(t)
	oldArgs := os.Args
	t.Cleanup(func() { os.Args = oldArgs })
	os.Args = []string{"channel-manager", "juniper-hotel", "125", "2026-03-01", "2026-03-03"}

	for _, env := range [][3]string{
		{"", extranettest.Email, extranettest.Password},
		{srv.URL, "", extranettest.Password},
		{srv.URL, extranettest.Email, ""},
	} {
		t.Setenv("JUNIPER_DM_URL", env[0])
		t.Setenv("JUNIPER_EMAIL", env[1])
		t.Setenv("JUNIPER_PASSWORD", env[2])
		if err := runJuniperHotel(); err == nil || !strings.Contains(err.Error(), "JUNIPER_") {
			t.Errorf("env %q: %v", env, err)
		}
	}
	if n := len(srv.Requests()); n != 0 {
		t.Errorf("%d requests without full environment", n)
	}

	t.Setenv("JUNIPER_DM_URL", srv.URL+"/WebServiceJPDM/JPDataManagement.asmx?x=1")
	t.Setenv("JUNIPER_EMAIL", extranettest.Email)
	t.Setenv("JUNIPER_PASSWORD", extranettest.Password)
	stdout := captureStdout(t, func() {
		if err := runJuniperHotel(); err != nil {
			t.Errorf("runJuniperHotel: %v", err)
		}
	})
	if !strings.Contains(stdout, "endpoint: "+srv.URL+"/WebServiceJPDM/DataManagement.asmx") || !strings.Contains(stdout, "contract 177") {
		t.Errorf("stdout:\n%s", stdout)
	}
	assertNoPassword(t, "stdout", stdout)
	noUpdates(t, srv)

	// Wrong password: the error does not show the one given.
	t.Setenv("JUNIPER_PASSWORD", "Wr0ng-"+extranettest.Password)
	stdout = captureStdout(t, func() {
		err := runJuniperHotel()
		if err == nil {
			t.Error("wrong password accepted")
			return
		}
		if strings.Contains(err.Error(), "Wr0ng-") {
			t.Errorf("password in %v", err)
		}
	})
	if strings.Contains(stdout, "Wr0ng-") {
		t.Errorf("password in stdout %s", stdout)
	}
}

func captureStdout(t *testing.T, f func()) string {
	t.Helper()
	r, w, err := os.Pipe()
	if err != nil {
		t.Fatal(err)
	}
	old := os.Stdout
	os.Stdout = w
	done := make(chan string)
	go func() {
		b, _ := io.ReadAll(r)
		done <- string(b)
	}()
	defer func() { os.Stdout = old }()
	f()
	_ = w.Close()
	os.Stdout = old
	return <-done
}
