package juniper

import (
	"context"
	"encoding/xml"
	"errors"
	"html"
	"strconv"
	"strings"

	jk "github.com/arabiabeds/go-kit/juniper"
)

// Kind classifies an Error of the Extranet client.
type Kind int

const (
	KindInvalid       Kind = iota + 1 // fails local checks; nothing was sent
	KindOutsideSeason                 // a date is outside the contract's season; nothing was sent
	KindRejected                      // Juniper refused the request (any error code not listed below)
	KindAccess                        // our access is refused: IP not whitelisted, login, permission, wrong endpoint
	KindMapping                       // hotel, contract, room or board code unknown to the account, or contract read-only
	KindBusy                          // PARALLEL_UPDATE: another update of the contract is running
	KindUnavailable                   // transport failure, timeout, HTTP 5xx/408/429, unreadable answer
)

var kindNames = map[Kind]string{
	KindInvalid: "invalid", KindOutsideSeason: "outside season", KindRejected: "rejected",
	KindAccess: "access", KindMapping: "mapping", KindBusy: "busy", KindUnavailable: "unavailable",
}

func (k Kind) String() string {
	if s, ok := kindNames[k]; ok {
		return s
	}
	return "Kind(" + itoa(int(k)) + ")"
}

// Error is every error of the Extranet client except a cancelled caller context
// and ExtranetURL's. It never contains the password.
type Error struct {
	Kind    Kind
	Op      string // "hotel list", "hotel rates", "rates update"
	Code    string // Juniper's error code when there is one, e.g. PARALLEL_UPDATE
	Status  int    // HTTP status when a non-2xx answer was received
	Message string
	cause   error
}

func (e *Error) Error() string {
	s := "juniper extranet: " + e.Op + ": " + e.Kind.String()
	if e.Code != "" {
		s += " [" + e.Code + "]"
	}
	if e.Status != 0 {
		s += " (HTTP " + itoa(e.Status) + ")"
	}
	if e.Message != "" {
		s += ": " + e.Message
	}
	return s
}

func (e *Error) Unwrap() error { return e.cause }

var (
	// ErrRetry: nothing was changed, or the write is safe to repeat; try again later.
	// Every Extranet write sets absolute values (TotalAvailable, Close/Open, Days, MinNights),
	// so repeating one whose outcome is unknown is harmless: there is no "ambiguous" outcome.
	ErrRetry = errors.New("juniper extranet: retry later")
	// ErrNeedsHuman: access or mapping must be fixed by a person; retrying will not help.
	ErrNeedsHuman = errors.New("juniper extranet: needs a person")
	// ErrRejected: this request will never succeed as sent.
	ErrRejected = errors.New("juniper extranet: rejected")
)

// Is maps a Kind to ErrRetry, ErrNeedsHuman or ErrRejected.
func (e *Error) Is(target error) bool {
	switch e.Kind {
	case KindBusy, KindUnavailable:
		return target == ErrRetry
	case KindAccess, KindMapping:
		return target == ErrNeedsHuman
	case KindInvalid, KindOutsideSeason, KindRejected:
		return target == ErrRejected
	}
	return false
}

// codeKinds maps Juniper's error codes to a Kind. Any code not listed is
// KindRejected: the documentation's Exceptions page is not available, so an
// unknown code is not retried and a person sees it.
var codeKinds = map[string]Kind{
	"IP_NOT_REGISTERED":           KindAccess,   // seen in production by a sibling team; not in the documentation
	"INVALID_USER_OR_PASSWORD":    KindAccess,   // documentation, ExtranetReadBooking error example
	"INVALID_ACTION_USER":         KindAccess,   // documentation, HotelCreation: no permission for an element
	"DEFAULT_VALUES_NOT_DEFINED":  KindAccess,   // documentation, HotelCreation: the Juniper client must configure something
	"PARALLEL_UPDATE":             KindBusy,     // documentation, FAQ and certification
	"JP_ITEMS_MAX":                KindRejected, // documentation: more than one contract in an update
	"JP_ZEROPRICE_NOT_VALID":      KindRejected, // documentation, update error example
	"UNRECOGNIZED_INTERNAL_ERROR": KindRejected, // seen in production for a malformed body; not in the documentation
}

func itoa(n int) string { return strconv.Itoa(n) }

// redact removes the password from a message: Juniper could echo request
// content. The XML-escaped spellings are removed too, and so is the start of
// the password where the text was cut in the middle of it.
func redact(msg, password string) string {
	if password == "" {
		return jk.Excerpt(msg)
	}
	forms := []string{password, jk.XMLText(password), html.EscapeString(password)}
	var e strings.Builder
	_ = xml.EscapeText(&e, []byte(password))
	forms = append(forms, e.String(),
		strings.NewReplacer("&", "&amp;", "<", "&lt;", ">", "&gt;", `"`, "&quot;", "'", "&apos;").Replace(password))
	for _, f := range forms {
		msg = strings.ReplaceAll(msg, f, "[redacted]")
	}
	cut := strings.HasSuffix(msg, "...")
	body := strings.TrimSuffix(msg, "...")
	for _, f := range forms {
		for n := len(f) - 1; n >= 3; n-- {
			if strings.HasSuffix(body, f[:n]) {
				body = body[:len(body)-n] + "[redacted]"
				break
			}
		}
	}
	if cut {
		body += "..."
	}
	return jk.Excerpt(body)
}

// classifyJPDM turns an <Errors> block into an Error. The Kind is the first
// of Access, Busy, Rejected found among the errors.
func classifyJPDM(op, password string, e *jk.JPDMError) *Error {
	parts := make([]string, 0, len(e.Errors))
	kinds := make([]Kind, len(e.Errors))
	for i, m := range e.Errors {
		k, ok := codeKinds[m.Code]
		if !ok {
			k = KindRejected
		}
		kinds[i] = k
		parts = append(parts, m.Code+": "+m.Text)
	}
	out := &Error{Kind: KindRejected, Op: op, Message: redact(strings.Join(parts, "; "), password)}
	for _, want := range []Kind{KindAccess, KindBusy, KindRejected} {
		found := false
		for i, k := range kinds {
			if k == want {
				out.Kind, out.Code, found = want, redact(e.Errors[i].Code, password), true
				break
			}
		}
		if found {
			break
		}
	}
	return out
}

// classifyTransport turns a jk.Client.Call failure into an Error. A cancelled
// or expired caller context is returned as is. An error built from what
// the server answered does not wrap its cause: the cause's own text is not
// redacted.
func classifyTransport(ctx context.Context, op, password string, err error) error {
	if ctx.Err() != nil {
		return ctx.Err()
	}
	var he *jk.HTTPError
	if errors.As(err, &he) {
		msg := he.Body
		if he.Fault != nil {
			msg = he.Fault.String
		}
		kind := KindAccess // wrong endpoint or blocked by a proxy
		if he.StatusCode == 408 || he.StatusCode == 429 || he.StatusCode >= 500 {
			kind = KindUnavailable
		}
		return &Error{Kind: kind, Op: op, Status: he.StatusCode, Message: redact(msg, password)}
	}
	var f *jk.Fault
	if errors.As(err, &f) {
		return &Error{Kind: KindRejected, Op: op, Message: redact(f.String, password)}
	}
	return &Error{Kind: KindUnavailable, Op: op, Message: redact(err.Error(), password), cause: err}
}
