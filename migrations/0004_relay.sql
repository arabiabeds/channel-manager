-- +goose Up

-- The source's session tokens, sealed like the credentials. Written by the
-- service only.
ALTER TABLE channel_manager.hotels ADD COLUMN source_tokens_enc bytea;

-- What the relay has done at the source for each room.
ALTER TABLE channel_manager.reservations
    ADD COLUMN applied            jsonb,        -- the desired value last applied at the source; NULL = nothing applied yet
    ADD COLUMN applied_status     text CHECK (applied_status IN ('active', 'cancelled')),
    ADD COLUMN source_ref         text,         -- the reservation's id at the source
    ADD COLUMN source_state       jsonb,        -- adapter-specific memory (e.g. the guest profile id)
    ADD COLUMN attempts           integer     NOT NULL DEFAULT 0,     -- failed tries since the last success
    ADD COLUMN next_attempt_at    timestamptz NOT NULL DEFAULT now(),
    ADD COLUMN blocked_desired_at timestamptz,  -- = desired_at of the version a person must look at; the relay leaves the row alone until desired changes
    ADD COLUMN blocked_reason     text,
    ADD CHECK ((blocked_desired_at IS NULL) = (blocked_reason IS NULL));

COMMENT ON COLUMN channel_manager.reservations.blocked_desired_at IS
    'Set when the relay cannot apply this version without a person. To retry after fixing the cause: SET blocked_desired_at = NULL, blocked_reason = NULL.';

-- +goose Down
ALTER TABLE channel_manager.reservations
    DROP COLUMN applied, DROP COLUMN applied_status, DROP COLUMN source_ref, DROP COLUMN source_state,
    DROP COLUMN attempts, DROP COLUMN next_attempt_at, DROP COLUMN blocked_desired_at, DROP COLUMN blocked_reason;
ALTER TABLE channel_manager.hotels DROP COLUMN source_tokens_enc;
