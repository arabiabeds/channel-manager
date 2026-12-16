package events

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"regexp"
	"time"

	"github.com/arabiabeds/channel-manager/internal/store"
)

const (
	batch     = 100
	maxNights = 1100
)

// ApplyStore is the storage the applier needs.
type ApplyStore interface {
	PendingEvents(ctx context.Context, limit int) ([]store.InboundEvent, error)
	ApplyEvent(ctx context.Context, ev store.InboundEvent, hotelID int64, ch store.EventChanges) error
	SkipEvent(ctx context.Context, ev store.InboundEvent) error
	HotelBySourceRef(ctx context.Context, source, ref string) (id int64, settings []byte, found bool, err error)
	OpenIncident(ctx context.Context, in store.Incident) error
}

// Applier applies stored events.
type Applier struct {
	st      ApplyStore
	sources map[string]Source
	log     *slog.Logger
}

// NewApplier returns an Applier.
func NewApplier(st ApplyStore, sources map[string]Source, log *slog.Logger) *Applier {
	return &Applier{st: st, sources: sources, log: log}
}

// Run applies pending events now and every 5 s until ctx is done.
func (a *Applier) Run(ctx context.Context) {
	t := time.NewTicker(5 * time.Second)
	defer t.Stop()
	for {
		if err := a.RunOnce(ctx); err != nil && ctx.Err() == nil {
			a.log.Error("apply events", "err", err)
		}
		select {
		case <-ctx.Done():
			return
		case <-t.C:
		}
	}
}

// RunOnce applies pending events until fewer than a full batch came back.
// A store error aborts it.
func (a *Applier) RunOnce(ctx context.Context) error {
	for {
		evs, err := a.st.PendingEvents(ctx, batch)
		if err != nil {
			return err
		}
		for _, ev := range evs {
			if err := a.apply(ctx, ev); err != nil {
				return err
			}
		}
		if len(evs) < batch {
			return nil
		}
	}
}

func (a *Applier) apply(ctx context.Context, ev store.InboundEvent) error {
	src, ok := a.sources[ev.Source]
	if !ok {
		return a.st.SkipEvent(ctx, ev)
	}
	hotelID, settings, found, err := a.st.HotelBySourceRef(ctx, ev.Source, ev.SourceHotelRef)
	if err != nil {
		return err
	}
	if !found {
		return a.st.SkipEvent(ctx, ev)
	}
	ch, err := src.Changes(ev.Body, settings)
	if err == nil {
		err = validate(ch)
	}
	if err != nil {
		a.log.Warn("unreadable event", "source", ev.Source, "event_id", ev.SourceEventID, "hotel_id", hotelID, "data_type", ev.DataType)
		if err := a.st.OpenIncident(ctx, store.Incident{
			Kind: "event_unreadable", Priority: "high", HotelID: hotelID,
			Detail: ev.Source + " event " + ev.SourceEventID + ": " + err.Error(),
		}); err != nil {
			return err
		}
		return a.st.SkipEvent(ctx, ev)
	}
	at := ev.EventTime
	if at.IsZero() {
		at = ev.ReceivedAt
	}
	out := store.EventChanges{At: at}
	for _, c := range ch.Avail {
		out.Avail = append(out.Avail, store.EventAvail{RoomRef: c.RoomRef, From: c.From, To: c.To, Avail: c.Avail})
	}
	for _, c := range ch.Rates {
		out.Rates = append(out.Rates, store.EventRate{RateRef: c.RateRef, RoomRef: c.RoomRef, From: c.From, To: c.To,
			Currency: c.Currency, Adults: c.Adults, Child: c.Child})
	}
	return a.st.ApplyEvent(ctx, ev, hotelID, out)
}

var decimal = regexp.MustCompile(`^-?[0-9]{1,18}(\.[0-9]{1,18})?([eE][+-]?[0-9]{1,2})?$`)

func validate(ch Changes) error {
	for _, c := range ch.Avail {
		if c.RoomRef == "" || c.Avail < 0 {
			return errors.New("invalid availability item")
		}
		if err := validRange(c.From, c.To); err != nil {
			return err
		}
	}
	for _, c := range ch.Rates {
		if c.RateRef == "" || c.RoomRef == "" || c.Currency == "" {
			return errors.New("invalid rate item")
		}
		if err := validRange(c.From, c.To); err != nil {
			return err
		}
		for _, v := range append(append([]string{}, c.Adults[:]...), c.Child[:]...) {
			if !decimal.MatchString(v) {
				return errors.New("invalid rate amount")
			}
		}
	}
	return nil
}

func validRange(from, to string) error {
	f, err1 := time.Parse("2006-01-02", from)
	t, err2 := time.Parse("2006-01-02", to)
	if err1 != nil || err2 != nil {
		return errors.New("invalid date")
	}
	if t.Before(f) {
		return errors.New("end date before start date")
	}
	if n := int(t.Sub(f).Hours()/24) + 1; n > maxNights {
		return fmt.Errorf("range spans %d nights, more than %d", n, maxNights)
	}
	return nil
}
