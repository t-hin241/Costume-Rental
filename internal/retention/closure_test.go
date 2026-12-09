package retention_test

import (
	"errors"
	"testing"

	"webee_rentor/internal/identity"
	"webee_rentor/internal/retention"
)

func who(t *testing.T, id identity.UserID, roles ...identity.Role) identity.Principal {
	t.Helper()
	p, err := identity.NewPrincipal(id, roles, identity.ReferencePermissionMatrix())
	if err != nil {
		t.Fatal(err)
	}
	return p
}

// D50: a customer asks, an admin decides; recent activity never blocks the
// customer's own request, the D39 reasons do.
func TestClosureRequest(t *testing.T) {
	customer := who(t, "c1", identity.RoleCustomer)
	admin := who(t, "a1", identity.RoleAdmin)
	active := retention.ProfileFacts{LastActivity: now}
	if _, err := retention.RequestClosure("r0", customer, retention.ProfileFacts{LastActivity: now, OpenBookings: 1}, now); !errors.Is(err, retention.ErrClosureBlocked) {
		t.Fatalf("open booking err = %v", err)
	}
	if _, err := retention.RequestClosure("r0", who(t, "s1", identity.RoleCustomer, identity.RoleRentalStaff), active, now); !errors.Is(err, identity.ErrNotCustomer) {
		t.Fatalf("staff err = %v", err)
	}
	c, err := retention.RequestClosure("r1", customer, active, now)
	if err != nil || c.Status != retention.ClosureRequested {
		t.Fatalf("request = %+v, %v", c, err)
	}
	if err := c.Cancel(who(t, "c2", identity.RoleCustomer), now); !errors.Is(err, identity.ErrForbidden) {
		t.Fatalf("someone else cancelling err = %v", err)
	}
	if err := c.Complete(customer, active, "x", now); !errors.Is(err, identity.ErrForbidden) {
		t.Fatalf("customer completing err = %v", err)
	}
	if err := c.Complete(admin, active, " ", now); !errors.Is(err, retention.ErrReasonRequired) {
		t.Fatalf("no reason err = %v", err)
	}
	if err := c.Complete(admin, retention.ProfileFacts{LastActivity: now, UnsettledBookings: 1}, "khách yêu cầu", now); !errors.Is(err, retention.ErrClosureBlocked) {
		t.Fatalf("money open err = %v", err)
	}
	if err := c.Complete(admin, active, "khách yêu cầu", now); err != nil || c.Status != retention.ClosureCompleted || c.DecidedBy != "a1" {
		t.Fatalf("complete = %+v, %v", c, err)
	}
	if err := c.Cancel(customer, now); !errors.Is(err, retention.ErrClosureDecided) {
		t.Fatalf("cancel after completion err = %v", err)
	}
}
