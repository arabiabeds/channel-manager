package kwentra

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/url"
	"strconv"
	"strings"
)

const (
	pageSize = 100
	maxPages = 50

	pathChannels     = "/api/core/channelprofile/"
	pathRoomTypes    = "/api/reservation/roomtype/"
	pathProfiles     = "/api/core/individualprofile/v3/"
	pathReservations = "/api/reservation/individualreservation/v2/"
	pathChangeState  = "/api/reservation/individualreservation/%d/change_state/" // no /v2/
)

var reservationIncludes = []string{"confirmation_number", "state.name"}

// list reads every page of a list endpoint (page, page_size=100) until next is
// null, counting pages itself: the next URL is never requested.
func (c *Client) list(ctx context.Context, path string, q url.Values, key string) ([]json.RawMessage, error) {
	var items []json.RawMessage
	for page := 1; page <= maxPages; page++ {
		pq := url.Values{}
		for k, v := range q {
			pq[k] = v
		}
		pq.Set("page", strconv.Itoa(page))
		pq.Set("page_size", strconv.Itoa(pageSize))
		body, err := c.do(ctx, http.MethodGet, path, pq, nil, false)
		if err != nil {
			return nil, err
		}
		var p struct {
			Next    json.RawMessage            `json:"next"`
			Results map[string]json.RawMessage `json:"results"`
		}
		if err := json.Unmarshal(body, &p); err != nil || p.Results == nil {
			return nil, &Error{Kind: KindUnavailable, Status: http.StatusOK, Message: "list answer is not readable"}
		}
		var got []json.RawMessage
		if raw, ok := p.Results[key]; ok {
			if err := json.Unmarshal(raw, &got); err != nil {
				return nil, &Error{Kind: KindUnavailable, Status: http.StatusOK, Message: "list " + key + " is not readable"}
			}
		}
		items = append(items, got...)
		if n := strings.TrimSpace(string(p.Next)); n == "" || n == "null" || n == `""` {
			return items, nil
		}
	}
	return nil, &Error{Kind: KindRejected, Status: http.StatusOK, Message: fmt.Sprintf("list has more than %d pages", maxPages)}
}

// Channels lists the hotel's channels.
func (c *Client) Channels(ctx context.Context) ([]Channel, error) {
	items, err := c.list(ctx, pathChannels, url.Values{"include[]": {"name"}}, "channel_profiles")
	if err != nil {
		return nil, err
	}
	out := make([]Channel, 0, len(items))
	for _, raw := range items {
		var w struct {
			ID   int64  `json:"id"`
			Name string `json:"name"`
		}
		if err := json.Unmarshal(raw, &w); err != nil {
			return nil, &Error{Kind: KindUnavailable, Message: "channel is not readable"}
		}
		out = append(out, Channel{ID: w.ID, Name: w.Name})
	}
	return out, nil
}

// RoomTypes lists the hotel's room types with the occupancies they accept.
func (c *Client) RoomTypes(ctx context.Context) ([]RoomType, error) {
	q := url.Values{"include[]": {"code", "room_type", "description", "roomtypeoccupancy_set"}}
	items, err := c.list(ctx, pathRoomTypes, q, "room_types")
	if err != nil {
		return nil, err
	}
	out := make([]RoomType, 0, len(items))
	for _, raw := range items {
		var w struct {
			ID          int64           `json:"id"`
			Code        string          `json:"code"`
			Name        string          `json:"room_type"`
			Description string          `json:"description"`
			Occupancies []wireOccupancy `json:"roomtypeoccupancy_set"`
		}
		if err := json.Unmarshal(raw, &w); err != nil {
			return nil, &Error{Kind: KindUnavailable, Message: "room type is not readable"}
		}
		rt := RoomType{ID: w.ID, Code: w.Code, Name: w.Name, Description: w.Description}
		for _, o := range w.Occupancies {
			rt.Occupancies = append(rt.Occupancies, Occupancy{Adults: o.Adults, Children: o.Children})
		}
		out = append(out, rt)
	}
	return out, nil
}

// CreateProfile creates a guest profile and returns its id. A KindAmbiguous
// error means the profile may exist; a profile alone is harmless to repeat.
func (c *Client) CreateProfile(ctx context.Context, p Profile) (int64, error) {
	if e := p.validate(); e != nil {
		return 0, e
	}
	body := struct {
		FirstName   string `json:"first_name"`
		LastName    string `json:"last_name"`
		Email       string `json:"email,omitempty"`
		Mobile      string `json:"mobile,omitempty"`
		Nationality string `json:"nationality,omitempty"`
		Gender      string `json:"gender,omitempty"`
	}{p.FirstName, p.LastName, p.Email, p.Mobile, strings.ToUpper(p.Nationality), p.Gender}
	resp, err := c.do(ctx, http.MethodPost, pathProfiles, nil, body, true)
	if err != nil {
		return 0, err
	}
	var out struct {
		Profile struct {
			ID int64 `json:"id"`
		} `json:"individual_profile"`
	}
	if json.Unmarshal(resp, &out) != nil || out.Profile.ID <= 0 {
		return 0, &Error{Kind: KindAmbiguous, Status: http.StatusOK, Message: "profile answer carries no id"}
	}
	return out.Profile.ID, nil
}

// CreateReservation books a reservation (updated_on is sent as null). After
// KindAmbiguous call FindByVoucher before sending again.
func (c *Client) CreateReservation(ctx context.Context, r Reservation) (Booked, error) {
	if e := r.validate(); e != nil {
		return Booked{}, e
	}
	return c.writeReservation(ctx, http.MethodPost, pathReservations, r.wire(nil))
}

// UpdateReservation replaces a reservation. updatedOn is the reservation's
// UpdatedOn exactly as last returned; it is sent verbatim.
func (c *Client) UpdateReservation(ctx context.Context, id int64, updatedOn string, r Reservation) (Booked, error) {
	if id <= 0 {
		return Booked{}, invalid("reservation id is required")
	}
	if updatedOn == "" {
		return Booked{}, invalid("updatedOn is required")
	}
	if e := r.validate(); e != nil {
		return Booked{}, e
	}
	return c.writeReservation(ctx, http.MethodPut, pathReservations+strconv.FormatInt(id, 10)+"/", r.wire(&updatedOn))
}

func (c *Client) writeReservation(ctx context.Context, method, path string, body wireReservation) (Booked, error) {
	resp, err := c.do(ctx, method, path, nil, body, true)
	if err != nil {
		return Booked{}, err
	}
	b, err := decodeBooked(resp)
	if err != nil || b.ID <= 0 {
		// Kwentra answered 2xx: the write took effect but we cannot read it.
		return Booked{}, &Error{Kind: KindAmbiguous, Status: http.StatusOK, Message: "reservation answer is not readable"}
	}
	return b, nil
}

// GetReservation reads one reservation.
func (c *Client) GetReservation(ctx context.Context, id int64) (Booked, error) {
	if id <= 0 {
		return Booked{}, invalid("reservation id is required")
	}
	resp, err := c.do(ctx, http.MethodGet, pathReservations+strconv.FormatInt(id, 10)+"/",
		url.Values{"include[]": reservationIncludes}, nil, false)
	if err != nil {
		return Booked{}, err
	}
	b, err := decodeBooked(resp)
	if err != nil {
		return Booked{}, &Error{Kind: KindUnavailable, Status: http.StatusOK, Message: "reservation answer is not readable"}
	}
	return b, nil
}

// FindByVoucher lists the reservations of a channel with this voucher_no.
func (c *Client) FindByVoucher(ctx context.Context, channel int64, voucherNo string) ([]Booked, error) {
	if channel <= 0 || voucherNo == "" {
		return nil, invalid("channel and voucherNo are required")
	}
	q := url.Values{
		"filter{channel}":    {strconv.FormatInt(channel, 10)},
		"filter{voucher_no}": {voucherNo},
		"include[]":          reservationIncludes,
	}
	items, err := c.list(ctx, pathReservations, q, "reservations")
	if err != nil {
		return nil, err
	}
	var out []Booked
	for _, raw := range items {
		b, err := decodeBookedObject(raw)
		if err != nil {
			return nil, &Error{Kind: KindUnavailable, Status: http.StatusOK, Message: "reservation is not readable"}
		}
		if b.VoucherNo != "" && b.VoucherNo != voucherNo {
			continue // the filter may match loosely
		}
		out = append(out, b)
	}
	return out, nil
}

// Cancel cancels an Expected reservation. reason is required.
func (c *Client) Cancel(ctx context.Context, id int64, reason string) error {
	if id <= 0 {
		return invalid("reservation id is required")
	}
	if strings.TrimSpace(reason) == "" {
		return invalid("cancellation reason is required")
	}
	body := map[string]string{"state": StateCanceled, "reason": reason}
	_, err := c.do(ctx, http.MethodPatch, fmt.Sprintf(pathChangeState, id), nil, body, true)
	return err
}
