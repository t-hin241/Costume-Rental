package httpapi

import (
	"net/http"
	"time"
	"unicode/utf8"

	"webee_rentor/internal/businesstime"
	"webee_rentor/internal/domainerr"
	"webee_rentor/internal/identity"
	"webee_rentor/internal/rentals"
	"webee_rentor/internal/rentals/rentalspg"
)

// The store calendar page (T11): admins add and remove closures; slots and
// courier windows are shown read-only, they change through cmd/policy.

type weeklySlotDTO struct {
	Kind    rentalspg.SlotKind `json:"kind"`
	Weekday int                `json:"weekday"`
	ID      string             `json:"id"`
	Start   string             `json:"start"`
	End     string             `json:"end"`
}

type storeClosureDTO struct {
	Date   string `json:"date"`
	Reason string `json:"reason"`
}

type closedDayBookingDTO struct {
	ID       string         `json:"id"`
	Code     string         `json:"code"`
	Status   rentals.Status `json:"status"`
	PickupAt time.Time      `json:"pickup_at"`
	DueAt    time.Time      `json:"due_at"`
	OnPickup bool           `json:"on_pickup"`
	OnDue    bool           `json:"on_due"`
}

func closedDayBookings(rows []rentalspg.ClosedDayBooking) []closedDayBookingDTO {
	return mapped(rows, func(b rentalspg.ClosedDayBooking) closedDayBookingDTO {
		return closedDayBookingDTO{ID: string(b.ID), Code: b.Code, Status: b.Status, PickupAt: b.PickupAt.UTC(), DueAt: b.DueAt.UTC(), OnPickup: b.OnPickup, OnDue: b.OnDue}
	})
}

func (s *Server) storeCalendarAdmin(w http.ResponseWriter, r *http.Request, p identity.Principal, _ identity.Session) {
	v, err := s.svc.Rentals.StoreCalendarForEdit(r.Context(), p)
	if err != nil {
		writeError(w, r, err)
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{
		"timezone": businesstime.LocationName,
		"slots": mapped(v.Slots, func(sl rentalspg.WeeklySlot) weeklySlotDTO {
			return weeklySlotDTO{Kind: sl.Kind, Weekday: int(sl.Weekday), ID: sl.Slot.ID, Start: sl.Slot.Start.String(), End: sl.Slot.End.String()}
		}),
		"recurring_closures": mapped(v.Recurring, func(c rentalspg.RecurringClosure) storeClosureDTO {
			return storeClosureDTO{Date: c.Date.String(), Reason: c.Reason}
		}),
		"closures": mapped(v.Closures, func(c rentalspg.Closure) storeClosureDTO {
			return storeClosureDTO{Date: c.Date.String(), Reason: c.Reason}
		}),
		"affected_bookings": closedDayBookings(v.Affected),
	})
}

// closureInput is the body of adding a closure; date is YYYY-MM-DD for a
// one-off closure and MM-DD for a yearly one.
type closureInput struct {
	Date   string `json:"date"`
	Reason string `json:"reason"`
}

func (s *Server) addClosure(recurring bool) authedHandler {
	return func(w http.ResponseWriter, r *http.Request, p identity.Principal, _ identity.Session) {
		in, err := decodeSmall[closureInput](w, r)
		if err != nil {
			writeError(w, r, err)
			return
		}
		var affected []rentalspg.ClosedDayBooking
		if recurring {
			d, perr := businesstime.ParseMonthDay(in.Date)
			if perr != nil && p.Can(identity.PermPolicyManage) {
				writeError(w, r, domainerr.Invalid("date", "must be a month and day (MM-DD)"))
				return
			}
			affected, err = s.svc.Rentals.AddRecurringClosure(r.Context(), p, d, in.Reason)
		} else {
			d, perr := businesstime.ParseDate(in.Date)
			if perr != nil && p.Can(identity.PermPolicyManage) {
				writeError(w, r, domainerr.Invalid("date", "must be a date (YYYY-MM-DD)"))
				return
			}
			affected, err = s.svc.Rentals.AddClosure(r.Context(), p, d, in.Reason)
		}
		if err != nil {
			writeError(w, r, err)
			return
		}
		writeJSON(w, http.StatusCreated, map[string]any{
			"closure":           storeClosureDTO{Date: in.Date, Reason: in.Reason},
			"affected_bookings": closedDayBookings(affected),
		})
	}
}

func (s *Server) removeClosure(recurring bool) authedHandler {
	return func(w http.ResponseWriter, r *http.Request, p identity.Principal, _ identity.Session) {
		in, err := decodeSmall[struct {
			Reason string `json:"reason"`
		}](w, r)
		if err != nil {
			writeError(w, r, err)
			return
		}
		if utf8.RuneCountInString(in.Reason) > maxReasonLength {
			writeError(w, r, domainerr.Invalid("reason", "at most 500 characters"))
			return
		}
		raw := r.PathValue("date")
		if recurring {
			d, perr := businesstime.ParseMonthDay(raw)
			if perr != nil && p.Can(identity.PermPolicyManage) {
				writeError(w, r, domainerr.Invalid("date", "must be a month and day (MM-DD)"))
				return
			}
			err = s.svc.Rentals.RemoveRecurringClosure(r.Context(), p, d, in.Reason)
		} else {
			d, perr := businesstime.ParseDate(raw)
			if perr != nil && p.Can(identity.PermPolicyManage) {
				writeError(w, r, domainerr.Invalid("date", "must be a date (YYYY-MM-DD)"))
				return
			}
			err = s.svc.Rentals.RemoveClosure(r.Context(), p, d, in.Reason)
		}
		if err != nil {
			writeError(w, r, err)
			return
		}
		w.WriteHeader(http.StatusNoContent)
	}
}
