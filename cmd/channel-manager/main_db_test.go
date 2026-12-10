//go:build dbtest

package main_test

import (
	"context"
	"crypto/rand"
	"encoding/base64"
	"os"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/arabiabeds/channel-manager/internal/secrets"
	"github.com/arabiabeds/channel-manager/internal/store"
)

// testDB returns TEST_DATABASE_URL and a connection, dropping schema
// channel_manager before and after. It must only point at a throwaway database.
func testDB(t *testing.T) (string, *pgx.Conn) {
	t.Helper()
	url := os.Getenv("TEST_DATABASE_URL")
	if url == "" {
		t.Fatal("TEST_DATABASE_URL is not set; DB tests need a throwaway Postgres (see go test -tags dbtest)")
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
		if _, err := conn.Exec(c, "DROP SCHEMA IF EXISTS channel_manager CASCADE"); err != nil {
			t.Errorf("drop schema: %v", err)
		}
		if _, err := conn.Exec(c, "DROP TABLE IF EXISTS public.goose_db_version"); err != nil {
			t.Errorf("drop public goose table: %v", err)
		}
	}
	drop()
	t.Cleanup(func() {
		drop()
		_ = conn.Close(context.Background())
	})
	return url, conn
}

func TestBinarySetCredentials(t *testing.T) {
	url, conn := testDB(t)
	bin := buildBinary(t)

	key := make([]byte, 32)
	if _, err := rand.Read(key); err != nil {
		t.Fatal(err)
	}
	b64 := base64.StdEncoding.EncodeToString(key)
	env := []string{"DATABASE_URL=" + url, "SECRETS_KEY=" + b64}

	if r := run(t, bin, env, "migrate"); r.code != 0 {
		t.Fatalf("migrate exit %d; output:\n%s", r.code, r.output)
	}

	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()
	var id int64
	if err := conn.QueryRow(ctx, `INSERT INTO channel_manager.hotels
		(name, source, source_hotel_ref, target_hotel_code) VALUES ('Hotel', 'kwentra', 't-1', 'JP1') RETURNING id`).Scan(&id); err != nil {
		t.Fatalf("insert hotel: %v", err)
	}
	idStr := strconv.FormatInt(id, 10)

	const secret = "bin-Secret-9qWx-unique"
	trimmed := `{"user":"u","password":"` + secret + `"}`

	r := runStdin(t, bin, env, trimmed+"\n", "set-credentials", idStr)
	if r.code != 0 {
		t.Fatalf("set-credentials exit %d; output:\n%s", r.code, r.output)
	}
	if !strings.Contains(r.output, "credentials stored for hotel "+idStr) {
		t.Errorf("output does not say %q:\n%s", "credentials stored for hotel "+idStr, r.output)
	}
	if strings.Contains(r.output, secret) {
		t.Errorf("output leaks the secret:\n%s", r.output)
	}

	var sealed []byte
	if err := conn.QueryRow(ctx, `SELECT source_credentials_enc FROM channel_manager.hotels WHERE id = $1`, id).Scan(&sealed); err != nil {
		t.Fatal(err)
	}
	if sealed == nil {
		t.Fatal("source_credentials_enc is NULL after set-credentials")
	}
	box, err := secrets.New(b64)
	if err != nil {
		t.Fatal(err)
	}
	plain, err := box.Open(sealed, store.CredentialsAAD(id))
	if err != nil {
		t.Fatalf("stored value does not open with the hotel's AAD: %v", err)
	}
	if string(plain) != trimmed {
		t.Errorf("opened = %q; want %q", plain, trimmed)
	}

	missing := strconv.FormatInt(id+1000, 10)
	r = runStdin(t, bin, env, trimmed, "set-credentials", missing)
	if r.code == 0 {
		t.Errorf("set-credentials for non-existent hotel %s exited 0; output:\n%s", missing, r.output)
	}
	if strings.Contains(r.output, secret) {
		t.Errorf("output leaks the secret:\n%s", r.output)
	}
}
