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
	"webee_rentor/internal/rentals"
)

func bookingMail(t *testing.T, s notifications.Sender, emailOf func(context.Context, identity.UserID) (string, error)) *notifications.BookingMail {
	t.Helper()
	m, err := notifications.NewBookingMail(queue(t, s, 10), "Shop", emailOf)
	if err != nil {
		t.Fatal(err)
	}
	return m
}

func TestBookingMailSendsTheDeadlineInVietnamTime(t *testing.T) {
	s := &fakeSender{}
	q := queue(t, s, 10)
	m, err := notifications.NewBookingMail(q, "Shop", func(context.Context, identity.UserID) (string, error) { return "khach@example.test", nil })
	if err != nil {
		t.Fatal(err)
	}
	deadline := time.Date(2026, 11, 13, 2, 0, 0, 0, time.UTC)
	if err := m.BookingChanged(context.Background(), "u1", "BK123", rentals.ActionReportMissing, deadline); err != nil {
		t.Fatal(err)
	}
	if err := q.Close(context.Background()); err != nil {
		t.Fatal(err)
	}
	got := s.messages()
	if len(got) != 1 || got[0].To != "khach@example.test" || !strings.Contains(got[0].Body, "BK123") || !strings.Contains(got[0].Body, "09:00 13/11/2026") {
		t.Fatalf("messages = %+v", got)
	}
}

func TestBookingMailReportsAnUnknownCustomer(t *testing.T) {
	missing := errors.New("no such user")
	m := bookingMail(t, &fakeSender{}, func(context.Context, identity.UserID) (string, error) { return "", missing })
	if err := m.BookingChanged(context.Background(), "u1", "BK123", rentals.ActionConfirm, time.Time{}); !errors.Is(err, missing) {
		t.Fatalf("err = %v", err)
	}
}

func TestBookingMailIgnoresEventsWithoutATemplate(t *testing.T) {
	m := bookingMail(t, &fakeSender{}, func(context.Context, identity.UserID) (string, error) {
		t.Fatal("no address is needed for an event nobody is told about")
		return "", nil
	})
	if err := m.BookingChanged(context.Background(), "u1", "BK123", rentals.ActionStartPreparation, time.Time{}); err != nil {
		t.Fatal(err)
	}
}

// A quoted change tells the customer what to pay and until when, in Vietnam
// time and the way amounts are written in Vietnamese.
func TestModificationMailSaysWhatToPayAndUntilWhen(t *testing.T) {
	s := &fakeSender{}
	q := queue(t, s, 10)
	m, err := notifications.NewBookingMail(q, "Shop", func(context.Context, identity.UserID) (string, error) { return "khach@example.test", nil })
	if err != nil {
		t.Fatal(err)
	}
	due, err := money.New(1_080_000, money.VND)
	if err != nil {
		t.Fatal(err)
	}
	hold := time.Date(2026, 11, 13, 2, 15, 0, 0, time.UTC)
	for _, st := range []rentals.ModificationStatus{rentals.ModAwaitingPayment, rentals.ModConfirmed, rentals.ModRejected, rentals.ModExpired} {
		if err := m.ModificationChanged(context.Background(), "u1", "BK123", st, due, hold); err != nil {
			t.Fatal(err)
		}
	}
	if err := q.Close(context.Background()); err != nil {
		t.Fatal(err)
	}
	got := s.messages()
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
	m := bookingMail(t, &fakeSender{}, func(context.Context, identity.UserID) (string, error) {
		t.Fatal("no address is needed for an event nobody is told about")
		return "", nil
	})
	for _, st := range []rentals.ModificationStatus{rentals.ModRequested, rentals.ModCancelled} {
		if err := m.ModificationChanged(context.Background(), "u1", "BK123", st, money.Zero(money.VND), time.Time{}); err != nil {
			t.Fatal(err)
		}
	}
}
