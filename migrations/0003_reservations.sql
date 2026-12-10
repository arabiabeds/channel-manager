-- +goose Up

-- Where the booking reader stands in the booking archive (raw.jpr_bookings,
-- written by data-sync). One row, created on the first run.
CREATE TABLE channel_manager.booking_cursor (
    id           boolean     PRIMARY KEY DEFAULT true CHECK (id),
    fetched_at   timestamptz NOT NULL,
    booking_code text        NOT NULL
);

-- One row per room of a booking engine booking that belongs to a connected
-- hotel. desired is what the booking engine says the room should be; the relay
-- compares it with what it has applied at the source.
CREATE TABLE channel_manager.reservations (
    booking_code    text    NOT NULL,                 -- Juniper locator
    seq             integer NOT NULL CHECK (seq > 0), -- per booking, never reused; with booking_code it forms our reference at the source
    hotel_id        bigint  NOT NULL REFERENCES channel_manager.hotels (id),
    line_id         text    NOT NULL,                 -- Juniper IdBookLine
    room_index      integer NOT NULL CHECK (room_index >= 0), -- position of the room inside the line
    desired         jsonb   NOT NULL,                 -- the room as last read from the booking engine
    desired_status  text    NOT NULL CHECK (desired_status IN ('active', 'cancelled')),
    desired_at      timestamptz NOT NULL DEFAULT now(), -- when desired or desired_status last changed
    created_at      timestamptz NOT NULL DEFAULT now(),
    PRIMARY KEY (booking_code, seq),
    UNIQUE (booking_code, line_id, room_index)
);

-- +goose Down
DROP TABLE channel_manager.reservations;
DROP TABLE channel_manager.booking_cursor;
