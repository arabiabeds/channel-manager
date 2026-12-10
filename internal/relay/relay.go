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
	block := func(reason string) error {
		return r.st.RelayBlocked(ctx, j.BookingCode, j.Seq, j.DesiredAt, reason, j.SourceRef, j.SourceState)
	}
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
		return r.st.RelayApplied(ctx, j.BookingCode, j.Seq, j.Desired, j.DesiredStatus, res.SourceRef, res.SourceState)
	case Blocked:
		return r.st.RelayBlocked(ctx, j.BookingCode, j.Seq, j.DesiredAt, res.Reason, res.SourceRef, res.SourceState)
	case HotelFault:
		if err := r.st.DisableHotel(ctx, j.HotelID); err != nil {
			return err
		}
		disabled[j.HotelID] = true
		r.log.Error("hotel disabled", "hotel_id", j.HotelID, "booking_code", j.BookingCode, "seq", j.Seq, "reason", res.Reason)
		return r.st.RelayRetry(ctx, j.BookingCode, j.Seq, faultDelay, res.SourceRef, res.SourceState)
	default:
		return r.st.RelayRetry(ctx, j.BookingCode, j.Seq, retryDelay(j.Attempts), res.SourceRef, res.SourceState)
	}
}
