//go:build dbtest

package store_test

import (
	"strings"
	"testing"
	"time"
	"unicode/utf8"

	"github.com/jackc/pgx/v5"

	"github.com/arabiabeds/channel-manager/internal/store"
)

type incRow struct {
	ID          int64
	Kind        string
	Priority    string
	HotelID     *int64
	BookingCode *string
	Seq         *int
	Detail      string
	FirstAt     time.Time
	LastAt      time.Time
	Count       int
	ResolvedAt  *time.Time
}

func incidentRows(t *testing.T, conn *pgx.Conn) []incRow {
	t.Helper()
	rows, err := conn.Query(ctxT(t), `SELECT id, kind, priority, hotel_id, booking_code, seq, detail,
		first_at, last_at, count, resolved_at FROM channel_manager.incidents ORDER BY id`)
	if err != nil {
		t.Fatal(err)
	}
	defer rows.Close()
	var out []incRow
	for rows.Next() {
		var r incRow
		if err := rows.Scan(&r.ID, &r.Kind, &r.Priority, &r.HotelID, &r.BookingCode, &r.Seq, &r.Detail,
			&r.FirstAt, &r.LastAt, &r.Count, &r.ResolvedAt); err != nil {
			t.Fatal(err)
		}
		out = append(out, r)
	}
	if err := rows.Err(); err != nil {
		t.Fatal(err)
	}
	return out
}

func openIncident(t *testing.T, st *store.Store, in store.Incident) {
	t.Helper()
	if err := st.OpenIncident(ctxT(t), in); err != nil {
		t.Fatalf("OpenIncident(%+v): %v", in, err)
	}
}

func TestOpenIncidentInsertsRow(t *testing.T) {
	url, conn := migrated(t)
	st := openStore(t, url)
	h := insertHotel(t, conn, "t-1", "JP1")

	openIncident(t, st, store.Incident{Kind: "relay_blocked", Priority: "high", HotelID: h, BookingCode: "BK1", Seq: 2, Detail: "kwentra overbooking"})
	openIncident(t, st, store.Incident{Kind: "booking_unreadable", Priority: "normal", Detail: "no subject"})

	rows := incidentRows(t, conn)
	if len(rows) != 2 {
		t.Fatalf("%d rows; want 2", len(rows))
	}
	r := rows[0]
	if r.Kind != "relay_blocked" || r.Priority != "high" || r.HotelID == nil || *r.HotelID != h ||
		r.BookingCode == nil || *r.BookingCode != "BK1" || r.Seq == nil || *r.Seq != 2 ||
		r.Detail != "kwentra overbooking" || r.Count != 1 || r.ResolvedAt != nil {
		t.Errorf("row = %+v", r)
	}
	n := rows[1]
	if n.HotelID != nil || n.BookingCode != nil || n.Seq != nil {
		t.Errorf("empty subject parts not NULL: hotel=%v code=%v seq=%v", n.HotelID, n.BookingCode, n.Seq)
	}
	if n.Count != 1 || n.Priority != "normal" || n.Kind != "booking_unreadable" {
		t.Errorf("row = %+v", n)
	}
}

func TestOpenIncidentRepeatBumps(t *testing.T) {
	url, conn := migrated(t)
	st := openStore(t, url)
	h := insertHotel(t, conn, "t-1", "JP1")

	openIncident(t, st, store.Incident{Kind: "relay_blocked", Priority: "normal", HotelID: h, BookingCode: "BK1", Seq: 1, Detail: "first"})
	before := incidentRows(t, conn)
	time.Sleep(50 * time.Millisecond)
	openIncident(t, st, store.Incident{Kind: "relay_blocked", Priority: "high", HotelID: h, BookingCode: "BK1", Seq: 1, Detail: "second"})
	after := incidentRows(t, conn)
	if len(after) != 1 {
		t.Fatalf("%d rows; want 1", len(after))
	}
	a, b := after[0], before[0]
	if a.Count != 2 {
		t.Errorf("count = %d; want 2", a.Count)
	}
	if !a.LastAt.After(b.LastAt) {
		t.Errorf("last_at %v did not move past %v", a.LastAt, b.LastAt)
	}
	if !a.FirstAt.Equal(b.FirstAt) {
		t.Errorf("first_at changed: %v -> %v", b.FirstAt, a.FirstAt)
	}
	if a.Detail != "second" || a.Priority != "high" {
		t.Errorf("detail/priority = %q/%q; want second/high", a.Detail, a.Priority)
	}
}

func TestOpenIncidentDistinctSubjects(t *testing.T) {
	url, conn := migrated(t)
	st := openStore(t, url)
	h1 := insertHotel(t, conn, "t-1", "JP1")
	h2 := insertHotel(t, conn, "t-2", "JP2")

	base := store.Incident{Kind: "relay_blocked", Priority: "high", HotelID: h1, BookingCode: "BK1", Seq: 1, Detail: "d"}
	variants := []store.Incident{base}
	k := base
	k.Kind = "hotel_disabled"
	variants = append(variants, k)
	k = base
	k.HotelID = h2
	variants = append(variants, k)
	k = base
	k.BookingCode = "BK2"
	variants = append(variants, k)
	k = base
	k.Seq = 2
	variants = append(variants, k)
	for _, v := range variants {
		openIncident(t, st, v)
	}
	rows := incidentRows(t, conn)
	if len(rows) != len(variants) {
		t.Fatalf("%d rows; want %d", len(rows), len(variants))
	}
	for _, r := range rows {
		if r.Count != 1 {
			t.Errorf("row %+v count = %d; want 1", r, r.Count)
		}
	}
}

func TestOpenIncidentNullSubjectParts(t *testing.T) {
	url, conn := migrated(t)
	st := openStore(t, url)
	h := insertHotel(t, conn, "t-1", "JP1")

	openIncident(t, st, store.Incident{Kind: "booking_unreadable", Priority: "high", BookingCode: "BKX", Detail: "a"})
	openIncident(t, st, store.Incident{Kind: "booking_unreadable", Priority: "high", BookingCode: "BKX", Detail: "b"})
	openIncident(t, st, store.Incident{Kind: "stop_sale_failed", Priority: "high", HotelID: h, Detail: "a"})
	openIncident(t, st, store.Incident{Kind: "stop_sale_failed", Priority: "high", HotelID: h, Detail: "b"})

	rows := incidentRows(t, conn)
	if len(rows) != 2 {
		t.Fatalf("%d rows; want 2: %+v", len(rows), rows)
	}
	for _, r := range rows {
		if r.Count != 2 || r.Detail != "b" {
			t.Errorf("row %s: count=%d detail=%q; want 2/b", r.Kind, r.Count, r.Detail)
		}
	}
}

func TestOpenIncidentDetailCut(t *testing.T) {
	url, conn := migrated(t)
	st := openStore(t, url)
	long := strings.Repeat("ü", 600) + strings.Repeat("€", 900) // 1500 runes, multi-byte
	openIncident(t, st, store.Incident{Kind: "booking_unreadable", Priority: "high", BookingCode: "BK1", Detail: long})
	rows := incidentRows(t, conn)
	if len(rows) != 1 {
		t.Fatalf("%d rows", len(rows))
	}
	d := rows[0].Detail
	if !utf8.ValidString(d) {
		t.Fatal("detail is not valid UTF-8")
	}
	if n := utf8.RuneCountInString(d); n != 1000 {
		t.Errorf("detail has %d runes; want 1000", n)
	}
	if d != string([]rune(long)[:1000]) {
		t.Error("detail is not the first 1000 runes")
	}
}

func TestOpenIncidentBadPriority(t *testing.T) {
	url, conn := migrated(t)
	st := openStore(t, url)
	err := st.OpenIncident(ctxT(t), store.Incident{Kind: "relay_blocked", Priority: "urgent", BookingCode: "BK1", Detail: "x"})
	if err == nil {
		t.Fatal("OpenIncident with priority 'urgent' succeeded")
	}
	wantCode(t, "priority urgent", err, "23514")
	if rows := incidentRows(t, conn); len(rows) != 0 {
		t.Errorf("%d rows written", len(rows))
	}
}

func TestResolveIncidents(t *testing.T) {
	url, conn := migrated(t)
	st := openStore(t, url)
	ctx := ctxT(t)
	h := insertHotel(t, conn, "t-1", "JP1")

	target := store.Incident{Kind: "relay_blocked", Priority: "high", HotelID: h, BookingCode: "BK1", Seq: 1, Detail: "d"}
	others := []store.Incident{
		{Kind: "hotel_disabled", Priority: "high", HotelID: h, BookingCode: "BK1", Seq: 1, Detail: "d"},
		{Kind: "relay_blocked", Priority: "high", HotelID: h, BookingCode: "BK1", Seq: 2, Detail: "d"},
		{Kind: "relay_blocked", Priority: "high", HotelID: h, BookingCode: "BK2", Seq: 1, Detail: "d"},
		{Kind: "relay_blocked", Priority: "high", HotelID: h, Detail: "d"},
		{Kind: "relay_blocked", Priority: "high", BookingCode: "BK1", Seq: 1, Detail: "d"},
	}
	openIncident(t, st, target)
	for _, o := range others {
		openIncident(t, st, o)
	}
	if err := st.ResolveIncidents(ctx, "relay_blocked", h, "BK1", 1); err != nil {
		t.Fatalf("ResolveIncidents: %v", err)
	}
	rows := incidentRows(t, conn)
	if len(rows) != 1+len(others) {
		t.Fatalf("%d rows", len(rows))
	}
	if rows[0].ResolvedAt == nil {
		t.Error("target row not resolved")
	} else if d := time.Since(*rows[0].ResolvedAt); d < -time.Minute || d > time.Minute {
		t.Errorf("resolved_at = %v; want about now", *rows[0].ResolvedAt)
	}
	for _, r := range rows[1:] {
		if r.ResolvedAt != nil {
			t.Errorf("other row resolved: %+v", r)
		}
	}

	// Nothing matching: not an error.
	if err := st.ResolveIncidents(ctx, "stop_sale_failed", h, "", 0); err != nil {
		t.Errorf("ResolveIncidents with no match: %v", err)
	}

	// Same subject again opens a new row.
	openIncident(t, st, target)
	rows = incidentRows(t, conn)
	if len(rows) != 2+len(others) {
		t.Fatalf("%d rows after reopen; want %d", len(rows), 2+len(others))
	}
	last := rows[len(rows)-1]
	if last.Count != 1 || last.ResolvedAt != nil || last.Kind != "relay_blocked" || last.Seq == nil || *last.Seq != 1 {
		t.Errorf("new row = %+v; want an open row with count 1", last)
	}
	if rows[0].Count != 1 || rows[0].ResolvedAt == nil {
		t.Errorf("resolved row changed: %+v", rows[0])
	}
}
