package kwentratest_test

import (
	"context"
	"errors"
	"net/http"
	"strings"
	"testing"

	"github.com/arabiabeds/channel-manager/internal/kwentra"
	"github.com/arabiabeds/channel-manager/internal/kwentra/kwentratest"
)

func setup(t *testing.T) (*kwentratest.Server, *kwentratest.MemTokens, *kwentra.Client) {
	t.Helper()
	s := kwentratest.New()
	t.Cleanup(s.Close)
	store := &kwentratest.MemTokens{}
	c, err := kwentra.New(s.Config(store))
	if err != nil {
		t.Fatal(err)
	}
	return s, store, c
}

func reservation(voucher string) kwentra.Reservation {
	return kwentra.Reservation{
		ArrivalDate: "2026-12-01", DepartureDate: "2026-12-04", CheckInTime: "14:00", CheckOutTime: "12:00",
		Channel: kwentratest.ChannelID, VoucherNo: voucher, Country: "AE", Name: 8812,
		Nights: []kwentra.NightRange{{FromDate: "2026-12-01", ToDate: "2026-12-03", RoomType: 3, Rate: 25, Adults: 2}},
	}
}

func kind(t *testing.T, err error) kwentra.Kind {
	t.Helper()
	var e *kwentra.Error
	if !errors.As(err, &e) {
		t.Fatalf("not a *kwentra.Error: %v", err)
	}
	return e.Kind
}

func TestFakeVoucherUniqueness(t *testing.T) {
	s, _, c := setup(t)
	ctx := context.Background()
	first, err := c.CreateReservation(ctx, reservation("OTA-1"))
	if err != nil {
		t.Fatal(err)
	}
	if len(first.Nights) != 3 || first.Nights[2].Date != "2026-12-03" {
		t.Fatalf("fake priced nights %+v, want 3 nights ending 2026-12-03", first.Nights)
	}
	_, err = c.CreateReservation(ctx, reservation("OTA-1"))
	var e *kwentra.Error
	if !errors.As(err, &e) || e.Kind != kwentra.KindVoucherTaken || e.ExistingID != first.ID {
		t.Fatalf("second create: %v (want voucher taken naming %d)", err, first.ID)
	}
	other := reservation("OTA-1")
	other.Channel = 8
	if _, err := c.CreateReservation(ctx, other); err != nil {
		t.Fatalf("same voucher on another channel: %v", err)
	}
	if n := len(s.Reservations()); n != 2 {
		t.Fatalf("stored %d reservations, want 2", n)
	}
	found, err := c.FindByVoucher(ctx, kwentratest.ChannelID, "OTA-1")
	if err != nil || len(found) != 1 || found[0].ID != first.ID || found[0].State != kwentra.StateExpected {
		t.Fatalf("find: %+v, %v", found, err)
	}
}

func TestFakeRefreshRotationRejectsOldToken(t *testing.T) {
	s, store, c := setup(t)
	ctx := context.Background()
	if _, err := c.Channels(ctx); err != nil {
		t.Fatal(err)
	}
	old, _ := store.Load(ctx)
	s.ExpireAccess()
	if _, err := c.Channels(ctx); err != nil {
		t.Fatal(err)
	}
	cur, _ := store.Load(ctx)
	if s.Refreshes() != 1 || s.Logins() != 1 || cur.Refresh == old.Refresh {
		t.Fatalf("refreshes=%d logins=%d old=%q cur=%q", s.Refreshes(), s.Logins(), old.Refresh, cur.Refresh)
	}
	post := func(refresh string) int {
		resp, err := s.Client().Post(s.URL+"/api/token/refresh/?tenant_id=1478", "application/json",
			strings.NewReader(`{"refresh":"`+refresh+`"}`))
		if err != nil {
			t.Fatal(err)
		}
		resp.Body.Close()
		return resp.StatusCode
	}
	if code := post(old.Refresh); code != http.StatusUnauthorized {
		t.Fatalf("old refresh token answered %d, want 401", code)
	}
	if code := post(cur.Refresh); code != http.StatusOK {
		t.Fatalf("current refresh token answered %d, want 200", code)
	}
	// The pair in the store is now stale; the client must fall back to one login.
	s.ExpireAccess()
	if _, err := c.Channels(ctx); err != nil {
		t.Fatal(err)
	}
	if s.Logins() != 2 {
		t.Fatalf("logins = %d, want 2", s.Logins())
	}
}

func TestFakeUpdatedOnConflict(t *testing.T) {
	_, _, c := setup(t)
	ctx := context.Background()
	b, err := c.CreateReservation(ctx, reservation("OTA-2"))
	if err != nil {
		t.Fatal(err)
	}
	r := reservation("OTA-2")
	r.Remarks = "twin beds"
	b2, err := c.UpdateReservation(ctx, b.ID, b.UpdatedOn, r)
	if err != nil {
		t.Fatal(err)
	}
	if b2.UpdatedOn == b.UpdatedOn {
		t.Fatal("update did not change updated_on")
	}
	_, err = c.UpdateReservation(ctx, b.ID, b.UpdatedOn, r)
	if kind(t, err) != kwentra.KindConflict || !errors.Is(err, kwentra.ErrRejected) {
		t.Fatalf("stale updated_on: %v", err)
	}
	got, err := c.GetReservation(ctx, b.ID)
	if err != nil || got.UpdatedOn != b2.UpdatedOn {
		t.Fatalf("get: %+v %v", got, err)
	}
	if _, err := c.UpdateReservation(ctx, b.ID, got.UpdatedOn, r); err != nil {
		t.Fatalf("update with the re-read updated_on: %v", err)
	}
}

func TestFakeDropNextIsAmbiguousButStored(t *testing.T) {
	s, _, c := setup(t)
	ctx := context.Background()
	if _, err := c.Channels(ctx); err != nil { // obtain a pair first
		t.Fatal(err)
	}
	s.DropNext("POST", "/individualreservation/v2/")
	_, err := c.CreateReservation(ctx, reservation("OTA-3"))
	if kind(t, err) != kwentra.KindAmbiguous || !errors.Is(err, kwentra.ErrAmbiguous) {
		t.Fatalf("dropped create: %v", err)
	}
	if rs := s.Reservations(); len(rs) != 1 || rs[0].VoucherNo != "OTA-3" {
		t.Fatalf("stored %+v, want the dropped reservation", rs)
	}
	found, err := c.FindByVoucher(ctx, kwentratest.ChannelID, "OTA-3")
	if err != nil || len(found) != 1 {
		t.Fatalf("find after ambiguous: %+v %v", found, err)
	}
	_, err = c.CreateReservation(ctx, reservation("OTA-3"))
	if kind(t, err) != kwentra.KindVoucherTaken {
		t.Fatalf("resend after ambiguous: %v", err)
	}
}

func TestFakeCancelAndTenant(t *testing.T) {
	s, store, c := setup(t)
	ctx := context.Background()
	b, err := c.CreateReservation(ctx, reservation("OTA-4"))
	if err != nil {
		t.Fatal(err)
	}
	if err := c.Cancel(ctx, b.ID, "guest cancelled"); err != nil {
		t.Fatal(err)
	}
	if r, _ := s.Reservation(b.ID); r.State != kwentra.StateCanceled || r.CancelReason != "guest cancelled" {
		t.Fatalf("stored %+v", r)
	}
	if err := c.Cancel(ctx, b.ID, "again"); kind(t, err) != kwentra.KindStateNotAllowed {
		t.Fatalf("second cancel: %v", err)
	}
	if err := c.Cancel(ctx, 999999, "x"); kind(t, err) != kwentra.KindNotFound {
		t.Fatalf("unknown id: %v", err)
	}
	s.FailNext("PATCH", "/change_state/", 400, `{"error": ["Can’t cancel reservation unless all the billing windows have balance = 0"]}`)
	if err := c.Cancel(ctx, b.ID, "x"); kind(t, err) != kwentra.KindBalance {
		t.Fatalf("balance: %v", err)
	}

	cfg := s.Config(store)
	cfg.TenantID = 999
	wrong, err := kwentra.New(cfg)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := wrong.Channels(ctx); kind(t, err) != kwentra.KindWrongTenant {
		t.Fatalf("other tenant: %v", err)
	}
}
