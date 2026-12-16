package juniper

import (
	"bytes"
	"encoding/xml"
	"fmt"
	"strings"
)

// Message is one JPDM <Error> (or <Warning>) entry.
//
// Code is always an attribute. The text has been seen in three shapes across
// JPDM operations and documentation, so all of them are accepted:
//
//	<Error Code="X"><Text>msg</Text></Error>   (every real payload so far)
//	<Error Code="X" Text="msg"/>               (documentation)
//	<Error Code="X">msg</Error>                (bare chardata)
//
// The <Text> child wins over the attribute, which wins over chardata. Text is
// trimmed.
type Message struct {
	Code string
	Text string
}

// UnmarshalXML implements the shape handling described on Message.
func (m *Message) UnmarshalXML(d *xml.Decoder, start xml.StartElement) error {
	var attrText string
	for _, a := range start.Attr {
		switch a.Name.Local {
		case "Code":
			m.Code = a.Value
		case "Text":
			attrText = strings.TrimSpace(a.Value)
		}
	}
	var child string
	var haveChild bool
	var chardata strings.Builder
	for {
		tok, err := d.Token()
		if err != nil {
			return err
		}
		switch t := tok.(type) {
		case xml.StartElement:
			if t.Name.Local == "Text" && !haveChild {
				var wrap struct {
					Text string `xml:",chardata"`
				}
				if err := d.DecodeElement(&wrap, &t); err != nil {
					return err
				}
				child = strings.TrimSpace(wrap.Text)
				haveChild = true
				continue
			}
			// Unknown children are skipped rather than rejected: Juniper adds
			// nodes without notice.
			if err := d.Skip(); err != nil {
				return err
			}
		case xml.CharData:
			chardata.Write(t)
		case xml.EndElement:
			switch {
			case haveChild:
				m.Text = child
			case attrText != "":
				m.Text = attrText
			default:
				m.Text = strings.TrimSpace(chardata.String())
			}
			return nil
		}
	}
}

// Errors is the JPDM <Errors> block. Embed it in a response struct:
//
//	RS struct {
//	    Errors juniper.Errors `xml:"Errors"`
//	    ...
//	} `xml:"HotelAllotmentRS"`
//
// and call RS.Errors.Err("hotel allotment") after decoding.
type Errors struct {
	Items []Message `xml:"Error"`
}

// Err returns a *JPDMError for op when the block holds at least one <Error>,
// and nil otherwise. Warnings are a separate block and never an error.
func (e Errors) Err(op string) error {
	if len(e.Items) == 0 {
		return nil
	}
	return &JPDMError{Op: op, Errors: e.Items}
}

// JPDMError is a non-empty JPDM <Errors> block. JPDM reports failures with
// HTTP 200, so a caller that only checks the status sees a well-formed, empty
// result; this error is what stops that from being read as "no data".
type JPDMError struct {
	Op     string
	Errors []Message
}

func (e *JPDMError) Error() string {
	parts := make([]string, 0, len(e.Errors))
	for _, m := range e.Errors {
		parts = append(parts, fmt.Sprintf("[%s] %s", m.Code, m.Text))
	}
	return fmt.Sprintf("%s SOAP error: %s", e.Op, strings.Join(parts, "; "))
}

// HasCode reports whether any of the errors carries code.
func (e *JPDMError) HasCode(code string) bool {
	for _, m := range e.Errors {
		if m.Code == code {
			return true
		}
	}
	return false
}

// errorsMaxDepth is the depth of a JPDM <Errors> block:
// Envelope(1) > Body(2) > XResponse(3) > XRS(4) > Errors(5).
const errorsMaxDepth = 5

// FindErrors scans a JPDM response for an <Errors> block at most at the RS
// level (Envelope > Body > XResponse > XRS > Errors) and returns a *JPDMError
// for op when it holds at least one <Error>. It returns nil for responses
// without errors and for bodies that are not XML (the caller's own decode
// reports those). Deeper elements named Errors (inside data) are ignored.
func FindErrors(body []byte, op string) error {
	d := xml.NewDecoder(bytes.NewReader(body))
	d.Strict = false
	depth := 0
	for {
		tok, err := d.Token()
		if err != nil {
			return nil
		}
		switch t := tok.(type) {
		case xml.StartElement:
			depth++
			if t.Name.Local == "Errors" && depth <= errorsMaxDepth {
				var block Errors
				if err := d.DecodeElement(&block, &t); err != nil {
					return fmt.Errorf("%s: decode <Errors>: %w", op, err)
				}
				return block.Err(op)
			}
			if depth >= errorsMaxDepth {
				if err := d.Skip(); err != nil {
					return nil
				}
				depth--
			}
		case xml.EndElement:
			depth--
		}
	}
}
