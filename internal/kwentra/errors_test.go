package kwentra_test

import (
	"context"
	"errors"
	"net/http"
	"reflect"
	"testing"

	"github.com/arabiabeds/channel-manager/internal/kwentra"
)

func TestErrorClassification(t *testing.T) {
	cases := []struct {
		name       string
		status     int
		body       string
		kind       kwentra.Kind
		rejected   bool // errors.Is(err, kwentra.ErrRejected)
		existingID int64
		overbooked []kwentra.OverbookedNight
	}{
		// 400s documented in the guide's error table.
		{"overbooking with list", 400, `{"room_nights": ["The applied action is not allowed to avoid overbooking"], "overbooking": [{"date": "2026-12-02", "room_type": 3, "overbooking_by": 1}, {"date": "2026-12-03", "room_type": 3, "overbooking_by": 2}]}`,
			kwentra.KindOverbooking, true, 0, []kwentra.OverbookedNight{{Date: "2026-12-02", RoomType: 3, By: 1}, {Date: "2026-12-03", RoomType: 3, By: 2}}},
		{"overbooking without list", 400, `{"room_nights": "The applied action is not allowed to avoid overbooking"}`, kwentra.KindOverbooking, true, 0, nil},
		{"voucher taken (list)", 400, `{"voucher_no": ["OTA-123456 is already taken for reservation [15646], Are you sure you want to proceed?"]}`, kwentra.KindVoucherTaken, true, 15646, nil},
		{"voucher taken (string)", 400, `{"voucher_no": "OTA-123456 is already taken for reservation [15646], Are you sure you want to proceed?"}`, kwentra.KindVoucherTaken, true, 15646, nil},
		{"voucher taken (nested)", 400, `{"errors": {"voucher_no": [["OTA-123456 is already taken for reservation [15646], Are you sure you want to proceed?"]]}}`, kwentra.KindVoucherTaken, true, 15646, nil},
		{"conflict", 400, `{"error": ["Changes have been applied to the reservation that could cause conflict with your changes. Please refresh your screen before applying any changes"]}`, kwentra.KindConflict, true, 0, nil},
		{"rate not linked", 400, `{"error": ["The selected channel is not covered by the selected rate code BAR"]}`, kwentra.KindRateNotLinked, true, 0, nil},
		{"rate not linked nested", 400, `{"room_nights": [{"rate": ["The selected channel is not covered by the selected rate code BAR"]}, {}]}`, kwentra.KindRateNotLinked, true, 0, nil},
		{"rate not covering", 400, `{"error": ["The selected rate (BAR [2026-01-01 to 2026-11-30]) won't cover the reservation nights"]}`, kwentra.KindRateNotCovering, true, 0, nil},
		{"rate not covering typographic", 400, `{"error": ["The selected rate (BAR [2026-01-01 to 2026-11-30]) won’t cover the reservation nights"]}`, kwentra.KindRateNotCovering, true, 0, nil},
		{"occupancy typographic", 400, `{"error": ["The selected room type doesn’t match the reservation occupancy"]}`, kwentra.KindOccupancy, true, 0, nil},
		{"occupancy straight", 400, `{"error": ["The selected room type doesn't match the reservation occupancy"]}`, kwentra.KindOccupancy, true, 0, nil},
		{"past date", 400, `{"arrival_date": ["Arrival date can't be before audit date"]}`, kwentra.KindPastDate, true, 0, nil},
		{"state not allowed", 400, `{"error": ["Can't transition reservation with state Checked In to canceled"]}`, kwentra.KindStateNotAllowed, true, 0, nil},
		{"state not allowed typographic", 400, `{"error": ["Can’t transition reservation with state Checked Out to canceled"]}`, kwentra.KindStateNotAllowed, true, 0, nil},
		{"balance typographic", 400, `{"error": ["Can’t cancel reservation unless all the billing windows have balance = 0"]}`, kwentra.KindBalance, true, 0, nil},
		{"balance straight", 400, `{"error": "Can't cancel reservation unless all the billing windows have balance = 0"}`, kwentra.KindBalance, true, 0, nil},
		{"duplicate profile", 400, `{"non_field_errors": ["The fields telephone, date_of_birth must make a unique set."]}`, kwentra.KindDuplicateProfile, true, 0, nil},
		{"manual rate denied", 400, `{"error": ["You do not have permission to set a manual rate."]}`, kwentra.KindManualRateDenied, true, 0, nil},
		{"nights count", 400, `{"room_nights": ["Number of room_nights should be equal 3"]}`, kwentra.KindRejected, true, 0, nil},
		{"nights intersect", 400, `{"room_nights": ["Nights dates should not intersect"]}`, kwentra.KindRejected, true, 0, nil},
		{"children ages", 400, `{"room_nights": ["Please enter the children ages"]}`, kwentra.KindRejected, true, 0, nil},
		{"reason required", 400, `{"reason": ["Transition from Expected to Canceled requires a reason"]}`, kwentra.KindRejected, true, 0, nil},
		{"rate restriction", 400, `{"error": ["Rate BAR is closed to arrival on 2026-12-01"]}`, kwentra.KindRejected, true, 0, nil},
		// Robustness: any shape, never a panic or a decode error.
		{"html body", 400, `<html><body>Bad Request</body></html>`, kwentra.KindRejected, true, 0, nil},
		{"empty body", 400, ``, kwentra.KindRejected, true, 0, nil},
		{"null", 400, `null`, kwentra.KindRejected, true, 0, nil},
		{"top-level list", 400, `["Nights dates should not intersect"]`, kwentra.KindRejected, true, 0, nil},
		{"top-level list overbooking", 400, `["The applied action is not allowed to avoid overbooking"]`, kwentra.KindOverbooking, true, 0, nil},
		{"number", 400, `42`, kwentra.KindRejected, true, 0, nil},
		{"weird values", 400, `{"a": null, "b": 1, "c": true, "d": {}, "overbooking": "x"}`, kwentra.KindRejected, true, 0, nil},
		{"overbooking list of junk", 400, `{"room_nights": ["The applied action is not allowed to avoid overbooking"], "overbooking": [1, "x", null, {"date": 5}]}`, kwentra.KindOverbooking, true, 0, nil},
		// Other statuses.
		{"403 network", 403, `{"detail": "Access from this network is not permitted."}`, kwentra.KindNetworkBlocked, false, 0, nil},
		{"403 permission", 403, `{"detail": "You do not have permission to perform this action."}`, kwentra.KindForbidden, false, 0, nil},
		{"403 apply permission", 403, `{"detail": "You do not have the permission to apply this action"}`, kwentra.KindForbidden, false, 0, nil},
		{"404", 404, `{"detail": "Not found."}`, kwentra.KindNotFound, true, 0, nil},
		{"301", 301, ``, kwentra.KindWrongTenant, false, 0, nil},
		{"307", 307, ``, kwentra.KindWrongTenant, false, 0, nil},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			s := newServer(t, func(w http.ResponseWriter, r request) {
				if tc.status >= 300 && tc.status < 400 {
					w.Header().Set("Location", "/elsewhere/")
				}
				reply(w, tc.status, tc.body)
			})
			c := newClient(t, s.URL, validStore())
			_, err := c.CreateReservation(context.Background(), guideReservation())
			e := wantKind(t, err, tc.kind)
			if e.Status != tc.status {
				t.Fatalf("Status = %d", e.Status)
			}
			if tc.existingID != 0 && e.ExistingID != tc.existingID {
				t.Fatalf("ExistingID = %d, want %d", e.ExistingID, tc.existingID)
			}
			if tc.overbooked != nil && !reflect.DeepEqual(e.Overbooked, tc.overbooked) {
				t.Fatalf("Overbooked = %+v, want %+v", e.Overbooked, tc.overbooked)
			}
			// 404 is not covered by the contract's ErrRejected rule.
			if got := errors.Is(err, kwentra.ErrRejected); tc.status != 404 && got != tc.rejected {
				t.Fatalf("errors.Is(ErrRejected) = %v, want %v", got, tc.rejected)
			}
			if errors.Is(err, kwentra.ErrAmbiguous) || errors.Is(err, kwentra.ErrUnavailable) {
				t.Fatal("a definite answer must not be ambiguous/unavailable")
			}
			if n := len(s.requests()); n != 1 {
				t.Fatalf("requests = %d, want 1 (no resend, no redirect follow)", n)
			}
			// The same classification applies to a read.
			_, rerr := c.GetReservation(context.Background(), 15646)
			if k := asError(t, rerr).Kind; k != tc.kind {
				t.Fatalf("read kind = %v, want %v", k, tc.kind)
			}
		})
	}
}

func TestVoucherTakenMessageIsKept(t *testing.T) {
	const msg = "OTA-123456 is already taken for reservation [15646], Are you sure you want to proceed?"
	s := newServer(t, func(w http.ResponseWriter, _ request) { reply(w, 400, `{"voucher_no": ["`+msg+`"]}`) })
	_, err := newClient(t, s.URL, validStore()).CreateReservation(context.Background(), guideReservation())
	e := wantKind(t, err, kwentra.KindVoucherTaken)
	if e.Message != msg || len(e.Fields["voucher_no"]) != 1 || e.Fields["voucher_no"][0] != msg {
		t.Fatalf("Message=%q Fields=%v", e.Message, e.Fields)
	}
}
