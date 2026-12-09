// Command bootstrap-admin creates the first administrator account. It
// refuses while any active administrator exists; later admins are granted
// through the admin API. The email is treated as verified, and TOTP is
// enrolled at the admin's first login. The password is read from the first
// line of standard input so it never appears in arguments or shell history:
//
//	DATABASE_URL=postgres://... go run ./cmd/bootstrap-admin -email owner@example.vn < password.txt
//
// With -reset-mfa it instead removes the second factor of the only active
// administrator, who lost both the authenticator and the recovery codes
// (decision D59), ends their sessions and audits it with the reason. It
// refuses while another active administrator exists (that admin resets it
// from /admin). The password stays unchanged; the admin enrols TOTP again at
// the next login:
//
//	DATABASE_URL=postgres://... go run ./cmd/bootstrap-admin -email owner@example.vn -reset-mfa -reason "lost phone"
package main

import (
	"bufio"
	"context"
	"errors"
	"flag"
	"fmt"
	"log/slog"
	"os"
	"strings"
	"time"

	"webee_rentor/internal/identity/argon2id"
	"webee_rentor/internal/identity/identityapp"
	"webee_rentor/internal/platform/envconfig"
	"webee_rentor/internal/platform/postgres"
)

func main() {
	email := flag.String("email", "", "administrator email")
	resetMFA := flag.Bool("reset-mfa", false, "remove the second factor of the only active administrator instead")
	reason := flag.String("reason", "", "why the second factor is reset (required with -reset-mfa)")
	flag.Parse()
	if *resetMFA {
		id, err := recoverMFA(*email, *reason)
		if err != nil {
			slog.Error("second factor not reset", "error", err)
			os.Exit(1)
		}
		slog.Info("second factor removed; enrol again at the next login", "user_id", id)
		return
	}
	id, err := run(*email)
	if err != nil {
		slog.Error("bootstrap failed", "error", err)
		os.Exit(1)
	}
	slog.Info("administrator created", "user_id", id)
}

func run(email string) (string, error) {
	if email == "" {
		return "", errors.New("-email is required")
	}
	fmt.Fprintln(os.Stderr, "password (first line of stdin):")
	line, err := bufio.NewReader(os.Stdin).ReadString('\n')
	if err != nil && line == "" {
		return "", fmt.Errorf("read password: %w", err)
	}
	password := strings.TrimRight(line, "\r\n")
	ctx, cancel := context.WithTimeout(context.Background(), time.Minute)
	defer cancel()
	auth, closeDB, err := connect(ctx)
	if err != nil {
		return "", err
	}
	defer closeDB()
	id, err := auth.BootstrapAdmin(ctx, email, password)
	return string(id), err
}

func recoverMFA(email, reason string) (string, error) {
	if email == "" || strings.TrimSpace(reason) == "" {
		return "", errors.New("-email and -reason are required with -reset-mfa")
	}
	ctx, cancel := context.WithTimeout(context.Background(), time.Minute)
	defer cancel()
	auth, closeDB, err := connect(ctx)
	if err != nil {
		return "", err
	}
	defer closeDB()
	id, err := auth.RecoverLastAdminMFA(ctx, email, reason)
	return string(id), err
}

// connect opens the database from the environment.
func connect(ctx context.Context) (*identityapp.Auth, func(), error) {
	env := envconfig.New()
	dsn := env.Required("DATABASE_URL")
	authCfg := env.Auth()
	if err := env.Err(); err != nil {
		return nil, nil, err
	}
	pool, err := postgres.Open(ctx, postgres.Config{DSN: dsn, ConnectTimeout: 5 * time.Second, StatementTimeout: 10 * time.Second})
	if err != nil {
		return nil, nil, err
	}
	hasher, err := argon2id.New(argon2id.OWASP, 1)
	if err != nil {
		pool.Close()
		return nil, nil, err
	}
	// No secret box: neither bootstrapping nor the reset reads a TOTP
	// secret; the admin enrols at the next login.
	auth, err := identityapp.NewAuth(identityapp.New(pool), authCfg, hasher, noMail{}, nil)
	if err != nil {
		pool.Close()
		return nil, nil, err
	}
	return auth, pool.Close, nil
}

// noMail: bootstrapping sends no email.
type noMail struct{}

func (noMail) VerifyEmail(context.Context, postgres.Querier, string, string, time.Time) error {
	return nil
}
func (noMail) PasswordReset(context.Context, postgres.Querier, string, string, time.Time) error {
	return nil
}
func (noMail) AccountExists(context.Context, postgres.Querier, string) error { return nil }
func (noMail) ActivateAccount(context.Context, postgres.Querier, string, string, time.Time) error {
	return nil
}
