package rentalsapp

import (
	"context"
	"errors"
	"fmt"
	"slices"

	"github.com/jackc/pgx/v5"

	"webee_rentor/internal/audit"
	"webee_rentor/internal/audit/auditpg"
	"webee_rentor/internal/businesstime"
	"webee_rentor/internal/catalog"
	"webee_rentor/internal/catalog/catalogpg"
	"webee_rentor/internal/delivery"
	"webee_rentor/internal/domainerr"
	"webee_rentor/internal/identity"
	"webee_rentor/internal/identity/identitypg"
	"webee_rentor/internal/inventory"
	"webee_rentor/internal/inventory/inventorypg"
	"webee_rentor/internal/platform/ids"
	"webee_rentor/internal/platform/postgres"
	"webee_rentor/internal/promotions"
	"webee_rentor/internal/promotions/promotionspg"
	"webee_rentor/internal/rentals"
	"webee_rentor/internal/rentals/rentalspg"
)

// LineInput is what the customer picked for one line. Prices and deposits
// always come from the catalog, never from the client.
type LineInput struct {
	Kind       catalog.OfferingKind
	OfferingID string
	// VariantID is the size/colour of an ITEM line.
	VariantID catalog.VariantID
	// Selections maps bundle component keys to variants; components with a
	// single option may be omitted.
	Selections map[string]catalog.VariantID
	Quantity   int
}

// PlaceInput is a booking request. The customer is the authenticated
// principal; it is never taken from input.
type PlaceInput struct {
	// RequestKey makes client retries safe: the same customer and key always
	// return the booking created first.
	RequestKey string
	PackageID  catalog.PackageID
	PickupDate businesstime.Date
	SlotID     string
	Outbound   rentals.LegMode
	Return     rentals.LegMode
	Lines      []LineInput
	// CouponCode is what the customer typed; the campaign comes from storage.
	CouponCode string
	// Address is required when a leg is by courier.
	Address *AddressInput
	// AcceptedTerms is the version of the rental terms the customer ticked;
	// required once terms are published (decision D50).
	AcceptedTerms string
}

// AddressInput is the courier address the customer typed. The ward must be
// served by the active delivery area; its zone gives the province and fees.
type AddressInput struct {
	RecipientName string
	Phone         string
	Line          string
	WardCode      string
}

// placement is a priced and checked request, with the courier address and
// the delivery area it was resolved against when a leg is by courier.
type placement struct {
	req     rentals.PlaceRequest
	address *delivery.Address
	area    *delivery.ServiceArea
}

// courierAddress resolves the customer's address against the active area.
// Without an area courier legs are not offered (decision D43); outside it they
// are refused, with no manual exception (decision D42).
func courierAddress(area *delivery.ServiceArea, in *AddressInput) (delivery.Zone, delivery.Address, error) {
	if area == nil {
		return delivery.Zone{}, delivery.Address{}, rentals.ErrDeliveryNotOffered
	}
	if in == nil {
		return delivery.Zone{}, delivery.Address{}, domainerr.Invalid("address", "required for delivery or courier pickup")
	}
	zone, ok := area.ZoneOfWard(in.WardCode)
	if !ok {
		return delivery.Zone{}, delivery.Address{}, delivery.ErrOutOfServiceArea
	}
	a := delivery.Address{RecipientName: in.RecipientName, Phone: in.Phone, Line: in.Line, WardCode: in.WardCode, ProvinceCode: zone.ProvinceCode}
	z, err := area.Resolve(a)
	return z, a, err
}

// PlaceBooking creates a booking with its snapshot and allocates every
// component in one transaction. If any component is short nothing is
// written and the error matches inventory.ErrInsufficientInventory.
func (s *Service) PlaceBooking(ctx context.Context, p identity.Principal, in PlaceInput) (*rentals.Booking, error) {
	if err := rentals.AuthorizeCreate(p); err != nil {
		return nil, err
	}
	return s.place(ctx, p, p.UserID, in, false)
}

// PlaceBookingFor places a booking for a customer at the counter (T09,
// decision D54). Staff with booking.create_any act; the booking belongs to
// the chosen customer, an active customer account, whose unpaid-hold limit
// (D35) and coupon uses count. Every placement rule applies, except that the
// minimum lead time is waived and the counter slot under way may be booked.
// An audit event records who placed it for whom; the shop gets no email
// about a booking its own staff made.
func (s *Service) PlaceBookingFor(ctx context.Context, p identity.Principal, customer identity.UserID, in PlaceInput) (*rentals.Booking, error) {
	if err := p.Require(identity.PermBookingCreateAny); err != nil {
		return nil, err
	}
	return s.place(ctx, p, customer, in, true)
}

// ErrNotACustomer refuses a booking for an account that is not an active
// customer.
var ErrNotACustomer = domainerr.New(domainerr.KindInvalid, "rentals.not_a_customer", "bookings are placed for active customer accounts only")

// activeCustomer checks that id is an active customer account.
func activeCustomer(ctx context.Context, q postgres.Querier, id identity.UserID) error {
	u, err := identitypg.LoadUser(ctx, q, id, false)
	if errors.Is(err, postgres.ErrNotFound) {
		return ErrNotACustomer
	}
	if err != nil {
		return err
	}
	if u.Status != identity.UserActive || !slices.Contains(u.Roles, identity.RoleCustomer) {
		return ErrNotACustomer
	}
	return nil
}

// place runs one placement for customer, with p acting. counter marks a
// booking staff place at the counter.
func (s *Service) place(ctx context.Context, p identity.Principal, customer identity.UserID, in PlaceInput, counter bool) (*rentals.Booking, error) {
	var out *rentals.Booking
	err := postgres.InTx(ctx, s.pool, func(tx pgx.Tx) error {
		if counter {
			if err := activeCustomer(ctx, tx, customer); err != nil {
				return err
			}
		}
		// Taken first, so a concurrent retry with the same key finds the booking
		// committed before it instead of failing on the stock or the coupon use
		// that booking took. Customers are locked before campaigns and assets.
		if err := rentalspg.LockCustomerHolds(ctx, tx, customer); err != nil {
			return err
		}
		if in.RequestKey != "" {
			id, ok, err := rentalspg.BookingIDByRequestKey(ctx, tx, string(customer), in.RequestKey)
			if err != nil {
				return err
			}
			if ok {
				out, _, err = rentalspg.LoadBooking(ctx, tx, id, false)
				return err
			}
		}
		now := s.now().UTC()
		checked, err := s.placeRequest(ctx, tx, customer, p.Actor(), in, true, counter)
		if err != nil {
			return err
		}
		req := checked.req
		req.Now = now
		if req.UnpaidHolds, err = rentalspg.UnpaidHolds(ctx, tx, customer, now); err != nil {
			return err
		}
		pl, err := rentals.PlaceBooking(req)
		if err != nil {
			return err
		}
		terms, err := activeTerms(ctx, tx)
		if err != nil {
			return err
		}
		if err := pl.Booking.AcceptTerms(terms.Version, in.AcceptedTerms, now); err != nil {
			return err
		}
		if _, err := rentalspg.SaveBooking(ctx, tx, pl.Booking, 0, in.RequestKey, now); err != nil {
			return err
		}
		allocs, err := s.materialise(pl.Allocations, now)
		if err != nil {
			return err
		}
		if err := inventorypg.InsertAllocations(ctx, tx, allocs); err != nil {
			return err
		}
		if err := s.openLedger(ctx, tx, pl.Booking, p.Actor(), now); err != nil {
			return err
		}
		if err := s.createDeliveryTasks(ctx, tx, checked, pl.Booking, now); err != nil {
			return err
		}
		used, err := promotions.Redeem(func(promotions.CampaignID) promotions.RedemptionID { return promotions.RedemptionID(s.newID()) },
			pl.Booking.Discounts, string(pl.Booking.ID), customer, now)
		if err != nil {
			return err
		}
		if err := promotionspg.InsertRedemptions(ctx, tx, used); err != nil {
			return err
		}
		if err := s.record(ctx, tx, pl.Transition); err != nil {
			return err
		}
		out = pl.Booking
		b := pl.Booking
		if counter {
			if err := auditpg.Append(ctx, tx, audit.Event{
				ID: s.newID(), OccurredAt: now, Actor: p.Actor(), Action: "booking.created_on_behalf", ResourceType: "booking",
				ResourceID: string(b.ID), Result: audit.ResultSuccess,
				References: map[string]string{"customer_id": string(customer), "booking_code": b.Code, "accepted_terms": b.TermsVersion},
			}); err != nil {
				return err
			}
		}
		if b.Status != rentals.StatusPendingConfirmation {
			return nil
		}
		// The customer and the shop both hear of a held booking (T11): with
		// manual bank transfers the shop has to record the payment before
		// the hold ends, whether or not staff confirm. A booking the shop's
		// own staff placed at the counter needs no email to the shop (D54).
		mode, due := b.Policy.Confirmation.Mode, b.PaymentTerms().DueToConfirm
		return s.notifyWith(func(n Notifier) error {
			if err := n.BookingPlaced(ctx, tx, b.CustomerID, b.Code, mode, due, b.HoldExpiresAt); err != nil || counter {
				return err
			}
			return n.ShopNewBooking(ctx, tx, b.Code, mode, due, b.HoldExpiresAt)
		})
	})
	if err != nil {
		return nil, fmt.Errorf("place booking: %w", err)
	}
	return out, nil
}

// placeRequest prices the lines from the current catalog for customer,
// resolves the schedule and reads inventory, locking it when lock is set.
// counter applies the rules of a booking staff place at the counter.
func (s *Service) placeRequest(ctx context.Context, q postgres.Querier, customer identity.UserID, actor identity.Actor, in PlaceInput, lock, counter bool) (placement, error) {
	cfg, err := s.config(ctx, q)
	if err != nil {
		return placement{}, err
	}
	fulfillment := rentals.FulfillmentRequest{Outbound: in.Outbound, Return: in.Return}
	var out placement
	if in.Outbound == rentals.LegCourier || in.Return == rentals.LegCourier {
		zone, address, err := courierAddress(cfg.area, in.Address)
		if err != nil {
			return placement{}, err
		}
		fulfillment.Zone, fulfillment.AreaVersion = &zone, cfg.area.Version
		out.address, out.area = &address, cfg.area
	}
	pkg, err := catalogpg.Package(ctx, q, in.PackageID)
	if err != nil {
		return placement{}, err
	}
	lines, err := quoteLines(ctx, q, pkg, in.Lines)
	if err != nil {
		return placement{}, err
	}
	schedule, err := cfg.calendar.ResolveFulfillment(in.PickupDate, in.Outbound, in.SlotID, pkg.Duration, in.Return)
	if err != nil {
		return placement{}, err
	}
	// Campaigns are locked before assets, the same order everywhere.
	pricing, err := s.price(ctx, q, customer, in.CouponCode, lines, lock)
	if err != nil {
		return placement{}, err
	}
	var variants []catalog.VariantID
	for _, l := range lines {
		for _, c := range l.Quote.Components {
			variants = append(variants, c.VariantID)
		}
	}
	var view rentals.InventoryView
	if lock {
		view, err = lockInventory(ctx, q, variants, cfg.allocation)
	} else {
		view, err = readInventory(ctx, q, variants, cfg.allocation)
	}
	if err != nil {
		return placement{}, err
	}
	out.req = rentals.PlaceRequest{
		BookingID: rentals.BookingID(s.newID()), Code: ids.Code("BK", 8), CustomerID: customer, Actor: actor,
		Schedule: schedule, Calendar: cfg.calendar, Lines: lines, Fulfillment: fulfillment,
		Pricing: pricing, Policy: cfg.policy, Inventory: view, AtCounter: counter,
	}
	return out, nil
}

// price applies the store's campaigns and the coupon to the lines. No campaign
// and no coupon means no pricing result, as with a booking without discounts.
func (s *Service) price(ctx context.Context, q postgres.Querier, customer identity.UserID, coupon string, lines []rentals.LineRequest, lock bool) (*promotions.Result, error) {
	code := promotions.NormalizeCode(coupon)
	campaigns, err := promotionspg.ForPricing(ctx, q, code, lock)
	if err != nil {
		return nil, err
	}
	if len(campaigns) == 0 && code == "" {
		return nil, nil
	}
	req := promotions.Request{Currency: lines[0].Quote.RentAmount.Currency(), Customer: promotions.Customer{ID: customer}, CouponCode: code, Now: s.now().UTC()}
	for i := range campaigns {
		if campaigns[i].Type == promotions.TypeCoupon {
			req.Coupon = &campaigns[i]
		} else {
			req.Automatic = append(req.Automatic, campaigns[i])
		}
	}
	for _, l := range lines {
		req.Lines = append(req.Lines, promotions.Line{ID: string(l.ID), Kind: l.Quote.Kind, OfferingID: l.Quote.OfferingID, Subtotal: l.Quote.RentAmount})
	}
	if req.Usage, err = promotionspg.Usage(ctx, q, customer); err != nil {
		return nil, err
	}
	// The member rule counts completed bookings, read here, never sent by
	// the client (D60). A guest's quote has no customer and gets none.
	if customer != "" && slices.ContainsFunc(req.Automatic, func(c promotions.Campaign) bool { return c.Type == promotions.TypeMember }) {
		if req.Customer.CompletedBookings, err = rentalspg.CompletedBookings(ctx, q, customer); err != nil {
			return nil, err
		}
	}
	res, err := promotions.Price(req)
	if err != nil {
		return nil, err
	}
	return &res, nil
}

func readInventory(ctx context.Context, q postgres.Querier, variants []catalog.VariantID, policy inventory.AllocationPolicy) (rentals.InventoryView, error) {
	assets, err := inventorypg.Assets(ctx, q, variants)
	if err != nil {
		return rentals.InventoryView{}, err
	}
	allocs, err := inventorypg.ActiveAllocationsOn(ctx, q, assetIDs(assets))
	if err != nil {
		return rentals.InventoryView{}, err
	}
	return rentals.InventoryView{Assets: assets, Allocations: allocs, Policy: policy}, nil
}

// maxLinesQuoted bounds catalog reads before the policy limit is applied.
const maxLinesQuoted = 50

// quoteLines prices the customer's lines; line IDs are L1, L2, ...
func quoteLines(ctx context.Context, q postgres.Querier, pkg catalog.RentalPackage, in []LineInput) ([]rentals.LineRequest, error) {
	if len(in) == 0 || len(in) > maxLinesQuoted {
		return nil, domainerr.Invalid("lines", fmt.Sprintf("between 1 and %d lines are required", maxLinesQuoted))
	}
	bundles := map[catalog.BundleID]catalog.Bundle{}
	var itemIDs []catalog.ItemID
	for _, l := range in {
		switch l.Kind {
		case catalog.KindItem:
			itemIDs = append(itemIDs, catalog.ItemID(l.OfferingID))
		case catalog.KindBundle:
			id := catalog.BundleID(l.OfferingID)
			if _, ok := bundles[id]; ok {
				continue
			}
			b, err := catalogpg.Bundle(ctx, q, id)
			if err != nil {
				return nil, err
			}
			bundles[id] = b
			for _, c := range b.Components {
				itemIDs = append(itemIDs, c.ItemID)
			}
		default:
			return nil, domainerr.Invalid("lines.kind", "must be ITEM or BUNDLE")
		}
	}
	items, err := catalogpg.Items(ctx, q, itemIDs)
	if err != nil {
		return nil, err
	}
	out := make([]rentals.LineRequest, 0, len(in))
	for i, l := range in {
		var quote catalog.LineQuote
		if l.Kind == catalog.KindItem {
			quote, err = catalog.QuoteItem(items[catalog.ItemID(l.OfferingID)], l.VariantID, pkg, l.Quantity)
		} else {
			quote, err = catalog.QuoteBundle(bundles[catalog.BundleID(l.OfferingID)], items, l.Selections, pkg, l.Quantity)
		}
		if err != nil {
			return nil, fmt.Errorf("line %d: %w", i+1, err)
		}
		out = append(out, rentals.LineRequest{ID: rentals.LineID(fmt.Sprintf("L%d", i+1)), Quote: quote})
	}
	return out, nil
}

// Availability is a reference answer for the booking form. It is not a
// reservation: PlaceBooking checks again under lock.
type Availability struct {
	Available bool
	Shortages []inventory.Shortage
	Schedule  rentals.Schedule
}

// CheckAvailability runs the placement rules on a consistent read-only
// snapshot without locking or writing anything.
func (s *Service) CheckAvailability(ctx context.Context, in PlaceInput) (Availability, error) {
	var out Availability
	in.CouponCode = "" // stock does not depend on a discount
	err := pgx.BeginTxFunc(ctx, s.pool, pgx.TxOptions{IsoLevel: pgx.RepeatableRead, AccessMode: pgx.ReadOnly}, func(tx pgx.Tx) error {
		checked, err := s.placeRequest(ctx, tx, "availability-check", jobActor, in, false, false)
		if err != nil {
			return err
		}
		req := checked.req
		req.Actor, req.Now = jobActor, s.now().UTC()
		out.Schedule = req.Schedule
		_, err = rentals.PlaceBooking(req)
		var short *inventory.ShortageError
		switch {
		case errors.As(err, &short):
			out.Shortages = short.Shortages
		case err != nil:
			return err
		default:
			out.Available = true
		}
		return nil
	})
	if err != nil {
		return Availability{}, fmt.Errorf("check availability: %w", err)
	}
	return out, nil
}

// QuoteResult is what a request would cost, with nothing reserved.
type QuoteResult struct {
	Booking  *rentals.Booking
	Variants map[catalog.VariantID]catalogpg.VariantInfo
}

// Quote prices a request exactly as PlaceBooking would, on a consistent
// read-only snapshot. Guests may quote, so the coupon's per-customer limit is
// only enforced when placing.
func (s *Service) Quote(ctx context.Context, in PlaceInput) (QuoteResult, error) {
	return s.quote(ctx, "quote", in, false)
}

// QuoteFor prices a request for a signed-in customer exactly as placing it
// would: their coupon uses and their completed bookings for a member
// discount (decision D60). Anyone who cannot book for themselves gets the
// guest quote.
func (s *Service) QuoteFor(ctx context.Context, p identity.Principal, in PlaceInput) (QuoteResult, error) {
	if p.UserID == "" || !p.Can(identity.PermBookingCreateOwn) {
		return s.Quote(ctx, in)
	}
	return s.quote(ctx, p.UserID, in, false)
}

// QuoteAtCounter prices a booking staff would place for customer at the
// counter (decision D54), with the counter's schedule rules and the
// customer's coupon uses.
func (s *Service) QuoteAtCounter(ctx context.Context, p identity.Principal, customer identity.UserID, in PlaceInput) (QuoteResult, error) {
	if err := p.Require(identity.PermBookingCreateAny); err != nil {
		return QuoteResult{}, err
	}
	return s.quote(ctx, customer, in, true)
}

func (s *Service) quote(ctx context.Context, customer identity.UserID, in PlaceInput, counter bool) (QuoteResult, error) {
	var out QuoteResult
	err := pgx.BeginTxFunc(ctx, s.pool, pgx.TxOptions{IsoLevel: pgx.RepeatableRead, AccessMode: pgx.ReadOnly}, func(tx pgx.Tx) error {
		checked, err := s.placeRequest(ctx, tx, customer, jobActor, in, false, counter)
		if err != nil {
			return err
		}
		req := checked.req
		req.Actor, req.Now = jobActor, s.now().UTC()
		if out.Booking, err = rentals.Quote(req); err != nil {
			return err
		}
		var variants []catalog.VariantID
		for _, l := range out.Booking.Lines {
			for _, c := range l.Components {
				variants = append(variants, c.VariantID)
			}
		}
		out.Variants, err = catalogpg.Variants(ctx, tx, variants)
		return err
	})
	if err != nil {
		return QuoteResult{}, fmt.Errorf("quote: %w", err)
	}
	return out, nil
}
