package rentals

import (
	"fmt"
	"slices"
	"strings"
	"time"
	"unicode/utf8"

	"webee_rentor/internal/domainerr"
	"webee_rentor/internal/identity"
)

// ContactOutcome says whether staff reached the customer.
type ContactOutcome string

const (
	ContactReached     ContactOutcome = "REACHED"
	ContactUnreachable ContactOutcome = "UNREACHABLE"
)

// ContactNoteID identifies a contact note.
type ContactNoteID string

// MaxContactNote bounds the free text of a contact note, in characters.
const MaxContactNote = 500

// ContactNote records staff reaching, or trying to reach, the customer of a
// booking about a late return or a booking it endangers (T02). It changes
// nothing on the booking and only staff read it. Note is free text and may
// hold personal data, so it is never copied into the audit log.
type ContactNote struct {
	ID        ContactNoteID
	BookingID BookingID
	Outcome   ContactOutcome
	Note      string
	Actor     identity.Actor
	At        time.Time
}

// ErrContactClosed: the booking has ended and needs no follow-up.
var ErrContactClosed = domainerr.New(domainerr.KindInvalidState, "rentals.contact_closed", "the booking has ended; contact notes are for open bookings")

// contactable reports whether the booking is still open, so staff may still
// need to reach its customer.
func (b *Booking) contactable() bool {
	return slices.Contains([]Status{StatusPendingConfirmation, StatusConfirmed, StatusPreparing, StatusRented, StatusReturnInspection}, b.Status)
}

// NoteContact checks a contact note for the booking. p must read every
// booking and receive returns. The note is stored beside the booking, not
// in it, so the booking itself does not change.
func (b *Booking) NoteContact(p identity.Principal, id ContactNoteID, outcome ContactOutcome, note string, now time.Time) (ContactNote, error) {
	if err := p.Require(identity.PermBookingReadAll); err != nil {
		return ContactNote{}, err
	}
	if _, err := Authorize(p, ActionNoteContact, b); err != nil {
		return ContactNote{}, err
	}
	if !p.Actor().IsUser() {
		return ContactNote{}, ErrActorRequired
	}
	if !b.contactable() {
		return ContactNote{}, fmt.Errorf("booking %s %s: %w", b.ID, b.Status, ErrContactClosed)
	}
	if outcome != ContactReached && outcome != ContactUnreachable {
		return ContactNote{}, domainerr.Invalid("outcome", "must be REACHED or UNREACHABLE")
	}
	note = strings.TrimSpace(note)
	if utf8.RuneCountInString(note) > MaxContactNote {
		return ContactNote{}, domainerr.Invalid("note", fmt.Sprintf("at most %d characters", MaxContactNote))
	}
	if id == "" {
		return ContactNote{}, domainerr.Invalid("id", "required")
	}
	return ContactNote{ID: id, BookingID: b.ID, Outcome: outcome, Note: note, Actor: p.Actor(), At: now.UTC()}, nil
}
