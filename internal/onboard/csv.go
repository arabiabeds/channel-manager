// Package onboard parses the hotel onboarding CSV.
package onboard

import (
	"bytes"
	"encoding/csv"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"regexp"
	"strings"

	"github.com/arabiabeds/channel-manager/internal/store"
)

const maxShown = 50

// ParseError lists every problem found in a file, one "line N: message" each.
type ParseError struct{ Problems []string }

func (e *ParseError) Error() string {
	p := e.Problems
	extra := 0
	if len(p) > maxShown {
		extra = len(p) - maxShown
		p = p[:maxShown]
	}
	s := strings.Join(p, "\n")
	if extra > 0 {
		s += fmt.Sprintf("\n… and %d more", extra)
	}
	return s
}

var intRe = regexp.MustCompile(`^-?(0|[1-9][0-9]*)$`)

var hotelCols = map[string]bool{"name": true, "target_hotel_code": true}
var mapCols = map[string]bool{"target_code": true, "source_ref": true}

func isSettings(col string) bool {
	return strings.HasPrefix(col, "source.") || strings.HasPrefix(col, "target.")
}

// Parse reads and validates the whole file. On any problem it returns a
// *ParseError and no rows.
func Parse(r io.Reader) ([]store.ImportHotel, []store.ImportMap, error) {
	raw, err := io.ReadAll(r)
	if err != nil {
		return nil, nil, err
	}
	raw = bytes.TrimPrefix(raw, []byte("\xef\xbb\xbf"))
	cr := csv.NewReader(bytes.NewReader(raw))
	cr.FieldsPerRecord = -1

	var problems []string
	bad := func(line int, format string, a ...any) {
		problems = append(problems, fmt.Sprintf("line %d: %s", line, fmt.Sprintf(format, a...)))
	}

	var header []string
	var hotels []store.ImportHotel
	var maps []store.ImportMap
	seenHotel := map[string]int{}
	seenMap := map[string]int{}

	for {
		rec, err := cr.Read()
		if err == io.EOF {
			break
		}
		var pe *csv.ParseError
		if errors.As(err, &pe) {
			bad(pe.StartLine, "%v", pe.Err)
			// The reader resumes at the next record.
			continue
		}
		if err != nil {
			return nil, nil, err
		}
		line, _ := cr.FieldPos(0)
		empty := true
		for i := range rec {
			rec[i] = strings.TrimSpace(rec[i])
			if rec[i] != "" {
				empty = false
			}
		}
		if empty {
			continue
		}

		if header == nil {
			header = rec
			seen := map[string]bool{}
			for _, c := range header {
				switch {
				case c == "":
					bad(line, "empty column name")
				case seen[c]:
					bad(line, "duplicate column %q", c)
				case c == "kind" || c == "source" || c == "source_hotel_ref" || hotelCols[c] || mapCols[c]:
				case isSettings(c):
					if c == "source." || c == "target." {
						bad(line, "column %q has an empty key", c)
					}
				default:
					bad(line, "unknown column %q", c)
				}
				seen[c] = true
			}
			for _, c := range []string{"kind", "source", "source_hotel_ref"} {
				if !seen[c] {
					bad(line, "missing column %q", c)
				}
			}
			continue
		}

		if len(rec) != len(header) {
			bad(line, "has %d cells, header has %d", len(rec), len(header))
			continue
		}
		cell := make(map[string]string, len(header))
		for i, c := range header {
			cell[c] = rec[i]
		}
		kind := cell["kind"]
		if kind != "hotel" && kind != "room" && kind != "board" {
			bad(line, "bad kind %q (want hotel, room or board)", kind)
			continue
		}
		n := len(problems)
		for _, c := range []string{"source", "source_hotel_ref"} {
			if cell[c] == "" {
				bad(line, "%s is required", c)
			}
		}
		// Required cells for the kind, and no cell that belongs to another kind.
		for _, c := range header {
			if cell[c] == "" {
				continue
			}
			applies := c == "kind" || c == "source" || c == "source_hotel_ref"
			if kind == "hotel" {
				applies = applies || hotelCols[c] || isSettings(c)
			} else {
				applies = applies || mapCols[c]
			}
			if !applies {
				bad(line, "%s must be empty on a %s row", c, kind)
			}
		}
		var need []string
		if kind == "hotel" {
			need = []string{"name", "target_hotel_code"}
		} else {
			need = []string{"target_code", "source_ref"}
		}
		for _, c := range need {
			if cell[c] == "" {
				bad(line, "%s is required on a %s row", c, kind)
			}
		}
		hk := cell["source"] + "\x00" + cell["source_hotel_ref"]
		if kind == "hotel" {
			if first, dup := seenHotel[hk]; dup {
				bad(line, "hotel %s/%s already defined on line %d", cell["source"], cell["source_hotel_ref"], first)
			} else {
				seenHotel[hk] = line
			}
		} else if cell["target_code"] != "" {
			mk := hk + "\x00" + kind + "\x00" + cell["target_code"]
			if first, dup := seenMap[mk]; dup {
				bad(line, "%s %q for hotel %s/%s already defined on line %d", kind, cell["target_code"], cell["source"], cell["source_hotel_ref"], first)
			} else {
				seenMap[mk] = line
			}
		}
		if len(problems) > n {
			continue
		}

		if kind == "hotel" {
			src, tgt := map[string]any{}, map[string]any{}
			for _, c := range header {
				if cell[c] == "" || !isSettings(c) {
					continue
				}
				if strings.HasPrefix(c, "source.") {
					src[strings.TrimPrefix(c, "source.")] = typed(cell[c])
				} else {
					tgt[strings.TrimPrefix(c, "target.")] = typed(cell[c])
				}
			}
			sj, _ := json.Marshal(src)
			tj, _ := json.Marshal(tgt)
			hotels = append(hotels, store.ImportHotel{
				Line: line, Source: cell["source"], SourceHotelRef: cell["source_hotel_ref"],
				Name: cell["name"], TargetHotelCode: cell["target_hotel_code"],
				SourceSettings: sj, TargetSettings: tj,
			})
		} else {
			maps = append(maps, store.ImportMap{
				Line: line, Source: cell["source"], SourceHotelRef: cell["source_hotel_ref"],
				Kind: kind, TargetCode: cell["target_code"], SourceRef: cell["source_ref"],
			})
		}
	}
	if header == nil {
		bad(1, "missing header row")
	}
	if len(problems) > 0 {
		return nil, nil, &ParseError{Problems: problems}
	}
	return hotels, maps, nil
}

func typed(s string) any {
	switch {
	case s == "true":
		return true
	case s == "false":
		return false
	case intRe.MatchString(s):
		return json.Number(s)
	}
	return s
}
