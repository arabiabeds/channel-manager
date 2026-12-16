// Package adapter is the relay.Source for Kwentra: it makes one Kwentra
// reservation (voucher "<booking_code>-<seq>") match one room's desired state.
package adapter

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"math/big"
	"net/http"
	"reflect"
	"regexp"
	"strconv"
	"strings"
	"time"

	"github.com/arabiabeds/channel-manager/internal/kwentra"
	"github.com/arabiabeds/channel-manager/internal/reader"
	"github.com/arabiabeds/channel-manager/internal/relay"
)

// Adapter talks to Kwentra for every hotel whose source is "kwentra".
type Adapter struct {
	baseURL string
	tokens  TokenStore
	box     Box
	http    *http.Client
}

// New returns an Adapter; httpClient may be nil.
func New(baseURL string, tokens TokenStore, box Box, httpClient *http.Client) *Adapter {
	return &Adapter{baseURL: baseURL, tokens: tokens, box: box, http: httpClient}
}

type settings struct {
	ChannelID    int64  `json:"channel_id"`
	Country      string `json:"country"`
	CheckInTime  string `json:"check_in_time"`
	CheckOutTime string `json:"check_out_time"`
	ManualRate   bool   `json:"manual_rate"`
	Currency     string `json:"currency"`
	CurrencyID   int64  `json:"currency_id"`
}

type credentials struct {
	Username string `json:"username"`
	Password string `json:"password"`
}

// memory is Job.SourceState: the profile created for the lead guest.
type memory struct {
	ProfileID int64  `json:"profile_id"`
	Lead      string `json:"lead"`
}

var (
	alpha2 = regexp.MustCompile(`^[A-Za-z]{2}$`)
	plain  = regexp.MustCompile(`^[0-9]+(\.[0-9]+)?$`)
)

func validClock(s string) bool {
	if len(s) != 5 {
		return false
	}
	_, err := time.Parse("15:04", s)
	return err == nil
}

// run is the state of one Sync call.
type run struct {
	job     relay.Job
	ref     string
	mem     memory
	changed bool
}

func (r *run) res(o relay.Outcome, reason string) relay.Result {
	state := r.job.SourceState
	if r.changed {
		state, _ = json.Marshal(r.mem)
	}
	return relay.Result{Outcome: o, Reason: reason, SourceRef: r.ref, SourceState: state}
}

// Sync implements relay.Source.
func (a *Adapter) Sync(ctx context.Context, job relay.Job) relay.Result {
	r := &run{job: job, ref: job.SourceRef}
	_ = json.Unmarshal(job.SourceState, &r.mem)

	var cfg settings
	if err := json.Unmarshal(job.Settings, &cfg); err != nil {
		return r.res(relay.HotelFault, "source_settings is not a JSON object")
	}
	if cfg.CheckInTime == "" {
		cfg.CheckInTime = "14:00"
	}
	if cfg.CheckOutTime == "" {
		cfg.CheckOutTime = "12:00"
	}
	cfg.Country = strings.ToUpper(cfg.Country)
	switch {
	case cfg.ChannelID <= 0:
		return r.res(relay.HotelFault, "source_settings: channel_id is required")
	case !alpha2.MatchString(cfg.Country):
		return r.res(relay.HotelFault, "source_settings: country must be an ISO alpha-2 code")
	case !validClock(cfg.CheckInTime) || !validClock(cfg.CheckOutTime):
		return r.res(relay.HotelFault, "source_settings: check_in_time and check_out_time must be HH:MM")
	case cfg.ManualRate && (cfg.Currency == "" || cfg.CurrencyID <= 0):
		return r.res(relay.HotelFault, "source_settings: manual_rate needs currency and currency_id")
	}
	var cred credentials
	if json.Unmarshal(job.Credentials, &cred) != nil || cred.Username == "" || cred.Password == "" {
		return r.res(relay.HotelFault, "credentials need username and password")
	}
	tenant, err := strconv.ParseInt(job.SourceHotelRef, 10, 64)
	if err != nil || tenant <= 0 {
		return r.res(relay.HotelFault, "source_hotel_ref is not a Kwentra tenant id")
	}
	cl, err := kwentra.New(kwentra.Config{
		BaseURL: a.baseURL, TenantID: tenant, Username: cred.Username, Password: cred.Password,
		Tokens: hotelTokens{hotelID: job.HotelID, ts: a.tokens, box: a.box}, HTTPClient: a.http,
	})
	if err != nil {
		return r.res(relay.HotelFault, "kwentra client: "+err.Error()) // contains no credentials
	}

	// Map first: purely local, nothing is sent.
	var resv kwentra.Reservation
	var nationality string
	if job.DesiredStatus == "active" {
		var blocked string
		resv, nationality, blocked = buildReservation(job, cfg)
		if blocked != "" {
			return r.res(relay.Blocked, blocked)
		}
	}

	// A. Locate the current reservation.
	cur, found, o, reason := r.locate(ctx, cl, cfg.ChannelID)
	if reason != "" || o == relay.Retry {
		return r.res(o, reason)
	}

	// B. Cancel.
	if job.DesiredStatus == "cancelled" {
		switch {
		case !found, cur.State == kwentra.StateCanceled:
			return r.res(relay.Applied, "")
		case cur.State == kwentra.StateExpected:
			if err := cl.Cancel(ctx, cur.ID, "Cancelled in booking engine ("+job.BookingCode+")"); err != nil {
				return r.fail(err)
			}
			return r.res(relay.Applied, "")
		}
		return r.res(relay.Blocked, fmt.Sprintf("reservation is %s at the hotel; cancel it there", stateName(cur.State)))
	}

	// C. Active.
	if found {
		switch cur.State {
		case kwentra.StateExpected:
			if job.Applied != nil && job.AppliedStatus == "active" && reflect.DeepEqual(*job.Applied, job.Desired) {
				return r.res(relay.Applied, "") // already as desired
			}
		case kwentra.StateCanceled:
			return r.res(relay.Blocked, "reservation was cancelled at the hotel or by us; a reactivation needs a person")
		default:
			return r.res(relay.Blocked, fmt.Sprintf("reservation is %s at the hotel; change it there", stateName(cur.State)))
		}
	}
	lead := leadName(job.Desired)
	if err := r.ensureProfile(ctx, cl, lead, nationality); err != nil {
		return r.fail(err)
	}
	resv.Name = r.mem.ProfileID
	if found {
		if _, err := cl.UpdateReservation(ctx, cur.ID, cur.UpdatedOn, resv); err != nil {
			return r.fail(err)
		}
		return r.res(relay.Applied, "")
	}
	b, err := cl.CreateReservation(ctx, resv)
	if err != nil {
		var e *kwentra.Error
		if errors.As(err, &e) && e.Kind == kwentra.KindVoucherTaken {
			if e.ExistingID > 0 {
				r.ref = strconv.FormatInt(e.ExistingID, 10)
			}
			return r.res(relay.Retry, "")
		}
		return r.fail(err)
	}
	r.ref = strconv.FormatInt(b.ID, 10)
	return r.res(relay.Applied, "")
}

func stateName(s string) string {
	if s == "" {
		return "in an unknown state"
	}
	return "'" + s + "'"
}

// locate reads the current reservation. On failure it returns the outcome and
// reason to report.
func (r *run) locate(ctx context.Context, cl *kwentra.Client, channel int64) (kwentra.Booked, bool, relay.Outcome, string) {
	if id, err := strconv.ParseInt(r.job.SourceRef, 10, 64); r.job.SourceRef != "" && err == nil && id > 0 {
		b, err := cl.GetReservation(ctx, id)
		var e *kwentra.Error
		switch {
		case err == nil:
			return b, true, relay.Applied, ""
		case errors.As(err, &e) && e.Kind == kwentra.KindNotFound:
			// The stored id is gone; fall through: the voucher is the authority.
		default:
			res := r.fail(err)
			return kwentra.Booked{}, false, res.Outcome, res.Reason
		}
	}
	list, err := cl.FindByVoucher(ctx, channel, r.job.Voucher)
	if err != nil {
		res := r.fail(err)
		return kwentra.Booked{}, false, res.Outcome, res.Reason
	}
	switch len(list) {
	case 0:
		return kwentra.Booked{}, false, relay.Applied, ""
	case 1:
		r.ref = strconv.FormatInt(list[0].ID, 10)
		return list[0], true, relay.Applied, ""
	}
	return kwentra.Booked{}, false, relay.Blocked, "more than one reservation carries voucher " + r.job.Voucher
}

// ensureProfile makes r.mem hold a profile for lead, creating one if needed.
func (r *run) ensureProfile(ctx context.Context, cl *kwentra.Client, lead [2]string, nationality string) error {
	name := lead[0] + " " + lead[1]
	if r.mem.ProfileID > 0 && r.mem.Lead == name {
		return nil
	}
	id, err := cl.CreateProfile(ctx, kwentra.Profile{FirstName: lead[0], LastName: lead[1], Nationality: nationality})
	if err != nil {
		return err
	}
	r.mem = memory{ProfileID: id, Lead: name}
	r.changed = true
	return nil
}

// fail maps a kwentra error to a Result.
func (r *run) fail(err error) relay.Result {
	var e *kwentra.Error
	if !errors.As(err, &e) {
		return r.res(relay.Retry, "") // context or store errors
	}
	switch e.Kind {
	case kwentra.KindAuth:
		return r.res(relay.HotelFault, "kwentra: "+e.Kind.String())
	case kwentra.KindPasswordExpired, kwentra.KindForbidden, kwentra.KindNetworkBlocked, kwentra.KindWrongTenant:
		return r.res(relay.HotelFault, "kwentra: "+e.Kind.String()+": "+e.Message)
	case kwentra.KindConflict:
		return r.res(relay.Retry, "")
	case kwentra.KindInvalid:
		return r.res(relay.Blocked, "request invalid: "+e.Message)
	case kwentra.KindOverbooking:
		res := r.res(relay.Blocked, "kwentra "+e.Kind.String()+": "+e.Message)
		res.CloseNights = overbookedNights(e, r.job.Desired)
		return res
	}
	if errors.Is(err, kwentra.ErrAmbiguous) || errors.Is(err, kwentra.ErrUnavailable) {
		return r.res(relay.Retry, "")
	}
	return r.res(relay.Blocked, "kwentra "+e.Kind.String()+": "+e.Message)
}

func leadName(d reader.Desired) [2]string {
	for _, g := range d.Guests {
		if g.Type == "adult" && strings.TrimSpace(g.First) != "" && strings.TrimSpace(g.Last) != "" {
			return [2]string{strings.TrimSpace(g.First), strings.TrimSpace(g.Last)}
		}
	}
	return [2]string{strings.TrimSpace(d.Holder.First), strings.TrimSpace(d.Holder.Last)}
}

// buildReservation maps an active desired room; a non-empty blocked is the reason it cannot be sent.
// ManualRate and Name are filled in by the caller / here as far as known.
func buildReservation(job relay.Job, cfg settings) (resv kwentra.Reservation, nationality, blocked string) {
	d := job.Desired
	room, err1 := strconv.ParseInt(job.RoomRef, 10, 64)
	rate, err2 := strconv.ParseInt(job.RateRef, 10, 64)
	if err1 != nil || err2 != nil || room <= 0 || rate <= 0 {
		return resv, "", "room/rate mapping is not a Kwentra id"
	}
	in, err1 := time.Parse("2006-01-02", d.CheckIn)
	out, err2 := time.Parse("2006-01-02", d.CheckOut)
	if err1 != nil || err2 != nil {
		return resv, "", "stay dates are unreadable"
	}
	nights := int(out.Sub(in).Hours()/24 + 0.5)
	if nights < 1 {
		return resv, "", "no nights"
	}
	adults := 0
	var children []kwentra.Child
	for _, g := range d.Guests {
		switch g.Type {
		case "adult":
			adults++
		case "child", "baby":
			if g.Age == nil {
				return resv, "", "child age unknown"
			}
			children = append(children, kwentra.Child{Age: *g.Age})
		}
	}
	if adults < 1 {
		return resv, "", "no adult in room"
	}
	if l := leadName(d); l[0] == "" || l[1] == "" {
		return resv, "", "no guest name"
	}
	country := cfg.Country
	if c := d.Holder.Country; alpha2.MatchString(c) {
		country = strings.ToUpper(c)
		nationality = country
	}
	nr := kwentra.NightRange{
		FromDate: d.CheckIn, ToDate: out.AddDate(0, 0, -1).Format("2006-01-02"),
		RoomType: room, Rate: rate, Adults: adults, Children: children,
	}
	if cfg.ManualRate {
		if !strings.EqualFold(d.CostCurrency, cfg.Currency) {
			return resv, "", fmt.Sprintf("cost currency %s is not the hotel's %s", d.CostCurrency, cfg.Currency)
		}
		total, ok := new(big.Rat).SetString(d.NetCost)
		if !plain.MatchString(d.NetCost) || !ok || d.LineRooms < 1 {
			return resv, "", "net cost unreadable"
		}
		per := total.Quo(total, new(big.Rat).SetInt64(int64(d.LineRooms)*int64(nights)))
		nr.ManualRate = &kwentra.ManualRate{Amount: per.FloatString(2), CurrencyID: cfg.CurrencyID}
	}
	resv = kwentra.Reservation{
		ArrivalDate: d.CheckIn, DepartureDate: d.CheckOut,
		CheckInTime: cfg.CheckInTime, CheckOutTime: cfg.CheckOutTime,
		Channel: cfg.ChannelID, VoucherNo: job.Voucher, Country: country,
		Remarks: "ArabiaBeds " + job.BookingCode, Nights: []kwentra.NightRange{nr},
	}
	return resv, nationality, ""
}

// overbookedNights are the distinct dates the source names, or every night of the stay.
func overbookedNights(e *kwentra.Error, d reader.Desired) []string {
	var out []string
	seen := map[string]bool{}
	for _, o := range e.Overbooked {
		if o.Date != "" && !seen[o.Date] {
			seen[o.Date] = true
			out = append(out, o.Date)
		}
	}
	if len(out) > 0 {
		return out
	}
	in, err1 := time.Parse("2006-01-02", d.CheckIn)
	end, err2 := time.Parse("2006-01-02", d.CheckOut)
	if err1 != nil || err2 != nil {
		return nil
	}
	for n := in; n.Before(end); n = n.AddDate(0, 0, 1) {
		out = append(out, n.Format("2006-01-02"))
	}
	return out
}
