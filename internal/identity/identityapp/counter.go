package identityapp

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"unicode/utf8"

	"github.com/jackc/pgx/v5"

	"webee_rentor/internal/audit"
	"webee_rentor/internal/domainerr"
	"webee_rentor/internal/identity"
	"webee_rentor/internal/identity/identitypg"
	"webee_rentor/internal/platform/postgres"
)

// ErrCustomerExists means an account already uses the email; staff look it
// up instead of creating another.
var ErrCustomerExists = domainerr.New(domainerr.KindConflict, "identity.customer_exists", "an account already uses this email")

// maxCustomerMatches bounds one counter lookup.
const maxCustomerMatches = 10

// digitsOf keeps the digits of a phone number.
func digitsOf(s string) string {
	var b strings.Builder
	for _, r := range s {
		if r >= '0' && r <= '9' {
			b.WriteRune(r)
		}
	}
	return b.String()
}

// FindCustomers looks up active customer accounts for a booking at the
// counter (T09, decision D54), by exact email or phone number; it never
// lists customers by partial text. Phones come back masked to the last 3
// digits: enough to tell two matches apart.
func (s *Service) FindCustomers(ctx context.Context, p identity.Principal, email, phone string) ([]identitypg.CustomerMatch, error) {
	if err := p.Require(identity.PermBookingCreateAny); err != nil {
		return nil, err
	}
	email, phone = strings.TrimSpace(email), strings.TrimSpace(phone)
	if email == "" && phone == "" {
		return nil, domainerr.Invalid("email", "an email or a phone number is required")
	}
	if email != "" {
		normalized, err := identity.NormalizeEmail(email)
		if err != nil {
			return nil, domainerr.Invalid("email", "must be a valid email address")
		}
		email = normalized
	}
	if phone != "" && !identity.ValidPhone(phone) {
		return nil, domainerr.Invalid("phone", "must be a phone number")
	}
	found, err := identitypg.FindCustomers(ctx, s.pool, email, digitsOf(phone), maxCustomerMatches)
	if err != nil {
		return nil, err
	}
	for i := range found {
		found[i].Contact = found[i].Contact.WithMaskedPhone()
	}
	return found, nil
}

// CreateCustomerAtCounter opens a customer account for a walk-in customer
// (T09, decision D54): the email is required, the account has no password
// and an unverified email, and the customer gets a link to set a password,
// which also verifies the email. Bookings can be placed for the account at
// once; the customer activates it later, or asks for a new link with
// "forgot password" once this one expires.
func (a *Auth) CreateCustomerAtCounter(ctx context.Context, p identity.Principal, email, name, phone string) (identity.UserID, error) {
	if err := p.Require(identity.PermBookingCreateAny); err != nil {
		return "", err
	}
	normalized, err := identity.NormalizeEmail(email)
	if err != nil {
		return "", domainerr.Invalid("email", "must be a valid email address")
	}
	name, phone = strings.TrimSpace(name), strings.TrimSpace(phone)
	if name == "" || utf8.RuneCountInString(name) > 120 {
		return "", domainerr.Invalid("full_name", "required, at most 120 characters")
	}
	if !identity.ValidPhone(phone) {
		return "", domainerr.Invalid("phone", "must be a phone number")
	}
	u, err := identity.NewCustomer(identity.UserID(a.svc.newID()), normalized, a.svc.now())
	if err != nil {
		return "", err
	}
	token, tokenHash := newToken()
	expiresAt := u.CreatedAt.Add(a.cfg.VerifyTokenTTL)
	err = postgres.InTx(ctx, a.svc.pool, func(tx pgx.Tx) error {
		if err := identitypg.InsertUser(ctx, tx, u, "", p.Actor()); err != nil {
			return err
		}
		if err := identitypg.SaveProfile(ctx, tx, u.ID, name, phone, u.CreatedAt); err != nil {
			return err
		}
		if err := identitypg.InsertToken(ctx, tx, identitypg.TokenPasswordReset, tokenHash, u.ID, u.CreatedAt, expiresAt); err != nil {
			return err
		}
		if err := a.audit(ctx, tx, p.Actor(), "user.created_at_counter", "user", string(u.ID), audit.ResultSuccess, "", nil); err != nil {
			return err
		}
		return a.notify.ActivateAccount(ctx, tx, normalized, token, expiresAt)
	})
	if errors.Is(err, postgres.ErrDuplicate) {
		return "", ErrCustomerExists
	}
	if err != nil {
		return "", fmt.Errorf("create customer at counter: %w", err)
	}
	return u.ID, nil
}
