package store

import (
	"context"
	"errors"
	"fmt"
	"time"

	"github.com/jackc/pgx/v5"
)

// InboundEvent is one row of inbound_events. A zero EventTime is NULL.
type InboundEvent struct {
	Source, SourceEventID string
	BodySHA256            []byte
	HubEventID            string
	SourceHotelRef        string
	DataType              string
	EventTime             time.Time
	ReceivedAt            time.Time
	Body                  []byte
}

// EventAvail sets the availability of one source room for From..To inclusive (YYYY-MM-DD).
type EventAvail struct {
	RoomRef, From, To string
	Avail             int
}

// EventRate sets the rate of one source rate plan and room for From..To inclusive.
type EventRate struct {
	RateRef, RoomRef, From, To, Currency string
	Adults                               [6]string
	Child                                [3]string
}

// EventChanges is what one event changes; At is its effective event time.
type EventChanges struct {
	Avail []EventAvail
	Rates []EventRate
	At    time.Time
}

// SaveEvent stores the event; a duplicate of the same key is silently ignored.
func (s *Store) SaveEvent(ctx context.Context, ev InboundEvent) error {
	var et any
	if !ev.EventTime.IsZero() {
		et = ev.EventTime
	}
	_, err := s.pool.Exec(ctx, `INSERT INTO channel_manager.inbound_events
(source, source_event_id, body_sha256, hub_event_id, source_hotel_ref, data_type, event_time, body)
VALUES ($1, $2, $3, $4, $5, $6, $7, $8)
ON CONFLICT (source, source_event_id, body_sha256) DO NOTHING`,
		ev.Source, ev.SourceEventID, ev.BodySHA256, ev.HubEventID, ev.SourceHotelRef, ev.DataType, et, ev.Body)
	if err != nil {
		return fmt.Errorf("store: save event: %w", err)
	}
	return nil
}

// PendingEvents returns up to limit events not yet applied, oldest first.
func (s *Store) PendingEvents(ctx context.Context, limit int) ([]InboundEvent, error) {
	rows, err := s.pool.Query(ctx, `SELECT source, source_event_id, body_sha256, hub_event_id,
  COALESCE(source_hotel_ref, ''), COALESCE(data_type, ''), event_time, received_at, body
FROM channel_manager.inbound_events
WHERE applied_at IS NULL
ORDER BY received_at, source, source_event_id
LIMIT $1`, limit)
	if err != nil {
		return nil, fmt.Errorf("store: pending events: %w", err)
	}
	defer rows.Close()
	var out []InboundEvent
	for rows.Next() {
		var ev InboundEvent
		var et *time.Time
		if err := rows.Scan(&ev.Source, &ev.SourceEventID, &ev.BodySHA256, &ev.HubEventID,
			&ev.SourceHotelRef, &ev.DataType, &et, &ev.ReceivedAt, &ev.Body); err != nil {
			return nil, fmt.Errorf("store: pending events: %w", err)
		}
		if et != nil {
			ev.EventTime = *et
		}
		out = append(out, ev)
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("store: pending events: %w", err)
	}
	return out, nil
}

const markApplied = `UPDATE channel_manager.inbound_events SET applied_at = now()
WHERE source = $1 AND source_event_id = $2 AND body_sha256 = $3`

// SkipEvent marks the event applied without changing anything else.
func (s *Store) SkipEvent(ctx context.Context, ev InboundEvent) error {
	if _, err := s.pool.Exec(ctx, markApplied, ev.Source, ev.SourceEventID, ev.BodySHA256); err != nil {
		return fmt.Errorf("store: skip event: %w", err)
	}
	return nil
}

// HotelBySourceRef finds the hotel of a source and its source_settings.
func (s *Store) HotelBySourceRef(ctx context.Context, source, ref string) (int64, []byte, bool, error) {
	var id int64
	var settings []byte
	err := s.pool.QueryRow(ctx, `SELECT id, source_settings FROM channel_manager.hotels
WHERE source = $1 AND source_hotel_ref = $2`, source, ref).Scan(&id, &settings)
	if errors.Is(err, pgx.ErrNoRows) {
		return 0, nil, false, nil
	}
	if err != nil {
		return 0, nil, false, fmt.Errorf("store: hotel by source ref: %w", err)
	}
	return id, settings, true, nil
}

// nightsToReopen is the FROM and WHERE of the nights positive availability
// would reopen: closed, and older than the availability event.
const nightsToReopen = `
FROM channel_manager.room_maps rm, channel_manager.ari_avail a
WHERE rm.hotel_id = $1 AND rm.source_room_ref = $2
  AND d.hotel_id = rm.hotel_id AND d.target_room_code = rm.target_room_code
  AND d.night BETWEEN $3::date AND $4::date AND d.closed
  AND a.hotel_id = rm.hotel_id AND a.source_room_ref = rm.source_room_ref AND a.night = d.night
  AND a.avail > 0 AND a.event_time > d.changed_at`

// reopenNights reopens them.
const reopenNights = `UPDATE channel_manager.stop_sale_days d
SET closed = false, reason = 'availability', changed_at = a.event_time, attempts = CASE WHEN d.applied_closed IS NULL THEN d.attempts ELSE 0 END, next_attempt_at = now()` + nightsToReopen

// holdNights is used instead while the sale is held closed: such a night stays
// closed and becomes a relay-off night, so the switch-on decides it from the
// latest availability. A relay-off night is never rewritten by an event, nor is a past night.
const holdNights = `UPDATE channel_manager.stop_sale_days d
SET reason = '` + ReasonRelayOff + `', changed_at = a.event_time` + nightsToReopen + `
  AND d.night >= current_date AND d.reason <> '` + ReasonRelayOff + `'`

// ApplyEvent writes the changes of one event and marks it applied, in one
// transaction. Last write wins per night on the source's event time.
func (s *Store) ApplyEvent(ctx context.Context, ev InboundEvent, hotelID int64, ch EventChanges) (err error) {
	tx, err := s.pool.Begin(ctx)
	if err != nil {
		return fmt.Errorf("store: apply event: %w", err)
	}
	defer func() { _ = tx.Rollback(ctx) }()
	wrap := func(err error) error { return fmt.Errorf("store: apply event: %w", err) }

	// While the hotel's sale is held closed after a relay switch-off, availability
	// is stored but reopens nothing in Juniper. The share lock on the hotel row
	// keeps a switch (which locks it for update) from interleaving with the
	// event, and the row read is the one the switch committed.
	held := false
	if len(ch.Avail) > 0 {
		err := tx.QueryRow(ctx, "SELECT NOT enabled AND sale_closed FROM channel_manager.hotels WHERE id = $1 FOR SHARE", hotelID).Scan(&held)
		if err != nil && !errors.Is(err, pgx.ErrNoRows) {
			return wrap(err)
		}
	}
	reopen := reopenNights
	if held {
		reopen = holdNights
	}
	for _, a := range ch.Avail {
		if _, err := tx.Exec(ctx, `INSERT INTO channel_manager.ari_avail (hotel_id, source_room_ref, night, avail, event_time)
SELECT $1, $2, g::date, $5, $6 FROM generate_series($3::date, $4::date, interval '1 day') AS g
ON CONFLICT (hotel_id, source_room_ref, night) DO UPDATE
SET avail = EXCLUDED.avail, event_time = EXCLUDED.event_time
WHERE channel_manager.ari_avail.event_time < EXCLUDED.event_time`,
			hotelID, a.RoomRef, a.From, a.To, a.Avail, ch.At); err != nil {
			return wrap(err)
		}
		// For a row set from availability, changed_at is the source's event time,
		// not the wall clock: two events applied late and close together must
		// still compare in the order the source produced them.
		if _, err := tx.Exec(ctx, `INSERT INTO channel_manager.stop_sale_days (hotel_id, target_room_code, night, closed, reason, changed_at)
SELECT rm.hotel_id, rm.target_room_code, a.night, true, 'availability 0', a.event_time
FROM channel_manager.room_maps rm
JOIN channel_manager.ari_avail a ON a.hotel_id = rm.hotel_id AND a.source_room_ref = rm.source_room_ref
WHERE rm.hotel_id = $1 AND rm.source_room_ref = $2 AND a.night BETWEEN $3::date AND $4::date AND a.avail = 0
ON CONFLICT (hotel_id, target_room_code, night) DO UPDATE
SET closed = true, reason = EXCLUDED.reason, changed_at = EXCLUDED.changed_at, attempts = CASE WHEN channel_manager.stop_sale_days.applied_closed IS NULL THEN channel_manager.stop_sale_days.attempts ELSE 0 END, next_attempt_at = now()
WHERE NOT channel_manager.stop_sale_days.closed`,
			hotelID, a.RoomRef, a.From, a.To); err != nil {
			return wrap(err)
		}
		if _, err := tx.Exec(ctx, reopen, hotelID, a.RoomRef, a.From, a.To); err != nil {
			return wrap(err)
		}
	}
	for _, r := range ch.Rates {
		if _, err := tx.Exec(ctx, `INSERT INTO channel_manager.ari_rates
(hotel_id, source_rate_ref, source_room_ref, night, currency,
 adults_1, adults_2, adults_3, adults_4, adults_5, adults_6, child_1, child_2, child_3, event_time)
SELECT $1, $2, $3, g::date, $6, $7::text::numeric, $8::text::numeric, $9::text::numeric, $10::text::numeric,
  $11::text::numeric, $12::text::numeric, $13::text::numeric, $14::text::numeric, $15::text::numeric, $16
FROM generate_series($4::date, $5::date, interval '1 day') AS g
ON CONFLICT (hotel_id, source_rate_ref, source_room_ref, night) DO UPDATE
SET currency = EXCLUDED.currency,
  adults_1 = EXCLUDED.adults_1, adults_2 = EXCLUDED.adults_2, adults_3 = EXCLUDED.adults_3,
  adults_4 = EXCLUDED.adults_4, adults_5 = EXCLUDED.adults_5, adults_6 = EXCLUDED.adults_6,
  child_1 = EXCLUDED.child_1, child_2 = EXCLUDED.child_2, child_3 = EXCLUDED.child_3,
  event_time = EXCLUDED.event_time
WHERE channel_manager.ari_rates.event_time < EXCLUDED.event_time`,
			hotelID, r.RateRef, r.RoomRef, r.From, r.To, r.Currency,
			r.Adults[0], r.Adults[1], r.Adults[2], r.Adults[3], r.Adults[4], r.Adults[5],
			r.Child[0], r.Child[1], r.Child[2], ch.At); err != nil {
			return wrap(err)
		}
	}
	if _, err := tx.Exec(ctx, markApplied, ev.Source, ev.SourceEventID, ev.BodySHA256); err != nil {
		return wrap(err)
	}
	if err := tx.Commit(ctx); err != nil {
		return wrap(err)
	}
	return nil
}
