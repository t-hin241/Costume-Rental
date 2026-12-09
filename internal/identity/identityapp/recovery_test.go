package identityapp_test

import (
	"context"
	"errors"
	"slices"
	"testing"

	"webee_rentor/internal/domainerr"
	"webee_rentor/internal/identity"
	"webee_rentor/internal/identity/identityapp"
	"webee_rentor/internal/identity/totp"
	"webee_rentor/internal/platform/postgres"
	"webee_rentor/internal/platform/postgres/pgtest"
)

// Decision D59: new recovery codes need the password and an app code, in a
// session that passed the second factor; the old codes stop working.
func TestRegeneratedRecoveryCodesReplaceTheOldOnes(t *testing.T) {
	ctx := context.Background()
	e := newAuthEnv(t)
	email, id := e.account(t, "finance", identity.RoleFinance)
	l := e.login(t, email, password)
	old := l.RecoveryCodes
	p, sess, err := e.auth.Authenticate(ctx, l.Token)
	if err != nil {
		t.Fatal(err)
	}

	for name, try := range map[string]struct {
		password, code string
		want           error
	}{
		// The password is checked first, so the code does not matter here.
		"wrong password":   {"not the password", "123456", nil},
		"wrong app code":   {password, "000000", identity.ErrInvalidMFACode},
		"a recovery code":  {password, old[0], identity.ErrInvalidMFACode},
		"empty password":   {"", "123456", nil},
		"over-long secret": {string(make([]byte, 2000)), "123456", nil},
	} {
		_, err := e.auth.RegenerateRecoveryCodes(ctx, p, sess, try.password, try.code)
		var field *domainerr.FieldError
		switch {
		case try.want != nil && !errors.Is(err, try.want):
			t.Errorf("%s: err = %v, want %v", name, err, try.want)
		case try.want == nil && !errors.As(err, &field):
			t.Errorf("%s: err = %v, want a password field error", name, err)
		}
	}
	e.audited(t, "user.mfa_recovery_regenerate", id, "DENIED")

	// A session that did not pass the second factor is refused.
	noMFA := sess
	noMFA.MFAAt = nil
	if _, err := e.auth.RegenerateRecoveryCodes(ctx, p, noMFA, password, "123456"); !errors.Is(err, identity.ErrMFASessionRequired) {
		t.Fatalf("session without MFA: %v", err)
	}

	codes, err := e.auth.RegenerateRecoveryCodes(ctx, p, sess, password, e.code(t, email))
	if err != nil {
		t.Fatal(err)
	}
	if len(codes) != totp.RecoveryCodeCount || slices.ContainsFunc(codes, func(c string) bool { return slices.Contains(old, c) }) {
		t.Fatalf("codes = %v (old %v)", codes, old)
	}
	e.audited(t, "user.mfa_recovery_regenerate", id, "SUCCESS")
	// The session that asked keeps working.
	if _, _, err := e.auth.Authenticate(ctx, l.Token); err != nil {
		t.Fatalf("session after regenerating: %v", err)
	}
	// An old code no longer passes the login step; a new one does, once.
	res, _ := e.auth.Login(ctx, email, password, "")
	if _, err := e.auth.CompleteLogin(ctx, res.Challenge.Token, old[1], ""); !errors.Is(err, identity.ErrInvalidMFACode) {
		t.Fatalf("old recovery code: %v", err)
	}
	if _, err := e.auth.CompleteLogin(ctx, res.Challenge.Token, codes[0], ""); err != nil {
		t.Fatalf("new recovery code: %v", err)
	}
}

func TestRegeneratingNeedsMFAEnabled(t *testing.T) {
	ctx := context.Background()
	e := newAuthEnv(t)
	email, _ := e.account(t, "no-mfa")
	l := e.login(t, email, password)
	p, sess, err := e.auth.Authenticate(ctx, l.Token)
	if err != nil {
		t.Fatal(err)
	}
	// Without a second factor the session never passed one.
	if _, err := e.auth.RegenerateRecoveryCodes(ctx, p, sess, password, "123456"); !errors.Is(err, identity.ErrMFASessionRequired) {
		t.Fatalf("err = %v", err)
	}
}

// The only administrator lost the device and every recovery code: someone
// with server access resets it with cmd/bootstrap-admin -reset-mfa.
func TestServerSideRecoveryOfTheLastAdmin(t *testing.T) {
	ctx := context.Background()
	// A database of its own: the package database has other admins.
	url := pgtest.NewDatabase(t)
	if err := postgres.Migrate(url); err != nil {
		t.Fatal(err)
	}
	pool, err := postgres.Open(ctx, postgres.Config{DSN: url})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(pool.Close)
	e := newAuthEnvOn(t, &pgtest.Fixture{Pool: pool, Prefix: "last"})
	id, err := e.auth.BootstrapAdmin(ctx, "owner@example.test", password)
	if err != nil {
		t.Fatal(err)
	}
	l := e.login(t, "owner@example.test", password)
	customer, _ := e.account(t, "customer")

	if _, err := e.auth.RecoverLastAdminMFA(ctx, "owner@example.test", " "); err == nil {
		t.Fatal("a reset without a reason was accepted")
	}
	if _, err := e.auth.RecoverLastAdminMFA(ctx, customer, "lost phone"); !errors.Is(err, identity.ErrForbidden) {
		t.Fatalf("customer: %v", err)
	}
	if _, err := e.auth.RecoverLastAdminMFA(ctx, "nobody@example.test", "lost phone"); !errors.Is(err, postgres.ErrNotFound) {
		t.Fatalf("unknown email: %v", err)
	}
	got, err := e.auth.RecoverLastAdminMFA(ctx, "OWNER@example.test", "lost phone and recovery codes")
	if err != nil || got != id {
		t.Fatalf("recover = %s, %v", got, err)
	}
	e.dead(t, l.Token, "after the server-side reset")
	e.audited(t, "user.mfa_reset", id, "SUCCESS")
	res, err := e.auth.Login(ctx, "owner@example.test", password, "")
	if err != nil || res.Challenge == nil || !res.Challenge.Enroll {
		t.Fatalf("login after the reset must enrol again: %+v, %v", res, err)
	}

	// With a second active admin, that admin resets it from /admin instead.
	second, _ := e.account(t, "second", identity.RoleAdmin)
	if _, err := e.auth.RecoverLastAdminMFA(ctx, second, "lost phone"); !errors.Is(err, identityapp.ErrNotLastAdmin) {
		t.Fatalf("with two admins: %v", err)
	}
}
