package httpapi

import (
	"fmt"
	"net/http"
	"time"
	"unicode/utf8"

	"webee_rentor/internal/domainerr"
	"webee_rentor/internal/identity"
	"webee_rentor/internal/rentals"
	"webee_rentor/internal/rentals/rentalsapp"
	"webee_rentor/internal/retention"
	"webee_rentor/internal/retention/retentionapp"
)

// Personal data rights and rental terms (T08, decision D50).

type termsDTO struct {
	Version string `json:"version"`
	Title   string `json:"title"`
	Body    string `json:"body"`
}

// publicTerms serves the rental terms in force; terms is null when none are
// published and booking needs no acceptance.
func (s *Server) publicTerms(w http.ResponseWriter, r *http.Request) {
	t, ok, err := s.svc.Rentals.ActiveTerms(r.Context())
	if err != nil {
		writeError(w, r, err)
		return
	}
	var out *termsDTO
	if ok {
		out = &termsDTO{Version: t.Version, Title: t.Title, Body: t.Body}
	}
	writeJSON(w, http.StatusOK, map[string]any{"terms": out})
}

// publishTerms puts a new version of the rental terms in force.
func (s *Server) publishTerms(w http.ResponseWriter, r *http.Request, p identity.Principal, _ identity.Session) {
	var in struct {
		Version string `json:"version"`
		Title   string `json:"title"`
		Body    string `json:"body"`
		Reason  string `json:"reason"`
	}
	if err := decodeJSON(w, r, &in, maxTermsRequest); err != nil {
		writeError(w, r, err)
		return
	}
	if utf8.RuneCountInString(in.Reason) > maxReasonLength {
		writeError(w, r, domainerr.Invalid("reason", "too long"))
		return
	}
	if err := s.svc.Rentals.PublishTerms(r.Context(), p, rentals.Terms{Version: in.Version, Title: in.Title, Body: in.Body}, in.Reason); err != nil {
		writeError(w, r, err)
		return
	}
	writeJSON(w, http.StatusCreated, termsDTO{Version: in.Version, Title: in.Title, Body: in.Body})
}

// maxTermsRequest bounds a terms upload: the text and a little JSON.
const maxTermsRequest = 4 * rentals.MaxTermsBody

type closureDTO struct {
	ID          string                  `json:"id"`
	Status      retention.ClosureStatus `json:"status"`
	RequestedAt time.Time               `json:"requested_at"`
	DecidedAt   *time.Time              `json:"decided_at"`
	Note        string                  `json:"note"`
}

func closureOf(c *retention.ClosureRequest) *closureDTO {
	if c == nil {
		return nil
	}
	return &closureDTO{ID: c.ID, Status: c.Status, RequestedAt: c.RequestedAt, DecidedAt: timePtr(c.DecidedAt), Note: c.Note}
}

// myClosure shows the customer's latest closure request and what would
// block a new one now.
func (s *Server) myClosure(w http.ResponseWriter, r *http.Request, p identity.Principal, _ identity.Session) {
	st, err := s.svc.Retention.MyClosure(r.Context(), p)
	if err != nil {
		writeError(w, r, err)
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"request": closureOf(st.Request), "blockers": nonNil(st.Blockers)})
}

func (s *Server) requestClosure(w http.ResponseWriter, r *http.Request, p identity.Principal, _ identity.Session) {
	c, err := s.svc.Retention.RequestClosure(r.Context(), p)
	if err != nil {
		writeError(w, r, err)
		return
	}
	writeJSON(w, http.StatusCreated, closureOf(&c))
}

func (s *Server) cancelClosure(w http.ResponseWriter, r *http.Request, p identity.Principal, _ identity.Session) {
	if err := s.svc.Retention.CancelClosure(r.Context(), p); err != nil {
		writeError(w, r, err)
		return
	}
	w.WriteHeader(http.StatusNoContent)
}

// closureQueue lists the requests waiting for an admin.
func (s *Server) closureQueue(w http.ResponseWriter, r *http.Request, p identity.Principal, _ identity.Session) {
	rows, err := s.svc.Retention.ClosureRequests(r.Context(), p)
	if err != nil {
		writeError(w, r, err)
		return
	}
	type rowDTO struct {
		closureDTO
		UserID   identity.UserID     `json:"user_id"`
		Email    string              `json:"email"`
		FullName string              `json:"full_name"`
		Blockers []retention.Blocker `json:"blockers"`
	}
	writeJSON(w, http.StatusOK, map[string]any{"items": mapped(rows, func(v retentionapp.ClosureReview) rowDTO {
		return rowDTO{closureDTO: *closureOf(&v.ClosureRequest), UserID: v.UserID, Email: v.Contact.Email, FullName: v.Contact.Name, Blockers: nonNil(v.Blockers)}
	})})
}

func (s *Server) decideClosure(complete bool) func(http.ResponseWriter, *http.Request, identity.Principal, identity.Session) {
	return func(w http.ResponseWriter, r *http.Request, p identity.Principal, _ identity.Session) {
		id, err := pathID(r, "id")
		if err != nil {
			writeError(w, r, err)
			return
		}
		reason, err := decodeReason(w, r)
		if err != nil {
			writeError(w, r, err)
			return
		}
		if complete {
			err = s.svc.Retention.CompleteClosure(r.Context(), p, id, reason)
		} else {
			err = s.svc.Retention.RejectClosure(r.Context(), p, id, reason)
		}
		if err != nil {
			writeError(w, r, err)
			return
		}
		w.WriteHeader(http.StatusNoContent)
	}
}

// maxExportBookings bounds one export; a customer of a single shop has far
// fewer bookings.
const maxExportBookings = 500

// dataExport sends the customer what the shop keeps about them (D50), as
// they see it in their account: email and profile, bookings with their money,
// complaints and shipments, and support conversations. Staff notes, audit
// and other internal records are not part of it.
func (s *Server) dataExport(w http.ResponseWriter, r *http.Request, p identity.Principal, _ identity.Session) {
	if err := s.limit(r, "export-user", string(p.UserID), s.cfg.RateLimits.DataExportPerUser); err != nil {
		writeError(w, r, err)
		return
	}
	ctx := r.Context()
	profile, err := s.identity.Profile(ctx, p)
	if err != nil {
		writeError(w, r, err)
		return
	}
	var ids []rentals.BookingID
	for _, finished := range []bool{false, true} {
		for page := 1; len(ids) < maxExportBookings; page++ {
			rows, total, err := s.svc.Rentals.MyBookings(ctx, p, finished, page, 100)
			if err != nil {
				writeError(w, r, err)
				return
			}
			for _, row := range rows {
				ids = append(ids, row.Booking.ID)
			}
			if page*100 >= total || len(rows) == 0 {
				break
			}
		}
	}
	wards := s.wardNames(r)
	type bookingExport struct {
		bookingDetail
		Deliveries []deliveryTaskDTO `json:"deliveries"`
	}
	bookings := make([]bookingExport, 0, len(ids))
	for _, id := range ids {
		d, err := s.svc.Rentals.View(ctx, p, id)
		if err != nil {
			writeError(w, r, err)
			return
		}
		views, err := s.svc.Rentals.BookingDeliveries(ctx, p, id)
		if err != nil {
			writeError(w, r, err)
			return
		}
		bookings = append(bookings, bookingExport{bookingDetail: detailOf(d), Deliveries: mapped(views, func(v rentalsapp.DeliveryView) deliveryTaskDTO {
			return deliveryTaskOf(v, wards, false)
		})})
	}
	support, err := s.svc.Support.Mine(ctx, p)
	if err != nil {
		writeError(w, r, err)
		return
	}
	if err := s.svc.Retention.RecordExport(ctx, p, len(bookings)); err != nil {
		writeError(w, r, err)
		return
	}
	now := time.Now().UTC()
	h := w.Header()
	h.Set("Content-Disposition", fmt.Sprintf(`attachment; filename="du-lieu-cua-toi-%s.json"`, now.Format("20060102")))
	h.Set("Cache-Control", "private, no-store")
	writeJSON(w, http.StatusOK, map[string]any{
		"exported_at": now,
		"account":     map[string]string{"email": profile.Email, "full_name": profile.Name, "phone": profile.Phone},
		"bookings":    bookings,
		"support":     mapped(support, supportOf),
	})
}
