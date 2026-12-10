package store_test

import (
	"bytes"
	"testing"

	"github.com/arabiabeds/channel-manager/internal/store"
)

func TestCredentialsAAD(t *testing.T) {
	for _, tc := range []struct {
		id   int64
		want string
	}{
		{1, "hotels.source_credentials_enc:1"},
		{42, "hotels.source_credentials_enc:42"},
		{9223372036854775807, "hotels.source_credentials_enc:9223372036854775807"},
	} {
		if got := string(store.CredentialsAAD(tc.id)); got != tc.want {
			t.Errorf("CredentialsAAD(%d) = %q; want %q", tc.id, got, tc.want)
		}
	}
}

func TestCredentialsAADDiffersByID(t *testing.T) {
	ids := []int64{1, 2, 11, 12, 21, 100}
	for i, a := range ids {
		for _, b := range ids[i+1:] {
			if bytes.Equal(store.CredentialsAAD(a), store.CredentialsAAD(b)) {
				t.Errorf("CredentialsAAD(%d) == CredentialsAAD(%d)", a, b)
			}
		}
	}
}
