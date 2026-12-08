package rentalsapp

import (
	"context"
	"log/slog"
	"slices"
	"time"

	"webee_rentor/internal/identity"
	"webee_rentor/internal/inventory"
	"webee_rentor/internal/money"
	"webee_rentor/internal/rentals"
)

// Notifier tells a customer what happened to their booking. deadline is set
// when the customer has to act before it (a missing item's verification
// window).
type Notifier interface {
	BookingChanged(ctx context.Context, customer identity.UserID, code string, action rentals.Action, deadline time.Time) error
	// ModificationChanged tells the customer about a change request of their
	// booking. For a quote, due is what is left to pay and deadline is when
	// the hold ends.
	ModificationChanged(ctx context.Context, customer identity.UserID, code string, status rentals.ModificationStatus, due money.Money, deadline time.Time) error
}

// customerActions are the transitions a customer hears about. A reschedule
// is heard about only when staff moved the booking.
var customerActions = []rentals.Action{
	rentals.ActionConfirm, rentals.ActionCancel, rentals.ActionExpire, rentals.ActionReportMissing, rentals.ActionComplete,
	rentals.ActionReschedule,
}

// tell runs after the transaction committed. A failed notification is logged
// and changes nothing: the booking and its money already stand.
func (s *Service) tell(ctx context.Context, b *rentals.Booking, ts []rentals.Transition) {
	if s.notify == nil {
		return
	}
	for _, t := range ts {
		if !slices.Contains(customerActions, t.Action) {
			continue
		}
		var deadline time.Time
		switch t.Action {
		case rentals.ActionReportMissing:
			deadline, _ = b.VerificationDeadline(inventory.AssetID(t.Reason))
		case rentals.ActionReschedule:
			if t.Actor.ID == string(b.CustomerID) {
				continue
			}
			deadline = b.Schedule.PickupAt
		}
		if err := s.notify.BookingChanged(ctx, b.CustomerID, b.Code, t.Action, deadline); err != nil {
			slog.ErrorContext(ctx, "booking notification failed", "booking_id", b.ID, "action", t.Action, "error", err)
		}
	}
}

// tellModification runs after the transaction that changed m committed. A
// quote the customer made themself is on their screen already; a withdrawn
// change was their own doing or comes with the booking's own email.
func (s *Service) tellModification(ctx context.Context, b *rentals.Booking, m *rentals.Modification) {
	if s.notify == nil || b == nil || m == nil {
		return
	}
	var deadline time.Time
	switch m.Status {
	case rentals.ModQuoted, rentals.ModAwaitingPayment:
		if m.SelfService {
			return
		}
		deadline = *m.HoldExpiresAt
	case rentals.ModConfirmed, rentals.ModRejected, rentals.ModExpired:
	default:
		return
	}
	if err := s.notify.ModificationChanged(ctx, b.CustomerID, b.Code, m.Status, m.RequiredPayment, deadline); err != nil {
		slog.ErrorContext(ctx, "modification notification failed", "booking_id", b.ID, "modification_id", m.ID, "status", m.Status, "error", err)
	}
}
