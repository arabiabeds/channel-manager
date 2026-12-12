-- +goose Up

-- Non-secret values the booking engine side needs for this hotel
-- (Juniper: {"hotel_id": 2261, "contract_type": "Allotment"}).
ALTER TABLE channel_manager.hotels
    ADD COLUMN target_settings jsonb NOT NULL DEFAULT '{}' CHECK (jsonb_typeof(target_settings) = 'object');

-- Nights this service has closed, or closed and reopened, in the booking
-- engine. A night that is not here was never touched by the service and is
-- never reopened by it.
CREATE TABLE channel_manager.stop_sale_days (
    hotel_id         bigint  NOT NULL REFERENCES channel_manager.hotels (id),
    target_room_code text    NOT NULL,
    night            date    NOT NULL,
    closed           boolean NOT NULL,               -- what the booking engine should have
    applied_closed   boolean,                        -- what was last written there; NULL = nothing written yet
    reason           text    NOT NULL,               -- why closed was last set
    changed_at       timestamptz NOT NULL DEFAULT now(),
    attempts         integer     NOT NULL DEFAULT 0,
    next_attempt_at  timestamptz NOT NULL DEFAULT now(),
    PRIMARY KEY (hotel_id, target_room_code, night)
);

-- Things a person must look at. One open row per subject; a repeat only
-- updates last_at, count and detail.
CREATE TABLE channel_manager.incidents (
    id           bigint GENERATED ALWAYS AS IDENTITY PRIMARY KEY,
    kind         text   NOT NULL,                    -- relay_blocked, hotel_disabled, booking_unreadable, stop_sale_failed
    priority     text   NOT NULL CHECK (priority IN ('high', 'normal')),
    hotel_id     bigint REFERENCES channel_manager.hotels (id),
    booking_code text,
    seq          integer,
    detail       text   NOT NULL,
    first_at     timestamptz NOT NULL DEFAULT now(),
    last_at      timestamptz NOT NULL DEFAULT now(),
    count        integer     NOT NULL DEFAULT 1,
    resolved_at  timestamptz                         -- set by a person, or by the service when the cause is gone
);

CREATE UNIQUE INDEX incidents_open_idx ON channel_manager.incidents
    (kind, COALESCE(hotel_id, 0), COALESCE(booking_code, ''), COALESCE(seq, 0))
    WHERE resolved_at IS NULL;

-- +goose Down
DROP TABLE channel_manager.incidents;
DROP TABLE channel_manager.stop_sale_days;
ALTER TABLE channel_manager.hotels DROP COLUMN target_settings;
