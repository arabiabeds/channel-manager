# channel-manager

Channel manager for ArabiaBeds: connects hotel property management systems (sources) to the sales channels that sell their rooms (targets).

It receives rates and availability pushed by a source, keeps them in its own database, applies them to a target, and relays the target's bookings back to the source as reservations.

The first source is the Kwentra PMS (through the internal webhook forwarder, Push Hub) and the first target is the Juniper booking engine. Each source and each target is an adapter behind a shared core, so more of either can be added later.

This repository currently holds the service skeleton: config, database pool, migrations, secrets helper and health endpoints.

## Subcommands

- `serve` (default): run the HTTP server (`GET /healthz`, `GET /readyz`).
- `migrate`: apply migrations; needs only `DATABASE_URL`.
- `set-credentials <hotel-id>`: read a hotel's source credentials (a JSON object) from stdin and store them encrypted; needs `DATABASE_URL` and `SECRETS_KEY`.
- `healthcheck`: GET `/healthz` on loopback and exit 0 on 200, else 1; needs only `HTTP_ADDR`.

## Environment

| Variable | Required | Default | Meaning |
|---|---|---|---|
| `DATABASE_URL` | yes | | Postgres URL. Behind pgbouncer add `default_query_exec_mode=exec`. |
| `SECRETS_KEY` | yes | | base64 of 32 bytes (`openssl rand -base64 32`). |
| `HTTP_ADDR` | no | `:8080` | Listen address. |
| `MIGRATE_ON_START` | no | `false` | Run migrations before serving. |
| `KWENTRA_BASE_URL` | no | `https://manage.kwentra.com` | Kwentra API host. |
| `HUB_TOKEN` | no | | Bearer token Push Hub sends to `/hub/events` (at least 16 characters). Unset = the route and the applier are off. |
| `STOP_SALE_WRITES` | no | `false` | Send stop sales to Juniper. When `true` the three variables below are required. |
| `JUNIPER_DM_URL` | with `STOP_SALE_WRITES` | | Juniper JPDM endpoint URL. |
| `JUNIPER_EMAIL` | with `STOP_SALE_WRITES` | | Juniper login email. |
| `JUNIPER_PASSWORD` | with `STOP_SALE_WRITES` | | Juniper login password. |

## Run locally

    cp .env.example .env   # fill in DATABASE_URL and SECRETS_KEY
    set -a; . ./.env; set +a
    go run ./cmd/channel-manager migrate
    go run ./cmd/channel-manager serve

## Migrations

Embedded goose SQL in `migrations/`. Tables live in the `channel_manager` schema, which is created on demand; the goose version table is `channel_manager.goose_db_version`. Migrations take no lock, so run them from one place only: a single replica with `MIGRATE_ON_START=true`, or the `migrate` subcommand.

## Onboarding a hotel

There is no UI; a hotel is added with SQL and one command. All tables are in the `channel_manager` schema.

1. Insert the hotel. It starts disabled.

        INSERT INTO channel_manager.hotels (name, source, source_hotel_ref, target_hotel_code, source_settings)
        VALUES ('Example Hotel', 'kwentra', '1478', 'JP000001', '{}')
        RETURNING id;

   `source_hotel_ref` is the hotel's id in the source system (Kwentra: `tenant_id`). `target_hotel_code` is its hotel code in Juniper. `source_settings` holds non-secret values the source adapter needs. For Kwentra:

        {"channel_id": 7, "country": "SA", "check_in_time": "14:00", "check_out_time": "12:00",
         "manual_rate": false, "currency": "SAR", "currency_id": 3}

   `target_settings` holds non-secret values for the Juniper side:

        UPDATE channel_manager.hotels SET target_settings = '{"hotel_id": 2261, "contract_type": "Allotment"}' WHERE id = 1;

   `hotel_id` is the hotel's numeric Juniper code (required for stop sale); `contract_type` is optional and defaults to `Allotment`.

   `channel_id` (the Kwentra channel ArabiaBeds sells through) and `country` (the hotel's ISO alpha-2 country, used when a booking has no usable guest country) are required. The check-in/out times default to `14:00`/`12:00`. With `"manual_rate": true` the booking's net cost is sent as the nightly rate, and `currency` (the contract's ISO code, which must equal the booking's cost currency) and `currency_id` (the hotel's Kwentra currency id) are required too.

2. Map every room type sold in Juniper to the source's room type. Two Juniper codes may point at the same source room.

        INSERT INTO channel_manager.room_maps (hotel_id, target_room_code, source_room_ref)
        VALUES (1, '119458', '5012');

3. Map every board sold in Juniper to the source rate plan bookings are entered under.

        INSERT INTO channel_manager.rate_maps (hotel_id, target_board_code, source_rate_ref)
        VALUES (1, 'SA', '77');

4. Store the credentials. They are sealed with `SECRETS_KEY` and bound to the hotel's id, so the column cannot be filled by hand or copied from another row.

        channel-manager set-credentials 1 < credentials.json

   For Kwentra the file is `{"username": "...", "password": "..."}`, both required.

   Delete the file afterwards.

5. Enable the hotel. The database refuses this while credentials are missing.

        UPDATE channel_manager.hotels SET enabled = true WHERE id = 1;

Deleting a hotel removes its maps.

## Booking reader

The service polls `raw.jpr_bookings` (read-only; written by data-sync) every 30 s, from a cursor that starts at the first run. It matches hotels by Juniper JPCode (`hotels.target_hotel_code`) and records each room of their bookings in `channel_manager.reservations`. Only the desired state is stored; the relay (below) sends it to the source. The database user needs `SELECT` on `raw.jpr_bookings`.

## Relay

Every 15 s the relay sends rooms whose desired state differs from what was applied to the source of ENABLED hotels. One room is one Kwentra reservation with voucher `<locator>-<seq>`. A row a person must look at has `blocked_reason` set; it is retried when the booking changes, or after:

    UPDATE channel_manager.reservations SET blocked_desired_at = NULL, blocked_reason = NULL WHERE ...;

An authentication or permission failure disables the hotel (`enabled = false`) so the account is not locked out; fix the cause, then set `enabled = true` again.

## Push Hub events

`POST /hub/events` receives the source's webhooks from Push Hub. It exists only when `HUB_TOKEN` is set. Required headers: `Authorization: Bearer <HUB_TOKEN>`, `X-Hub-Source` (adapter code, `kwentra`) and `X-Hub-Event-Id`. Configure the hub target with URL `http://channel-manager:8080/hub/events`, extra header `Authorization: Bearer <HUB_TOKEN>` and source code `kwentra`.

Status codes: 200 stored (new or duplicate), 400 unknown source or unreadable event, 401 bad token, 413 body over 6 MiB, 500 store failure (the hub retries it).

Events are stored in `channel_manager.inbound_events`, deduplicated on (source, the source's event id, body hash), and applied every 5 s, oldest first. Events of unknown hotels are skipped; events that cannot be read raise an `event_unreadable` incident and are skipped. Per night the last write wins on the source's event time; an older event changes nothing. Availability is kept in `ari_avail` and rates in `ari_rates` (rates are not sent anywhere yet). Availability 0 closes the night for every mapped Juniper room code; availability above 0 reopens only nights this service closed, and only when the value is newer than the closure.

## Stop sale

When the source refuses a booking for overbooking, the nights it names (or every night of the stay when it names none) are closed for every Juniper room code mapped to that source room. They are recorded in `channel_manager.stop_sale_days` and sent to Juniper only when `STOP_SALE_WRITES=true`; otherwise they are recorded but not sent. A failed write is retried with a growing delay (up to 1 h) and raises a `stop_sale_failed` incident. Availability events from the source also drive it (see Push Hub events): availability 0 closes the night, and availability above 0 reopens only nights this service closed. To reopen by hand:

    UPDATE channel_manager.stop_sale_days SET closed = false, reason = 'manual', next_attempt_at = now() WHERE ...;

## Incidents

Things a person must look at are rows in `channel_manager.incidents`, one open row per subject; a repeat raises `count` and `last_at`.

    SELECT kind, priority, hotel_id, booking_code, seq, detail, count, first_at, last_at
    FROM channel_manager.incidents WHERE resolved_at IS NULL ORDER BY priority, last_at;

Kinds:

- `relay_blocked`: a room cannot be sent to the source (high for an active booking). Resolved when the room is applied.
- `hotel_disabled`: the hotel was disabled after an authentication or settings fault. Resolve it by hand after fixing the cause and enabling the hotel.
- `booking_unreadable`: a booking archive payload of a known hotel cannot be parsed. Resolve by hand.
- `stop_sale_failed`: a stop sale write failed or the hotel's `target_settings`/room codes are invalid. Resolved when a write for the hotel succeeds.

Resolve by hand with `UPDATE channel_manager.incidents SET resolved_at = now() WHERE id = ...;`

## Deploy

Dokploy Compose app (`docker-compose.yml`) on the external `udp-network` only: no public routing. Push Hub reaches it at `http://channel-manager:8080`.
