package rentalsapp_test

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"testing"
	"time"

	"webee_rentor/internal/identity"
	"webee_rentor/internal/inventory"
	"webee_rentor/internal/platform/postgres/pgtest"
	"webee_rentor/internal/rentals"
	"webee_rentor/internal/rentals/rentalsapp"
)

// T09, D54: staff place a booking for a customer at the counter. It belongs
// to the customer, the customer is told, the shop is not, and an audit
// event names both; a customer cannot do the same for someone else.
func TestStaffPlaceABookingForACustomer(t *testing.T) {
	e := setup(t)
	n := &notices{}
	e.withNotices(n)
	ctx := context.Background()
	e.f.Assets(e.c.JacketM, 2)
	walkIn := e.customer("walk-in")
	other := e.customer("other")

	if _, err := e.svc.PlaceBookingFor(ctx, other, walkIn.UserID, e.at("2026-11-10", "morning", e.item(e.c.JacketM))); !errors.Is(err, identity.ErrForbidden) {
		t.Fatalf("a customer booking for someone else: err = %v", err)
	}
	if _, err := e.svc.PlaceBookingFor(ctx, e.staff, e.finance.UserID, e.at("2026-11-10", "morning", e.item(e.c.JacketM))); !errors.Is(err, rentalsapp.ErrNotACustomer) {
		t.Fatalf("a booking for a staff account: err = %v", err)
	}
	if _, err := e.svc.PlaceBookingFor(ctx, e.staff, "no-such-user", e.at("2026-11-10", "morning", e.item(e.c.JacketM))); !errors.Is(err, rentalsapp.ErrNotACustomer) {
		t.Fatalf("a booking for an unknown account: err = %v", err)
	}

	b, err := e.svc.PlaceBookingFor(ctx, e.staff, walkIn.UserID, e.at("2026-11-10", "morning", e.item(e.c.JacketM)))
	if err != nil {
		t.Fatal(err)
	}
	if b.CustomerID != walkIn.UserID {
		t.Fatalf("customer = %s, want %s", b.CustomerID, walkIn.UserID)
	}
	if got := e.count(`SELECT count(*) FROM booking_transitions WHERE booking_id = $1 AND action = $2 AND actor_id = $3`,
		string(b.ID), string(rentals.ActionCreate), string(e.staff.UserID)); got != 1 {
		t.Fatalf("creation transitions by staff = %d", got)
	}
	if got := e.count(`SELECT count(*) FROM audit_events WHERE action = 'booking.created_on_behalf' AND resource_id = $1
		AND actor_id = $2 AND refs->>'customer_id' = $3`, string(b.ID), string(e.staff.UserID), string(walkIn.UserID)); got != 1 {
		t.Fatalf("audit events = %d", got)
	}
	sent := n.sent(b.Code)
	if len(sent) != 1 || !slices.ContainsFunc(sent, func(s string) bool { return len(s) > 6 && s[:6] == "placed" }) {
		t.Fatalf("emails = %v, want only the customer's", sent)
	}
	mine, _, err := e.svc.MyBookings(ctx, walkIn, false, 1, 20)
	if err != nil || !slices.ContainsFunc(mine, func(x rentalsapp.Summary) bool { return x.Booking.ID == b.ID }) {
		t.Fatalf("the customer's own bookings = %v, %v", mine, err)
	}
}

// D54: at the counter the slot under way can still be booked and the
// minimum lead time is waived; online it cannot. A slot that has ended is
// refused at the counter too.
func TestCounterBookingTakesTheSlotUnderWay(t *testing.T) {
	e := setup(t)
	ctx := context.Background()
	e.f.Assets(e.c.JacketM, 2)
	walkIn := e.customer("walk-in")
	// 10:00 on Tuesday 2026-11-10: the morning slot (09:00-11:00) is under way.
	e.clock.Set(time.Date(2026, 11, 10, 3, 0, 0, 0, time.UTC))

	if _, err := e.svc.PlaceBooking(ctx, walkIn, e.at("2026-11-10", "morning", e.item(e.c.JacketM))); !errors.Is(err, rentals.ErrPickupTooSoon) {
		t.Fatalf("online, the slot under way: err = %v", err)
	}
	cal, err := e.svc.CounterCalendar(ctx, e.staff, pgtest.Date(t, "2026-11-10"), pgtest.Date(t, "2026-11-10"), rentals.LegStore)
	if err != nil || len(cal.Days) != 1 || len(cal.Days[0].Slots) != 2 {
		t.Fatalf("counter calendar = %+v, %v", cal, err)
	}
	online, err := e.svc.Calendar(ctx, pgtest.Date(t, "2026-11-10"), pgtest.Date(t, "2026-11-10"), rentals.LegStore)
	if err != nil || len(online.Days[0].Slots) != 1 || online.Days[0].Slots[0].ID != "afternoon" {
		t.Fatalf("online calendar must offer only the afternoon: %+v, %v", online, err)
	}
	if _, err := e.svc.QuoteAtCounter(ctx, e.staff, walkIn.UserID, e.at("2026-11-10", "morning", e.item(e.c.JacketM))); err != nil {
		t.Fatalf("counter quote: %v", err)
	}
	b, err := e.svc.PlaceBookingFor(ctx, e.staff, walkIn.UserID, e.at("2026-11-10", "morning", e.item(e.c.JacketM)))
	if err != nil {
		t.Fatalf("counter booking in the slot under way: %v", err)
	}
	if !b.Schedule.PickupAt.Equal(time.Date(2026, 11, 10, 2, 0, 0, 0, time.UTC)) {
		t.Fatalf("pickup = %s, want the slot start", b.Schedule.PickupAt)
	}

	e.clock.Set(time.Date(2026, 11, 10, 4, 30, 0, 0, time.UTC)) // 11:30, the morning slot is over
	if _, err := e.svc.PlaceBookingFor(ctx, e.staff, walkIn.UserID, e.at("2026-11-10", "morning", e.item(e.c.JacketM))); !errors.Is(err, rentals.ErrPickupTooSoon) {
		t.Fatalf("a slot that has ended: err = %v", err)
	}
}

// D35, D54: the unpaid-hold limit counts the customer's holds, whoever
// placed them.
func TestCounterBookingsCountTowardsTheCustomersHolds(t *testing.T) {
	e := setup(t)
	ctx := context.Background()
	e.f.Assets(e.c.JacketM, 3)
	e.limitHolds(1)
	walkIn, someone := e.customer("walk-in"), e.customer("someone")
	e.place(walkIn, e.at("2026-11-10", "morning", e.item(e.c.JacketM)))
	if _, err := e.svc.PlaceBookingFor(ctx, e.staff, walkIn.UserID, e.at("2026-11-11", "morning", e.item(e.c.JacketM))); !errors.Is(err, rentals.ErrTooManyUnpaidHolds) {
		t.Fatalf("second unpaid hold of the same customer: err = %v", err)
	}
	if _, err := e.svc.PlaceBookingFor(ctx, e.staff, someone.UserID, e.at("2026-11-11", "morning", e.item(e.c.JacketM))); err != nil {
		t.Fatalf("another customer's first hold: %v", err)
	}
}

// D54: a counter booking and an online booking racing for the last jacket:
// exactly one wins.
func TestCounterAndOnlineRaceForTheLastJacket(t *testing.T) {
	e := setup(t)
	ctx := context.Background()
	for round := range 3 {
		e.f.Assets(e.c.JacketM, 1)
		online, walkIn := e.customer(fmt.Sprintf("online-%d", round)), e.customer(fmt.Sprintf("walk-in-%d", round))
		date := fmt.Sprintf("2026-11-%d", 23+round)
		errs := e.behind(shelf, string(e.c.JacketM),
			func() error {
				_, err := e.svc.PlaceBooking(ctx, online, e.at(date, "morning", e.item(e.c.JacketM)))
				return err
			},
			func() error {
				_, err := e.svc.PlaceBookingFor(ctx, e.staff, walkIn.UserID, e.at(date, "morning", e.item(e.c.JacketM)))
				return err
			})
		if succeeded(errs) != 1 {
			t.Fatalf("round %d: errs = %v, want one winner", round, errs)
		}
		for _, err := range errs {
			if err != nil && !errors.Is(err, inventory.ErrInsufficientInventory) {
				t.Fatalf("round %d: loser err = %v", round, err)
			}
		}
	}
}
