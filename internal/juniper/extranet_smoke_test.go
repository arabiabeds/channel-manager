package juniper_test

import (
	"context"
	"net/http"
	"net/http/httptest"
	"os"
	"strings"
	"testing"

	"github.com/arabiabeds/channel-manager/internal/juniper"
	"github.com/arabiabeds/channel-manager/internal/juniper/extranettest"
)

func TestExtranetSmoke(t *testing.T) {
	srv := extranettest.New()
	defer srv.Close()
	srv.AddHotel(extranettest.Hotel{Code: 125, JPCode: "JP1", Name: "H", Contracts: []extranettest.Contract{{
		Code: 177, Name: "C", Currency: "USD", Active: true, SeasonFrom: "2026-01-01", SeasonTo: "2026-12-31",
		Rooms: []extranettest.Room{{Code: 5, Name: "Double", PriceByRoom: true, MaxPaxes: 2}}, Boards: []extranettest.Board{{Code: 2, Name: "BB"}},
	}}})
	srv.SetNight(177, 5, "2026-03-01", extranettest.Night{Allotment: true, Base: 10, Used: 4})
	ex := juniper.NewExtranet(srv.URL, extranettest.Email, extranettest.Password, srv.Client())
	ctx := context.Background()

	h, err := ex.HotelList(ctx, 125)
	if err != nil || len(h.Contracts) != 1 || !h.Contracts[0].ModificationsAllowed || h.Contracts[0].RoomTypes[0].Code != 5 {
		t.Fatalf("HotelList = %+v, %v", h, err)
	}
	ari, err := ex.HotelRates(ctx, 125, 177, "2026-03-01", "2026-03-02")
	if err != nil || ari.Night(5, "2026-03-01").Available != 6 {
		t.Fatalf("HotelRates = %+v, %v", ari, err)
	}
	d := []juniper.DateRange{{From: "2026-03-01", To: "2026-03-02"}}
	_, err = ex.UpdateContract(ctx, h.Contracts[0], juniper.ExtranetUpdate{
		Allotments: []juniper.AllotmentUpdate{{RoomTypes: []int{5}, Dates: d, Available: 9}},
		StopSales:  []juniper.StopSaleRange{{Action: juniper.StopSaleClose, RoomTypes: []int{5}, Dates: d}},
	})
	if n := srv.Night(177, 5, "2026-03-01"); err != nil || n.Base != 13 || n.StopSale != "Close" {
		t.Fatalf("after update: %+v, %v", n, err)
	}
	// A refusal never carries the password.
	srv.FailNext("", "JP_ZEROPRICE_NOT_VALID", "echo "+extranettest.Password)
	_, err = ex.HotelRates(ctx, 125, 177, "2026-03-01", "2026-03-02")
	if err == nil || strings.Contains(err.Error(), extranettest.Password) {
		t.Fatalf("error = %v", err)
	}
}

// The documentation's examples write attributes as Code = "177"; they must decode.
func TestExtranetFixtures(t *testing.T) {
	for file, want := range map[string]string{"extranet_hotel_list_response.xml": "ExtranetHotelList", "extranet_hotel_rates_response.xml": "ExtranetHotelRates"} {
		raw, err := os.ReadFile("testdata/" + file)
		if err != nil {
			t.Fatal(err)
		}
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) { _, _ = w.Write(raw) }))
		ex := juniper.NewExtranet(srv.URL, "e", "p", srv.Client())
		if want == "ExtranetHotelList" {
			h, err := ex.HotelList(context.Background(), 125)
			if err != nil || len(h.Contracts[0].RoomTypes) != 6 || h.Contracts[0].Season.To != "2020-12-31" || len(h.Contracts[0].Boards) != 4 {
				t.Errorf("list: %+v, %v", h, err)
			}
		} else {
			a, err := ex.HotelRates(context.Background(), 125, 177, "2019-10-10", "2019-10-10")
			if n := a.Night(171, "2019-10-10"); err != nil || n.Base != 10 || n.Release != 1 || len(n.Restrictions) != 1 || n.Restrictions[0].MinNights != 3 {
				t.Errorf("rates: %+v, %v", a, err)
			}
		}
		srv.Close()
	}
}
