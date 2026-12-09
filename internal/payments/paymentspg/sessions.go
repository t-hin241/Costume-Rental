package paymentspg

import (
	"context"
	"errors"
	"fmt"
	"time"

	"github.com/jackc/pgx/v5"

	"webee_rentor/internal/payments"
	"webee_rentor/internal/platform/postgres"
)

// GatewaySession is the provider's payment link for one pending gateway
// payment (decision D57). The payment itself lives on the ledger.
type GatewaySession struct {
	PaymentID      payments.PaymentID
	BookingRef     string
	Provider       string
	OrderCode      int64
	Purpose        payments.OnlinePurpose
	Channel        string
	CheckoutURL    string
	ProviderLinkID string
	ExpiresAt      time.Time
	CreatedAt      time.Time
	ClosedAt       *time.Time
}

const sessionColumns = `payment_id, booking_id, provider, order_code, purpose, channel, checkout_url,
	coalesce(provider_link_id, ''), expires_at, created_at, closed_at`

func scanSession(row pgx.Row) (GatewaySession, error) {
	var s GatewaySession
	err := row.Scan(&s.PaymentID, &s.BookingRef, &s.Provider, &s.OrderCode, &s.Purpose, &s.Channel, &s.CheckoutURL,
		&s.ProviderLinkID, &s.ExpiresAt, &s.CreatedAt, &s.ClosedAt)
	if errors.Is(err, pgx.ErrNoRows) {
		return GatewaySession{}, postgres.ErrNotFound
	}
	if err != nil {
		return GatewaySession{}, fmt.Errorf("gateway session: %w", err)
	}
	s.ExpiresAt, s.CreatedAt = s.ExpiresAt.UTC(), s.CreatedAt.UTC()
	if s.ClosedAt != nil {
		t := s.ClosedAt.UTC()
		s.ClosedAt = &t
	}
	return s, nil
}

// NextOrderCode reserves the provider order code of a new session.
func NextOrderCode(ctx context.Context, q postgres.Querier) (int64, error) {
	var n int64
	if err := q.QueryRow(ctx, `SELECT nextval('gateway_order_codes')`).Scan(&n); err != nil {
		return 0, fmt.Errorf("gateway order code: %w", err)
	}
	return n, nil
}

// InsertSession stores a new session. Its payment is saved with the ledger in
// the same transaction (the reference is checked at commit).
func InsertSession(ctx context.Context, q postgres.Querier, s GatewaySession) error {
	_, err := q.Exec(ctx, `INSERT INTO gateway_sessions (payment_id, booking_id, provider, order_code, purpose, channel, expires_at, created_at)
		VALUES ($1, $2, $3, $4, $5, $6, $7, $8)`,
		s.PaymentID, s.BookingRef, s.Provider, s.OrderCode, s.Purpose, s.Channel, s.ExpiresAt, s.CreatedAt)
	if err != nil {
		return fmt.Errorf("insert gateway session: %w", err)
	}
	return nil
}

// SetSessionLink records the link the provider created. It only fills an empty
// link, so a late answer never overwrites another.
func SetSessionLink(ctx context.Context, q postgres.Querier, id payments.PaymentID, checkoutURL, linkID string) error {
	_, err := q.Exec(ctx, `UPDATE gateway_sessions SET checkout_url = $2, provider_link_id = $3
		WHERE payment_id = $1 AND checkout_url = ''`, id, checkoutURL, linkID)
	if err != nil {
		return fmt.Errorf("gateway session link: %w", err)
	}
	return nil
}

// CloseSession marks a session settled. Idempotent.
func CloseSession(ctx context.Context, q postgres.Querier, id payments.PaymentID, now time.Time) error {
	_, err := q.Exec(ctx, `UPDATE gateway_sessions SET closed_at = $2 WHERE payment_id = $1 AND closed_at IS NULL`, id, now)
	if err != nil {
		return fmt.Errorf("close gateway session: %w", err)
	}
	return nil
}

// Session reads a session by its payment.
func Session(ctx context.Context, q postgres.Querier, id payments.PaymentID) (GatewaySession, error) {
	return scanSession(q.QueryRow(ctx, `SELECT `+sessionColumns+` FROM gateway_sessions WHERE payment_id = $1`, id))
}

// SessionByOrderCode reads the session a provider notification is about.
func SessionByOrderCode(ctx context.Context, q postgres.Querier, provider string, code int64) (GatewaySession, error) {
	return scanSession(q.QueryRow(ctx, `SELECT `+sessionColumns+` FROM gateway_sessions WHERE provider = $1 AND order_code = $2`, provider, code))
}

// OpenSessions lists the sessions of a booking not settled yet, newest first.
func OpenSessions(ctx context.Context, q postgres.Querier, bookingRef string) ([]GatewaySession, error) {
	return sessions(ctx, q, `SELECT `+sessionColumns+` FROM gateway_sessions
		WHERE booking_id = $1 AND closed_at IS NULL ORDER BY created_at DESC, payment_id`, bookingRef)
}

// SessionsToReconcile lists open sessions created before cutoff, oldest first:
// the reconciliation job asks the provider about each.
func SessionsToReconcile(ctx context.Context, q postgres.Querier, cutoff time.Time, limit int) ([]GatewaySession, error) {
	return sessions(ctx, q, `SELECT `+sessionColumns+` FROM gateway_sessions
		WHERE closed_at IS NULL AND created_at < $1 ORDER BY created_at, payment_id LIMIT $2`, cutoff, limit)
}

func sessions(ctx context.Context, q postgres.Querier, sql string, args ...any) ([]GatewaySession, error) {
	rows, err := q.Query(ctx, sql, args...)
	if err != nil {
		return nil, fmt.Errorf("gateway sessions: %w", err)
	}
	defer rows.Close()
	var out []GatewaySession
	for rows.Next() {
		s, err := scanSession(rows)
		if err != nil {
			return nil, err
		}
		out = append(out, s)
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("gateway sessions: %w", err)
	}
	return out, nil
}
