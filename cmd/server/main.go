// Command server runs the HTTP API. Configuration comes from the
// environment (see .env.example); migrations must already be applied with
// cmd/migrate.
//
//	DATABASE_URL=postgres://... go run ./cmd/server
package main

import (
	"context"
	"errors"
	"log/slog"
	"net/http"
	"os"
	"os/signal"
	"path/filepath"
	"runtime"
	"syscall"
	"time"

	"webee_rentor/internal/backoffice"
	"webee_rentor/internal/businesstime"
	"webee_rentor/internal/catalog/catalogapp"
	"webee_rentor/internal/httpapi"
	"webee_rentor/internal/identity"
	"webee_rentor/internal/identity/argon2id"
	"webee_rentor/internal/identity/identityapp"
	"webee_rentor/internal/identity/identitypg"
	"webee_rentor/internal/inventory/inventoryapp"
	"webee_rentor/internal/media/mediaapp"
	"webee_rentor/internal/media/mediafs"
	"webee_rentor/internal/notifications"
	"webee_rentor/internal/notifications/smtpmail"
	"webee_rentor/internal/platform/envconfig"
	"webee_rentor/internal/platform/postgres"
	"webee_rentor/internal/platform/ratelimit/ratelimitpg"
	"webee_rentor/internal/platform/secretbox"
	"webee_rentor/internal/rentals/rentalsapp"
	"webee_rentor/internal/retention/retentionapp"
	"webee_rentor/internal/support/supportapp"
	"webee_rentor/internal/tax/taxapp"
)

func main() {
	slog.SetDefault(slog.New(httpapi.LogHandler(slog.NewJSONHandler(os.Stdout, nil))))
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	err := run(ctx)
	stop()
	if err != nil {
		slog.Error("server stopped", "error", err)
		os.Exit(1)
	}
}

// run serves until ctx ends, then shuts down gracefully.
func run(ctx context.Context) error {
	env := envconfig.New()
	dsn := env.Required("DATABASE_URL")
	addr := env.String("HTTP_ADDR", ":8080")
	httpCfg := httpapi.Config{
		CookieSecure:   env.Bool("HTTP_COOKIE_SECURE", true),
		TrustedOrigins: env.List("HTTP_TRUSTED_ORIGINS"),
		TrustedProxies: env.Prefixes("HTTP_TRUSTED_PROXIES"),
		RequestTimeout: env.Duration("HTTP_REQUEST_TIMEOUT", 15*time.Second),
		RateLimits:     httpapi.DefaultRateLimits(),
	}
	authCfg := env.Auth()
	hashConcurrency := env.Int("AUTH_HASH_CONCURRENCY", runtime.NumCPU())
	mfaKey := env.Required("AUTH_MFA_ENCRYPTION_KEY")
	baseURL := env.Required("APP_BASE_URL")
	shopName := env.String("SHOP_NAME", "Webee Rental")
	store := httpapi.StoreInfo{
		Name: shopName, Address: env.String("SHOP_ADDRESS", ""), Phone: env.String("SHOP_PHONE", ""), Email: env.String("SHOP_EMAIL", ""),
		Hours: env.String("SHOP_HOURS", ""), PaymentInstructions: env.String("SHOP_PAYMENT_INSTRUCTIONS", ""),
	}
	smtpCfg := smtpmail.Config{
		Host: env.Required("SMTP_HOST"), Port: env.Int("SMTP_PORT", 587),
		Username: env.String("SMTP_USERNAME", ""), Password: env.String("SMTP_PASSWORD", ""),
		From: env.Required("SMTP_FROM"), FromName: env.String("SMTP_FROM_NAME", shopName),
		TLS: smtpmail.TLSMode(env.String("SMTP_TLS", string(smtpmail.TLSStartTLS))),
	}
	mediaDir := env.Required("MEDIA_DIR")
	mediaMaxBytes := env.Int("MEDIA_MAX_BYTES", 5<<20)
	if err := env.Err(); err != nil {
		return err
	}
	if mediaMaxBytes < 1 {
		return errors.New("MEDIA_MAX_BYTES must be positive")
	}
	dev := !httpCfg.CookieSecure
	if dev {
		slog.Warn("HTTP_COOKIE_SECURE=false: session cookies are sent over plain HTTP; use only for local development")
	}
	if smtpCfg.TLS == smtpmail.TLSNone && !dev {
		return errors.New("SMTP_TLS=none is only allowed with HTTP_COOKIE_SECURE=false (local development)")
	}

	secrets, err := secretbox.FromBase64(mfaKey)
	if err != nil {
		return errors.New("AUTH_MFA_ENCRYPTION_KEY must be 32 random bytes, base64-encoded (openssl rand -base64 32)")
	}
	smtpSender, err := smtpmail.New(smtpCfg)
	if err != nil {
		return err
	}
	// Emails are stored with the change they report and sent by the
	// dispatcher (T06); they survive a restart.
	outbox, err := notifications.NewOutbox(secrets)
	if err != nil {
		return err
	}
	mailer, err := notifications.NewAccountMail(outbox, baseURL, shopName, dev)
	if err != nil {
		return err
	}

	pool, err := postgres.Open(ctx, postgres.Config{DSN: dsn, ConnectTimeout: 5 * time.Second, StatementTimeout: 10 * time.Second})
	if err != nil {
		return err
	}
	defer pool.Close()

	hasher, err := argon2id.New(argon2id.OWASP, hashConcurrency)
	if err != nil {
		return err
	}
	svc := identityapp.New(pool)
	auth, err := identityapp.NewAuth(svc, authCfg, hasher, mailer, secrets)
	if err != nil {
		return err
	}
	loc, err := businesstime.LoadLocation()
	if err != nil {
		return err
	}
	bookingMail, err := notifications.NewBookingMail(outbox, shopName, store.Email, store.PaymentInstructions, func(ctx context.Context, q postgres.Querier, id identity.UserID) (string, error) {
		people, err := identitypg.Contacts(ctx, q, []identity.UserID{id})
		if err != nil {
			return "", err
		}
		return people[id].Email, nil
	})
	if err != nil {
		return err
	}
	mediaStore, err := mediafs.New(mediaDir)
	if err != nil {
		return err
	}
	defer func() {
		if err := mediaStore.Close(); err != nil {
			slog.Warn("media folder not closed", "error", err)
		}
	}()
	// Complaint photos are private: a subfolder the public media route cannot
	// name (stored names have no slash).
	evidenceStore, err := mediafs.New(filepath.Join(mediaDir, "private"))
	if err != nil {
		return err
	}
	defer func() {
		if err := evidenceStore.Close(); err != nil {
			slog.Warn("evidence folder not closed", "error", err)
		}
	}()
	inventorySvc := inventoryapp.New(pool)
	rentalSvc := rentalsapp.New(pool, loc, rentalsapp.WithNotifier(bookingMail))
	httpCfg.Services = &httpapi.Services{
		Catalog: catalogapp.New(pool), Rentals: rentalSvc, Inventory: inventorySvc, Support: supportapp.New(pool),
		Media:      mediaapp.New(pool, mediaStore, int64(mediaMaxBytes), mediaapp.WithEvidence(evidenceStore)),
		Backoffice: backoffice.New(pool, loc, rentalSvc, inventorySvc), Retention: retentionapp.New(pool),
		Tax: taxapp.New(pool, loc), Store: store,
	}
	limiter := ratelimitpg.New(pool, nil)
	httpCfg.Limiter = limiter
	handler, err := httpapi.New(httpCfg, svc, auth, func(ctx context.Context) error { return pool.Ping(ctx) })
	if err != nil {
		return err
	}
	go sweepRateLimits(ctx, limiter, httpCfg.RateLimits.LongestWindow())
	go expireHolds(ctx, rentalSvc)
	go purgeSupport(ctx, httpCfg.Services.Retention)
	go purgeExpired(ctx, svc, httpCfg.Services.Media)
	go recognizeRevenue(ctx, httpCfg.Services.Tax)
	dispatcher, err := notifications.NewDispatcher(pool, secrets, smtpSender, notifications.DefaultDispatchConfig())
	if err != nil {
		return err
	}
	go dispatcher.Run(ctx)
	go sendReminders(ctx, rentalSvc)

	srv := &http.Server{
		Addr: addr, Handler: handler,
		ReadHeaderTimeout: 5 * time.Second, ReadTimeout: 15 * time.Second,
		WriteTimeout: 30 * time.Second, IdleTimeout: 60 * time.Second, MaxHeaderBytes: 64 << 10,
	}
	errc := make(chan error, 1)
	go func() {
		slog.Info("listening", "addr", addr)
		errc <- srv.ListenAndServe()
	}()
	select {
	case err := <-errc:
		return err
	case <-ctx.Done():
	}
	slog.Info("shutting down")
	shutdownCtx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
	defer cancel()
	if err := srv.Shutdown(shutdownCtx); err != nil && !errors.Is(err, http.ErrServerClosed) {
		return err
	}
	// Emails still waiting stay in the outbox and go out after the restart.
	return nil
}

// sendReminders stores the reminder emails due (decision D49) every five
// minutes; each reminder is stored once whatever the number of runs.
func sendReminders(ctx context.Context, rentals *rentalsapp.Service) {
	t := time.NewTicker(5 * time.Minute)
	defer t.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-t.C:
			passCtx, cancel := context.WithTimeout(ctx, 2*time.Minute)
			if n, err := rentals.SendReminders(passCtx); err != nil {
				slog.Error("booking reminders failed", "bookings", n, "error", err)
			}
			cancel()
		}
	}
}

// expireHolds releases the holds that ran out, once a minute. Each pass is
// bounded and safe to repeat, so a slow one only delays the next.
func expireHolds(ctx context.Context, rentals *rentalsapp.Service) {
	const batch = 100
	t := time.NewTicker(time.Minute)
	defer t.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-t.C:
			passCtx, cancel := context.WithTimeout(ctx, 45*time.Second)
			if n, err := rentals.ExpireHolds(passCtx, batch); err != nil {
				slog.Error("booking hold expiry failed", "expired", n, "error", err)
			}
			if n, err := rentals.ExpireModificationHolds(passCtx, batch); err != nil {
				slog.Error("modification hold expiry failed", "expired", n, "error", err)
			}
			cancel()
		}
	}
}

// purgeSupport deletes support conversations past their retention (decision
// D39) once an hour, a bounded batch at a time until none are due.
func purgeSupport(ctx context.Context, retention *retentionapp.Service) {
	const batch, maxBatches = 100, 50
	t := time.NewTicker(time.Hour)
	defer t.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-t.C:
			for range maxBatches {
				passCtx, cancel := context.WithTimeout(ctx, time.Minute)
				n, err := retention.PurgeSupport(passCtx, batch)
				cancel()
				if err != nil {
					slog.Error("support retention purge failed", "error", err)
					break
				}
				if n > 0 {
					slog.Info("support conversations purged", "count", n)
				}
				if n < batch {
					break
				}
			}
		}
	}
}

// purgeExpired deletes, once an hour, spent tokens, login challenges and
// sessions past their retention, and uploaded files nothing uses after their
// grace period (decision D55). Batches are bounded and safe to repeat.
func purgeExpired(ctx context.Context, identities *identityapp.Service, files *mediaapp.Service) {
	const batch, maxBatches, maxFiles = 500, 20, 1000
	t := time.NewTicker(time.Hour)
	defer t.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-t.C:
			for range maxBatches {
				passCtx, cancel := context.WithTimeout(ctx, time.Minute)
				p, err := identities.PurgeSpent(passCtx, batch)
				cancel()
				if err != nil {
					slog.Error("sign-in record purge failed", "error", err)
					break
				}
				if p.Total() > 0 {
					slog.Info("spent sign-in records purged", "reset_tokens", p.ResetTokens, "verify_tokens", p.VerifyTokens,
						"challenges", p.Challenges, "sessions", p.Sessions)
				}
				if max(p.ResetTokens, p.VerifyTokens, p.Challenges, p.Sessions) < batch {
					break
				}
			}
			passCtx, cancel := context.WithTimeout(ctx, 5*time.Minute)
			n, err := files.SweepOrphans(passCtx, maxFiles)
			cancel()
			if n.Images+n.Evidence > 0 {
				slog.Info("unused media files deleted", "images", n.Images, "evidence", n.Evidence)
			}
			if err != nil {
				slog.Error("media orphan sweep failed", "error", err)
			}
		}
	}
}

// recognizeRevenue catches up the revenue of ended bookings (decision D41) at
// start and then once an hour: bookings that ended before a tax profile
// covered them, and any change a booking transaction did not record. Booking
// transactions recognise revenue themselves; this only fills gaps.
func recognizeRevenue(ctx context.Context, revenue *taxapp.Service) {
	const batch, maxBatches = 100, 50
	pass := func() {
		for range maxBatches {
			passCtx, cancel := context.WithTimeout(ctx, time.Minute)
			n, err := revenue.RecognizePending(passCtx, batch)
			cancel()
			if n > 0 {
				slog.Info("revenue recognised", "bookings", n)
			}
			if err != nil {
				slog.Error("revenue recognition failed", "error", err)
				return
			}
			if n < batch {
				return
			}
		}
	}
	pass()
	t := time.NewTicker(time.Hour)
	defer t.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-t.C:
			pass()
		}
	}
}

// sweepRateLimits deletes expired rate-limit windows every 10 minutes.
func sweepRateLimits(ctx context.Context, l *ratelimitpg.Limiter, keep time.Duration) {
	t := time.NewTicker(10 * time.Minute)
	defer t.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case now := <-t.C:
			sweepCtx, cancel := context.WithTimeout(ctx, 30*time.Second)
			if _, err := l.Sweep(sweepCtx, now.Add(-keep)); err != nil {
				slog.Warn("rate limit sweep failed", "error", err)
			}
			cancel()
		}
	}
}
