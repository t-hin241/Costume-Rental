package rentalsapp_test

import (
	"context"
	"errors"
	"slices"
	"testing"
	"time"

	"webee_rentor/internal/domainerr"
	"webee_rentor/internal/identity"
	"webee_rentor/internal/inventory"
	"webee_rentor/internal/payments"
	"webee_rentor/internal/platform/postgres/pgtest"
	"webee_rentor/internal/rentals"
	"webee_rentor/internal/rentals/rentalsapp"
)

func (e *env) modificationsOf(id rentals.BookingID) int {
	return e.count(`SELECT count(*) FROM booking_modifications WHERE booking_id = $1`, id)
}

func (e *env) payChange(b rentals.BookingID, m rentals.ModificationID, key string, rent int64) error {
	_, err := e.svc.RecordPayment(context.Background(), e.staff, b, rentalsapp.PaymentInput{IdempotencyKey: key, Method: payments.MethodCash,
		ModificationRef: m, Portions: []payments.Portion{{Bucket: payments.BucketRental, Amount: pgtest.VND(rent)}}})
	return err
}

// Owner decision T01-T4: a change priced at once either holds its stock or
// leaves nothing behind, so the customer can still send it to the store.
func TestQuotingAtOnceRecordsNothingWhenTheSizeIsGone(t *testing.T) {
	e := setup(t)
	ctx := context.Background()
	e.f.Assets(e.c.JacketM, 1) // no jacket L at all
	a := e.f.User("a", identity.RoleCustomer)
	b := e.place(a, e.at("2026-11-10", "morning", e.item(e.c.JacketM)))
	toL := rentalsapp.ModificationInput{Reason: "size", Quote: true, Changes: []rentalsapp.LineChangeInput{{LineID: "L1", Line: e.item(e.c.JacketL)}}}

	_, err := e.svc.RequestModification(ctx, a, b.ID, toL)
	wantShort(t, err)
	got, _ := e.svc.Booking(ctx, a, b.ID)
	if n := e.modificationsOf(b.ID); n != 0 || got.OpenModification != "" {
		t.Fatalf("a failed quote left %d changes, open %q", n, got.OpenModification)
	}

	toL.Quote = false
	m, err := e.svc.RequestModification(ctx, a, b.ID, toL)
	if err != nil || m.Status != rentals.ModRequested {
		t.Fatalf("request for the store: %v %v", m, err)
	}
}

func TestQuotingAtOnceHoldsTheNewSize(t *testing.T) {
	e := setup(t)
	ctx := context.Background()
	e.f.Assets(e.c.JacketM, 1)
	e.f.Assets(e.c.JacketL, 1)
	n := &notices{}
	e.withNotices(n)
	a := e.f.User("a", identity.RoleCustomer)
	b := e.place(a, e.at("2026-11-10", "morning", e.item(e.c.JacketM)))

	m, err := e.svc.RequestModification(ctx, a, b.ID, rentalsapp.ModificationInput{Quote: true,
		Changes: []rentalsapp.LineChangeInput{{LineID: "L1", Line: e.item(e.c.JacketL)}}})
	if err != nil {
		t.Fatal(err)
	}
	if m.Status != rentals.ModQuoted || !m.SelfService {
		t.Fatalf("status %s self-service %v", m.Status, m.SelfService)
	}
	held := slices.DeleteFunc(e.active(b.ID), func(al inventory.Allocation) bool { return !al.Tentative() })
	if len(held) != 1 || held[0].VariantID != e.c.JacketL {
		t.Fatalf("holds = %+v", held)
	}
	if got := n.modsOf(b.Code); len(got) != 0 {
		t.Fatalf("a quote on the customer's own screen is not emailed: %v", got)
	}
}

// A package applies to every line, so the request names only the package and
// the lines keep their sizes.
func TestPackageChangeAloneKeepsEveryLine(t *testing.T) {
	e := setup(t)
	ctx := context.Background()
	e.f.Assets(e.c.JacketM, 2)
	e.f.Assets(e.c.PantsM, 1)
	e.f.Assets(e.c.BeltStd, 1)
	a := e.f.User("a", identity.RoleCustomer)
	b := e.place(a, e.at("2026-11-10", "morning", e.item(e.c.JacketM), e.set(e.c.JacketM)))

	m, err := e.svc.RequestModification(ctx, a, b.ID, rentalsapp.ModificationInput{NewPackageID: e.c.ThreeDays.ID, Quote: true})
	if err != nil {
		t.Fatal(err)
	}
	if len(m.Changes) != 2 || !slices.Equal(m.Kinds, []rentals.ChangeKind{rentals.ChangePackage}) {
		t.Fatalf("changes %d kinds %v", len(m.Changes), m.Kinds)
	}
	for i, l := range m.After.Lines {
		if !slices.Equal(l.Components, b.Lines[i].Components) {
			t.Fatalf("line %s changed its choice: %+v", l.ID, l.Components)
		}
	}
	wantAmount(t, "rent after", m.After.Rent, 130_000+200_000)
}

// Owner decisions T01-T1/T2/T3: the customer asks for an extension, staff
// price it, the customer is emailed, and paying the increase confirms it.
func TestCustomerAsksForAnExtensionStaffPriceIt(t *testing.T) {
	e := setup(t)
	ctx := context.Background()
	e.f.Assets(e.c.JacketM, 1)
	n := &notices{}
	e.withNotices(n)
	a := e.f.User("a", identity.RoleCustomer)
	b := e.place(a, e.at("2026-11-10", "morning", e.item(e.c.JacketM)))
	e.handOver(b, b.Schedule.PickupAt)

	m, err := e.svc.RequestModification(ctx, a, b.ID, rentalsapp.ModificationInput{NewPackageID: e.c.ThreeDays.ID, Reason: "thêm 2 ngày", Quote: true})
	if !errors.Is(err, rentals.ErrSelfServiceClosed) {
		t.Fatalf("customer pricing an extension: %v", err)
	}
	if m, err = e.svc.RequestModification(ctx, a, b.ID, rentalsapp.ModificationInput{NewPackageID: e.c.ThreeDays.ID, Reason: "thêm 2 ngày"}); err != nil {
		t.Fatal(err)
	}
	if _, err := e.svc.RequestModification(ctx, a, b.ID, rentalsapp.ModificationInput{Changes: []rentalsapp.LineChangeInput{{LineID: "L1", Line: e.item(e.c.JacketL)}}}); !errors.Is(err, rentals.ErrModificationOpen) {
		t.Fatalf("second change: %v", err)
	}
	if m, err = e.svc.QuoteModification(ctx, e.staff, m.ID); err != nil {
		t.Fatal(err)
	}
	wantAmount(t, "required", m.RequiredPayment, 80_000)
	if err := e.payChange(b.ID, m.ID, "ext", 80_000); err != nil {
		t.Fatal(err)
	}
	if err := e.payChange(b.ID, m.ID, "ext", 80_000); err != nil { // a retry
		t.Fatal(err)
	}
	got, _ := e.svc.Booking(ctx, a, b.ID)
	if got.Status != rentals.StatusRented || got.Schedule.Duration() != 3*24*time.Hour || got.OpenModification != "" {
		t.Fatalf("booking %s %s open %q", got.Status, got.Schedule.Duration(), got.OpenModification)
	}
	if mods := n.modsOf(b.Code); !slices.Equal(mods, []rentals.ModificationStatus{rentals.ModAwaitingPayment, rentals.ModConfirmed}) {
		t.Fatalf("emails = %v", mods)
	}
	view, err := e.svc.Modification(ctx, a, m.ID)
	if err != nil || view.RequestedBy != "Bạn" || len(view.Actions) != 0 {
		t.Fatalf("view %+v %v", view, err)
	}
}

func TestRejectedAndExpiredChangesAreEmailed(t *testing.T) {
	e := setup(t)
	ctx := context.Background()
	e.f.Assets(e.c.JacketM, 2)
	n := &notices{}
	e.withNotices(n)
	a := e.f.User("a", identity.RoleCustomer)
	b := e.place(a, e.at("2026-11-10", "morning", e.item(e.c.JacketM)))
	c := e.place(a, e.at("2026-11-10", "morning", e.item(e.c.JacketM)))

	rejected := e.requestChange(e.staff, b, e.threeDays(b))
	if _, err := e.svc.EndModification(ctx, e.staff, rejected.ID, rentalsapp.ModificationRejected, "hết hàng"); err != nil {
		t.Fatal(err)
	}
	e.requestChange(e.staff, c, e.threeDays(c))
	e.clock.Set(pgtest.Now.Add(31 * time.Minute))
	if _, err := e.svc.ExpireModificationHolds(ctx, 1000); err != nil {
		t.Fatal(err)
	}
	if got := n.modsOf(b.Code); !slices.Equal(got, []rentals.ModificationStatus{rentals.ModAwaitingPayment, rentals.ModRejected}) {
		t.Fatalf("rejected change emails = %v", got)
	}
	if got := n.modsOf(c.Code); !slices.Equal(got, []rentals.ModificationStatus{rentals.ModAwaitingPayment, rentals.ModExpired}) {
		t.Fatalf("expired change emails = %v", got)
	}
}

// A payment names a change of the booking it is recorded on; any other is
// refused and nothing is recorded.
func TestPaymentForAnotherBookingsChangeIsRefused(t *testing.T) {
	e := setup(t)
	e.f.Assets(e.c.JacketM, 2)
	a := e.f.User("a", identity.RoleCustomer)
	mine := e.place(a, e.at("2026-11-10", "morning", e.item(e.c.JacketM)))
	other := e.place(a, e.at("2026-11-10", "morning", e.item(e.c.JacketM)))
	m := e.requestChange(e.staff, other, e.threeDays(other))

	for _, ref := range []rentals.ModificationID{m.ID, "no-such-change"} {
		if err := e.payChange(mine.ID, ref, "x-"+string(ref), 80_000); !errors.Is(err, domainerr.ErrValidation) {
			t.Fatalf("paying %s on another booking: %v", ref, err)
		}
	}
	if got := e.ledger(mine.ID).Payments; len(got) != 0 {
		t.Fatalf("payments recorded: %+v", got)
	}
	if got, _ := e.svc.Modification(context.Background(), e.staff, m.ID); got.Status != rentals.ModAwaitingPayment {
		t.Fatalf("the other change moved: %s", got.Status)
	}
}

// A cheaper change refunds the difference once, when it is confirmed.
func TestCheaperChangeRefundsOnce(t *testing.T) {
	e := setup(t)
	ctx := context.Background()
	e.f.Assets(e.c.JacketM, 1)
	a := e.f.User("a", identity.RoleCustomer)
	b := e.place(a, e.at("2026-11-10", "morning", e.item(e.c.JacketM)))
	e.payInFull(b)
	m, err := e.svc.RequestModification(ctx, a, b.ID, rentalsapp.ModificationInput{NewPackageID: e.c.ThreeDays.ID, Quote: true})
	if err != nil {
		t.Fatal(err)
	}
	if err := e.payChange(b.ID, m.ID, "up", 80_000); err != nil {
		t.Fatal(err)
	}
	down, err := e.svc.RequestModification(ctx, a, b.ID, rentalsapp.ModificationInput{NewPackageID: e.c.OneDay.ID, Quote: true})
	if err != nil {
		t.Fatal(err)
	}
	if down.Status != rentals.ModQuoted || down.RentDelta.Amount() != -80_000 {
		t.Fatalf("shorter package: %s %s", down.Status, down.RentDelta)
	}
	for range 2 {
		_, err = e.svc.ConfirmModification(ctx, a, down.ID)
	}
	if !errors.Is(err, rentals.ErrInvalidTransition) {
		t.Fatalf("confirming twice: %v", err)
	}
	refunds := slices.DeleteFunc(e.ledger(b.ID).Refunds, func(r payments.Refund) bool { return r.Bucket != payments.BucketRental })
	if len(refunds) != 1 || refunds[0].Amount.Amount() != 80_000 {
		t.Fatalf("rent refunds = %+v", refunds)
	}
}
