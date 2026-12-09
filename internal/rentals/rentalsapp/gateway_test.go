package rentalsapp_test

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"sync"
	"testing"
	"time"

	"webee_rentor/internal/businesstime"
	"webee_rentor/internal/identity"
	"webee_rentor/internal/payments"
	"webee_rentor/internal/payments/payos"
	"webee_rentor/internal/platform/postgres"
	"webee_rentor/internal/platform/postgres/pgtest"
	"webee_rentor/internal/rentals"
	"webee_rentor/internal/rentals/rentalsapp"
)

// fakeGateway stands in for payOS: it records links and reports the status
// the test sets.
type fakeGateway struct {
	mu        sync.Mutex
	links     map[int64]payos.LinkRequest
	status    map[int64]string
	cancelled []int64
	createErr error
}

func newFakeGateway() *fakeGateway {
	return &fakeGateway{links: map[int64]payos.LinkRequest{}, status: map[int64]string{}}
}

func (g *fakeGateway) Provider() string { return payos.Provider }

func (g *fakeGateway) CreateLink(_ context.Context, r payos.LinkRequest) (payos.Link, error) {
	g.mu.Lock()
	defer g.mu.Unlock()
	if g.createErr != nil {
		return payos.Link{}, g.createErr
	}
	g.links[r.OrderCode] = r
	g.status[r.OrderCode] = payos.StatusPending
	return payos.Link{CheckoutURL: "https://pay.payos.test/web/" + linkID(r.OrderCode), LinkID: linkID(r.OrderCode)}, nil
}

func (g *fakeGateway) LinkStatus(_ context.Context, code int64) (payos.LinkState, error) {
	g.mu.Lock()
	defer g.mu.Unlock()
	r, ok := g.links[code]
	if !ok {
		return payos.LinkState{}, &payos.APIError{HTTPStatus: 200, Code: "101", Desc: "not found"}
	}
	st := payos.LinkState{LinkID: linkID(code), Status: g.status[code], Amount: r.Amount}
	if st.Status == payos.StatusPaid {
		st.AmountPaid = r.Amount
	}
	return st, nil
}

func (g *fakeGateway) CancelLink(_ context.Context, code int64, _ string) error {
	g.mu.Lock()
	defer g.mu.Unlock()
	if g.status[code] == payos.StatusPaid {
		return &payos.APIError{HTTPStatus: 200, Code: "101", Desc: "cannot cancel"}
	}
	g.status[code] = payos.StatusCancelled
	g.cancelled = append(g.cancelled, code)
	return nil
}

func (g *fakeGateway) set(code int64, status string) {
	g.mu.Lock()
	defer g.mu.Unlock()
	g.status[code] = status
}

func (g *fakeGateway) only(t *testing.T) (int64, payos.LinkRequest) {
	t.Helper()
	g.mu.Lock()
	defer g.mu.Unlock()
	if len(g.links) != 1 {
		t.Fatalf("%d links created, want 1", len(g.links))
	}
	for code, r := range g.links {
		return code, r
	}
	return 0, payos.LinkRequest{}
}

func linkID(code int64) string { return fmt.Sprintf("link-%d", code) }

// withGateway rebuilds the service with online payment (15-minute links).
func (e *env) withGateway() *fakeGateway {
	e.t.Helper()
	loc, err := businesstime.LoadLocation()
	if err != nil {
		e.t.Fatal(err)
	}
	g := newFakeGateway()
	e.svc = rentalsapp.New(e.f.Pool, loc, rentalsapp.WithClock(e.clock.Now), rentalsapp.WithGateway(rentalsapp.GatewayConfig{
		Gateway: g, ReturnURL: "https://shop.example.test/payment/return", SessionTTL: 15 * time.Minute, Channels: []string{"BANK_QR"},
	}))
	return g
}

func (e *env) options(p identity.Principal, id rentals.BookingID) map[payments.OnlinePurpose]int64 {
	e.t.Helper()
	d, err := e.svc.View(context.Background(), p, id)
	if err != nil {
		e.t.Fatal(err)
	}
	out := map[payments.OnlinePurpose]int64{}
	for _, o := range d.PaymentOptions {
		out[o.Purpose] = o.Amount.Amount()
	}
	return out
}

// reconcile runs the reconciliation job on this booking's sessions only: the
// package's tests share one database, so other tests' sessions are closed
// first.
func (e *env) reconcile(b rentals.BookingID) (int, error) {
	e.t.Helper()
	if _, err := e.f.Pool.Exec(context.Background(), `UPDATE gateway_sessions SET closed_at = created_at + interval '1 second'
		WHERE booking_id <> $1 AND closed_at IS NULL`, b); err != nil {
		e.t.Fatal(err)
	}
	return e.svc.ReconcileGateway(context.Background(), 10)
}

func (e *env) gatewayPayments(id rentals.BookingID) []payments.Payment {
	var out []payments.Payment
	for _, p := range e.ledger(id).Payments {
		if p.Method == payments.MethodGateway {
			out = append(out, p)
		}
	}
	return out
}

func TestOnlinePaymentTakesTheAmountFromTheLedgerAndConfirms(t *testing.T) {
	e := setup(t)
	ctx := context.Background()
	g := e.withGateway()
	e.f.Assets(e.c.JacketM, 1)
	a := e.f.User("a", identity.RoleCustomer)
	b := e.place(a, e.at("2026-11-10", "morning", e.item(e.c.JacketM)))
	e.confirmAutomatically(b.ID)

	// Rent 50.000đ (30% of it the reservation deposit, credited to rent) and a
	// 300.000đ security deposit.
	if got := e.options(a, b.ID); got[payments.PurposeReservation] != 15_000 || got[payments.PurposeFull] != 350_000 || len(got) != 2 {
		t.Fatalf("options = %v", got)
	}
	if got := e.options(e.staff, b.ID); len(got) != 0 {
		t.Fatalf("staff see the customer's options: %v", got)
	}

	s, err := e.svc.StartOnlinePayment(ctx, a, b.ID, payments.PurposeFull, "BANK_QR", "k1")
	if err != nil {
		t.Fatal(err)
	}
	code, link := g.only(t)
	if s.Amount.Amount() != 350_000 || link.Amount != 350_000 || s.Status != payments.PaymentPending || s.CheckoutURL == "" {
		t.Fatalf("session = %+v, link = %+v", s, link)
	}
	if link.Description != strings.TrimPrefix(b.Code, "BK-") || len(link.Description) > 9 {
		t.Errorf("transfer note %q for %s", link.Description, b.Code)
	}
	if !strings.HasPrefix(link.ReturnURL, "https://shop.example.test/payment/return?session="+string(s.ID)) {
		t.Errorf("return URL %q", link.ReturnURL)
	}
	if want := pgtest.Now.Add(15 * time.Minute); !link.ExpiresAt.Equal(want) {
		t.Errorf("link expires %s, want %s", link.ExpiresAt, want)
	}

	// The same key, and another key for the same purpose, return the open
	// session; nothing else can be asked for while it is open.
	for _, key := range []string{"k1", "k2"} {
		again, err := e.svc.StartOnlinePayment(ctx, a, b.ID, payments.PurposeFull, "BANK_QR", key)
		if err != nil || again.ID != s.ID {
			t.Fatalf("key %s: %+v, %v", key, again, err)
		}
	}
	if _, err := e.svc.StartOnlinePayment(ctx, a, b.ID, payments.PurposeReservation, "BANK_QR", "k3"); !errors.Is(err, payments.ErrExceedsOutstanding) {
		t.Fatalf("reservation while the full payment is open: %v", err)
	}
	if got := e.options(a, b.ID); len(got) != 0 {
		t.Fatalf("options while paying = %v", got)
	}

	paid := rentalsapp.GatewayPaid{OrderCode: code, LinkID: linkID(code), Amount: pgtest.VND(350_000), Reference: "FT1"}
	if out, err := e.svc.ApplyGatewayPayment(ctx, paid); err != nil || out != payments.OutcomeApplied {
		t.Fatalf("webhook: %s, %v", out, err)
	}
	if got, _ := e.svc.Booking(ctx, a, b.ID); got.Status != rentals.StatusConfirmed {
		t.Fatalf("status = %s, want confirmed with the payment", got.Status)
	}
	// The webhook again and the reconciliation job count nothing more.
	if out, err := e.svc.ApplyGatewayPayment(ctx, paid); err != nil || out != payments.OutcomeDuplicate {
		t.Fatalf("repeated webhook: %s, %v", out, err)
	}
	g.set(code, payos.StatusPaid)
	e.clock.Set(pgtest.Now.Add(5 * time.Minute))
	if _, err := e.reconcile(b.ID); err != nil {
		t.Fatal(err)
	}
	pays := e.gatewayPayments(b.ID)
	if len(pays) != 1 || pays[0].Status != payments.PaymentSucceeded || pays[0].NeedsReview {
		t.Fatalf("gateway payments = %+v", pays)
	}
	wantAmount(t, "security held", e.ledger(b.ID).Summary().SecurityHeld, 300_000)
	if s, _ := e.svc.PaymentSession(ctx, a, s.ID); s.Status != payments.PaymentSucceeded {
		t.Fatalf("session status = %s", s.Status)
	}
}

func TestOnlyTheBookingsCustomerPaysOnline(t *testing.T) {
	e := setup(t)
	ctx := context.Background()
	e.withGateway()
	e.f.Assets(e.c.JacketM, 1)
	a := e.f.User("a", identity.RoleCustomer)
	other := e.f.User("other", identity.RoleCustomer)
	b := e.place(a, e.at("2026-11-10", "morning", e.item(e.c.JacketM)))
	for _, p := range []identity.Principal{other, e.staff, e.finance} {
		if _, err := e.svc.StartOnlinePayment(ctx, p, b.ID, payments.PurposeFull, "BANK_QR", "k"); !errors.Is(err, identity.ErrForbidden) {
			t.Errorf("%v started a payment: %v", p.Roles, err)
		}
	}
	if _, err := e.svc.StartOnlinePayment(ctx, a, b.ID, payments.PurposeFull, "CARD", "k"); err == nil {
		t.Error("a channel not offered was accepted")
	}
	s, err := e.svc.StartOnlinePayment(ctx, a, b.ID, payments.PurposeReservation, "BANK_QR", "k")
	if err != nil {
		t.Fatal(err)
	}
	if _, err := e.svc.PaymentSession(ctx, other, s.ID); !errors.Is(err, postgres.ErrNotFound) {
		t.Errorf("another customer read the session: %v", err)
	}
	if _, err := e.svc.PaymentSession(ctx, e.finance, s.ID); err != nil {
		t.Errorf("finance reads payments: %v", err)
	}
}

func TestAPaymentNotMatchingItsLinkChangesNothing(t *testing.T) {
	e := setup(t)
	ctx := context.Background()
	g := e.withGateway()
	e.f.Assets(e.c.JacketM, 1)
	a := e.f.User("a", identity.RoleCustomer)
	b := e.place(a, e.at("2026-11-10", "morning", e.item(e.c.JacketM)))
	if _, err := e.svc.StartOnlinePayment(ctx, a, b.ID, payments.PurposeReservation, "BANK_QR", "k"); err != nil {
		t.Fatal(err)
	}
	code, _ := g.only(t)
	for name, paid := range map[string]rentalsapp.GatewayPaid{
		"amount": {OrderCode: code, LinkID: linkID(code), Amount: pgtest.VND(14_999)},
		"link":   {OrderCode: code, LinkID: "someone-else", Amount: pgtest.VND(15_000)},
	} {
		if _, err := e.svc.ApplyGatewayPayment(ctx, paid); err == nil {
			t.Errorf("%s mismatch accepted", name)
		}
	}
	if _, err := e.svc.ApplyGatewayPayment(ctx, rentalsapp.GatewayPaid{OrderCode: 123, LinkID: "x", Amount: pgtest.VND(3_000)}); !errors.Is(err, rentalsapp.ErrUnknownGatewayOrder) {
		t.Errorf("unknown order: %v", err)
	}
	if pays := e.gatewayPayments(b.ID); len(pays) != 1 || pays[0].Status != payments.PaymentPending {
		t.Fatalf("payments = %+v", pays)
	}
}

func TestALinkTheGatewayCannotCreateFreesTheAmount(t *testing.T) {
	e := setup(t)
	ctx := context.Background()
	g := e.withGateway()
	e.f.Assets(e.c.JacketM, 1)
	a := e.f.User("a", identity.RoleCustomer)
	b := e.place(a, e.at("2026-11-10", "morning", e.item(e.c.JacketM)))
	g.createErr = errors.New("timeout")
	if _, err := e.svc.StartOnlinePayment(ctx, a, b.ID, payments.PurposeFull, "BANK_QR", "k1"); !errors.Is(err, rentalsapp.ErrGatewayFailed) {
		t.Fatalf("err = %v", err)
	}
	if pays := e.gatewayPayments(b.ID); len(pays) != 1 || pays[0].Status != payments.PaymentExpired {
		t.Fatalf("payments = %+v", pays)
	}
	if got := e.options(a, b.ID); got[payments.PurposeFull] != 350_000 {
		t.Fatalf("the amount was not freed: %v", got)
	}
	g.createErr = nil
	if s, err := e.svc.StartOnlinePayment(ctx, a, b.ID, payments.PurposeFull, "BANK_QR", "k2"); err != nil || s.Amount.Amount() != 350_000 {
		t.Fatalf("retry: %+v, %v", s, err)
	}
}

// Past its time the link is cancelled at the provider and the payment given
// up; money that still arrives is recorded and flagged for review.
func TestReconciliationEndsLinksPastTheirTime(t *testing.T) {
	e := setup(t)
	ctx := context.Background()
	g := e.withGateway()
	e.f.Assets(e.c.JacketM, 1)
	a := e.f.User("a", identity.RoleCustomer)
	b := e.place(a, e.at("2026-11-10", "morning", e.item(e.c.JacketM)))
	s, err := e.svc.StartOnlinePayment(ctx, a, b.ID, payments.PurposeReservation, "BANK_QR", "k")
	if err != nil {
		t.Fatal(err)
	}
	code, _ := g.only(t)
	e.clock.Set(pgtest.Now.Add(10 * time.Minute))
	if n, err := e.reconcile(b.ID); err != nil || n != 0 {
		t.Fatalf("still in time: %d, %v", n, err)
	}
	e.clock.Set(pgtest.Now.Add(16 * time.Minute))
	if n, err := e.reconcile(b.ID); err != nil || n != 1 {
		t.Fatalf("past its time: %d, %v", n, err)
	}
	if len(g.cancelled) != 1 || g.cancelled[0] != code {
		t.Fatalf("cancelled %v", g.cancelled)
	}
	if v, _ := e.svc.PaymentSession(ctx, a, s.ID); v.Status != payments.PaymentExpired {
		t.Fatalf("session = %s", v.Status)
	}
	if n, err := e.reconcile(b.ID); err != nil || n != 0 {
		t.Fatalf("second pass: %d, %v", n, err)
	}
	// The amount is free again for a new link.
	if got := e.options(a, b.ID); got[payments.PurposeReservation] != 15_000 {
		t.Fatalf("options = %v", got)
	}
	out, err := e.svc.ApplyGatewayPayment(ctx, rentalsapp.GatewayPaid{OrderCode: code, LinkID: linkID(code), Amount: pgtest.VND(15_000)})
	if err != nil || out != payments.OutcomeAppliedNeedsReview {
		t.Fatalf("late money: %s, %v", out, err)
	}
	if pays := e.gatewayPayments(b.ID); !pays[0].NeedsReview || pays[0].Status != payments.PaymentSucceeded {
		t.Fatalf("payment = %+v", pays[0])
	}
}

// A paid link the webhook never reported is found by the reconciliation job
// and confirms the booking like the webhook would.
func TestReconciliationRecordsAPaymentTheWebhookMissed(t *testing.T) {
	e := setup(t)
	ctx := context.Background()
	g := e.withGateway()
	e.f.Assets(e.c.JacketM, 1)
	a := e.f.User("a", identity.RoleCustomer)
	b := e.place(a, e.at("2026-11-10", "morning", e.item(e.c.JacketM)))
	e.confirmAutomatically(b.ID)
	if _, err := e.svc.StartOnlinePayment(ctx, a, b.ID, payments.PurposeReservation, "BANK_QR", "k"); err != nil {
		t.Fatal(err)
	}
	code, _ := g.only(t)
	g.set(code, payos.StatusPaid)
	e.clock.Set(pgtest.Now.Add(3 * time.Minute))
	if n, err := e.reconcile(b.ID); err != nil || n != 1 {
		t.Fatalf("reconcile: %d, %v", n, err)
	}
	if got, _ := e.svc.Booking(ctx, a, b.ID); got.Status != rentals.StatusConfirmed {
		t.Fatalf("status = %s", got.Status)
	}
}

// A booking whose hold ran out cannot be paid online, and a link never ends
// after the hold.
func TestOnlinePaymentStopsWithTheHold(t *testing.T) {
	e := setup(t)
	ctx := context.Background()
	g := e.withGateway()
	e.f.Assets(e.c.JacketM, 1)
	a := e.f.User("a", identity.RoleCustomer)
	b := e.place(a, e.at("2026-11-10", "morning", e.item(e.c.JacketM)))
	e.clock.Set(pgtest.Now.Add(20 * time.Minute)) // 10 minutes of the 30-minute hold left
	if _, err := e.svc.StartOnlinePayment(ctx, a, b.ID, payments.PurposeReservation, "BANK_QR", "k"); err != nil {
		t.Fatal(err)
	}
	if _, link := g.only(t); !link.ExpiresAt.Equal(b.HoldExpiresAt) {
		t.Errorf("link expires %s, hold %s", link.ExpiresAt, b.HoldExpiresAt)
	}
	e.clock.Set(pgtest.Now.Add(29 * time.Minute)) // less than two minutes left
	if _, err := e.svc.StartOnlinePayment(ctx, a, b.ID, payments.PurposeFull, "BANK_QR", "k2"); !errors.Is(err, rentals.ErrHoldExpired) {
		t.Errorf("err = %v", err)
	}
	e.clock.Set(pgtest.Now.Add(31 * time.Minute))
	if _, err := e.svc.ExpireHolds(ctx, 10); err != nil {
		t.Fatal(err)
	}
	if got := e.options(a, b.ID); len(got) != 0 {
		t.Fatalf("options after expiry = %v", got)
	}
	if _, err := e.svc.StartOnlinePayment(ctx, a, b.ID, payments.PurposeFull, "BANK_QR", "k3"); !errors.Is(err, rentalsapp.ErrNotPayableOnline) {
		t.Errorf("err = %v", err)
	}
}

// Two checkouts at once (another tab, a double click with a fresh key) never
// open two payments for the same money.
func TestConcurrentCheckoutsOpenOnePayment(t *testing.T) {
	e := setup(t)
	ctx := context.Background()
	e.withGateway()
	e.f.Assets(e.c.JacketM, 1)
	a := e.f.User("a", identity.RoleCustomer)
	b := e.place(a, e.at("2026-11-10", "morning", e.item(e.c.JacketM)))
	var steps []func()
	for _, key := range []string{"t1", "t2", "t3", "t4"} {
		steps = append(steps, func() {
			_, err := e.svc.StartOnlinePayment(ctx, a, b.ID, payments.PurposeFull, "BANK_QR", key)
			if err != nil && !errors.Is(err, rentalsapp.ErrSessionStarting) {
				t.Errorf("%s: %v", key, err)
			}
		})
	}
	e.f.RaceBehind(`SELECT 1 FROM bookings WHERE id = $1 FOR UPDATE`, []any{b.ID}, steps...)
	if pays := e.gatewayPayments(b.ID); len(pays) != 1 {
		t.Fatalf("%d gateway payments, want 1", len(pays))
	}
}

func TestOnlinePaymentIsOffWithoutAGateway(t *testing.T) {
	e := setup(t)
	e.f.Assets(e.c.JacketM, 1)
	a := e.f.User("a", identity.RoleCustomer)
	b := e.place(a, e.at("2026-11-10", "morning", e.item(e.c.JacketM)))
	if _, err := e.svc.StartOnlinePayment(context.Background(), a, b.ID, payments.PurposeFull, "BANK_QR", "k"); !errors.Is(err, rentalsapp.ErrGatewayUnavailable) {
		t.Fatalf("err = %v", err)
	}
	if got := e.options(a, b.ID); len(got) != 0 {
		t.Fatalf("options = %v", got)
	}
}
