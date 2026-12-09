package notifications_test

import (
	"context"
	"errors"
	"strings"
	"testing"
	"time"

	"webee_rentor/internal/identity"
	"webee_rentor/internal/money"
	"webee_rentor/internal/notifications"
	"webee_rentor/internal/platform/postgres"
	"webee_rentor/internal/rentals"
)

func bookingMail(t *testing.T, emailOf notifications.EmailLookup) (*notifications.BookingMail, *fakeWriter) {
	t.Helper()
	w := &fakeWriter{}
	m, err := notifications.NewBookingMail(w, "Shop", "shop@example.test", "Chuyển khoản theo mã đơn.", emailOf)
	if err != nil {
		t.Fatal(err)
	}
	return m, w
}

func customerEmail(context.Context, postgres.Querier, identity.UserID) (string, error) {
	return "khach@example.test", nil
}

func noAddress(t *testing.T) notifications.EmailLookup {
	return func(context.Context, postgres.Querier, identity.UserID) (string, error) {
		t.Fatal("no address is needed for an event nobody is told about")
		return "", nil
	}
}

func TestBookingMailSendsTheDeadlineInVietnamTime(t *testing.T) {
	m, w := bookingMail(t, customerEmail)
	deadline := time.Date(2026, 11, 13, 2, 0, 0, 0, time.UTC)
	if err := m.BookingChanged(context.Background(), nil, "u1", "BK123", rentals.ActionReportMissing, deadline); err != nil {
		t.Fatal(err)
	}
	got := w.messages()
	if len(got) != 1 || got[0].To != "khach@example.test" || !strings.Contains(got[0].Body, "BK123") || !strings.Contains(got[0].Body, "09:00 13/11/2026") {
		t.Fatalf("messages = %+v", got)
	}
}

func TestBookingMailReportsAnUnknownCustomer(t *testing.T) {
	missing := errors.New("no such user")
	m, _ := bookingMail(t, func(context.Context, postgres.Querier, identity.UserID) (string, error) { return "", missing })
	if err := m.BookingChanged(context.Background(), nil, "u1", "BK123", rentals.ActionConfirm, time.Time{}); !errors.Is(err, missing) {
		t.Fatalf("err = %v", err)
	}
}

func TestBookingMailIgnoresEventsWithoutATemplate(t *testing.T) {
	m, w := bookingMail(t, noAddress(t))
	if err := m.BookingChanged(context.Background(), nil, "u1", "BK123", rentals.ActionStartPreparation, time.Time{}); err != nil || len(w.got) != 0 {
		t.Fatal(err, w.got)
	}
}

// A quoted change tells the customer what to pay and until when, in Vietnam
// time and the way amounts are written in Vietnamese.
func TestModificationMailSaysWhatToPayAndUntilWhen(t *testing.T) {
	m, w := bookingMail(t, customerEmail)
	due, err := money.New(1_080_000, money.VND)
	if err != nil {
		t.Fatal(err)
	}
	hold := time.Date(2026, 11, 13, 2, 15, 0, 0, time.UTC)
	for _, st := range []rentals.ModificationStatus{rentals.ModAwaitingPayment, rentals.ModConfirmed, rentals.ModRejected, rentals.ModExpired} {
		if err := m.ModificationChanged(context.Background(), nil, "u1", "BK123", st, due, hold); err != nil {
			t.Fatal(err)
		}
	}
	got := w.messages()
	if len(got) != 4 {
		t.Fatalf("messages = %d", len(got))
	}
	if b := got[0].Body; !strings.Contains(b, "BK123") || !strings.Contains(b, "1.080.000đ") || !strings.Contains(b, "09:15 13/11/2026") {
		t.Fatalf("awaiting payment body = %s", b)
	}
	for _, msg := range got[1:] {
		if !strings.Contains(msg.Body, "BK123") || strings.Contains(msg.Body, "1.080.000") {
			t.Fatalf("body = %s", msg.Body)
		}
	}
}

func TestModificationMailIgnoresOpenAndWithdrawnRequests(t *testing.T) {
	m, _ := bookingMail(t, noAddress(t))
	for _, st := range []rentals.ModificationStatus{rentals.ModRequested, rentals.ModCancelled} {
		if err := m.ModificationChanged(context.Background(), nil, "u1", "BK123", st, money.Zero(money.VND), time.Time{}); err != nil {
			t.Fatal(err)
		}
	}
}

// D49: reminders carry their key so a second run stores nothing; times are
// in Vietnam time, also across midnight.
func TestReminderMail(t *testing.T) {
	m, w := bookingMail(t, customerEmail)
	ctx := context.Background()
	late := time.Date(2026, 11, 10, 17, 30, 0, 0, time.UTC) // 00:30 on 11/11 in Vietnam
	for _, r := range []rentals.Reminder{
		{Kind: rentals.RemindPickup, Key: "k-pickup", At: late},
		{Kind: rentals.RemindDue, Key: "k-due", At: late},
		{Kind: rentals.RemindOverdue, Key: "k-over-2", At: late, Round: 2},
	} {
		if err := m.Remind(ctx, nil, "u1", "BK9", r); err != nil {
			t.Fatal(err)
		}
	}
	if len(w.got) != 3 {
		t.Fatalf("stored %d", len(w.got))
	}
	for i, key := range []string{"k-pickup", "k-due", "k-over-2"} {
		if w.got[i].key != key || !strings.Contains(w.got[i].msg.Body, "00:30 11/11/2026") || !strings.Contains(w.got[i].msg.Body, "BK9") {
			t.Fatalf("reminder %d = %+v", i, w.got[i])
		}
	}
	if !strings.Contains(w.got[2].msg.Subject, "lần 2") {
		t.Fatalf("overdue subject = %q", w.got[2].msg.Subject)
	}
}

// D49: money and complaint events reach the customer; staff events reach the
// shop's address, and none is sent when it is not set.
func TestEventMailAndShopMail(t *testing.T) {
	m, w := bookingMail(t, customerEmail)
	ctx := context.Background()
	amount, _ := money.New(250_000, money.VND)
	_ = m.RefundPaid(ctx, nil, "u1", "BK1", amount)
	_ = m.FeeApproved(ctx, nil, "u1", "BK1", rentals.FeeCleaning, amount)
	_ = m.ComplaintDecided(ctx, nil, "u1", "BK1", rentals.ComplaintRejected)
	_ = m.ShopNewBooking(ctx, nil, "BK1", rentals.ConfirmByStaff, amount, time.Now())
	_ = m.ShopNewComplaint(ctx, nil, "BK1", rentals.ComplaintWrongItem)
	got := w.messages()
	if len(got) != 5 || !strings.Contains(got[0].Body, "250.000đ") || !strings.Contains(got[1].Body, "phí vệ sinh") ||
		got[2].To != "khach@example.test" || got[3].To != "shop@example.test" || !strings.Contains(got[4].Body, "sai món") {
		t.Fatalf("messages = %+v", got)
	}
	silent, err := notifications.NewBookingMail(w, "Shop", " ", "", customerEmail)
	if err != nil {
		t.Fatal(err)
	}
	if err := silent.ShopNewBooking(ctx, nil, "BK2", rentals.ConfirmAuto, amount, time.Now()); err != nil || len(w.got) != 5 {
		t.Fatalf("no shop address must send nothing: %v, %d", err, len(w.got))
	}
}

// T11: a new booking tells the customer what to pay and until when, with the
// shop's payment instructions, and tells the shop to record the payment
// before the hold ends when the booking confirms itself.
func TestNewBookingMailTellsWhatToPayBeforeTheHoldEnds(t *testing.T) {
	m, w := bookingMail(t, customerEmail)
	ctx := context.Background()
	due, _ := money.New(150_000, money.VND)
	zero := money.Zero(money.VND)
	hold := time.Date(2026, 12, 9, 3, 30, 0, 0, time.UTC)
	if err := m.BookingPlaced(ctx, nil, "u1", "BK1", rentals.ConfirmAuto, due, hold); err != nil {
		t.Fatal(err)
	}
	if err := m.ShopNewBooking(ctx, nil, "BK1", rentals.ConfirmAuto, due, hold); err != nil {
		t.Fatal(err)
	}
	if err := m.BookingPlaced(ctx, nil, "u1", "BK2", rentals.ConfirmByStaff, zero, hold); err != nil {
		t.Fatal(err)
	}
	if err := m.ShopNewBooking(ctx, nil, "BK2", rentals.ConfirmByStaff, zero, hold); err != nil {
		t.Fatal(err)
	}
	got := w.messages()
	if len(got) != 4 {
		t.Fatalf("messages = %+v", got)
	}
	placed, shop, staff, shopStaff := got[0], got[1], got[2], got[3]
	for _, want := range []string{"BK1", "150.000đ", "10:30 09/12/2026", "Cách thanh toán: Chuyển khoản theo mã đơn."} {
		if !strings.Contains(placed.Body, want) {
			t.Fatalf("customer email lacks %q: %s", want, placed.Body)
		}
	}
	if placed.To != "khach@example.test" || placed.Kind != "booking_placed" || !strings.Contains(placed.Subject, "chờ thanh toán") {
		t.Fatalf("customer email = %+v", placed)
	}
	if shop.To != "shop@example.test" || !strings.Contains(shop.Subject, "chờ thanh toán") ||
		!strings.Contains(shop.Body, "150.000đ") || !strings.Contains(shop.Body, "10:30 09/12/2026") {
		t.Fatalf("shop email = %+v", shop)
	}
	if !strings.Contains(staff.Subject, "chờ xác nhận") || strings.Contains(staff.Body, "Cách thanh toán") || strings.Contains(staff.Body, "0đ") {
		t.Fatalf("nothing to pay must not ask for money: %+v", staff)
	}
	if !strings.Contains(shopStaff.Subject, "chờ xác nhận") || !strings.Contains(shopStaff.Body, "10:30 09/12/2026") {
		t.Fatalf("staff-confirmed shop email = %+v", shopStaff)
	}
}
