package store

import (
	"context"
	"errors"
	"fmt"
	"strconv"
)

// ErrHotelNotFound is returned when no hotel has the given id.
var ErrHotelNotFound = errors.New("store: hotel not found")

// SetHotelCredentials stores the sealed source-system credentials of a hotel.
func (s *Store) SetHotelCredentials(ctx context.Context, hotelID int64, sealed []byte) error {
	tag, err := s.pool.Exec(ctx,
		"UPDATE channel_manager.hotels SET source_credentials_enc = $2 WHERE id = $1",
		hotelID, sealed)
	if err != nil {
		return fmt.Errorf("store: set hotel credentials: %w", err)
	}
	if tag.RowsAffected() == 0 {
		return ErrHotelNotFound
	}
	return nil
}

// CredentialsAAD is the additional authenticated data every sealer and opener
// of hotels.source_credentials_enc must use for the given hotel.
func CredentialsAAD(hotelID int64) []byte {
	return []byte("hotels.source_credentials_enc:" + strconv.FormatInt(hotelID, 10))
}
