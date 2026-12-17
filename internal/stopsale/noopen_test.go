package stopsale_test

import (
	"context"
	"errors"
	"reflect"
	"testing"

	"github.com/arabiabeds/channel-manager/internal/juniper"
	"github.com/arabiabeds/channel-manager/internal/stopsale"
	"github.com/arabiabeds/channel-manager/internal/store"
)

func nw(r store.StopSaleRow) store.StopSaleRow { r.NeverWritten = true; return r }

// An open night Juniper was never told anything about is settled without a
// call; an open night whose Close attempt failed (attempts > 0, so not
// NeverWritten) or that was written before gets its Open; a never-written
// closed night gets its Close.
func TestNeverWrittenOpenIsSettledWithoutCall(t *testing.T) {
	settle := []store.StopSaleRow{
		nw(ssr(1, settings2261, "195171", "2026-09-24", false, 0)),
		nw(ssr(1, settings2261, "195172", "2026-09-24", false, 0)),
	}
	failedClose := ssr(1, settings2261, "195171", "2026-09-25", false, 1) // applied NULL, a Close failed
	written := ssr(1, settings2261, "195171", "2026-09-26", false, 0)     // applied true
	closeIt := nw(ssr(1, settings2261, "195171", "2026-09-27", true, 0))
	onlySettle := nw(ssr(2, `{"hotel_id": 3300}`, "400", "2026-11-05", false, 0))
	st := newStore(settle[0], settle[1], failedClose, written, closeIt, onlySettle)
	up := &fakeUpdater{}
	runOnce(t, st, up)

	if len(up.reqs) != 2 {
		t.Fatalf("%d Updates; want 2 (hotel 2261 Open and Close, nothing for 3300): %+v", len(up.reqs), up.reqs)
	}
	o := up.find(t, 2261, false)
	if want := []juniper.StopSaleItem{{RoomTypeCode: 195171, Ranges: [][2]string{{"2026-09-25", "2026-09-26"}}}}; !reflect.DeepEqual(o.Items, want) {
		t.Errorf("Open items = %+v; want %+v", o.Items, want)
	}
	c := up.find(t, 2261, true)
	if want := []juniper.StopSaleItem{{RoomTypeCode: 195171, Ranges: [][2]string{{"2026-09-27", "2026-09-27"}}}}; !reflect.DeepEqual(c.Items, want) {
		t.Errorf("Close items = %+v; want %+v", c.Items, want)
	}
	// The settled rows are recorded as written open, without a call.
	var settledKeys []store.StopSaleKey
	var openKeys []store.StopSaleKey
	for _, a := range st.applied {
		if a.Closed {
			continue
		}
		for _, k := range a.Keys {
			switch k.Night {
			case "2026-09-24", "2026-11-05":
				settledKeys = append(settledKeys, k)
			default:
				openKeys = append(openKeys, k)
			}
		}
	}
	if want := keysOf(settle[0], settle[1], onlySettle); !reflect.DeepEqual(sortKeys(settledKeys), want) {
		t.Errorf("settled keys = %v; want %v", sortKeys(settledKeys), want)
	}
	if want := keysOf(failedClose, written); !reflect.DeepEqual(sortKeys(openKeys), want) {
		t.Errorf("Open applied keys = %v; want %v", sortKeys(openKeys), want)
	}
	if len(st.retries) != 0 || len(st.incidents) != 0 {
		t.Errorf("retries %+v incidents %+v; want none", st.retries, st.incidents)
	}
}

// Settling needs no Juniper settings: a hotel with invalid settings whose due
// rows are all never-written open nights raises no incident and is not retried.
func TestSettleNeedsNoValidSettings(t *testing.T) {
	r := nw(ssr(1, `{}`, "DBL", "2026-09-24", false, 0))
	st := newStore(r)
	up := &fakeUpdater{}
	runOnce(t, st, up)
	if len(up.reqs) != 0 {
		t.Errorf("%d Updates; want none", len(up.reqs))
	}
	if len(st.incidents) != 0 || len(st.retries) != 0 {
		t.Errorf("incidents %+v retries %+v; want none", st.incidents, st.retries)
	}
	if len(st.applied) != 1 || st.applied[0].Closed || !reflect.DeepEqual(st.applied[0].Keys, keysOf(r)) {
		t.Errorf("applied = %+v; want one (%v, false)", st.applied, keysOf(r))
	}
}

// A store error while settling fails the run and sends nothing.
func TestSettleStoreErrorFailsRun(t *testing.T) {
	st := newStore(nw(ssr(1, settings2261, "100", "2026-09-24", false, 0)), ssr(1, settings2261, "100", "2026-09-25", true, 0))
	st.fail["StopSalesApplied"] = errors.New("db down")
	up := &fakeUpdater{}
	if err := stopsale.New(st, up, discard()).RunOnce(context.Background()); err == nil {
		t.Error("RunOnce returned nil with StopSalesApplied failing")
	}
	if len(up.reqs) != 0 {
		t.Errorf("%d Updates after the settle failed; want none", len(up.reqs))
	}
}
