package juniper

import (
	"bytes"
	"fmt"
	"regexp"
)

// WSResultKind classifies a legacy wsExportacion response.
type WSResultKind int

const (
	// WSResultData means the response carries data (or no text-only wsResult);
	// decode it.
	WSResultData WSResultKind = iota
	// WSResultEmpty means Juniper answered "No data found." (an empty window or
	// unknown code) or an empty wsResult. It is not an error.
	WSResultEmpty
	// WSResultFailed means wsResult holds other plain text, e.g. "The user does
	// not exist" on bad credentials, which Juniper sends with HTTP 200.
	WSResultFailed
)

func (k WSResultKind) String() string {
	switch k {
	case WSResultData:
		return "data"
	case WSResultEmpty:
		return "empty"
	case WSResultFailed:
		return "failed"
	}
	return fmt.Sprintf("WSResultKind(%d)", int(k))
}

// WSResultError is a text-only wsResult that is not "No data found.".
type WSResultError struct {
	Text string // excerpted
}

func (e *WSResultError) Error() string { return "juniper wsResult error: " + e.Text }

var (
	// wsResultTextRe matches a <wsResult> that holds only text. A successful
	// response nests elements (<Bookings>, <Suppliers>, ...) inside it.
	wsResultTextRe = regexp.MustCompile(`<(?:[A-Za-z_][\w.-]*:)?wsResult\b[^>]*>([^<]*)</(?:[A-Za-z_][\w.-]*:)?wsResult>`)
	// wsResultSelfClosingRe matches <wsResult/>.
	wsResultSelfClosingRe = regexp.MustCompile(`<(?:[A-Za-z_][\w.-]*:)?wsResult\b[^>]*/>`)
	noDataRe              = regexp.MustCompile(`(?i)^no data found`)
)

// ClassifyWSResult inspects a 2xx wsExportacion body. The error is a
// *WSResultError exactly when the kind is WSResultFailed.
//
// Use it after Client.Call (which already handled HTTP status and SOAP
// faults) and before decoding:
//
//	kind, err := juniper.ClassifyWSResult(resp.Body)
//	if err != nil { return err }          // "The user does not exist"
//	if kind == juniper.WSResultEmpty { ... }  // "No data found."
func ClassifyWSResult(body []byte) (WSResultKind, error) {
	if m := wsResultTextRe.FindSubmatch(body); m != nil {
		text := bytes.TrimSpace(unescapeEntities(m[1]))
		switch {
		case len(text) == 0, noDataRe.Match(text):
			return WSResultEmpty, nil
		default:
			return WSResultFailed, &WSResultError{Text: Excerpt(string(text))}
		}
	}
	if wsResultSelfClosingRe.Match(body) {
		return WSResultEmpty, nil
	}
	return WSResultData, nil
}

var entityReplacer = [][2][]byte{
	{[]byte("&lt;"), []byte("<")},
	{[]byte("&gt;"), []byte(">")},
	{[]byte("&quot;"), []byte(`"`)},
	{[]byte("&apos;"), []byte("'")},
	{[]byte("&amp;"), []byte("&")}, // last, so "&amp;lt;" stays "&lt;"
}

func unescapeEntities(b []byte) []byte {
	if !bytes.ContainsRune(b, '&') {
		return b
	}
	for _, r := range entityReplacer {
		b = bytes.ReplaceAll(b, r[0], r[1])
	}
	return b
}
