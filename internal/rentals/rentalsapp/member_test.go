package rentalsapp_test

import (
	"context"
	"testing"
	"time"

	"webee_rentor/internal/identity"
	"webee_rentor/internal/money"
	"webee_rentor/internal/platform/postgres/pgtest"
	"webee_rentor/internal/promotions"
	"webee_rentor/internal/promotions/promotionspg"
	"webee_rentor/internal/rentals"
)

// memberCampaign stores a live member discount and ends it when the test ends:
// the package's tests share one database.
func (e *env) memberCampaign(minCompleted int) promotions.Campaign {
	e.t.Helper()
	c := promotions.Campaign{
		ID: promotions.CampaignID(e.f.Prefix + "-member"), Name: "Khách quen", Type: promotions.TypeMember, Status: promotions.StatusActive,
		ValidFrom: pgtest.Now.Add(-24 * time.Hour), ValidUntil: pgtest.Now.Add(30 * 24 * time.Hour), Timezone: "Asia/Ho_Chi_Minh",
		ValueType: promotions.ValuePercent, Percent: 10, MinimumEligibleAmount: money.Zero(money.VND), MinCompletedBookings: minCompleted,
		Funding: promotions.FundingMerchant, PolicyVersion: "campaign-v1", Version: 1,
	}
	e.saveCampaign(c)
	e.t.Cleanup(func() {
		ended := c
		ended.Status, ended.Version = promotions.StatusEnded, 99
		e.saveCampaign(ended)
	})
	return c
}

func (e *env) saveCampaign(c promotions.Campaign) {
	e.t.Helper()
	if err := promotionspg.Save(context.Background(), e.f.Pool, c, pgtest.Now); err != nil {
		e.t.Fatal(err)
	}
}

// completeDirectly marks a booking completed without walking it through the
// rental, which other tests cover: only the count matters here.
func (e *env) completeDirectly(id rentals.BookingID) {
	e.t.Helper()
	if _, err := e.f.Pool.Exec(context.Background(), `UPDATE bookings SET status = 'COMPLETED', completed_at = $2 WHERE id = $1`, id, pgtest.Now); err != nil {
		e.t.Fatal(err)
	}
}

func discountOf(b *rentals.Booking) int64 {
	var d int64
	for _, a := range b.Discounts {
		d += a.Total.Amount()
	}
	return d
}

// Decision D60: a member discount counts the customer's completed bookings,
// read by the backend; the quote matches what placing gives; the booking keeps
// the rule it got even when the campaign changes later.
func TestMemberDiscountFollowsCompletedBookings(t *testing.T) {
	e := setup(t)
	ctx := context.Background()
	e.f.Assets(e.c.JacketM, 4)
	c := e.memberCampaign(2)
	a := e.f.User("a", identity.RoleCustomer)
	in := e.at("2026-11-10", "morning", e.item(e.c.JacketM))

	quote := func(p identity.Principal) int64 {
		t.Helper()
		q, err := e.svc.QuoteFor(ctx, p, in)
		if err != nil {
			t.Fatal(err)
		}
		return discountOf(q.Booking)
	}
	if d := quote(a); d != 0 {
		t.Fatalf("no completed booking yet: discount %d", d)
	}
	first := e.place(a, e.at("2026-11-12", "morning", e.item(e.c.JacketM)))
	e.completeDirectly(first.ID)
	if d := quote(a); d != 0 {
		t.Fatalf("one completed booking of two: discount %d", d)
	}
	second := e.place(a, e.at("2026-11-11", "morning", e.item(e.c.JacketM)))
	e.completeDirectly(second.ID)

	// 10% of the 50.000đ rent.
	if d := quote(a); d != 5_000 {
		t.Fatalf("two completed bookings: discount %d, want 5000", d)
	}
	if d := quote(identity.Principal{}); d != 0 {
		t.Fatalf("a guest quote: discount %d", d)
	}
	if d := quote(e.staff); d != 0 {
		t.Fatalf("staff quoting for themselves: discount %d", d)
	}
	other := e.f.User("other", identity.RoleCustomer)
	if d := quote(other); d != 0 {
		t.Fatalf("another customer: discount %d", d)
	}

	b := e.place(a, in)
	if discountOf(b) != 5_000 || len(b.Discounts) != 1 {
		t.Fatalf("placed discounts = %+v", b.Discounts)
	}
	if got := b.Discounts[0]; got.MinCompletedBookings != 2 || got.CustomerCompletedBookings != 2 || got.Type != promotions.TypeMember {
		t.Fatalf("snapshot = %+v", got)
	}

	// The campaign asks for more later: the booking keeps its price.
	stricter := c
	stricter.MinCompletedBookings, stricter.Version = 5, 2
	e.saveCampaign(stricter)
	got, err := e.svc.Booking(ctx, a, b.ID)
	if err != nil {
		t.Fatal(err)
	}
	if discountOf(got) != 5_000 || got.Discounts[0].MinCompletedBookings != 2 {
		t.Fatalf("after the campaign changed: %+v", got.Discounts)
	}
	if d := quote(a); d != 0 {
		t.Fatalf("new quotes follow the stricter rule: discount %d", d)
	}
}
