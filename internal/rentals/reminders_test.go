package rentals_test

import (
	"testing"
	"time"

	"webee_rentor/internal/rentals"
)

// D49: reminders follow the approved milestones and their keys repeat, so a
// job running twice stores each reminder once.
func TestReminders(t *testing.T) {
	b := mustPlace(t).Booking
	pickup := b.Schedule.PickupAt
	if got := b.Reminders(pickup.Add(-time.Hour)); len(got) != 0 {
		t.Fatalf("an unconfirmed booking is not reminded: %+v", got)
	}
	_, _ = b.Confirm(system, funds(60_000, 0, 60_000), now)
	if got := b.Reminders(pickup.Add(-25 * time.Hour)); len(got) != 0 {
		t.Fatalf("more than a day ahead: %+v", got)
	}
	first := b.Reminders(pickup.Add(-24 * time.Hour))
	again := b.Reminders(pickup.Add(-time.Minute))
	if len(first) != 1 || first[0].Kind != rentals.RemindPickup || len(again) != 1 || again[0].Key != first[0].Key {
		t.Fatalf("pickup reminders %+v then %+v", first, again)
	}
	if got := b.Reminders(pickup); len(got) != 0 {
		t.Fatalf("at pickup time nothing is left to remind: %+v", got)
	}

	_, _ = b.StartPreparation(staff, now)
	p := mustPlace(t)
	r := p.Booking
	_, _ = r.Confirm(system, funds(60_000, 0, 60_000), now)
	_, _ = r.StartPreparation(staff, now)
	if _, err := r.RecordHandover(rentals.HandoverRequest{Actor: staff, Allocated: allocated(p), Delivered: delivered(allocatedAssets(p)...),
		ChecklistCompleted: true, Funds: funds(390_000, 850_000, 60_000), Now: r.Schedule.PickupAt}); err != nil {
		t.Fatal(err)
	}
	due := r.Schedule.DueAt
	if got := r.Reminders(due.Add(-4 * time.Hour)); len(got) != 0 {
		t.Fatalf("four hours before due: %+v", got)
	}
	if got := r.Reminders(due.Add(-3 * time.Hour)); len(got) != 1 || got[0].Kind != rentals.RemindDue {
		t.Fatalf("three hours before due: %+v", got)
	}
	grace := r.Policy.LateFee.Grace
	if got := r.Reminders(due.Add(grace / 2)); len(got) != 0 {
		t.Fatalf("within grace nothing is sent: %+v", got)
	}
	keys := map[string]bool{}
	for _, h := range []time.Duration{0, 23, 24, 47, 48, 200} {
		got := r.Reminders(due.Add(grace + h*time.Hour))
		if len(got) != 1 || got[0].Kind != rentals.RemindOverdue {
			t.Fatalf("overdue +%dh: %+v", h, got)
		}
		keys[got[0].Key] = true
	}
	if len(keys) != rentals.MaxOverdueReminders {
		t.Fatalf("overdue rounds = %d, want %d", len(keys), rentals.MaxOverdueReminders)
	}
}
