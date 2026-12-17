package juniper_test

import (
	"context"
	"errors"
	"strings"
	"testing"

	"github.com/arabiabeds/channel-manager/internal/juniper"
)

func dr(from, to string) []juniper.DateRange { return []juniper.DateRange{{From: from, To: to}} }

// Updates that fail local checks are refused with the right class and never sent.
func TestExtranetUpdateLocalValidation(t *testing.T) {
	ok := dr("2020-01-01", "2020-01-02")
	readOnly := contract177()
	readOnly.ModificationsAllowed = false
	noSeason := contract177()
	noSeason.Season = juniper.DateRange{}
	cases := []struct {
		name     string
		contract juniper.Contract
		u        juniper.ExtranetUpdate
		kind     juniper.Kind
		sentinel error
		mention  string
	}{
		{"nothing", contract177(), juniper.ExtranetUpdate{}, juniper.KindInvalid, juniper.ErrRejected, "nothing"},
		{"empty room list (documentation: missing = every room)", contract177(), juniper.ExtranetUpdate{
			StopSales: []juniper.StopSaleRange{{Action: "Close", Dates: ok}}}, juniper.KindInvalid, juniper.ErrRejected, "room"},
		{"empty room list on allotment", contract177(), juniper.ExtranetUpdate{
			Allotments: []juniper.AllotmentUpdate{{Dates: ok, Available: 1}}}, juniper.KindInvalid, juniper.ErrRejected, "room"},
		{"empty room list on release", contract177(), juniper.ExtranetUpdate{
			Releases: []juniper.Release{{Days: 1, Dates: ok}}}, juniper.KindInvalid, juniper.ErrRejected, "room"},
		{"empty room list on restriction", contract177(), juniper.ExtranetUpdate{
			Restrictions: []juniper.Restriction{{Type: "MinimumStay", MinNights: 2, Dates: ok}}}, juniper.KindInvalid, juniper.ErrRejected, "room"},
		{"no dates", contract177(), juniper.ExtranetUpdate{
			StopSales: []juniper.StopSaleRange{{Action: "Close", RoomTypes: []int{5}}}}, juniper.KindInvalid, juniper.ErrRejected, "date"},
		{"from after to", contract177(), juniper.ExtranetUpdate{
			Allotments: []juniper.AllotmentUpdate{{RoomTypes: []int{5}, Dates: dr("2020-01-02", "2020-01-01"), Available: 1}}}, juniper.KindInvalid, juniper.ErrRejected, "2020-01-02"},
		{"bad date format", contract177(), juniper.ExtranetUpdate{
			Allotments: []juniper.AllotmentUpdate{{RoomTypes: []int{5}, Dates: dr("2020-1-1", "2020-01-02"), Available: 1}}}, juniper.KindInvalid, juniper.ErrRejected, "2020-1-1"},
		{"day that does not exist", contract177(), juniper.ExtranetUpdate{
			Releases: []juniper.Release{{Days: 1, RoomTypes: []int{5}, Dates: dr("2019-02-29", "2019-03-01")}}}, juniper.KindInvalid, juniper.ErrRejected, ""},
		{"dd/MM/yyyy", contract177(), juniper.ExtranetUpdate{
			Releases: []juniper.Release{{Days: 1, RoomTypes: []int{5}, Dates: dr("01/01/2020", "02/01/2020")}}}, juniper.KindInvalid, juniper.ErrRejected, ""},
		{"negative allotment", contract177(), juniper.ExtranetUpdate{
			Allotments: []juniper.AllotmentUpdate{{RoomTypes: []int{5}, Dates: ok, Available: -1}}}, juniper.KindInvalid, juniper.ErrRejected, "-1"},
		{"negative release", contract177(), juniper.ExtranetUpdate{
			Releases: []juniper.Release{{Days: -2, RoomTypes: []int{5}, Dates: ok}}}, juniper.KindInvalid, juniper.ErrRejected, "-2"},
		{"room code zero", contract177(), juniper.ExtranetUpdate{
			Releases: []juniper.Release{{Days: 1, RoomTypes: []int{0}, Dates: ok}}}, juniper.KindInvalid, juniper.ErrRejected, ""},
		{"stop sale action lower case", contract177(), juniper.ExtranetUpdate{
			StopSales: []juniper.StopSaleRange{{Action: "close", RoomTypes: []int{5}, Dates: ok}}}, juniper.KindInvalid, juniper.ErrRejected, "close"},
		{"stop sale action empty", contract177(), juniper.ExtranetUpdate{
			StopSales: []juniper.StopSaleRange{{RoomTypes: []int{5}, Dates: ok}}}, juniper.KindInvalid, juniper.ErrRejected, ""},
		{"negative min nights", contract177(), juniper.ExtranetUpdate{
			Restrictions: []juniper.Restriction{{Type: "MinimumStay", MinNights: -1, RoomTypes: []int{5}, Dates: ok}}}, juniper.KindInvalid, juniper.ErrRejected, ""},
		{"MaximumStay is out of scope", contract177(), juniper.ExtranetUpdate{
			Restrictions: []juniper.Restriction{{Type: "MaximumStay", MinNights: 3, RoomTypes: []int{5}, Dates: ok}}}, juniper.KindInvalid, juniper.ErrRejected, "MaximumStay"},
		{"unknown restriction type", contract177(), juniper.ExtranetUpdate{
			Restrictions: []juniper.Restriction{{Type: "minimumstay", MinNights: 3, RoomTypes: []int{5}, Dates: ok}}}, juniper.KindInvalid, juniper.ErrRejected, ""},
		{"check-in days without week days", contract177(), juniper.ExtranetUpdate{
			Restrictions: []juniper.Restriction{{Type: "CheckinDays", RoomTypes: []int{5}, Dates: ok}}}, juniper.KindInvalid, juniper.ErrRejected, ""},
		{"check-out days with min nights", contract177(), juniper.ExtranetUpdate{
			Restrictions: []juniper.Restriction{{Type: "CheckoutDays", MinNights: 2, WeekDays: "X------", RoomTypes: []int{5}, Dates: ok}}}, juniper.KindInvalid, juniper.ErrRejected, ""},
		{"week days too short", contract177(), juniper.ExtranetUpdate{
			Restrictions: []juniper.Restriction{{Type: "CheckinDays", WeekDays: "X-----", RoomTypes: []int{5}, Dates: ok}}}, juniper.KindInvalid, juniper.ErrRejected, ""},
		{"week days lower case x", contract177(), juniper.ExtranetUpdate{
			Restrictions: []juniper.Restriction{{Type: "CheckinDays", WeekDays: "x------", RoomTypes: []int{5}, Dates: ok}}}, juniper.KindInvalid, juniper.ErrRejected, ""},
		{"week days digits", contract177(), juniper.ExtranetUpdate{
			Restrictions: []juniper.Restriction{{Type: "MinimumStay", MinNights: 2, WeekDays: "1111111", RoomTypes: []int{5}, Dates: ok}}}, juniper.KindInvalid, juniper.ErrRejected, ""},
		{"week days multibyte, 7 runes", contract177(), juniper.ExtranetUpdate{
			Restrictions: []juniper.Restriction{{Type: "CheckinDays", WeekDays: "X-----–", RoomTypes: []int{5}, Dates: ok}}}, juniper.KindInvalid, juniper.ErrRejected, ""},
		{"board code zero", contract177(), juniper.ExtranetUpdate{
			Restrictions: []juniper.Restriction{{Type: "MinimumStay", MinNights: 2, Boards: []int{0}, RoomTypes: []int{5}, Dates: ok}}}, juniper.KindInvalid, juniper.ErrRejected, ""},

		{"read-only contract", readOnly, juniper.ExtranetUpdate{
			StopSales: []juniper.StopSaleRange{{Action: "Close", RoomTypes: []int{5}, Dates: ok}}}, juniper.KindMapping, juniper.ErrNeedsHuman, "read-only"},
		{"unknown room", contract177(), juniper.ExtranetUpdate{
			StopSales: []juniper.StopSaleRange{{Action: "Close", RoomTypes: []int{5, 184}, Dates: ok}}}, juniper.KindMapping, juniper.ErrNeedsHuman, "184"},
		{"unknown room in a later kind", contract177(), juniper.ExtranetUpdate{
			StopSales:    []juniper.StopSaleRange{{Action: "Close", RoomTypes: []int{5}, Dates: ok}},
			Restrictions: []juniper.Restriction{{Type: "MinimumStay", MinNights: 2, RoomTypes: []int{887}, Dates: ok}}}, juniper.KindMapping, juniper.ErrNeedsHuman, "887"},
		{"unknown board", contract177(), juniper.ExtranetUpdate{
			Restrictions: []juniper.Restriction{{Type: "MinimumStay", MinNights: 2, Boards: []int{2, 4}, RoomTypes: []int{5}, Dates: ok}}}, juniper.KindMapping, juniper.ErrNeedsHuman, "4"},

		{"starts before the season", contract177(), juniper.ExtranetUpdate{
			Allotments: []juniper.AllotmentUpdate{{RoomTypes: []int{5}, Dates: dr("2016-03-06", "2016-03-08"), Available: 1}}}, juniper.KindOutsideSeason, juniper.ErrRejected, "2016-03-06"},
		{"ends after the season", contract177(), juniper.ExtranetUpdate{
			Releases: []juniper.Release{{Days: 1, RoomTypes: []int{5}, Dates: dr("2020-12-30", "2021-01-01")}}}, juniper.KindOutsideSeason, juniper.ErrRejected, "2021-01-01"},
		{"wholly outside the season", contract177(), juniper.ExtranetUpdate{
			StopSales: []juniper.StopSaleRange{{Action: "Close", RoomTypes: []int{5}, Dates: dr("2030-01-01", "2030-01-01")}}}, juniper.KindOutsideSeason, juniper.ErrRejected, ""},
		{"second range outside the season", contract177(), juniper.ExtranetUpdate{
			StopSales: []juniper.StopSaleRange{{Action: "Close", RoomTypes: []int{5}, Dates: []juniper.DateRange{{From: "2020-01-01", To: "2020-01-01"}, {From: "2015-01-01", To: "2015-01-01"}}}}}, juniper.KindOutsideSeason, juniper.ErrRejected, ""},
		{"season unknown", noSeason, juniper.ExtranetUpdate{
			StopSales: []juniper.StopSaleRange{{Action: "Close", RoomTypes: []int{5}, Dates: ok}}}, juniper.KindOutsideSeason, juniper.ErrRejected, ""},
	}
	srv := newScripted(t, docResponses(t))
	ex := juniper.NewExtranet(srv.URL, testEmail, plainPassword, srv.Client())
	for _, c := range cases {
		_, err := ex.UpdateContract(context.Background(), c.contract, c.u)
		assertClass(t, c.name, err, c.kind, c.sentinel)
		if err != nil && c.mention != "" && !strings.Contains(err.Error(), c.mention) {
			t.Errorf("%s: message %q does not name %q", c.name, err.Error(), c.mention)
		}
		if err != nil && strings.Contains(err.Error(), plainPassword) {
			t.Errorf("%s: password in %v", c.name, err)
		}
	}
	if n := len(srv.requests()); n != 0 {
		t.Errorf("%d requests sent for updates that fail local checks", n)
	}
}

// The season's first and last days, the zero values that remove things and
// every documented action and type are accepted.
func TestExtranetUpdateLocalValidationAccepts(t *testing.T) {
	srv := newScripted(t, docResponses(t))
	ex := juniper.NewExtranet(srv.URL, testEmail, plainPassword, srv.Client())
	edges := dr("2016-03-07", "2020-12-31")
	for name, u := range map[string]juniper.ExtranetUpdate{
		"season edges":  {Allotments: []juniper.AllotmentUpdate{{RoomTypes: []int{5}, Dates: edges, Available: 0}}},
		"one day":       {Releases: []juniper.Release{{Days: 0, RoomTypes: []int{209}, Dates: dr("2020-12-31", "2020-12-31")}}},
		"open":          {StopSales: []juniper.StopSaleRange{{Action: "Open", RoomTypes: []int{5}, Dates: edges}}},
		"on request":    {StopSales: []juniper.StopSaleRange{{Action: "OnRequest", RoomTypes: []int{5}, Dates: edges}}},
		"min stay 0":    {Restrictions: []juniper.Restriction{{Type: "MinimumStay", RoomTypes: []int{5}, Dates: edges}}},
		"checkin clear": {Restrictions: []juniper.Restriction{{Type: "CheckinDays", WeekDays: "-------", RoomTypes: []int{5}, Dates: edges}}},
		"checkout all":  {Restrictions: []juniper.Restriction{{Type: "CheckoutDays", WeekDays: "XXXXXXX", Boards: []int{1, 5}, RoomTypes: []int{5}, Dates: edges}}},
		"leap day":      {Releases: []juniper.Release{{Days: 7, RoomTypes: []int{5}, Dates: dr("2020-02-29", "2020-02-29")}}},
	} {
		if _, err := ex.UpdateContract(context.Background(), contract177(), u); err != nil {
			t.Errorf("%s: %v", name, err)
		}
	}
}

// Contract.Check is usable on its own (an onboarding check before any write).
func TestExtranetContractCheck(t *testing.T) {
	c := contract177()
	u := juniper.ExtranetUpdate{StopSales: []juniper.StopSaleRange{{Action: "Close", RoomTypes: []int{5}, Dates: dr("2020-01-01", "2020-01-01")}}}
	if err := c.Check(u); err != nil {
		t.Errorf("valid: %v", err)
	}
	u.StopSales[0].RoomTypes = []int{6}
	if err := c.Check(u); !errors.Is(err, juniper.ErrNeedsHuman) {
		t.Errorf("unknown room: %v", err)
	}
}
