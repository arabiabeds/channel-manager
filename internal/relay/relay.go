// Package relay makes each source system match the desired state recorded in
// channel_manager.reservations. It knows nothing about a particular source:
// adapters implement Source.
package relay

import (
	"context"
	"encoding/json"
	"fmt"
	"log/slog"
	"time"

	"github.com/arabiabeds/channel-manager/internal/reader"
	"github.com/arabiabeds/channel-manager/internal/store"
)

const (
	batchSize  = 50
	interval   = 15 * time.Second
	baseDelay  = 30 * time.Second
	maxDelay   = time.Hour
	faultDelay = 30 * time.Second
)

// Job is what an adapter gets.
type Job struct {
	HotelID          int64
	SourceHotelRef   string
	Settings         []byte // source_settings JSON
	Credentials      []byte // opened (plaintext JSON)
	Voucher          string // "<booking_code>-<seq>"
	BookingCode      string
	Desired          reader.Desired
	DesiredStatus    string
	Applied          *reader.Desired // nil when nothing applied
	AppliedStatus    string
	SourceRef        string
	SourceState      []byte
	RoomRef, RateRef string // mapped source ids
}

// Outcome is what an adapter reports.
type Outcome int

const (
	Applied    Outcome = iota // the source now matches the job's desired state
	Retry                     // try again later
	Blocked                   // a person must look at it
	HotelFault                // the hotel's account is unusable: disable the hotel
)

// Result is an adapter's answer. SourceRef and SourceState are always what
// should be stored now (the job's values when unchanged).
type Result struct {
	Outcome     Outcome
	Reason      string // Blocked / HotelFault: for people; never credentials
	SourceRef   string
	SourceState []byte
	CloseNights []string // YYYY-MM-DD: nights the source says are full for the job's room
}

// Source applies one room to one source system.
type Source interface {
	Sync(ctx context.Context, job Job) Result
}

// Store is what the relay needs from the database.
type Store interface {
	DueRelayJobs(ctx context.Context, limit int) ([]store.RelayJob, error)
	RelayApplied(ctx context.Context, bookingCode string, seq int, applied []byte, appliedStatus, sourceRef string, sourceState []byte) error
	RelayBlocked(ctx context.Context, bookingCode string, seq int, desiredAt time.Time, reason, sourceRef string, sourceState []byte) error
	RelayRetry(ctx context.Context, bookingCode string, seq int, delay time.Duration, sourceRef string, sourceState []byte) error
	DisableHotel(ctx context.Context, hotelID int64) error
	OpenIncident(ctx context.Context, in store.Incident) error
	ResolveIncidents(ctx context.Context, kind string, hotelID int64, bookingCode string, seq int) error
	CloseNights(ctx context.Context, hotelID int64, sourceRoomRef string, nights []string, reason string) error
}

// Opener opens sealed values (*secrets.Box).
type Opener interface {
	Open(sealed, aad []byte) ([]byte, error)
}

// Relay is the loop.
type Relay struct {
	st      Store
	box     Opener
	sources map[string]Source
	log     *slog.Logger
}

// New returns a Relay; sources is keyed by hotels.source.
func New(st Store, box Opener, sources map[string]Source, log *slog.Logger) *Relay {
	return &Relay{st: st, box: box, sources: sources, log: log}
}

// Run calls RunOnce now and then every 15 seconds until ctx is done.
func (r *Relay) Run(ctx context.Context) {
	t := time.NewTicker(interval)
	defer t.Stop()
	for {
		if err := r.RunOnce(ctx); err != nil && ctx.Err() == nil {
			r.log.Error("relay", "error", err)
		}
		select {
		case <-ctx.Done():
			return
		case <-t.C:
		}
	}
}

func retryDelay(attempts int) time.Duration {
	d := baseDelay
	for i := 0; i < attempts && d < maxDelay; i++ {
		d *= 2
	}
	return min(d, maxDelay)
}

// RunOnce handles one batch of due rooms. A store error aborts it.
func (r *Relay) RunOnce(ctx context.Context) error {
	jobs, err := r.st.DueRelayJobs(ctx, batchSize)
	if err != nil {
		return err
	}
	disabled := map[int64]bool{}
	for _, j := range jobs {
		if err := ctx.Err(); err != nil {
			return err
		}
		if disabled[j.HotelID] {
			continue
		}
		if err := r.handle(ctx, j, disabled); err != nil {
			return err
		}
	}
	return nil
}

func (r *Relay) handle(ctx context.Context, j store.RelayJob, disabled map[int64]bool) error {
	blocked := func(reason, sourceRef string, sourceState []byte) error {
		if err := r.st.RelayBlocked(ctx, j.BookingCode, j.Seq, j.DesiredAt, reason, sourceRef, sourceState); err != nil {
			return err
		}
		prio := "normal"
		if j.DesiredStatus == "active" {
			prio = "high"
		}
		// The reason stays in the database: it can quote the source's answer.
		r.log.Warn("room blocked", "hotel_id", j.HotelID, "booking_code", j.BookingCode, "seq", j.Seq, "priority", prio)
		return r.st.OpenIncident(ctx, store.Incident{Kind: "relay_blocked", Priority: prio, HotelID: j.HotelID, BookingCode: j.BookingCode, Seq: j.Seq, Detail: reason})
	}
	block := func(reason string) error { return blocked(reason, j.SourceRef, j.SourceState) }
	src, ok := r.sources[j.Source]
	if !ok {
		return block("no adapter for source " + j.Source)
	}
	var desired reader.Desired
	if err := json.Unmarshal(j.Desired, &desired); err != nil {
		return block("stored desired state is unreadable")
	}
	var applied *reader.Desired
	if j.Applied != nil {
		applied = new(reader.Desired)
		if err := json.Unmarshal(j.Applied, applied); err != nil {
			return block("stored desired state is unreadable")
		}
	}
	if j.DesiredStatus == "active" {
		if j.SourceRoomRef == "" {
			return block("room " + desired.RoomCode + " is not mapped")
		}
		if j.SourceRateRef == "" {
			return block("board " + desired.BoardCode + " is not mapped")
		}
	}
	var creds []byte
	if j.CredentialsEnc != nil {
		creds, _ = r.box.Open(j.CredentialsEnc, store.CredentialsAAD(j.HotelID))
	}
	var res Result
	if creds == nil {
		res = Result{Outcome: HotelFault, Reason: "credentials cannot be opened", SourceRef: j.SourceRef, SourceState: j.SourceState}
	} else {
		res = src.Sync(ctx, Job{
			HotelID: j.HotelID, SourceHotelRef: j.SourceHotelRef, Settings: j.SourceSettings, Credentials: creds,
			Voucher: fmt.Sprintf("%s-%d", j.BookingCode, j.Seq), BookingCode: j.BookingCode,
			Desired: desired, DesiredStatus: j.DesiredStatus, Applied: applied, AppliedStatus: j.AppliedStatus,
			SourceRef: j.SourceRef, SourceState: j.SourceState, RoomRef: j.SourceRoomRef, RateRef: j.SourceRateRef,
		})
	}
	// A cancelled context may have produced the result; do not record it.
	if err := ctx.Err(); err != nil {
		return err
	}
	switch res.Outcome {
	case Applied:
		if err := r.st.RelayApplied(ctx, j.BookingCode, j.Seq, j.Desired, j.DesiredStatus, res.SourceRef, res.SourceState); err != nil {
			return err
		}
		return r.st.ResolveIncidents(ctx, "relay_blocked", j.HotelID, j.BookingCode, j.Seq)
	case Blocked:
		if err := blocked(res.Reason, res.SourceRef, res.SourceState); err != nil {
			return err
		}
		if len(res.CloseNights) > 0 && j.SourceRoomRef != "" {
			return r.st.CloseNights(ctx, j.HotelID, j.SourceRoomRef, res.CloseNights, "source refused "+fmt.Sprintf("%s-%d", j.BookingCode, j.Seq))
		}
		return nil
	case HotelFault:
		if err := r.st.DisableHotel(ctx, j.HotelID); err != nil {
			return err
		}
		if err := r.st.OpenIncident(ctx, store.Incident{Kind: "hotel_disabled", Priority: "high", HotelID: j.HotelID, Detail: res.Reason}); err != nil {
			return err
		}
		disabled[j.HotelID] = true
		r.log.Error("hotel disabled", "hotel_id", j.HotelID, "booking_code", j.BookingCode, "seq", j.Seq, "reason", res.Reason)
		return r.st.RelayRetry(ctx, j.BookingCode, j.Seq, faultDelay, res.SourceRef, res.SourceState)
	default:
		return r.st.RelayRetry(ctx, j.BookingCode, j.Seq, retryDelay(j.Attempts), res.SourceRef, res.SourceState)
	}
}
