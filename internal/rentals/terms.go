package rentals

import (
	"fmt"
	"strings"
	"time"
	"unicode/utf8"

	"webee_rentor/internal/domainerr"
)

// Terms are the rental terms the store publishes (decision D50): immutable
// versions, one active. The text comes from the owner and their legal
// adviser; the software only stores and shows it.
type Terms struct {
	Version string
	Title   string
	Body    string
}

// MaxTermsBody bounds the terms text, in characters.
const MaxTermsBody = 100_000

var (
	// ErrTermsNotAccepted: terms are published and the customer did not
	// accept them.
	ErrTermsNotAccepted = domainerr.New(domainerr.KindInvalid, "rentals.terms_not_accepted", "accept the rental terms to book")
	// ErrTermsOutdated: the customer accepted another version than the one
	// in force; they must read the new one.
	ErrTermsOutdated = domainerr.New(domainerr.KindConflict, "rentals.terms_outdated", "the rental terms changed; read and accept the current version")
)

// Validate checks a version before it is published.
func (t Terms) Validate() error {
	switch {
	case strings.TrimSpace(t.Version) == "" || len(t.Version) > 64:
		return domainerr.Invalid("version", "required, at most 64 characters")
	case strings.TrimSpace(t.Title) == "" || utf8.RuneCountInString(t.Title) > 200:
		return domainerr.Invalid("title", "required, at most 200 characters")
	case strings.TrimSpace(t.Body) == "" || utf8.RuneCountInString(t.Body) > MaxTermsBody:
		return domainerr.Invalid("body", fmt.Sprintf("required, at most %d characters", MaxTermsBody))
	}
	return nil
}

// AcceptTerms records which terms the customer accepted when booking. With no
// terms in force (active empty) nothing is required; otherwise the customer
// must have accepted exactly that version.
func (b *Booking) AcceptTerms(active, accepted string, at time.Time) error {
	switch {
	case active == "":
		return nil
	case strings.TrimSpace(accepted) == "":
		return ErrTermsNotAccepted
	case accepted != active:
		return fmt.Errorf("accepted %q, in force %q: %w", accepted, active, ErrTermsOutdated)
	}
	t := at.UTC()
	b.TermsVersion, b.TermsAcceptedAt = active, &t
	return nil
}
