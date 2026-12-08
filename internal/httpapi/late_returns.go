package httpapi

import (
	"net/http"
	"time"
	"unicode/utf8"

	"webee_rentor/internal/domainerr"
	"webee_rentor/internal/identity"
	"webee_rentor/internal/inventory"
	"webee_rentor/internal/rentals"
	"webee_rentor/internal/rentals/rentalsapp"
)

// contactNoteDTO is a staff note on reaching the customer (T02).
type contactNoteDTO struct {
	ID      rentals.ContactNoteID  `json:"id"`
	Outcome rentals.ContactOutcome `json:"outcome"`
	Note    string                 `json:"note"`
	Actor   string                 `json:"actor"`
	At      time.Time              `json:"at"`
}

func contactNoteOf(n rentalsapp.ContactNoteView) contactNoteDTO {
	return contactNoteDTO{ID: n.ID, Outcome: n.Outcome, Note: n.Note, Actor: n.ActorName, At: n.At}
}

func contactNotePtr(n *rentalsapp.ContactNoteView) *contactNoteDTO {
	if n == nil {
		return nil
	}
	v := contactNoteOf(*n)
	return &v
}

// replaceAsset swaps an allocated asset for another ready one of the same
// variant before handover, and answers with the booking.
func (s *Server) replaceAsset(w http.ResponseWriter, r *http.Request, p identity.Principal, _ identity.Session) {
	allocation, err := pathID(r, "allocation")
	if err != nil {
		writeError(w, r, err)
		return
	}
	type body struct {
		Reason string `json:"reason"`
	}
	withBody(s, w, r, p, func(id rentals.BookingID, in body) error {
		if utf8.RuneCountInString(in.Reason) > maxReasonLength {
			return domainerr.Invalid("reason", "too long")
		}
		_, err := s.svc.Rentals.ReplaceAsset(r.Context(), p, id, inventory.AllocationID(allocation), in.Reason)
		return err
	})
}

// noteContact records staff reaching, or trying to reach, the customer.
func (s *Server) noteContact(w http.ResponseWriter, r *http.Request, p identity.Principal, _ identity.Session) {
	id, err := bookingID(r)
	if err != nil {
		writeError(w, r, err)
		return
	}
	type body struct {
		Outcome rentals.ContactOutcome `json:"outcome"`
		Note    string                 `json:"note"`
	}
	in, err := decodeSmall[body](w, r)
	if err != nil {
		writeError(w, r, err)
		return
	}
	n, err := s.svc.Rentals.NoteContact(r.Context(), p, id, in.Outcome, in.Note)
	if err != nil {
		writeError(w, r, err)
		return
	}
	writeJSON(w, http.StatusCreated, contactNoteOf(n))
}
