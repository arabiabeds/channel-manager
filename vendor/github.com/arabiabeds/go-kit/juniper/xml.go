package juniper

import (
	"encoding/xml"
	"errors"
	"regexp"
	"strings"
)

// XMLText escapes s for use as XML character data or a double-quoted
// attribute value (&, <, >, quotes and control whitespace). Values without
// special characters are returned unchanged, so envelopes built from plain
// values stay byte-identical to the unescaped templates.
func XMLText(s string) string {
	var b strings.Builder
	_ = xml.EscapeText(&b, []byte(s)) // strings.Builder writes never fail
	return b.String()
}

// ErrCDATATerminator is returned by CDATA when the content contains "]]>".
var ErrCDATATerminator = errors.New(`juniper: CDATA content contains "]]>"`)

// CDATA wraps s in <![CDATA[ ... ]]>. It rejects content containing the "]]>"
// terminator instead of splitting it, so an injected value can never close the
// section. Escape interpolated values with XMLText first (which turns ">" into
// "&gt;") and the terminator cannot appear.
func CDATA(s string) (string, error) {
	if strings.Contains(s, "]]>") {
		return "", ErrCDATATerminator
	}
	return "<![CDATA[" + s + "]]>", nil
}

var (
	nsCloseRe = regexp.MustCompile(`<\s*/\s*[A-Za-z_][\w.-]*:([A-Za-z_][\w.-]*)\s*>`)
	nsOpenRe  = regexp.MustCompile(`<\s*[A-Za-z_][\w.-]*:([A-Za-z_][\w.-]*)\b`)
	xmlnsRe   = regexp.MustCompile(`\sxmlns(?::[A-Za-z_][\w.-]*)?="[^"]*"`)
)

// StripNamespaces removes namespace prefixes from element names, xmlns
// attributes, the utf-8 XML declaration and BOMs, so responses can be decoded
// with prefix-less struct tags. It is the shared form of the copies in
// booking-api, supplier-api and agency-api.
func StripNamespaces(s string) string {
	s = nsCloseRe.ReplaceAllString(s, "</$1>")
	s = nsOpenRe.ReplaceAllString(s, "<$1")
	s = strings.ReplaceAll(s, `<?xml version="1.0" encoding="utf-8"?>`, "")
	s = xmlnsRe.ReplaceAllString(s, "")
	s = strings.ReplaceAll(s, "\uFEFF", "")
	return strings.TrimSpace(s)
}
