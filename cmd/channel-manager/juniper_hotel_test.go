package main

import (
	"bytes"
	"context"
	"testing"

	"github.com/arabiabeds/channel-manager/internal/juniper"
	"github.com/arabiabeds/channel-manager/internal/juniper/extranettest"
)

func TestJuniperHotel(t *testing.T) {
	srv := extranettest.New()
	defer srv.Close()
	rooms := []extranettest.Room{{Code: 5, Name: "Double", PriceByRoom: true, MaxPaxes: 2}, {Code: 171, Name: "Triple", MaxPaxes: 3}}
	srv.AddHotel(extranettest.Hotel{Code: 125, JPCode: "JP046300", Name: "ALLSUN PIL-LARI PLAYA", Contracts: []extranettest.Contract{
		{Code: 177, Name: "General extranet contract", Currency: "USD", Active: true, RecommendedPrices: true,
			SeasonFrom: "2026-01-01", SeasonTo: "2026-12-31", Rooms: rooms, Boards: []extranettest.Board{{Code: 2, Name: "Bed & Breakfast"}, {Code: 3, Name: "Room Only"}}},
		{Code: 178, Name: "Offline", Currency: "USD", ReadOnly: true, SeasonFrom: "2026-01-01", SeasonTo: "2026-12-31", Rooms: rooms},
	}})
	for _, d := range []string{"2026-03-01", "2026-03-02", "2026-03-03"} {
		srv.SetNight(177, 171, d, extranettest.Night{Allotment: true, Base: 10, Used: 2, Release: 1})
	}
	srv.SetNight(177, 5, "2026-03-02", extranettest.Night{StopSale: "Close", MinStay: 3, NoCheckin: "----X--"})

	ex := juniper.NewExtranet(srv.URL, extranettest.Email, extranettest.Password, srv.Client())
	var out bytes.Buffer
	if err := juniperHotel(context.Background(), []string{"125", "2026-02-28", "2026-03-04"}, ex, &out); err != nil {
		t.Fatalf("juniperHotel: %v", err)
	}
	t.Log("\n" + out.String())
	if !bytes.Contains(out.Bytes(), []byte("read-only contract")) {
		t.Error("no read-only line")
	}
	if err := juniperHotel(context.Background(), []string{"x"}, ex, &out); err == nil {
		t.Error("bad args accepted")
	}
}
