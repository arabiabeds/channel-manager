# channel-manager

Channel manager for ArabiaBeds: connects hotel property management systems (sources) to the sales channels that sell their rooms (targets).

It receives rates and availability pushed by a source, keeps them in its own database, applies them to a target, and relays the target's bookings back to the source as reservations.

The first source is the Kwentra PMS (through the internal webhook forwarder, Push Hub) and the first target is the Juniper booking engine. Each source and each target is an adapter behind a shared core, so more of either can be added later.

This repository currently holds the service skeleton: config, database pool, migrations, secrets helper and health endpoints.

## Subcommands

- `serve` (default): run the HTTP server (`GET /healthz`, `GET /readyz`).
- `migrate`: apply migrations; needs only `DATABASE_URL`.
- `healthcheck`: GET `/healthz` on loopback and exit 0 on 200, else 1; needs only `HTTP_ADDR`.

## Environment

| Variable | Required | Default | Meaning |
|---|---|---|---|
| `DATABASE_URL` | yes | | Postgres URL. Behind pgbouncer add `default_query_exec_mode=exec`. |
| `SECRETS_KEY` | yes | | base64 of 32 bytes (`openssl rand -base64 32`). |
| `HTTP_ADDR` | no | `:8080` | Listen address. |
| `MIGRATE_ON_START` | no | `false` | Run migrations before serving. |

## Run locally

    cp .env.example .env   # fill in DATABASE_URL and SECRETS_KEY
    set -a; . ./.env; set +a
    go run ./cmd/channel-manager migrate
    go run ./cmd/channel-manager serve

## Migrations

Embedded goose SQL in `migrations/`. Tables live in the `channel_manager` schema, which is created on demand; the goose version table is `channel_manager.goose_db_version`. Migrations take no lock, so run them from one place only: a single replica with `MIGRATE_ON_START=true`, or the `migrate` subcommand.

## Deploy

Dokploy Compose app (`docker-compose.yml`) on the external `udp-network` only: no public routing. Push Hub reaches it at `http://channel-manager:8080`.
