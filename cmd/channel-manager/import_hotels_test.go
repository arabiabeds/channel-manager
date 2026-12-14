package main

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"testing"

	"github.com/arabiabeds/channel-manager/internal/onboard"
	"github.com/arabiabeds/channel-manager/internal/store"
)

const importUsageMsg = "usage: channel-manager import-hotels <file.csv>"

const importCSV = "kind,source,source_hotel_ref,name,target_hotel_code,source.channel_id,target_code,source_ref\n" +
	"hotel,kwentra,1478,Palm Court Hotel,JP000001,7,,\n" +
	"room,kwentra,1478,,,,119458,5012\n" +
	"board,kwentra,1478,,,,AD,78\n"

type fakeImporter struct {
	calls  int
	hotels []store.ImportHotel
	maps   []store.ImportMap
	res    store.ImportResult
	err    error
}

func (f *fakeImporter) ImportHotels(_ context.Context, hotels []store.ImportHotel, maps []store.ImportMap) (store.ImportResult, error) {
	f.calls++
	f.hotels, f.maps = hotels, maps
	return f.res, f.err
}

func TestImportHotelsBadArgs(t *testing.T) {
	for _, args := range [][]string{nil, {}, {"a.csv", "b.csv"}} {
		t.Run(fmt.Sprintf("%q", args), func(t *testing.T) {
			st := &fakeImporter{}
			out, err := importHotels(context.Background(), args, strings.NewReader(importCSV), st)
			if err == nil || !strings.Contains(err.Error(), importUsageMsg) {
				t.Errorf("err = %v; want it to contain %q", err, importUsageMsg)
			}
			if out != "" {
				t.Errorf("summary = %q; want empty", out)
			}
			if st.calls != 0 {
				t.Errorf("store called %d times; want 0", st.calls)
			}
		})
	}
}

func TestImportHotelsParseProblem(t *testing.T) {
	st := &fakeImporter{}
	bad := strings.Replace(importCSV, "Palm Court Hotel", "", 1)
	out, err := importHotels(context.Background(), []string{"hotels.csv"}, strings.NewReader(bad), st)
	if err == nil {
		t.Fatal("err = nil for a file with a problem")
	}
	var pe *onboard.ParseError
	if !errors.As(err, &pe) && !strings.Contains(err.Error(), "line 2:") {
		t.Errorf("err = %v; want the parse problem (line 2)", err)
	}
	if !strings.Contains(err.Error(), "line 2") {
		t.Errorf("err = %v; does not name line 2", err)
	}
	if out != "" {
		t.Errorf("summary = %q; want empty", out)
	}
	if st.calls != 0 {
		t.Errorf("store called %d times; want 0", st.calls)
	}
}

func TestImportHotelsSummary(t *testing.T) {
	st := &fakeImporter{res: store.ImportResult{HotelsCreated: 1, HotelsUpdated: 2, Rooms: 3, Boards: 4}}
	out, err := importHotels(context.Background(), []string{"hotels.csv"}, strings.NewReader(importCSV), st)
	if err != nil {
		t.Fatalf("err = %v", err)
	}
	if want := "hotels: 1 created, 2 updated; rooms: 3; boards: 4"; strings.TrimSpace(out) != want {
		t.Errorf("summary = %q; want %q", out, want)
	}
	if st.calls != 1 {
		t.Fatalf("store called %d times; want 1", st.calls)
	}
	if len(st.hotels) != 1 || st.hotels[0].SourceHotelRef != "1478" || st.hotels[0].Name != "Palm Court Hotel" || st.hotels[0].Line != 2 {
		t.Errorf("store got hotels %+v; want the parsed hotel on line 2", st.hotels)
	}
	if len(st.maps) != 2 || st.maps[0].Kind != "room" || st.maps[1].Kind != "board" || st.maps[1].Line != 4 {
		t.Errorf("store got maps %+v; want the room and the board", st.maps)
	}
}

func TestImportHotelsStoreError(t *testing.T) {
	storeErr := &store.ImportError{Line: 3, Err: errors.New("unknown hotel kwentra/1478")}
	st := &fakeImporter{err: storeErr}
	out, err := importHotels(context.Background(), []string{"hotels.csv"}, strings.NewReader(importCSV), st)
	if err == nil {
		t.Fatal("err = nil when the store fails")
	}
	var ie *store.ImportError
	if !errors.As(err, &ie) || ie.Line != 3 {
		t.Errorf("err = %v; want the store's *store.ImportError (line 3)", err)
	}
	if out != "" {
		t.Errorf("summary = %q; want empty on error", out)
	}
}
