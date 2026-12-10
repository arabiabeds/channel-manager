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

## Deploy

Dokploy Compose app (`docker-compose.yml`) on the external `udp-network` only: no public routing. Push Hub reaches it at `http://channel-manager:8080`.
