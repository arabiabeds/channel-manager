// Package reader follows the Juniper booking archive and records the rooms of
// connected hotels in channel_manager.reservations.
package reader

import "github.com/arabiabeds/channel-manager/internal/juniper"

// RoomState is one room of a booking as it should exist at the source.
type RoomState struct {
	HotelID   int64
	LineID    string
	RoomIndex int    // position in the line's roomlist, from 0
	Status    string // "active", "cancelled" or "" (neither)
	Desired   Desired
}

// Holder is the booking's lead guest.
type Holder struct {
	First   string `json:"first"`
	Last    string `json:"last"`
	Email   string `json:"email"`
	Phone   string `json:"phone"`
	Country string `json:"country"`
}

// Desired is the room as the booking engine describes it.
type Desired struct {
	RoomCode     string  `json:"room_code"`
	BoardCode    string  `json:"board_code"`
	ContractID   string  `json:"contract_id"`
	CheckIn      string  `json:"check_in"`
	CheckOut     string  `json:"check_out"`
	Guests       []Guest `json:"guests"`
	Holder       Holder  `json:"holder"`
	NetCost      string  `json:"net_cost"` // of the whole line
	CostCurrency string  `json:"cost_currency"`
	LineRooms    int     `json:"line_rooms"` // number of rooms in the line
}

// Guest is one guest of a room.
type Guest struct {
	First string `json:"first"`
	Last  string `json:"last"`
	Type  string `json:"type"`
	Age   *int   `json:"age"`
}

// Rooms derives the room states of the booking for the hotels in hotelIDs
// (key: Juniper JPCode -> hotels.id). Rooms of other hotels are left out.
func Rooms(b juniper.Booking, hotelIDs map[string]int64) []RoomState {
	var out []RoomState
	h := Holder(b.Holder)
	for _, l := range b.Lines {
		status := ""
		switch {
		case l.Cancelled:
			status = "cancelled"
		case l.Status == "OK":
			status = "active"
		}
		var flat []juniper.RoomPax
		for _, r := range l.Rooms {
			flat = append(flat, r.Paxes...)
		}
		ages := len(flat) == len(l.Paxes)
		for i := 0; ages && i < len(flat); i++ {
			ages = flat[i].Type == l.Paxes[i].Type
		}
		pos := 0 // position in flat
		for idx, r := range l.Rooms {
			start := pos
			pos += len(r.Paxes)
			id, ok := hotelIDs[r.HotelCode]
			if !ok {
				continue
			}
			guests := make([]Guest, 0, len(r.Paxes))
			for i, p := range r.Paxes {
				g := Guest{First: p.First, Last: p.Last, Type: p.Type}
				if ages {
					g.Age = l.Paxes[start+i].Age
				}
				guests = append(guests, g)
			}
			out = append(out, RoomState{
				HotelID: id, LineID: l.ID, RoomIndex: idx, Status: status,
				Desired: Desired{
					RoomCode: r.RoomCode, BoardCode: r.BoardCode, ContractID: r.CostContractID,
					CheckIn: l.CheckIn, CheckOut: l.CheckOut, Guests: guests, Holder: h,
					NetCost: l.NetCost, CostCurrency: l.CostCurrency, LineRooms: len(l.Rooms),
				},
			})
		}
	}
	return out
}
