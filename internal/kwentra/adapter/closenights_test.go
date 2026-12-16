package adapter_test

import (
	"reflect"
	"sort"
	"testing"

	"github.com/arabiabeds/channel-manager/internal/relay"
)

func TestRefusedCreateCloseNights(t *testing.T) {
	const createPath = "/api/reservation/individualreservation/v2/"
	cases := []struct {
		name string
		body string
		want []string // sorted; nil = empty
	}{
		{
			"overbooking with list",
			`{"room_nights": ["The applied action is not allowed to avoid overbooking"], "overbooking": [` +
				`{"date": "2027-03-03", "room_type": 3, "overbooking_by": 2}, ` +
				`{"date": "2027-03-02", "room_type": 3, "overbooking_by": 1}, ` +
				`{"date": "2027-03-02", "room_type": 4, "overbooking_by": 1}]}`,
			[]string{"2027-03-02", "2027-03-03"},
		},
		{
			"overbooking without list",
			`{"room_nights": ["The applied action is not allowed to avoid overbooking"]}`,
			[]string{"2027-03-01", "2027-03-02", "2027-03-03"},
		},
		{"past date", `{"arrival_date": ["Arrival date can't be before audit date"]}`, nil},
		{"rate not linked", `{"error": ["The selected channel is not covered by the selected rate code BAR"]}`, nil},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			e := newEnv(t)
			e.srv.FailNext("POST", createPath, 400, tc.body)
			r := e.sync(t, newJob(baseDesired())) // stay 2027-03-01 .. 2027-03-04
			wantOutcome(t, r, relay.Blocked)
			got := append([]string(nil), r.CloseNights...)
			sort.Strings(got)
			if len(tc.want) == 0 {
				if len(got) != 0 {
					t.Errorf("CloseNights = %v; want empty", r.CloseNights)
				}
				return
			}
			if !reflect.DeepEqual(got, tc.want) {
				t.Errorf("CloseNights = %v; want %v (distinct)", r.CloseNights, tc.want)
			}
		})
	}
}
