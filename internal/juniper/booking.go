// Package juniper parses Juniper booking archive XML.
package juniper

import (
	"bytes"
	"encoding/xml"
	"errors"
	"fmt"
	"strconv"
	"strings"
	"time"
)

// Booking is one Juniper booking.
type Booking struct {
	Code   string // Booking@BookingCode
	Status string // Booking@Status
	Holder Holder
	Lines  []Line
}

// Holder is the booking's lead guest.
type Holder struct{ First, Last, Email, Phone, Country string }

// Line is one booking line.
type Line struct {
	ID           string // Line@IdBookLine
	Status       string // Line@Status
	Cancelled    bool   // Line@LineCancelled is "True"
	CheckIn      string // YYYY-MM-DD
	CheckOut     string // YYYY-MM-DD
	NetCost      string // NetCostLine, as written
	CostCurrency string
	Paxes        []LinePax // Line>Paxes>Pax
	Rooms        []Room    // Line>roomlist>room
}

// LinePax is a passenger of the line, with age.
type LinePax struct {
	Type string // "adult", "child", "baby" or ""
	Age  *int   // nil when empty or not an integer
}

// Room is one room of a line.
type Room struct {
	HotelCode      string // JPCode
	RoomCode       string // typeroom
	BoardCode      string // boardtype@type
	CostContractID string // first contract with issalescontract="false"
	Paxes          []RoomPax
}

// RoomPax is a guest of a room.
type RoomPax struct{ First, Last, Type string }

type xBooking struct {
	XMLName xml.Name `xml:"Booking"`
	Code    string   `xml:"BookingCode,attr"`
	Status  string   `xml:"Status,attr"`
	Holder  struct {
		First   string `xml:"NameHolder"`
		Last    string `xml:"LastName"`
		Email   string `xml:"Email"`
		Phone   string `xml:"Phone1"`
		Country string `xml:"Country"`
	} `xml:"Holder"`
	Lines []struct {
		ID        string `xml:"IdBookLine,attr"`
		Status    string `xml:"Status,attr"`
		Cancelled string `xml:"LineCancelled,attr"`
		Begin     string `xml:"BeginTravelDate"`
		End       string `xml:"EndTravelDate"`
		NetCost   string `xml:"NetCostLine"`
		Currency  string `xml:"CostCurrency"`
		Paxes     []struct {
			Type string `xml:"TipPax"`
			Age  string `xml:"Age"`
		} `xml:"Paxes>Pax"`
		Rooms []struct {
			HotelCode string `xml:"JPCode"`
			RoomCode  string `xml:"typeroom"`
			Board     struct {
				Type string `xml:"type,attr"`
			} `xml:"boardtype"`
			Paxes []struct {
				First string `xml:"name"`
				Last  string `xml:"lastname"`
				Type  string `xml:"typepax"`
			} `xml:"paxes>pax"`
			Contracts []struct {
				ID    string `xml:"id,attr"`
				Sales string `xml:"issalescontract,attr"`
			} `xml:"contracts>contract"`
		} `xml:"roomlist>room"`
	} `xml:"Lines>Line"`
}

// ParseBooking parses one <Booking> document. Errors never include payload
// content other than the booking code and line id.
func ParseBooking(payload []byte) (Booking, error) {
	var x xBooking
	if err := xml.NewDecoder(bytes.NewReader(payload)).Decode(&x); err != nil {
		return Booking{}, errors.New("juniper: payload is not a valid Booking document")
	}
	t := strings.TrimSpace
	b := Booking{Code: t(x.Code), Status: t(x.Status)}
	if b.Code == "" {
		return Booking{}, errors.New("juniper: booking has no BookingCode")
	}
	b.Holder = Holder{t(x.Holder.First), t(x.Holder.Last), t(x.Holder.Email), t(x.Holder.Phone), t(x.Holder.Country)}
	for _, xl := range x.Lines {
		l := Line{
			ID:           t(xl.ID),
			Status:       t(xl.Status),
			Cancelled:    strings.EqualFold(t(xl.Cancelled), "true"),
			NetCost:      t(xl.NetCost),
			CostCurrency: t(xl.Currency),
		}
		var err error
		if l.CheckIn, err = day(xl.Begin); err != nil {
			return Booking{}, fmt.Errorf("juniper: booking %s line %s: bad BeginTravelDate", b.Code, l.ID)
		}
		if l.CheckOut, err = day(xl.End); err != nil {
			return Booking{}, fmt.Errorf("juniper: booking %s line %s: bad EndTravelDate", b.Code, l.ID)
		}
		for _, p := range xl.Paxes {
			lp := LinePax{}
			switch t(p.Type) {
			case "0":
				lp.Type = "adult"
			case "1":
				lp.Type = "child"
			case "2":
				lp.Type = "baby"
			}
			if n, err := strconv.Atoi(t(p.Age)); err == nil {
				lp.Age = &n
			}
			l.Paxes = append(l.Paxes, lp)
		}
		for _, xr := range xl.Rooms {
			r := Room{HotelCode: t(xr.HotelCode), RoomCode: t(xr.RoomCode), BoardCode: t(xr.Board.Type)}
			for _, c := range xr.Contracts {
				if strings.EqualFold(t(c.Sales), "false") {
					r.CostContractID = t(c.ID)
					break
				}
			}
			for _, p := range xr.Paxes {
				r.Paxes = append(r.Paxes, RoomPax{t(p.First), t(p.Last), strings.ToLower(t(p.Type))})
			}
			l.Rooms = append(l.Rooms, r)
		}
		b.Lines = append(b.Lines, l)
	}
	return b, nil
}

// day returns the leading YYYY-MM-DD of s.
func day(s string) (string, error) {
	s = strings.TrimSpace(s)
	if len(s) < 10 {
		return "", errors.New("short")
	}
	if _, err := time.Parse("2006-01-02", s[:10]); err != nil {
		return "", err
	}
	return s[:10], nil
}
