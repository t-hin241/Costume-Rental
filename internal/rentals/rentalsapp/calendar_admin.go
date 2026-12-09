package rentalsapp

import (
	"context"
	"strings"
	"unicode/utf8"

	"github.com/jackc/pgx/v5"

	"webee_rentor/internal/audit"
	"webee_rentor/internal/audit/auditpg"
	"webee_rentor/internal/businesstime"
	"webee_rentor/internal/domainerr"
	"webee_rentor/internal/identity"
	"webee_rentor/internal/platform/postgres"
	"webee_rentor/internal/rentals/rentalspg"
)

// Errors of the store calendar page (T11).
var (
	ErrAlreadyClosed = domainerr.New(domainerr.KindConflict, "calendar.already_closed", "the store is already closed on this date")
	ErrNotClosed     = domainerr.New(domainerr.KindNotFound, "calendar.not_closed", "the store is not closed on this date")
	ErrClosurePast   = domainerr.New(domainerr.KindInvalid, "calendar.closure_past", "closures before today cannot be changed")
)

// maxClosureReason bounds the reason customers see on a closed day.
const maxClosureReason = 200

// maxClosedDayBookings bounds the bookings listed for rescheduling.
const maxClosedDayBookings = 200

// StoreCalendarView is what the store calendar page shows: the weekly
// counter slots and courier windows (changed only by cmd/policy), the
// closures from today on, and the open bookings that meet the customer on a
// closed day and need staff to reschedule them.
type StoreCalendarView struct {
	Slots     []rentalspg.WeeklySlot
	Recurring []rentalspg.RecurringClosure
	Closures  []rentalspg.Closure
	Affected  []rentalspg.ClosedDayBooking
}

// StoreCalendarForEdit reads the store calendar for someone who may change
// its closures.
func (s *Service) StoreCalendarForEdit(ctx context.Context, p identity.Principal) (StoreCalendarView, error) {
	if err := p.Require(identity.PermPolicyManage); err != nil {
		return StoreCalendarView{}, err
	}
	today := businesstime.DateOf(s.now(), s.loc)
	var out StoreCalendarView
	var err error
	if out.Slots, err = rentalspg.WeeklySlots(ctx, s.pool); err != nil {
		return StoreCalendarView{}, err
	}
	if out.Recurring, err = rentalspg.RecurringClosures(ctx, s.pool); err != nil {
		return StoreCalendarView{}, err
	}
	if out.Closures, err = rentalspg.ClosuresFrom(ctx, s.pool, today); err != nil {
		return StoreCalendarView{}, err
	}
	if out.Affected, err = rentalspg.BookingsOnClosedDays(ctx, s.pool, today, s.loc, maxClosedDayBookings); err != nil {
		return StoreCalendarView{}, err
	}
	return out, nil
}

// closureReason validates the reason customers see on a closed day.
func closureReason(reason string) (string, error) {
	reason = strings.TrimSpace(reason)
	if reason == "" {
		return "", domainerr.Invalid("reason", "required")
	}
	if utf8.RuneCountInString(reason) > maxClosureReason {
		return "", domainerr.Invalid("reason", "at most 200 characters")
	}
	return reason, nil
}

// changeCalendar runs one closure change with its audit event in a single
// transaction, then lists the bookings on closed days that match.
// The caller has checked policy.manage first, so a refused call is told so
// before anything about its input.
func (s *Service) changeCalendar(ctx context.Context, p identity.Principal, event audit.Event, change func(pgx.Tx) error, match func(rentalspg.ClosedDayBooking) bool) ([]rentalspg.ClosedDayBooking, error) {
	var affected []rentalspg.ClosedDayBooking
	err := postgres.InTx(ctx, s.pool, func(tx pgx.Tx) error {
		now := s.now().UTC()
		if err := change(tx); err != nil {
			return err
		}
		event.ID, event.OccurredAt, event.Actor, event.Result = s.newID(), now, p.Actor(), audit.ResultSuccess
		if err := auditpg.Append(ctx, tx, event); err != nil {
			return err
		}
		if match == nil {
			return nil
		}
		all, err := rentalspg.BookingsOnClosedDays(ctx, tx, businesstime.DateOf(now, s.loc), s.loc, maxClosedDayBookings)
		if err != nil {
			return err
		}
		for _, b := range all {
			if match(b) {
				affected = append(affected, b)
			}
		}
		return nil
	})
	return affected, err
}

// notPast refuses a date before today in shop time.
func (s *Service) notPast(d businesstime.Date) error {
	if !d.Valid() {
		return domainerr.Invalid("date", "must be a date (YYYY-MM-DD)")
	}
	if d.String() < businesstime.DateOf(s.now(), s.loc).String() {
		return ErrClosurePast
	}
	return nil
}

// AddClosure closes the store on one date (T11). Bookings already placed
// keep their schedule (decision D25); the ones that meet the customer on
// that date are returned so staff can reschedule them.
func (s *Service) AddClosure(ctx context.Context, p identity.Principal, d businesstime.Date, reason string) ([]rentalspg.ClosedDayBooking, error) {
	if err := p.Require(identity.PermPolicyManage); err != nil {
		return nil, err
	}
	reason, err := closureReason(reason)
	if err != nil {
		return nil, err
	}
	if err := s.notPast(d); err != nil {
		return nil, err
	}
	return s.changeCalendar(ctx, p,
		audit.Event{Action: "store.closure_added", ResourceType: "store_closure", ResourceID: d.String(), Reason: reason},
		func(tx pgx.Tx) error {
			added, err := rentalspg.AddClosure(ctx, tx, d, reason)
			if err == nil && !added {
				err = ErrAlreadyClosed
			}
			return err
		},
		func(b rentalspg.ClosedDayBooking) bool {
			return (b.OnPickup && businesstime.DateOf(b.PickupAt, s.loc) == d) || (b.OnDue && businesstime.DateOf(b.DueAt, s.loc) == d)
		})
}

// RemoveClosure opens the store again on a closed date from today on.
func (s *Service) RemoveClosure(ctx context.Context, p identity.Principal, d businesstime.Date, reason string) error {
	if err := p.Require(identity.PermPolicyManage); err != nil {
		return err
	}
	reason = strings.TrimSpace(reason)
	if reason == "" {
		return domainerr.Invalid("reason", "required")
	}
	if err := s.notPast(d); err != nil {
		return err
	}
	_, err := s.changeCalendar(ctx, p,
		audit.Event{Action: "store.closure_removed", ResourceType: "store_closure", ResourceID: d.String(), Reason: reason},
		func(tx pgx.Tx) error {
			removed, err := rentalspg.RemoveClosure(ctx, tx, d)
			if err == nil && !removed {
				err = ErrNotClosed
			}
			return err
		}, nil)
	return err
}

// AddRecurringClosure closes the store on a month-day every year (decision
// D25) and returns the bookings that meet the customer on such a day.
func (s *Service) AddRecurringClosure(ctx context.Context, p identity.Principal, d businesstime.MonthDay, reason string) ([]rentalspg.ClosedDayBooking, error) {
	if err := p.Require(identity.PermPolicyManage); err != nil {
		return nil, err
	}
	reason, err := closureReason(reason)
	if err != nil {
		return nil, err
	}
	if !d.Valid() {
		return nil, domainerr.Invalid("date", "must be a month and day (MM-DD)")
	}
	return s.changeCalendar(ctx, p,
		audit.Event{Action: "store.recurring_closure_added", ResourceType: "store_recurring_closure", ResourceID: d.String(), Reason: reason},
		func(tx pgx.Tx) error {
			added, err := rentalspg.AddRecurringClosure(ctx, tx, rentalspg.RecurringClosure{Date: d, Reason: reason})
			if err == nil && !added {
				err = ErrAlreadyClosed
			}
			return err
		},
		func(b rentalspg.ClosedDayBooking) bool {
			return (b.OnPickup && businesstime.DateOf(b.PickupAt, s.loc).MonthDay() == d) || (b.OnDue && businesstime.DateOf(b.DueAt, s.loc).MonthDay() == d)
		})
}

// RemoveRecurringClosure stops closing the store on a month-day every year.
func (s *Service) RemoveRecurringClosure(ctx context.Context, p identity.Principal, d businesstime.MonthDay, reason string) error {
	if err := p.Require(identity.PermPolicyManage); err != nil {
		return err
	}
	reason = strings.TrimSpace(reason)
	if reason == "" {
		return domainerr.Invalid("reason", "required")
	}
	if !d.Valid() {
		return domainerr.Invalid("date", "must be a month and day (MM-DD)")
	}
	_, err := s.changeCalendar(ctx, p,
		audit.Event{Action: "store.recurring_closure_removed", ResourceType: "store_recurring_closure", ResourceID: d.String(), Reason: reason},
		func(tx pgx.Tx) error {
			removed, err := rentalspg.RemoveRecurringClosure(ctx, tx, d)
			if err == nil && !removed {
				err = ErrNotClosed
			}
			return err
		}, nil)
	return err
}
