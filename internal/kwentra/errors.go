package kwentra

import (
	"encoding/json"
	"errors"
	"fmt"
	"regexp"
	"sort"
	"strconv"
	"strings"
)

// Kind classifies an Error. Kwentra has no error codes: the 400 kinds come
// from matching its English sentences (see messageRules).
type Kind int

const (
	KindInvalid          Kind = iota + 1 // local validation, nothing was sent
	KindRejected                         // any 400 (or other 4xx) not recognised below
	KindOverbooking                      // no room left for the dates
	KindVoucherTaken                     // voucher_no already used on the channel
	KindConflict                         // updated_on is stale: read again, re-apply, resend once
	KindRateNotLinked                    // the rate is not linked to the channel
	KindRateNotCovering                  // the rate does not cover every night
	KindOccupancy                        // the room type does not take this occupancy
	KindPastDate                         // arrival before the hotel's audit date
	KindStateNotAllowed                  // the reservation's state forbids the change
	KindBalance                          // a billing window has a balance
	KindManualRateDenied                 // the user may not set a manual rate
	KindDuplicateProfile                 // telephone + date_of_birth already used
	KindAuth                             // credentials or tokens refused
	KindPasswordExpired                  // 403 on the token endpoint
	KindForbidden                        // 403: the user lacks a permission
	KindNetworkBlocked                   // 403: our IP is not allowed
	KindWrongTenant                      // 3xx: tenant_id is not a hotel of this user
	KindNotFound                         // 404
	KindUnavailable                      // transient; for a write nothing was done (429, or any failure of a read)
	KindAmbiguous                        // a write was sent and its outcome is unknown
)

var kindNames = map[Kind]string{
	KindInvalid: "invalid", KindRejected: "rejected", KindOverbooking: "overbooking",
	KindVoucherTaken: "voucher taken", KindConflict: "conflict", KindRateNotLinked: "rate not linked",
	KindRateNotCovering: "rate not covering", KindOccupancy: "occupancy", KindPastDate: "past date",
	KindStateNotAllowed: "state not allowed", KindBalance: "balance", KindManualRateDenied: "manual rate denied",
	KindDuplicateProfile: "duplicate profile", KindAuth: "auth", KindPasswordExpired: "password expired",
	KindForbidden: "forbidden", KindNetworkBlocked: "network blocked", KindWrongTenant: "wrong tenant",
	KindNotFound: "not found", KindUnavailable: "unavailable", KindAmbiguous: "ambiguous",
}

func (k Kind) String() string {
	if s, ok := kindNames[k]; ok {
		return s
	}
	return "Kind(" + strconv.Itoa(int(k)) + ")"
}

// OverbookedNight is one entry of a 400 "overbooking" list.
type OverbookedNight struct {
	Date     string
	RoomType int64
	By       int
}

// Error is every error of this package except configuration mistakes and
// store failures. It never contains a password or a token.
type Error struct {
	Kind    Kind
	Status  int                 // HTTP status, 0 when none was received
	Message string              // first server message, or a local description
	Fields  map[string][]string // the 400 body: field (or "error") -> messages
	// ExistingID is, for KindVoucherTaken, the reservation id the server names.
	ExistingID int64
	// Overbooked is, for KindOverbooking, the nights of the "overbooking" list when the body has one.
	Overbooked []OverbookedNight

	cause error
}

func (e *Error) Error() string {
	s := "kwentra: " + e.Kind.String()
	if e.Status != 0 {
		s += " (HTTP " + strconv.Itoa(e.Status) + ")"
	}
	if e.Message != "" {
		s += ": " + e.Message
	}
	return s
}

func (e *Error) Unwrap() error { return e.cause }

// The three outcomes a caller acts on; every Error matches at most one of them
// with errors.Is.
var (
	// ErrRejected: Kwentra refused the request; sending it again will not help.
	ErrRejected = errors.New("kwentra: rejected")
	// ErrAmbiguous: the outcome of a write is unknown; look it up before resending.
	ErrAmbiguous = errors.New("kwentra: result ambiguous")
	// ErrUnavailable: Kwentra was not reached or failed before the request took effect; safe to retry.
	ErrUnavailable = errors.New("kwentra: unavailable")
)

// Is maps a Kind to ErrRejected, ErrAmbiguous or ErrUnavailable.
func (e *Error) Is(target error) bool {
	switch e.Kind {
	case KindAmbiguous:
		return target == ErrAmbiguous
	case KindUnavailable:
		return target == ErrUnavailable
	case KindAuth, KindPasswordExpired, KindForbidden, KindNetworkBlocked, KindWrongTenant:
		return false
	}
	return target == ErrRejected
}

// messageRules is the one place that maps Kwentra's documented 400 sentences
// (Integration Guide, "Errors") to a Kind. Each substring is lower case and
// avoids apostrophes (the guide mixes ' and a typographic one). First rule
// with a match in any message wins. Brittle by nature: reword on the
// server and a message falls back to KindRejected.
var messageRules = []struct {
	sub  string
	kind Kind
}{
	{"to avoid overbooking", KindOverbooking},
	{"is already taken for reservation", KindVoucherTaken},
	{"is not covered by the selected rate", KindRateNotLinked},
	{"cover the reservation nights", KindRateNotCovering},
	{"match the reservation occupancy", KindOccupancy},
	{"room_nights should be equal", KindRejected},
	{"should not intersect", KindRejected},
	{"enter the children ages", KindRejected},
	{"before audit date", KindPastDate},
	{"changes have been applied to the reservation", KindConflict},
	{"requires a reason", KindRejected},
	{"transition reservation with state", KindStateNotAllowed},
	{"billing windows have balance", KindBalance},
	{"must make a unique set", KindDuplicateProfile},
	{"permission to set a manual rate", KindManualRateDenied},
}

const (
	maxRawMessage  = 2048
	networkBlocked = "access from this network is not permitted"
)

var takenID = regexp.MustCompile(`for reservation \[(\d+)\]`)

// priorityKeys come first when picking "the first message".
var priorityKeys = []string{"detail", "error", "message"}

// parseBody reads an error body leniently: values may be strings, lists or
// nested objects. msgs is every string found, first message first.
func parseBody(body []byte) (fields map[string][]string, msgs []string, overbooked []OverbookedNight) {
	var v any
	if err := json.Unmarshal(body, &v); err != nil {
		return nil, nil, nil
	}
	obj, ok := v.(map[string]any)
	if !ok {
		if m := collect(v, nil); len(m) > 0 {
			return map[string][]string{"error": m}, m, nil
		}
		return nil, nil, nil
	}
	keys := make([]string, 0, len(obj))
	for k := range obj {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	ordered := append([]string(nil), priorityKeys...)
	for _, k := range keys {
		if k != "detail" && k != "error" && k != "message" {
			ordered = append(ordered, k)
		}
	}
	fields = map[string][]string{}
	for _, k := range ordered {
		val, ok := obj[k]
		if !ok || k == "overbooking" {
			continue
		}
		if m := collect(val, nil); len(m) > 0 {
			fields[k] = m
			msgs = append(msgs, m...)
		}
	}
	return fields, msgs, findOverbooking(v)
}

// collect gathers every string below v, skipping "overbooking" lists.
func collect(v any, out []string) []string {
	switch t := v.(type) {
	case string:
		if s := strings.TrimSpace(t); s != "" {
			out = append(out, s)
		}
	case []any:
		for _, e := range t {
			out = collect(e, out)
		}
	case map[string]any:
		keys := make([]string, 0, len(t))
		for k := range t {
			if k != "overbooking" {
				keys = append(keys, k)
			}
		}
		sort.Strings(keys)
		for _, k := range keys {
			out = collect(t[k], out)
		}
	}
	return out
}

// findOverbooking finds an "overbooking" list at any depth. The guide gives
// only the keys date, room_type and overbooking_by; every one is optional.
func findOverbooking(v any) []OverbookedNight {
	switch t := v.(type) {
	case map[string]any:
		if l, ok := t["overbooking"].([]any); ok {
			var out []OverbookedNight
			for _, e := range l {
				if m, ok := e.(map[string]any); ok {
					out = append(out, OverbookedNight{Date: str(m["date"]), RoomType: int64(num(m["room_type"])), By: num(m["overbooking_by"])})
				}
			}
			return out
		}
		keys := make([]string, 0, len(t))
		for k := range t {
			keys = append(keys, k)
		}
		sort.Strings(keys)
		for _, k := range keys {
			if o := findOverbooking(t[k]); o != nil {
				return o
			}
		}
	case []any:
		for _, e := range t {
			if o := findOverbooking(e); o != nil {
				return o
			}
		}
	}
	return nil
}

func str(v any) string {
	if s, ok := v.(string); ok {
		return s
	}
	return ""
}

func num(v any) int {
	switch t := v.(type) {
	case float64:
		return int(t)
	case string:
		n, _ := strconv.Atoi(strings.TrimSpace(t))
		return n
	}
	return 0
}

func truncate(b []byte) string {
	s := strings.TrimSpace(string(b))
	if len(s) > maxRawMessage {
		s = s[:maxRawMessage]
	}
	return s
}

// httpError builds the Error of a non-success answer with the given Kind,
// filling Message and Fields from the body.
func httpError(kind Kind, status int, body []byte) *Error {
	fields, msgs, _ := parseBody(body)
	e := &Error{Kind: kind, Status: status, Fields: fields}
	if len(msgs) > 0 {
		e.Message = msgs[0]
	} else {
		e.Message = truncate(body)
	}
	return e
}

// badRequest classifies a 400.
func badRequest(body []byte) *Error {
	fields, msgs, overbooked := parseBody(body)
	e := &Error{Kind: KindRejected, Status: 400, Fields: fields}
	if len(msgs) > 0 {
		e.Message = msgs[0]
	} else {
		e.Message = truncate(body)
	}
	lower := make([]string, len(msgs))
	for i, m := range msgs {
		lower[i] = strings.ToLower(m)
	}
	for _, r := range messageRules {
		for i, m := range lower {
			if !strings.Contains(m, r.sub) {
				continue
			}
			e.Kind = r.kind
			switch r.kind {
			case KindVoucherTaken:
				if g := takenID.FindStringSubmatch(msgs[i]); g != nil {
					e.ExistingID, _ = strconv.ParseInt(g[1], 10, 64)
				}
			case KindOverbooking:
				e.Overbooked = overbooked
			}
			return e
		}
	}
	return e
}

func invalid(format string, args ...any) *Error {
	return &Error{Kind: KindInvalid, Message: fmt.Sprintf(format, args...)}
}
