package payments_test

import (
	"errors"
	"testing"

	"webee_rentor/internal/payments"
)

func optionsOf(l *payments.Ledger) map[payments.OnlinePurpose]int64 {
	out := map[payments.OnlinePurpose]int64{}
	for _, o := range l.OnlineOptions() {
		out[o.Purpose] = o.Amount.Amount()
	}
	return out
}

func onlineReservationLedger(t *testing.T, credited bool) *payments.Ledger {
	t.Helper()
	l, err := payments.OpenLedger(payments.OpenRequest{
		BookingRef: "bk-r", Rent: vnd(200_000), Security: vnd(550_000), Reservation: vnd(60_000),
		RentChargeID: "ch-rent", SecurityChargeID: "ch-dep", ReservationChargeID: "ch-res",
		CreditReservationToRent: credited, Actor: system, Now: now,
	})
	if err != nil {
		t.Fatal(err)
	}
	return l
}

func TestOnlineOptionsOfferWhatIsStillOwed(t *testing.T) {
	l := ledger(t)
	if got := optionsOf(l); len(got) != 1 || got[payments.PurposeFull] != 750_000 {
		t.Fatalf("no reservation deposit: %v", got)
	}
	payAtCounter(t, l, "c1", 100_000, 0)
	if got := optionsOf(l); got[payments.PurposeFull] != 650_000 {
		t.Fatalf("after a counter payment: %v", got)
	}
	if _, err := l.OnlineOption(payments.PurposeReservation); !errors.Is(err, payments.ErrExceedsOutstanding) {
		t.Fatalf("no reservation to pay: %v", err)
	}
	if _, err := l.OnlineOption("EVERYTHING"); err == nil {
		t.Fatal("unknown purpose accepted")
	}

	// A separate reservation deposit adds to what is owed.
	if got := optionsOf(onlineReservationLedger(t, false)); got[payments.PurposeReservation] != 60_000 || got[payments.PurposeFull] != 810_000 {
		t.Fatalf("separate reservation: %v", got)
	}
}

// A reservation credited to rent is part of the rent: the full option pays
// it into its own bucket (so confirmation sees it held) and the rest as rent,
// and the ledger accepts exactly those portions.
func TestFullOnlinePaymentSplitsACreditedReservation(t *testing.T) {
	l := onlineReservationLedger(t, true)
	full, err := l.OnlineOption(payments.PurposeFull)
	if err != nil {
		t.Fatal(err)
	}
	want := map[payments.Bucket]int64{payments.BucketRental: 140_000, payments.BucketReservation: 60_000, payments.BucketSecurity: 550_000}
	if full.Amount.Amount() != 750_000 || len(full.Portions) != 3 {
		t.Fatalf("full = %+v", full)
	}
	for _, p := range full.Portions {
		if want[p.Bucket] != p.Amount.Amount() {
			t.Errorf("%s portion %d, want %d", p.Bucket, p.Amount.Amount(), want[p.Bucket])
		}
	}
	p, _, err := l.StartGatewayPayment(payments.NewPaymentRequest{
		ID: "g1", IdempotencyKey: "g1", Method: payments.MethodGateway, Provider: "payos", Portions: full.Portions, Actor: system, Now: now,
	})
	if err != nil {
		t.Fatalf("the ledger refuses its own option: %v", err)
	}
	// While it is pending nothing else is offered; once given up, all is.
	if got := optionsOf(l); len(got) != 0 {
		t.Fatalf("options while pending: %v", got)
	}
	if _, err := l.ExpirePayment(p.ID, now); err != nil {
		t.Fatal(err)
	}
	if got := optionsOf(l); got[payments.PurposeFull] != 750_000 || got[payments.PurposeReservation] != 60_000 {
		t.Fatalf("options after giving up: %v", got)
	}
}
