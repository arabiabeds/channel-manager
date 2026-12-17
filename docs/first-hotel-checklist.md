# First hotel checklist

The order matters: each step is safe to stop after. Nothing reaches Kwentra until the hotel is enabled (step 6) and nothing is written to Juniper until `STOP_SALE_WRITES=true` (step 8).

Never yet run against the real systems, so the first hotel is also the first real test of: the Kwentra API client, the Kwentra webhook format, and our Juniper stop sale call. Do it with a hotel and dates where a mistake is cheap, and with someone watching.

## 1. Before anything is deployed

- [ ] Kwentra has given the hotel an integration user, and the hotel has:
  - [ ] added our channel to a sellable allocation (no availability is published otherwise);
  - [ ] linked the rate plans we will use to the room types;
  - [ ] allowed manual rates for the integration user, if `source.manual_rate` will be true;
  - [ ] told us its currency id (Kwentra's id, not the ISO code).
- [ ] The hotel exists in Juniper with its own hotel code, room types and contract, and prices and allotment have been entered there by hand.
- [ ] We know, for this hotel: the Kwentra `tenant_id` and channel id; the Juniper `JPCode` and numeric hotel code; every Juniper room type code with its Kwentra room type id; every Juniper board code with its Kwentra rate plan id. `channel-manager juniper-hotel <hotel-code> <from> <to>` lists the hotel's Juniper contracts, room types and boards (once Juniper has registered our IP).

## 2. Deploy with everything off

- [ ] `DATABASE_URL` user can `SELECT` on `raw.jpr_bookings` and owns schema `channel_manager`.
- [ ] `SECRETS_KEY` generated once (`openssl rand -base64 32`) and stored where the deploy keeps secrets. Losing it means re-entering every hotel's credentials.
- [ ] `STOP_SALE_WRITES` is unset or `false`. `HUB_TOKEN` may stay unset for now.
- [ ] `KWENTRA_BASE_URL` points at the environment you mean (empty = production).
- [ ] Migrations applied (`MIGRATE_ON_START=true` on the single replica, or `channel-manager migrate`).
- [ ] `/readyz` answers 200. The log shows the booking reader running without errors.
- [ ] The service has run at least once BEFORE the hotel goes on sale in Juniper: the booking reader only sees bookings made after its first run.

## 3. Load the hotel

- [ ] `channel-manager import-hotels hotels.csv` (hotel row, room rows, board rows). It starts disabled.
- [ ] `channel-manager set-credentials <hotel-id> < credentials.json`, then delete the file.
- [ ] Check the rows: `SELECT id, name, source_hotel_ref, target_hotel_code, source_settings, target_settings, enabled FROM channel_manager.hotels;` and the two map tables.

## 4. Connect Push Hub (inbound only; still nothing is sent anywhere)

- [ ] Set `HUB_TOKEN` (16+ characters) and redeploy.
- [ ] In Push Hub: a source for Kwentra with source code `kwentra`, and a target `http://channel-manager:8080/hub/events` with the extra header `Authorization: Bearer <HUB_TOKEN>`.
- [ ] The hotel registers the Push Hub URL in Kwentra (Settings → Integrations → Webhooks) for Rate Plans Data and Availability Data.
- [ ] Ask the hotel to re-save availability for a few nights. Then:
  - [ ] `SELECT data_type, event_time, applied_at FROM channel_manager.inbound_events ORDER BY received_at DESC LIMIT 10;` shows the events, applied;
  - [ ] `SELECT * FROM channel_manager.ari_avail WHERE hotel_id = <id> ORDER BY night LIMIT 20;` matches what the hotel sees;
  - [ ] no open incident: `SELECT kind, priority, detail FROM channel_manager.incidents WHERE resolved_at IS NULL;`

## 5. Watch one booking being read (hotel still disabled)

- [ ] Make or wait for a booking of this hotel in Juniper.
- [ ] Within about a minute: `SELECT booking_code, seq, desired_status, desired FROM channel_manager.reservations WHERE hotel_id = <id>;` shows one row per room, with the right room code, board, dates and guests.
- [ ] Nothing has been sent: `applied` is NULL.

## 6. Enable the hotel: the first real calls to Kwentra

Needs explicit approval: from here the service creates real reservations in the hotel's PMS.

- [ ] `UPDATE channel_manager.hotels SET enabled = true WHERE id = <id>;`
- [ ] Within 15 seconds the waiting rooms are sent. Check:
  - [ ] `SELECT booking_code, seq, applied_status, source_ref, blocked_reason FROM channel_manager.reservations WHERE hotel_id = <id>;` shows `applied_status = 'active'` and a `source_ref`;
  - [ ] the hotel sees the reservation in Kwentra with voucher `<locator>-<seq>`, the right room type, rate, nights, guest and (if manual rate) amount;
  - [ ] the hotel is still enabled. If it was switched off, the incident says why (wrong password, missing permission, wrong tenant), and its sale was closed in Juniper: fix it and enable again, which reopens the sale.
- [ ] Things only the real Kwentra can confirm; note what you see:
  - [ ] reading a reservation by id works (the client assumes `include[]` is accepted);
  - [ ] finding by voucher returns the reservation;
  - [ ] the status code and body of a profile create;
  - [ ] what an overbooking refusal looks like (does it list the nights?);
  - [ ] the sentences for stop sell and minimum stay refusals (today they arrive as a generic refusal).

## 7. Change and cancel

- [ ] Change the dates of the test booking in Juniper → the same Kwentra reservation changes; no second one appears.
- [ ] Cancel it in Juniper → the Kwentra reservation is cancelled.
- [ ] If Juniper made the change by replacing the booking line, the service cancels the old reservation and creates a new one. Note whether that happened.

## 8. Turn on stop sale writes: the first real writes to Juniper

Needs explicit approval. Our stop sale call has never been sent to Juniper by this service.

- [ ] Look at what is waiting first: `SELECT hotel_id, target_room_code, night, closed, reason FROM channel_manager.stop_sale_days WHERE closed IS DISTINCT FROM applied_closed ORDER BY 1, 2, 3;`
- [ ] Set `JUNIPER_DM_URL`, `JUNIPER_EMAIL`, `JUNIPER_PASSWORD`, `STOP_SALE_WRITES=true`; redeploy.
- [ ] After 30 seconds the rows have `applied_closed = closed`, and Juniper shows those nights closed for those room types and no others. Relay-off rows of switched-off hotels may be waiting too.
- [ ] Ask the hotel to set one night to zero rooms, then back: the night closes in Juniper, then reopens.
- [ ] No `stop_sale_failed` incident is open.

## 9. Afterwards

- [ ] Look at open incidents daily until there is a notification: `SELECT kind, priority, hotel_id, booking_code, seq, detail, last_at FROM channel_manager.incidents WHERE resolved_at IS NULL ORDER BY priority, last_at;`
- [ ] A `relay_blocked` incident with priority `high` means a room sold in Juniper is not in the hotel's PMS: act the same day.

## Stopping

- One hotel: prefer the switch in the admin interface, with or without closing its sale in Juniper. Bookings keep being recorded and are sent when it is enabled again. `UPDATE channel_manager.hotels SET enabled = false WHERE id = <id>;` leaves Juniper open: rooms sold meanwhile do not reach the PMS (a `relay_off_waiting` incident opens).
- Juniper writes: `STOP_SALE_WRITES=false` and redeploy. Closures keep being recorded.
- Inbound events: unset `HUB_TOKEN` and redeploy, or pause the target in Push Hub (the hub keeps retrying for a while; events missed for longer must be re-saved by the hotel).
