package rentalsapp

import (
	"context"
	"fmt"
	"slices"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"

	"webee_rentor/internal/delivery"
	"webee_rentor/internal/delivery/deliverypg"
	"webee_rentor/internal/domainerr"
	"webee_rentor/internal/identity"
	"webee_rentor/internal/inventory"
	"webee_rentor/internal/inventory/inventorypg"
	"webee_rentor/internal/money"
	"webee_rentor/internal/platform/postgres"
	"webee_rentor/internal/rentals"
	"webee_rentor/internal/rentals/rentalspg"
)

// Carrier loss and damage per item, final freight and return pickups to book
// (T05, decision D48). Delivery stays manual (D43, D44): staff record what the
// carrier's app shows.

// CarrierItemsInput names items of one shipment the carrier lost or damaged.
type CarrierItemsInput struct {
	// Outcome is delivery.StatusLost or delivery.StatusDamaged.
	Outcome delivery.Status
	Assets  []inventory.AssetID
	Reason  string
}

// RecordCarrierItems records items the carrier lost or damaged. A lost item
// is never charged to the customer: it is resolved on the booking, the asset
// becomes MISSING and its allocation closes, all in one transaction; when
// every item the shipment carried is lost the shipment is LOST too. A damaged
// item is flagged, so damage fees on it need evidence the customer caused it.
// The other items of the parcel are untouched.
func (s *Service) RecordCarrierItems(ctx context.Context, p identity.Principal, id delivery.TaskID, in CarrierItemsInput) (*delivery.Task, error) {
	action := "delivery.items_damaged"
	if in.Outcome == delivery.StatusLost {
		action = "delivery.items_lost"
	}
	reason := strings.TrimSpace(in.Reason)
	return s.withTask(ctx, p, id, action, reason, func(tx pgx.Tx, b *rentals.Booking, t *delivery.Task, now time.Time) ([]rentals.Transition, *delivery.Task, error) {
		if len(in.Assets) == 0 {
			return nil, nil, domainerr.Invalid("asset_ids", "required")
		}
		carried, err := carriedBy(ctx, tx, b, t)
		if err != nil {
			return nil, nil, err
		}
		for i, a := range in.Assets {
			if slices.Contains(in.Assets[:i], a) {
				return nil, nil, domainerr.Invalid("asset_ids", "each item once")
			}
			if !slices.Contains(carried, a) {
				return nil, nil, fmt.Errorf("asset %s was not in shipment %s: %w", a, t.ID, rentals.ErrAssetMismatch)
			}
		}
		var ts []rentals.Transition
		switch in.Outcome {
		case delivery.StatusDamaged:
			for _, a := range in.Assets {
				tr, err := b.RecordCarrierDamage(p.Actor(), a, now)
				if err != nil {
					return nil, nil, err
				}
				ts = append(ts, tr)
			}
			return ts, nil, nil
		case delivery.StatusLost:
		default:
			return nil, nil, domainerr.Invalid("outcome", "LOST or DAMAGED")
		}
		for _, a := range in.Assets {
			tr, err := b.RecordLostInTransit(p.Actor(), a, reason, now)
			if err != nil {
				return nil, nil, err
			}
			ts = append(ts, tr)
		}
		// Delivery tasks are locked (withTask) before assets.
		assets, err := inventorypg.LockAssets(ctx, tx, in.Assets)
		if err != nil {
			return nil, nil, err
		}
		allocs, err := inventorypg.AllocationsOfBooking(ctx, tx, string(b.ID), true)
		if err != nil {
			return nil, nil, err
		}
		for i := range assets {
			c, err := assets[i].ReportMissing(p.Actor(), now, "lost by carrier: "+reason)
			if err != nil {
				return nil, nil, err
			}
			if err := s.recordAsset(ctx, tx, assets[i], c, b.ID); err != nil {
				return nil, nil, err
			}
			j := slices.IndexFunc(allocs, func(al inventory.Allocation) bool { return al.AssetID == assets[i].ID && al.InUse() })
			if j < 0 {
				return nil, nil, fmt.Errorf("asset %s has no allocation in use: %w", assets[i].ID, rentals.ErrAssetMismatch)
			}
			if err := allocs[j].Close(now, assets[i]); err != nil {
				return nil, nil, err
			}
			if err := inventorypg.UpdateAllocation(ctx, tx, allocs[j]); err != nil {
				return nil, nil, err
			}
		}
		if allLost(b, carried) {
			if _, err := t.ManualEvent(p, delivery.StatusLost, reasonOr(reason, "lost by carrier"), "", now); err != nil {
				return nil, nil, err
			}
		}
		return ts, nil, nil
	})
}

// carriedBy lists the items a shipment carries or carried: the booking's
// outbound leg its original items, its return leg what the customer handed
// over, a complaint collection the complaint's items, a replacement the
// items sent in their place.
func carriedBy(ctx context.Context, q postgres.Querier, b *rentals.Booking, t *delivery.Task) ([]inventory.AssetID, error) {
	var out []inventory.AssetID
	if t.ComplaintRef != "" {
		c, _, err := rentalspg.LoadComplaint(ctx, q, rentals.ComplaintID(t.ComplaintRef), false)
		if err != nil {
			return nil, err
		}
		if t.Direction == delivery.Return {
			return c.Assets, nil
		}
		for _, it := range b.Items {
			if slices.Contains(c.Assets, it.ReplacementFor) {
				out = append(out, it.AssetID)
			}
		}
		return out, nil
	}
	for _, it := range b.Items {
		switch {
		case t.Direction == delivery.Outbound && it.ReplacementFor == "":
			out = append(out, it.AssetID)
		case t.Direction == delivery.Return && it.ReturnedAt != nil:
			out = append(out, it.AssetID)
		}
	}
	return out, nil
}

// allLost reports whether every item a shipment carried is lost.
func allLost(b *rentals.Booking, carried []inventory.AssetID) bool {
	for _, a := range carried {
		if it, err := b.Item(a); err != nil || it.LostConfirmedAt == nil {
			return false
		}
	}
	return len(carried) > 0
}

// RecordFinalFee stores what the carrier finally charged for a shipment and
// reconciles it with the estimate under the area's tolerance (D48). What the
// customer paid never changes. Recording again replaces the amount; the
// audit log keeps every value.
func (s *Service) RecordFinalFee(ctx context.Context, p identity.Principal, id delivery.TaskID, final money.Money) (*delivery.Task, error) {
	return s.withTask(ctx, p, id, "delivery.final_fee_recorded", "final fee "+final.String(), func(tx pgx.Tx, _ *rentals.Booking, t *delivery.Task, _ time.Time) ([]rentals.Transition, *delivery.Task, error) {
		if t.ProviderShipmentCode == "" || t.ProviderShipmentCode == "manual" {
			return nil, nil, fmt.Errorf("task %s has no carrier shipment: %w", t.ID, delivery.ErrInvalidTransition)
		}
		cfg, err := s.config(ctx, tx)
		if err != nil {
			return nil, nil, err
		}
		tolerance := money.Zero(final.Currency())
		if cfg.area != nil && cfg.area.FeeTolerance.Currency().Valid() {
			tolerance = cfg.area.FeeTolerance
		}
		_, err = t.RecordFinalFee(final, tolerance)
		return nil, nil, err
	})
}

// FreightRow is one shipment with a final carrier fee, for reconciliation.
type FreightRow struct {
	Task        *delivery.Task
	BookingCode string
	delivery.FeeReconciliation
	// StoreCost is what the store bears: the final fee less what the
	// customer paid for the leg (negative when the customer paid more).
	StoreCost money.Money
}

// maxFreightRows bounds one freight report.
const maxFreightRows = 500

// Freight is the freight report: the rows and their totals.
type Freight struct {
	Rows []FreightRow
	// Flagged counts rows outside the tolerance; StoreCost sums what the
	// store bore over all rows.
	Flagged   int
	StoreCost money.Money
}

// FreightReport lists shipments whose window starts in [from, to) and that
// have a final carrier fee, reconciled with the current tolerance (D48).
func (s *Service) FreightReport(ctx context.Context, p identity.Principal, from, to time.Time) (Freight, error) {
	if err := p.Require(identity.PermPaymentReconcile); err != nil {
		return Freight{}, err
	}
	rows, err := s.freightRows(ctx, from, to)
	if err != nil {
		return Freight{}, err
	}
	f := Freight{Rows: rows, StoreCost: money.Zero(money.VND)}
	for _, r := range rows {
		if !r.WithinTolerance {
			f.Flagged++
		}
		if f.StoreCost, err = f.StoreCost.Add(r.StoreCost); err != nil {
			return Freight{}, err
		}
	}
	return f, nil
}

func (s *Service) freightRows(ctx context.Context, from, to time.Time) ([]FreightRow, error) {
	stored, err := deliverypg.TasksWithFinalFee(ctx, s.pool, from, to, maxFreightRows)
	if err != nil {
		return nil, err
	}
	cfg, err := s.config(ctx, s.pool)
	if err != nil {
		return nil, err
	}
	out := make([]FreightRow, 0, len(stored))
	for _, st := range stored {
		t := st.Task
		tolerance := money.Zero(t.CustomerFee.Currency())
		if cfg.area != nil && cfg.area.FeeTolerance.Currency() == tolerance.Currency() {
			tolerance = cfg.area.FeeTolerance
		}
		c := *t // RecordFinalFee only reconciles here; the copy is not saved
		rec, err := c.RecordFinalFee(*t.CarrierFeeFinal, tolerance)
		if err != nil {
			return nil, err
		}
		cost, err := t.CarrierFeeFinal.Sub(t.CustomerFee)
		if err != nil {
			return nil, err
		}
		out = append(out, FreightRow{Task: t, BookingCode: st.BookingCode, FeeReconciliation: rec, StoreCost: cost})
	}
	return out, nil
}

// returnLead is how long before a pickup's window ends it should be booked
// with the carrier; zero without a courier area.
func (s *Service) returnLead(ctx context.Context) (time.Duration, error) {
	cfg, err := s.config(ctx, s.pool)
	if err != nil || cfg.area == nil {
		return 0, err
	}
	return cfg.area.ReturnShipmentLead, nil
}

// ReturnsToBook counts pickups due to be booked with the carrier now (T05).
func (s *Service) ReturnsToBook(ctx context.Context, p identity.Principal) (int, error) {
	if err := p.Require(identity.PermDeliveryReadAll); err != nil {
		return 0, err
	}
	lead, err := s.returnLead(ctx)
	if err != nil {
		return 0, err
	}
	by := s.now().UTC().Add(lead)
	_, total, err := deliverypg.ListTasks(ctx, s.pool, deliverypg.Filter{ToBookBy: &by, Limit: 1})
	return total, err
}
