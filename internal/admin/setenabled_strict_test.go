package admin

import (
	"net/http"
	"testing"
)

// POST /api/hotels/{id}/enabled accepts exactly {"enabled":true} or
// {"enabled":false,"close_sale":<bool>}. Cases beyond TestSetEnabledBody.
func TestSetEnabledBodyStrict(t *testing.T) {
	cases := []struct {
		name   string
		body   string
		status int
		want   []any
	}{
		{"whitespace and key order", ` { "close_sale" : false , "enabled" : false } `, 200, []any{int64(7), false, false}},
		{"null close_sale on switch-off", `{"enabled":false,"close_sale":null}`, 400, nil},
		{"null close_sale on switch-on", `{"enabled":true,"close_sale":null}`, 400, nil},
		{"unknown field on switch-on", `{"enabled":true,"extra":1}`, 400, nil},
		{"unknown field on switch-off", `{"enabled":false,"close_sale":true,"why":"x"}`, 400, nil},
		{"unknown null field", `{"enabled":true,"extra":null}`, 400, nil},
		{"close_sale object", `{"enabled":false,"close_sale":{}}`, 400, nil},
		{"close_sale array", `{"enabled":false,"close_sale":[true]}`, 400, nil},
		{"close_sale string false", `{"enabled":false,"close_sale":"false"}`, 400, nil},
		{"close_sale zero", `{"enabled":false,"close_sale":0}`, 400, nil},
		{"enabled string false", `{"enabled":"false","close_sale":true}`, 400, nil},
		{"enabled object", `{"enabled":{}}`, 400, nil},
		{"null body", `null`, 400, nil},
		{"string body", `"enabled"`, 400, nil},
		{"truncated", `{"enabled":true`, 400, nil},
		// "exactly" one object: a second value after it is not that.
		{"trailing object", `{"enabled":true}{"enabled":false,"close_sale":true}`, 400, nil},
		{"trailing garbage", `{"enabled":false,"close_sale":true} x`, 400, nil},
		// Field names other than the documented ones are unknown fields.
		{"capitalised enabled", `{"Enabled":true}`, 400, nil},
		{"capitalised close_sale", `{"enabled":false,"CLOSE_SALE":true}`, 400, nil},
		// A duplicated key leaves the meaning ambiguous.
		{"duplicate enabled", `{"enabled":true,"enabled":false,"close_sale":true}`, 400, nil},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			e := newEnv(t)
			tok := e.login(t)
			w := e.do(http.MethodPost, "/api/hotels/7/enabled", tc.body, withCookie(tok), withCSRF())
			if w.Code != tc.status {
				t.Fatalf("%s: status %d %s; want %d", tc.body, w.Code, w.Body, tc.status)
			}
			if tc.want == nil {
				if code := errCode(t, w); code != "validation" {
					t.Errorf("error code %q; want validation", code)
				}
				if e.st.called("SetHotelEnabled") {
					t.Fatalf("store written on a bad body (SetHotelEnabled%v)", e.st.enabledArgs)
				}
				return
			}
			if got := e.st.enabledArgs; got[0] != tc.want[0] || got[1] != tc.want[1] || got[2] != tc.want[2] {
				t.Fatalf("SetHotelEnabled%v; want %v", got, tc.want)
			}
		})
	}
}
