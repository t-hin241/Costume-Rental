package rentalsapp

import (
	"context"
	"errors"
	"fmt"
	"time"

	"github.com/jackc/pgx/v5"

	"webee_rentor/internal/businesstime"
	"webee_rentor/internal/catalog"
	"webee_rentor/internal/delivery"
	"webee_rentor/internal/delivery/deliverypg"
	"webee_rentor/internal/domainerr"
	"webee_rentor/internal/identity"
	"webee_rentor/internal/inventory"
	"webee_rentor/internal/inventory/inventorypg"
	"webee_rentor/internal/money"
	"webee_rentor/internal/payments"
	"webee_rentor/internal/payments/paymentspg"
	"webee_rentor/internal/period"
	"webee_rentor/internal/platform/postgres"
	"webee_rentor/internal/rentals"
	"webee_rentor/internal/rentals/rentalspg"
)

// Delivery complaints (decision D20, T04). Lock order: booking → complaint →
// delivery task → asset; every use case here runs inside mutate, which holds
// the booking.

// ComplaintInput is what a customer, or staff for them, reports.
type ComplaintInput struct {
	Kind        rentals.ComplaintKind
	Assets      []inventory.AssetID
	Description string
	// Evidence names photos the reporter uploaded (UploadEvidence).
	Evidence []string
}

// ErrUnknownEvidence: a photo was not uploaded by the person reporting.
var ErrUnknownEvidence = domainerr.New(domainerr.KindInvalid, "rentals.unknown_evidence", "attach only photos you uploaded")

// RaiseComplaint records a delivery complaint within the complaint window.
func (s *Service) RaiseComplaint(ctx context.Context, p identity.Principal, id rentals.BookingID, in ComplaintInput) (*rentals.DeliveryComplaint, error) {
	var out *rentals.DeliveryComplaint
	_, err := s.mutate(ctx, p, id, rentals.ActionComplain, func(tx pgx.Tx, b *rentals.Booking, _ identity.Scope, now time.Time) ([]rentals.Transition, error) {
		ok, err := rentalspg.EvidenceUploadedBy(ctx, tx, in.Evidence, p.UserID)
		if err != nil {
			return nil, err
		}
		if !ok {
			return nil, ErrUnknownEvidence
		}
		stored, err := rentalspg.ComplaintsOfBooking(ctx, tx, b.ID)
		if err != nil {
			return nil, err
		}
		existing := make([]rentals.DeliveryComplaint, len(stored))
		for i, sc := range stored {
			existing[i] = *sc.Complaint
		}
		c, t, err := b.RaiseDeliveryComplaint(existing, rentals.ComplaintRequest{
			ID: rentals.ComplaintID(s.newID()), Actor: p.Actor(), Kind: in.Kind, Assets: in.Assets,
			Description: in.Description, Evidence: in.Evidence, Now: now,
		})
		if err != nil {
			return nil, err
		}
		if _, err := rentalspg.SaveComplaint(ctx, tx, c, 0, now); err != nil {
			return nil, err
		}
		out = c
		return []rentals.Transition{t}, s.notifyWith(func(n Notifier) error { return n.ShopNewComplaint(ctx, tx, b.Code, c.Kind) })
	})
	if err != nil {
		return nil, err
	}
	return out, nil
}

// complaintChange is the body of a staff decision on a locked complaint.
type complaintChange func(tx pgx.Tx, b *rentals.Booking, c *rentals.DeliveryComplaint, now time.Time) ([]rentals.Transition, error)

// onComplaint runs a staff decision (delivery.manage) with the booking and
// then the complaint locked, and saves the complaint.
func (s *Service) onComplaint(ctx context.Context, p identity.Principal, id rentals.ComplaintID, fn complaintChange) (*rentals.DeliveryComplaint, error) {
	if err := p.Require(identity.PermDeliveryManage); err != nil {
		return nil, err
	}
	peek, _, err := rentalspg.LoadComplaint(ctx, s.pool, id, false)
	if err != nil {
		return nil, err
	}
	var out *rentals.DeliveryComplaint
	_, err = s.mutate(ctx, p, peek.BookingID, rentals.ActionDelivery, func(tx pgx.Tx, b *rentals.Booking, _ identity.Scope, now time.Time) ([]rentals.Transition, error) {
		c, v, err := rentalspg.LoadComplaint(ctx, tx, id, true)
		if err != nil {
			return nil, err
		}
		if c.BookingID != b.ID {
			return nil, fmt.Errorf("complaint %s: %w", id, postgres.ErrNotFound)
		}
		ts, err := fn(tx, b, c, now)
		if err != nil {
			return nil, err
		}
		if _, err := rentalspg.SaveComplaint(ctx, tx, c, v, now); err != nil {
			return nil, err
		}
		out = c
		return ts, s.notifyWith(func(n Notifier) error { return n.ComplaintDecided(ctx, tx, b.CustomerID, b.Code, c.Status) })
	})
	if err != nil {
		return nil, err
	}
	return out, nil
}

// WindowInput is a courier window on a business date.
type WindowInput struct {
	Date     businesstime.Date
	WindowID string
}

// AcceptInput is staff accepting a complaint as a store or carrier fault.
// Wrong or damaged items are collected at once (T04), in Collection.
type AcceptInput struct {
	Fault      delivery.Fault
	Note       string
	Collection WindowInput
}

// AcceptComplaint records a verified store or carrier fault. For wrong or
// damaged items it books a free collection shipment in the window given.
func (s *Service) AcceptComplaint(ctx context.Context, p identity.Principal, id rentals.ComplaintID, in AcceptInput) (*rentals.DeliveryComplaint, error) {
	return s.onComplaint(ctx, p, id, func(tx pgx.Tx, b *rentals.Booking, c *rentals.DeliveryComplaint, now time.Time) ([]rentals.Transition, error) {
		var window period.Range
		if c.NeedsCollection() {
			var err error
			if window, err = s.futureWindow(ctx, tx, in.Collection, "collection", now); err != nil {
				return nil, err
			}
		}
		t, err := c.Accept(b, p, in.Fault, in.Note, now)
		if err != nil {
			return nil, err
		}
		if c.NeedsCollection() {
			if err := s.complaintTask(ctx, tx, b, c, delivery.Return, window, p.Actor(), now, nil); err != nil {
				return nil, err
			}
		}
		return []rentals.Transition{t}, nil
	})
}

// RejectComplaint closes a complaint staff found unfounded or caused by the
// customer; the note is shown to the customer.
func (s *Service) RejectComplaint(ctx context.Context, p identity.Principal, id rentals.ComplaintID, note string) (*rentals.DeliveryComplaint, error) {
	return s.onComplaint(ctx, p, id, func(_ pgx.Tx, b *rentals.Booking, c *rentals.DeliveryComplaint, now time.Time) ([]rentals.Transition, error) {
		t, err := c.Reject(b, p, note, now)
		return []rentals.Transition{t}, err
	})
}

// ReplaceInput is a free replacement handed to the courier now: the shipment
// staff booked in the carrier's app and the window it arrives in.
type ReplaceInput struct {
	Note         string
	ShipmentCode string
	Window       WindowInput
}

// ReplaceComplaint sends the right items free of charge (decision D20):
// ready assets of the booked variants are allocated from now to the end of
// the booking's hold, handed to the courier at once, and join the booking.
// With nothing free the answer is inventory.ErrInsufficientInventory and
// staff refund instead.
func (s *Service) ReplaceComplaint(ctx context.Context, p identity.Principal, id rentals.ComplaintID, in ReplaceInput) (*rentals.DeliveryComplaint, error) {
	return s.onComplaint(ctx, p, id, func(tx pgx.Tx, b *rentals.Booking, c *rentals.DeliveryComplaint, now time.Time) ([]rentals.Transition, error) {
		if in.ShipmentCode == "" {
			return nil, domainerr.Invalid("shipment_code", "required")
		}
		window, err := s.futureWindow(ctx, tx, in.Window, "window", now)
		if err != nil {
			return nil, err
		}
		demands, err := c.ReplacementDemands(b, now)
		if err != nil {
			return nil, err
		}
		cfg, err := s.config(ctx, tx)
		if err != nil {
			return nil, err
		}
		variants := make([]catalog.VariantID, 0, len(demands))
		for _, d := range demands {
			variants = append(variants, d.VariantID)
		}
		view, err := lockBookingInventory(ctx, tx, b.ID, variants, cfg.allocation)
		if err != nil {
			return nil, err
		}
		planned, err := inventory.Plan(inventory.PlanRequest{
			BookingRef: string(b.ID), Demands: demands, Assets: view.Assets, Allocations: view.Allocations, Now: now, Policy: view.Policy,
		})
		if err != nil {
			return nil, err
		}
		allocs, err := s.materialise(planned, now)
		if err != nil {
			return nil, err
		}
		if err := inventorypg.InsertAllocations(ctx, tx, allocs); err != nil {
			return nil, err
		}
		news := make([]inventory.AssetID, len(allocs))
		for i := range allocs {
			if err := allocs[i].MarkHandedOver(now); err != nil {
				return nil, err
			}
			if err := inventorypg.UpdateAllocation(ctx, tx, allocs[i]); err != nil {
				return nil, err
			}
			news[i] = allocs[i].AssetID
		}
		replacements, err := pairReplacements(b, c, allocs)
		if err != nil {
			return nil, err
		}
		assets, err := inventorypg.LockAssets(ctx, tx, news)
		if err != nil {
			return nil, err
		}
		for i := range assets {
			ch, err := assets[i].HandOver(p.Actor(), now)
			if err != nil {
				return nil, err
			}
			if err := s.recordAsset(ctx, tx, assets[i], ch, b.ID); err != nil {
				return nil, err
			}
		}
		t, err := c.ResolveWithReplacement(b, p, replacements, in.Note, now)
		if err != nil {
			return nil, err
		}
		dispatch := func(task *delivery.Task) error {
			if _, err := task.RecordCreated(delivery.ShipmentResult{ProviderShipmentCode: in.ShipmentCode}); err != nil {
				return err
			}
			_, err := task.ManualEvent(p, delivery.StatusPickedUp, "replacement handed to the courier", "", now)
			return err
		}
		return []rentals.Transition{t}, s.complaintTask(ctx, tx, b, c, delivery.Outbound, window, p.Actor(), now, dispatch)
	})
}

// RefundComplaint gives back the rent share of the affected items when no
// replacement is possible (decision D20): the ledger rent goes down and what
// was paid above it is refunded through approval.
func (s *Service) RefundComplaint(ctx context.Context, p identity.Principal, id rentals.ComplaintID, note string) (*rentals.DeliveryComplaint, error) {
	return s.onComplaint(ctx, p, id, func(tx pgx.Tx, b *rentals.Booking, c *rentals.DeliveryComplaint, now time.Time) ([]rentals.Transition, error) {
		credit, t, err := c.ResolveWithRefund(b, p, note, now)
		if err != nil {
			return nil, err
		}
		l, lv, err := paymentspg.LoadLedger(ctx, tx, string(b.ID), true)
		if err != nil {
			return nil, err
		}
		basis := fmt.Sprintf("delivery complaint %s: %s", c.ID, note)
		if _, err := l.ReduceRent("complaint:"+string(c.ID), payments.ChargeID(s.newID()), b.RentTotal, basis, p.Actor(), now); err != nil {
			return nil, err
		}
		if err := s.requestRefund(ctx, tx, l, payments.BucketRental, l.Refundable(payments.BucketRental), basis, p.Actor(), now); err != nil {
			return nil, err
		}
		if _, err := paymentspg.SaveLedger(ctx, tx, l, lv, now); err != nil {
			return nil, err
		}
		return []rentals.Transition{t}, s.auditMoney(ctx, tx, "complaint.refunded", "delivery_complaint", string(c.ID), string(b.ID), basis, credit.Amount, p.Actor(), now)
	})
}

// pairReplacements matches each affected item with a new asset planned for
// the same line component; the planner does not promise any order.
func pairReplacements(b *rentals.Booking, c *rentals.DeliveryComplaint, allocs []inventory.Allocation) ([]rentals.Replacement, error) {
	used := make([]bool, len(allocs))
	out := make([]rentals.Replacement, 0, len(c.Assets))
	for _, old := range c.Assets {
		it, err := b.Item(old)
		if err != nil {
			return nil, err
		}
		j := -1
		for i, a := range allocs {
			if !used[i] && a.LineRef == string(it.LineID) && a.ComponentKey == it.ComponentKey {
				j = i
				break
			}
		}
		if j < 0 {
			return nil, fmt.Errorf("complaint %s item %s: %w", c.ID, old, rentals.ErrAssetMismatch)
		}
		used[j] = true
		out = append(out, rentals.Replacement{Old: old, New: allocs[j].AssetID})
	}
	return out, nil
}

// futureWindow resolves a courier window that has not started yet.
func (s *Service) futureWindow(ctx context.Context, q postgres.Querier, in WindowInput, field string, now time.Time) (period.Range, error) {
	cfg, err := s.config(ctx, q)
	if err != nil {
		return period.Range{}, err
	}
	w, err := cfg.calendar.DeliveryWindow(in.Date, in.WindowID)
	if err != nil {
		return period.Range{}, err
	}
	if !w.End().After(now) {
		return period.Range{}, domainerr.Invalid(field, "the window must not be over")
	}
	return w, nil
}

// complaintTask books a free shipment for a complaint: the replacement
// (OUTBOUND) or the collection (RETURN), at the address and with the carrier
// of the booking's own delivery. prepare runs on the new task before it is
// saved.
func (s *Service) complaintTask(ctx context.Context, q postgres.Querier, b *rentals.Booking, c *rentals.DeliveryComplaint, dir delivery.Direction,
	window period.Range, actor identity.Actor, now time.Time, prepare func(*delivery.Task) error) error {
	tasks, err := deliverypg.TasksOfBooking(ctx, q, string(b.ID), false)
	if err != nil {
		return err
	}
	var own *delivery.Task
	for _, st := range tasks {
		if st.Task.Direction == delivery.Outbound && st.Task.ComplaintRef == "" {
			own = st.Task // the latest one: a follow-up after a failed delivery
		}
	}
	if own == nil {
		return fmt.Errorf("booking %s has no courier delivery: %w", b.ID, rentals.ErrComplaintNotAllowed)
	}
	t, err := delivery.NewTask(delivery.NewTaskRequest{
		ID: delivery.TaskID(s.newID()), BookingRef: string(b.ID), CustomerID: b.CustomerID, Direction: dir,
		ProviderCode: own.ProviderCode, Store: own.From, Customer: own.To, Window: window, Parcel: own.Parcel,
		CustomerFee: money.Zero(own.CustomerFee.Currency()), ComplaintRef: string(c.ID), Now: now,
	})
	if err != nil {
		return err
	}
	if prepare != nil {
		if err := prepare(t); err != nil {
			return err
		}
	}
	action := "delivery.collection_created"
	if dir == delivery.Outbound {
		action = "delivery.replacement_dispatched"
	}
	return s.saveTask(ctx, q, t, 0, action, "", actor, "complaint "+string(c.ID), now)
}

// complaintTaskEvent applies a carrier status on a complaint shipment. The
// replacement only tracks the parcel; the collection ends the customer's
// duty for the collected items when the courier picks them up.
func (s *Service) complaintTaskEvent(ctx context.Context, tx pgx.Tx, p identity.Principal, b *rentals.Booking, t *delivery.Task, in DeliveryEventInput, at time.Time) ([]rentals.Transition, error) {
	switch {
	case in.Status == delivery.StatusPickupFailed || in.Status == delivery.StatusDeliveryFailed || in.Status == delivery.StatusReturnFailed:
		_, err := t.ManualAttempt(p, in.Status, in.Fault, in.GaveUp, in.Reason, in.Evidence, at)
		return nil, err
	case in.Status == delivery.StatusInTransit,
		in.Status == delivery.StatusDelivered && t.Direction == delivery.Outbound:
		_, err := t.ManualEvent(p, in.Status, reasonOr(in.Reason, string(in.Status)), in.Evidence, at)
		return nil, err
	case in.Status == delivery.StatusPickupConfirmed && t.Direction == delivery.Return:
		if _, err := t.ManualEvent(p, in.Status, reasonOr(in.Reason, "collected from the customer"), in.Evidence, at); err != nil {
			return nil, err
		}
		c, v, err := rentalspg.LoadComplaint(ctx, tx, rentals.ComplaintID(t.ComplaintRef), true)
		if err != nil {
			return nil, err
		}
		tr, err := c.RecordCollectionPickup(b, p.Actor(), at)
		if err != nil {
			return nil, err
		}
		_, err = rentalspg.SaveComplaint(ctx, tx, c, v, at)
		return []rentals.Transition{tr}, err
	}
	return nil, domainerr.Invalid("status", fmt.Sprintf("%s cannot be recorded on a complaint %s shipment", in.Status, t.Direction))
}

// receiveCollection is the collected items arriving at the store: they go to
// inspection, with no late fee (the store asked for them back).
func (s *Service) receiveCollection(ctx context.Context, tx pgx.Tx, p identity.Principal, b *rentals.Booking, t *delivery.Task, now time.Time) ([]rentals.Transition, error) {
	c, _, err := rentalspg.LoadComplaint(ctx, tx, rentals.ComplaintID(t.ComplaintRef), true)
	if err != nil {
		return nil, err
	}
	back, tr, err := c.RecordCollectionReceived(b, p.Actor(), now)
	if err != nil {
		return nil, err
	}
	return []rentals.Transition{tr}, s.receiveAssets(ctx, tx, b, back, p.Actor(), false, now)
}

// cancelSettledCollections withdraws collection shipments whose items came
// back another way (the booking's own return), before a courier was sent.
func (s *Service) cancelSettledCollections(ctx context.Context, q postgres.Querier, b *rentals.Booking, actor identity.Actor, now time.Time) error {
	tasks, err := deliverypg.TasksOfBooking(ctx, q, string(b.ID), true)
	if err != nil {
		return err
	}
	for _, st := range tasks {
		t := st.Task
		if t.ComplaintRef == "" || t.Direction != delivery.Return {
			continue
		}
		c, _, err := rentalspg.LoadComplaint(ctx, q, rentals.ComplaintID(t.ComplaintRef), false)
		if err != nil {
			return err
		}
		out := false
		for _, a := range c.Assets {
			if it, err := b.Item(a); err == nil && it.ReturnedAt == nil && !it.Resolved() {
				out = true
			}
		}
		if out {
			continue
		}
		from := t.Status
		if err := t.RequestCancel(actor, "items already returned"); errors.Is(err, delivery.ErrInvalidTransition) {
			continue
		} else if err != nil {
			return err
		}
		if t.ProviderShipmentCode == "" {
			if err := t.ConfirmCancelled(); err != nil {
				return err
			}
		}
		if err := s.saveTask(ctx, q, t, st.Version, "delivery.cancel_requested", from, actor, "complaint items already returned", now); err != nil {
			return err
		}
	}
	return nil
}
