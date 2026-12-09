package httpapi

import (
	"net/http"
	"strings"
	"unicode/utf8"

	"webee_rentor/internal/domainerr"
	"webee_rentor/internal/identity"
	"webee_rentor/internal/identity/identitypg"
	"webee_rentor/internal/rentals"
	"webee_rentor/internal/rentals/rentalsapp"
)

// Booking at the counter (T09, decision D54): staff with booking.create_any
// find or open the customer's account, then quote and place the booking
// for them. Every placement rule applies, except the minimum lead time; the
// counter slot under way can be booked.

// counterStaff answers 403 unless p may book for customers, before any
// input is read; the use cases check again.
func (s *Server) counterStaff(w http.ResponseWriter, r *http.Request, p identity.Principal) bool {
	if err := p.Require(identity.PermBookingCreateAny); err != nil {
		writeError(w, r, err)
		return false
	}
	return true
}

type counterCustomerDTO struct {
	ID       string `json:"id"`
	Email    string `json:"email"`
	FullName string `json:"full_name"`
	// Phone is masked to the last 3 digits in a lookup.
	Phone string `json:"phone"`
}

func (s *Server) findCustomers(w http.ResponseWriter, r *http.Request, p identity.Principal, _ identity.Session) {
	if !s.counterStaff(w, r, p) {
		return
	}
	q := r.URL.Query()
	email, phone := q.Get("email"), q.Get("phone")
	if utf8.RuneCountInString(email) > maxNote || utf8.RuneCountInString(phone) > maxIDLength {
		writeError(w, r, domainerr.Invalid("email", "too long"))
		return
	}
	found, err := s.identity.FindCustomers(r.Context(), p, email, phone)
	if err != nil {
		writeError(w, r, err)
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"items": mapped(found, func(m identitypg.CustomerMatch) counterCustomerDTO {
		return counterCustomerDTO{ID: string(m.ID), Email: m.Contact.Email, FullName: m.Contact.Name, Phone: m.Contact.Phone}
	})})
}

func (s *Server) createCounterCustomer(w http.ResponseWriter, r *http.Request, p identity.Principal, _ identity.Session) {
	if !s.counterStaff(w, r, p) {
		return
	}
	in, err := decodeSmall[struct {
		Email    string `json:"email"`
		FullName string `json:"full_name"`
		Phone    string `json:"phone"`
	}](w, r)
	if err != nil {
		writeError(w, r, err)
		return
	}
	if len(in.Email) > maxNote || len(in.FullName) > maxNote || len(in.Phone) > maxIDLength {
		writeError(w, r, domainerr.Invalid("request", "a field is too long"))
		return
	}
	id, err := s.auth.CreateCustomerAtCounter(r.Context(), p, in.Email, in.FullName, in.Phone)
	if err != nil {
		writeError(w, r, err)
		return
	}
	email, _ := identity.NormalizeEmail(in.Email)
	writeJSON(w, http.StatusCreated, counterCustomerDTO{ID: string(id), Email: email, FullName: strings.TrimSpace(in.FullName), Phone: strings.TrimSpace(in.Phone)})
}

func (s *Server) counterCalendar(w http.ResponseWriter, r *http.Request, p identity.Principal, _ identity.Session) {
	if !s.counterStaff(w, r, p) {
		return
	}
	from, err := dateParam(r, "from")
	if err != nil {
		writeError(w, r, err)
		return
	}
	to, err := dateParam(r, "to")
	if err != nil {
		writeError(w, r, err)
		return
	}
	outbound := rentals.LegMode(r.URL.Query().Get("outbound"))
	if outbound != "" && outbound != rentals.LegStore && outbound != rentals.LegCourier {
		writeError(w, r, domainerr.Invalid("outbound", "must be STORE or COURIER"))
		return
	}
	c, err := s.svc.Rentals.CounterCalendar(r.Context(), p, from, to, outbound)
	if err != nil {
		writeError(w, r, err)
		return
	}
	writeCalendar(w, c)
}

// counterBookingInput is a booking request with the customer it is for.
type counterBookingInput struct {
	CustomerID string `json:"customer_id"`
	bookingInput
}

func (s *Server) parseCounterBooking(w http.ResponseWriter, r *http.Request) (identity.UserID, rentalsapp.PlaceInput, error) {
	body, err := decodeSmall[counterBookingInput](w, r)
	if err != nil {
		return "", rentalsapp.PlaceInput{}, err
	}
	if body.CustomerID == "" || len(body.CustomerID) > maxIDLength {
		return "", rentalsapp.PlaceInput{}, domainerr.Invalid("customer_id", "required")
	}
	in, err := body.place()
	return identity.UserID(body.CustomerID), in, err
}

func (s *Server) counterQuote(w http.ResponseWriter, r *http.Request, p identity.Principal, _ identity.Session) {
	if !s.counterStaff(w, r, p) {
		return
	}
	customer, in, err := s.parseCounterBooking(w, r)
	if err != nil {
		writeError(w, r, err)
		return
	}
	q, err := s.svc.Rentals.QuoteAtCounter(r.Context(), p, customer, in)
	if err != nil {
		writeError(w, r, err)
		return
	}
	writeQuote(w, q)
}

func (s *Server) placeCounterBooking(w http.ResponseWriter, r *http.Request, p identity.Principal, _ identity.Session) {
	if !s.counterStaff(w, r, p) {
		return
	}
	customer, in, err := s.parseCounterBooking(w, r)
	if err != nil {
		writeError(w, r, err)
		return
	}
	if strings.TrimSpace(in.RequestKey) == "" {
		writeError(w, r, domainerr.Invalid("request_key", "required"))
		return
	}
	b, err := s.svc.Rentals.PlaceBookingFor(r.Context(), p, customer, in)
	if err != nil {
		writeError(w, r, err)
		return
	}
	s.respondBooking(w, r, p, b.ID, http.StatusCreated, nil)
}
