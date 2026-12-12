package reader_test

import (
	"context"
	"errors"
	"reflect"
	"testing"
	"time"

	"github.com/arabiabeds/channel-manager/internal/juniper"
	"github.com/arabiabeds/channel-manager/internal/reader"
)

// broken cuts a booking so it no longer parses but still holds its room list.
func broken(t *testing.T, payload string) string {
	t.Helper()
	p := payload[:len(payload)-len("</Lines></Booking>")-5]
	if _, err := juniper.ParseBooking([]byte(p)); err == nil {
		t.Fatal("sanity: cut payload still parses")
	}
	return p
}

func TestUnparseableKnownHotelOpensIncident(t *testing.T) {
	f := newFake()
	f.hotels = map[string]int64{"JPHOT01": 5}
	f.add(
		row("BADK", t0.Add(1*time.Second), broken(t, bookingXML("BADK", "Ambrosine", "Pettigrew", false, "JPHOT01"))),
		row("BADU", t0.Add(2*time.Second), broken(t, bookingXML("BADU", "Barnaby", "Quillfeather", false, "JPNONE"))),
		row("GOOD", t0.Add(3*time.Second), bookingXML("GOOD", "Cressida", "Thornwick", false, "JPHOT01")),
	)
	if err := reader.New(f, discard()).RunOnce(context.Background()); err != nil {
		t.Fatalf("RunOnce: %v", err)
	}
	if len(f.incidentList) != 1 {
		t.Fatalf("incidents = %+v; want 1 (for BADK only)", f.incidentList)
	}
	in := f.incidentList[0]
	if in.Kind != "booking_unreadable" || in.Priority != "high" || in.BookingCode != "BADK" {
		t.Errorf("incident = %+v; want booking_unreadable/high/BADK", in)
	}
	var codes []string
	for _, c := range f.syncs {
		codes = append(codes, c.code)
	}
	if !reflect.DeepEqual(codes, []string{"GOOD"}) {
		t.Errorf("synced %v; want [GOOD] (the run continues)", codes)
	}
	if f.curCode != "GOOD" {
		t.Errorf("cursor code = %q; want GOOD", f.curCode)
	}
}

func TestOpenIncidentErrorFailsRunOnce(t *testing.T) {
	f := newFake()
	f.hotels = map[string]int64{"JPHOT01": 5}
	f.errIncident = errors.New("store down")
	f.add(row("BADK", t0.Add(time.Second), broken(t, bookingXML("BADK", "Ambrosine", "Pettigrew", false, "JPHOT01"))))
	if err := reader.New(f, discard()).RunOnce(context.Background()); err == nil {
		t.Error("RunOnce returned nil with OpenIncident failing")
	}
}
