// Package stopsale writes the nights recorded in channel_manager.stop_sale_days
// to the Juniper booking engine.
package stopsale

import (
	"context"
	"encoding/json"
	"log/slog"
	"sort"
	"strconv"
	"time"

	"github.com/arabiabeds/channel-manager/internal/juniper"
	"github.com/arabiabeds/channel-manager/internal/store"
)

const (
	batchSize = 500
	interval  = 30 * time.Second
	baseDelay = 60 * time.Second
	maxDelay  = time.Hour
)

// Store is what the writer needs from the database.
type Store interface {
	DueStopSales(ctx context.Context, limit int) ([]store.StopSaleRow, error)
	StopSalesApplied(ctx context.Context, keys []store.StopSaleKey, closed bool) error
	StopSalesRetry(ctx context.Context, keys []store.StopSaleKey, delay time.Duration) error
	OpenIncident(ctx context.Context, in store.Incident) error
	ResolveIncidents(ctx context.Context, kind string, hotelID int64, bookingCode string, seq int) error
}

// Updater sends one stop sale request to Juniper.
type Updater interface {
	Update(ctx context.Context, req juniper.StopSaleRequest) error
}

// Writer is the loop.
type Writer struct {
	st  Store
	up  Updater
	log *slog.Logger
}

// New returns a Writer.
func New(st Store, up Updater, log *slog.Logger) *Writer { return &Writer{st: st, up: up, log: log} }

// Run calls RunOnce now and then every 30 seconds until ctx is done.
func (w *Writer) Run(ctx context.Context) {
	t := time.NewTicker(interval)
	defer t.Stop()
	for {
		if err := w.RunOnce(ctx); err != nil && ctx.Err() == nil {
			w.log.Error("stop sale writer", "error", err)
		}
		select {
		case <-ctx.Done():
			return
		case <-t.C:
		}
	}
}

type groupKey struct {
	hotel  int64
	closed bool
}

// RunOnce writes one batch of due nights. A store error aborts it.
func (w *Writer) RunOnce(ctx context.Context) error {
	rows, err := w.st.DueStopSales(ctx, batchSize)
	if err != nil {
		return err
	}
	var order []groupKey
	groups := map[groupKey][]store.StopSaleRow{}
	for _, r := range rows {
		k := groupKey{r.HotelID, r.Closed}
		if _, ok := groups[k]; !ok {
			order = append(order, k)
		}
		groups[k] = append(groups[k], r)
	}
	for _, k := range order {
		if err := ctx.Err(); err != nil {
			return err
		}
		if err := w.group(ctx, k, groups[k]); err != nil {
			return err
		}
	}
	return nil
}

func (w *Writer) fail(ctx context.Context, hotelID int64, detail string, keys []store.StopSaleKey, delay time.Duration) error {
	if err := w.st.OpenIncident(ctx, store.Incident{Kind: "stop_sale_failed", Priority: "high", HotelID: hotelID, Detail: detail}); err != nil {
		return err
	}
	return w.st.StopSalesRetry(ctx, keys, delay)
}

func (w *Writer) group(ctx context.Context, k groupKey, rows []store.StopSaleRow) error {
	keys := make([]store.StopSaleKey, len(rows))
	maxAttempts := 0
	for i, r := range rows {
		keys[i] = store.StopSaleKey{HotelID: r.HotelID, RoomCode: r.RoomCode, Night: r.Night}
		maxAttempts = max(maxAttempts, r.Attempts)
	}
	var cfg struct {
		HotelID      int    `json:"hotel_id"`
		ContractType string `json:"contract_type"`
	}
	if err := json.Unmarshal(rows[0].TargetSettings, &cfg); err != nil || cfg.HotelID <= 0 {
		return w.fail(ctx, k.hotel, "hotels.target_settings needs a positive hotel_id", keys, maxDelay)
	}
	byRoom := map[int][]string{}
	for _, r := range rows {
		code, err := strconv.Atoi(r.RoomCode)
		if err != nil || code <= 0 {
			return w.fail(ctx, k.hotel, "room code "+strconv.Quote(r.RoomCode)+" is not a positive number", keys, maxDelay)
		}
		byRoom[code] = append(byRoom[code], r.Night)
	}
	codes := make([]int, 0, len(byRoom))
	for c := range byRoom {
		codes = append(codes, c)
	}
	sort.Ints(codes)
	req := juniper.StopSaleRequest{HotelCode: cfg.HotelID, ContractType: cfg.ContractType, Close: k.closed}
	for _, c := range codes {
		req.Items = append(req.Items, juniper.StopSaleItem{RoomTypeCode: c, Ranges: ranges(byRoom[c])})
	}
	if err := w.up.Update(ctx, req); err != nil {
		if cerr := ctx.Err(); cerr != nil {
			return cerr
		}
		w.log.Error("stop sale update failed", "hotel_id", k.hotel, "error", err)
		delay := baseDelay
		for i := 0; i < maxAttempts && delay < maxDelay; i++ {
			delay *= 2
		}
		return w.fail(ctx, k.hotel, err.Error(), keys, min(delay, maxDelay))
	}
	if err := w.st.StopSalesApplied(ctx, keys, k.closed); err != nil {
		return err
	}
	return w.st.ResolveIncidents(ctx, "stop_sale_failed", k.hotel, "", 0)
}

// ranges merges sorted YYYY-MM-DD nights into inclusive ranges of consecutive days.
func ranges(nights []string) [][2]string {
	sort.Strings(nights)
	var out [][2]string
	var prev time.Time
	for _, n := range nights {
		d, err := time.Parse("2006-01-02", n)
		if err == nil && len(out) > 0 && d.Equal(prev.AddDate(0, 0, 1)) {
			out[len(out)-1][1] = n
		} else {
			out = append(out, [2]string{n, n})
		}
		prev = d
	}
	return out
}
