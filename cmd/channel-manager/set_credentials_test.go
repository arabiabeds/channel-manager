package main

import (
	"bytes"
	"context"
	"crypto/rand"
	"encoding/base64"
	"errors"
	"fmt"
	"io"
	"strings"
	"testing"

	"github.com/arabiabeds/channel-manager/internal/secrets"
	"github.com/arabiabeds/channel-manager/internal/store"
)

const (
	usageMsg  = "usage: channel-manager set-credentials <hotel-id>"
	badInput  = "credentials on stdin must be a non-empty JSON object"
	secretStr = "Zq9-very-distinctive-secret-7Kx"
)

type fakeSealer struct {
	calls     int
	plaintext []byte
	aad       []byte
	out       []byte
	err       error
}

func (f *fakeSealer) Seal(plaintext, aad []byte) ([]byte, error) {
	f.calls++
	f.plaintext = append([]byte(nil), plaintext...)
	f.aad = append([]byte(nil), aad...)
	if f.err != nil {
		return nil, f.err
	}
	return f.out, nil
}

type fakeStore struct {
	calls  int
	id     int64
	sealed []byte
	err    error
}

func (f *fakeStore) SetHotelCredentials(_ context.Context, hotelID int64, sealed []byte) error {
	f.calls++
	f.id = hotelID
	f.sealed = append([]byte(nil), sealed...)
	return f.err
}

// spyReader records whether anything tried to read it.
type spyReader struct {
	read bool
	r    io.Reader
}

func (s *spyReader) Read(p []byte) (int, error) {
	s.read = true
	return s.r.Read(p)
}

func TestSetCredentialsBadArgs(t *testing.T) {
	cases := [][]string{
		nil,
		{},
		{"1", "2"},
		{"0"},
		{"-1"},
		{"abc"},
		{"1.5"},
		{""},
		{"0x10"},
		{"9223372036854775808"},
	}
	for _, args := range cases {
		t.Run(fmt.Sprintf("%q", args), func(t *testing.T) {
			in := &spyReader{r: strings.NewReader(`{"password":"` + secretStr + `"}`)}
			box := &fakeSealer{out: []byte("sealed")}
			st := &fakeStore{}
			err := setCredentials(context.Background(), args, in, box, st)
			if err == nil || !strings.Contains(err.Error(), usageMsg) {
				t.Errorf("err = %v; want it to contain %q", err, usageMsg)
			}
			if in.read {
				t.Error("stdin was read")
			}
			if box.calls != 0 {
				t.Errorf("Seal called %d times; want 0", box.calls)
			}
			if st.calls != 0 {
				t.Errorf("store called %d times; want 0", st.calls)
			}
		})
	}
}

func TestSetCredentialsBadStdin(t *testing.T) {
	cases := map[string]string{
		"empty object":     `{}`,
		"spaced empty obj": "  { }\n",
		"null":             `null`,
		"array":            `[]`,
		"array of secret":  `["` + secretStr + `"]`,
		"string":           `"` + secretStr + `"`,
		"number":           `123`,
		"empty":            ``,
		"whitespace":       " \n\t\r\n ",
		"malformed":        `{"password":"` + secretStr,
		"malformed tail":   `{"password":"` + secretStr + `",}`,
		"not json":         `password=` + secretStr,
	}
	for name, input := range cases {
		t.Run(name, func(t *testing.T) {
			box := &fakeSealer{out: []byte("sealed")}
			st := &fakeStore{}
			err := setCredentials(context.Background(), []string{"7"}, strings.NewReader(input), box, st)
			if err == nil || !strings.Contains(err.Error(), badInput) {
				t.Errorf("err = %v; want it to contain %q", err, badInput)
			}
			if err != nil && strings.Contains(err.Error(), secretStr) {
				t.Errorf("error leaks stdin content: %v", err)
			}
			if st.calls != 0 {
				t.Errorf("store called %d times; want 0", st.calls)
			}
		})
	}
}

// objectOfSize returns a JSON object containing secretStr that is exactly n bytes long.
func objectOfSize(t *testing.T, n int) []byte {
	t.Helper()
	head := `{"password":"` + secretStr + `","pad":"`
	tail := `"}`
	pad := n - len(head) - len(tail)
	if pad < 0 {
		t.Fatalf("size %d too small", n)
	}
	b := []byte(head + strings.Repeat("a", pad) + tail)
	if len(b) != n {
		t.Fatalf("built %d bytes; want %d", len(b), n)
	}
	return b
}

func TestSetCredentialsSizeLimit(t *testing.T) {
	t.Run("65536 bytes accepted", func(t *testing.T) {
		input := objectOfSize(t, 65536)
		box := &fakeSealer{out: []byte("sealed")}
		st := &fakeStore{}
		if err := setCredentials(context.Background(), []string{"3"}, bytes.NewReader(input), box, st); err != nil {
			t.Fatalf("err = %v; want nil", err)
		}
		if !bytes.Equal(box.plaintext, input) {
			t.Errorf("sealed plaintext is %d bytes; want the %d input bytes", len(box.plaintext), len(input))
		}
		if st.calls != 1 {
			t.Errorf("store called %d times; want 1", st.calls)
		}
	})
	t.Run("65537 bytes rejected", func(t *testing.T) {
		input := objectOfSize(t, 65537)
		box := &fakeSealer{out: []byte("sealed")}
		st := &fakeStore{}
		err := setCredentials(context.Background(), []string{"3"}, bytes.NewReader(input), box, st)
		if err == nil {
			t.Fatal("err = nil; want an error for input over 64 KiB")
		}
		if strings.Contains(err.Error(), secretStr) || strings.Contains(err.Error(), "aaaaaaaa") {
			t.Errorf("error leaks stdin content: %.200s", err)
		}
		if st.calls != 0 {
			t.Errorf("store called %d times; want 0", st.calls)
		}
	})
}

func TestSetCredentialsValid(t *testing.T) {
	trimmed := `{ "user": "u1",  "password": "` + secretStr + `" }`
	input := " \n\t" + trimmed + "\r\n  "
	sealed := []byte("opaque-sealed-bytes")
	box := &fakeSealer{out: sealed}
	st := &fakeStore{}

	if err := setCredentials(context.Background(), []string{"42"}, strings.NewReader(input), box, st); err != nil {
		t.Fatalf("err = %v; want nil", err)
	}
	if box.calls != 1 {
		t.Fatalf("Seal called %d times; want 1", box.calls)
	}
	if string(box.plaintext) != trimmed {
		t.Errorf("Seal plaintext = %q; want %q", box.plaintext, trimmed)
	}
	if !bytes.Equal(box.aad, store.CredentialsAAD(42)) {
		t.Errorf("Seal aad = %q; want %q", box.aad, store.CredentialsAAD(42))
	}
	if st.calls != 1 {
		t.Fatalf("store called %d times; want 1", st.calls)
	}
	if st.id != 42 {
		t.Errorf("store id = %d; want 42", st.id)
	}
	if !bytes.Equal(st.sealed, sealed) {
		t.Errorf("store got %q; want exactly what Seal returned %q", st.sealed, sealed)
	}
}

func TestSetCredentialsMaxID(t *testing.T) {
	box := &fakeSealer{out: []byte("s")}
	st := &fakeStore{}
	if err := setCredentials(context.Background(), []string{"9223372036854775807"}, strings.NewReader(`{"a":1}`), box, st); err != nil {
		t.Fatalf("err = %v; want nil", err)
	}
	if st.id != 9223372036854775807 {
		t.Errorf("store id = %d; want max int64", st.id)
	}
}

func TestSetCredentialsSealError(t *testing.T) {
	sealErr := errors.New("seal broke")
	box := &fakeSealer{err: sealErr}
	st := &fakeStore{}
	err := setCredentials(context.Background(), []string{"5"}, strings.NewReader(`{"a":"b"}`), box, st)
	if !errors.Is(err, sealErr) {
		t.Errorf("err = %v; want the Seal error", err)
	}
	if st.calls != 0 {
		t.Errorf("store called %d times; want 0", st.calls)
	}
}

func TestSetCredentialsStoreError(t *testing.T) {
	for _, storeErr := range []error{store.ErrHotelNotFound, errors.New("db down")} {
		t.Run(storeErr.Error(), func(t *testing.T) {
			box := &fakeSealer{out: []byte("s")}
			st := &fakeStore{err: storeErr}
			err := setCredentials(context.Background(), []string{"5"}, strings.NewReader(`{"password":"`+secretStr+`"}`), box, st)
			if !errors.Is(err, storeErr) {
				t.Errorf("err = %v; want errors.Is(err, %v)", err, storeErr)
			}
			if err != nil && strings.Contains(err.Error(), secretStr) {
				t.Errorf("error leaks stdin content: %v", err)
			}
		})
	}
}

func TestSetCredentialsRoundTrip(t *testing.T) {
	key := make([]byte, 32)
	if _, err := rand.Read(key); err != nil {
		t.Fatal(err)
	}
	box, err := secrets.New(base64.StdEncoding.EncodeToString(key))
	if err != nil {
		t.Fatal(err)
	}
	trimmed := `{"user":"u","password":"` + secretStr + `"}`
	st := &fakeStore{}
	if err := setCredentials(context.Background(), []string{"17"}, strings.NewReader("\n"+trimmed+"\n"), box, st); err != nil {
		t.Fatalf("err = %v; want nil", err)
	}
	plain, err := box.Open(st.sealed, store.CredentialsAAD(17))
	if err != nil {
		t.Fatalf("Open with hotel 17 AAD: %v", err)
	}
	if string(plain) != trimmed {
		t.Errorf("opened = %q; want %q", plain, trimmed)
	}
	if _, err := box.Open(st.sealed, store.CredentialsAAD(18)); err == nil {
		t.Error("sealed value opens with another hotel's AAD")
	}
}
