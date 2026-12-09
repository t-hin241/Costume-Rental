package identityapp_test

import (
	"context"
	"errors"
	"testing"

	"webee_rentor/internal/identity"
	"webee_rentor/internal/identity/identityapp"
)

// T09, D54: staff open an account for a walk-in customer. It has no
// password until the customer follows the emailed link, which also
// verifies the email; a taken email is refused and customers cannot do it.
func TestStaffOpenAnAccountAtTheCounter(t *testing.T) {
	e := newAuthEnv(t)
	ctx := context.Background()
	staff := e.f.User("desk", identity.RoleRentalStaff)
	customer := e.f.User("someone", identity.RoleCustomer)
	email := e.f.Prefix + "-walk-in@example.test"

	if _, err := e.auth.CreateCustomerAtCounter(ctx, customer, email, "Khách", "0901234567"); !errors.Is(err, identity.ErrForbidden) {
		t.Fatalf("a customer opening an account: err = %v", err)
	}
	if _, err := e.auth.CreateCustomerAtCounter(ctx, staff, email, "Khách", "12"); err == nil {
		t.Fatal("a bad phone must be refused")
	}
	id, err := e.auth.CreateCustomerAtCounter(ctx, staff, email, "Nguyễn Văn Khách", "0901 234 567")
	if err != nil {
		t.Fatal(err)
	}
	e.audited(t, "user.created_at_counter", id, "SUCCESS")
	if _, err := e.auth.CreateCustomerAtCounter(ctx, staff, email, "Khách", "0901234567"); !errors.Is(err, identityapp.ErrCustomerExists) {
		t.Fatalf("a taken email: err = %v", err)
	}
	if _, err := e.auth.Login(ctx, email, password, ""); !errors.Is(err, identity.ErrInvalidCredentials) {
		t.Fatalf("login before activation: err = %v", err)
	}

	link := last(t, e.mail, &e.mail.activations, email)
	if err := e.auth.ResetPassword(ctx, link.token, password); err != nil {
		t.Fatalf("activation: %v", err)
	}
	if l := e.login(t, email, password); l.Token == "" {
		t.Fatal("no session after activation")
	}
	if p := e.principal(t, e.login(t, email, password).Token); p.UserID != id || !p.Can(identity.PermBookingCreateOwn) || p.Can(identity.PermBookingCreateAny) {
		t.Fatalf("activated customer = %+v", p)
	}
}

// D54: the counter lookup finds active customers by exact email or by
// phone, however the number is written, masks the phone and never lists
// staff accounts.
func TestStaffFindCustomersByEmailOrPhone(t *testing.T) {
	e := newAuthEnv(t)
	ctx := context.Background()
	staff := e.f.User("desk", identity.RoleRentalStaff)
	email := e.f.Prefix + "-walk-in@example.test"
	id, err := e.auth.CreateCustomerAtCounter(ctx, staff, email, "Nguyễn Văn Khách", "0987 654 321")
	if err != nil {
		t.Fatal(err)
	}
	for _, q := range []struct{ email, phone string }{{email: "  " + email + " "}, {phone: "+84 987 654 321"}, {phone: "0987654321"}} {
		found, err := e.svc.FindCustomers(ctx, staff, q.email, q.phone)
		if err != nil || len(found) != 1 || found[0].ID != id || found[0].Contact.Phone != "***321" || found[0].Contact.Name != "Nguyễn Văn Khách" {
			t.Fatalf("lookup %+v = %+v, %v", q, found, err)
		}
	}
	var staffEmail string
	if err := e.f.Pool.QueryRow(ctx, `SELECT email FROM users WHERE id = $1`, staff.UserID).Scan(&staffEmail); err != nil {
		t.Fatal(err)
	}
	if found, err := e.svc.FindCustomers(ctx, staff, staffEmail, ""); err != nil || len(found) != 0 {
		t.Fatalf("a staff account must not be listed: %+v, %v", found, err)
	}
	if _, err := e.svc.FindCustomers(ctx, staff, "", ""); err == nil {
		t.Fatal("an empty lookup must be refused")
	}
	if _, err := e.svc.FindCustomers(ctx, e.f.User("other", identity.RoleCustomer), email, ""); !errors.Is(err, identity.ErrForbidden) {
		t.Fatalf("a customer looking up customers: err = %v", err)
	}
}
