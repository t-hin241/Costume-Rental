// Command server runs the HTTP API. Configuration comes from the
// environment (see .env.example); migrations must already be applied with
// cmd/migrate.
//
//	DATABASE_URL=postgres://... go run ./cmd/server
package main

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"net/http"
	"os"
	"os/signal"
	"path/filepath"
	"runtime"
	"strings"
	"syscall"
	"time"

	"github.com/jackc/pgx/v5/pgxpool"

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
	"webee_rentor/internal/payments/paymentspg"
	"webee_rentor/internal/payments/payos"
	"webee_rentor/internal/platform/envconfig"
	"webee_rentor/internal/platform/jobs"
	"webee_rentor/internal/platform/metrics"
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
	// Internal only: never publish this port or route it through the proxy.
	metricsAddr := env.String("METRICS_ADDR", "")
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
	// Online payment (decision D57): all three payOS credentials, or none
	// (then customers pay at the counter or by bank transfer).
	payosCfg := payos.Config{
		ClientID: env.String("PAYOS_CLIENT_ID", ""), APIKey: env.String("PAYOS_API_KEY", ""),
		ChecksumKey: env.String("PAYOS_CHECKSUM_KEY", ""), BaseURL: env.String("PAYOS_BASE_URL", ""),
	}
	paymentTTL := env.Duration("PAYMENT_SESSION_TTL", 15*time.Minute)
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

	dbCfg := postgres.Config{DSN: dsn, ConnectTimeout: 5 * time.Second, StatementTimeout: 10 * time.Second}
	pool, err := postgres.Open(ctx, dbCfg)
	if err != nil {
		return err
	}
	defer pool.Close()
	jobLocks, err := postgres.NewJobLocks(dbCfg)
	if err != nil {
		return err
	}
	defer jobLocks.Close()
	reg := metrics.New()
	registerCollectors(reg, pool)
	httpCfg.Metrics = reg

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
	rentalOpts := []rentalsapp.Option{rentalsapp.WithNotifier(bookingMail)}
	var gateway *payos.Client
	if payosCfg.ClientID != "" || payosCfg.APIKey != "" || payosCfg.ChecksumKey != "" {
		if gateway, err = payos.New(payosCfg); err != nil {
			return errors.New("PAYOS_CLIENT_ID, PAYOS_API_KEY and PAYOS_CHECKSUM_KEY must be set together")
		}
		if paymentTTL < 5*time.Minute {
			return errors.New("PAYMENT_SESSION_TTL must be at least 5m")
		}
		rentalOpts = append(rentalOpts, rentalsapp.WithGateway(rentalsapp.GatewayConfig{
			Gateway: gateway, ReturnURL: strings.TrimSuffix(baseURL, "/") + "/payment/return", SessionTTL: paymentTTL,
			Channels: []string{"BANK_QR"},
		}))
	} else {
		slog.Info("online payment off: PAYOS_* not set")
	}
	rentalSvc := rentalsapp.New(pool, loc, rentalOpts...)
	httpCfg.Services = &httpapi.Services{
		Catalog: catalogapp.New(pool), Rentals: rentalSvc, Inventory: inventorySvc, Support: supportapp.New(pool),
		Media:      mediaapp.New(pool, mediaStore, int64(mediaMaxBytes), mediaapp.WithEvidence(evidenceStore)),
		Backoffice: backoffice.New(pool, loc, rentalSvc, inventorySvc), Retention: retentionapp.New(pool),
		Tax: taxapp.New(pool, loc), Store: store,
	}
	if gateway != nil {
		httpCfg.Services.Webhooks = gateway
	}
	limiter := ratelimitpg.New(pool, nil)
	httpCfg.Limiter = limiter
	handler, err := httpapi.New(httpCfg, svc, auth, func(ctx context.Context) error { return pool.Ping(ctx) })
	if err != nil {
		return err
	}
	runner := jobs.New(jobLocks, reg)
	for _, j := range []jobs.Job{
		{Name: "sweep_rate_limits", Every: 10 * time.Minute, Pass: sweepRateLimits(limiter, httpCfg.RateLimits.LongestWindow())},
		{Name: "expire_holds", Every: time.Minute, Pass: expireHolds(rentalSvc)},
		{Name: "purge_support", Every: time.Hour, Pass: purgeSupport(httpCfg.Services.Retention)},
		{Name: "purge_expired", Every: time.Hour, Pass: purgeExpired(svc, httpCfg.Services.Media)},
		{Name: "recognize_revenue", Every: time.Hour, AtStart: true, Pass: recognizeRevenue(httpCfg.Services.Tax)},
		{Name: "send_reminders", Every: 5 * time.Minute, Pass: sendReminders(rentalSvc)},
		{Name: "reconcile_gateway", Every: time.Minute, Pass: reconcileGateway(rentalSvc)},
	} {
		go runner.Run(ctx, j)
	}
	// The email dispatcher runs on every instance: each message is locked
	// while sent (SKIP LOCKED), so senders share the queue without a job lock.
	dispatcher, err := notifications.NewDispatcher(pool, secrets, smtpSender, notifications.DefaultDispatchConfig())
	if err != nil {
		return err
	}
	go dispatcher.Run(ctx)

	srv := &http.Server{
		Addr: addr, Handler: handler,
		ReadHeaderTimeout: 5 * time.Second, ReadTimeout: 15 * time.Second,
		WriteTimeout: 30 * time.Second, IdleTimeout: 60 * time.Second, MaxHeaderBytes: 64 << 10,
	}
	errc := make(chan error, 2)
	go func() {
		slog.Info("listening", "addr", addr)
		errc <- srv.ListenAndServe()
	}()
	var metricsSrv *http.Server
	if metricsAddr != "" {
		mux := http.NewServeMux()
		mux.Handle("/metrics", reg.Handler())
		metricsSrv = &http.Server{Addr: metricsAddr, Handler: mux, ReadHeaderTimeout: 5 * time.Second, WriteTimeout: 10 * time.Second}
		go func() {
			slog.Info("metrics listening", "addr", metricsAddr)
			errc <- metricsSrv.ListenAndServe()
		}()
	}
	select {
	case err := <-errc:
		return err
	case <-ctx.Done():
	}
	slog.Info("shutting down")
	shutdownCtx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
	defer cancel()
	if metricsSrv != nil {
		_ = metricsSrv.Shutdown(shutdownCtx) // scrapes only; nothing to save
	}
	if err := srv.Shutdown(shutdownCtx); err != nil && !errors.Is(err, http.ErrServerClosed) {
		return err
	}
	// Emails still waiting stay in the outbox and go out after the restart.
	return nil
}

// registerCollectors adds the figures read from the database on each scrape:
// the pool, payments and refunds finance must look at, and the email outbox.
func registerCollectors(reg *metrics.Registry, pool *pgxpool.Pool) {
	reg.Register(metrics.Collector{Name: "db_pool", Collect: func(context.Context) ([]metrics.Sample, error) {
		st := pool.Stat()
		return []metrics.Sample{
			{Name: "db_pool_acquired_conns", Help: "Connections in use.", Value: float64(st.AcquiredConns())},
			{Name: "db_pool_idle_conns", Help: "Idle connections.", Value: float64(st.IdleConns())},
			{Name: "db_pool_max_conns", Help: "Pool size limit.", Value: float64(st.MaxConns())},
			{Name: "db_pool_empty_acquire", Help: "Acquires so far that had to wait for a connection (cumulative).", Value: float64(st.EmptyAcquireCount())},
		}, nil
	}})
	reg.Register(metrics.Collector{Name: "payments", Collect: func(ctx context.Context) ([]metrics.Sample, error) {
		review, failed, err := paymentspg.AttentionCounts(ctx, pool)
		if err != nil {
			return nil, err
		}
		return []metrics.Sample{
			{Name: "payments_needing_review", Help: "Succeeded payments flagged for review (late success, possible overpayment).", Value: float64(review)},
			{Name: "refunds_failed", Help: "Refunds that failed.", Value: float64(failed)},
		}, nil
	}})
	reg.Register(metrics.Collector{Name: "email_outbox", Collect: func(ctx context.Context) ([]metrics.Sample, error) {
		h, err := notifications.ReadOutboxHealth(ctx, pool, time.Now())
		if err != nil {
			return nil, err
		}
		return []metrics.Sample{
			{Name: "email_outbox_pending", Help: "Emails waiting to be sent.", Value: float64(h.Pending)},
			{Name: "email_outbox_retrying", Help: "Emails waiting after a failed attempt.", Value: float64(h.Retrying)},
			{Name: "email_outbox_failed", Help: "Emails given up after every attempt (kept 30 days).", Value: float64(h.Failed)},
			{Name: "email_outbox_oldest_pending_seconds", Help: "Age of the oldest email waiting.", Value: h.OldestPending.Seconds()},
		}, nil
	}})
}

// sendReminders stores the reminder emails due (decision D49); each
// reminder is stored once whatever the number of runs.
func sendReminders(rentals *rentalsapp.Service) func(context.Context) error {
	return func(ctx context.Context) error {
		passCtx, cancel := context.WithTimeout(ctx, 2*time.Minute)
		defer cancel()
		if n, err := rentals.SendReminders(passCtx); err != nil {
			return fmt.Errorf("booking reminders (%d stored): %w", n, err)
		}
		return nil
	}
}

// expireHolds releases the holds that ran out. Each pass is bounded and safe
// to repeat, so a slow one only delays the next.
func expireHolds(rentals *rentalsapp.Service) func(context.Context) error {
	const batch = 100
	return func(ctx context.Context) error {
		passCtx, cancel := context.WithTimeout(ctx, 45*time.Second)
		defer cancel()
		var errs []error
		if n, err := rentals.ExpireHolds(passCtx, batch); err != nil {
			errs = append(errs, fmt.Errorf("booking hold expiry (%d expired): %w", n, err))
		}
		if n, err := rentals.ExpireModificationHolds(passCtx, batch); err != nil {
			errs = append(errs, fmt.Errorf("modification hold expiry (%d expired): %w", n, err))
		}
		return errors.Join(errs...)
	}
}

// purgeSupport deletes support conversations past their retention (decision
// D39), a bounded batch at a time until none are due.
func purgeSupport(retention *retentionapp.Service) func(context.Context) error {
	const batch, maxBatches = 100, 50
	return func(ctx context.Context) error {
		for range maxBatches {
			passCtx, cancel := context.WithTimeout(ctx, time.Minute)
			n, err := retention.PurgeSupport(passCtx, batch)
			cancel()
			if err != nil {
				return fmt.Errorf("support retention purge: %w", err)
			}
			if n > 0 {
				slog.Info("support conversations purged", "count", n)
			}
			if n < batch {
				return nil
			}
		}
		return nil
	}
}

// purgeExpired deletes spent tokens, login challenges and sessions past their
// retention, and uploaded files nothing uses after their grace period
// (decision D55). Batches are bounded and safe to repeat.
func purgeExpired(identities *identityapp.Service, files *mediaapp.Service) func(context.Context) error {
	const batch, maxBatches, maxFiles = 500, 20, 1000
	return func(ctx context.Context) error {
		var errs []error
		for range maxBatches {
			passCtx, cancel := context.WithTimeout(ctx, time.Minute)
			p, err := identities.PurgeSpent(passCtx, batch)
			cancel()
			if err != nil {
				errs = append(errs, fmt.Errorf("sign-in record purge: %w", err))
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
			errs = append(errs, fmt.Errorf("media orphan sweep: %w", err))
		}
		return errors.Join(errs...)
	}
}

// recognizeRevenue catches up the revenue of ended bookings (decision D41):
// bookings that ended before a tax profile covered them, and any change a
// booking transaction did not record. Booking transactions recognise revenue
// themselves; this only fills gaps.
func recognizeRevenue(revenue *taxapp.Service) func(context.Context) error {
	const batch, maxBatches = 100, 50
	return func(ctx context.Context) error {
		for range maxBatches {
			passCtx, cancel := context.WithTimeout(ctx, time.Minute)
			n, err := revenue.RecognizePending(passCtx, batch)
			cancel()
			if n > 0 {
				slog.Info("revenue recognised", "bookings", n)
			}
			if err != nil {
				return fmt.Errorf("revenue recognition: %w", err)
			}
			if n < batch {
				return nil
			}
		}
		return nil
	}
}

// reconcileGateway asks the payment gateway about open sessions (decision
// D57): records paid links the webhook missed and gives up links past their
// time. Nothing to do while online payment is off.
func reconcileGateway(rentals *rentalsapp.Service) func(context.Context) error {
	const batch = 50
	return func(ctx context.Context) error {
		passCtx, cancel := context.WithTimeout(ctx, 45*time.Second)
		defer cancel()
		n, err := rentals.ReconcileGateway(passCtx, batch)
		if n > 0 {
			slog.Info("gateway sessions settled", "count", n)
		}
		if err != nil {
			return fmt.Errorf("gateway reconciliation: %w", err)
		}
		return nil
	}
}

// sweepRateLimits deletes expired rate-limit windows.
func sweepRateLimits(l *ratelimitpg.Limiter, keep time.Duration) func(context.Context) error {
	return func(ctx context.Context) error {
		sweepCtx, cancel := context.WithTimeout(ctx, 30*time.Second)
		defer cancel()
		if _, err := l.Sweep(sweepCtx, time.Now().Add(-keep)); err != nil {
			return fmt.Errorf("rate limit sweep: %w", err)
		}
		return nil
	}
}
