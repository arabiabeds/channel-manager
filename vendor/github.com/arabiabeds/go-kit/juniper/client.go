// Package juniper is the SOAP transport and response helpers shared by the
// ArabiaBeds services that talk to Juniper (wsExportacion legacy endpoints
// such as wsBookings/wsSuppliers/wsCustomers, and the JPDM web service).
//
// The transport (Client.Call) only handles what is common to every Juniper
// endpoint: the POST with SOAPAction, the timeout, the non-2xx status and the
// soap:Fault envelope. Application-level failures that arrive with HTTP 200
// differ per API and are detected by helpers the caller applies to the body:
//
//   - JPDM: <Errors><Error Code=".."><Text>..</Text></Error></Errors> →
//     Errors.Err / FindErrors return a *JPDMError.
//   - wsExportacion: a text-only <wsResult> ("The user does not exist") is an
//     error, "No data found." is an empty result → ClassifyWSResult.
//
// Envelopes are built by the caller; XMLText and CDATA make interpolated
// values safe.
package juniper

import (
	"bytes"
	"context"
	"encoding/xml"
	"errors"
	"fmt"
	"io"
	"net/http"
	"strings"
	"time"
)

const (
	// DefaultTimeout is used when Config.Timeout is zero.
	DefaultTimeout = 60 * time.Second
	// DefaultMaxResponseBytes caps how much of a response body is read.
	DefaultMaxResponseBytes int64 = 64 << 20
	// MaxExcerpt bounds response-body excerpts in errors. Only response bodies
	// are ever excerpted, never the request, which carries the password.
	MaxExcerpt = 500
)

// Config configures a Client.
type Config struct {
	// URL is the full .asmx endpoint.
	URL string
	// Timeout bounds one call. Zero means DefaultTimeout; negative disables it
	// (the caller's context still applies).
	Timeout time.Duration
	// HTTPClient is used for every call. Nil means a new http.Client.
	HTTPClient *http.Client
	// MaxResponseBytes caps the body read. Zero means DefaultMaxResponseBytes.
	MaxResponseBytes int64
}

// Client posts SOAP envelopes to one Juniper endpoint. It is safe for
// concurrent use.
type Client struct {
	url      string
	timeout  time.Duration
	http     *http.Client
	maxBytes int64
}

// New builds a Client.
func New(cfg Config) *Client {
	c := &Client{url: cfg.URL, timeout: cfg.Timeout, http: cfg.HTTPClient, maxBytes: cfg.MaxResponseBytes}
	if c.timeout == 0 {
		c.timeout = DefaultTimeout
	}
	if c.http == nil {
		c.http = &http.Client{}
	}
	if c.maxBytes <= 0 {
		c.maxBytes = DefaultMaxResponseBytes
	}
	return c
}

// URL returns the endpoint URL.
func (c *Client) URL() string { return c.url }

// Response is a successful (2xx, no soap:Fault) SOAP response.
type Response struct {
	StatusCode int
	Body       []byte
	Duration   time.Duration
}

// Call posts envelope with the given SOAPAction (quoted automatically when not
// already quoted, e.g. "http://juniper.es/getBookings").
//
// It returns an *HTTPError for a non-2xx status (whose Fault field is set when
// the body is a SOAP fault, so errors.As(err, **Fault) works for both) and a
// *Fault for a 2xx soap:Fault envelope. JPDM <Errors> and wsResult text are
// not inspected here; see FindErrors and ClassifyWSResult.
func (c *Client) Call(ctx context.Context, soapAction string, envelope []byte) (*Response, error) {
	if c.timeout > 0 {
		var cancel context.CancelFunc
		ctx, cancel = context.WithTimeout(ctx, c.timeout)
		defer cancel()
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, c.url, bytes.NewReader(envelope))
	if err != nil {
		return nil, fmt.Errorf("juniper: build request: %w", err)
	}
	req.Header.Set("Content-Type", "text/xml; charset=utf-8")
	req.Header.Set("SOAPAction", quoteAction(soapAction))

	start := time.Now()
	resp, err := c.http.Do(req)
	if err != nil {
		return nil, fmt.Errorf("juniper: %s: %w", soapAction, err)
	}
	defer resp.Body.Close()
	body, err := io.ReadAll(io.LimitReader(resp.Body, c.maxBytes))
	if err != nil {
		return nil, fmt.Errorf("juniper: %s: read body: %w", soapAction, err)
	}
	fault := ParseFault(body)
	if resp.StatusCode < 200 || resp.StatusCode > 299 {
		return nil, &HTTPError{Action: soapAction, StatusCode: resp.StatusCode, Body: Excerpt(string(body)), Fault: fault}
	}
	if fault != nil {
		fault.Action = soapAction
		return nil, fault
	}
	return &Response{StatusCode: resp.StatusCode, Body: body, Duration: time.Since(start)}, nil
}

func quoteAction(a string) string {
	if len(a) >= 2 && strings.HasPrefix(a, `"`) && strings.HasSuffix(a, `"`) {
		return a
	}
	return `"` + a + `"`
}

// HTTPError is a non-2xx response.
type HTTPError struct {
	Action     string
	StatusCode int
	Body       string // excerpt, at most MaxExcerpt bytes (+ "...")
	Fault      *Fault // non-nil when the body is a SOAP fault
}

func (e *HTTPError) Error() string {
	if e.Fault != nil {
		return fmt.Sprintf("juniper HTTP %d: SOAP fault: %s", e.StatusCode, e.Fault.String)
	}
	return fmt.Sprintf("juniper HTTP %d: %s", e.StatusCode, e.Body)
}

// Unwrap exposes the fault, if any, to errors.As.
func (e *HTTPError) Unwrap() error {
	if e.Fault == nil {
		return nil
	}
	return e.Fault
}

// Fault is a SOAP 1.1/1.2 fault.
type Fault struct {
	Action string // SOAPAction of the call (set by Client.Call)
	Code   string // faultcode / Code/Value
	String string // faultstring / Reason/Text (excerpted)
}

func (f *Fault) Error() string { return "juniper SOAP fault: " + f.String }

// ParseFault returns the fault when body is a SOAP envelope whose Body's first
// child is a Fault, and nil otherwise (including non-XML bodies). Only the
// envelope head is tokenized, so a large data payload is never scanned and
// can never be mistaken for a fault.
func ParseFault(body []byte) *Fault {
	d := xml.NewDecoder(bytes.NewReader(body))
	d.Strict = false
	depth := 0
	inBody := false
	for {
		tok, err := d.Token()
		if err != nil {
			return nil
		}
		switch t := tok.(type) {
		case xml.StartElement:
			depth++
			switch {
			case depth == 1:
				if t.Name.Local != "Envelope" {
					return nil
				}
			case depth == 2 && t.Name.Local == "Body":
				inBody = true
			case depth == 2:
				if err := d.Skip(); err != nil { // soap:Header
					return nil
				}
				depth--
			case depth == 3 && inBody:
				if t.Name.Local != "Fault" {
					return nil
				}
				return decodeFault(d, t)
			}
		case xml.EndElement:
			depth--
			if depth < 2 && inBody {
				return nil
			}
		}
	}
}

func decodeFault(d *xml.Decoder, start xml.StartElement) *Fault {
	var raw struct {
		FaultCode   string `xml:"faultcode"`
		FaultString string `xml:"faultstring"`
		Code        struct {
			Value string `xml:"Value"`
		} `xml:"Code"`
		Reason struct {
			Text string `xml:"Text"`
		} `xml:"Reason"`
	}
	_ = d.DecodeElement(&raw, &start)
	f := &Fault{Code: strings.TrimSpace(raw.FaultCode), String: strings.TrimSpace(raw.FaultString)}
	if f.Code == "" {
		f.Code = strings.TrimSpace(raw.Code.Value)
	}
	if f.String == "" {
		f.String = strings.TrimSpace(raw.Reason.Text)
	}
	if f.String == "" {
		f.String = "(no faultstring)"
	}
	f.String = Excerpt(f.String)
	return f
}

// Excerpt trims s and cuts it to MaxExcerpt bytes, marking a cut with "...".
func Excerpt(s string) string {
	s = strings.TrimSpace(s)
	if len(s) > MaxExcerpt {
		return s[:MaxExcerpt] + "..."
	}
	return s
}

// IsFault reports whether err is or wraps a SOAP fault.
func IsFault(err error) bool {
	var f *Fault
	return errors.As(err, &f)
}
