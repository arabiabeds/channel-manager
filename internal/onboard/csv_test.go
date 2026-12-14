package onboard_test

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"reflect"
	"regexp"
	"strconv"
	"strings"
	"testing"

	"github.com/arabiabeds/channel-manager/internal/onboard"
	"github.com/arabiabeds/channel-manager/internal/store"
)

// exampleCSV is the README example with invented values.
const exampleCSV = `kind,source,source_hotel_ref,name,target_hotel_code,source.channel_id,source.country,source.manual_rate,source.currency,source.currency_id,target.hotel_id,target.contract_type,target_code,source_ref
hotel,kwentra,1478,Example Hotel,JP000001,7,SA,true,SAR,3,2261,Allotment,,
room,kwentra,1478,,,,,,,,,,119458,5012
room,kwentra,1478,,,,,,,,,,119459,5012
board,kwentra,1478,,,,,,,,,,SA,77
board,kwentra,1478,,,,,,,,,,AD,78
`

func parse(t *testing.T, in string) ([]store.ImportHotel, []store.ImportMap) {
	t.Helper()
	hs, ms, err := onboard.Parse(strings.NewReader(in))
	if err != nil {
		t.Fatalf("Parse: %v", err)
	}
	return hs, ms
}

// parseErr parses input that must fail and returns its problems.
func parseErr(t *testing.T, in string) []string {
	t.Helper()
	hs, ms, err := onboard.Parse(strings.NewReader(in))
	if err == nil {
		t.Fatalf("Parse succeeded; want a *onboard.ParseError\nhotels=%+v\nmaps=%+v", hs, ms)
	}
	var pe *onboard.ParseError
	if !errors.As(err, &pe) {
		t.Fatalf("err = %T %v; want *onboard.ParseError", err, err)
	}
	if len(hs) != 0 || len(ms) != 0 {
		t.Errorf("Parse returned %d hotels and %d maps together with an error; want none", len(hs), len(ms))
	}
	if len(pe.Problems) == 0 {
		t.Fatal("ParseError with no problems")
	}
	re := regexp.MustCompile(`^line [0-9]+: \S`)
	for _, p := range pe.Problems {
		if !re.MatchString(p) {
			t.Errorf("problem %q is not of the form \"line N: message\"", p)
		}
	}
	return pe.Problems
}

// wantProblemOn fails unless some problem is reported for the line.
func wantProblemOn(t *testing.T, problems []string, line int) {
	t.Helper()
	prefix := "line " + strconv.Itoa(line) + ":"
	for _, p := range problems {
		if strings.HasPrefix(p, prefix) {
			return
		}
	}
	t.Errorf("no problem reported for line %d; problems:\n%s", line, strings.Join(problems, "\n"))
}

// noProblemOn fails if a problem is reported for the line.
func noProblemOn(t *testing.T, problems []string, line int) {
	t.Helper()
	prefix := "line " + strconv.Itoa(line) + ":"
	for _, p := range problems {
		if strings.HasPrefix(p, prefix) {
			t.Errorf("unexpected problem for line %d: %q", line, p)
		}
	}
}

// settings decodes a settings object keeping numbers as json.Number.
func settings(t *testing.T, raw []byte) map[string]any {
	t.Helper()
	if raw == nil {
		t.Fatal("settings are nil; want a JSON object")
	}
	dec := json.NewDecoder(bytes.NewReader(raw))
	dec.UseNumber()
	var m map[string]any
	if err := dec.Decode(&m); err != nil {
		t.Fatalf("settings %q are not JSON: %v", raw, err)
	}
	if m == nil {
		t.Fatalf("settings %q are not a JSON object", raw)
	}
	return m
}

func TestParseExample(t *testing.T) {
	hs, ms := parse(t, exampleCSV)
	if len(hs) != 1 {
		t.Fatalf("%d hotels; want 1: %+v", len(hs), hs)
	}
	h := hs[0]
	if h.Line != 2 || h.Source != "kwentra" || h.SourceHotelRef != "1478" || h.Name != "Example Hotel" || h.TargetHotelCode != "JP000001" {
		t.Errorf("hotel = %+v; want line 2 kwentra/1478 Example Hotel JP000001", h)
	}
	wantSrc := map[string]any{"channel_id": json.Number("7"), "country": "SA", "manual_rate": true, "currency": "SAR", "currency_id": json.Number("3")}
	if got := settings(t, h.SourceSettings); !reflect.DeepEqual(got, wantSrc) {
		t.Errorf("SourceSettings = %#v; want %#v", got, wantSrc)
	}
	wantTgt := map[string]any{"hotel_id": json.Number("2261"), "contract_type": "Allotment"}
	if got := settings(t, h.TargetSettings); !reflect.DeepEqual(got, wantTgt) {
		t.Errorf("TargetSettings = %#v; want %#v", got, wantTgt)
	}
	want := []store.ImportMap{
		{Line: 3, Source: "kwentra", SourceHotelRef: "1478", Kind: "room", TargetCode: "119458", SourceRef: "5012"},
		{Line: 4, Source: "kwentra", SourceHotelRef: "1478", Kind: "room", TargetCode: "119459", SourceRef: "5012"},
		{Line: 5, Source: "kwentra", SourceHotelRef: "1478", Kind: "board", TargetCode: "SA", SourceRef: "77"},
		{Line: 6, Source: "kwentra", SourceHotelRef: "1478", Kind: "board", TargetCode: "AD", SourceRef: "78"},
	}
	if !reflect.DeepEqual(ms, want) {
		t.Errorf("maps =\n%+v\nwant\n%+v", ms, want)
	}
}

func TestParseBOMAndCRLF(t *testing.T) {
	base, baseMaps := parse(t, exampleCSV)
	for name, in := range map[string]string{
		"bom":              "\xEF\xBB\xBF" + exampleCSV,
		"crlf":             strings.ReplaceAll(exampleCSV, "\n", "\r\n"),
		"bom crlf":         "\xEF\xBB\xBF" + strings.ReplaceAll(exampleCSV, "\n", "\r\n"),
		"no final newline": strings.TrimSuffix(exampleCSV, "\n"),
	} {
		t.Run(name, func(t *testing.T) {
			hs, ms := parse(t, in)
			if len(hs) != 1 || hs[0].Line != 2 || hs[0].Name != base[0].Name || hs[0].TargetHotelCode != base[0].TargetHotelCode {
				t.Fatalf("hotels = %+v; want the same as without BOM/CRLF: %+v", hs, base)
			}
			if !reflect.DeepEqual(settings(t, hs[0].SourceSettings), settings(t, base[0].SourceSettings)) {
				t.Errorf("SourceSettings differ: %s vs %s", hs[0].SourceSettings, base[0].SourceSettings)
			}
			if !reflect.DeepEqual(ms, baseMaps) {
				t.Errorf("maps = %+v; want %+v", ms, baseMaps)
			}
		})
	}
}

func TestParseColumnOrderAndTrim(t *testing.T) {
	in := `source_ref,target_code,target.hotel_id,source.country,name,source_hotel_ref,target_hotel_code,source,kind
,,  2261 ,  SA , Spaced Hotel ,  t-9 , JP900 , kwentra , hotel
 5012 ,  119458 ,,,, t-9 ,, kwentra ,room
`
	hs, ms := parse(t, in)
	if len(hs) != 1 {
		t.Fatalf("hotels = %+v; want 1", hs)
	}
	h := hs[0]
	if h.Source != "kwentra" || h.SourceHotelRef != "t-9" || h.Name != "Spaced Hotel" || h.TargetHotelCode != "JP900" || h.Line != 2 {
		t.Errorf("hotel = %+v; want trimmed values on line 2", h)
	}
	if got, want := settings(t, h.SourceSettings), (map[string]any{"country": "SA"}); !reflect.DeepEqual(got, want) {
		t.Errorf("SourceSettings = %#v; want %#v", got, want)
	}
	if got, want := settings(t, h.TargetSettings), (map[string]any{"hotel_id": json.Number("2261")}); !reflect.DeepEqual(got, want) {
		t.Errorf("TargetSettings = %#v; want %#v", got, want)
	}
	want := []store.ImportMap{{Line: 3, Source: "kwentra", SourceHotelRef: "t-9", Kind: "room", TargetCode: "119458", SourceRef: "5012"}}
	if !reflect.DeepEqual(ms, want) {
		t.Errorf("maps = %+v; want %+v", ms, want)
	}
}

func TestParseEmptyLinesKeepFileLineNumbers(t *testing.T) {
	in := "kind,source,source_hotel_ref,name,target_hotel_code,target_code,source_ref\n" +
		"\n" +
		"hotel,kwentra,t-1,Hotel One,JP1,,\n" +
		"\n" +
		"\n" +
		"room,kwentra,t-1,,,R1,10\n"
	hs, ms := parse(t, in)
	if len(hs) != 1 || hs[0].Line != 3 {
		t.Errorf("hotels = %+v; want one on line 3", hs)
	}
	if len(ms) != 1 || ms[0].Line != 6 {
		t.Errorf("maps = %+v; want one on line 6", ms)
	}

	// A problem after empty lines names the file line.
	bad := strings.Replace(in, "room,kwentra,t-1,,,R1,10", "room,kwentra,t-1,,,R1,", 1)
	wantProblemOn(t, parseErr(t, bad), 6)
}

// An Excel-saved CSV writes an empty row as a run of commas.
func TestParseLineOfEmptyCellsSkipped(t *testing.T) {
	in := "kind,source,source_hotel_ref,name,target_hotel_code,target_code,source_ref\n" +
		"hotel,kwentra,t-1,Hotel One,JP1,,\n" +
		",,,,,,\n" +
		"room,kwentra,t-1,,,R1,10\n"
	hs, ms := parse(t, in)
	if len(hs) != 1 || len(ms) != 1 || ms[0].Line != 4 {
		t.Errorf("hotels=%+v maps=%+v; want 1 hotel and 1 map on line 4", hs, ms)
	}
}

func TestParseSettingTypes(t *testing.T) {
	cells := []struct {
		cell string
		want any // nil = key absent
	}{
		{"true", true},
		{"false", false},
		{"0", json.Number("0")},
		{"7", json.Number("7")},
		{"-5", json.Number("-5")},
		{"2261", json.Number("2261")},
		{"12345678901234567890", json.Number("12345678901234567890")},
		{"007", "007"},
		{"-07", "-07"},
		{"00", "00"},
		{"SA", "SA"},
		{"14:00", "14:00"},
		{"1.5", "1.5"},
		{"1e3", "1e3"},
		{"+5", "+5"},
		{"TRUE", "TRUE"},
		{"True", "True"},
		{"null", "null"},
		{`with "quotes"`, `with "quotes"`},
		{"", nil},
	}
	var header, row []string
	header = []string{"kind", "source", "source_hotel_ref", "name", "target_hotel_code"}
	row = []string{"hotel", "kwentra", "t-1", "Hotel", "JP1"}
	for i, c := range cells {
		header = append(header, fmt.Sprintf("source.k%d", i), fmt.Sprintf("target.k%d", i))
		q := `"` + strings.ReplaceAll(c.cell, `"`, `""`) + `"`
		row = append(row, q, q)
	}
	in := strings.Join(header, ",") + "\n" + strings.Join(row, ",") + "\n"
	hs, _ := parse(t, in)
	if len(hs) != 1 {
		t.Fatalf("hotels = %+v", hs)
	}
	src, tgt := settings(t, hs[0].SourceSettings), settings(t, hs[0].TargetSettings)
	for i, c := range cells {
		k := fmt.Sprintf("k%d", i)
		for name, m := range map[string]map[string]any{"source": src, "target": tgt} {
			got, ok := m[k]
			if c.want == nil {
				if ok {
					t.Errorf("%s cell %q: key present as %#v; want absent", name, c.cell, got)
				}
				continue
			}
			if !ok {
				t.Errorf("%s cell %q: key absent; want %#v", name, c.cell, c.want)
				continue
			}
			if !reflect.DeepEqual(got, c.want) {
				t.Errorf("%s cell %q = %#v (%T); want %#v (%T)", name, c.cell, got, got, c.want, c.want)
			}
		}
	}
	if len(src) != len(cells)-1 || len(tgt) != len(cells)-1 {
		t.Errorf("source has %d keys, target %d; want %d each", len(src), len(tgt), len(cells)-1)
	}
}

func TestParseHotelWithoutSettingsIsEmptyObject(t *testing.T) {
	for name, in := range map[string]string{
		"no setting columns": "kind,source,source_hotel_ref,name,target_hotel_code\nhotel,kwentra,t-1,Hotel,JP1\n",
		"empty setting cells": "kind,source,source_hotel_ref,name,target_hotel_code,source.channel_id,target.hotel_id\n" +
			"hotel,kwentra,t-1,Hotel,JP1,,\nhotel,kwentra,t-2,Hotel Two,JP2,7,\n",
	} {
		t.Run(name, func(t *testing.T) {
			hs, _ := parse(t, in)
			if len(hs) == 0 {
				t.Fatal("no hotels")
			}
			for _, raw := range [][]byte{hs[0].SourceSettings, hs[0].TargetSettings} {
				if m := settings(t, raw); len(m) != 0 {
					t.Errorf("settings = %s; want {}", raw)
				}
				if strings.TrimSpace(string(raw)) != "{}" {
					t.Errorf("settings bytes = %q; want {}", raw)
				}
			}
		})
	}
}

func TestParseMapsOnlyAndUnknownHotelRef(t *testing.T) {
	in := "kind,source,source_hotel_ref,target_code,source_ref\n" +
		"room,kwentra,not-in-file,R1,10\n" +
		"board,kwentra,not-in-file,BB,20\n" +
		"room,kwentra,not-in-file,R2,10\n" + // two target codes may share a source room
		"board,kwentra,not-in-file,R1,30\n" + // same code, other kind: not a duplicate
		"room,kwentra,other,R1,10\n" // same code, other hotel: not a duplicate
	hs, ms := parse(t, in)
	if len(hs) != 0 {
		t.Errorf("hotels = %+v; want none", hs)
	}
	want := []store.ImportMap{
		{Line: 2, Source: "kwentra", SourceHotelRef: "not-in-file", Kind: "room", TargetCode: "R1", SourceRef: "10"},
		{Line: 3, Source: "kwentra", SourceHotelRef: "not-in-file", Kind: "board", TargetCode: "BB", SourceRef: "20"},
		{Line: 4, Source: "kwentra", SourceHotelRef: "not-in-file", Kind: "room", TargetCode: "R2", SourceRef: "10"},
		{Line: 5, Source: "kwentra", SourceHotelRef: "not-in-file", Kind: "board", TargetCode: "R1", SourceRef: "30"},
		{Line: 6, Source: "kwentra", SourceHotelRef: "other", Kind: "room", TargetCode: "R1", SourceRef: "10"},
	}
	if !reflect.DeepEqual(ms, want) {
		t.Errorf("maps =\n%+v\nwant\n%+v", ms, want)
	}
}

func TestParseProblems(t *testing.T) {
	const full = "kind,source,source_hotel_ref,name,target_hotel_code,source.channel_id,target.hotel_id,target_code,source_ref\n"
	const okHotel = "hotel,kwentra,t-1,Hotel,JP1,7,2261,,\n"
	cases := []struct {
		name string
		in   string
		line int
	}{
		{"bad kind", full + okHotel + "suite,kwentra,t-1,,,,,R1,10\n", 3},
		{"kind upper case", full + okHotel + "ROOM,kwentra,t-1,,,,,R1,10\n", 3},
		{"missing kind", full + okHotel + ",kwentra,t-1,,,,,R1,10\n", 3},
		{"hotel missing source", full + "hotel,,t-1,Hotel,JP1,7,2261,,\n", 2},
		{"hotel missing source_hotel_ref", full + "hotel,kwentra,,Hotel,JP1,7,2261,,\n", 2},
		{"hotel missing name", full + "hotel,kwentra,t-1,,JP1,7,2261,,\n", 2},
		{"hotel missing target_hotel_code", full + "hotel,kwentra,t-1,Hotel,,7,2261,,\n", 2},
		{"room missing source", full + okHotel + "room,,t-1,,,,,R1,10\n", 3},
		{"room missing source_hotel_ref", full + okHotel + "room,kwentra,,,,,,R1,10\n", 3},
		{"room missing target_code", full + okHotel + "room,kwentra,t-1,,,,,,10\n", 3},
		{"room missing source_ref", full + okHotel + "room,kwentra,t-1,,,,,R1,\n", 3},
		{"board missing target_code", full + okHotel + "board,kwentra,t-1,,,,,,10\n", 3},
		{"board missing source_ref", full + okHotel + "board,kwentra,t-1,,,,,BB,\n", 3},
		{"name on room row", full + okHotel + "room,kwentra,t-1,Hotel,,,,R1,10\n", 3},
		{"target_hotel_code on board row", full + okHotel + "board,kwentra,t-1,,JP1,,,BB,10\n", 3},
		{"source setting on room row", full + okHotel + "room,kwentra,t-1,,,7,,R1,10\n", 3},
		{"target setting on board row", full + okHotel + "board,kwentra,t-1,,,,2261,BB,10\n", 3},
		{"target_code on hotel row", full + "hotel,kwentra,t-1,Hotel,JP1,7,2261,R1,\n", 2},
		{"source_ref on hotel row", full + "hotel,kwentra,t-1,Hotel,JP1,7,2261,,10\n", 2},
		{"duplicate hotel", full + okHotel + "hotel,kwentra,t-1,Hotel Again,JP2,,,,\n", 3},
		{"duplicate room map", full + okHotel + "room,kwentra,t-1,,,,,R1,10\nroom,kwentra,t-1,,,,,R1,11\n", 4},
		{"duplicate board map", full + okHotel + "board,kwentra,t-1,,,,,BB,10\nboard,kwentra,t-1,,,,,BB,10\n", 4},
		{"unknown column", "kind,source,source_hotel_ref,name,target_hotel_code,colour\nhotel,kwentra,t-1,Hotel,JP1,\n", 1},
		{"empty source key", "kind,source,source_hotel_ref,name,target_hotel_code,source.\nhotel,kwentra,t-1,Hotel,JP1,x\n", 1},
		{"empty target key", "kind,source,source_hotel_ref,name,target_hotel_code,target.\nhotel,kwentra,t-1,Hotel,JP1,\n", 1},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			wantProblemOn(t, parseErr(t, c.in), c.line)
		})
	}
}

func TestParseDuplicateDoesNotBlameFirst(t *testing.T) {
	in := "kind,source,source_hotel_ref,name,target_hotel_code,target_code,source_ref\n" +
		"hotel,kwentra,t-1,Hotel,JP1,,\n" +
		"room,kwentra,t-1,,,R1,10\n" +
		"hotel,kwentra,t-1,Hotel,JP1,,\n" +
		"room,kwentra,t-1,,,R1,10\n"
	p := parseErr(t, in)
	wantProblemOn(t, p, 4)
	wantProblemOn(t, p, 5)
	noProblemOn(t, p, 1)
}

func TestParseNotAProblem(t *testing.T) {
	// Same source_hotel_ref under two sources is two hotels; same ref in
	// different fields is fine.
	in := "kind,source,source_hotel_ref,name,target_hotel_code,target_code,source_ref\n" +
		"hotel,kwentra,t-1,Hotel,JP1,,\n" +
		"hotel,othersource,t-1,Hotel,JP2,,\n"
	hs, _ := parse(t, in)
	if len(hs) != 2 {
		t.Errorf("hotels = %+v; want 2 (the store, not the parser, rejects an unknown source)", hs)
	}
}

func TestParseAllProblemsAtOnce(t *testing.T) {
	in := "kind,source,source_hotel_ref,name,target_hotel_code,target_code,source_ref,colour\n" + // line 1: unknown column
		"hotel,kwentra,t-1,Hotel,JP1,,,\n" + // ok
		"hotel,kwentra,t-2,,JP2,,,\n" + // line 3: missing name
		"room,kwentra,t-1,,,R1,10,\n" + // ok
		"\n" +
		"villa,kwentra,t-1,,,R1,10,\n" + // line 6: bad kind
		"board,kwentra,t-1,,,BB,,\n" + // line 7: missing source_ref
		"room,kwentra,t-1,,,R1,12,\n" // line 8: duplicate map
	p := parseErr(t, in)
	for _, l := range []int{1, 3, 6, 7, 8} {
		wantProblemOn(t, p, l)
	}
	for _, l := range []int{2, 4, 5} {
		noProblemOn(t, p, l)
	}
}

func TestParseErrorMessage(t *testing.T) {
	build := func(n int) string {
		var b strings.Builder
		b.WriteString("kind,source,source_hotel_ref,name,target_hotel_code\n")
		for i := 0; i < n; i++ {
			fmt.Fprintf(&b, "hotel,kwentra,t-%d,,JP%d\n", i, i) // missing name only
		}
		return b.String()
	}
	t.Run("50 problems, no tail", func(t *testing.T) {
		_, _, err := onboard.Parse(strings.NewReader(build(50)))
		var pe *onboard.ParseError
		if !errors.As(err, &pe) {
			t.Fatalf("err = %v", err)
		}
		if len(pe.Problems) != 50 {
			t.Fatalf("%d problems; want 50 (one per bad row)", len(pe.Problems))
		}
		lines := strings.Split(strings.TrimRight(err.Error(), "\n"), "\n")
		for _, p := range pe.Problems {
			if !contains(lines, p) {
				t.Errorf("Error() has no line %q", p)
			}
		}
		if strings.Contains(err.Error(), "more") {
			t.Errorf("Error() mentions more problems with exactly 50:\n%s", err)
		}
	})
	t.Run("60 problems, first 50 and a tail", func(t *testing.T) {
		_, _, err := onboard.Parse(strings.NewReader(build(60)))
		var pe *onboard.ParseError
		if !errors.As(err, &pe) {
			t.Fatalf("err = %v", err)
		}
		if len(pe.Problems) != 60 {
			t.Fatalf("%d problems; want all 60", len(pe.Problems))
		}
		for i, p := range pe.Problems {
			if want := "line " + strconv.Itoa(i+2) + ":"; !strings.HasPrefix(p, want) {
				t.Errorf("problem %d = %q; want prefix %q (file order)", i, p, want)
			}
		}
		msg := err.Error()
		lines := strings.Split(strings.TrimRight(msg, "\n"), "\n")
		for _, p := range pe.Problems[:50] {
			if !contains(lines, p) {
				t.Errorf("Error() has no line %q", p)
			}
		}
		for _, p := range pe.Problems[50:] {
			if contains(lines, p) {
				t.Errorf("Error() lists problem %q beyond the first 50", p)
			}
		}
		last := lines[len(lines)-1]
		if !strings.Contains(last, "10") || !strings.Contains(last, "more") {
			t.Errorf("last line of Error() = %q; want it to say 10 more", last)
		}
		if len(lines) > 52 {
			t.Errorf("Error() has %d lines; want at most 50 problems, a tail and an optional heading", len(lines))
		}
	})
}

func contains(lines []string, s string) bool {
	for _, l := range lines {
		if strings.TrimSpace(l) == s {
			return true
		}
	}
	return false
}

func TestParseNoHeader(t *testing.T) {
	for name, in := range map[string]string{
		"empty":        "",
		"only newline": "\n\n",
	} {
		t.Run(name, func(t *testing.T) {
			if _, _, err := onboard.Parse(strings.NewReader(in)); err == nil {
				t.Error("Parse accepted a file without a header row")
			}
		})
	}
	// A data row used as header: every cell is an unknown column.
	p := parseErr(t, "hotel,kwentra,t-1,Hotel,JP1\n")
	wantProblemOn(t, p, 1)
}
