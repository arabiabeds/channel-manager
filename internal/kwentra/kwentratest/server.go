// Package kwentratest is an in-memory Kwentra for consumers' tests: an
// httptest.Server that emulates the endpoints of package kwentra (token with
// rotating refresh, tenant check, channels, room types, profiles, reservation
// create/get/find/replace/cancel) with the documented error bodies.
//
// A test of package kwentra itself must be an external test package
// (kwentra_test), since this package imports kwentra.
package kwentratest

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/arabiabeds/channel-manager/internal/kwentra"
)

// The fixed account of the fake.
const (
	TenantID  int64 = 1478
	Username        = "ota_integration"
	Password        = "test-password"
	ChannelID int64 = 7
)

const invalidToken = `{"detail":"Token is invalid or expired","code":"token_not_valid"}`

// MemTokens is a TokenStore in memory. The zero value is an empty store.
type MemTokens struct {
	mu sync.Mutex
	t  kwentra.Tokens
}

func (m *MemTokens) Load(context.Context) (kwentra.Tokens, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	return m.t, nil
}

func (m *MemTokens) Replace(_ context.Context, fn func(kwentra.Tokens) (kwentra.Tokens, error)) (kwentra.Tokens, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	t, err := fn(m.t)
	if err != nil {
		return kwentra.Tokens{}, err
	}
	m.t = t
	return t, nil
}

// Set stores a pair, e.g. a stale one to provoke a refresh.
func (m *MemTokens) Set(t kwentra.Tokens) {
	m.mu.Lock()
	m.t = t
	m.mu.Unlock()
}

// Reservation is a stored reservation.
type Reservation struct {
	ID                 int64
	ConfirmationNumber string
	VoucherNo          string
	Channel            int64
	State              string
	UpdatedOn          string
	CancelReason       string
	Request            json.RawMessage // the last create/replace body as sent
}

type hook struct {
	method, suffix string
	status         int
	body           string
	drop           bool
}

// Server is the fake. It is safe for concurrent use.
type Server struct {
	*httptest.Server

	mu                sync.Mutex
	access, refresh   string
	seq               int
	logins, refreshes int
	nextID            int64
	resv              map[int64]*Reservation
	order             []int64
	profiles          []map[string]any
	hooks             []hook
}

// New starts a Server; Close it when done.
func New() *Server {
	s := &Server{nextID: 15646, resv: map[int64]*Reservation{}}
	s.Server = httptest.NewServer(http.HandlerFunc(s.serve))
	return s
}

// Config is a kwentra.Config for this server and the given token store.
func (s *Server) Config(tokens kwentra.TokenStore) kwentra.Config {
	return kwentra.Config{BaseURL: s.URL, TenantID: TenantID, Username: Username, Password: Password,
		Tokens: tokens, HTTPClient: s.Client()}
}

// ExpireAccess makes the current access token invalid (a 401 on the next call).
func (s *Server) ExpireAccess() {
	s.mu.Lock()
	s.seq++
	s.access = fmt.Sprintf("expired-%d", s.seq)
	s.mu.Unlock()
}

// Logins and Refreshes count the successful token-endpoint calls.
func (s *Server) Logins() int    { s.mu.Lock(); defer s.mu.Unlock(); return s.logins }
func (s *Server) Refreshes() int { s.mu.Lock(); defer s.mu.Unlock(); return s.refreshes }

// FailNext answers the next request whose method matches and whose path ends
// with pathSuffix with this status and body, without processing it.
func (s *Server) FailNext(method, pathSuffix string, status int, body string) {
	s.mu.Lock()
	s.hooks = append(s.hooks, hook{method: method, suffix: pathSuffix, status: status, body: body})
	s.mu.Unlock()
}

// DropNext processes the next matching request normally, then closes the
// connection without answering: the client sees a transport error after the
// request took effect.
func (s *Server) DropNext(method, pathSuffix string) {
	s.mu.Lock()
	s.hooks = append(s.hooks, hook{method: method, suffix: pathSuffix, drop: true})
	s.mu.Unlock()
}

// Reservations returns the stored reservations in creation order.
func (s *Server) Reservations() []Reservation {
	s.mu.Lock()
	defer s.mu.Unlock()
	out := make([]Reservation, 0, len(s.order))
	for _, id := range s.order {
		out = append(out, *s.resv[id])
	}
	return out
}

// Reservation returns one stored reservation.
func (s *Server) Reservation(id int64) (Reservation, bool) {
	s.mu.Lock()
	defer s.mu.Unlock()
	r, ok := s.resv[id]
	if !ok {
		return Reservation{}, false
	}
	return *r, true
}

// SetState changes a stored reservation's state (e.g. "Checked In").
func (s *Server) SetState(id int64, state string) {
	s.mu.Lock()
	if r, ok := s.resv[id]; ok {
		r.State = state
	}
	s.mu.Unlock()
}

// Profiles returns the profile bodies as created.
func (s *Server) Profiles() []map[string]any {
	s.mu.Lock()
	defer s.mu.Unlock()
	return append([]map[string]any(nil), s.profiles...)
}

func (s *Server) serve(w http.ResponseWriter, r *http.Request) {
	s.mu.Lock()
	defer s.mu.Unlock()
	for i, h := range s.hooks {
		if h.method == r.Method && strings.HasSuffix(r.URL.Path, h.suffix) {
			s.hooks = append(s.hooks[:i], s.hooks[i+1:]...)
			if h.drop {
				s.handle(httptest.NewRecorder(), r)
				if conn, _, err := w.(http.Hijacker).Hijack(); err == nil {
					conn.Close()
				}
				return
			}
			reply(w, h.status, h.body)
			return
		}
	}
	s.handle(w, r)
}

func reply(w http.ResponseWriter, status int, body string) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(status)
	io.WriteString(w, body)
}

func replyJSON(w http.ResponseWriter, status int, v any) {
	b, _ := json.Marshal(v)
	reply(w, status, string(b))
}

func bad(w http.ResponseWriter, field, msg string) {
	replyJSON(w, 400, map[string][]string{field: {msg}})
}

func (s *Server) issue() (string, string) {
	s.seq++
	s.access, s.refresh = fmt.Sprintf("access-%d", s.seq), fmt.Sprintf("refresh-%d", s.seq)
	return s.access, s.refresh
}

func (s *Server) handle(w http.ResponseWriter, r *http.Request) {
	q := r.URL.Query()
	if q.Get("tenant_id") != strconv.FormatInt(TenantID, 10) {
		http.Redirect(w, r, "/accounts/login/", http.StatusFound)
		return
	}
	var body map[string]any
	if r.Body != nil {
		if b, _ := io.ReadAll(r.Body); len(b) > 0 {
			if err := json.Unmarshal(b, &body); err != nil {
				bad(w, "error", "Invalid JSON.")
				return
			}
			if body != nil {
				body["__raw"] = string(b)
			}
		}
	}
	path := r.URL.Path
	switch {
	case r.Method == "POST" && path == "/api/token/":
		if body["username"] != Username || body["password"] != Password {
			reply(w, 401, `{"detail":"No active account found with the given credentials"}`)
			return
		}
		s.logins++
		a, rf := s.issue()
		replyJSON(w, 200, map[string]string{"access": a, "refresh": rf})
		return
	case r.Method == "POST" && path == "/api/token/refresh/":
		if s.refresh == "" || body["refresh"] != s.refresh {
			reply(w, 401, invalidToken)
			return
		}
		s.refreshes++
		a, rf := s.issue()
		replyJSON(w, 200, map[string]string{"access": a, "refresh": rf})
		return
	}
	if s.access == "" || r.Header.Get("Authorization") != "Bearer "+s.access {
		reply(w, 401, invalidToken)
		return
	}
	const rp = "/api/reservation/individualreservation/"
	switch {
	case r.Method == "GET" && path == "/api/core/channelprofile/":
		pageOf(w, r, "channel_profiles", []any{
			map[string]any{"id": 1, "name": "Walk-in"}, map[string]any{"id": ChannelID, "name": "Your OTA"}})
	case r.Method == "GET" && path == "/api/reservation/roomtype/":
		pageOf(w, r, "room_types", []any{map[string]any{
			"id": 3, "code": "DBL", "room_type": "Double", "description": "Double room, garden view",
			"roomtypeoccupancy_set": []any{
				map[string]any{"id": 11, "number_of_adults": 1, "number_of_children": 0},
				map[string]any{"id": 12, "number_of_adults": 2, "number_of_children": 0},
				map[string]any{"id": 13, "number_of_adults": 2, "number_of_children": 1}}}})
	case r.Method == "POST" && path == "/api/core/individualprofile/v3/":
		s.createProfile(w, body)
	case r.Method == "POST" && path == rp+"v2/":
		s.createReservation(w, body)
	case r.Method == "GET" && path == rp+"v2/":
		var found []any
		for _, id := range s.order {
			x := s.resv[id]
			if strconv.FormatInt(x.Channel, 10) == q.Get("filter{channel}") && x.VoucherNo == q.Get("filter{voucher_no}") {
				found = append(found, s.render(x, true))
			}
		}
		pageOf(w, r, "reservations", found)
	case strings.HasPrefix(path, rp+"v2/") && strings.Count(path, "/") == 6:
		s.byID(w, r, body, rp, path)
	case r.Method == "PATCH" && strings.HasPrefix(path, rp) && strings.HasSuffix(path, "/change_state/"):
		s.cancel(w, body, strings.TrimSuffix(strings.TrimPrefix(path, rp), "/change_state/"))
	default:
		reply(w, 404, `{"detail":"Not found."}`)
	}
}

// pageOf pages items by page/page_size like Kwentra's list endpoints.
func pageOf(w http.ResponseWriter, r *http.Request, key string, items []any) {
	page, _ := strconv.Atoi(r.URL.Query().Get("page"))
	size, _ := strconv.Atoi(r.URL.Query().Get("page_size"))
	if page < 1 {
		page = 1
	}
	if size < 1 {
		size = 20
	}
	lo, hi := (page-1)*size, page*size
	if lo > len(items) {
		lo = len(items)
	}
	if hi > len(items) {
		hi = len(items)
	}
	page1 := append([]any{}, items[lo:hi]...)
	var next any
	if hi < len(items) {
		u := *r.URL
		v := u.Query()
		v.Set("page", strconv.Itoa(page+1))
		next = "http://" + r.Host + u.Path + "?" + v.Encode()
	}
	replyJSON(w, 200, map[string]any{"count": len(items), "next": next, "previous": nil,
		"results": map[string]any{key: page1}})
}

func (s *Server) createProfile(w http.ResponseWriter, b map[string]any) {
	if str(b["first_name"]) == "" {
		bad(w, "first_name", "This field is required.")
		return
	}
	if str(b["last_name"]) == "" {
		bad(w, "last_name", "This field is required.")
		return
	}
	if tel, dob := str(b["telephone"]), str(b["date_of_birth"]); tel != "" && dob != "" {
		for _, p := range s.profiles {
			if str(p["telephone"]) == tel && str(p["date_of_birth"]) == dob {
				bad(w, "non_field_errors", "The fields telephone, date_of_birth must make a unique set.")
				return
			}
		}
	}
	delete(b, "__raw")
	s.profiles = append(s.profiles, b)
	replyJSON(w, 201, map[string]any{"individual_profile": map[string]any{"id": 8811 + len(s.profiles)}})
}

func (s *Server) stamp() string {
	s.seq++
	return time.Date(2026, 11, 23, 11, 42, 7, 512339000, time.FixedZone("", 4*3600)).
		Add(time.Duration(s.seq) * time.Second).Format("2006-01-02T15:04:05.000000-07:00")
}

func (s *Server) createReservation(w http.ResponseWriter, b map[string]any) {
	nights, _ := b["room_nights"].([]any)
	if len(nights) == 0 {
		bad(w, "room_nights", "This field is required.")
		return
	}
	ch := int64(num(b["channel"]))
	v := str(b["voucher_no"])
	if v != "" {
		for _, id := range s.order {
			if x := s.resv[id]; x.Channel == ch && x.VoucherNo == v {
				bad(w, "voucher_no", fmt.Sprintf("%s is already taken for reservation [%d], Are you sure you want to proceed?", v, id))
				return
			}
		}
	}
	id := s.nextID
	s.nextID++
	x := &Reservation{ID: id, ConfirmationNumber: fmt.Sprintf("NOOR-i-%09d", id), VoucherNo: v, Channel: ch,
		State: kwentra.StateExpected, UpdatedOn: s.stamp(), Request: rawOf(b)}
	s.resv[id] = x
	s.order = append(s.order, id)
	replyJSON(w, 200, s.render(x, false))
}

func (s *Server) byID(w http.ResponseWriter, r *http.Request, b map[string]any, rp, path string) {
	id, _ := strconv.ParseInt(strings.TrimSuffix(strings.TrimPrefix(path, rp+"v2/"), "/"), 10, 64)
	x, ok := s.resv[id]
	if !ok {
		reply(w, 404, `{"detail":"Not found."}`)
		return
	}
	switch r.Method {
	case "GET":
		replyJSON(w, 200, map[string]any{"reservation": s.render(x, true)})
	case "PUT":
		if _, ok := b["other_names"]; !ok {
			bad(w, "other_names", "This field is required.")
			return
		}
		if str(b["updated_on"]) != x.UpdatedOn {
			bad(w, "error", "Changes have been applied to the reservation that could cause conflict with your changes. Please refresh your screen before applying any changes")
			return
		}
		x.Request, x.UpdatedOn = rawOf(b), s.stamp()
		x.VoucherNo, x.Channel = str(b["voucher_no"]), int64(num(b["channel"]))
		replyJSON(w, 200, s.render(x, false))
	default:
		reply(w, 405, `{"detail":"Method not allowed."}`)
	}
}

func (s *Server) cancel(w http.ResponseWriter, b map[string]any, idStr string) {
	id, _ := strconv.ParseInt(idStr, 10, 64)
	x, ok := s.resv[id]
	if !ok {
		reply(w, 404, `{"detail":"Not found."}`)
		return
	}
	switch {
	case str(b["state"]) != "Canceled":
		bad(w, "state", "Invalid state.")
	case strings.TrimSpace(str(b["reason"])) == "":
		bad(w, "reason", "Transition from Expected to Canceled requires a reason")
	case x.State != kwentra.StateExpected:
		bad(w, "error", "Can't transition reservation with state "+x.State+" to canceled")
	default:
		x.State, x.CancelReason = kwentra.StateCanceled, str(b["reason"])
		x.UpdatedOn = s.stamp()
		replyJSON(w, 200, s.render(x, true))
	}
}

// render shapes a stored reservation like Kwentra: the request's fields plus
// id, confirmation_number, updated_on and one priced room_nights entry per night.
func (s *Server) render(x *Reservation, withState bool) map[string]any {
	var req map[string]any
	json.Unmarshal(x.Request, &req)
	out := map[string]any{"id": x.ID, "confirmation_number": x.ConfirmationNumber, "updated_on": x.UpdatedOn}
	for _, k := range []string{"arrival_date", "departure_date", "channel", "voucher_no"} {
		out[k] = req[k]
	}
	var nights []any
	ranges, _ := req["room_nights"].([]any)
	for _, rr := range ranges {
		m, _ := rr.(map[string]any)
		from, e1 := time.Parse("2006-01-02", str(m["from_date"]))
		to, e2 := time.Parse("2006-01-02", str(m["to_date"]))
		if e1 != nil || e2 != nil {
			continue
		}
		amount := any(100.0)
		if m["manual_rate"] == true {
			amount = m["rate_amount"]
		}
		for d := from; !d.After(to) && len(nights) < 400; d = d.AddDate(0, 0, 1) {
			nights = append(nights, map[string]any{"date": d.Format("2006-01-02"), "room_type": m["room_type"],
				"rate_amount": amount, "number_of_adults": m["number_of_adults"], "number_of_children": m["number_of_children"]})
		}
	}
	out["room_nights"] = nights
	if withState {
		out["state"] = map[string]any{"name": x.State}
	}
	return out
}

func rawOf(b map[string]any) json.RawMessage {
	raw := str(b["__raw"])
	return json.RawMessage(raw)
}

func str(v any) string {
	if s, ok := v.(string); ok {
		return s
	}
	return ""
}

func num(v any) int {
	if f, ok := v.(float64); ok {
		return int(f)
	}
	return 0
}
