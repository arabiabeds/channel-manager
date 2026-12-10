package adapter

import (
	"context"
	"encoding/json"

	"github.com/arabiabeds/channel-manager/internal/kwentra"
	"github.com/arabiabeds/channel-manager/internal/store"
)

// TokenStore is the database side of a hotel's token pair (*store.Store).
type TokenStore interface {
	HotelTokens(ctx context.Context, hotelID int64) ([]byte, error)
	ReplaceHotelTokens(ctx context.Context, hotelID int64, fn func(sealed []byte) ([]byte, error)) error
}

// Box seals and opens values (*secrets.Box).
type Box interface {
	Seal(plaintext, aad []byte) ([]byte, error)
	Open(sealed, aad []byte) ([]byte, error)
}

// hotelTokens is the kwentra.TokenStore of one hotel: the pair is stored as
// sealed JSON {"access","refresh"}.
type hotelTokens struct {
	hotelID int64
	ts      TokenStore
	box     Box
}

type tokenJSON struct {
	Access  string `json:"access"`
	Refresh string `json:"refresh"`
}

// decode reads a stored value; anything unreadable is an empty pair, which a
// fresh login repairs.
func (h hotelTokens) decode(sealed []byte) kwentra.Tokens {
	if len(sealed) == 0 {
		return kwentra.Tokens{}
	}
	plain, err := h.box.Open(sealed, store.TokensAAD(h.hotelID))
	if err != nil {
		return kwentra.Tokens{}
	}
	var t tokenJSON
	if json.Unmarshal(plain, &t) != nil {
		return kwentra.Tokens{}
	}
	return kwentra.Tokens{Access: t.Access, Refresh: t.Refresh}
}

func (h hotelTokens) Load(ctx context.Context) (kwentra.Tokens, error) {
	sealed, err := h.ts.HotelTokens(ctx, h.hotelID)
	if err != nil {
		return kwentra.Tokens{}, err
	}
	return h.decode(sealed), nil
}

func (h hotelTokens) Replace(ctx context.Context, fn func(current kwentra.Tokens) (kwentra.Tokens, error)) (kwentra.Tokens, error) {
	var out kwentra.Tokens
	err := h.ts.ReplaceHotelTokens(ctx, h.hotelID, func(sealed []byte) ([]byte, error) {
		next, err := fn(h.decode(sealed))
		if err != nil {
			return nil, err
		}
		plain, err := json.Marshal(tokenJSON{Access: next.Access, Refresh: next.Refresh})
		if err != nil {
			return nil, err
		}
		enc, err := h.box.Seal(plain, store.TokensAAD(h.hotelID))
		if err != nil {
			return nil, err
		}
		out = next
		return enc, nil
	})
	if err != nil {
		return kwentra.Tokens{}, err
	}
	return out, nil
}
