package httpapi

import (
	"net/http"
	"time"
	"unicode/utf8"

	"webee_rentor/internal/delivery"
	"webee_rentor/internal/domainerr"
	"webee_rentor/internal/identity"
	"webee_rentor/internal/inventory"
	"webee_rentor/internal/rentals"
	"webee_rentor/internal/rentals/rentalsapp"
)

// evidencePath serves private complaint photos to those allowed to see them.
const evidencePath = "/api/v1/evidence/"

type complaintItemDTO struct {
	AssetID   inventory.AssetID `json:"asset_id"`
	AssetCode string            `json:"asset_code"`
}

type complaintShipmentDTO struct {
	ID        delivery.TaskID    `json:"id"`
	Direction delivery.Direction `json:"direction"`
	Status    delivery.Status    `json:"status"`
}

// complaintDTO is a delivery complaint (decision D20).
type complaintDTO struct {
	ID           rentals.ComplaintID       `json:"id"`
	BookingID    rentals.BookingID         `json:"booking_id"`
	Kind         rentals.ComplaintKind     `json:"kind"`
	Status       rentals.ComplaintStatus   `json:"status"`
	Items        []complaintItemDTO        `json:"items"`
	Description  string                    `json:"description"`
	Evidence     []string                  `json:"evidence"`
	RaisedBy     string                    `json:"raised_by"`
	RaisedAt     time.Time                 `json:"raised_at"`
	Fault        *delivery.Fault           `json:"fault"`
	DecidedAt    *time.Time                `json:"decided_at"`
	DecisionNote string                    `json:"decision_note"`
	Credit       *moneyDTO                 `json:"credit"`
	Shipments    []complaintShipmentDTO    `json:"shipments"`
	Actions      []rentals.ComplaintAction `json:"actions"`
}

func complaintOf(c rentalsapp.ComplaintView) complaintDTO {
	d := complaintDTO{
		ID: c.ID, BookingID: c.BookingID, Kind: c.Kind, Status: c.Status, Description: c.Description, RaisedBy: "STAFF",
		RaisedAt: c.RaisedAt, DecidedAt: timePtr(c.DecidedAt), DecisionNote: c.DecisionNote, Actions: nonNil(c.Actions),
		Items: mapped(c.Assets, func(a inventory.AssetID) complaintItemDTO {
			return complaintItemDTO{AssetID: a, AssetCode: c.AssetCodes[a]}
		}),
		Evidence: mapped(c.Evidence, func(name string) string { return evidencePath + name }),
		Shipments: mapped(c.Shipments, func(s rentalsapp.ComplaintShipment) complaintShipmentDTO {
			return complaintShipmentDTO{ID: s.TaskID, Direction: s.Direction, Status: s.Status}
		}),
	}
	if c.RaisedByCustomer {
		d.RaisedBy = "CUSTOMER"
	}
	if c.Fault != "" {
		f := c.Fault
		d.Fault = &f
	}
	if c.Credit != nil {
		m := moneyOf(c.Credit.Amount)
		d.Credit = &m
	}
	return d
}

func complaintID(r *http.Request) (rentals.ComplaintID, error) {
	id, err := pathID(r, "id")
	return rentals.ComplaintID(id), err
}

func checkNote(note string) error {
	if utf8.RuneCountInString(note) > maxReasonLength {
		return domainerr.Invalid("note", "too long")
	}
	return nil
}

// raiseComplaint reports a problem with a courier delivery; it answers with
// the booking.
func (s *Server) raiseComplaint(w http.ResponseWriter, r *http.Request, p identity.Principal, _ identity.Session) {
	type body struct {
		Kind        rentals.ComplaintKind `json:"kind"`
		AssetIDs    []inventory.AssetID   `json:"asset_ids"`
		Description string                `json:"description"`
		Evidence    []string              `json:"evidence"`
	}
	id, err := bookingID(r)
	if err != nil {
		writeError(w, r, err)
		return
	}
	in, err := decodeSmall[body](w, r)
	if err != nil {
		writeError(w, r, err)
		return
	}
	if utf8.RuneCountInString(in.Description) > maxReasonLength*2 {
		writeError(w, r, domainerr.Invalid("description", "too long"))
		return
	}
	if len(in.AssetIDs) > maxComplaintItems {
		writeError(w, r, domainerr.Invalid("asset_ids", "too many"))
		return
	}
	_, err = s.svc.Rentals.RaiseComplaint(r.Context(), p, id, rentalsapp.ComplaintInput{
		Kind: in.Kind, Assets: in.AssetIDs, Description: in.Description, Evidence: in.Evidence,
	})
	s.respondBooking(w, r, p, id, http.StatusCreated, err)
}

// maxComplaintItems bounds one complaint; a booking holds far fewer items.
const maxComplaintItems = 50

// onComplaintBody runs a staff decision on the complaint in the path and
// answers with its booking.
func onComplaintBody[T any](s *Server, w http.ResponseWriter, r *http.Request, p identity.Principal, run func(rentals.ComplaintID, T) (*rentals.DeliveryComplaint, error)) {
	id, err := complaintID(r)
	if err != nil {
		writeError(w, r, err)
		return
	}
	in, err := decodeSmall[T](w, r)
	if err != nil {
		writeError(w, r, err)
		return
	}
	c, err := run(id, in)
	if err != nil {
		writeError(w, r, err)
		return
	}
	s.respondBooking(w, r, p, c.BookingID, http.StatusOK, nil)
}

func windowOf(date, windowID, field string) (rentalsapp.WindowInput, error) {
	d, err := parseDate(date, field)
	if err != nil {
		return rentalsapp.WindowInput{}, err
	}
	return rentalsapp.WindowInput{Date: d, WindowID: windowID}, nil
}

func (s *Server) acceptComplaint(w http.ResponseWriter, r *http.Request, p identity.Principal, _ identity.Session) {
	type body struct {
		Fault              delivery.Fault `json:"fault"`
		Note               string         `json:"note"`
		CollectionDate     string         `json:"collection_date"`
		CollectionWindowID string         `json:"collection_window_id"`
	}
	onComplaintBody(s, w, r, p, func(id rentals.ComplaintID, in body) (*rentals.DeliveryComplaint, error) {
		if err := checkNote(in.Note); err != nil {
			return nil, err
		}
		in2 := rentalsapp.AcceptInput{Fault: in.Fault, Note: in.Note}
		if in.CollectionDate != "" {
			win, err := windowOf(in.CollectionDate, in.CollectionWindowID, "collection_date")
			if err != nil {
				return nil, err
			}
			in2.Collection = win
		}
		return s.svc.Rentals.AcceptComplaint(r.Context(), p, id, in2)
	})
}

func (s *Server) rejectComplaint(w http.ResponseWriter, r *http.Request, p identity.Principal, _ identity.Session) {
	type body struct {
		Note string `json:"note"`
	}
	onComplaintBody(s, w, r, p, func(id rentals.ComplaintID, in body) (*rentals.DeliveryComplaint, error) {
		if err := checkNote(in.Note); err != nil {
			return nil, err
		}
		return s.svc.Rentals.RejectComplaint(r.Context(), p, id, in.Note)
	})
}

func (s *Server) replaceComplaint(w http.ResponseWriter, r *http.Request, p identity.Principal, _ identity.Session) {
	type body struct {
		Note         string `json:"note"`
		ShipmentCode string `json:"shipment_code"`
		Date         string `json:"date"`
		WindowID     string `json:"window_id"`
	}
	onComplaintBody(s, w, r, p, func(id rentals.ComplaintID, in body) (*rentals.DeliveryComplaint, error) {
		if err := checkNote(in.Note); err != nil {
			return nil, err
		}
		if len(in.ShipmentCode) > maxIDLength {
			return nil, domainerr.Invalid("shipment_code", "too long")
		}
		win, err := windowOf(in.Date, in.WindowID, "date")
		if err != nil {
			return nil, err
		}
		return s.svc.Rentals.ReplaceComplaint(r.Context(), p, id, rentalsapp.ReplaceInput{Note: in.Note, ShipmentCode: in.ShipmentCode, Window: win})
	})
}

func (s *Server) refundComplaint(w http.ResponseWriter, r *http.Request, p identity.Principal, _ identity.Session) {
	type body struct {
		Note string `json:"note"`
	}
	onComplaintBody(s, w, r, p, func(id rentals.ComplaintID, in body) (*rentals.DeliveryComplaint, error) {
		if err := checkNote(in.Note); err != nil {
			return nil, err
		}
		return s.svc.Rentals.RefundComplaint(r.Context(), p, id, in.Note)
	})
}

// openComplaints is the staff queue of complaints waiting for a decision or
// a remedy.
func (s *Server) openComplaints(w http.ResponseWriter, r *http.Request, p identity.Principal, _ identity.Session) {
	rows, err := s.svc.Rentals.OpenComplaints(r.Context(), p)
	if err != nil {
		writeError(w, r, err)
		return
	}
	type itemDTO struct {
		complaintDTO
		Booking bookingSummary `json:"booking"`
	}
	writeJSON(w, http.StatusOK, map[string]any{"items": mapped(rows, func(c rentalsapp.ComplaintQueueItem) itemDTO {
		return itemDTO{complaintDTO: complaintOf(c.ComplaintView), Booking: summaryOf(c.Booking)}
	})})
}

// uploadEvidence stores a private complaint photo.
func (s *Server) uploadEvidence(w http.ResponseWriter, r *http.Request, p identity.Principal, _ identity.Session) {
	if err := s.limit(r, "evidence-user", string(p.UserID), s.cfg.RateLimits.EvidenceUploadPerUser); err != nil {
		writeError(w, r, err)
		return
	}
	img, err := s.svc.Media.UploadEvidence(r.Context(), p, r.Body)
	if err != nil {
		writeError(w, r, err)
		return
	}
	writeJSON(w, http.StatusCreated, map[string]any{"name": img.Name, "url": evidencePath + img.Name, "content_type": img.ContentType, "size": img.Size})
}

// evidenceFile serves a private photo to its uploader, the booking's
// customer or delivery staff; to anyone else it does not exist.
func (s *Server) evidenceFile(w http.ResponseWriter, r *http.Request, p identity.Principal, _ identity.Session) {
	f, format, err := s.svc.Media.OpenEvidence(r.Context(), p, r.PathValue("name"))
	if err != nil {
		writeError(w, r, err)
		return
	}
	defer f.Close()
	h := w.Header()
	h.Set("Content-Type", format.ContentType)
	h.Set("Cache-Control", "private, no-store")
	http.ServeContent(w, r, "", f.ModTime, f)
}
