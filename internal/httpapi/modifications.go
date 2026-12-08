package httpapi

import (
	"net/http"
	"slices"
	"time"
	"unicode/utf8"

	"webee_rentor/internal/catalog"
	"webee_rentor/internal/domainerr"
	"webee_rentor/internal/identity"
	"webee_rentor/internal/rentals"
	"webee_rentor/internal/rentals/rentalsapp"
)

// Booking changes (decisions D10, D14): a size, bundle or package change
// before handover, or an extension after it. Prices, holds and what each
// reader may do come from the use cases; handlers only translate.

type modificationLineDTO struct {
	LineID         rentals.LineID `json:"line_id"`
	Before         string         `json:"before"`
	After          string         `json:"after"`
	RentBefore     moneyDTO       `json:"rent_before"`
	RentAfter      *moneyDTO      `json:"rent_after"`
	SecurityBefore moneyDTO       `json:"security_before"`
	SecurityAfter  *moneyDTO      `json:"security_after"`
}

type modificationDTO struct {
	ID              rentals.ModificationID       `json:"id"`
	BookingID       rentals.BookingID            `json:"booking_id"`
	Status          rentals.ModificationStatus   `json:"status"`
	Kinds           []rentals.ChangeKind         `json:"kinds"`
	Reason          string                       `json:"reason"`
	StoreFault      bool                         `json:"store_fault"`
	SelfService     bool                         `json:"self_service"`
	RequestedBy     string                       `json:"requested_by"`
	CreatedAt       time.Time                    `json:"created_at"`
	PackageBefore   string                       `json:"package_before"`
	PackageAfter    *string                      `json:"package_after"`
	DueAtBefore     time.Time                    `json:"due_at_before"`
	DueAtAfter      *time.Time                   `json:"due_at_after"`
	Lines           []modificationLineDTO        `json:"lines"`
	RentBefore      moneyDTO                     `json:"rent_before"`
	RentAfter       *moneyDTO                    `json:"rent_after"`
	SecurityBefore  moneyDTO                     `json:"security_before"`
	SecurityAfter   *moneyDTO                    `json:"security_after"`
	RentDelta       moneyDTO                     `json:"rent_delta"`
	SecurityDelta   moneyDTO                     `json:"security_delta"`
	RequiredPayment moneyDTO                     `json:"required_payment"`
	Paid            moneyDTO                     `json:"paid"`
	DueRent         moneyDTO                     `json:"due_rent"`
	DueSecurity     moneyDTO                     `json:"due_security"`
	HoldExpiresAt   *time.Time                   `json:"hold_expires_at"`
	QuotedAt        *time.Time                   `json:"quoted_at"`
	DecidedAt       *time.Time                   `json:"decided_at"`
	DecisionNote    *string                      `json:"decision_note"`
	Actions         []rentals.ModificationAction `json:"actions"`
}

func modificationOf(v rentalsapp.ModificationView) modificationDTO {
	m := v.Modification
	label := func(l rentals.Line) string {
		if s := selection(l, v.Variants); s != "" {
			return l.OfferingName + " · " + s
		}
		return l.OfferingName
	}
	out := modificationDTO{
		ID: m.ID, BookingID: m.BookingID, Status: m.Status, Kinds: nonNil(m.Kinds), Reason: v.Reason, StoreFault: m.StoreFault,
		SelfService: m.SelfService, RequestedBy: v.RequestedBy, CreatedAt: m.CreatedAt,
		PackageBefore: m.Before.Package.Label, DueAtBefore: m.Before.Schedule.DueAt,
		RentBefore: moneyOf(m.Before.Rent), SecurityBefore: moneyOf(m.Before.Security),
		RentDelta: moneyOf(m.RentDelta), SecurityDelta: moneyOf(m.SecurityDelta), RequiredPayment: moneyOf(m.RequiredPayment),
		Paid: moneyOf(v.Paid), DueRent: moneyOf(v.DueRent), DueSecurity: moneyOf(v.DueSecurity),
		HoldExpiresAt: timePtr(m.HoldExpiresAt), QuotedAt: timePtr(m.QuotedAt), DecidedAt: timePtr(m.DecidedAt),
		Actions: nonNil(v.Actions),
	}
	if m.NewPackage != nil {
		out.PackageAfter = &m.NewPackage.Label
	}
	if m.Status == rentals.ModRejected {
		out.DecisionNote = jsonNull(m.DecisionNote)
	}
	if a := m.After; a != nil {
		due := a.Schedule.DueAt
		rent, security := moneyOf(a.Rent), moneyOf(a.Security)
		out.DueAtAfter, out.RentAfter, out.SecurityAfter = &due, &rent, &security
	}
	for _, c := range m.Changes {
		i := slices.IndexFunc(m.Before.Lines, func(l rentals.Line) bool { return l.ID == c.LineID })
		if i < 0 {
			continue
		}
		before := m.Before.Lines[i]
		after := rentals.Line{Kind: c.Quote.Kind, OfferingName: c.Quote.OfferingName, Components: c.Quote.Components}
		line := modificationLineDTO{LineID: c.LineID, Before: label(before), After: label(after),
			RentBefore: moneyOf(before.RentAmount), SecurityBefore: moneyOf(before.DepositAmount)}
		if m.After != nil {
			if j := slices.IndexFunc(m.After.Lines, func(l rentals.Line) bool { return l.ID == c.LineID }); j >= 0 {
				rent, security := moneyOf(m.After.Lines[j].RentAmount), moneyOf(m.After.Lines[j].DepositAmount)
				line.RentAfter, line.SecurityAfter = &rent, &security
			}
		}
		out.Lines = append(out.Lines, line)
	}
	out.Lines = nonNil(out.Lines)
	return out
}

func modificationID(r *http.Request) (rentals.ModificationID, error) {
	id, err := pathID(r, "id")
	return rentals.ModificationID(id), err
}

type lineChangeInput struct {
	LineID     rentals.LineID       `json:"line_id"`
	Kind       catalog.OfferingKind `json:"kind"`
	OfferingID string               `json:"offering_id"`
	VariantID  catalog.VariantID    `json:"variant_id"`
	Selections map[string]string    `json:"selections"`
}

type modificationInput struct {
	Changes []lineChangeInput `json:"changes"`
	// PackageID changes the package of every line (or extends a rented one).
	PackageID  catalog.PackageID `json:"package_id"`
	Reason     string            `json:"reason"`
	StoreFault bool              `json:"store_fault"`
	// Quote prices and holds the change at once; if that fails nothing is
	// recorded.
	Quote bool `json:"quote"`
}

func (in modificationInput) use() (rentalsapp.ModificationInput, error) {
	if len(in.Changes) > maxLines {
		return rentalsapp.ModificationInput{}, domainerr.Invalid("changes", "too many lines")
	}
	if len(in.PackageID) > maxIDLength {
		return rentalsapp.ModificationInput{}, domainerr.Invalid("package_id", "invalid id")
	}
	if utf8.RuneCountInString(in.Reason) > maxNote {
		return rentalsapp.ModificationInput{}, domainerr.Invalid("reason", "too long")
	}
	out := rentalsapp.ModificationInput{NewPackageID: in.PackageID, Reason: in.Reason, StoreFault: in.StoreFault, Quote: in.Quote}
	for _, c := range in.Changes {
		if len(c.LineID) > maxIDLength || len(c.OfferingID) > maxIDLength || len(c.VariantID) > maxIDLength || len(c.Selections) > maxLines {
			return rentalsapp.ModificationInput{}, domainerr.Invalid("changes", "a field is too long")
		}
		picks := make(map[string]catalog.VariantID, len(c.Selections))
		for k, v := range c.Selections {
			if len(k) > maxIDLength || len(v) > maxIDLength {
				return rentalsapp.ModificationInput{}, domainerr.Invalid("changes", "a field is too long")
			}
			picks[k] = catalog.VariantID(v)
		}
		out.Changes = append(out.Changes, rentalsapp.LineChangeInput{LineID: c.LineID, Line: rentalsapp.LineInput{
			Kind: c.Kind, OfferingID: c.OfferingID, VariantID: c.VariantID, Selections: picks,
		}})
	}
	return out, nil
}

// respondModification answers with the change as it now stands.
func (s *Server) respondModification(w http.ResponseWriter, r *http.Request, p identity.Principal, id rentals.ModificationID, status int, err error) {
	if err != nil {
		writeError(w, r, err)
		return
	}
	v, err := s.svc.Rentals.Modification(r.Context(), p, id)
	if err != nil {
		writeError(w, r, err)
		return
	}
	writeJSON(w, status, modificationOf(v))
}

func (s *Server) requestModification(w http.ResponseWriter, r *http.Request, p identity.Principal, _ identity.Session) {
	id, err := bookingID(r)
	if err != nil {
		writeError(w, r, err)
		return
	}
	body, err := decodeSmall[modificationInput](w, r)
	if err != nil {
		writeError(w, r, err)
		return
	}
	in, err := body.use()
	if err != nil {
		writeError(w, r, err)
		return
	}
	m, err := s.svc.Rentals.RequestModification(r.Context(), p, id, in)
	if err != nil {
		writeError(w, r, err)
		return
	}
	s.respondModification(w, r, p, m.ID, http.StatusCreated, nil)
}

func (s *Server) bookingModifications(w http.ResponseWriter, r *http.Request, p identity.Principal, _ identity.Session) {
	id, err := bookingID(r)
	if err != nil {
		writeError(w, r, err)
		return
	}
	page, size, err := pageParams(r)
	if err != nil {
		writeError(w, r, err)
		return
	}
	rows, total, err := s.svc.Rentals.Modifications(r.Context(), p, id, page, size)
	if err != nil {
		writeError(w, r, err)
		return
	}
	writeJSON(w, http.StatusOK, pageBody[modificationDTO]{Items: mapped(rows, modificationOf), Page: page, PageSize: size, Total: total})
}

// onModification runs a bodyless action on the change in the path.
func (s *Server) onModification(w http.ResponseWriter, r *http.Request, p identity.Principal, run func(rentals.ModificationID) error) {
	id, err := modificationID(r)
	if err != nil {
		writeError(w, r, err)
		return
	}
	s.respondModification(w, r, p, id, http.StatusOK, run(id))
}

func (s *Server) quoteModification(w http.ResponseWriter, r *http.Request, p identity.Principal, _ identity.Session) {
	s.onModification(w, r, p, func(id rentals.ModificationID) error {
		_, err := s.svc.Rentals.QuoteModification(r.Context(), p, id)
		return err
	})
}

func (s *Server) confirmModification(w http.ResponseWriter, r *http.Request, p identity.Principal, _ identity.Session) {
	s.onModification(w, r, p, func(id rentals.ModificationID) error {
		_, err := s.svc.Rentals.ConfirmModification(r.Context(), p, id)
		return err
	})
}

func (s *Server) endModification(outcome rentalsapp.ModificationOutcome) authedHandler {
	return func(w http.ResponseWriter, r *http.Request, p identity.Principal, _ identity.Session) {
		id, err := modificationID(r)
		if err != nil {
			writeError(w, r, err)
			return
		}
		type body struct {
			Note string `json:"note"`
		}
		in, err := decodeSmall[body](w, r)
		if err == nil && utf8.RuneCountInString(in.Note) > maxNote {
			err = domainerr.Invalid("note", "too long")
		}
		if err == nil {
			_, err = s.svc.Rentals.EndModification(r.Context(), p, id, outcome, in.Note)
		}
		s.respondModification(w, r, p, id, http.StatusOK, err)
	}
}
