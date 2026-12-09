package rentalspg

import (
	"context"
	"fmt"
	"time"

	"github.com/jackc/pgx/v5"

	"webee_rentor/internal/businesstime"
	"webee_rentor/internal/platform/postgres"
	"webee_rentor/internal/rentals"
)

// SlotKind separates counter appointments from courier windows.
type SlotKind string

const (
	SlotCounter  SlotKind = "COUNTER"
	SlotDelivery SlotKind = "DELIVERY"
)

// ReplaceSlots replaces the weekly slots of one kind.
func ReplaceSlots(ctx context.Context, q postgres.Querier, kind SlotKind, weekly map[time.Weekday][]rentals.Slot) error {
	if _, err := q.Exec(ctx, `DELETE FROM store_slots WHERE kind = $1`, kind); err != nil {
		return fmt.Errorf("replace %s slots: %w", kind, err)
	}
	for day, slots := range weekly {
		for _, s := range slots {
			if _, err := q.Exec(ctx, `INSERT INTO store_slots (kind, weekday, slot_id, starts_at, ends_at) VALUES ($1, $2, $3, $4::text::time, $5::text::time)`,
				kind, int(day), s.ID, s.Start.String(), s.End.String()); err != nil {
				return fmt.Errorf("replace %s slot %s: %w", kind, s.ID, err)
			}
		}
	}
	return nil
}

// AddClosure marks a local date as closed; added is false when it already
// was. The reason is shown to customers on the booking calendar.
func AddClosure(ctx context.Context, q postgres.Querier, d businesstime.Date, reason string) (added bool, err error) {
	tag, err := q.Exec(ctx, `INSERT INTO store_closures (closed_on, reason) VALUES ($1::text::date, $2) ON CONFLICT (closed_on) DO NOTHING`,
		d.String(), reason)
	if err != nil {
		return false, fmt.Errorf("add closure %s: %w", d, err)
	}
	return tag.RowsAffected() == 1, nil
}

// RemoveClosure opens a closed date again; removed is false when it was
// not closed.
func RemoveClosure(ctx context.Context, q postgres.Querier, d businesstime.Date) (removed bool, err error) {
	tag, err := q.Exec(ctx, `DELETE FROM store_closures WHERE closed_on = $1::text::date`, d.String())
	if err != nil {
		return false, fmt.Errorf("remove closure %s: %w", d, err)
	}
	return tag.RowsAffected() == 1, nil
}

// Closure is a date the store closes once.
type Closure struct {
	Date   businesstime.Date
	Reason string
}

// ClosuresFrom lists the dated closures on or after from, earliest first.
func ClosuresFrom(ctx context.Context, q postgres.Querier, from businesstime.Date) ([]Closure, error) {
	rows, err := q.Query(ctx, `SELECT to_char(closed_on, 'YYYY-MM-DD'), reason FROM store_closures
		WHERE closed_on >= $1::text::date ORDER BY closed_on`, from.String())
	if err != nil {
		return nil, fmt.Errorf("list closures: %w", err)
	}
	out, err := pgx.CollectRows(rows, func(r pgx.CollectableRow) (Closure, error) {
		var day string
		var c Closure
		if err := r.Scan(&day, &c.Reason); err != nil {
			return Closure{}, err
		}
		c.Date, err = businesstime.ParseDate(day)
		return c, err
	})
	if err != nil {
		return nil, fmt.Errorf("list closures: %w", err)
	}
	return out, nil
}

// RecurringClosure is a date the store closes every year.
type RecurringClosure struct {
	Date   businesstime.MonthDay
	Reason string
}

// AddRecurringClosure closes a month-day every year; added is false when it
// already was.
func AddRecurringClosure(ctx context.Context, q postgres.Querier, c RecurringClosure) (added bool, err error) {
	tag, err := q.Exec(ctx, `INSERT INTO store_recurring_closures (month, day, reason) VALUES ($1, $2, $3) ON CONFLICT (month, day) DO NOTHING`,
		int(c.Date.Month), c.Date.Day, c.Reason)
	if err != nil {
		return false, fmt.Errorf("add recurring closure %s: %w", c.Date, err)
	}
	return tag.RowsAffected() == 1, nil
}

// RemoveRecurringClosure stops closing a month-day every year; removed is
// false when it was not closed.
func RemoveRecurringClosure(ctx context.Context, q postgres.Querier, d businesstime.MonthDay) (removed bool, err error) {
	tag, err := q.Exec(ctx, `DELETE FROM store_recurring_closures WHERE month = $1 AND day = $2`, int(d.Month), d.Day)
	if err != nil {
		return false, fmt.Errorf("remove recurring closure %s: %w", d, err)
	}
	return tag.RowsAffected() == 1, nil
}

// RecurringClosures lists the dates closed every year, in calendar order.
func RecurringClosures(ctx context.Context, q postgres.Querier) ([]RecurringClosure, error) {
	rows, err := q.Query(ctx, `SELECT month, day, reason FROM store_recurring_closures ORDER BY month, day`)
	if err != nil {
		return nil, fmt.Errorf("load recurring closures: %w", err)
	}
	out, err := pgx.CollectRows(rows, func(r pgx.CollectableRow) (RecurringClosure, error) {
		var month, day int
		var c RecurringClosure
		err := r.Scan(&month, &day, &c.Reason)
		c.Date = businesstime.MonthDay{Month: time.Month(month), Day: day}
		return c, err
	})
	if err != nil {
		return nil, fmt.Errorf("load recurring closures: %w", err)
	}
	return out, nil
}

// WeeklySlot is one counter slot or courier window of a weekday.
type WeeklySlot struct {
	Kind    SlotKind
	Weekday time.Weekday
	Slot    rentals.Slot
}

// WeeklySlots lists the counter slots and courier windows by kind, weekday
// and start.
func WeeklySlots(ctx context.Context, q postgres.Querier) ([]WeeklySlot, error) {
	rows, err := q.Query(ctx, `SELECT kind, weekday, slot_id, to_char(starts_at, 'HH24:MI'), to_char(ends_at, 'HH24:MI')
		FROM store_slots ORDER BY kind, weekday, starts_at`)
	if err != nil {
		return nil, fmt.Errorf("load slots: %w", err)
	}
	out, err := pgx.CollectRows(rows, func(r pgx.CollectableRow) (WeeklySlot, error) {
		var w WeeklySlot
		var day int
		var start, end string
		if err := r.Scan(&w.Kind, &day, &w.Slot.ID, &start, &end); err != nil {
			return WeeklySlot{}, err
		}
		w.Weekday = time.Weekday(day)
		var err error
		if w.Slot.Start, err = businesstime.ParseTimeOfDay(start); err != nil {
			return WeeklySlot{}, err
		}
		w.Slot.End, err = businesstime.ParseTimeOfDay(end)
		return w, err
	})
	if err != nil {
		return nil, fmt.Errorf("load slots: %w", err)
	}
	return out, nil
}

// ClosedDayBooking is an open booking whose pickup or return falls on a day
// the store is closed: closures added after it was placed do not move it
// (decision D25), so staff reschedule it by hand.
type ClosedDayBooking struct {
	ID       rentals.BookingID
	Code     string
	Status   rentals.Status
	PickupAt time.Time
	DueAt    time.Time
	// OnPickup and OnDue say which end falls on a closed day.
	OnPickup bool
	OnDue    bool
}

// BookingsOnClosedDays lists open bookings that meet the customer on a
// closed day from from on, local dates taken in loc. A booking already
// handed over counts only by its return.
func BookingsOnClosedDays(ctx context.Context, q postgres.Querier, from businesstime.Date, loc *time.Location, limit int) ([]ClosedDayBooking, error) {
	rows, err := q.Query(ctx, `
		WITH open AS (
			SELECT id, code, status, pickup_at, due_at,
			       (pickup_at AT TIME ZONE $2)::date AS pickup_on, (due_at AT TIME ZONE $2)::date AS due_on
			FROM bookings WHERE status IN ('PENDING_CONFIRMATION', 'CONFIRMED', 'PREPARING', 'RENTED')
		), marked AS (
			SELECT o.*,
			       o.status <> 'RENTED' AND o.pickup_on >= $1::text::date AND (
			           EXISTS (SELECT 1 FROM store_closures c WHERE c.closed_on = o.pickup_on) OR
			           EXISTS (SELECT 1 FROM store_recurring_closures r
			                   WHERE r.month = extract(month FROM o.pickup_on) AND r.day = extract(day FROM o.pickup_on))) AS on_pickup,
			       o.due_on >= $1::text::date AND (
			           EXISTS (SELECT 1 FROM store_closures c WHERE c.closed_on = o.due_on) OR
			           EXISTS (SELECT 1 FROM store_recurring_closures r
			                   WHERE r.month = extract(month FROM o.due_on) AND r.day = extract(day FROM o.due_on))) AS on_due
			FROM open o
		)
		SELECT id, code, status, pickup_at, due_at, on_pickup, on_due FROM marked
		WHERE on_pickup OR on_due ORDER BY pickup_at, code LIMIT $3`, from.String(), loc.String(), limit)
	if err != nil {
		return nil, fmt.Errorf("bookings on closed days: %w", err)
	}
	out, err := pgx.CollectRows(rows, func(r pgx.CollectableRow) (ClosedDayBooking, error) {
		var b ClosedDayBooking
		err := r.Scan(&b.ID, &b.Code, &b.Status, &b.PickupAt, &b.DueAt, &b.OnPickup, &b.OnDue)
		return b, err
	})
	if err != nil {
		return nil, fmt.Errorf("bookings on closed days: %w", err)
	}
	return out, nil
}

// LoadCalendar builds the store calendar from slots and closures. Dates and
// times are local to loc; the calendar validates overlaps on load.
func LoadCalendar(ctx context.Context, q postgres.Querier, loc *time.Location) (*rentals.StoreCalendar, error) {
	slots, err := WeeklySlots(ctx, q)
	if err != nil {
		return nil, err
	}
	weekly := map[SlotKind]map[time.Weekday][]rentals.Slot{SlotCounter: {}, SlotDelivery: {}}
	for _, w := range slots {
		weekly[w.Kind][w.Weekday] = append(weekly[w.Kind][w.Weekday], w.Slot)
	}

	rows, err := q.Query(ctx, `SELECT to_char(closed_on, 'YYYY-MM-DD') FROM store_closures ORDER BY closed_on`)
	if err != nil {
		return nil, fmt.Errorf("load closures: %w", err)
	}
	days, err := pgx.CollectRows(rows, pgx.RowTo[string])
	if err != nil {
		return nil, fmt.Errorf("load closures: %w", err)
	}
	closed := make([]businesstime.Date, 0, len(days))
	for _, d := range days {
		date, err := businesstime.ParseDate(d)
		if err != nil {
			return nil, err
		}
		closed = append(closed, date)
	}
	cal, err := rentals.NewStoreCalendar(loc, weekly[SlotCounter], closed)
	if err != nil {
		return nil, err
	}
	if err := cal.SetDeliveryWindows(weekly[SlotDelivery]); err != nil {
		return nil, err
	}
	recurring, err := RecurringClosures(ctx, q)
	if err != nil {
		return nil, err
	}
	yearly := make([]businesstime.MonthDay, len(recurring))
	for i, c := range recurring {
		yearly[i] = c.Date
	}
	if err := cal.SetRecurringClosures(yearly); err != nil {
		return nil, err
	}
	return cal, nil
}
