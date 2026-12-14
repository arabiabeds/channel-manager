//go:build dbtest

package main_test

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

func TestBinaryImportHotels(t *testing.T) {
	url, conn := testDB(t)
	bin := buildBinary(t)
	env := []string{"DATABASE_URL=" + url} // no SECRETS_KEY

	if r := run(t, bin, env, "migrate"); r.code != 0 {
		t.Fatalf("migrate exit %d; output:\n%s", r.code, r.output)
	}

	dir := t.TempDir()
	file := filepath.Join(dir, "hotels.csv")
	csv := "\xEF\xBB\xBF" + "kind,source,source_hotel_ref,name,target_hotel_code,source.channel_id,source.country,target.hotel_id,target_code,source_ref\r\n" +
		"hotel,kwentra,1478,Palm Court Hotel,JP000001,7,SA,2261,,\r\n" +
		"room,kwentra,1478,,,,,,119458,5012\r\n" +
		"room,kwentra,1478,,,,,,119459,5012\r\n" +
		"\r\n" +
		"board,kwentra,1478,,,,,,AD,78\r\n"
	if err := os.WriteFile(file, []byte(csv), 0o600); err != nil {
		t.Fatal(err)
	}

	r := run(t, bin, env, "import-hotels", file)
	if r.code != 0 {
		t.Fatalf("import-hotels exit %d; output:\n%s", r.code, r.output)
	}
	if want := "hotels: 1 created, 0 updated; rooms: 2; boards: 1"; !strings.Contains(r.output, want) {
		t.Errorf("output does not contain %q:\n%s", want, r.output)
	}

	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()
	var id int64
	var name, src, tgt string
	var enabled bool
	if err := conn.QueryRow(ctx, `SELECT id, name, source_settings::text, target_settings::text, enabled
		FROM channel_manager.hotels WHERE source = 'kwentra' AND source_hotel_ref = '1478'`).Scan(&id, &name, &src, &tgt, &enabled); err != nil {
		t.Fatalf("hotel not stored: %v", err)
	}
	if name != "Palm Court Hotel" || enabled || src != `{"country": "SA", "channel_id": 7}` || tgt != `{"hotel_id": 2261}` {
		t.Errorf("hotel = %q enabled=%v source_settings=%s target_settings=%s", name, enabled, src, tgt)
	}
	var rooms, boards int
	if err := conn.QueryRow(ctx, `SELECT (SELECT count(*) FROM channel_manager.room_maps WHERE hotel_id = $1),
		(SELECT count(*) FROM channel_manager.rate_maps WHERE hotel_id = $1)`, id).Scan(&rooms, &boards); err != nil {
		t.Fatal(err)
	}
	if rooms != 2 || boards != 1 {
		t.Errorf("rooms=%d boards=%d; want 2 and 1", rooms, boards)
	}

	// Again: everything is an update.
	r = run(t, bin, env, "import-hotels", file)
	if r.code != 0 || !strings.Contains(r.output, "hotels: 0 created, 1 updated; rooms: 2; boards: 1") {
		t.Errorf("second import exit %d; output:\n%s", r.code, r.output)
	}

	// A file with a problem writes nothing and names the line.
	bad := filepath.Join(dir, "bad.csv")
	if err := os.WriteFile(bad, []byte("kind,source,source_hotel_ref,name,target_hotel_code\nhotel,kwentra,1500,,JP000009\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	r = run(t, bin, env, "import-hotels", bad)
	if r.code == 0 {
		t.Errorf("exit 0 for a bad file; output:\n%s", r.output)
	}
	if !strings.Contains(r.output, "line 2:") {
		t.Errorf("output does not name line 2:\n%s", r.output)
	}
	var n int
	if err := conn.QueryRow(ctx, `SELECT count(*) FROM channel_manager.hotels`).Scan(&n); err != nil || n != 1 {
		t.Errorf("hotels = %d (%v); want 1", n, err)
	}

	// A missing file fails.
	if r := run(t, bin, env, "import-hotels", filepath.Join(dir, "missing.csv")); r.code == 0 {
		t.Errorf("exit 0 for a missing file; output:\n%s", r.output)
	}
}
