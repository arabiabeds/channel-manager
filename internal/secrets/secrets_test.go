package secrets_test

import (
	"bytes"
	"crypto/rand"
	"encoding/base64"
	"errors"
	"strconv"
	"strings"
	"testing"

	"github.com/arabiabeds/channel-manager/internal/secrets"
)

func randomKey(t *testing.T, n int) string {
	t.Helper()
	b := make([]byte, n)
	if _, err := rand.Read(b); err != nil {
		t.Fatal(err)
	}
	return base64.StdEncoding.EncodeToString(b)
}

func newBox(t *testing.T) (*secrets.Box, string) {
	t.Helper()
	k := randomKey(t, 32)
	b, err := secrets.New(k)
	if err != nil {
		t.Fatalf("New(valid key): %v", err)
	}
	return b, k
}

func TestNewKeyValidation(t *testing.T) {
	raw := make([]byte, 32)
	for i := range raw {
		raw[i] = byte(i * 7) // produces '+' and '/' in std encoding
	}
	std := base64.StdEncoding.EncodeToString(raw)
	urlEnc := base64.URLEncoding.EncodeToString(raw)
	if std == urlEnc {
		t.Fatal("test key does not distinguish std and url encodings")
	}

	tests := []struct {
		name string
		key  string
		ok   bool
	}{
		{"std 32 bytes", std, true},
		{"empty", "", false},
		{"16 bytes", randomKey(t, 16), false},
		{"24 bytes", randomKey(t, 24), false},
		{"31 bytes", randomKey(t, 31), false},
		{"33 bytes", randomKey(t, 33), false},
		{"64 bytes", randomKey(t, 64), false},
		{"url encoding", urlEnc, false},
		{"raw std without padding", base64.RawStdEncoding.EncodeToString(raw), false},
		{"not base64", "this is definitely not base64 !!!!!!!!!!!!!!", false},
		{"hex of 32 bytes", strings.Repeat("ab", 32), false},
		{"leading space", " " + std, false},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			b, err := secrets.New(tc.key)
			if tc.ok {
				if err != nil || b == nil {
					t.Fatalf("New() = %v, %v; want box, nil", b, err)
				}
				return
			}
			if !errors.Is(err, secrets.ErrInvalidKey) {
				t.Fatalf("New() err = %v; want ErrInvalidKey", err)
			}
			if b != nil {
				t.Fatal("New() returned a box together with an error")
			}
			if tc.key != "" && strings.Contains(err.Error(), tc.key) {
				t.Fatal("error contains the key")
			}
		})
	}
}

func TestSealOpenRoundTrip(t *testing.T) {
	box, _ := newBox(t)
	tests := []struct {
		name  string
		plain []byte
		aad   []byte
	}{
		{"text with aad", []byte("hunter2"), []byte("hotels/42/password")},
		{"empty plaintext", []byte{}, []byte("aad")},
		{"nil plaintext nil aad", nil, nil},
		{"nil aad", []byte("x"), nil},
		{"binary 4KiB", bytes.Repeat([]byte{0, 1, 2, 255}, 1024), []byte{0}},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			sealed, err := box.Seal(tc.plain, tc.aad)
			if err != nil {
				t.Fatalf("Seal: %v", err)
			}
			if len(sealed) < 12+len(tc.plain) {
				t.Fatalf("sealed length %d too short", len(sealed))
			}
			if len(tc.plain) >= 4 && bytes.Contains(sealed, tc.plain) {
				t.Fatal("sealed output contains the plaintext")
			}
			got, err := box.Open(sealed, tc.aad)
			if err != nil {
				t.Fatalf("Open: %v", err)
			}
			if !bytes.Equal(got, tc.plain) {
				t.Fatalf("Open = %q; want %q", got, tc.plain)
			}
		})
	}
}

func TestSealUsesFreshNonce(t *testing.T) {
	box, _ := newBox(t)
	seen := map[string]bool{}
	var prev []byte
	for i := 0; i < 50; i++ {
		s, err := box.Seal([]byte("same plaintext"), []byte("same aad"))
		if err != nil {
			t.Fatal(err)
		}
		nonce := string(s[:12])
		if seen[nonce] {
			t.Fatalf("nonce reused on call %d", i)
		}
		seen[nonce] = true
		if prev != nil && bytes.Equal(prev, s) {
			t.Fatal("identical sealed output for two calls")
		}
		prev = s
	}
}

func TestSealLayout(t *testing.T) {
	// nonce(12)||ciphertext: the rest after the 12-byte nonce is plaintext+16-byte tag.
	box, _ := newBox(t)
	plain := []byte("0123456789")
	s, err := box.Seal(plain, nil)
	if err != nil {
		t.Fatal(err)
	}
	if want := 12 + len(plain) + 16; len(s) != want {
		t.Fatalf("len(sealed) = %d; want %d (12 nonce + ct + 16 tag)", len(s), want)
	}
}

func TestOpenFailuresAreErrDecrypt(t *testing.T) {
	box, _ := newBox(t)
	other, _ := newBox(t)
	plain := []byte("top-secret-plaintext-value")
	aad := []byte("row-1/col")
	sealed, err := box.Seal(plain, aad)
	if err != nil {
		t.Fatal(err)
	}
	check := func(t *testing.T, b *secrets.Box, in, a []byte) {
		t.Helper()
		got, err := b.Open(in, a)
		if !errors.Is(err, secrets.ErrDecrypt) {
			t.Fatalf("Open err = %v; want ErrDecrypt", err)
		}
		if got != nil {
			t.Fatalf("Open returned data %q on failure", got)
		}
		if strings.Contains(err.Error(), string(plain)) {
			t.Fatal("error contains plaintext")
		}
	}

	for _, n := range []int{0, 1, 11, 12, 13, 27} {
		t.Run("short input len "+strconv.Itoa(n), func(t *testing.T) {
			check(t, box, sealed[:n], aad)
		})
	}
	t.Run("nil input", func(t *testing.T) { check(t, box, nil, aad) })

	// Flip every single byte: covers nonce, ciphertext and tag.
	for i := range sealed {
		mod := bytes.Clone(sealed)
		mod[i] ^= 0x01
		check(t, box, mod, aad)
	}
	t.Run("appended byte", func(t *testing.T) { check(t, box, append(bytes.Clone(sealed), 0), aad) })
	t.Run("different key", func(t *testing.T) { check(t, other, sealed, aad) })
	t.Run("different aad", func(t *testing.T) { check(t, box, sealed, []byte("row-2/col")) })
	t.Run("nil aad instead of aad", func(t *testing.T) { check(t, box, sealed, nil) })

	t.Run("empty plaintext tampered", func(t *testing.T) {
		s, err := box.Seal(nil, nil)
		if err != nil {
			t.Fatal(err)
		}
		s[len(s)-1] ^= 0x80
		check(t, box, s, nil)
	})
	t.Run("sealed with aad opened with nil", func(t *testing.T) {
		s, err := box.Seal([]byte("x"), nil)
		if err != nil {
			t.Fatal(err)
		}
		check(t, box, s, []byte("unexpected"))
	})
}
