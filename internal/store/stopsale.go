package store

import (
	"context"
	"fmt"
	"time"
)

// CloseNights marks nights as to-be-closed for every target room code of the
// hotel mapped to sourceRoomRef. nights are YYYY-MM-DD. A night already
// closed is left unchanged, except a relay-off night, which takes the
// refusal's reason so that switching the relay on keeps it closed.
func (s *Store) CloseNights(ctx context.Context, hotelID int64, sourceRoomRef string, nights []string, reason string) error {
	_, err := s.pool.Exec(ctx, `INSERT INTO channel_manager.stop_sale_days (hotel_id, target_room_code, night, closed, reason)
SELECT rm.hotel_id, rm.target_room_code, n::date, true, $4
FROM channel_manager.room_maps rm, unnest($3::text[]) AS n
WHERE rm.hotel_id = $1 AND rm.source_room_ref = $2
ON CONFLICT (hotel_id, target_room_code, night) DO UPDATE
SET closed = true, reason = EXCLUDED.reason, changed_at = now(), attempts = CASE WHEN channel_manager.stop_sale_days.applied_closed IS NULL THEN channel_manager.stop_sale_days.attempts ELSE 0 END, next_attempt_at = now()
WHERE NOT channel_manager.stop_sale_days.closed OR channel_manager.stop_sale_days.reason = '`+ReasonRelayOff+`'`,
		hotelID, sourceRoomRef, nights, reason)
	if err != nil {
		return fmt.Errorf("store: close nights: %w", err)
	}
	return nil
}

// applied_closed records what was last written to Juniper; NULL means it is
// not known. With attempts = 0 nothing was ever written; with attempts > 0 a
// write was tried, failed here and may have reached Juniper. attempts is kept
// on such a row until a write succeeds, so the night is written again whatever
// way it flips meanwhile.

// StopSaleRow is one night whose booking-engine state is not yet as wanted.
type StopSaleRow struct {
	HotelID        int64
	TargetSettings []byte
	RoomCode       string
	Night          string // YYYY-MM-DD
	Closed         bool
	Attempts       int
	NeverWritten   bool // applied_closed IS NULL and no write tried: Juniper was never told anything about this night
}

// DueStopSales returns up to limit nights to write now, of all hotels.
func (s *Store) DueStopSales(ctx context.Context, limit int) ([]StopSaleRow, error) {
	rows, err := s.pool.Query(ctx, `SELECT d.hotel_id, h.target_settings, d.target_room_code,
  to_char(d.night, 'YYYY-MM-DD'), d.closed, d.attempts,
  d.applied_closed IS NULL AND d.attempts = 0
FROM channel_manager.stop_sale_days d
JOIN channel_manager.hotels h ON h.id = d.hotel_id
WHERE d.closed IS DISTINCT FROM d.applied_closed AND d.next_attempt_at <= now()
ORDER BY d.hotel_id, d.target_room_code, d.night
LIMIT $1`, limit)
	if err != nil {
		return nil, fmt.Errorf("store: due stop sales: %w", err)
	}
	defer rows.Close()
	var out []StopSaleRow
	for rows.Next() {
		var r StopSaleRow
		if err := rows.Scan(&r.HotelID, &r.TargetSettings, &r.RoomCode, &r.Night, &r.Closed, &r.Attempts, &r.NeverWritten); err != nil {
			return nil, fmt.Errorf("store: due stop sales: %w", err)
		}
		out = append(out, r)
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("store: due stop sales: %w", err)
	}
	return out, nil
}

// StopSaleKey identifies one stop_sale_days row.
type StopSaleKey struct {
	HotelID         int64
	RoomCode, Night string
}

func splitKeys(keys []StopSaleKey) (hotels []int64, rooms, nights []string) {
	for _, k := range keys {
		hotels = append(hotels, k.HotelID)
		rooms = append(rooms, k.RoomCode)
		nights = append(nights, k.Night)
	}
	return
}

// StopSalesApplied records that the rows were written as closed (or open when
// closed is false), whatever their closed value is now. A row whose closed
// value changed meanwhile stays due and gets the opposite call.
func (s *Store) StopSalesApplied(ctx context.Context, keys []StopSaleKey, closed bool) error {
	if len(keys) == 0 {
		return nil
	}
	h, r, n := splitKeys(keys)
	_, err := s.pool.Exec(ctx, `UPDATE channel_manager.stop_sale_days d SET applied_closed = $4, attempts = 0
FROM unnest($1::bigint[], $2::text[], $3::text[]) AS k(hotel_id, room, night)
WHERE d.hotel_id = k.hotel_id AND d.target_room_code = k.room AND d.night = k.night::date`,
		h, r, n, closed)
	if err != nil {
		return fmt.Errorf("store: stop sales applied: %w", err)
	}
	return nil
}

// StopSalesRetry postpones the rows by delay and counts the attempt. The write
// may have reached Juniper although it failed here, so what Juniper holds is
// no longer known: applied_closed is cleared, and the wanted value is written
// even when the night flips back before the retry.
func (s *Store) StopSalesRetry(ctx context.Context, keys []StopSaleKey, delay time.Duration) error {
	if len(keys) == 0 {
		return nil
	}
	h, r, n := splitKeys(keys)
	_, err := s.pool.Exec(ctx, `UPDATE channel_manager.stop_sale_days d
SET applied_closed = NULL, attempts = attempts + 1, next_attempt_at = now() + $4 * interval '1 second'
FROM unnest($1::bigint[], $2::text[], $3::text[]) AS k(hotel_id, room, night)
WHERE d.hotel_id = k.hotel_id AND d.target_room_code = k.room AND d.night = k.night::date`,
		h, r, n, delay.Seconds())
	if err != nil {
		return fmt.Errorf("store: stop sales retry: %w", err)
	}
	return nil
}

// StopSalesPostpone postpones the rows by delay without counting an attempt:
// no write was tried, so applied_closed still holds.
func (s *Store) StopSalesPostpone(ctx context.Context, keys []StopSaleKey, delay time.Duration) error {
	if len(keys) == 0 {
		return nil
	}
	h, r, n := splitKeys(keys)
	_, err := s.pool.Exec(ctx, `UPDATE channel_manager.stop_sale_days d
SET next_attempt_at = now() + $4 * interval '1 second'
FROM unnest($1::bigint[], $2::text[], $3::text[]) AS k(hotel_id, room, night)
WHERE d.hotel_id = k.hotel_id AND d.target_room_code = k.room AND d.night = k.night::date`,
		h, r, n, delay.Seconds())
	if err != nil {
		return fmt.Errorf("store: stop sales postpone: %w", err)
	}
	return nil
}
