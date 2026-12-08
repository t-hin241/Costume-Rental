package rentals_test

import (
	"errors"
	"fmt"
	"slices"
	"testing"
	"time"

	"webee_rentor/internal/delivery"
	"webee_rentor/internal/identity"
	"webee_rentor/internal/rentals"
)

// T04-T2: at most five photos, each once.
func TestComplaintPhotosAreBounded(t *testing.T) {
	b, assets := deliveredBooking(t)
	at := b.Fulfillment.DeliveredAt.Add(time.Minute)
	raise := func(photos ...string) error {
		_, _, err := b.RaiseDeliveryComplaint(nil, rentals.ComplaintRequest{ID: "c", Actor: identity.UserActor(customer),
			Kind: rentals.ComplaintDamagedOnArrival, Assets: assets[:1], Description: "rách", Evidence: photos, Now: at})
		return err
	}
	six := make([]string, rentals.MaxComplaintEvidence+1)
	for i := range six {
		six[i] = fmt.Sprintf("p%d.jpg", i)
	}
	if err := raise(six...); err == nil {
		t.Fatal("six photos accepted")
	}
	if err := raise("a.jpg", "a.jpg"); err == nil {
		t.Fatal("the same photo twice accepted")
	}
	if err := raise(six[:rentals.MaxComplaintEvidence]...); err != nil {
		t.Fatalf("five photos: %v", err)
	}
}

// Staff alone decide; the remedy offered follows the complaint's state.
func TestComplaintActions(t *testing.T) {
	b, assets := deliveredBooking(t)
	at := b.Fulfillment.DeliveredAt.Add(time.Minute)
	c, err := complaint(t, b, nil, rentals.ComplaintWrongItem, at, assets[0])
	if err != nil {
		t.Fatal(err)
	}
	owner := principal(t, customer, identity.RoleCustomer)
	desk := principal(t, "staff1", identity.RoleRentalStaff)
	if got := c.Actions(b, owner, at); got != nil {
		t.Fatalf("customer actions = %v", got)
	}
	if got := c.Actions(b, desk, at); !slices.Equal(got, []rentals.ComplaintAction{rentals.ComplaintDoAccept, rentals.ComplaintDoReject}) {
		t.Fatalf("open actions = %v", got)
	}
	if !c.NeedsCollection() {
		t.Fatal("a wrong item is collected")
	}
	if _, err := c.Accept(b, desk, delivery.FaultStore, "đóng nhầm", at); err != nil {
		t.Fatal(err)
	}
	if got := c.Actions(b, desk, at); !slices.Equal(got, []rentals.ComplaintAction{rentals.ComplaintDoReplace, rentals.ComplaintDoRefund}) {
		t.Fatalf("accepted actions = %v", got)
	}
	if got := c.Actions(b, desk, b.Schedule.DueAt); !slices.Equal(got, []rentals.ComplaintAction{rentals.ComplaintDoRefund}) {
		t.Fatalf("after the due time only a refund is left, got %v", got)
	}
	if !slices.Contains(b.Actions(owner, rentals.ActionFacts{}, at), rentals.DoComplain) {
		t.Fatal("the customer may complain within the window")
	}
	if slices.Contains(b.Actions(owner, rentals.ActionFacts{}, b.Fulfillment.DeliveredAt.Add(b.Policy.Delivery.ComplaintWindow)), rentals.DoComplain) {
		t.Fatal("complaining is offered after the window")
	}
}

// T04-T3: the collection courier takes only the complaint's items; they come
// back for inspection while the rest of the booking stays out.
func TestComplaintCollection(t *testing.T) {
	b, assets := deliveredBooking(t)
	at := b.Fulfillment.DeliveredAt.Add(time.Minute)
	c, err := complaint(t, b, nil, rentals.ComplaintDamagedOnArrival, at, assets[0])
	if err != nil {
		t.Fatal(err)
	}
	desk := principal(t, "staff1", identity.RoleRentalStaff)
	if _, err := c.RecordCollectionPickup(b, staff, at); !errors.Is(err, rentals.ErrInvalidTransition) {
		t.Fatalf("collecting before acceptance err = %v", err)
	}
	if _, err := c.Accept(b, desk, delivery.FaultCarrier, "hãng làm hỏng", at); err != nil {
		t.Fatal(err)
	}
	if _, err := c.RecordCollectionPickup(b, staff, at.Add(time.Hour)); err != nil {
		t.Fatal(err)
	}
	back, tr, err := c.RecordCollectionReceived(b, staff, at.Add(3*time.Hour))
	if err != nil || len(back) != 1 || back[0] != assets[0] {
		t.Fatalf("received %v, err %v", back, err)
	}
	if b.Status != rentals.StatusRented || tr.To != rentals.StatusRented {
		t.Fatalf("the other items are still out, booking %s", b.Status)
	}
	for _, a := range assets[1:] {
		if it, _ := b.Item(a); it.ReturnedAt != nil {
			t.Fatalf("item %s was not part of the complaint", a)
		}
	}
	if _, _, err := c.RecordCollectionReceived(b, staff, at.Add(4*time.Hour)); !errors.Is(err, rentals.ErrAssetMismatch) {
		t.Fatalf("receiving twice err = %v", err)
	}
	missing, err := complaint(t, b, nil, rentals.ComplaintMissingItem, at, assets[1])
	if err != nil {
		t.Fatal(err)
	}
	if missing.NeedsCollection() {
		t.Fatal("a missing item is never collected")
	}
}
