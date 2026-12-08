package rentalsapp_test

import (
	"context"
	"errors"
	"slices"
	"testing"

	"webee_rentor/internal/identity"
	"webee_rentor/internal/inventory"
	"webee_rentor/internal/platform/postgres/pgtest"
	"webee_rentor/internal/rentals"
	"webee_rentor/internal/rentals/rentalsapp"
)

// T02: the new asset is ready and free for the block, the old allocation is
// released in the same step and the audit says why. Nothing moves once the
// goods are out.
func TestReplacingAnAssetReleasesTheOldOneAtOnce(t *testing.T) {
	e := setup(t)
	ctx := context.Background()
	e.f.Assets(e.c.JacketM, 2)
	a := e.f.User("a", identity.RoleCustomer)
	b := e.place(a, e.at("2026-11-10", "morning", e.item(e.c.JacketM)))
	old := e.active(b.ID)[0]
	if _, err := e.svc.ReplaceAsset(ctx, e.staff, b.ID, old.ID, "khóa kéo hỏng"); err != nil {
		t.Fatal(err)
	}
	now := e.active(b.ID)
	if len(now) != 1 || now[0].AssetID == old.AssetID || e.assetStatus(now[0].AssetID) != inventory.AssetReady {
		t.Fatalf("allocations after the swap = %+v", now)
	}
	var status, reason string
	if err := e.f.Pool.QueryRow(ctx, `SELECT status, release_reason FROM allocations WHERE id = $1`, old.ID).Scan(&status, &reason); err != nil {
		t.Fatal(err)
	}
	if status != "RELEASED" || reason != "asset replaced" {
		t.Fatalf("old allocation %s, %q", status, reason)
	}
	var audited int
	if err := e.f.Pool.QueryRow(ctx, `SELECT count(*) FROM audit_events WHERE resource_id = $1 AND action = 'booking.replace_asset'
		AND reason LIKE '%khóa kéo hỏng%' AND actor_id = $2`, b.ID, string(e.staff.UserID)).Scan(&audited); err != nil {
		t.Fatal(err)
	}
	if audited != 1 {
		t.Fatalf("audit events with the reason = %d", audited)
	}

	e.handOver(b, pgtest.Local(t, "2026-11-10 08:30"))
	out := e.active(b.ID)[0]
	if _, err := e.svc.ReplaceAsset(ctx, e.staff, b.ID, out.ID, "x"); !errors.Is(err, rentals.ErrInvalidTransition) {
		t.Fatalf("replacing after handover err = %v", err)
	}
}

func TestReplacingWithNothingFreeSaysSo(t *testing.T) {
	e := setup(t)
	ctx := context.Background()
	e.f.Assets(e.c.JacketM, 1)
	a := e.f.User("a", identity.RoleCustomer)
	b := e.place(a, e.at("2026-11-10", "morning", e.item(e.c.JacketM)))
	old := e.active(b.ID)[0]
	if _, err := e.svc.ReplaceAsset(ctx, e.staff, b.ID, old.ID, "áo hỏng"); !errors.Is(err, rentals.ErrNoReplacement) {
		t.Fatalf("err = %v, want ErrNoReplacement", err)
	}
}

// T02-T2: staff move a booking in preparation and the customer hears about
// it; a customer moving their own booking gets no email about it.
func TestStaffMovingABookingTellsTheCustomer(t *testing.T) {
	e := setup(t)
	ctx := context.Background()
	n := &notices{}
	e.withNotices(n)
	e.f.Assets(e.c.JacketM, 1)
	a := e.f.User("a", identity.RoleCustomer)
	b := e.place(a, e.at("2026-11-10", "morning", e.item(e.c.JacketM)))
	if _, err := e.svc.Reschedule(ctx, a, b.ID, rentalsapp.RescheduleInput{PickupDate: pgtest.Date(t, "2026-11-11"), SlotID: "morning"}); err != nil {
		t.Fatal(err)
	}
	if slices.Contains(n.of(b.Code), rentals.ActionReschedule) {
		t.Fatal("the customer's own move must not email them")
	}
	e.payInFull(b)
	if _, err := e.svc.Confirm(ctx, e.staff, b.ID); err != nil {
		t.Fatal(err)
	}
	if _, err := e.svc.StartPreparation(ctx, e.staff, b.ID); err != nil {
		t.Fatal(err)
	}
	if _, err := e.svc.Reschedule(ctx, a, b.ID, rentalsapp.RescheduleInput{PickupDate: pgtest.Date(t, "2026-11-12"), SlotID: "morning"}); !errors.Is(err, rentals.ErrInvalidTransition) {
		t.Fatalf("customer moving a booking in preparation err = %v", err)
	}
	if _, err := e.svc.Reschedule(ctx, e.staff, b.ID, rentalsapp.RescheduleInput{PickupDate: pgtest.Date(t, "2026-11-12"), SlotID: "morning"}); !errors.Is(err, rentals.ErrReasonRequired) {
		t.Fatalf("staff move without a reason err = %v", err)
	}
	moved, err := e.svc.Reschedule(ctx, e.staff, b.ID, rentalsapp.RescheduleInput{PickupDate: pgtest.Date(t, "2026-11-12"), SlotID: "morning", Reason: "áo hỏng, hẹn khách ngày khác"})
	if err != nil {
		t.Fatal(err)
	}
	if moved.Status != rentals.StatusConfirmed || !slices.Contains(n.of(b.Code), rentals.ActionReschedule) {
		t.Fatalf("status %s, notices %v", moved.Status, n.of(b.Code))
	}
}
