//go:build dbtest

package store_test

import (
	"encoding/json"
	"errors"
	"reflect"
	"strings"
	"testing"

	"github.com/jackc/pgx/v5"

	"github.com/arabiabeds/channel-manager/internal/store"
)

type hotelRow struct {
	ID                     int64
	Name, Code             string
	SourceSettings         map[string]any
	TargetSettings         map[string]any
	Enabled                bool
	Credentials, TokensEnc []byte
}

func hotelByRef(t *testing.T, conn *pgx.Conn, ref string) (hotelRow, bool) {
	t.Helper()
	var h hotelRow
	var src, tgt []byte
	err := conn.QueryRow(ctxT(t), `SELECT id, name, target_hotel_code, source_settings::text, target_settings::text,
		enabled, source_credentials_enc, source_tokens_enc
		FROM channel_manager.hotels WHERE source = 'kwentra' AND source_hotel_ref = $1`, ref).
		Scan(&h.ID, &h.Name, &h.Code, &src, &tgt, &h.Enabled, &h.Credentials, &h.TokensEnc)
	if errors.Is(err, pgx.ErrNoRows) {
		return h, false
	}
	if err != nil {
		t.Fatal(err)
	}
	if err := json.Unmarshal(src, &h.SourceSettings); err != nil {
		t.Fatal(err)
	}
	if err := json.Unmarshal(tgt, &h.TargetSettings); err != nil {
		t.Fatal(err)
	}
	return h, true
}

// mapsOf returns "kind:target=source" for every map of the hotel, sorted.
func mapsOf(t *testing.T, conn *pgx.Conn, hotelID int64) []string {
	t.Helper()
	rows, err := conn.Query(ctxT(t), `
		SELECT 'room:' || target_room_code || '=' || source_room_ref FROM channel_manager.room_maps WHERE hotel_id = $1
		UNION ALL
		SELECT 'board:' || target_board_code || '=' || source_rate_ref FROM channel_manager.rate_maps WHERE hotel_id = $1
		ORDER BY 1`, hotelID)
	if err != nil {
		t.Fatal(err)
	}
	out, err := pgx.CollectRows(rows, pgx.RowTo[string])
	if err != nil {
		t.Fatal(err)
	}
	return out
}

// snapshot is the whole content of the three onboarding tables.
func snapshot(t *testing.T, conn *pgx.Conn) string {
	t.Helper()
	var s string
	if err := conn.QueryRow(ctxT(t), `SELECT
		coalesce((SELECT jsonb_agg(to_jsonb(h) ORDER BY h.id) FROM channel_manager.hotels h), '[]')::text || '|' ||
		coalesce((SELECT jsonb_agg(to_jsonb(r) ORDER BY r.hotel_id, r.target_room_code) FROM channel_manager.room_maps r), '[]')::text || '|' ||
		coalesce((SELECT jsonb_agg(to_jsonb(b) ORDER BY b.hotel_id, b.target_board_code) FROM channel_manager.rate_maps b), '[]')::text`).Scan(&s); err != nil {
		t.Fatal(err)
	}
	return s
}

func importInput() ([]store.ImportHotel, []store.ImportMap) {
	hotels := []store.ImportHotel{
		{Line: 2, Source: "kwentra", SourceHotelRef: "1478", Name: "Palm Court Hotel", TargetHotelCode: "JP000001",
			SourceSettings: []byte(`{"channel_id": 7, "country": "SA", "manual_rate": true}`),
			TargetSettings: []byte(`{"hotel_id": 2261, "contract_type": "Allotment"}`)},
		{Line: 3, Source: "kwentra", SourceHotelRef: "1479", Name: "Dune View Inn", TargetHotelCode: "JP000002",
			SourceSettings: []byte(`{}`), TargetSettings: []byte(`{}`)},
	}
	maps := []store.ImportMap{
		{Line: 4, Source: "kwentra", SourceHotelRef: "1478", Kind: "room", TargetCode: "119458", SourceRef: "5012"},
		{Line: 5, Source: "kwentra", SourceHotelRef: "1478", Kind: "room", TargetCode: "119459", SourceRef: "5012"},
		{Line: 6, Source: "kwentra", SourceHotelRef: "1478", Kind: "board", TargetCode: "SA", SourceRef: "77"},
		{Line: 7, Source: "kwentra", SourceHotelRef: "1479", Kind: "room", TargetCode: "AD", SourceRef: "1"},
		{Line: 8, Source: "kwentra", SourceHotelRef: "1479", Kind: "board", TargetCode: "AD", SourceRef: "2"},
	}
	return hotels, maps
}

func TestImportHotelsCreatesAndIsRepeatable(t *testing.T) {
	url, conn := migrated(t)
	st := openStore(t, url)
	hotels, maps := importInput()

	res, err := st.ImportHotels(ctxT(t), hotels, maps)
	if err != nil {
		t.Fatalf("ImportHotels: %v", err)
	}
	if want := (store.ImportResult{HotelsCreated: 2, HotelsUpdated: 0, Rooms: 3, Boards: 2}); res != want {
		t.Errorf("result = %+v; want %+v", res, want)
	}
	h, ok := hotelByRef(t, conn, "1478")
	if !ok {
		t.Fatal("hotel 1478 not stored")
	}
	if h.Name != "Palm Court Hotel" || h.Code != "JP000001" || h.Enabled || h.Credentials != nil || h.TokensEnc != nil {
		t.Errorf("hotel = %+v; want Palm Court Hotel JP000001, disabled, no credentials or tokens", h)
	}
	if want := map[string]any{"channel_id": 7.0, "country": "SA", "manual_rate": true}; !reflect.DeepEqual(h.SourceSettings, want) {
		t.Errorf("source_settings = %v; want %v", h.SourceSettings, want)
	}
	if want := map[string]any{"hotel_id": 2261.0, "contract_type": "Allotment"}; !reflect.DeepEqual(h.TargetSettings, want) {
		t.Errorf("target_settings = %v; want %v", h.TargetSettings, want)
	}
	if got, want := mapsOf(t, conn, h.ID), []string{"board:SA=77", "room:119458=5012", "room:119459=5012"}; !reflect.DeepEqual(got, want) {
		t.Errorf("maps of 1478 = %v; want %v", got, want)
	}
	h2, ok := hotelByRef(t, conn, "1479")
	if !ok {
		t.Fatal("hotel 1479 not stored")
	}
	if len(h2.SourceSettings) != 0 || len(h2.TargetSettings) != 0 || h2.Enabled {
		t.Errorf("hotel 1479 = %+v; want empty settings, disabled", h2)
	}
	if got, want := mapsOf(t, conn, h2.ID), []string{"board:AD=2", "room:AD=1"}; !reflect.DeepEqual(got, want) {
		t.Errorf("maps of 1479 = %v; want %v", got, want)
	}

	before := snapshot(t, conn)
	res, err = st.ImportHotels(ctxT(t), hotels, maps)
	if err != nil {
		t.Fatalf("second ImportHotels: %v", err)
	}
	if want := (store.ImportResult{HotelsCreated: 0, HotelsUpdated: 2, Rooms: 3, Boards: 2}); res != want {
		t.Errorf("second result = %+v; want %+v", res, want)
	}
	if after := snapshot(t, conn); after != before {
		t.Errorf("second import changed the database:\nbefore %s\nafter  %s", before, after)
	}
}

func TestImportHotelsUpdateKeepsEnabledCredentialsTokens(t *testing.T) {
	url, conn := migrated(t)
	st := openStore(t, url)
	ctx := ctxT(t)
	var id int64
	if err := conn.QueryRow(ctx, `INSERT INTO channel_manager.hotels
		(name, source, source_hotel_ref, target_hotel_code, source_settings, target_settings,
		 source_credentials_enc, source_tokens_enc, enabled)
		VALUES ('Old Name', 'kwentra', '1478', 'JPOLD', '{"old_key": 1, "country": "AE"}', '{"hotel_id": 1}',
		 '\xc0ffee', '\xbeef', true) RETURNING id`).Scan(&id); err != nil {
		t.Fatal(err)
	}
	if _, err := conn.Exec(ctx, `INSERT INTO channel_manager.room_maps VALUES ($1, '119458', 'old-ref'), ($1, 'KEEP', '9')`, id); err != nil {
		t.Fatal(err)
	}
	if _, err := conn.Exec(ctx, `INSERT INTO channel_manager.rate_maps VALUES ($1, 'SA', 'old-rate'), ($1, 'MP', '99')`, id); err != nil {
		t.Fatal(err)
	}

	hotels := []store.ImportHotel{{Line: 2, Source: "kwentra", SourceHotelRef: "1478", Name: "New Name", TargetHotelCode: "JPNEW",
		SourceSettings: []byte(`{"country": "SA"}`), TargetSettings: []byte(`{}`)}}
	maps := []store.ImportMap{
		{Line: 3, Source: "kwentra", SourceHotelRef: "1478", Kind: "room", TargetCode: "119458", SourceRef: "5012"},
		{Line: 4, Source: "kwentra", SourceHotelRef: "1478", Kind: "board", TargetCode: "SA", SourceRef: "77"},
	}
	res, err := st.ImportHotels(ctx, hotels, maps)
	if err != nil {
		t.Fatalf("ImportHotels: %v", err)
	}
	if want := (store.ImportResult{HotelsCreated: 0, HotelsUpdated: 1, Rooms: 1, Boards: 1}); res != want {
		t.Errorf("result = %+v; want %+v", res, want)
	}
	h, _ := hotelByRef(t, conn, "1478")
	if h.ID != id || h.Name != "New Name" || h.Code != "JPNEW" {
		t.Errorf("hotel = %+v; want id %d, New Name, JPNEW", h, id)
	}
	if want := map[string]any{"country": "SA"}; !reflect.DeepEqual(h.SourceSettings, want) {
		t.Errorf("source_settings = %v; want replaced by %v", h.SourceSettings, want)
	}
	if len(h.TargetSettings) != 0 {
		t.Errorf("target_settings = %v; want {}", h.TargetSettings)
	}
	if !h.Enabled || string(h.Credentials) != "\xc0\xff\xee" || string(h.TokensEnc) != "\xbe\xef" {
		t.Errorf("enabled=%v credentials=%x tokens=%x; want true, c0ffee, beef untouched", h.Enabled, h.Credentials, h.TokensEnc)
	}
	want := []string{"board:MP=99", "board:SA=77", "room:119458=5012", "room:KEEP=9"}
	if got := mapsOf(t, conn, id); !reflect.DeepEqual(got, want) {
		t.Errorf("maps = %v; want %v (upserted, others kept)", got, want)
	}
}

func TestImportHotelsMapForHotelInDatabase(t *testing.T) {
	url, conn := migrated(t)
	st := openStore(t, url)
	id := insertHotel(t, conn, "t-db", "JPDB")
	maps := []store.ImportMap{
		{Line: 2, Source: "kwentra", SourceHotelRef: "t-db", Kind: "room", TargetCode: "R1", SourceRef: "1"},
		{Line: 3, Source: "kwentra", SourceHotelRef: "t-db", Kind: "board", TargetCode: "BB", SourceRef: "2"},
	}
	res, err := st.ImportHotels(ctxT(t), nil, maps)
	if err != nil {
		t.Fatalf("ImportHotels: %v", err)
	}
	if want := (store.ImportResult{Rooms: 1, Boards: 1}); res != want {
		t.Errorf("result = %+v; want %+v", res, want)
	}
	if got, want := mapsOf(t, conn, id), []string{"board:BB=2", "room:R1=1"}; !reflect.DeepEqual(got, want) {
		t.Errorf("maps = %v; want %v", got, want)
	}
}

func TestImportHotelsUnknownHotelStoresNothing(t *testing.T) {
	url, conn := migrated(t)
	st := openStore(t, url)
	existing := insertHotel(t, conn, "t-db", "JPDB")
	before := snapshot(t, conn)

	hotels := []store.ImportHotel{
		{Line: 2, Source: "kwentra", SourceHotelRef: "t-new", Name: "New Hotel", TargetHotelCode: "JPNEW",
			SourceSettings: []byte(`{}`), TargetSettings: []byte(`{}`)},
		{Line: 3, Source: "kwentra", SourceHotelRef: "t-db", Name: "Renamed", TargetHotelCode: "JPDB",
			SourceSettings: []byte(`{"country":"SA"}`), TargetSettings: []byte(`{}`)},
	}
	maps := []store.ImportMap{
		{Line: 4, Source: "kwentra", SourceHotelRef: "t-new", Kind: "room", TargetCode: "R1", SourceRef: "1"},
		{Line: 5, Source: "kwentra", SourceHotelRef: "t-db", Kind: "room", TargetCode: "R1", SourceRef: "1"},
		{Line: 7, Source: "kwentra", SourceHotelRef: "nope", Kind: "board", TargetCode: "BB", SourceRef: "2"},
	}
	_, err := st.ImportHotels(ctxT(t), hotels, maps)
	if err == nil {
		t.Fatal("ImportHotels succeeded with a map of an unknown hotel")
	}
	if !strings.Contains(err.Error(), "line 7") || !strings.Contains(err.Error(), "unknown hotel kwentra/nope") {
		t.Errorf("err = %q; want it to contain %q and %q", err, "line 7", "unknown hotel kwentra/nope")
	}
	var ie *store.ImportError
	if errors.As(err, &ie) && ie.Line != 7 {
		t.Errorf("ImportError.Line = %d; want 7", ie.Line)
	}
	if after := snapshot(t, conn); after != before {
		t.Errorf("a failed import changed the database:\nbefore %s\nafter  %s", before, after)
	}
	if _, ok := hotelByRef(t, conn, "t-new"); ok {
		t.Error("the valid hotel before the failing map was stored")
	}
	if got := mapsOf(t, conn, existing); len(got) != 0 {
		t.Errorf("maps of the existing hotel = %v; want none", got)
	}
}

func TestImportHotelsConstraintViolation(t *testing.T) {
	ok := func(line int, ref, code string) store.ImportHotel {
		return store.ImportHotel{Line: line, Source: "kwentra", SourceHotelRef: ref, Name: "Hotel " + ref, TargetHotelCode: code,
			SourceSettings: []byte(`{}`), TargetSettings: []byte(`{}`)}
	}
	cases := []struct {
		name   string
		hotels []store.ImportHotel
		maps   []store.ImportMap
		line   int
	}{
		{
			name:   "target code of a hotel in the database",
			hotels: []store.ImportHotel{ok(2, "t-a", "JPA"), ok(3, "t-b", "JPDB")},
			maps:   []store.ImportMap{{Line: 4, Source: "kwentra", SourceHotelRef: "t-a", Kind: "room", TargetCode: "R", SourceRef: "1"}},
			line:   3,
		},
		{
			name:   "target code twice in the call",
			hotels: []store.ImportHotel{ok(2, "t-a", "JPSAME"), ok(5, "t-b", "JPSAME")},
			line:   5,
		},
		{
			name: "source not kwentra",
			hotels: []store.ImportHotel{ok(2, "t-a", "JPA"), {Line: 3, Source: "elsewhere", SourceHotelRef: "t-x", Name: "Other",
				TargetHotelCode: "JPX", SourceSettings: []byte(`{}`), TargetSettings: []byte(`{}`)}},
			line: 3,
		},
		{
			name:   "empty map source ref",
			hotels: []store.ImportHotel{ok(2, "t-a", "JPA")},
			maps: []store.ImportMap{
				{Line: 3, Source: "kwentra", SourceHotelRef: "t-a", Kind: "room", TargetCode: "R", SourceRef: "1"},
				{Line: 4, Source: "kwentra", SourceHotelRef: "t-a", Kind: "board", TargetCode: "BB", SourceRef: ""},
			},
			line: 4,
		},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			url, conn := migrated(t)
			st := openStore(t, url)
			insertHotel(t, conn, "t-db", "JPDB")
			before := snapshot(t, conn)
			_, err := st.ImportHotels(ctxT(t), c.hotels, c.maps)
			if err == nil {
				t.Fatal("ImportHotels succeeded; want a constraint error")
			}
			var ie *store.ImportError
			if !errors.As(err, &ie) {
				t.Fatalf("err = %T %v; want a *store.ImportError", err, err)
			}
			if ie.Line != c.line {
				t.Errorf("ImportError.Line = %d; want %d (err %v)", ie.Line, c.line, err)
			}
			if after := snapshot(t, conn); after != before {
				t.Errorf("a failed import changed the database:\nbefore %s\nafter  %s", before, after)
			}
		})
	}
}
