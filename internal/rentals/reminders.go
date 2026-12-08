package rentals

import (
	"fmt"
	"time"
)

// ReminderKind is an email reminder before a milestone that costs money
// (T06, decision D49).
type ReminderKind string

const (
	// RemindPickup: the pickup or delivery window starts within a day.
	RemindPickup ReminderKind = "PICKUP"
	// RemindDue: the items are due back within three hours.
	RemindDue ReminderKind = "DUE"
	// RemindOverdue: items are still out after the due time and grace.
	RemindOverdue ReminderKind = "OVERDUE"
)

// The reminder milestones the owner approved (D49).
const (
	PickupReminderLead   = 24 * time.Hour
	DueReminderLead      = 3 * time.Hour
	OverdueReminderEvery = 24 * time.Hour
	MaxOverdueReminders  = 3
)

// Reminder is one reminder due for a booking. Key is unique per booking,
// milestone and (for overdue) round, so storing it twice sends it once; a
// rescheduled booking gets a new key.
type Reminder struct {
	Kind ReminderKind
	Key  string
	// At is the pickup or due time the reminder is about.
	At time.Time
	// Round counts overdue reminders from 1.
	Round int
}

// Reminders lists the reminders due for the booking now: at most one per
// milestone. A reminder whose time was missed (the server was down) is
// still sent while its milestone lies ahead; for overdue only the latest
// round is sent.
func (b *Booking) Reminders(now time.Time) []Reminder {
	var out []Reminder
	switch b.Status {
	case StatusConfirmed, StatusPreparing:
		at := b.Schedule.PickupAt
		if now.Before(at) && !now.Before(at.Add(-PickupReminderLead)) {
			out = append(out, Reminder{Kind: RemindPickup, Key: fmt.Sprintf("remind:pickup:%s:%d", b.ID, at.Unix()), At: at})
		}
	case StatusRented:
		due := b.Schedule.DueAt
		if b.IsOverdue(now) {
			since := now.Sub(due.Add(b.Policy.LateFee.Grace))
			round := min(int(since/OverdueReminderEvery)+1, MaxOverdueReminders)
			out = append(out, Reminder{Kind: RemindOverdue, Key: fmt.Sprintf("remind:overdue:%s:%d:%d", b.ID, due.Unix(), round), At: due, Round: round})
		} else if now.Before(due) && !now.Before(due.Add(-DueReminderLead)) && b.itemsOut() {
			out = append(out, Reminder{Kind: RemindDue, Key: fmt.Sprintf("remind:due:%s:%d", b.ID, due.Unix()), At: due})
		}
	}
	return out
}

// itemsOut reports whether the customer still has an item to bring back.
func (b *Booking) itemsOut() bool {
	for _, i := range b.Items {
		if i.ReturnedAt == nil && i.LostConfirmedAt == nil && !i.NotReceived && !i.CollectByStore {
			return true
		}
	}
	return false
}
