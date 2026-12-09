package rentalsapp_test

import (
	"context"
	"errors"
	"slices"
	"testing"

	"webee_rentor/internal/businesstime"
	"webee_rentor/internal/identity"
	"webee_rentor/internal/platform/postgres/pgtest"
	"webee_rentor/internal/rentals"
	"webee_rentor/internal/rentals/rentalsapp"
	"webee_rentor/internal/rentals/rentalspg"
)

// codes lists the booking codes among rows; the package database is shared,
// so tests look only for their own bookings.
func codes(rows []rentalspg.ClosedDayBooking) []string {
	out := make([]string, 0, len(rows))
	for _, r := range rows {
		out = append(out, r.Code)
	}
	return out
}

func find(rows []rentalspg.ClosedDayBooking, code string) (rentalspg.ClosedDayBooking, bool) {
	i := slices.IndexFunc(rows, func(r rentalspg.ClosedDayBooking) bool { return r.Code == code })
	if i < 0 {
		return rentalspg.ClosedDayBooking{}, false
	}
	return rows[i], true
}

// T11: an admin closes a date on the store calendar page with an audit
// event; new bookings can no longer use it, bookings already placed keep
// their schedule (D25) and are listed for staff to reschedule, and the date
// can be opened again.
func TestAdminClosesADateAndSeesTheBookingsOnIt(t *testing.T) {
	e := setup(t)
	ctx := context.Background()
	e.f.Assets(e.c.JacketM, 2)
	a := e.f.User("a", identity.RoleCustomer)
	owner := e.f.User("owner", identity.RoleAdmin)
	b := e.place(a, e.at("2026-11-24", "morning", e.item(e.c.JacketM))) // due 2026-11-25 09:00
	due := pgtest.Date(t, "2026-11-25")
	t.Cleanup(func() {
		if _, err := e.f.Pool.Exec(context.Background(), `DELETE FROM store_closures WHERE closed_on IN ('2026-11-25', '2026-11-24')`); err != nil {
			t.Fatal(err)
		}
	})

	if _, err := e.svc.AddClosure(ctx, e.staff, due, "Nghỉ đột xuất"); !errors.Is(err, identity.ErrForbidden) {
		t.Fatalf("staff closing a date: err = %v", err)
	}
	if _, err := e.svc.AddClosure(ctx, owner, pgtest.Date(t, "2026-10-31"), "Nghỉ"); !errors.Is(err, rentalsapp.ErrClosurePast) {
		t.Fatalf("closing a past date: err = %v", err)
	}
	if _, err := e.svc.AddClosure(ctx, owner, due, "  "); err == nil {
		t.Fatal("a closure needs a reason customers can read")
	}

	affected, err := e.svc.AddClosure(ctx, owner, due, "Nghỉ đột xuất")
	if err != nil {
		t.Fatal(err)
	}
	got, ok := find(affected, b.Code)
	if !ok || got.OnPickup || !got.OnDue || got.Status != rentals.StatusPendingConfirmation {
		t.Fatalf("affected = %+v, want %s returning on the closed day", affected, b.Code)
	}
	if _, err := e.svc.AddClosure(ctx, owner, due, "Nghỉ đột xuất"); !errors.Is(err, rentalsapp.ErrAlreadyClosed) {
		t.Fatalf("closing twice: err = %v", err)
	}
	if n := e.count(`SELECT count(*) FROM audit_events WHERE action = 'store.closure_added' AND resource_id = '2026-11-25' AND actor_id = $1`, string(owner.UserID)); n != 1 {
		t.Fatalf("audit events = %d, want 1", n)
	}

	// The booking keeps its schedule; a new one can no longer return then.
	if _, err := e.svc.PlaceBooking(ctx, a, e.at("2026-11-24", "morning", e.item(e.c.JacketM))); !errors.Is(err, rentals.ErrReturnOutsideSlots) {
		t.Fatalf("a new booking due on the closed day: err = %v", err)
	}
	view, err := e.svc.StoreCalendarForEdit(ctx, owner)
	if err != nil {
		t.Fatal(err)
	}
	if !slices.ContainsFunc(view.Closures, func(c rentalspg.Closure) bool { return c.Date == due && c.Reason == "Nghỉ đột xuất" }) {
		t.Fatalf("closures = %+v", view.Closures)
	}
	if !slices.Contains(codes(view.Affected), b.Code) || len(view.Slots) == 0 {
		t.Fatalf("view = %+v", view)
	}
	if _, err := e.svc.StoreCalendarForEdit(ctx, e.staff); !errors.Is(err, identity.ErrForbidden) {
		t.Fatalf("staff reading the page: err = %v", err)
	}

	if err := e.svc.RemoveClosure(ctx, owner, due, ""); err == nil {
		t.Fatal("reopening needs a reason")
	}
	if err := e.svc.RemoveClosure(ctx, owner, due, "Mở lại"); err != nil {
		t.Fatal(err)
	}
	if err := e.svc.RemoveClosure(ctx, owner, due, "Mở lại"); !errors.Is(err, rentalsapp.ErrNotClosed) {
		t.Fatalf("reopening twice: err = %v", err)
	}
	if view, err = e.svc.StoreCalendarForEdit(ctx, owner); err != nil || slices.Contains(codes(view.Affected), b.Code) {
		t.Fatalf("after reopening: %v, affected %v", err, codes(view.Affected))
	}
	e.place(a, e.at("2026-11-24", "morning", e.item(e.c.JacketM)))
}

// T11, D25: a yearly closure added on the page lists the bookings on any
// such day and is removed the same way.
func TestAdminClosesAMonthDayEveryYear(t *testing.T) {
	e := setup(t)
	ctx := context.Background()
	e.f.Assets(e.c.JacketM, 1)
	a := e.f.User("a", identity.RoleCustomer)
	owner := e.f.User("owner", identity.RoleAdmin)
	b := e.place(a, e.at("2026-11-26", "morning", e.item(e.c.JacketM)))
	day, err := businesstime.ParseMonthDay("11-26")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		if _, err := e.f.Pool.Exec(context.Background(), `DELETE FROM store_recurring_closures WHERE month = 11 AND day = 26`); err != nil {
			t.Fatal(err)
		}
	})
	affected, err := e.svc.AddRecurringClosure(ctx, owner, day, "Ngày thành lập cửa hàng")
	if err != nil {
		t.Fatal(err)
	}
	if got, ok := find(affected, b.Code); !ok || !got.OnPickup || got.OnDue {
		t.Fatalf("affected = %+v, want %s picked up on the closed day", affected, b.Code)
	}
	if _, err := e.svc.AddRecurringClosure(ctx, owner, day, "Lặp"); !errors.Is(err, rentalsapp.ErrAlreadyClosed) {
		t.Fatalf("closing twice: err = %v", err)
	}
	view, err := e.svc.StoreCalendarForEdit(ctx, owner)
	if err != nil || !slices.ContainsFunc(view.Recurring, func(c rentalspg.RecurringClosure) bool { return c.Date == day }) {
		t.Fatalf("recurring = %+v, err %v", view.Recurring, err)
	}
	if err := e.svc.RemoveRecurringClosure(ctx, owner, day, "Mở lại"); err != nil {
		t.Fatal(err)
	}
	if err := e.svc.RemoveRecurringClosure(ctx, owner, day, "Mở lại"); !errors.Is(err, rentalsapp.ErrNotClosed) {
		t.Fatalf("reopening twice: err = %v", err)
	}
	if n := e.count(`SELECT count(*) FROM audit_events WHERE action LIKE 'store.recurring_closure_%' AND resource_id = '11-26'`); n != 2 {
		t.Fatalf("audit events = %d, want 2", n)
	}
}
