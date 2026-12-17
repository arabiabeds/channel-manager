-- +goose Up

-- true while the service holds the hotel's sale closed in the booking engine
-- because its relay was switched off with close (see README, Stop sale). Set
-- and cleared only by the service, in the same transaction as the switch. No
-- check against enabled: a switch-on by SQL leaves both true until the
-- service reopens the sale.
ALTER TABLE channel_manager.hotels ADD COLUMN sale_closed boolean NOT NULL DEFAULT false;

-- +goose Down
ALTER TABLE channel_manager.hotels DROP COLUMN sale_closed;
