package store

import (
	"context"
	"errors"
	"fmt"
	"strconv"
	"time"

	"github.com/jackc/pgx/v5"
)

// RelayJob is one room whose desired state differs from what was applied at
// the source, with everything the relay needs to act on it.
type RelayJob struct {
	BookingCode    string
	Seq            int
	HotelID        int64
	Source         string // hotels.source
	SourceHotelRef string // hotels.source_hotel_ref
	SourceSettings []byte // hotels.source_settings JSON
	CredentialsEnc []byte // hotels.source_credentials_enc (sealed)
	Desired        []byte
	DesiredStatus  string
	DesiredAt      time.Time
	Applied        []byte // nil when NULL
	AppliedStatus  string // "" when NULL
	SourceRef      string // "" when NULL
	SourceState    []byte // nil when NULL
	Attempts       int
	SourceRoomRef  string // "" when unmapped
	SourceRateRef  string // "" when unmapped
}

// DueRelayJobs returns up to limit rooms of enabled hotels that must be sent
// to the source now, oldest change first.
func (s *Store) DueRelayJobs(ctx context.Context, limit int) ([]RelayJob, error) {
	rows, err := s.pool.Query(ctx, `SELECT r.booking_code, r.seq, r.hotel_id, h.source, h.source_hotel_ref,
  h.source_settings, h.source_credentials_enc, r.desired, r.desired_status, r.desired_at,
  r.applied, COALESCE(r.applied_status, ''), COALESCE(r.source_ref, ''), r.source_state, r.attempts,
  COALESCE(rm.source_room_ref, ''), COALESCE(ra.source_rate_ref, '')
FROM channel_manager.reservations r
JOIN channel_manager.hotels h ON h.id = r.hotel_id
LEFT JOIN channel_manager.room_maps rm ON rm.hotel_id = r.hotel_id AND rm.target_room_code = r.desired->>'room_code'
LEFT JOIN channel_manager.rate_maps ra ON ra.hotel_id = r.hotel_id AND ra.target_board_code = r.desired->>'board_code'
WHERE h.enabled
  AND (r.applied_status IS DISTINCT FROM r.desired_status
       OR (r.desired_status = 'active' AND r.applied IS DISTINCT FROM r.desired))
  AND (r.blocked_desired_at IS NULL OR r.blocked_desired_at <> r.desired_at)
  AND r.next_attempt_at <= now()
ORDER BY r.desired_at, r.booking_code, r.seq
LIMIT $1`, limit)
	if err != nil {
		return nil, fmt.Errorf("store: due relay jobs: %w", err)
	}
	defer rows.Close()
	var out []RelayJob
	for rows.Next() {
		var j RelayJob
		if err := rows.Scan(&j.BookingCode, &j.Seq, &j.HotelID, &j.Source, &j.SourceHotelRef,
			&j.SourceSettings, &j.CredentialsEnc, &j.Desired, &j.DesiredStatus, &j.DesiredAt,
			&j.Applied, &j.AppliedStatus, &j.SourceRef, &j.SourceState, &j.Attempts,
			&j.SourceRoomRef, &j.SourceRateRef); err != nil {
			return nil, fmt.Errorf("store: due relay jobs: %w", err)
		}
		out = append(out, j)
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("store: due relay jobs: %w", err)
	}
	return out, nil
}

// nullRef is "" -> NULL.
func nullRef(s string) any {
	if s == "" {
		return nil
	}
	return s
}

// RelayApplied records that the source now matches applied/appliedStatus.
func (s *Store) RelayApplied(ctx context.Context, bookingCode string, seq int, applied []byte, appliedStatus, sourceRef string, sourceState []byte) error {
	_, err := s.pool.Exec(ctx, `UPDATE channel_manager.reservations
SET applied = $3::jsonb, applied_status = $4, source_ref = $5, source_state = $6::jsonb,
    attempts = 0, next_attempt_at = now(), blocked_desired_at = NULL, blocked_reason = NULL
WHERE booking_code = $1 AND seq = $2`,
		bookingCode, seq, applied, appliedStatus, nullRef(sourceRef), sourceState)
	if err != nil {
		return fmt.Errorf("store: relay applied: %w", err)
	}
	return nil
}

// RelayBlocked parks the version desiredAt until a person looks at it or the
// booking changes.
func (s *Store) RelayBlocked(ctx context.Context, bookingCode string, seq int, desiredAt time.Time, reason, sourceRef string, sourceState []byte) error {
	if r := []rune(reason); len(r) > 500 {
		reason = string(r[:500])
	}
	_, err := s.pool.Exec(ctx, `UPDATE channel_manager.reservations
SET blocked_desired_at = $3, blocked_reason = $4, source_ref = COALESCE($5, source_ref),
    source_state = $6::jsonb, attempts = 0
WHERE booking_code = $1 AND seq = $2`,
		bookingCode, seq, desiredAt, reason, nullRef(sourceRef), sourceState)
	if err != nil {
		return fmt.Errorf("store: relay blocked: %w", err)
	}
	return nil
}

// RelayRetry schedules another try after delay.
func (s *Store) RelayRetry(ctx context.Context, bookingCode string, seq int, delay time.Duration, sourceRef string, sourceState []byte) error {
	_, err := s.pool.Exec(ctx, `UPDATE channel_manager.reservations
SET attempts = attempts + 1, next_attempt_at = now() + $3::float8 * interval '1 second',
    source_ref = COALESCE($4, source_ref), source_state = $5::jsonb
WHERE booking_code = $1 AND seq = $2`,
		bookingCode, seq, delay.Seconds(), nullRef(sourceRef), sourceState)
	if err != nil {
		return fmt.Errorf("store: relay retry: %w", err)
	}
	return nil
}

// DisableHotel switches the hotel's relay off and, if it was on, closes its
// sale in Juniper (see closeSaleTx). A hotel that is already off or unknown is
// left alone.
func (s *Store) DisableHotel(ctx context.Context, hotelID int64) error {
	tx, err := s.pool.Begin(ctx)
	if err != nil {
		return fmt.Errorf("store: disable hotel: %w", err)
	}
	defer func() { _ = tx.Rollback(ctx) }()
	var enabled bool
	err = tx.QueryRow(ctx, "SELECT enabled FROM channel_manager.hotels WHERE id = $1 FOR UPDATE", hotelID).Scan(&enabled)
	if errors.Is(err, pgx.ErrNoRows) {
		return nil
	}
	if err != nil {
		return fmt.Errorf("store: disable hotel: %w", err)
	}
	if !enabled {
		return nil
	}
	if _, err := tx.Exec(ctx, "UPDATE channel_manager.hotels SET enabled = false WHERE id = $1", hotelID); err != nil {
		return fmt.Errorf("store: disable hotel: %w", err)
	}
	if err := closeSaleTx(ctx, tx, hotelID); err != nil {
		return err
	}
	if err := tx.Commit(ctx); err != nil {
		return fmt.Errorf("store: disable hotel: %w", err)
	}
	return nil
}

// TokensAAD is the additional authenticated data of hotels.source_tokens_enc.
func TokensAAD(hotelID int64) []byte {
	return []byte("hotels.source_tokens_enc:" + strconv.FormatInt(hotelID, 10))
}

// HotelTokens returns the sealed token pair, nil when none is stored.
func (s *Store) HotelTokens(ctx context.Context, hotelID int64) ([]byte, error) {
	var sealed []byte
	err := s.pool.QueryRow(ctx, "SELECT source_tokens_enc FROM channel_manager.hotels WHERE id = $1", hotelID).Scan(&sealed)
	if errors.Is(err, pgx.ErrNoRows) {
		return nil, ErrHotelNotFound
	}
	if err != nil {
		return nil, fmt.Errorf("store: hotel tokens: %w", err)
	}
	return sealed, nil
}

// ReplaceHotelTokens runs fn on the stored sealed pair under a row lock and
// stores what it returns. If fn errors nothing is stored and its error is
// returned unchanged.
func (s *Store) ReplaceHotelTokens(ctx context.Context, hotelID int64, fn func(sealed []byte) ([]byte, error)) error {
	tx, err := s.pool.Begin(ctx)
	if err != nil {
		return fmt.Errorf("store: replace hotel tokens: %w", err)
	}
	defer func() { _ = tx.Rollback(ctx) }()
	var cur []byte
	err = tx.QueryRow(ctx, "SELECT source_tokens_enc FROM channel_manager.hotels WHERE id = $1 FOR UPDATE", hotelID).Scan(&cur)
	if errors.Is(err, pgx.ErrNoRows) {
		return ErrHotelNotFound
	}
	if err != nil {
		return fmt.Errorf("store: replace hotel tokens: %w", err)
	}
	next, err := fn(cur)
	if err != nil {
		return err
	}
	if _, err := tx.Exec(ctx, "UPDATE channel_manager.hotels SET source_tokens_enc = $2 WHERE id = $1", hotelID, next); err != nil {
		return fmt.Errorf("store: replace hotel tokens: %w", err)
	}
	if err := tx.Commit(ctx); err != nil {
		return fmt.Errorf("store: replace hotel tokens: %w", err)
	}
	return nil
}
