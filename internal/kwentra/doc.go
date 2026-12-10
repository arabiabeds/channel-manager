// Package kwentra is a low-level client for Kwentra, a hotel PMS with a
// REST/JSON API (Kwentra OTA Integration Guide, 2026-11-23): channels and room
// types, guest profiles, and individual reservations (create, read, find by
// voucher, replace, cancel). It holds no state: one Client is one hotel (Config.TenantID)
// and one integration user; the token pair lives in the caller's TokenStore.
//
// # Authentication
//
// Auth is reactive. A call that gets 401 refreshes the pair inside
// TokenStore.Replace (so rotating refresh tokens are never used twice by
// racing workers), falling back to one username/password login when the
// refresh token is refused or missing, and retries once; a second 401 is
// KindAuth. A call makes at most one password attempt. Five failed logins lock
// the user for five minutes, so a caller that sees KindAuth must stop, not
// loop. Passwords and tokens never appear in an error and nothing is logged.
//
// # Tenant and redirects
//
// Every request carries tenant_id. Redirects are never followed: a 3xx means
// the hotel is not one of the user's and is KindWrongTenant.
//
// # Outcomes: read this before retrying
//
// A write (CreateProfile, CreateReservation, UpdateReservation, Cancel) whose
// request was sent and ended in a transport error, a timeout, a cancelled
// context after sending, an unreadable 2xx answer or any 5xx has an unknown
// outcome: KindAmbiguous, errors.Is(err, ErrAmbiguous). After
// KindAmbiguous on a create, call FindByVoucher before sending again;
// VoucherNo is the idempotency key (Kwentra refuses a second reservation with
// the same voucher on a channel, KindVoucherTaken, Error.ExistingID). The same
// failures on a read or on a token endpoint are KindUnavailable
// (ErrUnavailable), as is 429 anywhere. A context cancelled before
// anything was sent is returned as the context's error.
//
// # Error classification is text matching
//
// Kwentra has no error codes: a 400 is an object of English sentences keyed by
// field. The Kind of a 400 comes from case-insensitive substrings of the
// sentences in the guide (one table, messageRules in errors.go), so it is
// brittle by nature: a reworded server message degrades to KindRejected, with
// the server's text in Error.Message and Error.Fields. Treat KindRejected as
// "do not resend unchanged".
//
// # Shapes
//
// Dates are YYYY-MM-DD, times HH:MM. NightRange.ToDate is the last night, not
// the departure day. Amounts are decimal strings (never float64) and a manual
// rate's currency is the hotel's currency ID. Booked.UpdatedOn is kept
// byte-for-byte: pass it unchanged to UpdateReservation. On KindConflict read
// the reservation again, re-apply the change and resend once.
//
// The package reads no environment and holds no global state; Config.HTTPClient
// carries every call (it is copied, never modified). kwentratest is an
// in-memory fake server for consumers' tests.
package kwentra
