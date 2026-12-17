package store

import (
	"context"
	"errors"
	"fmt"

	"github.com/jackc/pgx/v5"
)

const (
	// ReasonRelayOff is the stop_sale_days.reason of a night closed because the
	// hotel's relay was switched off.
	ReasonRelayOff = "relay off"
	// ReasonRelayOn is the stop_sale_days.reason of a night reopened because the
	// relay was switched on again.
	ReasonRelayOn = "relay on"
	// KindRelayOffWaiting is the incident kind of a hotel whose relay is off
	// while rooms wait to be sent to its PMS.
	KindRelayOffWaiting = "relay_off_waiting"
)

// relayOffDays is how many nights from today are closed when the relay goes off.
const relayOffDays = 365

// relayOffNights selects every mapped Juniper room of hotel $1 for each of the
// relayOffDays nights from today, as rows with reason $2 (args: relayOffArgs).
const relayOffNights = `SELECT rm.hotel_id, rm.target_room_code, g::date, true, $2::text
FROM channel_manager.room_maps rm,
  generate_series(current_date, current_date + $3::int, interval '1 day') AS g
WHERE rm.hotel_id = $1`

// relayOffArgs are the arguments of relayOffNights after the hotel id: the
// reason and the offset of the last night.
var relayOffArgs = []any{ReasonRelayOff, relayOffDays - 1}

// closeSaleTx marks the hotel's sale as held closed (hotels.sale_closed) and
// closes every mapped Juniper room of the hotel for the next relayOffDays
// nights. A night already closed keeps its reason and stays closed when the
// relay is switched on again. A hotel without rooms is marked too: rooms
// mapped later are closed by ExtendRelayOffSale.
func closeSaleTx(ctx context.Context, tx pgx.Tx, hotelID int64) error {
	if _, err := tx.Exec(ctx, "UPDATE channel_manager.hotels SET sale_closed = true WHERE id = $1", hotelID); err != nil {
		return fmt.Errorf("store: close sale: %w", err)
	}
	_, err := tx.Exec(ctx, `INSERT INTO channel_manager.stop_sale_days (hotel_id, target_room_code, night, closed, reason)
`+relayOffNights+`
ON CONFLICT (hotel_id, target_room_code, night) DO UPDATE
SET closed = true, reason = EXCLUDED.reason, changed_at = now(), attempts = CASE WHEN channel_manager.stop_sale_days.applied_closed IS NULL THEN channel_manager.stop_sale_days.attempts ELSE 0 END, next_attempt_at = now()
WHERE NOT channel_manager.stop_sale_days.closed`, append([]any{hotelID}, relayOffArgs...)...)
	if err != nil {
		return fmt.Errorf("store: close sale: %w", err)
	}
	return nil
}

// reopenSaleTx reopens the relay-off nights from today, except those whose
// latest availability is 0: they stay closed, now for availability. Past
// nights are left as they are. It clears hotels.sale_closed and resolves the
// hotel's relay_off_waiting incident.
func reopenSaleTx(ctx context.Context, tx pgx.Tx, hotelID int64) error {
	wrap := func(err error) error { return fmt.Errorf("store: reopen sale: %w", err) }
	if _, err := tx.Exec(ctx, "UPDATE channel_manager.hotels SET sale_closed = false WHERE id = $1", hotelID); err != nil {
		return wrap(err)
	}
	if _, err := tx.Exec(ctx, `UPDATE channel_manager.stop_sale_days d
SET reason = 'availability 0', changed_at = a.event_time
FROM channel_manager.room_maps rm, channel_manager.ari_avail a
WHERE d.hotel_id = $1 AND d.reason = $2 AND d.closed AND d.night >= current_date
  AND rm.hotel_id = d.hotel_id AND rm.target_room_code = d.target_room_code
  AND a.hotel_id = rm.hotel_id AND a.source_room_ref = rm.source_room_ref AND a.night = d.night AND a.avail = 0`,
		hotelID, ReasonRelayOff); err != nil {
		return wrap(err)
	}
	if _, err := tx.Exec(ctx, `UPDATE channel_manager.stop_sale_days d
SET closed = false, reason = $3, changed_at = now(), attempts = CASE WHEN d.applied_closed IS NULL THEN d.attempts ELSE 0 END, next_attempt_at = now()
WHERE d.hotel_id = $1 AND d.reason = $2 AND d.closed AND d.night >= current_date`,
		hotelID, ReasonRelayOff, ReasonRelayOn); err != nil {
		return wrap(err)
	}
	if _, err := tx.Exec(ctx, `UPDATE channel_manager.incidents SET resolved_at = now()
WHERE resolved_at IS NULL AND kind = $1 AND COALESCE(hotel_id, 0) = $2
  AND COALESCE(booking_code, '') = '' AND COALESCE(seq, 0) = 0`,
		KindRelayOffWaiting, hotelID); err != nil {
		return wrap(err)
	}
	return nil
}

// ReopenRelayOffSale reopens the sale of every enabled hotel whose sale is
// still marked held closed: its relay was switched on outside the admin
// interface. It returns the ids of the hotels reopened.
func (s *Store) ReopenRelayOffSale(ctx context.Context) ([]int64, error) {
	ids, err := s.hotelIDs(ctx, true)
	if err != nil {
		return nil, err
	}
	var done []int64
	for _, id := range ids {
		ok, err := s.reopenIfEnabled(ctx, id)
		if err != nil {
			return done, err
		}
		if ok {
			done = append(done, id)
		}
	}
	return done, nil
}

// hotelIDs lists the hotels whose sale is marked held closed and whose relay
// is on or off.
func (s *Store) hotelIDs(ctx context.Context, enabled bool) ([]int64, error) {
	rows, err := s.pool.Query(ctx, `SELECT h.id FROM channel_manager.hotels h
WHERE h.enabled = $1 AND h.sale_closed ORDER BY h.id`, enabled)
	if err != nil {
		return nil, fmt.Errorf("store: relay off hotels: %w", err)
	}
	defer rows.Close()
	var ids []int64
	for rows.Next() {
		var id int64
		if err := rows.Scan(&id); err != nil {
			return nil, fmt.Errorf("store: relay off hotels: %w", err)
		}
		ids = append(ids, id)
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("store: relay off hotels: %w", err)
	}
	return ids, nil
}

func (s *Store) reopenIfEnabled(ctx context.Context, id int64) (bool, error) {
	tx, err := s.pool.Begin(ctx)
	if err != nil {
		return false, fmt.Errorf("store: reopen relay off sale: %w", err)
	}
	defer func() { _ = tx.Rollback(ctx) }()
	var enabled bool
	err = tx.QueryRow(ctx, "SELECT enabled AND sale_closed FROM channel_manager.hotels WHERE id = $1 FOR UPDATE", id).Scan(&enabled)
	if errors.Is(err, pgx.ErrNoRows) {
		return false, nil
	}
	if err != nil {
		return false, fmt.Errorf("store: reopen relay off sale: %w", err)
	}
	if !enabled {
		return false, nil
	}
	if err := reopenSaleTx(ctx, tx, id); err != nil {
		return false, err
	}
	if err := tx.Commit(ctx); err != nil {
		return false, fmt.Errorf("store: reopen relay off sale: %w", err)
	}
	return true, nil
}

// ExtendRelayOffSale keeps the closed window at relayOffDays nights ahead for
// every hotel whose sale is held closed, and covers rooms mapped after the
// switch-off. A night that enters the window open is closed; only a night
// reopened by hand (reason 'manual') is respected.
func (s *Store) ExtendRelayOffSale(ctx context.Context) error {
	ids, err := s.hotelIDs(ctx, false)
	if err != nil {
		return err
	}
	for _, id := range ids {
		if err := s.extendOne(ctx, id); err != nil {
			return err
		}
	}
	return nil
}

func (s *Store) extendOne(ctx context.Context, id int64) error {
	tx, err := s.pool.Begin(ctx)
	if err != nil {
		return fmt.Errorf("store: extend relay off sale: %w", err)
	}
	defer func() { _ = tx.Rollback(ctx) }()
	var held bool
	err = tx.QueryRow(ctx, `SELECT NOT h.enabled AND h.sale_closed
FROM channel_manager.hotels h WHERE h.id = $1 FOR UPDATE`, id).Scan(&held)
	if errors.Is(err, pgx.ErrNoRows) {
		return nil
	}
	if err != nil {
		return fmt.Errorf("store: extend relay off sale: %w", err)
	}
	if !held {
		return nil
	}
	if _, err := tx.Exec(ctx, `INSERT INTO channel_manager.stop_sale_days (hotel_id, target_room_code, night, closed, reason)
`+relayOffNights+`
ON CONFLICT (hotel_id, target_room_code, night) DO UPDATE
SET closed = true, reason = EXCLUDED.reason, changed_at = now(), attempts = CASE WHEN channel_manager.stop_sale_days.applied_closed IS NULL THEN channel_manager.stop_sale_days.attempts ELSE 0 END, next_attempt_at = now()
WHERE NOT channel_manager.stop_sale_days.closed AND channel_manager.stop_sale_days.reason <> 'manual'`, append([]any{id}, relayOffArgs...)...); err != nil {
		return fmt.Errorf("store: extend relay off sale: %w", err)
	}
	if err := tx.Commit(ctx); err != nil {
		return fmt.Errorf("store: extend relay off sale: %w", err)
	}
	return nil
}

// RelayOffIncidents opens or updates one high-priority incident per hotel
// whose relay is off and that has rooms waiting to be sent, and resolves it
// for hotels whose relay is on. The count is not bumped on every call: the
// row changes only when the number of waiting rooms does.
func (s *Store) RelayOffIncidents(ctx context.Context) error {
	if _, err := s.pool.Exec(ctx, `INSERT INTO channel_manager.incidents (kind, priority, hotel_id, detail)
SELECT $1::text, 'high', r.hotel_id,
  format('The relay is off: %s room(s) wait to be sent to the PMS and do not reach the hotel.', count(*))
FROM channel_manager.reservations r JOIN channel_manager.hotels h ON h.id = r.hotel_id
WHERE NOT h.enabled AND `+resPending+` AND NOT `+resBlocked+`
GROUP BY r.hotel_id
ON CONFLICT (kind, COALESCE(hotel_id, 0), COALESCE(booking_code, ''), COALESCE(seq, 0)) WHERE resolved_at IS NULL
DO UPDATE SET detail = EXCLUDED.detail, last_at = now()
WHERE channel_manager.incidents.detail <> EXCLUDED.detail`, KindRelayOffWaiting); err != nil {
		return fmt.Errorf("store: relay off incidents: %w", err)
	}
	if _, err := s.pool.Exec(ctx, `UPDATE channel_manager.incidents i SET resolved_at = now()
FROM channel_manager.hotels h
WHERE i.kind = $1 AND i.resolved_at IS NULL AND h.id = i.hotel_id AND h.enabled`, KindRelayOffWaiting); err != nil {
		return fmt.Errorf("store: relay off incidents: %w", err)
	}
	return nil
}
