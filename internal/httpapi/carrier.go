package httpapi

import (
	"net/http"
	"time"
	"unicode/utf8"

	"webee_rentor/internal/businesstime"
	"webee_rentor/internal/delivery"
	"webee_rentor/internal/domainerr"
	"webee_rentor/internal/identity"
	"webee_rentor/internal/inventory"
	"webee_rentor/internal/rentals/rentalsapp"
)

// recordCarrierItems records items of a shipment the carrier lost or damaged.
func (s *Server) recordCarrierItems(w http.ResponseWriter, r *http.Request, p identity.Principal, _ identity.Session) {
	type body struct {
		Outcome  delivery.Status     `json:"outcome"`
		AssetIDs []inventory.AssetID `json:"asset_ids"`
		Reason   string              `json:"reason"`
	}
	withTaskBody(s, w, r, p, func(id delivery.TaskID, in body) (*delivery.Task, error) {
		if utf8.RuneCountInString(in.Reason) > maxReasonLength {
			return nil, domainerr.Invalid("reason", "too long")
		}
		if len(in.AssetIDs) > maxComplaintItems {
			return nil, domainerr.Invalid("asset_ids", "too many")
		}
		return s.svc.Rentals.RecordCarrierItems(r.Context(), p, id, rentalsapp.CarrierItemsInput{Outcome: in.Outcome, Assets: in.AssetIDs, Reason: in.Reason})
	})
}

// recordFinalFee stores the carrier's final charge for a shipment.
func (s *Server) recordFinalFee(w http.ResponseWriter, r *http.Request, p identity.Principal, _ identity.Session) {
	type body struct {
		Amount moneyDTO `json:"amount"`
	}
	withTaskBody(s, w, r, p, func(id delivery.TaskID, in body) (*delivery.Task, error) {
		fee, err := in.Amount.value("amount")
		if err != nil {
			return nil, err
		}
		return s.svc.Rentals.RecordFinalFee(r.Context(), p, id, fee)
	})
}

// maxFreightDays bounds one freight report.
const maxFreightDays = 366

// freightReport compares final carrier fees with estimates and what the
// customer paid, for shipments whose window starts between from and to
// (business dates, inclusive).
func (s *Server) freightReport(w http.ResponseWriter, r *http.Request, p identity.Principal, _ identity.Session) {
	per, err := periodParams(r)
	if err != nil {
		writeError(w, r, err)
		return
	}
	if !per.From.Valid() || !per.To.Valid() {
		writeError(w, r, domainerr.Invalid("from", "from and to are required"))
		return
	}
	loc := s.svc.Rentals.Location()
	from := businesstime.At(per.From, businesstime.TimeOfDay{}, loc)
	to := businesstime.At(per.To, businesstime.TimeOfDay{}, loc).AddDate(0, 0, 1)
	if !to.After(from) || to.Sub(from) > maxFreightDays*24*time.Hour {
		writeError(w, r, domainerr.Invalid("to", "to must not be before from, at most a year apart"))
		return
	}
	rep, err := s.svc.Rentals.FreightReport(r.Context(), p, from, to)
	if err != nil {
		writeError(w, r, err)
		return
	}
	type rowDTO struct {
		TaskID          delivery.TaskID    `json:"task_id"`
		BookingID       string             `json:"booking_id"`
		BookingCode     string             `json:"booking_code"`
		Direction       delivery.Direction `json:"direction"`
		ComplaintID     *string            `json:"complaint_id"`
		ShipmentCode    *string            `json:"shipment_code"`
		WindowFrom      time.Time          `json:"window_from"`
		CustomerFee     moneyDTO           `json:"customer_fee"`
		Estimated       *moneyDTO          `json:"estimated"`
		Final           moneyDTO           `json:"final"`
		Variance        moneyDTO           `json:"variance"`
		WithinTolerance bool               `json:"within_tolerance"`
		StoreCost       moneyDTO           `json:"store_cost"`
	}
	writeJSON(w, http.StatusOK, map[string]any{"flagged": rep.Flagged, "store_cost": moneyOf(rep.StoreCost), "items": mapped(rep.Rows, func(f rentalsapp.FreightRow) rowDTO {
		d := rowDTO{
			TaskID: f.Task.ID, BookingID: f.Task.BookingRef, BookingCode: f.BookingCode, Direction: f.Task.Direction,
			ComplaintID: ptrIf(f.Task.ComplaintRef), ShipmentCode: ptrIf(f.Task.ProviderShipmentCode), WindowFrom: f.Task.Window.Start(),
			CustomerFee: moneyOf(f.CustomerFee), Final: moneyOf(f.Final), Variance: moneyOf(f.Variance),
			WithinTolerance: f.WithinTolerance, StoreCost: moneyOf(f.StoreCost),
		}
		if f.Estimated != nil {
			m := moneyOf(*f.Estimated)
			d.Estimated = &m
		}
		return d
	})})
}
