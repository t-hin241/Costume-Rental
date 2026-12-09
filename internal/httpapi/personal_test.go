package httpapi_test

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"strings"
	"testing"
)

// D50: once terms are published a booking needs the version in force; the
// booking keeps the version and the time it was accepted.
func TestBookingNeedsTheTermsInForce(t *testing.T) {
	s := newShop(t)
	s.f.Assets(s.c.JacketM, 3)
	if got := decode[struct{ Terms *struct{ Version string } }](t, s.send(nil, "GET", "/policies/terms", "", http.StatusOK)); got.Terms != nil {
		t.Fatalf("terms before any were published: %+v", got.Terms)
	}
	s.place(s.customer, "k0", "") // no terms yet: nothing to accept
	// The package database is shared: take the terms out of force again so
	// other tests book without them.
	t.Cleanup(func() {
		if _, err := s.f.Pool.Exec(context.Background(), `UPDATE policy_documents SET active = false WHERE kind = 'TERMS'`); err != nil {
			t.Error(err)
		}
	})

	terms := `{"version":"%s","title":"Điều khoản thuê","body":"Nội dung do chủ cửa hàng soạn.","reason":"bản đầu"}`
	s.send(s.staff, "POST", "/admin/terms", fmt.Sprintf(terms, "v1"), http.StatusForbidden)
	s.send(s.a, "POST", "/admin/terms", fmt.Sprintf(terms, "v1"), http.StatusCreated)
	s.send(s.a, "POST", "/admin/terms", fmt.Sprintf(terms, "v2"), http.StatusCreated)
	if got := decode[struct {
		Terms struct{ Version, Body string }
	}](t, s.send(nil, "GET", "/policies/terms", "", http.StatusOK)); got.Terms.Version != "v2" {
		t.Fatalf("terms in force = %+v", got.Terms)
	}

	order := func(key, accepted string) string {
		return s.order(s.c.JacketM, "2026-11-11", key, fmt.Sprintf(`,"accepted_terms":%q`, accepted))
	}
	s.expect(s.do(call{method: "POST", path: "/api/v1/bookings", body: order("k1", ""), cookie: s.customer}), http.StatusBadRequest, "rentals.terms_not_accepted")
	s.expect(s.do(call{method: "POST", path: "/api/v1/bookings", body: order("k2", "v1"), cookie: s.customer}), http.StatusConflict, "rentals.terms_outdated")
	b := decode[struct {
		TermsVersion    *string `json:"terms_version"`
		TermsAcceptedAt *string `json:"terms_accepted_at"`
	}](t, s.send(s.customer, "POST", "/bookings", order("k3", "v2"), http.StatusCreated))
	if b.TermsVersion == nil || *b.TermsVersion != "v2" || b.TermsAcceptedAt == nil {
		t.Fatalf("booking terms = %+v", b)
	}
}

type closureState struct {
	Request *struct {
		ID     string `json:"id"`
		Status string `json:"status"`
		Note   string `json:"note"`
	} `json:"request"`
	Blockers []string `json:"blockers"`
}

// D50: a customer asks to close their account; it is refused while a
// booking is open, an admin closes it, and then the customer can no longer
// sign in and their personal data is gone, while the booking stays.
func TestAccountClosure(t *testing.T) {
	s := newShop(t)
	s.f.Assets(s.c.JacketM, 1)
	email, id := s.account("leaving")
	leaving, _ := s.login(email)
	s.send(leaving, "PUT", "/me/profile", `{"full_name":"Khách Rời Đi","phone":"0912345678"}`, http.StatusOK)
	b := decode[detailBody](t, s.send(leaving, "POST", "/bookings", s.courierOrder("k1"), http.StatusCreated))
	photo := s.evidence(leaving)

	s.expect(s.do(call{method: "POST", path: "/api/v1/me/account-closure", cookie: leaving}), http.StatusConflict, "retention.closure_blocked")
	if st := decode[closureState](t, s.send(leaving, "GET", "/me/account-closure", "", http.StatusOK)); len(st.Blockers) == 0 || st.Request != nil {
		t.Fatalf("state with an open booking = %+v", st)
	}
	s.send(leaving, "POST", "/bookings/"+b.ID+"/cancel", `{"reason":"CUSTOMER_REQUEST","note":"đổi ý"}`, http.StatusOK)

	s.send(leaving, "POST", "/me/account-closure", "", http.StatusCreated)
	s.expect(s.do(call{method: "POST", path: "/api/v1/me/account-closure", cookie: leaving}), http.StatusConflict, "retention.closure_open")
	s.send(leaving, "POST", "/me/account-closure/cancel", "", http.StatusNoContent)
	s.send(leaving, "POST", "/me/account-closure", "", http.StatusCreated)
	st := decode[closureState](t, s.send(leaving, "GET", "/me/account-closure", "", http.StatusOK))
	if st.Request == nil || st.Request.Status != "REQUESTED" {
		t.Fatalf("state = %+v", st)
	}
	queue := decode[struct {
		Items []struct {
			ID    string `json:"id"`
			Email string `json:"email"`
		}
	}](t, s.send(s.a, "GET", "/admin/account-closures", "", http.StatusOK))
	if len(queue.Items) != 1 || queue.Items[0].Email != email {
		t.Fatalf("queue = %+v", queue.Items)
	}
	decide := "/admin/account-closures/" + st.Request.ID
	s.send(s.staff, "POST", decide+"/complete", `{"reason":"x"}`, http.StatusForbidden)
	s.send(s.a, "POST", decide+"/complete", `{"reason":"khách yêu cầu qua tài khoản"}`, http.StatusNoContent)
	s.expect(s.do(call{method: "POST", path: "/api/v1" + decide + "/complete", body: `{"reason":"lần nữa"}`, cookie: s.a}), http.StatusConflict, "retention.closure_decided")

	s.send(leaving, "GET", "/me/profile", "", http.StatusUnauthorized)
	s.expect(s.do(call{method: "POST", path: "/api/v1/auth/login", body: creds(email, password)}), http.StatusUnauthorized, "")
	s.expect(s.do(call{method: "POST", path: "/api/v1/admin/users/" + string(id) + "/unlock", body: `{"reason":"mở lại"}`, cookie: s.a}), http.StatusConflict, "identity.account_closed")
	if n := s.count(`SELECT count(*) FROM customer_profiles WHERE user_id = $1`, id); n != 0 {
		t.Fatal("the profile survived the closure")
	}
	// The customer's side of each leg: where the parcel goes, or where it is
	// picked up from. The store's own address stays.
	if n := s.count(`SELECT count(*) FROM (SELECT CASE direction WHEN 'OUTBOUND' THEN to_address ELSE from_address END AS a
		FROM delivery_tasks WHERE customer_id = $1) x
		WHERE a->>'Line' <> '' OR a->>'Phone' <> '' OR a->>'RecipientName' <> '' OR a->>'WardCode' = ''`, id); n != 0 {
		t.Fatalf("%d shipments keep the customer's address (or lost the ward)", n)
	}
	if n := s.count(`SELECT count(*) FROM delivery_tasks WHERE customer_id = $1`, id); n != 2 {
		t.Fatalf("shipments = %d, want both legs kept", n)
	}
	if n := s.count(`SELECT count(*) FROM evidence_files WHERE name = $1`, photo); n != 0 {
		t.Fatal("an uploaded photo survived the closure")
	}
	if n := s.count(`SELECT count(*) FROM bookings WHERE id = $1`, b.ID); n != 1 {
		t.Fatal("the booking must stay")
	}
	if n := s.count(`SELECT count(*) FROM audit_events WHERE resource_id = $1 AND action = 'customer.account_closed'
		AND reason NOT LIKE '%0912345678%'`, string(id)); n != 1 {
		t.Fatalf("closure audit = %d", n)
	}
}

// D50: a customer downloads what the shop keeps about them, and only that.
func TestDataExport(t *testing.T) {
	s := newShop(t)
	s.f.Assets(s.c.JacketM, 2)
	mine := s.place(s.customer, "k1", "")
	theirs := s.place(s.signIn("other"), "k2", "")
	s.send(s.customer, "POST", "/me/support-requests", fmt.Sprintf(`{"topic":"BOOKING","subject":"Hỏi về đơn","message":"Cho tôi hỏi","booking_code":%q}`, mine.Code), http.StatusCreated)

	w := s.send(s.customer, "GET", "/me/data-export", "", http.StatusOK)
	if !strings.HasPrefix(w.Header().Get("Content-Disposition"), "attachment;") {
		t.Fatalf("disposition = %q", w.Header().Get("Content-Disposition"))
	}
	var got struct {
		Account  struct{ Email string }
		Bookings []struct {
			ID           string
			ContactNotes []json.RawMessage `json:"contact_notes"`
		}
		Support []struct{ Subject string }
	}
	if err := json.Unmarshal(w.Body.Bytes(), &got); err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(got.Account.Email, "customer") || len(got.Bookings) != 1 || got.Bookings[0].ID != mine.ID ||
		len(got.Bookings[0].ContactNotes) != 0 || len(got.Support) != 1 {
		t.Fatalf("export = %+v", got)
	}
	if strings.Contains(w.Body.String(), theirs.ID) {
		t.Fatal("another customer's booking is in the export")
	}
	if n := s.count(`SELECT count(*) FROM audit_events WHERE action = 'customer.data_exported' AND actor_id = (SELECT id FROM users WHERE email LIKE $1)`, s.f.Prefix+"-customer@%"); n != 1 {
		t.Fatalf("export audit = %d", n)
	}
	for range 4 {
		s.send(s.customer, "GET", "/me/data-export", "", http.StatusOK)
	}
	s.send(s.customer, "GET", "/me/data-export", "", http.StatusTooManyRequests)
}
