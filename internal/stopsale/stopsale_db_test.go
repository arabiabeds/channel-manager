//go:build dbtest

package stopsale_test

import (
	"context"
	"encoding/xml"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/arabiabeds/channel-manager/internal/juniper"
	"github.com/arabiabeds/channel-manager/internal/stopsale"
	"github.com/arabiabeds/channel-manager/internal/store"
)

const (
	e2eOK     = `<soap:Envelope xmlns:soap="http://schemas.xmlsoap.org/soap/envelope/"><soap:Body><HotelStopSaleUpdateResponse xmlns="http://www.juniper.es/webservice/2007/"><HotelStopSaleUpdateRS IntCode="abc" TimeStamp="2026-01-01T00:00:00"/></HotelStopSaleUpdateResponse></soap:Body></soap:Envelope>`
	e2eErrors = `<soap:Envelope xmlns:soap="http://schemas.xmlsoap.org/soap/envelope/"><soap:Body><HotelStopSaleUpdateResponse xmlns="http://www.juniper.es/webservice/2007/"><HotelStopSaleUpdateRS IntCode="abc" TimeStamp="2026-01-01T00:00:00"><Errors><Error Code="IP_NOT_REGISTERED"><Text>not allowed</Text></Error></Errors></HotelStopSaleUpdateRS></HotelStopSaleUpdateResponse></soap:Body></soap:Envelope>`
)

func e2eDB(t *testing.T) (string, *pgx.Conn) {
	t.Helper()
	url := os.Getenv("TEST_DATABASE_URL")
	if url == "" {
		t.Fatal("TEST_DATABASE_URL is not set; DB tests need a throwaway Postgres")
	}
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	conn, err := pgx.Connect(ctx, url)
	if err != nil {
		t.Fatalf("connect: %v", err)
	}
	drop := func() {
		c, cancel := context.WithTimeout(context.Background(), 10*time.Second)
		defer cancel()
		for _, q := range []string{"DROP SCHEMA IF EXISTS channel_manager CASCADE", "DROP TABLE IF EXISTS public.goose_db_version"} {
			if _, err := conn.Exec(c, q); err != nil {
				t.Errorf("%s: %v", q, err)
			}
		}
	}
	drop()
	t.Cleanup(func() {
		drop()
		_ = conn.Close(context.Background())
	})
	return url, conn
}

type xel struct {
	XMLName xml.Name
	Attrs   []xml.Attr `xml:",any,attr"`
	Nodes   []xel      `xml:",any"`
	Text    string     `xml:",chardata"`
}

func (n xel) all(local string) []xel {
	var out []xel
	if n.XMLName.Local == local {
		out = append(out, n)
	}
	for _, c := range n.Nodes {
		out = append(out, c.all(local)...)
	}
	return out
}

func (n xel) val(name string) string {
	for _, a := range n.Attrs {
		if a.Name.Local == name {
			return a.Value
		}
	}
	for _, c := range n.Nodes {
		if c.XMLName.Local == name {
			return strings.TrimSpace(c.Text)
		}
	}
	return ""
}

type capServer struct {
	*httptest.Server
	mu     sync.Mutex
	bodies [][]byte
}

func newCapServer(t *testing.T, answer string) *capServer {
	t.Helper()
	s := &capServer{}
	s.Server = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		b, _ := io.ReadAll(r.Body)
		s.mu.Lock()
		s.bodies = append(s.bodies, b)
		s.mu.Unlock()
		w.Header().Set("Content-Type", "text/xml; charset=utf-8")
		_, _ = io.WriteString(w, answer)
	}))
	t.Cleanup(s.Close)
	return s
}

func (s *capServer) got() [][]byte {
	s.mu.Lock()
	defer s.mu.Unlock()
	return append([][]byte(nil), s.bodies...)
}

func TestEndToEndStopSale(t *testing.T) {
	url, conn := e2eDB(t)
	ctx, cancel := context.WithTimeout(context.Background(), 60*time.Second)
	defer cancel()
	if err := store.Migrate(ctx, url); err != nil {
		t.Fatalf("Migrate: %v", err)
	}
	st, err := store.Open(ctx, url)
	if err != nil {
		t.Fatalf("Open: %v", err)
	}
	defer st.Close()
	exec := func(q string, args ...any) {
		t.Helper()
		if _, err := conn.Exec(ctx, q, args...); err != nil {
			t.Fatalf("%s: %v", q, err)
		}
	}

	var hotel int64
	if err := conn.QueryRow(ctx, `INSERT INTO channel_manager.hotels
		(name, source, source_hotel_ref, target_hotel_code, target_settings)
		VALUES ('Hotel', 'kwentra', 't-77', 'JP77', '{"hotel_id": 2261}') RETURNING id`).Scan(&hotel); err != nil {
		t.Fatal(err)
	}
	exec(`INSERT INTO channel_manager.room_maps (hotel_id, target_room_code, source_room_ref) VALUES
		($1, '195171', 'r-1'), ($1, '195172', 'r-1')`, hotel)
	nights := []string{"2026-09-24", "2026-09-25", "2026-09-26"}
	if err := st.CloseNights(ctx, hotel, "r-1", nights, "BK1-1 overbooking"); err != nil {
		t.Fatalf("CloseNights: %v", err)
	}

	// Phase 1: success.
	ok := newCapServer(t, e2eOK)
	w := stopsale.New(st, juniper.NewStopSale(ok.URL, "writer@example.invalid", "Pw-e2e-1", ok.Client()), discard())
	if err := w.RunOnce(ctx); err != nil {
		t.Fatalf("RunOnce: %v", err)
	}
	bodies := ok.got()
	if len(bodies) != 1 {
		t.Fatalf("server got %d requests; want 1", len(bodies))
	}
	var root xel
	if err := xml.Unmarshal(bodies[0], &root); err != nil {
		t.Fatalf("request not XML: %v", err)
	}
	rqs := root.all("HotelStopSaleUpdateRequest")
	if len(rqs) != 1 || rqs[0].val("HotelCode") != "2261" {
		t.Fatalf("HotelStopSaleUpdateRequest = %+v; want one with HotelCode 2261", rqs)
	}
	sales := rqs[0].all("StopSale")
	if len(sales) != 2 {
		t.Fatalf("%d StopSale elements; want 2", len(sales))
	}
	codes := map[string]bool{}
	for _, s := range sales {
		if s.val("Action") != "Close" {
			t.Errorf("Action = %q; want Close", s.val("Action"))
		}
		rts := s.all("RoomType")
		if len(rts) != 1 {
			t.Errorf("%d RoomType; want 1", len(rts))
			continue
		}
		codes[rts[0].val("Code")] = true
		ds := s.all("Date")
		if len(ds) != 1 || ds[0].val("From") != "2026-09-24" || ds[0].val("To") != "2026-09-26" {
			t.Errorf("room %s dates = %+v; want one range 2026-09-24..2026-09-26", rts[0].val("Code"), ds)
		}
	}
	if !codes["195171"] || !codes["195172"] {
		t.Errorf("room types = %v; want 195171 and 195172", codes)
	}
	var n, appliedTrue int
	if err := conn.QueryRow(ctx, `SELECT count(*), count(*) FILTER (WHERE applied_closed IS TRUE)
		FROM channel_manager.stop_sale_days WHERE hotel_id = $1`, hotel).Scan(&n, &appliedTrue); err != nil {
		t.Fatal(err)
	}
	if n != 6 || appliedTrue != 6 {
		t.Errorf("rows = %d, applied_closed true = %d; want 6/6", n, appliedTrue)
	}
	due, err := st.DueStopSales(ctx, 500)
	if err != nil {
		t.Fatal(err)
	}
	if len(due) != 0 {
		t.Errorf("DueStopSales = %+v; want empty", due)
	}

	// Phase 2: the booking engine refuses.
	bad := newCapServer(t, e2eErrors)
	w = stopsale.New(st, juniper.NewStopSale(bad.URL, "writer@example.invalid", "Pw-e2e-1", bad.Client()), discard())
	exec(`UPDATE channel_manager.stop_sale_days SET closed = false, next_attempt_at = now()
		WHERE hotel_id = $1 AND target_room_code = '195171' AND night = '2026-09-25'`, hotel)
	if err := w.RunOnce(ctx); err != nil {
		t.Fatalf("RunOnce (refused): %v", err)
	}
	if len(bad.got()) != 1 {
		t.Errorf("refusing server got %d requests; want 1", len(bad.got()))
	}
	var closed bool
	var applied *bool
	var attempts int
	var later bool
	if err := conn.QueryRow(ctx, `SELECT closed, applied_closed, attempts, next_attempt_at > now()
		FROM channel_manager.stop_sale_days WHERE hotel_id = $1 AND target_room_code = '195171' AND night = '2026-09-25'`,
		hotel).Scan(&closed, &applied, &attempts, &later); err != nil {
		t.Fatal(err)
	}
	// The failed Open may have reached Juniper: what it holds is unknown.
	if closed || applied != nil || attempts != 1 || !later {
		t.Errorf("row: closed=%v applied=%v attempts=%d later=%v; want false/NULL/1/true", closed, applied, attempts, later)
	}
	var open int
	if err := conn.QueryRow(ctx, `SELECT count(*) FROM channel_manager.incidents
		WHERE kind = 'stop_sale_failed' AND hotel_id = $1 AND resolved_at IS NULL`, hotel).Scan(&open); err != nil {
		t.Fatal(err)
	}
	if open != 1 {
		t.Errorf("open stop_sale_failed incidents for the hotel = %d; want 1", open)
	}
}
