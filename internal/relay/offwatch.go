package relay

import (
	"context"
	"log/slog"
	"time"
)

// extendEvery is how often the closed window of switched-off hotels is extended.
const extendEvery = time.Hour

// OffStore is what OffWatch needs from the database.
type OffStore interface {
	ReopenRelayOffSale(ctx context.Context) ([]int64, error)
	RelayOffIncidents(ctx context.Context) error
	ExtendRelayOffSale(ctx context.Context) error
}

// OffWatch looks after hotels whose relay is off: it raises an incident within
// seconds of a reservation waiting for such a hotel, reopens the sale of a
// hotel switched on by SQL instead of the admin interface, and keeps 365 days
// closed in Juniper while the hotel stays off.
type OffWatch struct {
	st         OffStore
	log        *slog.Logger
	extendedAt time.Time
}

// NewOffWatch returns an OffWatch.
func NewOffWatch(st OffStore, log *slog.Logger) *OffWatch { return &OffWatch{st: st, log: log} }

// Run calls RunOnce now and then every 15 seconds until ctx is done.
func (w *OffWatch) Run(ctx context.Context) {
	t := time.NewTicker(interval)
	defer t.Stop()
	for {
		if err := w.RunOnce(ctx); err != nil && ctx.Err() == nil {
			w.log.Error("relay off watch", "error", err)
		}
		select {
		case <-ctx.Done():
			return
		case <-t.C:
		}
	}
}

// RunOnce does one pass and returns the first error.
func (w *OffWatch) RunOnce(ctx context.Context) error {
	ids, err := w.st.ReopenRelayOffSale(ctx)
	for _, id := range ids {
		w.log.Info("sale reopened: relay was switched on outside the admin interface", "hotel_id", id)
	}
	if err != nil {
		return err
	}
	if err := w.st.RelayOffIncidents(ctx); err != nil {
		return err
	}
	if time.Since(w.extendedAt) >= extendEvery {
		if err := w.st.ExtendRelayOffSale(ctx); err != nil {
			return err
		}
		w.extendedAt = time.Now()
	}
	return nil
}
