package store

import (
	"context"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
)

// The read models and the three writes of the admin interface. The types are
// shaped for its JSON API. Nothing here reads source_credentials_enc or
// source_tokens_enc beyond whether the credentials column is NULL.

var (
	// ErrNotFound is returned when the row asked for does not exist.
	ErrNotFound = errors.New("store: not found")
	// ErrNoCredentials is returned when a hotel without credentials is enabled
	// (the database refuses it).
	ErrNoCredentials = errors.New("store: hotel has no credentials")
	// ErrNothingToRetry is returned when the reservation already matches the
	// booking at the source.
	ErrNothingToRetry = errors.New("store: reservation is not waiting to be sent")
	// ErrNotOpen is returned when the incident is already resolved.
	ErrNotOpen = errors.New("store: incident is not open")
)

// A room differs from what was applied at the source; the relay picks it up
// (DueRelayJobs) unless it is blocked on its current version.
const (
	resPending = `(r.applied_status IS DISTINCT FROM r.desired_status
  OR (r.desired_status = 'active' AND r.applied IS DISTINCT FROM r.desired))`
	resBlocked = `(r.blocked_desired_at IS NOT DISTINCT FROM r.desired_at)`
	// resState: sent and cancelled = the source matches the booking; waiting =
	// the relay will send it (now, after a delay, or once the hotel is on);
	// blocked = a person must look at it.
	resState = `(CASE WHEN NOT ` + resPending + `
  THEN CASE WHEN r.desired_status = 'cancelled' THEN 'cancelled' ELSE 'sent' END
  WHEN ` + resBlocked + ` THEN 'blocked' ELSE 'waiting' END)`
)

// AdminOverview is the health summary.
type AdminOverview struct {
	HotelsEnabled       int        `json:"hotels_enabled"`
	HotelsTotal         int        `json:"hotels_total"`
	ReservationsWaiting int        `json:"reservations_waiting"`
	OldestWaitingAt     *time.Time `json:"oldest_waiting_at"`
	ReservationsBlocked int        `json:"reservations_blocked"`
	IncidentsOpen       int        `json:"incidents_open"`
	IncidentsOpenHigh   int        `json:"incidents_open_high"`
	StopSalePending     int        `json:"stop_sale_pending"`
	EventsPending       int        `json:"events_pending"`
	OldestEventAt       *time.Time `json:"oldest_event_at"`
	CursorFetchedAt     *time.Time `json:"cursor_fetched_at"`
	CursorBookingCode   string     `json:"cursor_booking_code"`
}

// AdminOverview counts what needs attention.
func (s *Store) AdminOverview(ctx context.Context) (AdminOverview, error) {
	var o AdminOverview
	err := s.pool.QueryRow(ctx, `SELECT
  (SELECT count(*) FROM channel_manager.hotels WHERE enabled),
  (SELECT count(*) FROM channel_manager.hotels),
  (SELECT count(*) FROM channel_manager.reservations r WHERE `+resPending+` AND NOT `+resBlocked+`),
  (SELECT min(r.desired_at) FROM channel_manager.reservations r WHERE `+resPending+` AND NOT `+resBlocked+`),
  (SELECT count(*) FROM channel_manager.reservations r WHERE `+resPending+` AND `+resBlocked+`),
  (SELECT count(*) FROM channel_manager.incidents WHERE resolved_at IS NULL),
  (SELECT count(*) FROM channel_manager.incidents WHERE resolved_at IS NULL AND priority = 'high'),
  (SELECT count(*) FROM channel_manager.stop_sale_days WHERE closed IS DISTINCT FROM applied_closed),
  (SELECT count(*) FROM channel_manager.inbound_events WHERE applied_at IS NULL),
  (SELECT min(received_at) FROM channel_manager.inbound_events WHERE applied_at IS NULL),
  (SELECT fetched_at FROM channel_manager.booking_cursor),
  COALESCE((SELECT booking_code FROM channel_manager.booking_cursor), '')`).Scan(
		&o.HotelsEnabled, &o.HotelsTotal, &o.ReservationsWaiting, &o.OldestWaitingAt, &o.ReservationsBlocked,
		&o.IncidentsOpen, &o.IncidentsOpenHigh, &o.StopSalePending, &o.EventsPending, &o.OldestEventAt,
		&o.CursorFetchedAt, &o.CursorBookingCode)
	if err != nil {
		return AdminOverview{}, fmt.Errorf("store: admin overview: %w", err)
	}
	return o, nil
}

// AdminHotel is one hotel without its secrets.
type AdminHotel struct {
	ID                 int64           `json:"id"`
	Name               string          `json:"name"`
	Source             string          `json:"source"`
	SourceHotelRef     string          `json:"source_hotel_ref"`
	TargetHotelCode    string          `json:"target_hotel_code"`
	Enabled            bool            `json:"enabled"`
	CredentialsPresent bool            `json:"credentials_present"`
	CreatedAt          time.Time       `json:"created_at"`
	SourceSettings     json.RawMessage `json:"source_settings,omitempty"`
	TargetSettings     json.RawMessage `json:"target_settings,omitempty"`
	Waiting            int             `json:"waiting"`
	Blocked            int             `json:"blocked"`
	OpenIncidents      int             `json:"open_incidents"`
	// SaleClosed: the sale is held closed in Juniper because the relay was
	// switched off (hotels.sale_closed).
	SaleClosed bool `json:"sale_closed"`
}

const adminHotelSelect = `SELECT h.id, h.name, h.source, h.source_hotel_ref, h.target_hotel_code, h.enabled,
  h.source_credentials_enc IS NOT NULL, h.created_at, h.source_settings, h.target_settings,
  COALESCE(res.waiting, 0), COALESCE(res.blocked, 0), COALESCE(inc.open, 0), h.sale_closed
FROM channel_manager.hotels h
LEFT JOIN (SELECT r.hotel_id, count(*) FILTER (WHERE NOT ` + resBlocked + `) AS waiting,
    count(*) FILTER (WHERE ` + resBlocked + `) AS blocked
  FROM channel_manager.reservations r WHERE ` + resPending + ` GROUP BY r.hotel_id) res ON res.hotel_id = h.id
LEFT JOIN (SELECT hotel_id, count(*) AS open FROM channel_manager.incidents
  WHERE resolved_at IS NULL GROUP BY hotel_id) inc ON inc.hotel_id = h.id`

func scanAdminHotel(row pgx.Row) (AdminHotel, error) {
	var h AdminHotel
	var src, tgt []byte
	err := row.Scan(&h.ID, &h.Name, &h.Source, &h.SourceHotelRef, &h.TargetHotelCode, &h.Enabled,
		&h.CredentialsPresent, &h.CreatedAt, &src, &tgt, &h.Waiting, &h.Blocked, &h.OpenIncidents, &h.SaleClosed)
	h.SourceSettings, h.TargetSettings = src, tgt
	return h, err
}

// AdminHotels lists every hotel by name. Settings are left out.
func (s *Store) AdminHotels(ctx context.Context) ([]AdminHotel, error) {
	rows, err := s.pool.Query(ctx, adminHotelSelect+" ORDER BY h.name, h.id")
	if err != nil {
		return nil, fmt.Errorf("store: admin hotels: %w", err)
	}
	defer rows.Close()
	out := []AdminHotel{}
	for rows.Next() {
		h, err := scanAdminHotel(rows)
		if err != nil {
			return nil, fmt.Errorf("store: admin hotels: %w", err)
		}
		h.SourceSettings, h.TargetSettings = nil, nil
		out = append(out, h)
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("store: admin hotels: %w", err)
	}
	return out, nil
}

// AdminMap is one room or board mapping.
type AdminMap struct {
	TargetCode string `json:"target_code"`
	SourceRef  string `json:"source_ref"`
}

// AdminHotelDetail is a hotel with its mappings.
type AdminHotelDetail struct {
	AdminHotel
	Rooms  []AdminMap `json:"rooms"`
	Boards []AdminMap `json:"boards"`
}

// AdminHotel returns one hotel with its room and board maps.
func (s *Store) AdminHotel(ctx context.Context, id int64) (AdminHotelDetail, error) {
	h, err := scanAdminHotel(s.pool.QueryRow(ctx, adminHotelSelect+" WHERE h.id = $1", id))
	if errors.Is(err, pgx.ErrNoRows) {
		return AdminHotelDetail{}, ErrNotFound
	}
	if err != nil {
		return AdminHotelDetail{}, fmt.Errorf("store: admin hotel: %w", err)
	}
	d := AdminHotelDetail{AdminHotel: h}
	if d.Rooms, err = s.adminMaps(ctx, "SELECT target_room_code, source_room_ref FROM channel_manager.room_maps WHERE hotel_id = $1 ORDER BY 1", id); err != nil {
		return AdminHotelDetail{}, err
	}
	if d.Boards, err = s.adminMaps(ctx, "SELECT target_board_code, source_rate_ref FROM channel_manager.rate_maps WHERE hotel_id = $1 ORDER BY 1", id); err != nil {
		return AdminHotelDetail{}, err
	}
	return d, nil
}

func (s *Store) adminMaps(ctx context.Context, sql string, id int64) ([]AdminMap, error) {
	rows, err := s.pool.Query(ctx, sql, id)
	if err != nil {
		return nil, fmt.Errorf("store: admin maps: %w", err)
	}
	defer rows.Close()
	out := []AdminMap{}
	for rows.Next() {
		var m AdminMap
		if err := rows.Scan(&m.TargetCode, &m.SourceRef); err != nil {
			return nil, fmt.Errorf("store: admin maps: %w", err)
		}
		out = append(out, m)
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("store: admin maps: %w", err)
	}
	return out, nil
}

// SetHotelEnabled switches relaying for a hotel on or off, in one transaction
// under a lock on the hotel row. Switching off a hotel that was on with
// closeSale closes its sale in Juniper (see closeSaleTx). Switching on always
// reopens the nights closed by a switch-off (see reopenSaleTx), even when the
// hotel was already on, so it also heals leftovers; closeSale is ignored then.
func (s *Store) SetHotelEnabled(ctx context.Context, id int64, enabled, closeSale bool) error {
	tx, err := s.pool.Begin(ctx)
	if err != nil {
		return fmt.Errorf("store: set hotel enabled: %w", err)
	}
	defer func() { _ = tx.Rollback(ctx) }()
	var was bool
	err = tx.QueryRow(ctx, "SELECT enabled FROM channel_manager.hotels WHERE id = $1 FOR UPDATE", id).Scan(&was)
	if errors.Is(err, pgx.ErrNoRows) {
		return ErrNotFound
	}
	if err != nil {
		return fmt.Errorf("store: set hotel enabled: %w", err)
	}
	_, err = tx.Exec(ctx, "UPDATE channel_manager.hotels SET enabled = $2 WHERE id = $1", id, enabled)
	var pgErr *pgconn.PgError
	if errors.As(err, &pgErr) && pgErr.Code == "23514" { // check_violation: enabled without credentials
		return ErrNoCredentials
	}
	if err != nil {
		return fmt.Errorf("store: set hotel enabled: %w", err)
	}
	if was && !enabled && closeSale {
		if err := closeSaleTx(ctx, tx, id); err != nil {
			return err
		}
	}
	if enabled {
		if err := reopenSaleTx(ctx, tx, id); err != nil {
			return err
		}
	}
	if err := tx.Commit(ctx); err != nil {
		return fmt.Errorf("store: set hotel enabled: %w", err)
	}
	return nil
}

// AdminReservation is one room of a booking. Desired, Applied and the fields
// after them are filled only by AdminReservation (the detail).
type AdminReservation struct {
	BookingCode   string    `json:"booking_code"`
	Seq           int       `json:"seq"`
	HotelID       int64     `json:"hotel_id"`
	HotelName     string    `json:"hotel_name"`
	HotelEnabled  bool      `json:"hotel_enabled"`
	State         string    `json:"state"` // sent, waiting, blocked, cancelled
	DesiredStatus string    `json:"desired_status"`
	AppliedStatus string    `json:"applied_status"` // "" = nothing applied yet
	CheckIn       string    `json:"check_in"`
	CheckOut      string    `json:"check_out"`
	RoomCode      string    `json:"room_code"`
	BoardCode     string    `json:"board_code"`
	Guest         string    `json:"guest"`
	DesiredAt     time.Time `json:"desired_at"`
	Attempts      int       `json:"attempts"`
	NextAttemptAt time.Time `json:"next_attempt_at"`
	BlockedReason string    `json:"blocked_reason"`
	SourceRef     string    `json:"source_ref"`
	CreatedAt     time.Time `json:"created_at"`

	LineID           string          `json:"line_id,omitempty"`
	RoomIndex        int             `json:"room_index"`
	Desired          json.RawMessage `json:"desired,omitempty"`
	Applied          json.RawMessage `json:"applied,omitempty"`
	BlockedDesiredAt *time.Time      `json:"blocked_desired_at,omitempty"`
	RoomMapped       bool            `json:"room_mapped"`
	BoardMapped      bool            `json:"board_mapped"`
}

const adminResSelect = `SELECT r.booking_code, r.seq, r.hotel_id, h.name, h.enabled, ` + resState + `,
  r.desired_status, COALESCE(r.applied_status, ''), COALESCE(r.desired->>'check_in', ''), COALESCE(r.desired->>'check_out', ''),
  COALESCE(r.desired->>'room_code', ''), COALESCE(r.desired->>'board_code', ''),
  concat_ws(' ', r.desired->'holder'->>'first', r.desired->'holder'->>'last'),
  r.desired_at, r.attempts, r.next_attempt_at, COALESCE(r.blocked_reason, ''), COALESCE(r.source_ref, ''), r.created_at`

func scanAdminRes(row pgx.Row, extra ...any) (AdminReservation, error) {
	var r AdminReservation
	dst := append([]any{&r.BookingCode, &r.Seq, &r.HotelID, &r.HotelName, &r.HotelEnabled, &r.State,
		&r.DesiredStatus, &r.AppliedStatus, &r.CheckIn, &r.CheckOut, &r.RoomCode, &r.BoardCode, &r.Guest,
		&r.DesiredAt, &r.Attempts, &r.NextAttemptAt, &r.BlockedReason, &r.SourceRef, &r.CreatedAt}, extra...)
	err := row.Scan(dst...)
	return r, err
}

// ReservationFilter narrows AdminReservations. Zero values match everything.
type ReservationFilter struct {
	State   string // sent, waiting, blocked, cancelled
	HotelID int64
	Code    string // part of the booking code, any case
	Limit   int
	Offset  int
}

// AdminReservations lists rooms, latest change first. It returns up to
// f.Limit rows and whether more follow.
func (s *Store) AdminReservations(ctx context.Context, f ReservationFilter) ([]AdminReservation, bool, error) {
	rows, err := s.pool.Query(ctx, adminResSelect+`
FROM channel_manager.reservations r JOIN channel_manager.hotels h ON h.id = r.hotel_id
WHERE ($1::text = '' OR `+resState+` = $1::text) AND ($2::bigint = 0 OR r.hotel_id = $2::bigint)
  AND ($3::text = '' OR strpos(upper(r.booking_code), upper($3::text)) > 0)
ORDER BY r.desired_at DESC, r.booking_code, r.seq
LIMIT $4 OFFSET $5`, f.State, f.HotelID, f.Code, f.Limit+1, f.Offset)
	if err != nil {
		return nil, false, fmt.Errorf("store: admin reservations: %w", err)
	}
	defer rows.Close()
	out := []AdminReservation{}
	for rows.Next() {
		r, err := scanAdminRes(rows)
		if err != nil {
			return nil, false, fmt.Errorf("store: admin reservations: %w", err)
		}
		out = append(out, r)
	}
	if err := rows.Err(); err != nil {
		return nil, false, fmt.Errorf("store: admin reservations: %w", err)
	}
	more := len(out) > f.Limit
	if more {
		out = out[:f.Limit]
	}
	return out, more, nil
}

// AdminReservation returns one room with its desired and applied state.
func (s *Store) AdminReservation(ctx context.Context, bookingCode string, seq int) (AdminReservation, error) {
	var desired, applied []byte
	var line string
	var idx int
	var blockedAt *time.Time
	var roomMapped, boardMapped bool
	r, err := scanAdminRes(s.pool.QueryRow(ctx, adminResSelect+`,
  r.line_id, r.room_index, r.desired, r.applied, r.blocked_desired_at,
  EXISTS (SELECT 1 FROM channel_manager.room_maps m WHERE m.hotel_id = r.hotel_id AND m.target_room_code = r.desired->>'room_code'),
  EXISTS (SELECT 1 FROM channel_manager.rate_maps m WHERE m.hotel_id = r.hotel_id AND m.target_board_code = r.desired->>'board_code')
FROM channel_manager.reservations r JOIN channel_manager.hotels h ON h.id = r.hotel_id
WHERE r.booking_code = $1 AND r.seq = $2`, bookingCode, seq),
		&line, &idx, &desired, &applied, &blockedAt, &roomMapped, &boardMapped)
	if errors.Is(err, pgx.ErrNoRows) {
		return AdminReservation{}, ErrNotFound
	}
	if err != nil {
		return AdminReservation{}, fmt.Errorf("store: admin reservation: %w", err)
	}
	r.LineID, r.RoomIndex, r.Desired, r.Applied, r.BlockedDesiredAt = line, idx, desired, applied, blockedAt
	r.RoomMapped, r.BoardMapped = roomMapped, boardMapped
	return r, nil
}

// RetryReservation makes a room that is waiting or blocked due now: the relay
// sends it at its next run (if the hotel is enabled). It clears the block,
// exactly as the README's manual UPDATE does, and brings a delayed retry
// forward. attempts is kept, so a room that fails again keeps its back-off.
func (s *Store) RetryReservation(ctx context.Context, bookingCode string, seq int) error {
	tag, err := s.pool.Exec(ctx, `UPDATE channel_manager.reservations r
SET blocked_desired_at = NULL, blocked_reason = NULL, next_attempt_at = LEAST(r.next_attempt_at, now())
WHERE r.booking_code = $1 AND r.seq = $2 AND `+resPending, bookingCode, seq)
	if err != nil {
		return fmt.Errorf("store: retry reservation: %w", err)
	}
	if tag.RowsAffected() > 0 {
		return nil
	}
	var exists bool
	if err := s.pool.QueryRow(ctx, "SELECT EXISTS (SELECT 1 FROM channel_manager.reservations WHERE booking_code = $1 AND seq = $2)",
		bookingCode, seq).Scan(&exists); err != nil {
		return fmt.Errorf("store: retry reservation: %w", err)
	}
	if !exists {
		return ErrNotFound
	}
	return ErrNothingToRetry
}

// AdminIncident is one incident with its hotel's name.
type AdminIncident struct {
	ID          int64      `json:"id"`
	Kind        string     `json:"kind"`
	Priority    string     `json:"priority"`
	HotelID     *int64     `json:"hotel_id"`
	HotelName   string     `json:"hotel_name"`
	BookingCode string     `json:"booking_code"`
	Seq         int        `json:"seq"`
	Detail      string     `json:"detail"`
	FirstAt     time.Time  `json:"first_at"`
	LastAt      time.Time  `json:"last_at"`
	Count       int        `json:"count"`
	ResolvedAt  *time.Time `json:"resolved_at"`
}

// IncidentFilter narrows AdminIncidents. Zero values match everything.
type IncidentFilter struct {
	Resolved    bool // false = open, true = resolved
	AnyStatus   bool // both open and resolved
	Priority    string
	HotelID     int64
	BookingCode string
	Seq         int
	Limit       int
	Offset      int
}

// AdminIncidents lists incidents: open ones high priority and latest first,
// resolved ones latest resolved first.
func (s *Store) AdminIncidents(ctx context.Context, f IncidentFilter) ([]AdminIncident, bool, error) {
	rows, err := s.pool.Query(ctx, `SELECT i.id, i.kind, i.priority, i.hotel_id, COALESCE(h.name, ''),
  COALESCE(i.booking_code, ''), COALESCE(i.seq, 0), i.detail, i.first_at, i.last_at, i.count, i.resolved_at
FROM channel_manager.incidents i LEFT JOIN channel_manager.hotels h ON h.id = i.hotel_id
WHERE ($1::boolean OR (i.resolved_at IS NOT NULL) = $2::boolean) AND ($3::text = '' OR i.priority = $3::text)
  AND ($4::bigint = 0 OR i.hotel_id = $4::bigint)
  AND ($5::text = '' OR (i.booking_code = $5::text AND COALESCE(i.seq, 0) = $6::integer))
ORDER BY (i.resolved_at IS NULL) DESC, i.resolved_at DESC, i.priority = 'high' DESC, i.last_at DESC, i.id DESC
LIMIT $7 OFFSET $8`, f.AnyStatus, f.Resolved, f.Priority, f.HotelID, f.BookingCode, f.Seq, f.Limit+1, f.Offset)
	if err != nil {
		return nil, false, fmt.Errorf("store: admin incidents: %w", err)
	}
	defer rows.Close()
	out := []AdminIncident{}
	for rows.Next() {
		var i AdminIncident
		if err := rows.Scan(&i.ID, &i.Kind, &i.Priority, &i.HotelID, &i.HotelName, &i.BookingCode, &i.Seq,
			&i.Detail, &i.FirstAt, &i.LastAt, &i.Count, &i.ResolvedAt); err != nil {
			return nil, false, fmt.Errorf("store: admin incidents: %w", err)
		}
		out = append(out, i)
	}
	if err := rows.Err(); err != nil {
		return nil, false, fmt.Errorf("store: admin incidents: %w", err)
	}
	more := len(out) > f.Limit
	if more {
		out = out[:f.Limit]
	}
	return out, more, nil
}

// ResolveIncident marks an open incident resolved by a person.
func (s *Store) ResolveIncident(ctx context.Context, id int64) error {
	tag, err := s.pool.Exec(ctx, "UPDATE channel_manager.incidents SET resolved_at = now() WHERE id = $1 AND resolved_at IS NULL", id)
	if err != nil {
		return fmt.Errorf("store: resolve incident: %w", err)
	}
	if tag.RowsAffected() > 0 {
		return nil
	}
	var exists bool
	if err := s.pool.QueryRow(ctx, "SELECT EXISTS (SELECT 1 FROM channel_manager.incidents WHERE id = $1)", id).Scan(&exists); err != nil {
		return fmt.Errorf("store: resolve incident: %w", err)
	}
	if !exists {
		return ErrNotFound
	}
	return ErrNotOpen
}

// AdminEvent is one inbound event. Body is filled only by AdminEvent.
type AdminEvent struct {
	Source         string     `json:"source"`
	SourceEventID  string     `json:"source_event_id"`
	SHA256         string     `json:"sha256"` // hex; with Source it identifies the event
	HubEventID     string     `json:"hub_event_id"`
	SourceHotelRef string     `json:"source_hotel_ref"`
	HotelID        *int64     `json:"hotel_id"`
	HotelName      string     `json:"hotel_name"`
	DataType       string     `json:"data_type"`
	EventTime      *time.Time `json:"event_time"`
	ReceivedAt     time.Time  `json:"received_at"`
	AppliedAt      *time.Time `json:"applied_at"`
	Size           int        `json:"size"`
	Body           string     `json:"body,omitempty"`
}

const adminEventSelect = `SELECT e.source, e.source_event_id, e.body_sha256, e.hub_event_id, COALESCE(e.source_hotel_ref, ''),
  h.id, COALESCE(h.name, ''), COALESCE(e.data_type, ''), e.event_time, e.received_at, e.applied_at, octet_length(e.body)`

const adminEventFrom = `
FROM channel_manager.inbound_events e
LEFT JOIN channel_manager.hotels h ON h.source = e.source AND h.source_hotel_ref = e.source_hotel_ref`

func scanAdminEvent(row pgx.Row, extra ...any) (AdminEvent, error) {
	var e AdminEvent
	var sum []byte
	err := row.Scan(append([]any{&e.Source, &e.SourceEventID, &sum, &e.HubEventID, &e.SourceHotelRef, &e.HotelID,
		&e.HotelName, &e.DataType, &e.EventTime, &e.ReceivedAt, &e.AppliedAt, &e.Size}, extra...)...)
	e.SHA256 = hex.EncodeToString(sum)
	return e, err
}

// EventFilter narrows AdminEvents. Zero values match everything.
type EventFilter struct {
	HotelID  int64
	Applied  string // "", "yes", "no"
	DataType string
	Limit    int
	Offset   int
}

// AdminEvents lists inbound events, latest received first.
func (s *Store) AdminEvents(ctx context.Context, f EventFilter) ([]AdminEvent, bool, error) {
	rows, err := s.pool.Query(ctx, adminEventSelect+adminEventFrom+`
WHERE ($1::bigint = 0 OR h.id = $1::bigint) AND ($2::text = '' OR (e.applied_at IS NOT NULL) = ($2::text = 'yes'))
  AND ($3::text = '' OR e.data_type = $3::text)
ORDER BY e.received_at DESC, e.source_event_id
LIMIT $4 OFFSET $5`, f.HotelID, f.Applied, f.DataType, f.Limit+1, f.Offset)
	if err != nil {
		return nil, false, fmt.Errorf("store: admin events: %w", err)
	}
	defer rows.Close()
	out := []AdminEvent{}
	for rows.Next() {
		e, err := scanAdminEvent(rows)
		if err != nil {
			return nil, false, fmt.Errorf("store: admin events: %w", err)
		}
		out = append(out, e)
	}
	if err := rows.Err(); err != nil {
		return nil, false, fmt.Errorf("store: admin events: %w", err)
	}
	more := len(out) > f.Limit
	if more {
		out = out[:f.Limit]
	}
	return out, more, nil
}

// AdminEventTypes returns the distinct data types received.
func (s *Store) AdminEventTypes(ctx context.Context) ([]string, error) {
	rows, err := s.pool.Query(ctx, `SELECT DISTINCT data_type FROM channel_manager.inbound_events
WHERE data_type IS NOT NULL ORDER BY 1`)
	if err != nil {
		return nil, fmt.Errorf("store: admin event types: %w", err)
	}
	defer rows.Close()
	out := []string{}
	for rows.Next() {
		var t string
		if err := rows.Scan(&t); err != nil {
			return nil, fmt.Errorf("store: admin event types: %w", err)
		}
		out = append(out, t)
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("store: admin event types: %w", err)
	}
	return out, nil
}

// AdminEvent returns one event with its body. The body of an event decides
// its source event id, so source and body hash identify it.
func (s *Store) AdminEvent(ctx context.Context, source, sha256Hex string) (AdminEvent, error) {
	sum, err := hex.DecodeString(sha256Hex)
	if err != nil || len(sum) != 32 {
		return AdminEvent{}, ErrNotFound
	}
	var body []byte
	e, err := scanAdminEvent(s.pool.QueryRow(ctx, adminEventSelect+`, e.body`+adminEventFrom+`
WHERE e.source = $1 AND e.body_sha256 = $2
ORDER BY e.received_at LIMIT 1`, source, sum), &body)
	if errors.Is(err, pgx.ErrNoRows) {
		return AdminEvent{}, ErrNotFound
	}
	if err != nil {
		return AdminEvent{}, fmt.Errorf("store: admin event: %w", err)
	}
	e.Body = string(body)
	return e, nil
}

// AdminStopSaleHotel sums up one hotel's stop sale nights from today on.
type AdminStopSaleHotel struct {
	HotelID     int64      `json:"hotel_id"`
	HotelName   string     `json:"hotel_name"`
	Enabled     bool       `json:"enabled"`
	ClosedAhead int        `json:"closed_ahead"` // nights from today closed (wanted)
	Pending     int        `json:"pending"`      // rows of any date not yet written as wanted
	Failing     int        `json:"failing"`      // pending rows with a failed attempt
	LastChange  *time.Time `json:"last_change"`
	// SaleClosed: the sale is held closed because the relay was switched off.
	SaleClosed bool `json:"sale_closed"`
}

// AdminStopSaleHotels returns the stop sale summary of every hotel.
func (s *Store) AdminStopSaleHotels(ctx context.Context) ([]AdminStopSaleHotel, error) {
	rows, err := s.pool.Query(ctx, `SELECT h.id, h.name, h.enabled,
  count(d.night) FILTER (WHERE d.closed AND d.night >= current_date),
  count(d.night) FILTER (WHERE d.closed IS DISTINCT FROM d.applied_closed),
  count(d.night) FILTER (WHERE d.closed IS DISTINCT FROM d.applied_closed AND d.attempts > 0),
  max(d.changed_at),
  h.sale_closed
FROM channel_manager.hotels h LEFT JOIN channel_manager.stop_sale_days d ON d.hotel_id = h.id
GROUP BY h.id ORDER BY h.name, h.id`)
	if err != nil {
		return nil, fmt.Errorf("store: admin stop sale hotels: %w", err)
	}
	defer rows.Close()
	out := []AdminStopSaleHotel{}
	for rows.Next() {
		var h AdminStopSaleHotel
		if err := rows.Scan(&h.HotelID, &h.HotelName, &h.Enabled, &h.ClosedAhead, &h.Pending, &h.Failing, &h.LastChange, &h.SaleClosed); err != nil {
			return nil, fmt.Errorf("store: admin stop sale hotels: %w", err)
		}
		out = append(out, h)
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("store: admin stop sale hotels: %w", err)
	}
	return out, nil
}

// AdminStopSaleDay is one row of stop_sale_days.
type AdminStopSaleDay struct {
	RoomCode      string    `json:"room_code"`
	Night         string    `json:"night"` // YYYY-MM-DD
	Closed        bool      `json:"closed"`
	AppliedClosed *bool     `json:"applied_closed"`
	Reason        string    `json:"reason"`
	ChangedAt     time.Time `json:"changed_at"`
	Attempts      int       `json:"attempts"`
	NextAttemptAt time.Time `json:"next_attempt_at"`
}

// AdminStopSaleDays returns a hotel's rows for nights from..to inclusive
// (YYYY-MM-DD) and every room code it has: mapped ones and any that has a row.
func (s *Store) AdminStopSaleDays(ctx context.Context, hotelID int64, from, to string) ([]AdminMap, []AdminStopSaleDay, error) {
	rooms, err := s.adminMaps(ctx, `SELECT code, COALESCE(string_agg(ref, ', ' ORDER BY ref), '') FROM (
  SELECT target_room_code AS code, source_room_ref AS ref FROM channel_manager.room_maps WHERE hotel_id = $1
  UNION SELECT DISTINCT target_room_code, NULL FROM channel_manager.stop_sale_days WHERE hotel_id = $1) c
GROUP BY code ORDER BY code`, hotelID)
	if err != nil {
		return nil, nil, err
	}
	rows, err := s.pool.Query(ctx, `SELECT target_room_code, to_char(night, 'YYYY-MM-DD'), closed, applied_closed,
  reason, changed_at, attempts, next_attempt_at
FROM channel_manager.stop_sale_days
WHERE hotel_id = $1 AND night BETWEEN $2::date AND $3::date
ORDER BY target_room_code, night`, hotelID, from, to)
	if err != nil {
		return nil, nil, fmt.Errorf("store: admin stop sale days: %w", err)
	}
	defer rows.Close()
	days := []AdminStopSaleDay{}
	for rows.Next() {
		var d AdminStopSaleDay
		if err := rows.Scan(&d.RoomCode, &d.Night, &d.Closed, &d.AppliedClosed, &d.Reason, &d.ChangedAt, &d.Attempts, &d.NextAttemptAt); err != nil {
			return nil, nil, fmt.Errorf("store: admin stop sale days: %w", err)
		}
		days = append(days, d)
	}
	if err := rows.Err(); err != nil {
		return nil, nil, fmt.Errorf("store: admin stop sale days: %w", err)
	}
	return rooms, days, nil
}
