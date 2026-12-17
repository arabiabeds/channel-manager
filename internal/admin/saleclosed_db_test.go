//go:build dbtest

package admin_test

import (
	"encoding/json"
	"io"
	"log/slog"
	"strconv"
	"testing"

	"github.com/arabiabeds/channel-manager/internal/relay"
)

// apiSaleClosed returns sale_closed of hotel id as each admin endpoint
// reports it, keyed by endpoint.
func (f *fx) apiSaleClosed(t *testing.T, id int64) map[string]bool {
	t.Helper()
	out := map[string]bool{}
	get := func(path string, v any) {
		t.Helper()
		resp, b := f.req(t, "GET", path, "")
		if resp.StatusCode != 200 {
			t.Fatalf("GET %s: %d %s", path, resp.StatusCode, b)
		}
		if err := json.Unmarshal(b, v); err != nil {
			t.Fatalf("GET %s: %v", path, err)
		}
	}
	type item struct {
		ID         int64 `json:"id"`
		HotelID    int64 `json:"hotel_id"`
		SaleClosed *bool `json:"sale_closed"`
	}
	var list struct{ Items []item }
	get("/api/hotels", &list)
	for _, h := range list.Items {
		if h.ID == id && h.SaleClosed != nil {
			out["hotels"] = *h.SaleClosed
		}
	}
	var one item
	get("/api/hotels/"+strconv.FormatInt(id, 10), &one)
	if one.SaleClosed != nil {
		out["hotel"] = *one.SaleClosed
	}
	var ss struct{ Items []item }
	get("/api/stop-sale", &ss)
	for _, h := range ss.Items {
		if h.HotelID == id && h.SaleClosed != nil {
			out["stop-sale"] = *h.SaleClosed
		}
	}
	var days item
	get("/api/stop-sale/"+strconv.FormatInt(id, 10), &days)
	if days.SaleClosed != nil {
		out["stop-sale/{id}"] = *days.SaleClosed
	}
	return out
}

func (f *fx) wantAPISaleClosed(t *testing.T, id int64, want bool, step string) {
	t.Helper()
	got := f.apiSaleClosed(t, id)
	for _, ep := range []string{"hotels", "hotel", "stop-sale", "stop-sale/{id}"} {
		v, ok := got[ep]
		if !ok || v != want {
			t.Errorf("%s: %s sale_closed = %v (present %v); want %v", step, ep, v, ok, want)
		}
	}
	if n := f.num(t, `SELECT count(*) FROM channel_manager.hotels WHERE id = $1 AND sale_closed = $2`, id, want); n != 1 {
		t.Errorf("%s: column sale_closed != %v", step, want)
	}
}

// switchSaleClosed posts a switch and returns sale_closed of the response.
func (f *fx) switchSaleClosed(t *testing.T, id int64, body string) bool {
	t.Helper()
	st, b := f.switchTo(t, id, body)
	if st != 200 {
		t.Fatalf("%s: %d %s", body, st, b)
	}
	var r struct {
		SaleClosed *bool `json:"sale_closed"`
	}
	if err := json.Unmarshal([]byte(b), &r); err != nil || r.SaleClosed == nil {
		t.Fatalf("%s: response without sale_closed: %s", body, b)
	}
	return *r.SaleClosed
}

func TestSaleClosedOverHTTP(t *testing.T) {
	f := newFx(t)
	h := f.hotel(t, "Live", "1", "JP1", []byte(`{"u":"x"}`))
	roomless := f.hotel(t, "Roomless", "2", "JP2", []byte(`{"u":"x"}`))
	noClose := f.hotel(t, "NoClose", "3", "JP3", []byte(`{"u":"x"}`))
	f.exec(t, `INSERT INTO channel_manager.room_maps VALUES ($1, '101', '3'), ($2, '101', '3')`, h, noClose)

	for _, id := range []int64{h, roomless, noClose} {
		f.wantAPISaleClosed(t, id, false, "initially")
	}
	if !f.switchSaleClosed(t, h, `{"enabled":false,"close_sale":true}`) {
		t.Error("switch-off with close: response sale_closed false")
	}
	f.wantAPISaleClosed(t, h, true, "after switch-off with close")

	if !f.switchSaleClosed(t, roomless, `{"enabled":false,"close_sale":true}`) {
		t.Error("roomless switch-off with close: response sale_closed false")
	}
	f.wantAPISaleClosed(t, roomless, true, "roomless after switch-off with close")

	if f.switchSaleClosed(t, noClose, `{"enabled":false,"close_sale":false}`) {
		t.Error("switch-off without close: response sale_closed true")
	}
	f.wantAPISaleClosed(t, noClose, false, "after switch-off without close")

	if f.switchSaleClosed(t, h, `{"enabled":true}`) {
		t.Error("switch-on: response sale_closed true")
	}
	f.wantAPISaleClosed(t, h, false, "after switch-on")
	f.wantAPISaleClosed(t, roomless, true, "roomless untouched by another hotel's switch-on")

	// Switch-on by SQL: the column stays true until the watcher runs.
	f.exec(t, `UPDATE channel_manager.hotels SET enabled = true WHERE id = $1`, roomless)
	f.wantAPISaleClosed(t, roomless, true, "after SQL switch-on, before the watcher")
	w := relay.NewOffWatch(f.st, slog.New(slog.NewTextHandler(io.Discard, nil)))
	if err := w.RunOnce(f.ctx); err != nil {
		t.Fatal(err)
	}
	f.wantAPISaleClosed(t, roomless, false, "after the watcher")
}
