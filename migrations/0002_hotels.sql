-- +goose Up
CREATE TABLE channel_manager.hotels (
    id                     bigint  GENERATED ALWAYS AS IDENTITY PRIMARY KEY,
    name                   text    NOT NULL,                 -- for people; never used for matching
    source                 text    NOT NULL CHECK (source IN ('kwentra')),  -- adapter code; extend the list when an adapter is added
    source_hotel_ref       text    NOT NULL CHECK (source_hotel_ref <> ''), -- the source's hotel id as text (Kwentra: tenant_id)
    target_hotel_code      text    NOT NULL CHECK (target_hotel_code <> ''),-- the hotel's code in the booking engine (Juniper hotel code)
    source_settings        jsonb   NOT NULL DEFAULT '{}' CHECK (jsonb_typeof(source_settings) = 'object'), -- non-secret, adapter-specific
    source_credentials_enc bytea,                            -- sealed by the set-credentials command; never written by hand
    enabled                boolean NOT NULL DEFAULT false,   -- false = nothing is relayed for this hotel
    created_at             timestamptz NOT NULL DEFAULT now(),
    UNIQUE (source, source_hotel_ref),
    UNIQUE (target_hotel_code),
    CHECK (NOT enabled OR source_credentials_enc IS NOT NULL)
);

COMMENT ON TABLE channel_manager.hotels IS
    'One row per hotel connected through a source system. Rows are added by SQL; see README, Onboarding a hotel.';

-- Several target rooms may point at one source room (the target sells it under
-- more than one code); one target room never maps to two source rooms.
CREATE TABLE channel_manager.room_maps (
    hotel_id         bigint NOT NULL REFERENCES channel_manager.hotels (id) ON DELETE CASCADE,
    target_room_code text   NOT NULL CHECK (target_room_code <> ''),  -- Juniper room type code (typeroom)
    source_room_ref  text   NOT NULL CHECK (source_room_ref <> ''),   -- the source's room type id as text
    PRIMARY KEY (hotel_id, target_room_code)
);

CREATE INDEX room_maps_source_idx ON channel_manager.room_maps (hotel_id, source_room_ref);

-- Which source rate plan a booking is entered under, chosen by the board the
-- target sold.
CREATE TABLE channel_manager.rate_maps (
    hotel_id          bigint NOT NULL REFERENCES channel_manager.hotels (id) ON DELETE CASCADE,
    target_board_code text   NOT NULL CHECK (target_board_code <> ''), -- Juniper board type code, e.g. SA, AD, MP
    source_rate_ref   text   NOT NULL CHECK (source_rate_ref <> ''),   -- the source's rate plan id as text
    PRIMARY KEY (hotel_id, target_board_code)
);

-- +goose Down
DROP TABLE channel_manager.rate_maps;
DROP TABLE channel_manager.room_maps;
DROP TABLE channel_manager.hotels;
