package store

import (
	"context"
	"fmt"
	"time"
)

// ArchiveRow is one row of the booking archive.
type ArchiveRow struct {
	BookingCode string
	Payload     string
	FetchedAt   time.Time
}

// RoomUpsert is one room of a booking as it should exist at the source.
type RoomUpsert struct {
	HotelID   int64
	LineID    string
	RoomIndex int
	Status    string // "active", "cancelled" or ""
	Desired   []byte // JSON
}

// HotelIDsByTargetCode maps every hotel's target_hotel_code to its id.
func (s *Store) HotelIDsByTargetCode(ctx context.Context) (map[string]int64, error) {
	rows, err := s.pool.Query(ctx, "SELECT target_hotel_code, id FROM channel_manager.hotels")
	if err != nil {
		return nil, fmt.Errorf("store: hotel ids: %w", err)
	}
	defer rows.Close()
	m := map[string]int64{}
	for rows.Next() {
		var code string
		var id int64
		if err := rows.Scan(&code, &id); err != nil {
			return nil, fmt.Errorf("store: hotel ids: %w", err)
		}
		m[code] = id
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("store: hotel ids: %w", err)
	}
	return m, nil
}

// InitBookingCursor creates the cursor row, positioned at now, if missing.
func (s *Store) InitBookingCursor(ctx context.Context) error {
	_, err := s.pool.Exec(ctx,
		"INSERT INTO channel_manager.booking_cursor (fetched_at, booking_code) VALUES (now(), '') ON CONFLICT (id) DO NOTHING")
	if err != nil {
		return fmt.Errorf("store: init booking cursor: %w", err)
	}
	return nil
}

// BookingCursor returns the archive position.
func (s *Store) BookingCursor(ctx context.Context) (time.Time, string, error) {
	var at time.Time
	var code string
	err := s.pool.QueryRow(ctx,
		"SELECT fetched_at, booking_code FROM channel_manager.booking_cursor").Scan(&at, &code)
	if err != nil {
		return time.Time{}, "", fmt.Errorf("store: booking cursor: %w", err)
	}
	return at, code, nil
}

// SetBookingCursor stores the archive position.
func (s *Store) SetBookingCursor(ctx context.Context, fetchedAt time.Time, bookingCode string) error {
	_, err := s.pool.Exec(ctx,
		"UPDATE channel_manager.booking_cursor SET fetched_at = $1, booking_code = $2", fetchedAt, bookingCode)
	if err != nil {
		return fmt.Errorf("store: set booking cursor: %w", err)
	}
	return nil
}

// ReadArchive returns up to limit archive rows after the cursor, leaving out
// rows fetched in the last 10 seconds (writers may still be committing).
func (s *Store) ReadArchive(ctx context.Context, afterFetchedAt time.Time, afterCode string, limit int) ([]ArchiveRow, error) {
	rows, err := s.pool.Query(ctx, `SELECT booking_code, payload, fetched_at FROM raw.jpr_bookings
WHERE (fetched_at, booking_code) > ($1, $2) AND fetched_at < now() - interval '10 seconds'
ORDER BY fetched_at, booking_code LIMIT $3`, afterFetchedAt, afterCode, limit)
	if err != nil {
		return nil, fmt.Errorf("store: read archive: %w", err)
	}
	defer rows.Close()
	var out []ArchiveRow
	for rows.Next() {
		var r ArchiveRow
		if err := rows.Scan(&r.BookingCode, &r.Payload, &r.FetchedAt); err != nil {
			return nil, fmt.Errorf("store: read archive: %w", err)
		}
		out = append(out, r)
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("store: read archive: %w", err)
	}
	return out, nil
}

type roomKey struct {
	line string
	idx  int
}

// SyncBooking brings the reservation rows of one booking in line with rooms.
// Rows are never deleted, so a seq is never reused.
func (s *Store) SyncBooking(ctx context.Context, bookingCode string, rooms []RoomUpsert) error {
	if err := s.syncBooking(ctx, bookingCode, rooms); err != nil {
		return fmt.Errorf("store: sync booking: %w", err)
	}
	return nil
}

func (s *Store) syncBooking(ctx context.Context, code string, rooms []RoomUpsert) error {
	tx, err := s.pool.Begin(ctx)
	if err != nil {
		return err
	}
	defer func() { _ = tx.Rollback(ctx) }()

	if _, err := tx.Exec(ctx, "SELECT pg_advisory_xact_lock(hashtextextended($1, 0))", code); err != nil {
		return err
	}
	rows, err := tx.Query(ctx,
		"SELECT line_id, room_index FROM channel_manager.reservations WHERE booking_code = $1", code)
	if err != nil {
		return err
	}
	existing := map[roomKey]bool{}
	for rows.Next() {
		var k roomKey
		if err := rows.Scan(&k.line, &k.idx); err != nil {
			rows.Close()
			return err
		}
		existing[k] = true
	}
	rows.Close()
	if err := rows.Err(); err != nil {
		return err
	}
	var seq int
	if err := tx.QueryRow(ctx,
		"SELECT COALESCE(max(seq), 0) FROM channel_manager.reservations WHERE booking_code = $1", code).Scan(&seq); err != nil {
		return err
	}

	incoming := map[roomKey]bool{}
	for _, r := range rooms {
		k := roomKey{r.LineID, r.RoomIndex}
		incoming[k] = true
		switch {
		case existing[k]:
			if r.Status == "" {
				continue
			}
			if _, err := tx.Exec(ctx, `UPDATE channel_manager.reservations
SET desired = $4::jsonb, desired_status = $5, desired_at = now()
WHERE booking_code = $1 AND line_id = $2 AND room_index = $3
  AND (desired IS DISTINCT FROM $4::jsonb OR desired_status <> $5)`,
				code, r.LineID, r.RoomIndex, r.Desired, r.Status); err != nil {
				return err
			}
		case r.Status == "active":
			seq++
			if _, err := tx.Exec(ctx, `INSERT INTO channel_manager.reservations
(booking_code, seq, hotel_id, line_id, room_index, desired, desired_status)
VALUES ($1, $2, $3, $4, $5, $6::jsonb, $7)`,
				code, seq, r.HotelID, r.LineID, r.RoomIndex, r.Desired, r.Status); err != nil {
				return err
			}
		}
	}

	// Rooms that vanished from the booking are cancelled.
	for k := range existing {
		if incoming[k] {
			continue
		}
		if _, err := tx.Exec(ctx, `UPDATE channel_manager.reservations
SET desired_status = 'cancelled', desired_at = now()
WHERE booking_code = $1 AND line_id = $2 AND room_index = $3 AND desired_status <> 'cancelled'`,
			code, k.line, k.idx); err != nil {
			return err
		}
	}
	return tx.Commit(ctx)
}
