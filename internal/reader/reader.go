package reader

import (
	"context"
	"encoding/json"
	"fmt"
	"log/slog"
	"strings"
	"time"

	"github.com/arabiabeds/channel-manager/internal/juniper"
	"github.com/arabiabeds/channel-manager/internal/store"
)

const (
	batchSize = 200
	interval  = 30 * time.Second
)

// Store is what the reader needs from the database.
type Store interface {
	HotelIDsByTargetCode(ctx context.Context) (map[string]int64, error)
	InitBookingCursor(ctx context.Context) error
	BookingCursor(ctx context.Context) (fetchedAt time.Time, bookingCode string, err error)
	SetBookingCursor(ctx context.Context, fetchedAt time.Time, bookingCode string) error
	ReadArchive(ctx context.Context, afterFetchedAt time.Time, afterCode string, limit int) ([]store.ArchiveRow, error)
	SyncBooking(ctx context.Context, bookingCode string, rooms []store.RoomUpsert) error
	OpenIncident(ctx context.Context, in store.Incident) error
}

// Reader keeps channel_manager.reservations in step with the booking archive.
type Reader struct {
	st  Store
	log *slog.Logger
}

// New returns a Reader.
func New(st Store, log *slog.Logger) *Reader { return &Reader{st: st, log: log} }

// Run calls RunOnce every 30 seconds until ctx is done.
func (r *Reader) Run(ctx context.Context) {
	t := time.NewTicker(interval)
	defer t.Stop()
	for {
		if err := r.RunOnce(ctx); err != nil && ctx.Err() == nil {
			r.log.Error("booking reader", "error", err)
		}
		select {
		case <-ctx.Done():
			return
		case <-t.C:
		}
	}
}

// RunOnce processes every archive row currently readable.
func (r *Reader) RunOnce(ctx context.Context) error {
	if err := r.st.InitBookingCursor(ctx); err != nil {
		return err
	}
	at, code, err := r.st.BookingCursor(ctx)
	if err != nil {
		return err
	}
	hotels, err := r.st.HotelIDsByTargetCode(ctx)
	if err != nil {
		return err
	}
	for {
		rows, err := r.st.ReadArchive(ctx, at, code, batchSize)
		if err != nil {
			return err
		}
		for _, row := range rows {
			if err := r.process(ctx, row, hotels); err != nil {
				return err
			}
			at, code = row.FetchedAt, row.BookingCode
		}
		if len(rows) > 0 {
			if err := r.st.SetBookingCursor(ctx, at, code); err != nil {
				return err
			}
		}
		if len(rows) < batchSize {
			return nil
		}
	}
}

func (r *Reader) process(ctx context.Context, row store.ArchiveRow, hotels map[string]int64) error {
	b, err := juniper.ParseBooking([]byte(row.Payload))
	if err != nil {
		level := slog.LevelDebug
		for c := range hotels {
			if strings.Contains(row.Payload, c) {
				level = slog.LevelError
				break
			}
		}
		r.log.Log(ctx, level, "booking payload unreadable", "booking_code", row.BookingCode, "error", err)
		if level == slog.LevelError {
			return r.st.OpenIncident(ctx, store.Incident{Kind: "booking_unreadable", Priority: "high", BookingCode: row.BookingCode, Detail: err.Error()})
		}
		return nil
	}
	states := Rooms(b, hotels)
	ups := make([]store.RoomUpsert, 0, len(states))
	for _, s := range states {
		d, err := json.Marshal(s.Desired)
		if err != nil {
			return fmt.Errorf("reader: marshal desired: %w", err)
		}
		ups = append(ups, store.RoomUpsert{
			HotelID: s.HotelID, LineID: s.LineID, RoomIndex: s.RoomIndex, Status: s.Status, Desired: d,
		})
	}
	return r.st.SyncBooking(ctx, row.BookingCode, ups)
}
