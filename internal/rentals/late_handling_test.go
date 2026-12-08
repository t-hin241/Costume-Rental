package rentals_test

import (
	"errors"
	"reflect"
	"slices"
	"strings"
	"testing"
	"time"

	"webee_rentor/internal/identity"
	"webee_rentor/internal/rentals"
)

// T02-T2: staff may move a booking in preparation, with a reason; it goes
// back to CONFIRMED. The customer may not.
func TestStaffReschedulesABookingInPreparation(t *testing.T) {
	first := mustPlace(t)
	b := first.Booking
	own := materialize(t, first.Allocations, "own")
	if _, err := b.Confirm(system, funds(60_000, 0, 60_000), now); err != nil {
		t.Fatal(err)
	}
	if _, err := b.StartPreparation(staff, now); err != nil {
		t.Fatal(err)
	}
	move := func(scope identity.Scope, actor identity.Actor, reason string) (rentals.Rescheduling, error) {
		return b.Reschedule(rentals.RescheduleRequest{
			Actor: actor, Scope: scope, Reason: reason, Calendar: calendar(t),
			Schedule:  schedule(t, "2026-11-11", "morning", 3*day),
			Inventory: rentals.InventoryView{Assets: readyAssets(), Allocations: own}, Now: now,
		})
	}
	if _, err := move(identity.ScopeOwn, identity.UserActor(customer), ""); !errors.Is(err, rentals.ErrInvalidTransition) {
		t.Fatalf("customer moving a booking in preparation err = %v", err)
	}
	if _, err := move(identity.ScopeAny, staff, "  "); !errors.Is(err, rentals.ErrReasonRequired) {
		t.Fatalf("staff move without a reason err = %v", err)
	}
	res, err := move(identity.ScopeAny, staff, "áo hỏng, không còn áo cùng size")
	if err != nil {
		t.Fatal(err)
	}
	if b.Status != rentals.StatusConfirmed || res.Transition.From != rentals.StatusPreparing || res.Transition.To != rentals.StatusConfirmed {
		t.Fatalf("status %s, transition %s → %s", b.Status, res.Transition.From, res.Transition.To)
	}
	if !strings.Contains(res.Transition.Reason, "áo hỏng") {
		t.Fatalf("transition reason %q must carry the staff reason", res.Transition.Reason)
	}
}

func TestActionsOfABookingInPreparation(t *testing.T) {
	b := mustPlace(t).Booking
	rentalStaff := principal(t, "staff1", identity.RoleRentalStaff)
	owner := principal(t, customer, identity.RoleCustomer)
	if got := b.ItemActions(rentalStaff); !slices.Equal(got, []rentals.ItemAction{rentals.ItemDoReplace}) {
		t.Fatalf("staff item actions = %v", got)
	}
	if got := b.ItemActions(owner); got != nil {
		t.Fatalf("customer item actions = %v", got)
	}
	if got := b.ItemActions(principal(t, "inv", identity.RoleInventoryManager)); got != nil {
		t.Fatalf("inventory manager item actions = %v", got)
	}
	_, _ = b.Confirm(system, funds(60_000, 0, 60_000), now)
	_, _ = b.StartPreparation(staff, now)
	if !slices.Contains(b.Actions(rentalStaff, rentals.ActionFacts{}, now), rentals.DoReschedule) {
		t.Fatal("staff must be offered to move a booking in preparation")
	}
	if slices.Contains(b.Actions(owner, rentals.ActionFacts{}, now), rentals.DoReschedule) {
		t.Fatal("the customer must not be offered to move a booking in preparation")
	}
	if got := b.ItemActions(rentalStaff); len(got) != 1 {
		t.Fatalf("an asset can still be replaced in preparation, got %v", got)
	}
	if !slices.Contains(b.Actions(rentalStaff, rentals.ActionFacts{}, now), rentals.DoNoteContact) {
		t.Fatal("staff must be offered to note a contact")
	}
	for _, p := range []identity.Principal{owner, principal(t, "fin", identity.RoleFinance)} {
		if slices.Contains(b.Actions(p, rentals.ActionFacts{}, now), rentals.DoNoteContact) {
			t.Fatalf("%v must not be offered to note a contact", p.Roles)
		}
	}
}

// T02-T3: contact notes are staff-only and change nothing on the booking.
func TestContactNote(t *testing.T) {
	b := mustPlace(t).Booking
	rentalStaff := principal(t, "staff1", identity.RoleRentalStaff)
	before := *b
	n, err := b.NoteContact(rentalStaff, "n1", rentals.ContactReached, "  hẹn trả 18h  ", now)
	if err != nil {
		t.Fatal(err)
	}
	if n.Note != "hẹn trả 18h" || n.Actor != identity.UserActor("staff1") || n.BookingID != b.ID || !n.At.Equal(now) {
		t.Fatalf("note = %+v", n)
	}
	if !reflect.DeepEqual(*b, before) {
		t.Fatal("a contact note must not change the booking")
	}
	for _, p := range []identity.Principal{
		principal(t, customer, identity.RoleCustomer),
		principal(t, "inv", identity.RoleInventoryManager),
		principal(t, "fin", identity.RoleFinance),
	} {
		if _, err := b.NoteContact(p, "n2", rentals.ContactReached, "", now); !errors.Is(err, identity.ErrForbidden) {
			t.Errorf("%v err = %v", p.Roles, err)
		}
	}
	if _, err := b.NoteContact(rentalStaff, "n3", "MAYBE", "", now); err == nil {
		t.Fatal("unknown outcome accepted")
	}
	if _, err := b.NoteContact(rentalStaff, "n4", rentals.ContactUnreachable, strings.Repeat("á", rentals.MaxContactNote+1), now); err == nil {
		t.Fatal("over-long note accepted")
	}
	if _, err := b.NoteContact(rentalStaff, "n5", rentals.ContactUnreachable, strings.Repeat("á", rentals.MaxContactNote), now); err != nil {
		t.Fatalf("a note of exactly the limit: %v", err)
	}
	if _, err := b.Cancel(rentals.CancelRequest{Actor: staff, Scope: identity.ScopeAny, Reason: rentals.CancelStaffDecision, Note: "x", Now: now}); err != nil {
		t.Fatal(err)
	}
	if _, err := b.NoteContact(rentalStaff, "n6", rentals.ContactReached, "", now.Add(time.Hour)); !errors.Is(err, rentals.ErrContactClosed) {
		t.Fatalf("note on a cancelled booking err = %v", err)
	}
}

// D50: once terms are published a booking needs exactly that version.
func TestAcceptTerms(t *testing.T) {
	b := mustPlace(t).Booking
	if err := b.AcceptTerms("", "", now); err != nil || b.TermsVersion != "" {
		t.Fatalf("no terms in force: %v", err)
	}
	if err := b.AcceptTerms("v2", "", now); !errors.Is(err, rentals.ErrTermsNotAccepted) {
		t.Fatalf("not accepted err = %v", err)
	}
	if err := b.AcceptTerms("v2", "v1", now); !errors.Is(err, rentals.ErrTermsOutdated) {
		t.Fatalf("old version err = %v", err)
	}
	if err := b.AcceptTerms("v2", "v2", now); err != nil || b.TermsVersion != "v2" || !b.TermsAcceptedAt.Equal(now) {
		t.Fatalf("accepted: %v, %s", err, b.TermsVersion)
	}
	if err := (rentals.Terms{Version: "v1", Title: "Điều khoản", Body: " "}).Validate(); err == nil {
		t.Fatal("empty terms accepted")
	}
}
