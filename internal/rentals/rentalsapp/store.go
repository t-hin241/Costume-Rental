package rentalsapp

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"

	"webee_rentor/internal/audit"
	"webee_rentor/internal/audit/auditpg"
	"webee_rentor/internal/businesstime"
	"webee_rentor/internal/delivery"
	"webee_rentor/internal/domainerr"
	"webee_rentor/internal/identity"
	"webee_rentor/internal/identity/identitypg"
	"webee_rentor/internal/platform/postgres"
	"webee_rentor/internal/rentals"
	"webee_rentor/internal/rentals/rentalspg"
)

// CalendarDay is one business day as offered to customers.
type CalendarDay struct {
	Date   businesstime.Date
	Open   bool
	Reason string
	Slots  []rentals.Slot
}

// Calendar is the bookable days of a period.
type Calendar struct {
	MinDate businesstime.Date
	MaxDate businesstime.Date
	Days    []CalendarDay
}

// maxCalendarDays bounds one calendar read.
const maxCalendarDays = 62

// Calendar lists which days and slots can be booked now in [from, to]. Days
// outside the booking horizon are closed, so clients need no policy of their own.
// With a courier outbound the slots are the delivery windows, and none are
// offered while no delivery area is loaded (decision D43).
func (s *Service) Calendar(ctx context.Context, from, to businesstime.Date, outbound rentals.LegMode) (Calendar, error) {
	return s.calendar(ctx, from, to, outbound, false)
}

// CounterCalendar is Calendar for staff placing a booking at the counter
// (decision D54): no minimum lead time, and today's counter slot under way
// is still offered until it ends.
func (s *Service) CounterCalendar(ctx context.Context, p identity.Principal, from, to businesstime.Date, outbound rentals.LegMode) (Calendar, error) {
	if err := p.Require(identity.PermBookingCreateAny); err != nil {
		return Calendar{}, err
	}
	return s.calendar(ctx, from, to, outbound, true)
}

func (s *Service) calendar(ctx context.Context, from, to businesstime.Date, outbound rentals.LegMode, counter bool) (Calendar, error) {
	cfg, err := s.config(ctx, s.pool)
	if err != nil {
		return Calendar{}, err
	}
	cfg.courier = outbound == rentals.LegCourier
	reasons, err := rentalspg.ClosureReasons(ctx, s.pool)
	if err != nil {
		return Calendar{}, err
	}
	now := s.now().UTC()
	earliest, latest := now.Add(cfg.policy.MinLeadTime), now.Add(cfg.policy.MaxAdvance)
	if counter {
		earliest, cfg.counterNow = now, &now
	}
	out := Calendar{MinDate: businesstime.DateOf(earliest, s.loc), MaxDate: businesstime.DateOf(latest, s.loc)}
	// The first day that can really be booked, so clients open on it rather
	// than on a day that has no slot left.
	for d := businesstime.At(out.MinDate, businesstime.TimeOfDay{}, s.loc); !d.After(latest); d = d.AddDate(0, 0, 1) {
		date := businesstime.DateOf(d, s.loc)
		if len(s.bookableSlots(cfg, date, earliest, latest)) > 0 {
			out.MinDate = date
			break
		}
	}
	start := businesstime.At(from, businesstime.TimeOfDay{}, s.loc)
	end := businesstime.At(to, businesstime.TimeOfDay{}, s.loc)
	if end.Before(start) {
		return Calendar{}, domainerr.Invalid("to", "must not be before from")
	}
	for d, n := start, 0; !d.After(end); d, n = d.AddDate(0, 0, 1), n+1 {
		if n >= maxCalendarDays {
			return Calendar{}, domainerr.Invalid("to", fmt.Sprintf("at most %d days at a time", maxCalendarDays))
		}
		date := businesstime.DateOf(d, s.loc)
		day := CalendarDay{Date: date}
		open, _ := cfg.calendar.Day(date)
		switch {
		case !open && reasons[date.String()] != "":
			day.Reason = reasons[date.String()]
		case !open && reasons[date.MonthDay().String()] != "":
			day.Reason = reasons[date.MonthDay().String()]
		case !open:
			day.Reason = "Cửa hàng nghỉ"
		}
		day.Slots = s.bookableSlots(cfg, date, earliest, latest)
		day.Open = len(day.Slots) > 0
		if open && !day.Open {
			day.Reason = "Ngoài thời gian được đặt"
		}
		out.Days = append(out.Days, day)
	}
	return out, nil
}

// bookableSlots keeps the slots of a day whose rental starts inside the
// booking horizon: a counter slot at its start, a delivery window at its end.
func (s *Service) bookableSlots(cfg config, date businesstime.Date, earliest, latest time.Time) []rentals.Slot {
	_, slots := cfg.calendar.Day(date)
	if cfg.courier {
		if cfg.area == nil {
			return nil
		}
		slots = cfg.calendar.DeliveryWindows(date)
	}
	var out []rentals.Slot
	for _, sl := range slots {
		start := sl.Start
		if cfg.courier {
			start = sl.End
		}
		at := businesstime.At(date, start, s.loc)
		// At the counter, a counter slot is offered until it ends (D54).
		underWay := cfg.counterNow != nil && !cfg.courier && cfg.counterNow.Before(businesstime.At(date, sl.End, s.loc))
		if (underWay || !at.Before(earliest)) && !at.After(latest) {
			out = append(out, sl)
		}
	}
	return out
}

// Fulfillment is what checkout may offer: the counter always, courier legs
// with their zones once a delivery area is loaded (decision D43).
type Fulfillment struct {
	Courier bool
	Zones   []delivery.Zone
}

// FulfillmentOptions reads the active delivery area. Only active zones are
// listed.
func (s *Service) FulfillmentOptions(ctx context.Context) (Fulfillment, error) {
	cfg, err := s.config(ctx, s.pool)
	if err != nil {
		return Fulfillment{}, err
	}
	var out Fulfillment
	if cfg.area == nil {
		return out, nil
	}
	for _, z := range cfg.area.Zones {
		if z.Active && len(z.Wards) > 0 {
			out.Zones = append(out.Zones, z)
		}
	}
	out.Courier = len(out.Zones) > 0
	return out, nil
}

// ActivePolicy reads the rules in force for new bookings.
func (s *Service) ActivePolicy(ctx context.Context) (rentals.Policy, error) {
	var policy rentals.Policy
	if _, err := postgres.ActiveDocument(ctx, s.pool, postgres.DocRentalPolicy, &policy); err != nil {
		return rentals.Policy{}, err
	}
	return policy, nil
}

// PolicyVersion is the active policy with who published it.
type PolicyVersion struct {
	Policy      rentals.Policy
	PublishedAt time.Time
	PublishedBy string
}

// PolicyForEdit reads the active policy for someone who may change it.
func (s *Service) PolicyForEdit(ctx context.Context, p identity.Principal) (PolicyVersion, error) {
	if err := p.Require(identity.PermPolicyManage); err != nil {
		return PolicyVersion{}, err
	}
	policy, err := s.ActivePolicy(ctx)
	if err != nil {
		return PolicyVersion{}, err
	}
	out := PolicyVersion{Policy: policy}
	var by identity.Actor
	err = s.pool.QueryRow(ctx, `SELECT created_at, created_by_kind, created_by_id FROM policy_documents WHERE kind = $1 AND active`,
		postgres.DocRentalPolicy).Scan(&out.PublishedAt, &by.Kind, &by.ID)
	if err != nil {
		return PolicyVersion{}, postgres.NotFound(err, "active rental policy")
	}
	out.PublishedAt, out.PublishedBy = out.PublishedAt.UTC(), by.ID
	if by.IsUser() {
		people, err := identitypg.Contacts(ctx, s.pool, []identity.UserID{identity.UserID(by.ID)})
		if err != nil {
			return PolicyVersion{}, err
		}
		out.PublishedBy = people[identity.UserID(by.ID)].Label()
	}
	return out, nil
}

// PublishPolicy stores a new immutable version and makes it active. Bookings
// already made keep the snapshot they were sold with.
func (s *Service) PublishPolicy(ctx context.Context, p identity.Principal, policy rentals.Policy, reason string) error {
	if err := p.Require(identity.PermPolicyManage); err != nil {
		return err
	}
	if err := policy.Validate(); err != nil {
		return err
	}
	if reason == "" {
		return domainerr.Invalid("reason", "required")
	}
	return postgres.InTx(ctx, s.pool, func(tx pgx.Tx) error {
		now := s.now().UTC()
		if err := postgres.SaveDocument(ctx, tx, postgres.DocRentalPolicy, policy.Version, policy, p.Actor(), now, true); err != nil {
			return err
		}
		return auditpg.Append(ctx, tx, audit.Event{
			ID: s.newID(), OccurredAt: now, Actor: p.Actor(), Action: "policy.published", ResourceType: "rental_policy",
			ResourceID: policy.Version, Result: audit.ResultSuccess, Reason: reason,
		})
	})
}

// activeTerms reads the rental terms in force; none is a zero value.
func activeTerms(ctx context.Context, q postgres.Querier) (rentals.Terms, error) {
	var t rentals.Terms
	version, err := postgres.ActiveDocument(ctx, q, postgres.DocTerms, &t)
	if errors.Is(err, postgres.ErrNotFound) {
		return rentals.Terms{}, nil
	}
	if err != nil {
		return rentals.Terms{}, err
	}
	t.Version = version
	return t, nil
}

// ActiveTerms reads the rental terms in force, for anyone; ok is false when
// none are published.
func (s *Service) ActiveTerms(ctx context.Context) (rentals.Terms, bool, error) {
	t, err := activeTerms(ctx, s.pool)
	return t, t.Version != "", err
}

// PublishTerms stores a new immutable version of the rental terms and puts it
// in force (D50). Bookings already made keep the version they accepted.
func (s *Service) PublishTerms(ctx context.Context, p identity.Principal, t rentals.Terms, reason string) error {
	if err := p.Require(identity.PermPolicyManage); err != nil {
		return err
	}
	if err := t.Validate(); err != nil {
		return err
	}
	if strings.TrimSpace(reason) == "" {
		return domainerr.Invalid("reason", "required")
	}
	return postgres.InTx(ctx, s.pool, func(tx pgx.Tx) error {
		now := s.now().UTC()
		if err := postgres.SaveDocument(ctx, tx, postgres.DocTerms, t.Version, t, p.Actor(), now, true); err != nil {
			return err
		}
		return auditpg.Append(ctx, tx, audit.Event{
			ID: s.newID(), OccurredAt: now, Actor: p.Actor(), Action: "terms.published", ResourceType: "rental_terms",
			ResourceID: t.Version, Result: audit.ResultSuccess, Reason: reason,
		})
	})
}
