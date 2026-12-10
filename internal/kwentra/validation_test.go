package kwentra_test

import (
	"context"
	"strings"
	"testing"

	"github.com/arabiabeds/channel-manager/internal/kwentra"
)

func nights(ranges ...[2]string) []kwentra.NightRange {
	out := make([]kwentra.NightRange, len(ranges))
	for i, r := range ranges {
		out[i] = kwentra.NightRange{FromDate: r[0], ToDate: r[1], RoomType: 3, Rate: 25, Adults: 2}
	}
	return out
}

func TestReservationValidation(t *testing.T) {
	cases := []struct {
		name   string
		mutate func(*kwentra.Reservation)
		valid  bool
	}{
		{"guide example", func(*kwentra.Reservation) {}, true},
		{"split ranges in any order", func(r *kwentra.Reservation) {
			r.Nights = nights([2]string{"2026-12-02", "2026-12-03"}, [2]string{"2026-12-01", "2026-12-01"})
		}, true},
		{"same-day stay", func(r *kwentra.Reservation) {
			r.DepartureDate = r.ArrivalDate
			r.Nights = nights([2]string{"2026-12-01", "2026-12-01"})
		}, true},
		{"voucher of exactly 100 characters", func(r *kwentra.Reservation) { r.VoucherNo = strings.Repeat("V", 100) }, true},
		{"voucher of 100 non-ASCII characters", func(r *kwentra.Reservation) { r.VoucherNo = strings.Repeat("é", 100) }, true},

		{"voucher of 101 characters", func(r *kwentra.Reservation) { r.VoucherNo = strings.Repeat("V", 101) }, false},
		{"no arrival", func(r *kwentra.Reservation) { r.ArrivalDate = "" }, false},
		{"no departure", func(r *kwentra.Reservation) { r.DepartureDate = "" }, false},
		{"no check-in time", func(r *kwentra.Reservation) { r.CheckInTime = "" }, false},
		{"no check-out time", func(r *kwentra.Reservation) { r.CheckOutTime = "" }, false},
		{"no channel", func(r *kwentra.Reservation) { r.Channel = 0 }, false},
		{"no country", func(r *kwentra.Reservation) { r.Country = "" }, false},
		{"no lead guest", func(r *kwentra.Reservation) { r.Name = 0 }, false},
		{"no nights", func(r *kwentra.Reservation) { r.Nights = nil }, false},
		{"no voucher", func(r *kwentra.Reservation) { r.VoucherNo = "" }, false},
		{"departure before arrival", func(r *kwentra.Reservation) { r.DepartureDate = "2026-11-30" }, false},
		{"to_date is the departure day", func(r *kwentra.Reservation) {
			r.Nights = nights([2]string{"2026-12-01", "2026-12-04"})
		}, false},
		{"one night short", func(r *kwentra.Reservation) {
			r.Nights = nights([2]string{"2026-12-01", "2026-12-02"})
		}, false},
		{"starts before arrival", func(r *kwentra.Reservation) {
			r.Nights = nights([2]string{"2026-11-30", "2026-12-03"})
		}, false},
		{"gap", func(r *kwentra.Reservation) {
			r.Nights = nights([2]string{"2026-12-01", "2026-12-01"}, [2]string{"2026-12-03", "2026-12-03"})
		}, false},
		{"overlap", func(r *kwentra.Reservation) {
			r.Nights = nights([2]string{"2026-12-01", "2026-12-02"}, [2]string{"2026-12-02", "2026-12-03"})
		}, false},
		{"duplicate range", func(r *kwentra.Reservation) {
			r.Nights = nights([2]string{"2026-12-01", "2026-12-03"}, [2]string{"2026-12-01", "2026-12-03"})
		}, false},
		{"to before from", func(r *kwentra.Reservation) {
			r.Nights = nights([2]string{"2026-12-03", "2026-12-01"})
		}, false},
		{"same-day stay with a longer range", func(r *kwentra.Reservation) {
			r.DepartureDate = r.ArrivalDate
			r.Nights = nights([2]string{"2026-12-01", "2026-12-02"})
		}, false},
		{"zero adults", func(r *kwentra.Reservation) { r.Nights[0].Adults = 0 }, false},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			s := okServer(t, guideCreateResponse)
			c := newClient(t, s.URL, validStore())
			r := guideReservation()
			tc.mutate(&r)
			_, err := c.CreateReservation(context.Background(), r)
			_, uerr := c.UpdateReservation(context.Background(), 15646, "2026-11-23T11:42:07.512339+04:00", r)
			if tc.valid {
				if err != nil || uerr != nil {
					t.Fatalf("create: %v, update: %v", err, uerr)
				}
				return
			}
			wantKind(t, err, kwentra.KindInvalid)
			wantKind(t, uerr, kwentra.KindInvalid)
			if n := len(s.requests()); n != 0 {
				t.Fatalf("invalid reservation sent %d requests", n)
			}
		})
	}
}

func TestOtherLocalValidationSendsNothing(t *testing.T) {
	s := okServer(t, guideCreateResponse)
	c := newClient(t, s.URL, validStore())
	ctx := context.Background()
	_, err := c.UpdateReservation(ctx, 15646, "", guideReservation())
	wantKind(t, err, kwentra.KindInvalid)
	_, err = c.CreateProfile(ctx, kwentra.Profile{FirstName: "Lina"})
	wantKind(t, err, kwentra.KindInvalid)
	_, err = c.CreateProfile(ctx, kwentra.Profile{LastName: "Haddad"})
	wantKind(t, err, kwentra.KindInvalid)
	if n := len(s.requests()); n != 0 {
		t.Fatalf("sent %d requests", n)
	}
}
