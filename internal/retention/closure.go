package retention

import (
	"fmt"
	"slices"
	"strings"
	"time"

	"webee_rentor/internal/domainerr"
	"webee_rentor/internal/identity"
)

// A customer may ask to close their account (decision D50). An admin decides;
// the request is refused at once while the store still needs the customer,
// for the reasons of D39 except recent activity (asking is activity).

// ClosureStatus is where a closure request stands.
type ClosureStatus string

const (
	ClosureRequested ClosureStatus = "REQUESTED"
	ClosureCancelled ClosureStatus = "CANCELLED"
	ClosureCompleted ClosureStatus = "COMPLETED"
	ClosureRejected  ClosureStatus = "REJECTED"
)

var (
	// ErrClosureBlocked: something still keeps the account; the customer
	// sees why.
	ErrClosureBlocked = domainerr.New(domainerr.KindInvalidState, "retention.closure_blocked",
		"the account cannot be closed yet: a booking, money, a fee or a support request is still open")
	ErrClosureOpen    = domainerr.New(domainerr.KindConflict, "retention.closure_open", "a closure request is already waiting")
	ErrClosureDecided = domainerr.New(domainerr.KindInvalidState, "retention.closure_decided", "the closure request was already decided")
)

// ClosureBlockers lists what keeps the account open: the D39 blockers
// without recent activity.
func (f ProfileFacts) ClosureBlockers() []Blocker {
	return slices.DeleteFunc(f.Blockers(time.Time{}), func(b Blocker) bool { return b == BlockRecentlyInUse })
}

// ClosureRequest is a customer's request to close their account.
type ClosureRequest struct {
	ID          string
	UserID      identity.UserID
	Status      ClosureStatus
	RequestedAt time.Time
	DecidedAt   *time.Time
	DecidedBy   string
	Note        string
}

// RequestClosure opens a request for the customer p, unless something still
// keeps the account.
func RequestClosure(id string, p identity.Principal, f ProfileFacts, now time.Time) (ClosureRequest, error) {
	if p.UserID == "" || id == "" {
		return ClosureRequest{}, domainerr.Invalid("closure", "a customer and an id are required")
	}
	if slices.ContainsFunc(p.Roles, func(r identity.Role) bool { return r != identity.RoleCustomer }) {
		return ClosureRequest{}, identity.ErrNotCustomer
	}
	if blocked := f.ClosureBlockers(); len(blocked) > 0 {
		return ClosureRequest{}, fmt.Errorf("%v: %w", blocked, ErrClosureBlocked)
	}
	return ClosureRequest{ID: id, UserID: p.UserID, Status: ClosureRequested, RequestedAt: now.UTC()}, nil
}

// Cancel withdraws the customer's own open request.
func (c *ClosureRequest) Cancel(p identity.Principal, now time.Time) error {
	if p.UserID != c.UserID {
		return identity.ErrForbidden
	}
	return c.decide(ClosureCancelled, "", "withdrawn by the customer", now)
}

// Complete records the admin's closure; the use case closes the account and
// erases the personal data in the same transaction.
func (c *ClosureRequest) Complete(p identity.Principal, f ProfileFacts, reason string, now time.Time) error {
	if err := p.Require(identity.PermCustomerProfileErase); err != nil {
		return err
	}
	if strings.TrimSpace(reason) == "" {
		return ErrReasonRequired
	}
	if blocked := f.ClosureBlockers(); len(blocked) > 0 {
		return fmt.Errorf("%v: %w", blocked, ErrClosureBlocked)
	}
	return c.decide(ClosureCompleted, string(p.UserID), reason, now)
}

// Reject turns the request down with a reason the customer sees.
func (c *ClosureRequest) Reject(p identity.Principal, reason string, now time.Time) error {
	if err := p.Require(identity.PermCustomerProfileErase); err != nil {
		return err
	}
	if strings.TrimSpace(reason) == "" {
		return ErrReasonRequired
	}
	return c.decide(ClosureRejected, string(p.UserID), reason, now)
}

func (c *ClosureRequest) decide(to ClosureStatus, by, note string, now time.Time) error {
	if c.Status != ClosureRequested {
		return fmt.Errorf("closure request %s is %s: %w", c.ID, c.Status, ErrClosureDecided)
	}
	t := now.UTC()
	c.Status, c.DecidedAt, c.DecidedBy, c.Note = to, &t, by, strings.TrimSpace(note)
	return nil
}
