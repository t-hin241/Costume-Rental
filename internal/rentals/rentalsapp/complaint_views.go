package rentalsapp

import (
	"context"

	"webee_rentor/internal/delivery"
	"webee_rentor/internal/delivery/deliverypg"
	"webee_rentor/internal/identity"
	"webee_rentor/internal/inventory"
	"webee_rentor/internal/inventory/inventorypg"
	"webee_rentor/internal/rentals"
	"webee_rentor/internal/rentals/rentalspg"
)

// ComplaintShipment is the replacement or collection shipment of a complaint.
type ComplaintShipment struct {
	TaskID    delivery.TaskID
	Direction delivery.Direction
	Status    delivery.Status
}

// ComplaintView is a delivery complaint as one reader may see it.
type ComplaintView struct {
	*rentals.DeliveryComplaint
	// RaisedByCustomer: the customer reported it (otherwise staff did).
	RaisedByCustomer bool
	AssetCodes       map[inventory.AssetID]string
	Shipments        []ComplaintShipment
	Actions          []rentals.ComplaintAction
}

// complaintViews reads a booking's complaints for a reader of the booking.
func (s *Service) complaintViews(ctx context.Context, p identity.Principal, b *rentals.Booking) ([]ComplaintView, error) {
	stored, err := rentalspg.ComplaintsOfBooking(ctx, s.pool, b.ID)
	if err != nil || len(stored) == 0 {
		return nil, err
	}
	return s.viewComplaints(ctx, p, map[rentals.BookingID]*rentals.Booking{b.ID: b}, stored)
}

func (s *Service) viewComplaints(ctx context.Context, p identity.Principal, bookings map[rentals.BookingID]*rentals.Booking, stored []rentalspg.StoredComplaint) ([]ComplaintView, error) {
	var ids []inventory.AssetID
	for _, sc := range stored {
		ids = append(ids, sc.Complaint.Assets...)
	}
	assets, err := inventorypg.AssetsByID(ctx, s.pool, ids)
	if err != nil {
		return nil, err
	}
	shipments := map[string][]ComplaintShipment{}
	for id := range bookings {
		tasks, err := deliverypg.TasksOfBooking(ctx, s.pool, string(id), false)
		if err != nil {
			return nil, err
		}
		for _, st := range tasks {
			if t := st.Task; t.ComplaintRef != "" {
				shipments[t.ComplaintRef] = append(shipments[t.ComplaintRef], ComplaintShipment{TaskID: t.ID, Direction: t.Direction, Status: t.Status})
			}
		}
	}
	now := s.now().UTC()
	out := make([]ComplaintView, len(stored))
	for i, sc := range stored {
		c, b := sc.Complaint, bookings[sc.Complaint.BookingID]
		codes := make(map[inventory.AssetID]string, len(c.Assets))
		for _, a := range c.Assets {
			codes[a] = assets[a].Code
		}
		out[i] = ComplaintView{
			DeliveryComplaint: c, RaisedByCustomer: c.RaisedBy.ID == string(b.CustomerID), AssetCodes: codes,
			Shipments: shipments[string(c.ID)], Actions: c.Actions(b, p, now),
		}
	}
	return out, nil
}

// maxOpenComplaints bounds the complaint queue.
const maxOpenComplaints = 200

// ComplaintQueueItem is a complaint waiting for staff, with its booking.
type ComplaintQueueItem struct {
	ComplaintView
	Booking Summary
}

// OpenComplaints lists complaints waiting for staff (open, or accepted and
// not remedied yet), oldest first.
func (s *Service) OpenComplaints(ctx context.Context, p identity.Principal) ([]ComplaintQueueItem, error) {
	if err := p.Require(identity.PermDeliveryReadAll); err != nil {
		return nil, err
	}
	stored, err := rentalspg.OpenComplaints(ctx, s.pool, maxOpenComplaints)
	if err != nil || len(stored) == 0 {
		return nil, err
	}
	var ids []rentals.BookingID
	for _, sc := range stored {
		if !containsID(ids, sc.Complaint.BookingID) {
			ids = append(ids, sc.Complaint.BookingID)
		}
	}
	rows, err := s.summaries(ctx, s.pool, p, ids)
	if err != nil {
		return nil, err
	}
	bookings := make(map[rentals.BookingID]*rentals.Booking, len(rows))
	byID := make(map[rentals.BookingID]Summary, len(rows))
	for _, r := range rows {
		bookings[r.Booking.ID], byID[r.Booking.ID] = r.Booking, r
	}
	views, err := s.viewComplaints(ctx, p, bookings, stored)
	if err != nil {
		return nil, err
	}
	out := make([]ComplaintQueueItem, len(views))
	for i, v := range views {
		out[i] = ComplaintQueueItem{ComplaintView: v, Booking: byID[v.BookingID]}
	}
	return out, nil
}

func containsID(ids []rentals.BookingID, id rentals.BookingID) bool {
	for _, x := range ids {
		if x == id {
			return true
		}
	}
	return false
}
