package rentalsapp_test

import (
	"bytes"
	"context"
	"errors"
	"slices"
	"strings"
	"testing"
	"time"

	"webee_rentor/internal/businesstime"
	"webee_rentor/internal/identity"
	"webee_rentor/internal/identity/identitypg"
	"webee_rentor/internal/notifications"
	"webee_rentor/internal/payments"
	"webee_rentor/internal/platform/postgres"
	"webee_rentor/internal/platform/secretbox"
	"webee_rentor/internal/rentals"
	"webee_rentor/internal/rentals/rentalsapp"
)

// withRealMail wires the real booking mail and outbox, so tests see the
// rows a server would send.
func (e *env) withRealMail() {
	e.t.Helper()
	box, err := secretbox.New(bytes.Repeat([]byte{9}, 32))
	if err != nil {
		e.t.Fatal(err)
	}
	out, err := notifications.NewOutbox(box)
	if err != nil {
		e.t.Fatal(err)
	}
	mail, err := notifications.NewBookingMail(out.Apply(notifications.WithOutboxClock(e.clock.Now)), "Shop", "shop@example.test",
		func(ctx context.Context, q postgres.Querier, id identity.UserID) (string, error) {
			people, err := identitypg.Contacts(ctx, q, []identity.UserID{id})
			if err != nil {
				return "", err
			}
			return people[id].Email, nil
		})
	if err != nil {
		e.t.Fatal(err)
	}
	loc, err := businesstime.LoadLocation()
	if err != nil {
		e.t.Fatal(err)
	}
	e.svc = rentalsapp.New(e.f.Pool, loc, rentalsapp.WithClock(e.clock.Now), rentalsapp.WithNotifier(mail))
}

func (e *env) outbox(where string, args ...any) int {
	e.t.Helper()
	return e.count(`SELECT count(*) FROM notification_outbox WHERE `+where, args...)
}

// T06: an email is stored with the change it reports, exactly once, and a
// refused change stores none.
func TestEmailsAreStoredWithTheChange(t *testing.T) {
	e := setup(t)
	e.withRealMail()
	ctx := context.Background()
	e.f.Assets(e.c.JacketM, 2)
	a := e.f.User("a", identity.RoleCustomer)
	shop := e.outbox(`kind = 'shop_new_booking'`)
	b := e.place(a, e.at("2026-11-10", "morning", e.item(e.c.JacketM)))
	if got := e.outbox(`kind = 'shop_new_booking'`); got != shop+1 {
		t.Fatalf("shop emails %d, want %d: the fixture confirms by staff", got, shop+1)
	}
	confirms := e.outbox(`kind = $1`, string(rentals.ActionConfirm))
	if _, err := e.svc.Confirm(ctx, e.staff, b.ID); !errors.Is(err, rentals.ErrInsufficientFunds) {
		t.Fatalf("err = %v", err)
	}
	if e.outbox(`kind = $1`, string(rentals.ActionConfirm)) != confirms {
		t.Fatal("a refused confirmation stored an email")
	}
	cancels := e.outbox(`kind = $1`, string(rentals.ActionCancel))
	if _, err := e.svc.Cancel(ctx, a, b.ID, rentalsapp.CancelInput{Reason: rentals.CancelCustomerRequest}); err != nil {
		t.Fatal(err)
	}
	if e.outbox(`kind = $1`, string(rentals.ActionCancel)) != cancels+1 {
		t.Fatal("the cancellation email is not stored exactly once")
	}
}

// D49: the reminder job stores each reminder once, however often it runs.
func TestRemindersAreStoredOnce(t *testing.T) {
	e := setup(t)
	e.withRealMail()
	ctx := context.Background()
	e.f.Assets(e.c.JacketM, 2)
	a := e.f.User("a", identity.RoleCustomer)
	run := func(times int) {
		for range times {
			if _, err := e.svc.SendReminders(ctx); err != nil {
				t.Fatal(err)
			}
		}
	}
	keys := func(id rentals.BookingID, kind string) int {
		return e.outbox(`dedupe_key LIKE $1`, "remind:"+kind+":"+string(id)+":%")
	}

	waiting := e.place(a, e.at("2026-11-10", "morning", e.item(e.c.JacketM)))
	e.payInFull(waiting)
	if _, err := e.svc.Confirm(ctx, e.staff, waiting.ID); err != nil {
		t.Fatal(err)
	}
	e.clock.Set(waiting.Schedule.PickupAt.Add(-25 * time.Hour))
	run(2)
	if keys(waiting.ID, "pickup") != 0 {
		t.Fatal("reminded more than a day before pickup")
	}
	e.clock.Set(waiting.Schedule.PickupAt.Add(-23 * time.Hour))
	run(3)
	if n := keys(waiting.ID, "pickup"); n != 1 {
		t.Fatalf("pickup reminders = %d", n)
	}

	out := e.place(a, e.at("2026-11-10", "morning", e.item(e.c.JacketM)))
	e.handOver(out, out.Schedule.PickupAt)
	due, grace := out.Schedule.DueAt, out.Policy.LateFee.Grace
	e.clock.Set(due.Add(-2 * time.Hour))
	run(2)
	e.clock.Set(due.Add(grace / 2))
	run(2)
	if n := keys(out.ID, "due"); n != 1 || keys(out.ID, "overdue") != 0 {
		t.Fatalf("due reminders = %d, overdue %d", n, keys(out.ID, "overdue"))
	}
	for _, h := range []time.Duration{1, 2, 25, 49, 300} {
		e.clock.Set(due.Add(grace + h*time.Hour))
		run(2)
	}
	if n := keys(out.ID, "overdue"); n != rentals.MaxOverdueReminders {
		t.Fatalf("overdue reminders = %d, want %d", n, rentals.MaxOverdueReminders)
	}
}

// D49: approving a fee and paying out a refund tell the customer.
func TestFeeAndRefundEmails(t *testing.T) {
	e := setup(t)
	ctx := context.Background()
	n := &notices{}
	e.withNotices(n)
	asset := e.f.Assets(e.c.JacketM, 1)[0]
	a := e.f.User("a", identity.RoleCustomer)
	b := e.place(a, e.at("2026-11-10", "morning", e.item(e.c.JacketM)))
	e.settledFee(b, asset)
	if !slices.Contains(n.sent(b.Code), "fee CLEANING 100000") {
		t.Fatalf("emails = %v", n.sent(b.Code))
	}
	refund := refundOf(t, e.ledger(b.ID), payments.BucketSecurity)
	if _, err := e.svc.ApproveRefund(ctx, e.finance, b.ID, refund.ID); err != nil {
		t.Fatal(err)
	}
	if slices.ContainsFunc(n.sent(b.Code), func(s string) bool { return strings.HasPrefix(s, "refund") }) {
		t.Fatal("an approved refund is not paid yet")
	}
	if _, err := e.svc.RecordCounterRefund(ctx, e.staff, b.ID, refund.ID, cash); err != nil {
		t.Fatal(err)
	}
	if !slices.Contains(n.sent(b.Code), "refund 200000") {
		t.Fatalf("emails = %v", n.sent(b.Code))
	}
}
