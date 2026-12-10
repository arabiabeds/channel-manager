package store_test

import (
	"bytes"
	"testing"

	"github.com/arabiabeds/channel-manager/internal/store"
)

func TestTokensAAD(t *testing.T) {
	for _, tc := range []struct {
		id   int64
		want string
	}{
		{1, "hotels.source_tokens_enc:1"},
		{42, "hotels.source_tokens_enc:42"},
		{9223372036854775807, "hotels.source_tokens_enc:9223372036854775807"},
	} {
		if got := string(store.TokensAAD(tc.id)); got != tc.want {
			t.Errorf("TokensAAD(%d) = %q; want %q", tc.id, got, tc.want)
		}
	}
	if bytes.Equal(store.TokensAAD(7), store.CredentialsAAD(7)) {
		t.Error("TokensAAD equals CredentialsAAD for the same hotel")
	}
}
