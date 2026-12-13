-- +goose Up

-- Availability as last pushed by the source, one row per room type and night.
-- A night that was never pushed has no row: unknown, not zero.
CREATE TABLE channel_manager.ari_avail (
    hotel_id        bigint  NOT NULL REFERENCES channel_manager.hotels (id),
    source_room_ref text    NOT NULL,
    night           date    NOT NULL,
    avail           integer NOT NULL CHECK (avail >= 0),
    event_time      timestamptz NOT NULL,   -- the source's time of the event that set this value; an older event never overwrites it
    PRIMARY KEY (hotel_id, source_room_ref, night)
);

-- Rates as last pushed by the source, one row per rate plan, room type and
-- night. Amounts are per room per night for that many adults, and per child
-- per night for each of the source's child age ranges; 0 = no price.
CREATE TABLE channel_manager.ari_rates (
    hotel_id        bigint  NOT NULL REFERENCES channel_manager.hotels (id),
    source_rate_ref text    NOT NULL,
    source_room_ref text    NOT NULL,
    night           date    NOT NULL,
    currency        text    NOT NULL,
    adults_1 numeric NOT NULL, adults_2 numeric NOT NULL, adults_3 numeric NOT NULL,
    adults_4 numeric NOT NULL, adults_5 numeric NOT NULL, adults_6 numeric NOT NULL,
    child_1  numeric NOT NULL, child_2  numeric NOT NULL, child_3  numeric NOT NULL,
    event_time      timestamptz NOT NULL,
    PRIMARY KEY (hotel_id, source_rate_ref, source_room_ref, night)
);

CREATE INDEX inbound_events_pending_idx ON channel_manager.inbound_events (received_at)
    WHERE applied_at IS NULL;

-- +goose Down
DROP INDEX channel_manager.inbound_events_pending_idx;
DROP TABLE channel_manager.ari_rates;
DROP TABLE channel_manager.ari_avail;
