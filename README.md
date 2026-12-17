# channel-manager

Channel manager for ArabiaBeds: connects hotel property management systems (sources) to the sales channels that sell their rooms (targets).

It receives rates and availability pushed by a source, keeps them in its own database, applies them to a target, and relays the target's bookings back to the source as reservations.

The first source is the Kwentra PMS (through the internal webhook forwarder, Push Hub) and the first target is the Juniper booking engine. Each source and each target is an adapter behind a shared core, so more of either can be added later.

What runs today: Juniper bookings of connected hotels are relayed to Kwentra as reservations (create, change, cancel); Kwentra's rate and availability pushes are stored; a night with no availability, or one Kwentra refuses as overbooked, is closed in Juniper and reopened when availability returns. Rates and allotment are still entered in Juniper by hand. See `docs/first-hotel-checklist.md` before connecting a hotel.

## Subcommands

- `serve` (default): run the HTTP server (`GET /healthz`, `GET /readyz`, and the admin interface when `ADMIN_PASSWORD` is set).
- `migrate`: apply migrations; needs only `DATABASE_URL`.
- `set-credentials <hotel-id>`: read a hotel's source credentials (a JSON object) from stdin and store them encrypted; needs `DATABASE_URL` and `SECRETS_KEY`.
- `import-hotels <file.csv>`: load hotels and their room and board maps from one CSV (see Onboarding a hotel); needs only `DATABASE_URL`.
- `juniper-hotel <hotel-code> <from> <to>`: read-only; print a Juniper hotel's contracts, room types, boards and, per room and night, allotment, stop sale, release and restrictions (see Juniper Extranet); needs only `JUNIPER_DM_URL`, `JUNIPER_EMAIL`, `JUNIPER_PASSWORD`.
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
| `ADMIN_PASSWORD` | no | | Password of the admin interface (at least 12 characters). Unset = the interface is off. |
| `STOP_SALE_WRITES` | no | `false` | Send stop sales to Juniper. When `true` the three variables below are required. |
| `JUNIPER_DM_URL` | with `STOP_SALE_WRITES` | | Juniper JPDM endpoint URL. |
| `JUNIPER_EMAIL` | with `STOP_SALE_WRITES` | | Juniper login email. |
| `JUNIPER_PASSWORD` | with `STOP_SALE_WRITES` | | Juniper login password. |

## Run locally

    cp .env.example .env   # fill in DATABASE_URL and SECRETS_KEY
    set -a; . ./.env; set +a
    go run ./cmd/channel-manager migrate
    go run ./cmd/channel-manager serve

## Admin interface

With `ADMIN_PASSWORD` set, the same server serves a web interface for the operations team on every path that is not one of the routes above (API under `/api/`). It shows the overview, hotels with their mappings, reservations (desired next to applied), stop sale by room and night, inbound events and incidents. Its only writes are: switch a hotel on or off (switching off asks whether to close the hotel's sale in Juniper, a checkbox that is on by default; switching on reopens it, see Stop sale), retry a waiting or blocked reservation (the same as the manual `UPDATE` under Relay, and it brings a delayed retry forward), and mark an incident resolved. Hotels, mappings and credentials stay with the commands below.

One password signs a browser in; sessions are kept in memory (a restart signs everyone out) and expire after 12 hours. Five wrong passwords from one address lock it out for 15 minutes. Behind a TLS proxy, send `X-Forwarded-Proto: https` so the cookie is marked `Secure`. The service has no public route (see Deploy): reach it through a restricted route or a tunnel.

The React app is in `web/` (same stack, type and components as Push Hub's admin UI, with its own identity: a lagoon top bar and mark, see `web/src/styles/identity.css`) and is embedded in the binary from `web/dist`. The Docker image builds it; locally:

    cd web && npm ci && npm run build      # then go build as usual
    npm run dev                             # Vite on :5174, proxies /api to localhost:18090
    git checkout web/dist/index.html        # before committing: put the placeholder back

## Migrations

Embedded goose SQL in `migrations/`. Tables live in the `channel_manager` schema, which is created on demand; the goose version table is `channel_manager.goose_db_version`. Migrations take no lock, so run them from one place only: a single replica with `MIGRATE_ON_START=true`, or the `migrate` subcommand.

## Onboarding a hotel

The admin interface shows hotels but does not create them; hotels are loaded from a CSV file and credentials are stored with one command per hotel. All tables are in the `channel_manager` schema.

1. Describe the hotels, rooms and boards in one CSV file and import it. It is validated as a whole first; if any line is wrong nothing is written and every problem is listed as `line N: message`. Then everything is written in one transaction.

        channel-manager import-hotels hotels.csv

   Example (UTF-8; an Excel-saved CSV with a BOM works; columns may be in any order, unknown columns are an error, empty lines are skipped):

        kind,source,source_hotel_ref,name,target_hotel_code,source.channel_id,source.country,source.manual_rate,source.currency,source.currency_id,target.hotel_id,target.contract_type,target_code,source_ref
        hotel,kwentra,1478,Example Hotel,JP000001,7,SA,true,SAR,3,2261,Allotment,,
        room,kwentra,1478,,,,,,,,,,119458,5012
        room,kwentra,1478,,,,,,,,,,119459,5012
        board,kwentra,1478,,,,,,,,,,SA,77
        board,kwentra,1478,,,,,,,,,,AD,78

   - `kind` is `hotel`, `room` or `board` on every row; `source` and `source_hotel_ref` (the hotel's id in the source system; Kwentra: `tenant_id`) identify the hotel on every row.
   - Hotel rows: `name` and `target_hotel_code` (its Juniper JPCode) are required. Columns named `source.<key>` and `target.<key>` become `source_settings` and `target_settings`; an empty cell leaves the key out. `true`/`false` become booleans, whole numbers become numbers, anything else is text, so codes with leading zeros (`007`) stay text.
   - Room rows: `target_code` is the Juniper room type code, `source_ref` the source's room type id. Two Juniper codes may point at the same source room.
   - Board rows: `target_code` is the Juniper board code (`SA`, `AD`, `MP`), `source_ref` the source's rate plan id.
   - A cell that does not belong to the row's kind must be empty. A room or board row may refer to a hotel in the same file or one already in the database.
   - Re-importing is safe: new hotels start disabled; existing hotels get `name`, `target_hotel_code`, `source_settings` and `target_settings` replaced by the file's values, but `enabled`, credentials and tokens are never touched. Maps are inserted or updated; the import never deletes anything.

   For Kwentra, `source.channel_id` (the channel ArabiaBeds sells through) and `source.country` (the hotel's ISO alpha-2 country, used when a booking has no usable guest country) are required. `source.check_in_time` / `source.check_out_time` default to `14:00`/`12:00`. With `source.manual_rate` true the booking's net cost is sent as the nightly rate, and `source.currency` (the contract's ISO code, which must equal the booking's cost currency) and `source.currency_id` (the hotel's Kwentra currency id) are required too. On the Juniper side `target.hotel_id` (numeric Juniper code, required for stop sale) and optional `target.contract_type` (default `Allotment`).

   Or by hand:

        INSERT INTO channel_manager.hotels (name, source, source_hotel_ref, target_hotel_code, source_settings, target_settings)
        VALUES ('Example Hotel', 'kwentra', '1478', 'JP000001',
                '{"channel_id": 7, "country": "SA", "manual_rate": false}', '{"hotel_id": 2261, "contract_type": "Allotment"}')
        RETURNING id;

        INSERT INTO channel_manager.room_maps (hotel_id, target_room_code, source_room_ref) VALUES (1, '119458', '5012');
        INSERT INTO channel_manager.rate_maps (hotel_id, target_board_code, source_rate_ref) VALUES (1, 'SA', '77');

2. Store the credentials. They are sealed with `SECRETS_KEY` and bound to the hotel's id, so the column cannot be filled by hand or copied from another row.

        channel-manager set-credentials 1 < credentials.json

   For Kwentra the file is `{"username": "...", "password": "..."}`, both required.

   Delete the file afterwards.

3. Enable the hotel (the switch on its page in the admin interface, or SQL). The database refuses this while credentials are missing.

        UPDATE channel_manager.hotels SET enabled = true WHERE id = 1;

Deleting a hotel removes its maps.

## Booking reader

The service polls `raw.jpr_bookings` (read-only; written by data-sync) every 30 s, from a cursor that starts at the first run. It matches hotels by Juniper JPCode (`hotels.target_hotel_code`) and records each room of their bookings in `channel_manager.reservations`. Only the desired state is stored; the relay (below) sends it to the source. The database user needs `SELECT` on `raw.jpr_bookings`.

## Relay

Every 15 s the relay sends rooms whose desired state differs from what was applied to the source of ENABLED hotels. One room is one Kwentra reservation with voucher `<locator>-<seq>`. A row a person must look at has `blocked_reason` set; it is retried when the booking changes, or after:

    UPDATE channel_manager.reservations SET blocked_desired_at = NULL, blocked_reason = NULL WHERE ...;

An authentication or permission failure disables the hotel (`enabled = false`) so the account is not locked out, and closes the hotel's sale in Juniper (see Stop sale); fix the cause, then switch the relay on in the admin interface (or `UPDATE channel_manager.hotels SET enabled = true WHERE id = ...;`), which reopens the sale.

## Push Hub events

`POST /hub/events` receives the source's webhooks from Push Hub. It exists only when `HUB_TOKEN` is set. Required headers: `Authorization: Bearer <HUB_TOKEN>`, `X-Hub-Source` (adapter code, `kwentra`) and `X-Hub-Event-Id`. Configure the hub target with URL `http://channel-manager:8080/hub/events`, extra header `Authorization: Bearer <HUB_TOKEN>` and source code `kwentra`.

Status codes: 200 stored (new or duplicate), 400 unknown source or unreadable event, 401 bad token, 413 body over 6 MiB, 500 store failure (the hub retries it).

Events are stored in `channel_manager.inbound_events`, deduplicated on (source, the source's event id, body hash), and applied every 5 s, oldest first. Events of unknown hotels are skipped; events that cannot be read raise an `event_unreadable` incident and are skipped. Per night the last write wins on the source's event time; an older event changes nothing. Availability is kept in `ari_avail` and rates in `ari_rates` (rates are not sent anywhere yet). Availability 0 closes the night for every mapped Juniper room code; availability above 0 reopens only nights this service closed, and only when the value is newer than the closure; while a hotel's sale is held closed after a relay switch-off nothing is reopened (see Stop sale).

## Stop sale

When the source refuses a booking for overbooking, the nights it names (or every night of the stay when it names none) are closed for every Juniper room code mapped to that source room. They are recorded in `channel_manager.stop_sale_days` and sent to Juniper only when `STOP_SALE_WRITES=true`; otherwise they are recorded but not sent. A failed write is retried with a growing delay (up to 1 h) and raises a `stop_sale_failed` incident. Availability events from the source also drive it (see Push Hub events): availability 0 closes the night, and availability above 0 reopens only nights this service closed. To reopen by hand:

    UPDATE channel_manager.stop_sale_days SET closed = false, reason = 'manual', next_attempt_at = now() WHERE ...;

Relay switched off: when a hotel's relay goes from on to off, every mapped Juniper room is closed for 365 nights from today, recorded with reason `relay off`. This happens always for the automatic switch-off after a fault, and for a switch-off in the admin interface when the box is checked; never for a hotel that was never on, and a switch-off by SQL leaves Juniper alone. While the hotel stays off the window is extended hourly; the extension also closes a night that enters the window open, unless it was reopened by hand with reason `manual`. Availability events keep being stored but reopen nothing while the sale is held closed: a night they would have reopened becomes a relay-off night. Switching the relay on reopens the relay-off nights from today (reason `relay on`), except nights whose latest availability is 0, which stay closed as `availability 0`; nights closed for other reasons, such as an overbooking refusal, stay closed. A switch-on by SQL is picked up within 15 s. A night reopened before anything was ever sent to Juniper for it is settled without a call. As always, the rows are only recorded, not sent, while `STOP_SALE_WRITES` is off.

## Juniper Extranet

`internal/juniper` has a client for Juniper's Hotel Extranet API (`ExtranetHotelList`, `ExtranetHotelRates`, and `ExtranetHotelRatesUpdate` for allotment as `TotalAvailable`, stop sales, releases and minimum stay / check-in / check-out restrictions; not rates, supplements or offers) and `extranettest`, an in-memory fake for tests. Nothing in `serve` uses it yet. Its endpoint is derived from `JUNIPER_DM_URL`: same host, path `/WebServiceJPDM/DataManagement.asmx`. Juniper allows our server only once its IP is registered for the user (`IP_NOT_REGISTERED` otherwise).

To find the codes for the onboarding CSV, or to check a write, read the hotel (Juniper's numeric hotel code, `target.hotel_id`):

    channel-manager juniper-hotel 1401 2027-01-01 2027-01-31

Contracts that are read-only in Juniper are listed without nights; nights are read only inside each contract's season (at most 366 nights). The Extranet's board codes are numbers, not the letter codes (`SA`, `AD`) of bookings and the CSV.

## Incidents

Things a person must look at are rows in `channel_manager.incidents`, one open row per subject; a repeat raises `count` and `last_at`.

    SELECT kind, priority, hotel_id, booking_code, seq, detail, count, first_at, last_at
    FROM channel_manager.incidents WHERE resolved_at IS NULL ORDER BY priority, last_at;

Kinds:

- `relay_blocked`: a room cannot be sent to the source (high for an active booking). Resolved when the room is applied.
- `hotel_disabled`: the relay was switched off after an authentication or settings fault; the hotel's sale is closed in Juniper. Resolve it by hand after fixing the cause and enabling the hotel.
- `relay_off_waiting` (high): the relay of a hotel is off and rooms wait to be sent to its PMS. One per hotel; resolved when the relay is switched on.
- `booking_unreadable`: a booking archive payload of a known hotel cannot be parsed. Resolve by hand.
- `stop_sale_failed`: a stop sale write failed or the hotel's `target_settings`/room codes are invalid. Resolved when a write for the hotel succeeds.

Resolve by hand with `UPDATE channel_manager.incidents SET resolved_at = now() WHERE id = ...;`

## Deploy

Dokploy Compose app (`docker-compose.yml`) on the external `udp-network` only: no public routing. Push Hub reaches it at `http://channel-manager:8080`.
