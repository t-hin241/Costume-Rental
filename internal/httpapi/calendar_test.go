package httpapi_test

import (
	"context"
	"net/http"
	"slices"
	"strings"
	"testing"
)

type calendarBody struct {
	Slots []struct {
		Kind    string `json:"kind"`
		Weekday int    `json:"weekday"`
		Start   string `json:"start"`
	} `json:"slots"`
	Closures []struct {
		Date   string `json:"date"`
		Reason string `json:"reason"`
	} `json:"closures"`
	RecurringClosures []struct {
		Date string `json:"date"`
	} `json:"recurring_closures"`
	AffectedBookings []struct {
		Code     string `json:"code"`
		PickupAt string `json:"pickup_at"`
		OnPickup bool   `json:"on_pickup"`
		OnDue    bool   `json:"on_due"`
	} `json:"affected_bookings"`
}

// T11: the store calendar page closes and reopens dates over HTTP and lists
// the bookings staff must reschedule.
func TestAdminClosesTheStoreOverHTTP(t *testing.T) {
	s := newShop(t)
	s.f.Assets(s.c.JacketM, 1)
	t.Cleanup(func() {
		ctx := context.Background()
		if _, err := s.f.Pool.Exec(ctx, `DELETE FROM store_closures WHERE closed_on = '2026-11-24'`); err != nil {
			t.Fatal(err)
		}
		if _, err := s.f.Pool.Exec(ctx, `DELETE FROM store_recurring_closures WHERE month = 11 AND day = 24`); err != nil {
			t.Fatal(err)
		}
	})
	b := decode[detailBody](t, s.send(s.customer, "POST", "/bookings", s.order(s.c.JacketM, "2026-11-24", "calendar", ""), http.StatusCreated))

	added := decode[calendarBody](t, s.send(s.a, "POST", "/admin/store-calendar/closures", `{"date":"2026-11-24","reason":"Nghỉ đột xuất"}`, http.StatusCreated))
	i := slices.IndexFunc(added.AffectedBookings, func(a struct {
		Code     string `json:"code"`
		PickupAt string `json:"pickup_at"`
		OnPickup bool   `json:"on_pickup"`
		OnDue    bool   `json:"on_due"`
	}) bool {
		return a.Code == b.Code
	})
	if i < 0 || !added.AffectedBookings[i].OnPickup || !strings.HasSuffix(added.AffectedBookings[i].PickupAt, "Z") {
		t.Fatalf("affected = %+v", added.AffectedBookings)
	}
	s.send(s.a, "POST", "/admin/store-calendar/closures", `{"date":"2026-11-24","reason":"Lặp"}`, http.StatusConflict)
	s.send(s.a, "POST", "/admin/store-calendar/closures", `{"date":"24/11/2026","reason":"Nghỉ"}`, http.StatusBadRequest)
	s.send(s.a, "POST", "/admin/store-calendar/closures", `{"date":"2026-10-01","reason":"Nghỉ"}`, http.StatusBadRequest)

	view := decode[calendarBody](t, s.send(s.a, "GET", "/admin/store-calendar", "", http.StatusOK))
	if !slices.ContainsFunc(view.Closures, func(c struct {
		Date   string `json:"date"`
		Reason string `json:"reason"`
	}) bool {
		return c.Date == "2026-11-24" && c.Reason == "Nghỉ đột xuất"
	}) || len(view.Slots) == 0 || len(view.AffectedBookings) == 0 {
		t.Fatalf("view = %+v", view)
	}

	s.send(s.a, "DELETE", "/admin/store-calendar/closures/2026-11-24", `{"reason":"Mở lại"}`, http.StatusNoContent)
	s.send(s.a, "DELETE", "/admin/store-calendar/closures/2026-11-24", `{"reason":"Mở lại"}`, http.StatusNotFound)

	s.send(s.a, "POST", "/admin/store-calendar/recurring-closures", `{"date":"11-24","reason":"Ngày thành lập"}`, http.StatusCreated)
	s.send(s.a, "POST", "/admin/store-calendar/recurring-closures", `{"date":"02-30","reason":"Sai"}`, http.StatusBadRequest)
	s.send(s.a, "DELETE", "/admin/store-calendar/recurring-closures/11-24", `{"reason":"Mở lại"}`, http.StatusNoContent)
}
