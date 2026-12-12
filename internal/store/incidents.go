package store

import (
	"context"
	"fmt"
)

// Incident is something a person must look at. HotelID 0, BookingCode "" and
// Seq 0 mean "none" and are stored as NULL.
type Incident struct {
	Kind, Priority string
	HotelID        int64
	BookingCode    string
	Seq            int
	Detail         string
}

// OpenIncident records the incident, or, when an open one has the same
// (kind, hotel, booking_code, seq), bumps its last_at and count.
func (s *Store) OpenIncident(ctx context.Context, in Incident) error {
	detail := in.Detail
	if r := []rune(detail); len(r) > 1000 {
		detail = string(r[:1000])
	}
	_, err := s.pool.Exec(ctx, `INSERT INTO channel_manager.incidents (kind, priority, hotel_id, booking_code, seq, detail)
VALUES ($1, $2, NULLIF($3::bigint, 0), NULLIF($4::text, ''), NULLIF($5::integer, 0), $6)
ON CONFLICT (kind, COALESCE(hotel_id, 0), COALESCE(booking_code, ''), COALESCE(seq, 0)) WHERE resolved_at IS NULL
DO UPDATE SET last_at = now(), count = channel_manager.incidents.count + 1,
  detail = EXCLUDED.detail, priority = EXCLUDED.priority`,
		in.Kind, in.Priority, in.HotelID, in.BookingCode, in.Seq, detail)
	if err != nil {
		return fmt.Errorf("store: open incident: %w", err)
	}
	return nil
}

// ResolveIncidents closes the open incident with exactly this subject, if any.
func (s *Store) ResolveIncidents(ctx context.Context, kind string, hotelID int64, bookingCode string, seq int) error {
	_, err := s.pool.Exec(ctx, `UPDATE channel_manager.incidents SET resolved_at = now()
WHERE resolved_at IS NULL AND kind = $1 AND COALESCE(hotel_id, 0) = $2
  AND COALESCE(booking_code, '') = $3 AND COALESCE(seq, 0) = $4`,
		kind, hotelID, bookingCode, seq)
	if err != nil {
		return fmt.Errorf("store: resolve incidents: %w", err)
	}
	return nil
}
