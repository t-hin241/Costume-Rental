package rentalsapp

import (
	"context"
	"slices"
	"time"

	"github.com/jackc/pgx/v5"

	"webee_rentor/internal/identity"
	"webee_rentor/internal/inventory"
	"webee_rentor/internal/money"
	"webee_rentor/internal/platform/postgres"
	"webee_rentor/internal/rentals"
	"webee_rentor/internal/rentals/rentalspg"
)

// Notifier writes the emails about bookings into the caller's transaction q
// (notifications.BookingMail): a rollback leaves none, a commit exactly one
// each, and a dispatcher sends them afterwards (T06, D49). An error fails the
// business change, so nothing happens without its email.
type Notifier interface {
	// BookingChanged tells the customer about a booking event. deadline is
	// set when the customer has to act before it (a missing item's
	// verification window) or for a new pickup time.
	BookingChanged(ctx context.Context, q postgres.Querier, customer identity.UserID, code string, action rentals.Action, deadline time.Time) error
	// ModificationChanged tells the customer about a change request of their
	// booking. For a quote, due is what is left to pay and deadline is when
	// the hold ends.
	ModificationChanged(ctx context.Context, q postgres.Querier, customer identity.UserID, code string, status rentals.ModificationStatus, due money.Money, deadline time.Time) error
	// Remind writes a reminder at most once per reminder key.
	Remind(ctx context.Context, q postgres.Querier, customer identity.UserID, code string, r rentals.Reminder) error
	RefundPaid(ctx context.Context, q postgres.Querier, customer identity.UserID, code string, amount money.Money) error
	FeeApproved(ctx context.Context, q postgres.Querier, customer identity.UserID, code string, kind rentals.FeeKind, amount money.Money) error
	ComplaintDecided(ctx context.Context, q postgres.Querier, customer identity.UserID, code string, status rentals.ComplaintStatus) error
	// BookingPlaced tells the customer a new booking is held until holdUntil
	// and what to pay before then for it to be confirmed (T11).
	BookingPlaced(ctx context.Context, q postgres.Querier, customer identity.UserID, code string, mode rentals.ConfirmMode, due money.Money, holdUntil time.Time) error
	// ShopNewBooking and ShopNewComplaint tell the shop what staff must act
	// on. A new booking needs either its payment recorded or staff
	// confirmation before holdUntil.
	ShopNewBooking(ctx context.Context, q postgres.Querier, code string, mode rentals.ConfirmMode, due money.Money, holdUntil time.Time) error
	ShopNewComplaint(ctx context.Context, q postgres.Querier, code string, kind rentals.ComplaintKind) error
}

// customerActions are the transitions a customer hears about. A reschedule
// is heard about only when staff moved the booking.
var customerActions = []rentals.Action{
	rentals.ActionConfirm, rentals.ActionCancel, rentals.ActionExpire, rentals.ActionReportMissing, rentals.ActionComplete,
	rentals.ActionReschedule,
}

// tell writes the customer's emails for the recorded transitions, in the
// same transaction q.
func (s *Service) tell(ctx context.Context, q postgres.Querier, b *rentals.Booking, ts []rentals.Transition) error {
	if s.notify == nil || b == nil {
		return nil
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
		if err := s.notify.BookingChanged(ctx, q, b.CustomerID, b.Code, t.Action, deadline); err != nil {
			return err
		}
	}
	return nil
}

// tellModification writes the customer's email about a change request in
// the transaction that changed it. A quote the customer made themself is on
// their screen already; a withdrawn change was their own doing or comes with
// the booking's own email.
func (s *Service) tellModification(ctx context.Context, q postgres.Querier, b *rentals.Booking, m *rentals.Modification) error {
	if s.notify == nil || b == nil || m == nil {
		return nil
	}
	var deadline time.Time
	switch m.Status {
	case rentals.ModQuoted, rentals.ModAwaitingPayment:
		if m.SelfService {
			return nil
		}
		deadline = *m.HoldExpiresAt
	case rentals.ModConfirmed, rentals.ModRejected, rentals.ModExpired:
	default:
		return nil
	}
	return s.notify.ModificationChanged(ctx, q, b.CustomerID, b.Code, m.Status, m.RequiredPayment, deadline)
}

// notifyWith runs fn when a notifier is set.
func (s *Service) notifyWith(fn func(Notifier) error) error {
	if s.notify == nil {
		return nil
	}
	return fn(s.notify)
}

// maxReminderScan bounds one reminder run.
const maxReminderScan = 500

// SendReminders stores the reminders due now (D49), one transaction per
// booking. Each reminder has its own key, so running again, or on two
// servers at once, stores nothing twice. It returns how many bookings were
// looked at.
func (s *Service) SendReminders(ctx context.Context) (int, error) {
	if s.notify == nil {
		return 0, nil
	}
	now := s.now().UTC()
	ids, err := rentalspg.ReminderCandidates(ctx, s.pool, now, rentals.PickupReminderLead, rentals.DueReminderLead, maxReminderScan)
	if err != nil {
		return 0, err
	}
	n, err := expireEach(ctx, ids, func(id rentals.BookingID) (bool, error) {
		err := postgres.InTx(ctx, s.pool, func(tx pgx.Tx) error {
			b, _, err := rentalspg.LoadBooking(ctx, tx, id, false)
			if err != nil {
				return err
			}
			for _, r := range b.Reminders(now) {
				if err := s.notify.Remind(ctx, tx, b.CustomerID, b.Code, r); err != nil {
					return err
				}
			}
			return nil
		})
		return err == nil, err
	})
	return n, err
}
