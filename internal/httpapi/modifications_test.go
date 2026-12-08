package httpapi_test

import (
	"fmt"
	"net/http"
	"net/http/httptest"
	"slices"
	"testing"
	"time"

	"webee_rentor/internal/catalog"
)

type modificationBody struct {
	ID              string    `json:"id"`
	Status          string    `json:"status"`
	Kinds           []string  `json:"kinds"`
	RequestedBy     string    `json:"requested_by"`
	Reason          string    `json:"reason"`
	Actions         []string  `json:"actions"`
	RentDelta       moneyBody `json:"rent_delta"`
	RequiredPayment moneyBody `json:"required_payment"`
	Paid            moneyBody `json:"paid"`
	DueRent         moneyBody `json:"due_rent"`
	DueAtBefore     time.Time `json:"due_at_before"`
	Lines           []struct {
		Before, After string
	} `json:"lines"`
}

type withModification struct {
	detailBody
	DueAt        time.Time         `json:"due_at"`
	Modification *modificationBody `json:"modification"`
}

func (s *shop) sizeChange(variant catalog.VariantID, quote bool) string {
	return fmt.Sprintf(`{"changes":[{"line_id":"L1","kind":"ITEM","offering_id":%q,"variant_id":%q}],"reason":"đổi size","quote":%t}`, s.c.Jacket.ID, variant, quote)
}

func (s *shop) change(who *http.Cookie, booking, body string, status int) modificationBody {
	s.t.Helper()
	return decode[modificationBody](s.t, s.send(who, "POST", "/bookings/"+booking+"/modifications", body, status))
}

func (s *shop) onChange(who *http.Cookie, id, action, body string, status int) modificationBody {
	s.t.Helper()
	return decode[modificationBody](s.t, s.send(who, "POST", "/modifications/"+id+"/"+action, body, status))
}

func (s *shop) withChange(who *http.Cookie, booking string) withModification {
	s.t.Helper()
	return decode[withModification](s.t, s.send(who, "GET", "/bookings/"+booking, "", http.StatusOK))
}

func modPay(key, change string, rent int64) string {
	return fmt.Sprintf(`{"idempotency_key":%q,"method":"CASH","modification_ref":%q,"portions":[{"bucket":"RENTAL","amount":{"amount":%d,"currency":"VND"}}]}`, key, change, rent)
}

func TestCustomerChangesSizeOverTheAPI(t *testing.T) {
	s := newShop(t)
	s.f.Assets(s.c.JacketM, 1)
	s.f.Assets(s.c.JacketL, 1)
	b := s.place(s.customer, "k1", "")
	if !slices.Contains(b.Actions, "modify") || slices.Contains(b.Actions, "extend") {
		t.Fatalf("booking actions = %v", b.Actions)
	}

	m := s.change(s.customer, b.ID, s.sizeChange(s.c.JacketL, true), http.StatusCreated)
	if m.Status != "QUOTED" || m.RentDelta.Amount != 0 || m.RequestedBy != "Bạn" || !slices.Equal(m.Actions, []string{"confirm", "cancel"}) {
		t.Fatalf("quoted change = %+v", m)
	}
	if len(m.Lines) != 1 || m.Lines[0].Before == m.Lines[0].After {
		t.Fatalf("lines = %+v", m.Lines)
	}
	open := s.withChange(s.customer, b.ID)
	if open.Modification == nil || open.Modification.ID != m.ID || slices.Contains(open.Actions, "modify") {
		t.Fatalf("detail while open: %+v actions %v", open.Modification, open.Actions)
	}

	if done := s.onChange(s.customer, m.ID, "confirm", "", http.StatusOK); done.Status != "CONFIRMED" || len(done.Actions) != 0 {
		t.Fatalf("confirmed change = %+v", done)
	}
	after := s.withChange(s.customer, b.ID)
	if after.Modification != nil || after.Lines[0].Selection != "Size L" {
		t.Fatalf("detail after: %+v %+v", after.Modification, after.Lines)
	}
	history := decode[struct {
		Items []modificationBody `json:"items"`
		Total int                `json:"total"`
	}](t, s.send(s.customer, "GET", "/bookings/"+b.ID+"/modifications", "", http.StatusOK))
	if history.Total != 1 || history.Items[0].Status != "CONFIRMED" {
		t.Fatalf("history = %+v", history)
	}

	// The one online size change is used: the customer can still send the
	// request to the store, which prices it.
	w := s.send(s.customer, "POST", "/bookings/"+b.ID+"/modifications", s.sizeChange(s.c.JacketM, true), http.StatusForbidden)
	s.expect(w, http.StatusForbidden, "rentals.self_service_size_changes_used")
	sent := s.change(s.customer, b.ID, s.sizeChange(s.c.JacketM, false), http.StatusCreated)
	if sent.Status != "REQUESTED" || !slices.Equal(sent.Actions, []string{"cancel"}) {
		t.Fatalf("request for the store = %+v", sent)
	}
	staffView := s.withChange(s.staff, b.ID).Modification
	if staffView == nil || !slices.Equal(staffView.Actions, []string{"quote", "reject"}) || staffView.RequestedBy == "Bạn" {
		t.Fatalf("staff view = %+v", staffView)
	}
	if q := s.onChange(s.staff, sent.ID, "quote", "", http.StatusOK); q.Status != "QUOTED" {
		t.Fatalf("staff quote = %+v", q)
	}
	if c := s.onChange(s.customer, sent.ID, "cancel", `{"note":"thôi"}`, http.StatusOK); c.Status != "CANCELLED" {
		t.Fatalf("withdrawn = %+v", c)
	}
	if n := s.count(`SELECT count(*) FROM allocations WHERE booking_id = $1 AND status = 'ACTIVE'`, b.ID); n != 1 {
		t.Fatalf("active allocations after withdrawing = %d", n)
	}
}

func TestAnotherCustomerCannotTouchAChange(t *testing.T) {
	s := newShop(t)
	s.f.Assets(s.c.JacketM, 1)
	s.f.Assets(s.c.JacketL, 1)
	b := s.place(s.customer, "k1", "")
	m := s.change(s.customer, b.ID, s.sizeChange(s.c.JacketL, false), http.StatusCreated)
	other := s.signIn("other")

	s.expect(s.send(other, "POST", "/bookings/"+b.ID+"/modifications", s.sizeChange(s.c.JacketL, true), http.StatusForbidden), http.StatusForbidden, "identity.forbidden")
	s.send(other, "GET", "/bookings/"+b.ID+"/modifications", "", http.StatusForbidden)
	s.send(other, "POST", "/modifications/"+m.ID+"/quote", "", http.StatusForbidden)
	s.send(other, "POST", "/modifications/"+m.ID+"/confirm", "", http.StatusForbidden)
	s.send(other, "POST", "/modifications/"+m.ID+"/cancel", `{"note":""}`, http.StatusForbidden)
	s.send(s.customer, "POST", "/modifications/"+m.ID+"/reject", `{"note":"x"}`, http.StatusForbidden)
	s.send(s.money, "POST", "/modifications/"+m.ID+"/quote", "", http.StatusForbidden)
	if got := s.withChange(s.customer, b.ID).Modification; got == nil || got.Status != "REQUESTED" {
		t.Fatalf("change after the attempts = %+v", got)
	}
}

func TestCustomersPriceTheirOwnChangeOnlyBeforeTheCutoff(t *testing.T) {
	s := newShop(t)
	s.f.Assets(s.c.JacketM, 1)
	s.f.Assets(s.c.JacketL, 1)
	b := s.place(s.customer, "k1", "")
	s.act(s.money, "/bookings/"+b.ID+"/payments", pay("p1", "CASH", map[string]int64{"RESERVATION": 15_000}))
	s.act(s.staff, "/bookings/"+b.ID+"/confirm", "")
	pickup := time.Date(2026, 11, 11, 1, 0, 0, 0, time.UTC) // 08:00 in Ho Chi Minh City
	s.shop.Set(pickup.Add(-23 * time.Hour))

	s.expect(s.send(s.customer, "POST", "/bookings/"+b.ID+"/modifications", s.sizeChange(s.c.JacketL, true), http.StatusForbidden), http.StatusForbidden, "rentals.self_service_closed")
	if n := s.count(`SELECT count(*) FROM booking_modifications WHERE booking_id = $1`, b.ID); n != 0 {
		t.Fatalf("a refused quote left %d changes", n)
	}
	m := s.change(s.customer, b.ID, s.sizeChange(s.c.JacketL, false), http.StatusCreated)
	if !slices.Equal(m.Actions, []string{"cancel"}) {
		t.Fatalf("customer actions inside the cutoff = %v", m.Actions)
	}
	s.send(s.customer, "POST", "/modifications/"+m.ID+"/quote", "", http.StatusForbidden)
	if q := s.onChange(s.staff, m.ID, "quote", "", http.StatusOK); q.Status != "QUOTED" {
		t.Fatalf("staff quote = %+v", q)
	}
}

// Owner decisions T01-T1 and T01-T3 over HTTP: the customer asks, staff
// price the extension, confirming unpaid is refused, and the payment that
// covers the increase confirms it.
func TestARentedBookingIsExtendedOnceTheIncreaseIsPaid(t *testing.T) {
	s := newShop(t)
	path, _ := s.rented()
	id := path[len("/bookings/"):]
	if acts := s.withChange(s.customer, id).Actions; !slices.Contains(acts, "extend") || slices.Contains(acts, "modify") {
		t.Fatalf("rented booking actions = %v", acts)
	}
	ask := fmt.Sprintf(`{"package_id":%q,"reason":"thêm 2 ngày"}`, s.c.ThreeDays.ID)
	s.expect(s.send(s.customer, "POST", path+"/modifications", ask[:len(ask)-1]+`,"quote":true}`, http.StatusForbidden), http.StatusForbidden, "rentals.self_service_closed")
	s.expect(s.send(s.customer, "POST", path+"/modifications", s.sizeChange(s.c.JacketL, false), http.StatusBadRequest), http.StatusBadRequest, "rentals.after_handover_change")
	m := s.change(s.customer, id, ask, http.StatusCreated)
	if !slices.Equal(m.Kinds, []string{"EXTENSION"}) {
		t.Fatalf("kinds = %v", m.Kinds)
	}

	q := s.onChange(s.staff, m.ID, "quote", "", http.StatusOK)
	if q.Status != "AWAITING_PAYMENT" || q.DueRent.Amount != 80_000 || !slices.Equal(q.Actions, []string{"record_payment", "reject"}) {
		t.Fatalf("quoted extension = %+v", q)
	}
	s.expect(s.send(s.staff, "POST", "/modifications/"+m.ID+"/confirm", "", http.StatusConflict), http.StatusConflict, "rentals.insufficient_funds")

	before := s.withChange(s.staff, id)
	s.act(s.money, path+"/payments", modPay("ext", m.ID, 80_000))
	after := s.withChange(s.staff, id)
	if after.Modification != nil || after.Status != "RENTED" || after.DueAt.Sub(before.DueAt) != 48*time.Hour {
		t.Fatalf("after paying: %+v due %s → %s", after.Modification, before.DueAt, after.DueAt)
	}
}

func TestChangeRequestsAcceptOnlyWhatACustomerMaySay(t *testing.T) {
	s := newShop(t)
	s.f.Assets(s.c.JacketM, 1)
	b := s.place(s.customer, "k1", "")
	for _, body := range []string{
		`{"changes":[],"status":"CONFIRMED"}`,
		`{"changes":[],"required_payment":{"amount":0,"currency":"VND"}}`,
		fmt.Sprintf(`{"changes":[{"line_id":"L1","kind":"ITEM","offering_id":%q,"variant_id":%q,"rent":{"amount":1,"currency":"VND"}}]}`, s.c.Jacket.ID, s.c.JacketL),
	} {
		s.send(s.customer, "POST", "/bookings/"+b.ID+"/modifications", body, http.StatusBadRequest)
	}
	s.send(s.customer, "POST", "/bookings/"+b.ID+"/modifications", `{"store_fault":true,"changes":[{"line_id":"L1","kind":"ITEM","offering_id":"`+string(s.c.Jacket.ID)+`","variant_id":"`+string(s.c.JacketL)+`"}]}`, http.StatusBadRequest)
	if n := s.count(`SELECT count(*) FROM booking_modifications WHERE booking_id = $1`, b.ID); n != 0 {
		t.Fatalf("%d changes recorded", n)
	}
}

// Two customers price a change to the last jacket L at the same moment: one
// holds it, the other is told it is gone and nothing of theirs is left.
func TestTwoChangesRaceForTheLastSize(t *testing.T) {
	s := newCrowd(t)
	s.f.Assets(s.c.JacketM, 2)
	s.f.Assets(s.c.JacketL, 1)
	people := s.people(2)
	var ids []string
	var calls []call
	for i, p := range people {
		b := decode[detailBody](t, s.send(p, "POST", "/bookings", s.order(s.c.JacketM, "2026-11-11", fmt.Sprint("k", i), ""), http.StatusCreated))
		ids = append(ids, b.ID)
		calls = append(calls, call{method: "POST", path: "/api/v1/bookings/" + b.ID + "/modifications", body: s.sizeChange(s.c.JacketL, true), cookie: p})
	}
	answers := s.raceForStock(s.c.JacketL, calls...)
	s.wantTally(answers, map[int]int{http.StatusCreated: 1, http.StatusConflict: 1})
	s.noAssetHeldTwice()
	if n := s.count(`SELECT count(*) FROM booking_modifications WHERE booking_id = ANY($1)`, ids); n != 1 {
		t.Fatalf("%d changes recorded, want only the winner's", n)
	}
	if held := s.heldOn(s.c.JacketL); held != 1 {
		t.Fatalf("jacket L held %d times", held)
	}
}

// The same payment sent twice at once counts once and confirms the change
// once; two confirmations of a cheaper change refund the difference once.
func TestRepeatedPaymentsAndConfirmationsCountOnce(t *testing.T) {
	s := newCrowd(t)
	s.f.Assets(s.c.JacketM, 1)
	b := s.place(s.customer, "k1", "")
	path := "/bookings/" + b.ID
	longer := s.change(s.customer, b.ID, fmt.Sprintf(`{"package_id":%q,"quote":true}`, s.c.ThreeDays.ID), http.StatusCreated)
	if longer.RequiredPayment.Amount != 80_000 {
		t.Fatalf("required = %+v", longer.RequiredPayment)
	}
	payment := call{method: "POST", path: "/api/v1" + path + "/payments", body: modPay("same", longer.ID, 80_000), cookie: s.money}
	answers := s.raceOnBooking(b.ID, payment, payment)
	s.wantTally(answers, map[int]int{http.StatusOK: 2})
	if n := s.count(`SELECT count(*) FROM payments WHERE booking_id = $1`, b.ID); n != 1 {
		t.Fatalf("%d payments recorded", n)
	}
	if n := s.count(`SELECT count(*) FROM booking_transitions WHERE booking_id = $1 AND reason LIKE '%confirmed'`, b.ID); n != 1 {
		t.Fatalf("change confirmed %d times", n)
	}

	shorter := s.change(s.customer, b.ID, fmt.Sprintf(`{"package_id":%q,"quote":true}`, s.c.OneDay.ID), http.StatusCreated)
	if shorter.Status != "QUOTED" || shorter.RentDelta.Amount != -80_000 {
		t.Fatalf("shorter = %+v", shorter)
	}
	confirm := call{method: "POST", path: "/api/v1/modifications/" + shorter.ID + "/confirm", cookie: s.customer}
	answers = s.raceOnBooking(b.ID, confirm, confirm)
	s.wantTally(answers, map[int]int{http.StatusOK: 1, http.StatusConflict: 1})
	if n := s.count(`SELECT count(*) FROM refunds WHERE booking_id = $1 AND bucket = 'RENTAL'`, b.ID); n != 1 {
		t.Fatalf("%d rent refunds, want one", n)
	}
}

func TestAPaymentNamesAChangeOfItsOwnBooking(t *testing.T) {
	s := newShop(t)
	s.f.Assets(s.c.JacketM, 2)
	mine := s.place(s.customer, "k1", "")
	other := s.place(s.customer, "k2", "")
	m := s.change(s.customer, other.ID, fmt.Sprintf(`{"package_id":%q,"quote":true}`, s.c.ThreeDays.ID), http.StatusCreated)
	s.send(s.money, "POST", "/bookings/"+mine.ID+"/payments", modPay("x", m.ID, 80_000), http.StatusBadRequest)
	if n := s.count(`SELECT count(*) FROM payments WHERE booking_id = ANY($1)`, []string{mine.ID, other.ID}); n != 0 {
		t.Fatalf("%d payments recorded", n)
	}
}

// raceOnBooking sends the calls together with the booking row held until
// every one of them waits on it.
func (a *api) raceOnBooking(id string, calls ...call) []*httptest.ResponseRecorder {
	a.t.Helper()
	out := make([]*httptest.ResponseRecorder, len(calls))
	a.f.RaceBehind(`SELECT 1 FROM bookings WHERE id = $1 FOR UPDATE`, []any{id}, a.steps(out, calls)...)
	return out
}

// A note staff write on a change stays with staff; the customer sees the
// change and who asked, not the internal note.
func TestStaffNotesOnAChangeStayWithStaff(t *testing.T) {
	s := newShop(t)
	s.f.Assets(s.c.JacketM, 1)
	s.f.Assets(s.c.JacketL, 1)
	b := s.place(s.customer, "k1", "")
	body := fmt.Sprintf(`{"changes":[{"line_id":"L1","kind":"ITEM","offering_id":%q,"variant_id":%q}],"reason":"áo M rách, kho kiểm tra","store_fault":true,"quote":true}`, s.c.Jacket.ID, s.c.JacketL)
	if m := s.change(s.staff, b.ID, body, http.StatusCreated); m.Reason == "" || m.RequestedBy == "Bạn" {
		t.Fatalf("staff view = %+v", m)
	}
	seen := s.withChange(s.customer, b.ID).Modification
	if seen == nil || seen.Reason != "" || seen.RequestedBy != "Cửa hàng" || !slices.Equal(seen.Actions, []string{"confirm", "cancel"}) {
		t.Fatalf("customer view = %+v", seen)
	}
}
