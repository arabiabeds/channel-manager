package store

import (
	"context"
	"errors"
	"fmt"

	"github.com/jackc/pgx/v5"
)

// ImportHotel is one hotel row of an onboarding file. Line is its line in the
// file, for error messages. The settings are JSON objects.
type ImportHotel struct {
	Line                                          int
	Source, SourceHotelRef, Name, TargetHotelCode string
	SourceSettings, TargetSettings                []byte
}

// ImportMap is one room or board row of an onboarding file.
type ImportMap struct {
	Line                   int
	Source, SourceHotelRef string
	Kind                   string // "room" or "board"
	TargetCode, SourceRef  string
}

// ImportResult counts what ImportHotels wrote.
type ImportResult struct {
	HotelsCreated, HotelsUpdated, Rooms, Boards int
}

// ImportError ties a failure to the file line that caused it.
type ImportError struct {
	Line int
	Err  error
}

func (e *ImportError) Error() string { return fmt.Sprintf("line %d: %v", e.Line, e.Err) }
func (e *ImportError) Unwrap() error { return e.Err }

// ImportHotels upserts hotels and their room and board maps in one
// transaction. New hotels start disabled; existing ones keep enabled,
// credentials and tokens. Maps absent from the input are left alone.
func (s *Store) ImportHotels(ctx context.Context, hotels []ImportHotel, maps []ImportMap) (ImportResult, error) {
	var res ImportResult
	tx, err := s.pool.Begin(ctx)
	if err != nil {
		return res, fmt.Errorf("store: import hotels: %w", err)
	}
	defer func() { _ = tx.Rollback(ctx) }()

	type key struct{ source, ref string }
	ids := make(map[key]int64, len(hotels))
	for _, h := range hotels {
		var id int64
		var inserted bool
		err := tx.QueryRow(ctx, `INSERT INTO channel_manager.hotels
			(name, source, source_hotel_ref, target_hotel_code, source_settings, target_settings)
			VALUES ($1, $2, $3, $4, $5, $6)
			ON CONFLICT (source, source_hotel_ref) DO UPDATE SET
				name = EXCLUDED.name,
				target_hotel_code = EXCLUDED.target_hotel_code,
				source_settings = EXCLUDED.source_settings,
				target_settings = EXCLUDED.target_settings
			RETURNING id, (xmax = 0)`,
			h.Name, h.Source, h.SourceHotelRef, h.TargetHotelCode, h.SourceSettings, h.TargetSettings).Scan(&id, &inserted)
		if err != nil {
			return ImportResult{}, &ImportError{Line: h.Line, Err: err}
		}
		ids[key{h.Source, h.SourceHotelRef}] = id
		if inserted {
			res.HotelsCreated++
		} else {
			res.HotelsUpdated++
		}
	}

	for _, m := range maps {
		k := key{m.Source, m.SourceHotelRef}
		id, ok := ids[k]
		if !ok {
			err := tx.QueryRow(ctx, `SELECT id FROM channel_manager.hotels WHERE source = $1 AND source_hotel_ref = $2`,
				m.Source, m.SourceHotelRef).Scan(&id)
			if err != nil {
				if isNoRows(err) {
					return ImportResult{}, &ImportError{Line: m.Line, Err: fmt.Errorf("unknown hotel %s/%s", m.Source, m.SourceHotelRef)}
				}
				return ImportResult{}, &ImportError{Line: m.Line, Err: err}
			}
			ids[k] = id
		}
		var q string
		switch m.Kind {
		case "room":
			q = `INSERT INTO channel_manager.room_maps (hotel_id, target_room_code, source_room_ref) VALUES ($1, $2, $3)
				ON CONFLICT (hotel_id, target_room_code) DO UPDATE SET source_room_ref = EXCLUDED.source_room_ref`
			res.Rooms++
		case "board":
			q = `INSERT INTO channel_manager.rate_maps (hotel_id, target_board_code, source_rate_ref) VALUES ($1, $2, $3)
				ON CONFLICT (hotel_id, target_board_code) DO UPDATE SET source_rate_ref = EXCLUDED.source_rate_ref`
			res.Boards++
		default:
			return ImportResult{}, &ImportError{Line: m.Line, Err: fmt.Errorf("bad kind %q", m.Kind)}
		}
		if _, err := tx.Exec(ctx, q, id, m.TargetCode, m.SourceRef); err != nil {
			return ImportResult{}, &ImportError{Line: m.Line, Err: err}
		}
	}

	if err := tx.Commit(ctx); err != nil {
		return ImportResult{}, fmt.Errorf("store: import hotels: %w", err)
	}
	return res, nil
}

func isNoRows(err error) bool { return errors.Is(err, pgx.ErrNoRows) }
