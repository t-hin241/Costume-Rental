package httpapi_test

import (
	"fmt"
	"net/http"
	"strings"
	"testing"

	"webee_rentor/internal/platform/postgres/pgtest"
)

type carrierTask struct {
	ID       string                  `json:"id"`
	Status   string                  `json:"status"`
	ToBook   bool                    `json:"to_book"`
	Final    *struct{ Amount int64 } `json:"carrier_fee_final"`
	Customer struct{ Amount int64 }  `json:"customer_fee"`
	Items    []struct {
		AssetID string `json:"asset_id"`
		Lost    bool   `json:"lost"`
		Damaged bool   `json:"damaged"`
	} `json:"items"`
}

// courierPair is a courier booking of two jackets handed to the courier on
// 2026-11-10 at 06:00. It returns the booking and both assets.
func (s *shop) courierPair() (string, []string) {
	s.t.Helper()
	order := strings.Replace(s.courierOrder("k1"), `"quantity":1`, `"quantity":2`, 1)
	b := decode[detailBody](s.t, s.send(s.customer, "POST", "/bookings", order, http.StatusCreated))
	path := "/bookings/" + b.ID
	type money struct {
		Finance struct {
			Reservation struct{ Amount int64 } `json:"reservation_deposit"`
			Security    struct{ Amount int64 } `json:"security_required"`
			Outstanding struct{ Amount int64 } `json:"outstanding"`
		} `json:"finance"`
	}
	m := decode[money](s.t, s.send(s.staff, "GET", path, "", http.StatusOK)).Finance
	s.act(s.money, path+"/payments", pay("p1", "CASH", map[string]int64{"RESERVATION": m.Reservation.Amount}))
	s.act(s.staff, path+"/confirm", "")
	s.act(s.staff, path+"/start-preparation", "")
	d := decode[detailBody](s.t, s.send(s.staff, "GET", path, "", http.StatusOK))
	m = decode[money](s.t, s.send(s.staff, "GET", path, "", http.StatusOK)).Finance
	s.act(s.money, path+"/payments", pay("p2", "CASH", map[string]int64{"RENTAL": m.Outstanding.Amount - m.Security.Amount, "SECURITY": m.Security.Amount}))
	out := leg(s.deliveries(s.staff, b.ID), "OUTBOUND")
	s.send(s.staff, "POST", "/delivery/tasks/"+out.ID+"/shipment", fmt.Sprintf(`{"shipment_code":%q,"estimated_fee":{"amount":25000,"currency":"VND"}}`, s.f.Prefix+"-OUT"), http.StatusOK)
	s.shop.Set(pgtest.Local(s.t, "2026-11-10 06:00"))
	assets := []string{d.Items[0].AssetID, d.Items[1].AssetID}
	s.act(s.staff, path+"/handover", fmt.Sprintf(`{"checklist_completed":true,"delivered":[{"asset_id":%q,"preexisting_issues":""},{"asset_id":%q,"preexisting_issues":""}]}`, assets[0], assets[1]))
	return b.ID, assets
}

func (s *shop) assetStatus(id string) string {
	s.t.Helper()
	var st string
	if err := s.f.Pool.QueryRow(s.t.Context(), `SELECT status FROM assets WHERE id = $1`, id).Scan(&st); err != nil {
		s.t.Fatal(err)
	}
	return st
}

func (s *shop) task(booking, direction string) carrierTask {
	s.t.Helper()
	items := decode[struct{ Items []carrierTask }](s.t, s.send(s.staff, "GET", "/bookings/"+booking+"/deliveries", "", http.StatusOK)).Items
	for _, d := range s.deliveries(s.staff, booking) {
		if d.Direction == direction && !strings.Contains(d.Status, "CANCEL") {
			for _, t := range items {
				if t.ID == d.ID {
					return t
				}
			}
		}
	}
	s.t.Fatalf("no %s shipment", direction)
	return carrierTask{}
}

// T05: the carrier loses one jacket on the way back; the customer pays
// nothing for it, it is MISSING and its allocation closes, while the other
// jacket in the parcel comes back as usual.
func TestCarrierLostItemIsNotChargedToTheCustomer(t *testing.T) {
	s := newShop(t)
	s.f.Assets(s.c.JacketM, 2)
	id, assets := s.courierPair()
	out := s.task(id, "OUTBOUND")
	s.shop.Set(pgtest.Local(t, "2026-11-10 09:00"))
	s.send(s.staff, "POST", "/delivery/tasks/"+out.ID+"/events", `{"status":"DELIVERED"}`, http.StatusOK)

	back := s.task(id, "RETURN")
	s.send(s.staff, "POST", "/delivery/tasks/"+back.ID+"/items", fmt.Sprintf(`{"outcome":"LOST","asset_ids":[%q],"reason":"x"}`, assets[0]), http.StatusBadRequest) // nothing handed over yet
	s.send(s.staff, "POST", "/delivery/tasks/"+back.ID+"/shipment", fmt.Sprintf(`{"shipment_code":%q}`, s.f.Prefix+"-BACK"), http.StatusOK)
	s.shop.Set(pgtest.Local(t, "2026-11-11 08:00"))
	s.send(s.staff, "POST", "/delivery/tasks/"+back.ID+"/events", `{"status":"PICKUP_CONFIRMED"}`, http.StatusOK)

	items := "/delivery/tasks/" + back.ID + "/items"
	lost := fmt.Sprintf(`{"outcome":"LOST","asset_ids":[%q],"reason":"hãng báo thất lạc"}`, assets[0])
	s.send(s.customer, "POST", items, lost, http.StatusForbidden)
	s.send(s.staff, "POST", items, `{"outcome":"LOST","asset_ids":["someone-else"],"reason":"x"}`, http.StatusBadRequest)
	s.send(s.staff, "POST", items, fmt.Sprintf(`{"outcome":"LOST","asset_ids":[%q],"reason":" "}`, assets[0]), http.StatusBadRequest)
	got := decode[carrierTask](t, s.send(s.staff, "POST", items, lost, http.StatusOK))
	if got.Status == "LOST" {
		t.Fatal("one lost jacket does not lose the parcel")
	}
	if st := s.assetStatus(assets[0]); st != "MISSING" {
		t.Fatalf("lost asset %s", st)
	}
	if n := s.count(`SELECT count(*) FROM allocations WHERE asset_id = $1 AND booking_id = $2 AND status = 'CLOSED'`, assets[0], id); n != 1 {
		t.Fatalf("closed allocations of the lost jacket = %d", n)
	}
	s.send(s.staff, "POST", items, lost, http.StatusConflict) // already resolved

	s.shop.Set(pgtest.Local(t, "2026-11-13 10:00")) // the other jacket arrives two days late
	s.send(s.staff, "POST", "/delivery/tasks/"+back.ID+"/received", "", http.StatusOK)
	if st := s.assetStatus(assets[1]); st != "NEEDS_INSPECTION" {
		t.Fatalf("returned jacket %s", st)
	}
	if b := decode[detailBody](t, s.send(s.staff, "GET", "/bookings/"+id, "", http.StatusOK)); b.Status != "RETURN_INSPECTION" {
		t.Fatalf("booking %s", b.Status)
	}
	if n := s.count(`SELECT count(*) FROM fee_assessments WHERE booking_id = $1`, id); n != 0 {
		t.Fatalf("%d fees: the customer handed both jackets over on time", n)
	}
}

// T05: a parcel lost on the way out is lost as a whole: the shipment is LOST
// and the rental ends with nothing charged for the items.
func TestCarrierLosesTheWholeParcel(t *testing.T) {
	s := newShop(t)
	s.f.Assets(s.c.JacketM, 2)
	id, assets := s.courierPair()
	out := s.task(id, "OUTBOUND")
	got := decode[carrierTask](t, s.send(s.staff, "POST", "/delivery/tasks/"+out.ID+"/items",
		fmt.Sprintf(`{"outcome":"LOST","asset_ids":[%q,%q],"reason":"kiện thất lạc"}`, assets[0], assets[1]), http.StatusOK))
	if got.Status != "LOST" || len(got.Items) != 2 || !got.Items[0].Lost || !got.Items[1].Lost {
		t.Fatalf("shipment = %+v", got)
	}
	if b := decode[detailBody](t, s.send(s.staff, "GET", "/bookings/"+id, "", http.StatusOK)); b.Status != "RETURN_INSPECTION" {
		t.Fatalf("booking %s", b.Status)
	}
	if n := s.count(`SELECT count(*) FROM fee_assessments WHERE booking_id = $1`, id); n != 0 {
		t.Fatalf("%d fees for a parcel the carrier lost", n)
	}
}

// T05: damage the carrier reported blocks a damage fee unless staff confirm
// new damage with evidence.
func TestCarrierDamageNeedsProofOfNewDamage(t *testing.T) {
	s := newShop(t)
	s.f.Assets(s.c.JacketM, 2)
	id, assets := s.courierPair()
	out := s.task(id, "OUTBOUND")
	s.shop.Set(pgtest.Local(t, "2026-11-10 09:00"))
	s.send(s.staff, "POST", "/delivery/tasks/"+out.ID+"/events", `{"status":"DELIVERED"}`, http.StatusOK)
	got := decode[carrierTask](t, s.send(s.staff, "POST", "/delivery/tasks/"+out.ID+"/items",
		fmt.Sprintf(`{"outcome":"DAMAGED","asset_ids":[%q],"reason":"hãng báo móp hộp"}`, assets[0]), http.StatusOK))
	if got.Status != "DELIVERED" || !got.Items[0].Damaged && !got.Items[1].Damaged {
		t.Fatalf("shipment = %+v", got)
	}
	path := "/bookings/" + id
	s.shop.Set(pgtest.Local(t, "2026-11-11 08:00"))
	s.act(s.staff, path+"/returns", fmt.Sprintf(`{"asset_ids":[%q]}`, assets[0]))
	s.act(s.staff, path+"/inspections", fmt.Sprintf(`{"asset_id":%q,"conditions":["MINOR_REPAIRABLE"],"notes":"rách","evidence":["a"]}`, assets[0]))
	fee := func(confirmed bool) string {
		return fmt.Sprintf(`{"asset_id":%q,"kind":"DAMAGE_REPAIR","amount":{"amount":50000,"currency":"VND"},"basis":"sửa","evidence":["b"],"confirmed_new_damage":%t}`, assets[0], confirmed)
	}
	s.expect(s.do(call{method: "POST", path: "/api/v1" + path + "/fees", body: fee(false), cookie: s.staff}), http.StatusBadRequest, "rentals.new_damage_unproven")
	s.send(s.staff, "POST", path+"/fees", fee(true), http.StatusCreated)
}

// T05: the carrier's final fee is stored for reconciliation; what the
// customer paid never changes, and recording again keeps one value.
func TestFinalCarrierFeeIsReconciled(t *testing.T) {
	s := newShop(t)
	s.f.Assets(s.c.JacketM, 2)
	id, _ := s.courierPair()
	out := s.task(id, "OUTBOUND")
	back := s.task(id, "RETURN")
	s.send(s.staff, "POST", "/delivery/tasks/"+back.ID+"/final-fee", `{"amount":{"amount":30000,"currency":"VND"}}`, http.StatusConflict) // not booked
	s.send(s.customer, "POST", "/delivery/tasks/"+out.ID+"/final-fee", `{"amount":{"amount":30000,"currency":"VND"}}`, http.StatusForbidden)
	s.send(s.staff, "POST", "/delivery/tasks/"+out.ID+"/final-fee", `{"amount":{"amount":-1,"currency":"VND"}}`, http.StatusBadRequest)
	for range 2 {
		got := decode[carrierTask](t, s.send(s.staff, "POST", "/delivery/tasks/"+out.ID+"/final-fee", `{"amount":{"amount":40000,"currency":"VND"}}`, http.StatusOK))
		if got.Final == nil || got.Final.Amount != 40_000 || got.Customer.Amount != out.Customer.Amount {
			t.Fatalf("after the final fee: %+v", got)
		}
	}
	if n := s.count(`SELECT count(*) FROM audit_events WHERE resource_id = $1 AND action = 'delivery.final_fee_recorded'`, out.ID); n != 2 {
		t.Fatalf("audit events = %d", n)
	}

	report := "/admin/finance/freight?from=2026-11-01&to=2026-11-30"
	s.send(s.staff, "GET", report, "", http.StatusForbidden)
	rows := decode[struct {
		Items []struct {
			TaskID          string `json:"task_id"`
			Final           struct{ Amount int64 }
			Variance        struct{ Amount int64 }
			StoreCost       struct{ Amount int64 } `json:"store_cost"`
			CustomerFee     struct{ Amount int64 } `json:"customer_fee"`
			WithinTolerance bool                   `json:"within_tolerance"`
		}
	}](t, s.send(s.money, "GET", report, "", http.StatusOK)).Items
	if len(rows) != 1 || rows[0].TaskID != out.ID || rows[0].Variance.Amount != 15_000 || rows[0].WithinTolerance ||
		rows[0].StoreCost.Amount != 40_000-rows[0].CustomerFee.Amount {
		t.Fatalf("freight = %+v", rows)
	}
	s.send(s.money, "GET", "/admin/finance/freight?from=2026-11-30&to=2026-11-01", "", http.StatusBadRequest)
}

// T05-T3: a courier pickup shows as to book from a day before its window
// ends, on the board and in today's counters, until staff book it; reading
// it again never adds anything. Counters are shop-wide, so the test looks at
// its own pickup and at how the counter moves.
func TestReturnPickupsToBook(t *testing.T) {
	s := newShop(t)
	s.f.Assets(s.c.JacketM, 2)
	id, _ := s.courierPair()
	back := s.task(id, "RETURN").ID
	count := func() int {
		return decode[struct {
			Counters map[string]int `json:"counters"`
		}](t, s.send(s.staff, "GET", "/ops/overview", "", http.StatusOK)).Counters["returns_to_book"]
	}
	listed := func() bool {
		items := decode[struct{ Items []carrierTask }](t, s.send(s.staff, "GET", "/delivery/tasks?to_book=true&page_size=100", "", http.StatusOK)).Items
		for _, it := range items {
			if it.ID == back {
				return it.ToBook
			}
		}
		return false
	}
	if listed() || s.task(id, "RETURN").ToBook {
		t.Fatal("a pickup two days away is not due yet")
	}
	s.shop.Set(pgtest.Local(t, "2026-11-10 12:00"))
	due := count()
	for range 2 {
		if !listed() || !s.task(id, "RETURN").ToBook || count() != due || due < 1 {
			t.Fatalf("due pickup: listed %v, count %d", listed(), count())
		}
	}
	s.send(s.staff, "POST", "/delivery/tasks/"+back+"/shipment", fmt.Sprintf(`{"shipment_code":%q}`, s.f.Prefix+"-BACK"), http.StatusOK)
	if listed() || count() != due-1 {
		t.Fatalf("a booked pickup is no longer to book: listed %v, count %d, was %d", listed(), count(), due)
	}
}
