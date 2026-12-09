package httpapi_test

import (
	"fmt"
	"net/http"
	"slices"
	"strings"
	"testing"

	"webee_rentor/internal/platform/postgres/pgtest"
)

type complaintBody struct {
	ID       string `json:"id"`
	Kind     string `json:"kind"`
	Status   string `json:"status"`
	Evidence []string
	RaisedBy string `json:"raised_by"`
	Items    []struct {
		AssetID string `json:"asset_id"`
	} `json:"items"`
	Credit *struct {
		Amount int64 `json:"amount"`
	} `json:"credit"`
	Shipments []struct {
		ID        string `json:"id"`
		Direction string `json:"direction"`
		Status    string `json:"status"`
	} `json:"shipments"`
	Actions []string `json:"actions"`
}

type complaintDetail struct {
	Status     string          `json:"status"`
	Actions    []string        `json:"actions"`
	Complaints []complaintBody `json:"complaints"`
	Items      []struct {
		AssetID string `json:"asset_id"`
		State   string `json:"state"`
	} `json:"items"`
	Finance struct {
		Refunds []struct{ Status string } `json:"refunds"`
	} `json:"finance"`
}

// delivered is a courier booking of one jacket, delivered on 2026-11-10 at
// 09:00, with the shop clock at 10:00: inside the two-hour complaint window.
func (s *shop) delivered() (string, string) {
	s.t.Helper()
	b := decode[detailBody](s.t, s.send(s.customer, "POST", "/bookings", s.courierOrder("k1"), http.StatusCreated))
	path := "/bookings/" + b.ID
	s.act(s.money, path+"/payments", pay("p1", "CASH", map[string]int64{"RESERVATION": 15_000}))
	s.act(s.staff, path+"/confirm", "")
	s.act(s.staff, path+"/start-preparation", "")
	s.act(s.money, path+"/payments", pay("p2", "CASH", map[string]int64{"RENTAL": 95_000, "SECURITY": 300_000}))
	out := leg(s.deliveries(s.staff, b.ID), "OUTBOUND")
	s.send(s.staff, "POST", "/delivery/tasks/"+out.ID+"/shipment", fmt.Sprintf(`{"shipment_code":%q}`, s.f.Prefix+"-OUT"), http.StatusOK)
	s.shop.Set(pgtest.Local(s.t, "2026-11-10 06:00"))
	asset := s.firstAsset(path)
	s.act(s.staff, path+"/handover", fmt.Sprintf(`{"checklist_completed":true,"delivered":[{"asset_id":%q,"preexisting_issues":""}]}`, asset))
	s.shop.Set(pgtest.Local(s.t, "2026-11-10 09:00"))
	s.send(s.staff, "POST", "/delivery/tasks/"+out.ID+"/events", `{"status":"DELIVERED"}`, http.StatusOK)
	s.shop.Set(pgtest.Local(s.t, "2026-11-10 10:00"))
	return b.ID, asset
}

func (s *shop) evidence(who *http.Cookie) string {
	s.t.Helper()
	w := s.do(call{method: "POST", path: "/api/v1/evidence", body: pngImage(s.t), cookie: who, header: map[string]string{"Content-Type": "image/png"}})
	s.expect(w, http.StatusCreated, "")
	return decode[struct{ Name string }](s.t, w).Name
}

func complaint(kind, asset, description string, photos ...string) string {
	quoted := make([]string, len(photos))
	for i, p := range photos {
		quoted[i] = fmt.Sprintf("%q", p)
	}
	return fmt.Sprintf(`{"kind":%q,"asset_ids":[%q],"description":%q,"evidence":[%s]}`, kind, asset, description, strings.Join(quoted, ","))
}

func (s *shop) complaints(who *http.Cookie, booking string) complaintDetail {
	s.t.Helper()
	return decode[complaintDetail](s.t, s.send(who, "GET", "/bookings/"+booking, "", http.StatusOK))
}

// Decision D20 and T04: who may complain, when, with what, and who sees the
// photos.
func TestDeliveryComplaintRules(t *testing.T) {
	s := newShop(t)
	s.f.Assets(s.c.JacketM, 1)
	id, asset := s.delivered()
	raise := "/bookings/" + id + "/delivery-complaints"
	if got := s.complaints(s.customer, id); !slices.Contains(got.Actions, "complain") {
		t.Fatalf("customer actions = %v", got.Actions)
	}

	s.expect(s.do(call{method: "POST", path: "/api/v1" + raise, body: complaint("DAMAGED_ON_ARRIVAL", asset, "rách tay áo"), cookie: s.customer}),
		http.StatusBadRequest, "rentals.evidence_required")
	stranger := s.signIn("stranger")
	theirs := s.evidence(stranger)
	s.send(stranger, "POST", raise, complaint("MISSING_ITEM", asset, "thiếu"), http.StatusForbidden)
	s.expect(s.do(call{method: "POST", path: "/api/v1" + raise, body: complaint("DAMAGED_ON_ARRIVAL", asset, "rách", theirs), cookie: s.customer}),
		http.StatusBadRequest, "rentals.unknown_evidence")
	six := make([]string, 6)
	for i := range six {
		six[i] = s.evidence(s.customer)
	}
	s.expect(s.do(call{method: "POST", path: "/api/v1" + raise, body: complaint("DAMAGED_ON_ARRIVAL", asset, "rách", six...), cookie: s.customer}),
		http.StatusBadRequest, "")

	mine := six[0]
	got := decode[complaintDetail](t, s.send(s.customer, "POST", raise, complaint("DAMAGED_ON_ARRIVAL", asset, "rách tay áo", mine), http.StatusCreated))
	if len(got.Complaints) != 1 || got.Complaints[0].Status != "OPEN" || got.Complaints[0].RaisedBy != "CUSTOMER" || len(got.Complaints[0].Actions) != 0 {
		t.Fatalf("customer view = %+v", got.Complaints)
	}
	c := got.Complaints[0]
	s.expect(s.do(call{method: "POST", path: "/api/v1" + raise, body: complaint("WRONG_ITEM", asset, "sai size", mine), cookie: s.customer}),
		http.StatusConflict, "rentals.complaint_duplicate")
	s.send(s.customer, "POST", "/delivery-complaints/"+c.ID+"/accept", `{"fault":"STORE","note":"x"}`, http.StatusForbidden)
	if staff := s.complaints(s.staff, id); !slices.Equal(staff.Complaints[0].Actions, []string{"accept", "reject"}) {
		t.Fatalf("staff actions = %v", staff.Complaints[0].Actions)
	}

	photo := c.Evidence[0]
	for who, status := range map[*http.Cookie]int{s.customer: http.StatusOK, s.staff: http.StatusOK, stranger: http.StatusNotFound, s.money: http.StatusNotFound} {
		w := s.do(call{method: "GET", path: photo, cookie: who})
		if w.Code != status {
			t.Errorf("photo read: %d, want %d", w.Code, status)
		}
		if status == http.StatusOK && w.Header().Get("Cache-Control") != "private, no-store" {
			t.Errorf("cache-control = %q", w.Header().Get("Cache-Control"))
		}
	}
	if w := s.do(call{method: "GET", path: "/api/v1/media/" + strings.TrimPrefix(photo, "/api/v1/evidence/")}); w.Code != http.StatusNotFound {
		t.Fatalf("a complaint photo is served publicly: %d", w.Code)
	}
	if w := s.do(call{method: "GET", path: photo}); w.Code != http.StatusUnauthorized {
		t.Fatalf("anonymous read: %d", w.Code)
	}

	s.shop.Set(pgtest.Local(t, "2026-11-10 11:00")) // two hours after delivery
	s.expect(s.do(call{method: "POST", path: "/api/v1" + raise, body: complaint("MISSING_ITEM", asset, "thiếu"), cookie: s.staff}),
		http.StatusConflict, "rentals.complaint_window_closed")
	if got := s.complaints(s.customer, id); slices.Contains(got.Actions, "complain") {
		t.Fatal("the window is over but complaining is still offered")
	}

	// Picked up at the counter: checked in front of the customer.
	s.f.Assets(s.c.JacketM, 1)
	counterBooking := s.place(s.customer, "k2", "")
	path := "/bookings/" + counterBooking.ID
	counter := s.firstAsset(path)
	s.handOver(path, counter)
	s.expect(s.do(call{method: "POST", path: "/api/v1" + path + "/delivery-complaints", body: complaint("MISSING_ITEM", counter, "thiếu"), cookie: s.customer}),
		http.StatusBadRequest, "rentals.complaint_not_allowed")
}

// T04-T3: a damaged item is collected at once by a free courier and a free
// replacement goes out; the booking's own legs are untouched.
func TestAcceptedComplaintIsReplacedAndCollected(t *testing.T) {
	s := newShop(t)
	s.f.Assets(s.c.JacketM, 1)
	id, asset := s.delivered()
	s.f.Assets(s.c.JacketM, 1) // a second jacket for the replacement
	got := decode[complaintDetail](t, s.send(s.customer, "POST", "/bookings/"+id+"/delivery-complaints",
		complaint("DAMAGED_ON_ARRIVAL", asset, "rách tay áo", s.evidence(s.customer)), http.StatusCreated))
	c := got.Complaints[0].ID
	on := "/delivery-complaints/" + c

	s.expect(s.do(call{method: "POST", path: "/api/v1" + on + "/accept", body: `{"fault":"STORE","note":"áo rách sẵn"}`, cookie: s.staff}), http.StatusBadRequest, "")
	s.expect(s.do(call{method: "POST", path: "/api/v1" + on + "/accept", body: `{"fault":"CUSTOMER","note":"x","collection_date":"2026-11-11","collection_window_id":"deliver-am"}`, cookie: s.staff}),
		http.StatusBadRequest, "")
	got = decode[complaintDetail](t, s.send(s.staff, "POST", on+"/accept",
		`{"fault":"STORE","note":"áo rách sẵn","collection_date":"2026-11-10","collection_window_id":"deliver-pm"}`, http.StatusOK))
	accepted := got.Complaints[0]
	if accepted.Status != "ACCEPTED" || len(accepted.Shipments) != 1 || accepted.Shipments[0].Direction != "RETURN" ||
		!slices.Equal(accepted.Actions, []string{"replace", "refund"}) {
		t.Fatalf("accepted = %+v", accepted)
	}
	collection := accepted.Shipments[0].ID

	got = decode[complaintDetail](t, s.send(s.staff, "POST", on+"/replace",
		fmt.Sprintf(`{"note":"giao áo khác","shipment_code":%q,"date":"2026-11-10","window_id":"deliver-pm"}`, s.f.Prefix+"-REP"), http.StatusOK))
	replaced := got.Complaints[0]
	if replaced.Status != "RESOLVED_REPLACEMENT" || len(got.Items) != 2 || len(replaced.Shipments) != 2 {
		t.Fatalf("after the replacement: complaint %+v, items %+v", replaced, got.Items)
	}
	s.noAssetHeldTwice()
	var replacement string
	for _, sh := range replaced.Shipments {
		if sh.Direction == "OUTBOUND" {
			replacement = sh.ID
		}
	}
	s.send(s.staff, "POST", "/delivery/tasks/"+replacement+"/events", `{"status":"DELIVERED"}`, http.StatusOK)

	s.send(s.staff, "POST", "/delivery/tasks/"+collection+"/shipment", fmt.Sprintf(`{"shipment_code":%q}`, s.f.Prefix+"-COL"), http.StatusOK)
	s.send(s.staff, "POST", "/delivery/tasks/"+collection+"/events", `{"status":"PICKUP_CONFIRMED"}`, http.StatusOK)
	s.send(s.staff, "POST", "/delivery/tasks/"+collection+"/received", "", http.StatusOK)
	var status string
	if err := s.f.Pool.QueryRow(t.Context(), `SELECT status FROM assets WHERE id = $1`, asset).Scan(&status); err != nil {
		t.Fatal(err)
	}
	after := s.complaints(s.staff, id)
	if status != "NEEDS_INSPECTION" || after.Status != "RENTED" {
		t.Fatalf("collected asset %s, booking %s", status, after.Status)
	}
	if own := leg(s.deliveries(s.staff, id), "RETURN"); own.Status != "SCHEDULED" {
		t.Fatalf("the booking's own return leg changed: %+v", own)
	}
	if n := s.count(`SELECT count(*) FROM delivery_tasks WHERE complaint_id = $1 AND customer_fee <> 0`, c); n != 0 {
		t.Fatal("a complaint shipment charges the customer")
	}
}

// Decision D20: with nothing to replace with, staff refund the item's share
// of the rent once, through the approval flow.
func TestAcceptedComplaintIsRefundedOnce(t *testing.T) {
	s := newShop(t)
	s.f.Assets(s.c.JacketM, 1)
	id, asset := s.delivered()
	got := decode[complaintDetail](t, s.send(s.customer, "POST", "/bookings/"+id+"/delivery-complaints",
		complaint("MISSING_ITEM", asset, "không thấy áo trong kiện"), http.StatusCreated))
	on := "/delivery-complaints/" + got.Complaints[0].ID
	got = decode[complaintDetail](t, s.send(s.staff, "POST", on+"/accept", `{"fault":"CARRIER","note":"hãng làm rơi"}`, http.StatusOK))
	if len(got.Complaints[0].Shipments) != 0 {
		t.Fatal("a missing item is not collected")
	}
	s.expect(s.do(call{method: "POST", path: "/api/v1" + on + "/replace",
		body: fmt.Sprintf(`{"note":"x","shipment_code":%q,"date":"2026-11-10","window_id":"deliver-pm"}`, s.f.Prefix+"-R"), cookie: s.staff}),
		http.StatusConflict, "inventory.insufficient")
	s.send(s.staff, "POST", on+"/refund", `{"note":""}`, http.StatusBadRequest)
	got = decode[complaintDetail](t, s.send(s.staff, "POST", on+"/refund", `{"note":"hết áo M"}`, http.StatusOK))
	c := got.Complaints[0]
	if c.Status != "RESOLVED_REFUND" || c.Credit == nil || c.Credit.Amount != 50_000 || len(c.Actions) != 0 {
		t.Fatalf("refunded = %+v", c)
	}
	if !slices.ContainsFunc(got.Finance.Refunds, func(r struct{ Status string }) bool { return r.Status == "REQUESTED" }) {
		t.Fatalf("refunds = %+v", got.Finance.Refunds)
	}
	s.expect(s.do(call{method: "POST", path: "/api/v1" + on + "/refund", body: `{"note":"lần nữa"}`, cookie: s.staff}), http.StatusConflict, "")
	if n := s.count(`SELECT count(*) FROM refunds WHERE booking_id = $1`, id); n != 1 {
		t.Fatalf("refunds = %d, want 1", n)
	}
}

// T04: a replacement and a new booking race for the last free jacket.
func TestComplaintReplacementRacesForTheLastAsset(t *testing.T) {
	s := newCrowd(t)
	s.f.Assets(s.c.JacketM, 1)
	id, asset := s.delivered()
	got := decode[complaintDetail](t, s.send(s.customer, "POST", "/bookings/"+id+"/delivery-complaints",
		complaint("WRONG_ITEM", asset, "sai size", s.evidence(s.customer)), http.StatusCreated))
	on := "/api/v1/delivery-complaints/" + got.Complaints[0].ID
	s.send(s.staff, "POST", strings.TrimPrefix(on, "/api/v1")+"/accept",
		`{"fault":"STORE","note":"đóng nhầm size","collection_date":"2026-11-10","collection_window_id":"deliver-pm"}`, http.StatusOK)
	s.f.Assets(s.c.JacketM, 1)
	rival := s.signIn("rival")
	answers := s.raceForStock(s.c.JacketM,
		call{method: "POST", path: on + "/replace", cookie: s.staff,
			body: fmt.Sprintf(`{"note":"giao lại","shipment_code":%q,"date":"2026-11-10","window_id":"deliver-pm"}`, s.f.Prefix+"-RACE")},
		s.bookingCall(rival, s.order(s.c.JacketM, "2026-11-11", "r1", "")),
	)
	tally := s.tally(answers)
	if tally[http.StatusOK]+tally[http.StatusCreated] != 1 || tally[http.StatusConflict] != 1 {
		for _, w := range answers {
			t.Log(w.Code, w.Body)
		}
		t.Fatalf("answers = %v, want one winner and one 409", tally)
	}
	s.noAssetHeldTwice()
}

// D49: the shop hears about a new complaint and the customer about each
// decision, in the same transaction as the change.
func TestComplaintEmails(t *testing.T) {
	s := newShop(t)
	s.f.Assets(s.c.JacketM, 1)
	id, asset := s.delivered()
	before := s.count(`SELECT count(*) FROM notification_outbox WHERE kind IN ('shop_new_complaint', 'complaint_rejected')`)
	got := decode[complaintDetail](t, s.send(s.customer, "POST", "/bookings/"+id+"/delivery-complaints",
		complaint("MISSING_ITEM", asset, "không thấy áo"), http.StatusCreated))
	s.send(s.staff, "POST", "/delivery-complaints/"+got.Complaints[0].ID+"/reject", `{"note":"áo có trong kiện"}`, http.StatusOK)
	for kind, want := range map[string]int{"shop_new_complaint": 1, "complaint_rejected": 1} {
		if n := s.count(`SELECT count(*) FROM notification_outbox WHERE kind = $1`, kind); n < want {
			t.Fatalf("%s emails = %d", kind, n)
		}
	}
	if after := s.count(`SELECT count(*) FROM notification_outbox WHERE kind IN ('shop_new_complaint', 'complaint_rejected')`); after != before+2 {
		t.Fatalf("complaint emails %d → %d, want two more", before, after)
	}
}
