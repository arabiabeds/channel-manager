// Package admin is the operations team's web interface: a JSON API under
// /api/ and the built single-page app (package web) on every other GET path.
// It is mostly read-only. The only writes are switching a hotel on or off
// (switching off can also close its sale in Juniper, switching on reopens it),
// retrying a reservation and resolving an incident. One password from the
// environment signs a browser in; sessions live in memory. Every POST must
// carry X-CM-Request: 1, which a cross-site form cannot send.
package admin

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"io/fs"
	"log/slog"
	"net/http"
	"strconv"
	"strings"
	"time"

	"github.com/arabiabeds/channel-manager/internal/store"
)

const pageSize = 50

// Store is what the interface reads and writes.
type Store interface {
	AdminOverview(ctx context.Context) (store.AdminOverview, error)
	AdminHotels(ctx context.Context) ([]store.AdminHotel, error)
	AdminHotel(ctx context.Context, id int64) (store.AdminHotelDetail, error)
	SetHotelEnabled(ctx context.Context, id int64, enabled, closeSale bool) error
	AdminReservations(ctx context.Context, f store.ReservationFilter) ([]store.AdminReservation, bool, error)
	AdminReservation(ctx context.Context, bookingCode string, seq int) (store.AdminReservation, error)
	RetryReservation(ctx context.Context, bookingCode string, seq int) error
	AdminIncidents(ctx context.Context, f store.IncidentFilter) ([]store.AdminIncident, bool, error)
	ResolveIncident(ctx context.Context, id int64) error
	AdminEvents(ctx context.Context, f store.EventFilter) ([]store.AdminEvent, bool, error)
	AdminEventTypes(ctx context.Context) ([]string, error)
	AdminEvent(ctx context.Context, source, sha256Hex string) (store.AdminEvent, error)
	AdminStopSaleHotels(ctx context.Context) ([]store.AdminStopSaleHotel, error)
	AdminStopSaleDays(ctx context.Context, hotelID int64, from, to string) ([]store.AdminMap, []store.AdminStopSaleDay, error)
}

// Info is what the interface shows about the running service.
type Info struct {
	Version        string `json:"version"`
	StopSaleWrites bool   `json:"stop_sale_writes"` // false = closures are recorded but not sent to Juniper
	HubEvents      bool   `json:"hub_events"`       // false = /hub/events is off
}

type api struct {
	st   Store
	ses  *sessions
	info Info
	log  *slog.Logger
}

// Handler serves the API on /api/ and the app in ui (the root of the built
// files) on every other path.
func Handler(st Store, password string, ui fs.FS, info Info, log *slog.Logger) http.Handler {
	a := &api{st: st, ses: newSessions(password), info: info, log: log}
	mux := http.NewServeMux()
	mux.HandleFunc("POST /api/login", a.login)
	mux.HandleFunc("POST /api/logout", a.logout)
	mux.HandleFunc("GET /api/session", a.authed(a.session))
	mux.HandleFunc("GET /api/overview", a.authed(a.overview))
	mux.HandleFunc("GET /api/hotels", a.authed(a.hotels))
	mux.HandleFunc("GET /api/hotels/{id}", a.authed(a.hotel))
	mux.HandleFunc("POST /api/hotels/{id}/enabled", a.authed(a.setEnabled))
	mux.HandleFunc("GET /api/reservations", a.authed(a.reservations))
	mux.HandleFunc("GET /api/reservations/{code}/{seq}", a.authed(a.reservation))
	mux.HandleFunc("POST /api/reservations/{code}/{seq}/retry", a.authed(a.retry))
	mux.HandleFunc("GET /api/incidents", a.authed(a.incidents))
	mux.HandleFunc("POST /api/incidents/{id}/resolve", a.authed(a.resolve))
	mux.HandleFunc("GET /api/events", a.authed(a.events))
	mux.HandleFunc("GET /api/events/{source}/{sha}", a.authed(a.event))
	mux.HandleFunc("GET /api/stop-sale", a.authed(a.stopSaleHotels))
	mux.HandleFunc("GET /api/stop-sale/{hotel}", a.authed(a.stopSaleDays))
	mux.HandleFunc("/api/", func(w http.ResponseWriter, _ *http.Request) {
		writeError(w, http.StatusNotFound, "not_found", "no such endpoint")
	})
	spa := spaHandler(ui)
	return securityHeaders(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if !strings.HasPrefix(r.URL.Path, "/api/") {
			spa.ServeHTTP(w, r)
			return
		}
		w.Header().Set("Cache-Control", "no-store")
		if r.Method == http.MethodPost && r.Header.Get("X-CM-Request") != "1" {
			writeError(w, http.StatusForbidden, "csrf", "missing X-CM-Request header")
			return
		}
		mux.ServeHTTP(w, r)
	}))
}

func (a *api) authed(h http.HandlerFunc) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		if !a.ses.valid(sessionToken(r)) {
			writeError(w, http.StatusUnauthorized, "unauthorized", "sign in first")
			return
		}
		h(w, r)
	}
}

func (a *api) login(w http.ResponseWriter, r *http.Request) {
	host := clientHost(r)
	if !a.ses.attempt(host) {
		writeError(w, http.StatusTooManyRequests, "rate_limited", "too many failed sign-ins; wait 15 minutes")
		return
	}
	var body struct {
		Password string `json:"password"`
	}
	if !readJSON(w, r, &body) {
		return
	}
	if !a.ses.passwordOK(body.Password) {
		a.log.Warn("admin sign-in failed", "remote", host)
		writeError(w, http.StatusUnauthorized, "wrong_password", "wrong password")
		return
	}
	tok, err := a.ses.create()
	if err != nil {
		a.fail(w, "create session", err)
		return
	}
	a.ses.forgive(host)
	setSessionCookie(w, r, tok, int(sessionTTL/time.Second))
	a.log.Info("admin signed in", "remote", host)
	writeJSON(w, a.info)
}

func (a *api) logout(w http.ResponseWriter, r *http.Request) {
	a.ses.drop(sessionToken(r))
	setSessionCookie(w, r, "", -1)
	w.WriteHeader(http.StatusNoContent)
}

func (a *api) session(w http.ResponseWriter, _ *http.Request) { writeJSON(w, a.info) }

func (a *api) overview(w http.ResponseWriter, r *http.Request) {
	o, err := a.st.AdminOverview(r.Context())
	if err != nil {
		a.fail(w, "overview", err)
		return
	}
	high, _, err := a.st.AdminIncidents(r.Context(), store.IncidentFilter{Priority: "high", Limit: 20})
	if err != nil {
		a.fail(w, "overview", err)
		return
	}
	writeJSON(w, struct {
		store.AdminOverview
		HighIncidents []store.AdminIncident `json:"high_incidents"`
		Info
	}{o, high, a.info})
}

func (a *api) hotels(w http.ResponseWriter, r *http.Request) {
	hs, err := a.st.AdminHotels(r.Context())
	if err != nil {
		a.fail(w, "hotels", err)
		return
	}
	writeJSON(w, map[string]any{"items": hs})
}

func (a *api) hotel(w http.ResponseWriter, r *http.Request) {
	id, ok := pathID(w, r, "id")
	if !ok {
		return
	}
	h, err := a.st.AdminHotel(r.Context(), id)
	if err != nil {
		a.storeError(w, "hotel", err)
		return
	}
	res, _, err := a.st.AdminReservations(r.Context(), store.ReservationFilter{HotelID: id, Limit: 20})
	if err != nil {
		a.fail(w, "hotel", err)
		return
	}
	inc, _, err := a.st.AdminIncidents(r.Context(), store.IncidentFilter{HotelID: id, Limit: pageSize})
	if err != nil {
		a.fail(w, "hotel", err)
		return
	}
	writeJSON(w, struct {
		store.AdminHotelDetail
		Reservations  []store.AdminReservation `json:"reservations"`
		OpenIncidents []store.AdminIncident    `json:"incidents"`
	}{h, res, inc})
}

// exactObject reads one JSON object and nothing after it, and returns the raw
// text of each field's value. A repeated field name is an error.
func exactObject(r io.Reader) (map[string]string, error) {
	dec := json.NewDecoder(r)
	if t, err := dec.Token(); err != nil || t != json.Delim('{') {
		return nil, errors.New("not a JSON object")
	}
	fields := map[string]string{}
	for dec.More() {
		t, err := dec.Token()
		if err != nil {
			return nil, err
		}
		name, _ := t.(string)
		var v json.RawMessage
		if err := dec.Decode(&v); err != nil {
			return nil, err
		}
		if _, dup := fields[name]; dup {
			return nil, errors.New("repeated field")
		}
		fields[name] = string(v)
	}
	if _, err := dec.Token(); err != nil {
		return nil, err
	}
	if _, err := dec.Token(); err != io.EOF {
		return nil, errors.New("data after the object")
	}
	return fields, nil
}

func (a *api) setEnabled(w http.ResponseWriter, r *http.Request) {
	id, ok := pathID(w, r, "id")
	if !ok {
		return
	}
	// Exactly {"enabled":true} or {"enabled":false,"close_sale":<bool>}: the
	// fields are read one by one, because encoding/json would accept other
	// spellings of a name, a repeated name and data after the object.
	fields, err := exactObject(http.MaxBytesReader(w, r.Body, maxPostedBody))
	if err != nil {
		writeError(w, http.StatusBadRequest, "validation", "the request body is not valid JSON")
		return
	}
	enabled, closeSale := fields["enabled"], fields["close_sale"]
	delete(fields, "enabled")
	delete(fields, "close_sale")
	switch {
	case len(fields) > 0:
		writeError(w, http.StatusBadRequest, "validation", "the request body has an unknown field")
		return
	case enabled != "true" && enabled != "false":
		writeError(w, http.StatusBadRequest, "validation", "enabled is required and must be true or false")
		return
	case enabled == "true" && closeSale != "":
		writeError(w, http.StatusBadRequest, "validation", "close_sale is only allowed when switching off")
		return
	case enabled == "false" && closeSale != "true" && closeSale != "false":
		writeError(w, http.StatusBadRequest, "validation", "close_sale is required when switching off and must be true or false")
		return
	}
	if err := a.st.SetHotelEnabled(r.Context(), id, enabled == "true", closeSale == "true"); err != nil {
		a.storeError(w, "set hotel enabled", err)
		return
	}
	a.log.Info("admin switched hotel", "hotel_id", id, "enabled", enabled == "true", "close_sale", closeSale == "true", "remote", clientHost(r))
	a.hotel(w, r)
}

func (a *api) reservations(w http.ResponseWriter, r *http.Request) {
	q := r.URL.Query()
	f := store.ReservationFilter{State: q.Get("state"), Code: strings.TrimSpace(q.Get("q")), Limit: pageSize}
	switch f.State {
	case "", "sent", "waiting", "blocked", "cancelled":
	default:
		writeError(w, http.StatusBadRequest, "validation", "unknown state")
		return
	}
	var ok bool
	if f.HotelID, ok = queryID(w, q.Get("hotel")); !ok {
		return
	}
	if f.Offset, ok = queryOffset(w, q.Get("page")); !ok {
		return
	}
	items, more, err := a.st.AdminReservations(r.Context(), f)
	if err != nil {
		a.fail(w, "reservations", err)
		return
	}
	writeJSON(w, map[string]any{"items": items, "has_more": more})
}

func reservationKey(w http.ResponseWriter, r *http.Request) (string, int, bool) {
	seq, err := strconv.Atoi(r.PathValue("seq"))
	if err != nil || seq <= 0 {
		writeError(w, http.StatusNotFound, "not_found", "no such reservation")
		return "", 0, false
	}
	return r.PathValue("code"), seq, true
}

func (a *api) reservation(w http.ResponseWriter, r *http.Request) {
	code, seq, ok := reservationKey(w, r)
	if !ok {
		return
	}
	res, err := a.st.AdminReservation(r.Context(), code, seq)
	if err != nil {
		a.storeError(w, "reservation", err)
		return
	}
	inc, _, err := a.st.AdminIncidents(r.Context(), store.IncidentFilter{AnyStatus: true, BookingCode: code, Seq: seq, Limit: 20})
	if err != nil {
		a.fail(w, "reservation", err)
		return
	}
	writeJSON(w, struct {
		store.AdminReservation
		Incidents []store.AdminIncident `json:"incidents"`
	}{res, inc})
}

func (a *api) retry(w http.ResponseWriter, r *http.Request) {
	code, seq, ok := reservationKey(w, r)
	if !ok {
		return
	}
	if err := a.st.RetryReservation(r.Context(), code, seq); err != nil {
		a.storeError(w, "retry reservation", err)
		return
	}
	a.log.Info("admin retried reservation", "booking_code", code, "seq", seq, "remote", clientHost(r))
	a.reservation(w, r)
}

func (a *api) incidents(w http.ResponseWriter, r *http.Request) {
	q := r.URL.Query()
	f := store.IncidentFilter{Priority: q.Get("priority"), Limit: pageSize}
	switch q.Get("status") {
	case "", "open":
	case "resolved":
		f.Resolved = true
	default:
		writeError(w, http.StatusBadRequest, "validation", "unknown status")
		return
	}
	if f.Priority != "" && f.Priority != "high" && f.Priority != "normal" {
		writeError(w, http.StatusBadRequest, "validation", "unknown priority")
		return
	}
	var ok bool
	if f.HotelID, ok = queryID(w, q.Get("hotel")); !ok {
		return
	}
	if f.Offset, ok = queryOffset(w, q.Get("page")); !ok {
		return
	}
	items, more, err := a.st.AdminIncidents(r.Context(), f)
	if err != nil {
		a.fail(w, "incidents", err)
		return
	}
	writeJSON(w, map[string]any{"items": items, "has_more": more})
}

func (a *api) resolve(w http.ResponseWriter, r *http.Request) {
	id, ok := pathID(w, r, "id")
	if !ok {
		return
	}
	if err := a.st.ResolveIncident(r.Context(), id); err != nil {
		a.storeError(w, "resolve incident", err)
		return
	}
	a.log.Info("admin resolved incident", "incident_id", id, "remote", clientHost(r))
	w.WriteHeader(http.StatusNoContent)
}

func (a *api) events(w http.ResponseWriter, r *http.Request) {
	q := r.URL.Query()
	f := store.EventFilter{Applied: q.Get("applied"), DataType: q.Get("type"), Limit: pageSize}
	if f.Applied != "" && f.Applied != "yes" && f.Applied != "no" {
		writeError(w, http.StatusBadRequest, "validation", "applied must be yes or no")
		return
	}
	var ok bool
	if f.HotelID, ok = queryID(w, q.Get("hotel")); !ok {
		return
	}
	if f.Offset, ok = queryOffset(w, q.Get("page")); !ok {
		return
	}
	items, more, err := a.st.AdminEvents(r.Context(), f)
	if err != nil {
		a.fail(w, "events", err)
		return
	}
	types, err := a.st.AdminEventTypes(r.Context())
	if err != nil {
		a.fail(w, "events", err)
		return
	}
	writeJSON(w, map[string]any{"items": items, "has_more": more, "data_types": types})
}

func (a *api) event(w http.ResponseWriter, r *http.Request) {
	ev, err := a.st.AdminEvent(r.Context(), r.PathValue("source"), r.PathValue("sha"))
	if err != nil {
		a.storeError(w, "event", err)
		return
	}
	writeJSON(w, ev)
}

func (a *api) stopSaleHotels(w http.ResponseWriter, r *http.Request) {
	hs, err := a.st.AdminStopSaleHotels(r.Context())
	if err != nil {
		a.fail(w, "stop sale hotels", err)
		return
	}
	writeJSON(w, map[string]any{"items": hs, "stop_sale_writes": a.info.StopSaleWrites})
}

// stopSaleDays returns a room by night grid: ?from=YYYY-MM-DD (default
// today, UTC) and ?days= (default 28, at most 92).
func (a *api) stopSaleDays(w http.ResponseWriter, r *http.Request) {
	id, ok := pathID(w, r, "hotel")
	if !ok {
		return
	}
	from := time.Now().UTC().Truncate(24 * time.Hour)
	if s := r.URL.Query().Get("from"); s != "" {
		t, err := time.Parse(time.DateOnly, s)
		if err != nil {
			writeError(w, http.StatusBadRequest, "validation", "from must be YYYY-MM-DD")
			return
		}
		from = t
	}
	days := 28
	if s := r.URL.Query().Get("days"); s != "" {
		n, err := strconv.Atoi(s)
		if err != nil || n < 1 || n > 92 {
			writeError(w, http.StatusBadRequest, "validation", "days must be 1 to 92")
			return
		}
		days = n
	}
	h, err := a.st.AdminHotel(r.Context(), id)
	if err != nil {
		a.storeError(w, "stop sale days", err)
		return
	}
	to := from.AddDate(0, 0, days-1)
	rooms, cells, err := a.st.AdminStopSaleDays(r.Context(), id, from.Format(time.DateOnly), to.Format(time.DateOnly))
	if err != nil {
		a.fail(w, "stop sale days", err)
		return
	}
	writeJSON(w, map[string]any{
		"hotel_id": h.ID, "hotel_name": h.Name, "from": from.Format(time.DateOnly), "to": to.Format(time.DateOnly),
		"rooms": rooms, "days": cells, "sale_closed": h.SaleClosed, "stop_sale_writes": a.info.StopSaleWrites,
	})
}

// storeError maps the store's sentinel errors to readable answers.
func (a *api) storeError(w http.ResponseWriter, what string, err error) {
	switch {
	case errors.Is(err, store.ErrNotFound):
		writeError(w, http.StatusNotFound, "not_found", "not found")
	case errors.Is(err, store.ErrNoCredentials):
		writeError(w, http.StatusConflict, "no_credentials",
			"the hotel has no credentials; store them with the set-credentials command first")
	case errors.Is(err, store.ErrNothingToRetry):
		writeError(w, http.StatusConflict, "nothing_to_retry", "the reservation already matches the booking; there is nothing to send")
	case errors.Is(err, store.ErrNotOpen):
		writeError(w, http.StatusConflict, "not_open", "the incident is already resolved")
	default:
		a.fail(w, what, err)
	}
}

func (a *api) fail(w http.ResponseWriter, what string, err error) {
	a.log.Error("admin "+what, "error", err)
	writeError(w, http.StatusInternalServerError, "internal", "the server could not answer; see the service log")
}

func pathID(w http.ResponseWriter, r *http.Request, name string) (int64, bool) {
	id, err := strconv.ParseInt(r.PathValue(name), 10, 64)
	if err != nil || id <= 0 {
		writeError(w, http.StatusNotFound, "not_found", "not found")
		return 0, false
	}
	return id, true
}

// queryID parses an optional id filter; "" is 0 (no filter).
func queryID(w http.ResponseWriter, s string) (int64, bool) {
	if s == "" {
		return 0, true
	}
	id, err := strconv.ParseInt(s, 10, 64)
	if err != nil || id <= 0 {
		writeError(w, http.StatusBadRequest, "validation", "bad id")
		return 0, false
	}
	return id, true
}

// queryOffset turns ?page= (from 1) into a row offset.
func queryOffset(w http.ResponseWriter, s string) (int, bool) {
	if s == "" {
		return 0, true
	}
	p, err := strconv.Atoi(s)
	if err != nil || p < 1 || p > 10000 {
		writeError(w, http.StatusBadRequest, "validation", "bad page")
		return 0, false
	}
	return (p - 1) * pageSize, true
}

func readJSON(w http.ResponseWriter, r *http.Request, v any) bool {
	if err := json.NewDecoder(http.MaxBytesReader(w, r.Body, maxPostedBody)).Decode(v); err != nil {
		writeError(w, http.StatusBadRequest, "validation", "the request body is not valid JSON")
		return false
	}
	return true
}

func writeJSON(w http.ResponseWriter, v any) {
	w.Header().Set("Content-Type", "application/json")
	_ = json.NewEncoder(w).Encode(v)
}

func writeError(w http.ResponseWriter, status int, code, message string) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(status)
	_ = json.NewEncoder(w).Encode(map[string]any{"error": map[string]string{"code": code, "message": message}})
}
