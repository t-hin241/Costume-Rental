package httpapi_test

import (
	"fmt"
	"net/http"
	"slices"
	"strings"
	"testing"

	"webee_rentor/internal/identity"
	"webee_rentor/internal/platform/postgres/pgtest"
)

type itemBody struct {
	AssetID      string   `json:"asset_id"`
	State        string   `json:"state"`
	AllocationID *string  `json:"allocation_id"`
	Actions      []string `json:"actions"`
}

type contactNoteBody struct {
	ID      string `json:"id"`
	Outcome string `json:"outcome"`
	Note    string `json:"note"`
	Actor   string `json:"actor"`
}

type staffDetailBody struct {
	Status       string            `json:"status"`
	Actions      []string          `json:"actions"`
	Items        []itemBody        `json:"items"`
	ContactNotes []contactNoteBody `json:"contact_notes"`
}

type alertsBody struct {
	Overdue []struct {
		Booking     struct{ ID string } `json:"booking"`
		LastContact *contactNoteBody    `json:"last_contact"`
	} `json:"overdue"`
	Conflicts []struct {
		Kind           string `json:"kind"`
		OverdueBooking struct {
			ID       string `json:"id"`
			Customer *struct {
				Name string `json:"name"`
			} `json:"customer"`
		} `json:"overdue_booking"`
		Endangered []struct {
			Booking      struct{ ID string } `json:"booking"`
			AllocationID *string             `json:"allocation_id"`
			Actions      []string            `json:"actions"`
			LastContact  *contactNoteBody    `json:"last_contact"`
		} `json:"endangered"`
	} `json:"conflicts"`
}

func (s *shop) staffView(who *http.Cookie, booking string) staffDetailBody {
	s.t.Helper()
	return decode[staffDetailBody](s.t, s.send(who, "GET", "/bookings/"+booking, "", http.StatusOK))
}

func replace(reason string) string { return fmt.Sprintf(`{"reason":%q}`, reason) }

// T02: staff swap a broken asset for another of the same size before
// handover; nobody else may, and an allocation of another booking is not
// reachable through this one.
func TestStaffReplaceAnAssetBeforeHandover(t *testing.T) {
	s := newShop(t)
	s.f.Assets(s.c.JacketM, 3)
	b := s.place(s.customer, "k1", "")
	other := s.place(s.signIn("other"), "k2", "")
	path := "/bookings/" + b.ID

	mine := s.staffView(s.customer, b.ID)
	if len(mine.Items) != 1 || mine.Items[0].AllocationID != nil || len(mine.Items[0].Actions) != 0 || mine.ContactNotes == nil {
		t.Fatalf("customer view of the items = %+v", mine)
	}
	desk := s.staffView(s.staff, b.ID)
	held := desk.Items[0]
	if held.AllocationID == nil || !slices.Equal(held.Actions, []string{"replace_asset"}) {
		t.Fatalf("staff view of the item = %+v", held)
	}
	swap := path + "/allocations/" + *held.AllocationID + "/replace"
	for _, who := range []*http.Cookie{s.customer, s.money, s.signIn("stock", identity.RoleInventoryManager), s.signIn("stranger")} {
		s.send(who, "POST", swap, replace("x"), http.StatusForbidden)
	}
	s.expect(s.do(call{method: "POST", path: "/api/v1" + swap, body: replace(" "), cookie: s.staff}), http.StatusBadRequest, "rentals.reason_required")
	theirs := *s.staffView(s.staff, other.ID).Items[0].AllocationID
	s.expect(s.do(call{method: "POST", path: "/api/v1" + path + "/allocations/" + theirs + "/replace", body: replace("x"), cookie: s.staff}),
		http.StatusBadRequest, "rentals.asset_mismatch")
	if got := s.staffView(s.staff, other.ID).Items[0]; *got.AllocationID != theirs {
		t.Fatalf("another booking's allocation moved: %+v", got)
	}

	after := decode[staffDetailBody](t, s.send(s.staff, "POST", swap, replace("khóa kéo hỏng"), http.StatusOK))
	if len(after.Items) != 1 || after.Items[0].AssetID == held.AssetID || *after.Items[0].AllocationID == *held.AllocationID {
		t.Fatalf("after the swap = %+v", after.Items)
	}
	s.noAssetHeldTwice()

	s.handOver(path, after.Items[0].AssetID)
	out := s.staffView(s.staff, b.ID)
	if out.Items[0].AllocationID != nil || len(out.Items[0].Actions) != 0 {
		t.Fatalf("a handed-over item offers %+v", out.Items[0])
	}
	s.expect(s.do(call{method: "POST", path: "/api/v1" + path + "/allocations/" + *after.Items[0].AllocationID + "/replace", body: replace("x"), cookie: s.staff}),
		http.StatusConflict, "rentals.invalid_transition")
}

// T02: with no other asset of the size free, the answer says so and the
// booking keeps what it has.
func TestReplacingWithNoOtherAssetSaysSo(t *testing.T) {
	s := newShop(t)
	s.f.Assets(s.c.JacketM, 1)
	b := s.place(s.customer, "k1", "")
	held := s.staffView(s.staff, b.ID).Items[0]
	s.expect(s.do(call{method: "POST", path: "/api/v1/bookings/" + b.ID + "/allocations/" + *held.AllocationID + "/replace", body: replace("áo hỏng"), cookie: s.staff}),
		http.StatusConflict, "rentals.no_replacement_asset")
	if got := s.staffView(s.staff, b.ID).Items[0]; got.AssetID != held.AssetID {
		t.Fatalf("the booking lost its asset: %+v", got)
	}
}

// T02: a swap and a new booking race for the last free jacket: exactly one
// gets it and no asset is held twice.
func TestReplacingRacesANewBookingForTheLastAsset(t *testing.T) {
	s := newCrowd(t)
	s.f.Assets(s.c.JacketM, 2)
	b := s.place(s.customer, "k1", "")
	held := s.staffView(s.staff, b.ID).Items[0]
	// The held jacket broke: only the other one is left for anybody.
	s.send(s.signIn("stock", identity.RoleInventoryManager), "POST", "/inventory/assets/"+held.AssetID+"/status",
		`{"action":"asset.send_to_repair","reason":"broken zip","checklist_completed":false}`, http.StatusOK)
	rival := s.signIn("rival")
	answers := s.raceForStock(s.c.JacketM,
		call{method: "POST", path: "/api/v1/bookings/" + b.ID + "/allocations/" + *held.AllocationID + "/replace", body: replace("áo hỏng"), cookie: s.staff},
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
	if n := s.count(`SELECT count(*) FROM allocations WHERE booking_id = $1 AND status = 'ACTIVE'`, b.ID); n != 1 {
		t.Fatalf("the booking holds %d allocations, want 1 whoever won", n)
	}
	want := 1 // the swap won: the broken jacket was released
	if answers[1].Code == http.StatusCreated {
		want = 2 // the rival won: the booking keeps the broken jacket until staff decide
	}
	if n := s.heldOn(s.c.JacketM); n != want {
		t.Fatalf("%d active allocations, want %d", n, want)
	}
}

// T02-T3: staff note reaching a customer; the note stays with staff and
// shows on the alert.
func TestContactNotesStayWithStaff(t *testing.T) {
	s := newShop(t)
	path, _ := s.rented()
	id := strings.TrimPrefix(path, "/bookings/")
	note := `{"outcome":"REACHED","note":"khách hẹn trả 18h"}`
	for _, who := range []*http.Cookie{s.customer, s.money, s.signIn("stock", identity.RoleInventoryManager), s.signIn("stranger")} {
		s.send(who, "POST", path+"/contact-notes", note, http.StatusForbidden)
	}
	s.expect(s.do(call{method: "POST", path: "/api/v1" + path + "/contact-notes", body: `{"outcome":"MAYBE"}`, cookie: s.staff}), http.StatusBadRequest, "")
	s.expect(s.do(call{method: "POST", path: "/api/v1" + path + "/contact-notes", body: `{"outcome":"REACHED","note":"x","booking_id":"other"}`, cookie: s.staff}), http.StatusBadRequest, "")
	got := decode[contactNoteBody](t, s.send(s.staff, "POST", path+"/contact-notes", note, http.StatusCreated))
	if got.Outcome != "REACHED" || got.Note != "khách hẹn trả 18h" || got.Actor == "" {
		t.Fatalf("note = %+v", got)
	}
	if v := s.staffView(s.staff, id); len(v.ContactNotes) != 1 || v.ContactNotes[0].ID != got.ID {
		t.Fatalf("staff view notes = %+v", v.ContactNotes)
	}
	if v := s.staffView(s.customer, id); len(v.ContactNotes) != 0 {
		t.Fatalf("the customer sees staff notes: %+v", v.ContactNotes)
	}
	if n := s.count(`SELECT count(*) FROM audit_events WHERE resource_id = $1 AND action = 'booking.note_contact'`, id); n != 1 {
		t.Fatalf("audit events = %d", n)
	}
	if n := s.count(`SELECT count(*) FROM audit_events WHERE resource_id = $1 AND (reason LIKE '%18h%' OR refs::text LIKE '%18h%' OR changes::text LIKE '%18h%')`, id); n != 0 {
		t.Fatal("the note text was copied into the audit log")
	}

	s.shop.Set(pgtest.Local(t, "2026-11-13 10:00")) // two days late
	alerts := decode[alertsBody](t, s.send(s.staff, "GET", "/ops/alerts", "", http.StatusOK))
	i := slices.IndexFunc(alerts.Overdue, func(o struct {
		Booking     struct{ ID string } `json:"booking"`
		LastContact *contactNoteBody    `json:"last_contact"`
	}) bool {
		return o.Booking.ID == id
	})
	if i < 0 || alerts.Overdue[i].LastContact == nil || alerts.Overdue[i].LastContact.ID != got.ID {
		t.Fatalf("overdue alerts = %+v", alerts.Overdue)
	}
}

// Decision D42 and T02: a late courier delivery that pushes the due time into
// the next booking of the asset warns staff at once, before anything is
// overdue; staff move the next booking to another jacket and the warning goes.
func TestALateDeliveryWarnsAboutTheNextBookingAtOnce(t *testing.T) {
	s := newShop(t)
	s.f.Assets(s.c.JacketM, 1)
	first := decode[detailBody](t, s.send(s.customer, "POST", "/bookings", s.courierOrder("k1"), http.StatusCreated))
	path := "/bookings/" + first.ID
	nextOrder := strings.Replace(s.order(s.c.JacketM, "2026-11-12", "n1", ""), `"slot_id":"morning"`, `"slot_id":"afternoon"`, 1)
	next := decode[detailBody](t, s.send(s.signIn("next"), "POST", "/bookings", nextOrder, http.StatusCreated))
	s.f.Assets(s.c.JacketM, 1) // a second jacket arrives after both bookings

	s.act(s.money, path+"/payments", pay("p1", "CASH", map[string]int64{"RESERVATION": 15_000}))
	s.act(s.staff, path+"/confirm", "")
	s.act(s.staff, path+"/start-preparation", "")
	s.act(s.money, path+"/payments", pay("p2", "CASH", map[string]int64{"RENTAL": 95_000, "SECURITY": 300_000}))
	out := leg(s.deliveries(s.staff, first.ID), "OUTBOUND")
	s.send(s.staff, "POST", "/delivery/tasks/"+out.ID+"/shipment", fmt.Sprintf(`{"shipment_code":%q}`, s.f.Prefix+"-LATE"), http.StatusOK)
	s.shop.Set(pgtest.Local(t, "2026-11-10 06:00"))
	s.act(s.staff, path+"/handover", fmt.Sprintf(`{"checklist_completed":true,"delivered":[{"asset_id":%q,"preexisting_issues":""}]}`, s.firstAsset(path)))
	if a := decode[alertsBody](t, s.send(s.staff, "GET", "/ops/alerts", "", http.StatusOK)); len(a.Conflicts) != 0 {
		t.Fatalf("conflicts before any delay = %+v", a.Conflicts)
	}

	s.shop.Set(pgtest.Local(t, "2026-11-10 12:00")) // three hours after the window
	s.send(s.staff, "POST", "/delivery/tasks/"+out.ID+"/events", `{"status":"DELIVERED"}`, http.StatusOK)
	if n := s.count(`SELECT count(*) FROM allocations WHERE booking_id = $1 AND needed_until IS NOT NULL`, first.ID); n != 1 {
		t.Fatalf("allocations keeping the needed time = %d", n)
	}
	a := decode[alertsBody](t, s.send(s.staff, "GET", "/ops/alerts", "", http.StatusOK))
	if len(a.Conflicts) != 1 || a.Conflicts[0].Kind != "LATE_DELIVERY" || a.Conflicts[0].OverdueBooking.ID != first.ID ||
		len(a.Conflicts[0].Endangered) != 1 || a.Conflicts[0].Endangered[0].Booking.ID != next.ID {
		t.Fatalf("conflicts = %+v", a.Conflicts)
	}
	waiting := a.Conflicts[0].Endangered[0]
	if waiting.AllocationID == nil || !slices.Equal(waiting.Actions, []string{"replace_asset"}) {
		t.Fatalf("endangered booking offers %+v", waiting)
	}
	for _, o := range a.Overdue {
		if o.Booking.ID == first.ID {
			t.Fatal("a late delivery is not a late return")
		}
	}
	stock := decode[alertsBody](t, s.send(s.signIn("stock", identity.RoleInventoryManager), "GET", "/ops/alerts", "", http.StatusOK))
	if len(stock.Conflicts) != 1 || stock.Conflicts[0].Endangered[0].AllocationID != nil || len(stock.Conflicts[0].Endangered[0].Actions) != 0 {
		t.Fatalf("inventory view = %+v", stock.Conflicts)
	}

	note := decode[contactNoteBody](t, s.send(s.staff, "POST", "/bookings/"+next.ID+"/contact-notes", `{"outcome":"UNREACHABLE"}`, http.StatusCreated))
	a = decode[alertsBody](t, s.send(s.staff, "GET", "/ops/alerts", "", http.StatusOK))
	if got := a.Conflicts[0].Endangered[0].LastContact; got == nil || got.ID != note.ID || got.Outcome != "UNREACHABLE" {
		t.Fatalf("last contact = %+v", got)
	}

	s.send(s.staff, "POST", "/bookings/"+next.ID+"/allocations/"+*waiting.AllocationID+"/replace", replace("áo đang ở chỗ khách giao muộn"), http.StatusOK)
	s.noAssetHeldTwice()
	if a := decode[alertsBody](t, s.send(s.staff, "GET", "/ops/alerts", "", http.StatusOK)); len(a.Conflicts) != 0 {
		t.Fatalf("conflicts after moving the next booking = %+v", a.Conflicts)
	}
}
