//go:build dbtest

package admin_test

import (
	"fmt"
	"net/http"
	"strconv"
	"strings"
	"sync"
	"testing"

	"github.com/arabiabeds/channel-manager/internal/store"
)

func (f *fx) num(t *testing.T, sql string, args ...any) int {
	t.Helper()
	var n int
	if err := f.conn.QueryRow(f.ctx, sql, args...).Scan(&n); err != nil {
		t.Fatalf("%s: %v", sql, err)
	}
	return n
}

func (f *fx) enabled(t *testing.T, id int64) bool {
	t.Helper()
	var e bool
	if err := f.conn.QueryRow(f.ctx, `SELECT enabled FROM channel_manager.hotels WHERE id = $1`, id).Scan(&e); err != nil {
		t.Fatal(err)
	}
	return e
}

// ssState is a fingerprint of a hotel's stop_sale_days rows.
func (f *fx) ssState(t *testing.T, id int64) string {
	t.Helper()
	var s string
	if err := f.conn.QueryRow(f.ctx, `SELECT COALESCE(string_agg(target_room_code || night || closed || reason, ',' ORDER BY target_room_code, night), '')
		FROM channel_manager.stop_sale_days WHERE hotel_id = $1`, id).Scan(&s); err != nil {
		t.Fatal(err)
	}
	return s
}

func (f *fx) relayOff(t *testing.T, id int64) int {
	return f.num(t, `SELECT count(*) FROM channel_manager.stop_sale_days WHERE hotel_id = $1 AND reason = $2 AND closed
		AND night BETWEEN current_date AND current_date + 364`, id, store.ReasonRelayOff)
}

func (f *fx) switchTo(t *testing.T, id int64, body string) (int, string) {
	t.Helper()
	resp, b := f.req(t, "POST", "/api/hotels/"+strconv.FormatInt(id, 10)+"/enabled", body)
	return resp.StatusCode, string(b)
}

func TestSwitchOverHTTPClosesAndReopensSale(t *testing.T) {
	f := newFx(t)
	h := f.hotel(t, "Live", "1", "JP1", []byte(`{"u":"x"}`))
	other := f.hotel(t, "Other", "2", "JP2", []byte(`{"u":"x"}`))
	for _, id := range []int64{h, other} {
		f.exec(t, `INSERT INTO channel_manager.room_maps VALUES ($1, '101', '3'), ($1, '102', '4')`, id)
	}

	// Validation errors change nothing.
	for _, body := range []string{`{}`, `{"enabled":false}`, `{"close_sale":true}`, `{"enabled":true,"close_sale":true}`,
		`{"enabled":true,"close_sale":false}`, `{"enabled":false,"close_sale":"yes"}`} {
		st, b := f.switchTo(t, h, body)
		if st != http.StatusBadRequest || !strings.Contains(b, `"validation"`) {
			t.Errorf("%s: %d %s; want 400 validation", body, st, b)
		}
		if !f.enabled(t, h) || f.ssState(t, h) != "" {
			t.Fatalf("%s changed the hotel", body)
		}
	}

	st, b := f.switchTo(t, h, `{"enabled":false,"close_sale":true}`)
	if st != 200 || !strings.Contains(b, `"enabled":false`) {
		t.Fatalf("switch-off: %d %s", st, b)
	}
	if n := f.relayOff(t, h); n != 2*365 {
		t.Errorf("%d relay-off nights; want %d", n, 2*365)
	}
	if f.ssState(t, other) != "" || !f.enabled(t, other) {
		t.Error("other hotel touched")
	}
	// Switching off again, with or without close_sale, changes nothing.
	snap := f.ssState(t, h)
	for _, body := range []string{`{"enabled":false,"close_sale":true}`, `{"enabled":false,"close_sale":false}`} {
		if st, b := f.switchTo(t, h, body); st != 200 {
			t.Fatalf("%s: %d %s", body, st, b)
		}
		if f.ssState(t, h) != snap {
			t.Errorf("%s on an off hotel changed rows", body)
		}
	}

	st, b = f.switchTo(t, h, `{"enabled":true}`)
	if st != 200 || !strings.Contains(b, `"enabled":true`) {
		t.Fatalf("switch-on: %d %s", st, b)
	}
	if n := f.num(t, `SELECT count(*) FROM channel_manager.stop_sale_days WHERE hotel_id = $1 AND closed`, h); n != 0 {
		t.Errorf("%d nights still closed after the switch-on", n)
	}
	if n := f.num(t, `SELECT count(*) FROM channel_manager.stop_sale_days WHERE hotel_id = $1 AND reason = $2`, h, store.ReasonRelayOn); n != 2*365 {
		t.Errorf("%d relay-on rows; want %d", n, 2*365)
	}

	// close_sale:false switches off and changes no row.
	snap = f.ssState(t, h)
	if st, b := f.switchTo(t, h, `{"enabled":false,"close_sale":false}`); st != 200 || !strings.Contains(b, `"enabled":false`) {
		t.Fatalf("switch-off without close: %d %s", st, b)
	}
	if f.enabled(t, h) || f.ssState(t, h) != snap {
		t.Error("switch-off without close_sale changed rows or did not switch off")
	}
}

// spec 4: never-live hotels get nothing from the API.
func TestSwitchOffNeverLiveOverHTTP(t *testing.T) {
	f := newFx(t)
	bare := f.hotel(t, "Bare", "1", "JP1", nil)
	f.exec(t, `INSERT INTO channel_manager.room_maps VALUES ($1, '101', '3')`, bare)
	if st, b := f.switchTo(t, bare, `{"enabled":false,"close_sale":true}`); st != 200 {
		t.Fatalf("%d %s", st, b)
	}
	if f.ssState(t, bare) != "" {
		t.Error("never-live hotel got rows")
	}
}

// spec 9: concurrent switch requests over HTTP end consistent.
func TestConcurrentSwitchesOverHTTP(t *testing.T) {
	f := newFx(t)
	h := f.hotel(t, "Live", "1", "JP1", []byte(`{"u":"x"}`))
	f.exec(t, `INSERT INTO channel_manager.room_maps VALUES ($1, '101', '3'), ($1, '102', '4')`, h)
	var wg sync.WaitGroup
	statuses := make(chan string, 64)
	for i := 0; i < 24; i++ {
		wg.Add(1)
		go func(i int) {
			defer wg.Done()
			body := `{"enabled":true}`
			if i%2 == 0 {
				body = `{"enabled":false,"close_sale":true}`
			}
			r, err := http.NewRequestWithContext(f.ctx, "POST", f.srv.URL+"/api/hotels/"+strconv.FormatInt(h, 10)+"/enabled", strings.NewReader(body))
			if err != nil {
				statuses <- err.Error()
				return
			}
			r.Header.Set("X-CM-Request", "1")
			r.AddCookie(&http.Cookie{Name: "cm_session", Value: f.tok})
			resp, err := f.srv.Client().Do(r)
			if err != nil {
				statuses <- err.Error()
				return
			}
			_ = resp.Body.Close()
			statuses <- fmt.Sprint(resp.StatusCode)
		}(i)
	}
	wg.Wait()
	close(statuses)
	for s := range statuses {
		if s != "200" {
			t.Errorf("status %s", s)
		}
	}
	off := f.relayOff(t, h)
	if f.enabled(t, h) && off != 0 {
		t.Errorf("on with %d relay-off nights", off)
	}
	if !f.enabled(t, h) && off != 0 && off != 2*365 {
		t.Errorf("off with a partial window: %d", off)
	}
}
