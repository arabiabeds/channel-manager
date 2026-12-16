// Package events receives the source's webhooks from Push Hub, stores them and
// applies them to the availability and rate tables and to stop sale.
package events

import "time"

// Envelope is what every event of a source carries.
type Envelope struct {
	EventID, HotelRef, DataType string
	EventTime                   time.Time // zero when absent or unparseable
}

// AvailChange sets the availability of one source room for From..To inclusive (YYYY-MM-DD).
type AvailChange struct {
	RoomRef  string
	From, To string
	Avail    int
}

// RateChange sets the rate of one source rate plan and room for From..To
// inclusive. Amounts are decimal strings exactly as sent.
type RateChange struct {
	RateRef, RoomRef string
	From, To         string
	Currency         string
	Adults           [6]string
	Child            [3]string
}

// Changes is what one event changes for our channel.
type Changes struct {
	Avail []AvailChange
	Rates []RateChange
}

// Source reads one source system's events.
type Source interface {
	// Envelope errors when the body is not this source's event at all.
	Envelope(body []byte) (Envelope, error)
	// Changes returns only our channel's items; settings is hotels.source_settings.
	// An unknown data_type gives empty Changes and a nil error.
	Changes(body []byte, settings []byte) (Changes, error)
}
