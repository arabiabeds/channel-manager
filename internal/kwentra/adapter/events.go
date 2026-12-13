package adapter

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"time"

	"github.com/arabiabeds/channel-manager/internal/events"
)

// Events reads Kwentra webhook bodies.
type Events struct{}

var _ events.Source = Events{}

func decodeObject(body []byte, v any) error {
	dec := json.NewDecoder(bytes.NewReader(body))
	dec.UseNumber()
	return dec.Decode(v)
}

func idText(v any) string {
	switch x := v.(type) {
	case string:
		return x
	case json.Number:
		return x.String()
	}
	return ""
}

// Envelope implements events.Source.
func (Events) Envelope(body []byte) (events.Envelope, error) {
	var e struct {
		EventID   any    `json:"event_id"`
		TenantID  any    `json:"tenant_id"`
		DataType  string `json:"data_type"`
		EventTime string `json:"event_time"`
	}
	if err := decodeObject(body, &e); err != nil {
		return events.Envelope{}, errors.New("body is not a JSON object")
	}
	tenant, ok := e.TenantID.(json.Number)
	id := idText(e.EventID)
	if id == "" || !ok {
		return events.Envelope{}, errors.New("event_id or tenant_id is missing")
	}
	env := events.Envelope{EventID: id, HotelRef: tenant.String(), DataType: e.DataType}
	if t, err := time.Parse(time.RFC3339, e.EventTime); err == nil {
		env.EventTime = t
	}
	return env, nil
}

type availItem struct {
	From    string      `json:"from_date"`
	To      string      `json:"to_date"`
	Avail   json.Number `json:"avail"`
	Room    json.Number `json:"room_type"`
	Channel json.Number `json:"channel"`
}

type rateItem struct {
	ID       json.Number   `json:"id"`
	Rate     json.Number   `json:"rate"`
	Rooms    []json.Number `json:"room_types"`
	Start    string        `json:"start_date"`
	End      string        `json:"end_date"`
	A1       json.Number   `json:"rate_for_1_adult"`
	A2       json.Number   `json:"_2_adults"`
	A3       json.Number   `json:"_3_adults"`
	A4       json.Number   `json:"_4_adults"`
	A5       json.Number   `json:"_5_adults"`
	A6       json.Number   `json:"_6_adults"`
	C1       json.Number   `json:"child_range_1"`
	C2       json.Number   `json:"child_range_2"`
	C3       json.Number   `json:"child_range_3"`
	Channels []json.Number `json:"channels"`
	Currency string        `json:"currency"`
}

func amount(n json.Number) string {
	if n == "" {
		return "0"
	}
	return n.String()
}

// Changes implements events.Source.
func (Events) Changes(body, settingsJSON []byte) (events.Changes, error) {
	var env struct {
		DataType string          `json:"data_type"`
		Data     json.RawMessage `json:"data"`
	}
	if err := decodeObject(body, &env); err != nil {
		return events.Changes{}, errors.New("body is not a JSON object")
	}
	if env.DataType != "availability" && env.DataType != "rate_plans" {
		return events.Changes{}, nil
	}
	var cfg settings
	if err := json.Unmarshal(settingsJSON, &cfg); err != nil {
		return events.Changes{}, errors.New("source_settings is not a JSON object")
	}
	if cfg.ChannelID <= 0 {
		return events.Changes{}, errors.New("source_settings: channel_id is required")
	}
	var out events.Changes
	switch env.DataType {
	case "availability":
		var d struct {
			Items []availItem `json:"inventory_counts"`
		}
		if err := decodeObject(env.Data, &d); err != nil {
			return events.Changes{}, fmt.Errorf("data: %w", err)
		}
		for _, it := range d.Items {
			if ch, err := it.Channel.Int64(); err != nil || ch != cfg.ChannelID {
				continue
			}
			n, err := it.Avail.Int64()
			if err != nil || n < 0 || n > 1<<31-1 || it.Room == "" || it.From == "" || it.To == "" {
				return events.Changes{}, errors.New("availability item is incomplete or invalid")
			}
			out.Avail = append(out.Avail, events.AvailChange{RoomRef: it.Room.String(), From: it.From, To: it.To, Avail: int(n)})
		}
	case "rate_plans":
		var d struct {
			Rates []rateItem `json:"rates"`
		}
		if err := decodeObject(env.Data, &d); err != nil {
			return events.Changes{}, fmt.Errorf("data: %w", err)
		}
		for _, it := range d.Rates {
			ours := false
			for _, c := range it.Channels {
				if v, err := c.Int64(); err == nil && v == cfg.ChannelID {
					ours = true
				}
			}
			if !ours {
				continue
			}
			if it.Rate == "" || it.Currency == "" || it.Start == "" || it.End == "" || len(it.Rooms) == 0 {
				return events.Changes{}, errors.New("rate item is incomplete")
			}
			for _, room := range it.Rooms {
				out.Rates = append(out.Rates, events.RateChange{
					RateRef: it.Rate.String(), RoomRef: room.String(), From: it.Start, To: it.End, Currency: it.Currency,
					Adults: [6]string{amount(it.A1), amount(it.A2), amount(it.A3), amount(it.A4), amount(it.A5), amount(it.A6)},
					Child:  [3]string{amount(it.C1), amount(it.C2), amount(it.C3)},
				})
			}
		}
	}
	return out, nil
}
