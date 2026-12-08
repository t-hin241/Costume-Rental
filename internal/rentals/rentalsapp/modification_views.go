package rentalsapp

import (
	"context"

	"webee_rentor/internal/catalog"
	"webee_rentor/internal/catalog/catalogpg"
	"webee_rentor/internal/identity"
	"webee_rentor/internal/identity/identitypg"
	"webee_rentor/internal/money"
	"webee_rentor/internal/payments/paymentspg"
	"webee_rentor/internal/platform/postgres"
	"webee_rentor/internal/rentals"
	"webee_rentor/internal/rentals/rentalspg"
)

// ModificationView is a change request as one reader may see it, with the
// money received for it and what they may do next.
type ModificationView struct {
	*rentals.Modification
	// Paid is what succeeded payments tagged with the change received.
	Paid money.Money
	// DueRent and DueSecurity are what is still to be collected for a quoted
	// change, per bucket; zero otherwise.
	DueRent, DueSecurity money.Money
	// RequestedBy names who asked, in the reader's terms.
	RequestedBy string
	// Reason is the requester's note; a customer sees only their own, as
	// staff notes are kept for staff and audit.
	Reason string
	// Variants labels every variant the change mentions.
	Variants map[catalog.VariantID]catalogpg.VariantInfo
	Actions  []rentals.ModificationAction
}

// Modifications lists a booking's change requests, newest first, for anyone
// who may read the booking.
func (s *Service) Modifications(ctx context.Context, p identity.Principal, id rentals.BookingID, page, size int) ([]ModificationView, int, error) {
	b, _, err := rentalspg.LoadBooking(ctx, s.pool, id, false)
	if err != nil {
		return nil, 0, err
	}
	scope, err := rentals.Authorize(p, rentals.ActionRead, b)
	if err != nil {
		return nil, 0, err
	}
	ms, total, err := rentalspg.ModificationsOfBooking(ctx, s.pool, id, page, size)
	if err != nil {
		return nil, 0, err
	}
	views, err := s.modificationViews(ctx, s.pool, p, scope, b, ms)
	return views, total, err
}

// Modification reads one change request for anyone who may read its booking.
func (s *Service) Modification(ctx context.Context, p identity.Principal, id rentals.ModificationID) (ModificationView, error) {
	m, _, err := rentalspg.LoadModification(ctx, s.pool, id, false)
	if err != nil {
		return ModificationView{}, err
	}
	b, _, err := rentalspg.LoadBooking(ctx, s.pool, m.BookingID, false)
	if err != nil {
		return ModificationView{}, err
	}
	scope, err := rentals.Authorize(p, rentals.ActionRead, b)
	if err != nil {
		return ModificationView{}, err
	}
	views, err := s.modificationViews(ctx, s.pool, p, scope, b, []*rentals.Modification{m})
	if err != nil {
		return ModificationView{}, err
	}
	return views[0], nil
}

// openModification is the booking's change waiting for a decision, if any.
func (s *Service) openModification(ctx context.Context, q postgres.Querier, p identity.Principal, scope identity.Scope, b *rentals.Booking) (*ModificationView, error) {
	if b.OpenModification == "" {
		return nil, nil
	}
	m, _, err := rentalspg.LoadModification(ctx, q, b.OpenModification, false)
	if err != nil {
		return nil, err
	}
	views, err := s.modificationViews(ctx, q, p, scope, b, []*rentals.Modification{m})
	if err != nil {
		return nil, err
	}
	return &views[0], nil
}

func (s *Service) modificationViews(ctx context.Context, q postgres.Querier, p identity.Principal, scope identity.Scope, b *rentals.Booking, ms []*rentals.Modification) ([]ModificationView, error) {
	if len(ms) == 0 {
		return []ModificationView{}, nil
	}
	l, _, err := paymentspg.LoadLedger(ctx, q, string(b.ID), false)
	if err != nil {
		return nil, err
	}
	var users []identity.UserID
	var variants []catalog.VariantID
	for _, m := range ms {
		if m.RequestedBy.IsUser() {
			users = append(users, identity.UserID(m.RequestedBy.ID))
		}
		variants = append(variants, lineVariants(m.Before.Lines)...)
		for _, c := range m.Changes {
			for _, comp := range c.Quote.Components {
				variants = append(variants, comp.VariantID)
			}
		}
	}
	people, err := identitypg.Contacts(ctx, q, users)
	if err != nil {
		return nil, err
	}
	labels, err := catalogpg.Variants(ctx, q, variants)
	if err != nil {
		return nil, err
	}
	now := s.now().UTC()
	// The same readers as the booking's ledger see what was paid (View).
	seesMoney := scope == identity.ScopeOwn || p.Can(identity.PermPaymentRead) || p.Can(identity.PermPaymentRecord)
	out := make([]ModificationView, len(ms))
	for i, m := range ms {
		paid := l.PaidForModification(string(m.ID))
		v := ModificationView{Modification: m, Paid: money.Zero(b.Currency), Variants: labels}
		v.DueRent, v.DueSecurity = money.Zero(b.Currency), money.Zero(b.Currency)
		if seesMoney {
			v.Paid = paid
			if m.Open() && m.Status != rentals.ModRequested {
				v.DueRent, v.DueSecurity = l.ModificationDue(string(m.ID))
			}
		}
		switch {
		case scope == identity.ScopeOwn && m.RequestedBy.ID == string(p.UserID):
			v.RequestedBy = "Bạn"
		case scope == identity.ScopeOwn || !m.RequestedBy.IsUser():
			v.RequestedBy = "Cửa hàng"
		default:
			v.RequestedBy = people[identity.UserID(m.RequestedBy.ID)].Label()
		}
		if scope == identity.ScopeAny || m.RequestedBy.ID == string(p.UserID) {
			v.Reason = m.Reason
		}
		v.Actions = m.Actions(b, p, paid, now)
		out[i] = v
	}
	return out, nil
}
