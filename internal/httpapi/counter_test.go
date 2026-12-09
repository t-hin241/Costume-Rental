package httpapi_test

import (
	"fmt"
	"net/http"
	"strings"
	"testing"
	"time"
)

// T09, D54: at the counter, staff open an account for a walk-in customer,
// find it again, quote and place a booking in the slot under way; the
// customer activates the account from the email and sees the booking. A
// customer cannot place a booking for someone else, even naming them.
func TestStaffBookAWalkInCustomerOverHTTP(t *testing.T) {
	s := newShop(t)
	s.f.Assets(s.c.JacketM, 1)
	// Tuesday 2026-11-10, 10:00: the morning slot (09:00-11:00) is under way.
	s.shop.Set(time.Date(2026, 11, 10, 3, 0, 0, 0, time.UTC))
	email := s.f.Prefix + "-walk-in@example.test"

	created := decode[struct {
		ID, Email string
	}](t, s.send(s.staff, "POST", "/ops/customers", fmt.Sprintf(`{"email":%q,"full_name":"Khách vãng lai","phone":"0912 345 678"}`, strings.ToUpper(email)), http.StatusCreated))
	if created.ID == "" || created.Email != email {
		t.Fatalf("created = %+v", created)
	}
	s.send(s.staff, "POST", "/ops/customers", fmt.Sprintf(`{"email":%q,"full_name":"Khách","phone":"0912345678"}`, email), http.StatusConflict)
	found := decode[struct {
		Items []struct{ ID, Phone string }
	}](t, s.send(s.staff, "GET", "/ops/customers?phone=%2B84912345678", "", http.StatusOK))
	if len(found.Items) != 1 || found.Items[0].ID != created.ID || found.Items[0].Phone != "***678" {
		t.Fatalf("lookup = %+v", found)
	}

	cal := decode[struct {
		Days []struct {
			Slots []struct{ ID string }
		}
	}](t, s.send(s.staff, "GET", "/ops/counter-calendar?from=2026-11-10&to=2026-11-10", "", http.StatusOK))
	if len(cal.Days) != 1 || len(cal.Days[0].Slots) != 2 || cal.Days[0].Slots[0].ID != "morning" {
		t.Fatalf("counter calendar = %+v", cal)
	}

	order := s.order(s.c.JacketM, "2026-11-10", "counter-1", "")
	forCustomer := `{"customer_id":"` + created.ID + `",` + strings.TrimPrefix(order, "{")
	q := decode[struct {
		DueToConfirm moneyBody `json:"due_to_confirm"`
	}](t, s.send(s.staff, "POST", "/ops/quotes", forCustomer, http.StatusOK))
	if q.DueToConfirm.Amount <= 0 {
		t.Fatalf("quote = %+v", q)
	}
	if w := s.send(s.customer, "POST", "/bookings", forCustomer, http.StatusBadRequest); !strings.Contains(w.Body.String(), "request.invalid_body") {
		t.Fatalf("a customer naming another customer: %s", w.Body)
	}
	s.send(s.customer, "POST", "/ops/bookings", forCustomer, http.StatusForbidden)
	s.send(s.customer, "POST", "/bookings", order, http.StatusBadRequest) // online: the slot under way is too soon

	b := decode[detailBody](t, s.send(s.staff, "POST", "/ops/bookings", forCustomer, http.StatusCreated))
	if b.Status != "PENDING_CONFIRMATION" || b.Customer.ID != created.ID {
		t.Fatalf("booking = %+v", b)
	}
	again := decode[detailBody](t, s.send(s.staff, "POST", "/ops/bookings", forCustomer, http.StatusCreated))
	if again.ID != b.ID {
		t.Fatalf("a retry with the same key made %s, want %s", again.ID, b.ID)
	}

	s.mail.mu.Lock()
	token := s.mail.activate[email]
	s.mail.mu.Unlock()
	if token == "" {
		t.Fatal("no activation email")
	}
	s.send(nil, "POST", "/auth/password-reset/confirm", fmt.Sprintf(`{"token":%q,"new_password":%q}`, token, password), http.StatusNoContent)
	walkIn, _ := s.login(email)
	mine := decode[struct {
		Items []struct{ ID string }
	}](t, s.send(walkIn, "GET", "/me/bookings", "", http.StatusOK))
	if len(mine.Items) != 1 || mine.Items[0].ID != b.ID {
		t.Fatalf("the customer's bookings = %+v", mine)
	}
}
