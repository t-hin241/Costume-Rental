package retentionpg

import (
	"context"
	"errors"
	"fmt"

	"github.com/jackc/pgx/v5"

	"webee_rentor/internal/identity"
	"webee_rentor/internal/platform/postgres"
	"webee_rentor/internal/retention"
)

// accountFacts is profileFacts for any customer account, with or without a
// profile (decision D50): a customer who never filled one in may still ask
// to close the account.
const accountFacts = `
	SELECT u.id, u.email, coalesce(p.full_name, ''), coalesce(p.phone, ''),
		GREATEST(u.created_at, p.updated_at,
			(SELECT max(coalesce(s.last_seen_at, s.created_at)) FROM sessions s WHERE s.user_id = u.id),
			(SELECT max(coalesce(b.completed_at, b.cancelled_at, b.expired_at, b.created_at)) FROM bookings b WHERE b.customer_id = u.id),
			(SELECT max(m.at) FROM support_messages m WHERE m.author_id = u.id)) AS last_activity,
		(SELECT count(*) FROM bookings b WHERE b.customer_id = u.id
			AND b.status NOT IN ('COMPLETED', 'CANCELLED', 'EXPIRED')) AS open_bookings,
		(SELECT count(*) FROM support_requests r WHERE r.customer_id = u.id AND r.status <> 'RESOLVED') AS open_support,
		coalesce((SELECT array_agg(b.id ORDER BY b.id) FROM bookings b WHERE b.customer_id = u.id
			AND b.status IN ('COMPLETED', 'CANCELLED', 'EXPIRED')), '{}') AS finished,
		1
	FROM users u
	LEFT JOIN customer_profiles p ON p.user_id = u.id
	WHERE u.id = $1`

// AccountOf reads the retention facts of one account.
func AccountOf(ctx context.Context, q postgres.Querier, user identity.UserID) (Profile, error) {
	all, _, err := scanProfiles(ctx, q, accountFacts, string(user))
	if err != nil {
		return Profile{}, err
	}
	if len(all) == 0 {
		return Profile{}, fmt.Errorf("account %s: %w", user, postgres.ErrNotFound)
	}
	return all[0], nil
}

// Personal data kept beside bookings is erased with the profile (D50): the
// rows stay, their personal content goes.

// MaskDeliveryAddresses clears the recipient's name, phone and street on
// every shipment of the customer; the ward and province stay for counts.
func MaskDeliveryAddresses(ctx context.Context, q postgres.Querier, user identity.UserID) (int64, error) {
	const blank = `'{"RecipientName": "", "Phone": "", "Line": ""}'::jsonb`
	tag, err := q.Exec(ctx, `
		UPDATE delivery_tasks SET
			to_address = CASE WHEN direction = 'OUTBOUND' THEN to_address || `+blank+` ELSE to_address END,
			from_address = CASE WHEN direction = 'RETURN' THEN from_address || `+blank+` ELSE from_address END,
			version = version + 1
		WHERE customer_id = $1`, string(user))
	if err != nil {
		return 0, fmt.Errorf("mask delivery addresses of %s: %w", user, err)
	}
	return tag.RowsAffected(), nil
}

// ClearCustomerNotes empties the free text kept about the customer's
// bookings: staff contact notes and the customer's complaint descriptions,
// and drops the complaint photos. It returns the photo names, whose files
// the caller deletes once the transaction commits.
func ClearCustomerNotes(ctx context.Context, q postgres.Querier, user identity.UserID) ([]string, error) {
	if _, err := q.Exec(ctx, `UPDATE booking_contact_notes SET note = ''
		WHERE note <> '' AND booking_id IN (SELECT id FROM bookings WHERE customer_id = $1)`, string(user)); err != nil {
		return nil, fmt.Errorf("clear contact notes of %s: %w", user, err)
	}
	rows, err := q.Query(ctx, `
		SELECT DISTINCT unnest(evidence) FROM delivery_complaints
		WHERE booking_id IN (SELECT id FROM bookings WHERE customer_id = $1)
		UNION
		SELECT name FROM evidence_files WHERE uploaded_by = $1`, string(user))
	if err != nil {
		return nil, fmt.Errorf("photos of %s: %w", user, err)
	}
	names, err := pgx.CollectRows(rows, pgx.RowTo[string])
	if err != nil {
		return nil, fmt.Errorf("photos of %s: %w", user, err)
	}
	if _, err := q.Exec(ctx, `UPDATE delivery_complaints SET description = '', evidence = '{}', version = version + 1
		WHERE booking_id IN (SELECT id FROM bookings WHERE customer_id = $1) AND (description <> '' OR evidence <> '{}')`,
		string(user)); err != nil {
		return nil, fmt.Errorf("clear complaints of %s: %w", user, err)
	}
	if _, err := q.Exec(ctx, `DELETE FROM evidence_files WHERE name = ANY($1)`, names); err != nil {
		return nil, fmt.Errorf("delete evidence of %s: %w", user, err)
	}
	return names, nil
}

const closureColumns = `id, user_id, status, requested_at, decided_at, coalesce(decided_by, ''), note`

func scanClosure(row pgx.Row) (retention.ClosureRequest, error) {
	var c retention.ClosureRequest
	err := row.Scan(&c.ID, &c.UserID, &c.Status, &c.RequestedAt, &c.DecidedAt, &c.DecidedBy, &c.Note)
	c.RequestedAt, c.DecidedAt = c.RequestedAt.UTC(), postgres.UTCPtr(c.DecidedAt)
	return c, err
}

// InsertClosure stores a new request; a second open one for the same
// customer is retention.ErrClosureOpen.
func InsertClosure(ctx context.Context, q postgres.Querier, c retention.ClosureRequest) error {
	_, err := q.Exec(ctx, `INSERT INTO account_closure_requests (id, user_id, status, requested_at) VALUES ($1, $2, $3, $4)`,
		c.ID, c.UserID, c.Status, c.RequestedAt)
	if postgres.IsUniqueViolation(err, "account_closure_requests_open") {
		return retention.ErrClosureOpen
	}
	if err != nil {
		return fmt.Errorf("insert closure request: %w", err)
	}
	return nil
}

// SaveClosure stores a decision on a request.
func SaveClosure(ctx context.Context, q postgres.Querier, c retention.ClosureRequest) error {
	_, err := q.Exec(ctx, `UPDATE account_closure_requests SET status = $2, decided_at = $3, decided_by = nullif($4, ''), note = $5
		WHERE id = $1`, c.ID, c.Status, c.DecidedAt, c.DecidedBy, c.Note)
	if err != nil {
		return fmt.Errorf("save closure request %s: %w", c.ID, err)
	}
	return nil
}

// LoadClosure reads one request, locked when asked.
func LoadClosure(ctx context.Context, q postgres.Querier, id string, lock bool) (retention.ClosureRequest, error) {
	sql := `SELECT ` + closureColumns + ` FROM account_closure_requests WHERE id = $1`
	if lock {
		sql += ` FOR UPDATE`
	}
	c, err := scanClosure(q.QueryRow(ctx, sql, id))
	if errors.Is(err, pgx.ErrNoRows) {
		return c, postgres.NotFound(err, "closure request "+id)
	}
	return c, err
}

// LatestClosure reads the customer's open request, or else their most
// recently decided one, if any.
func LatestClosure(ctx context.Context, q postgres.Querier, user identity.UserID) (*retention.ClosureRequest, error) {
	c, err := scanClosure(q.QueryRow(ctx, `SELECT `+closureColumns+` FROM account_closure_requests
		WHERE user_id = $1 ORDER BY status = 'REQUESTED' DESC, coalesce(decided_at, requested_at) DESC, id DESC LIMIT 1`, string(user)))
	if errors.Is(err, pgx.ErrNoRows) {
		return nil, nil
	}
	if err != nil {
		return nil, fmt.Errorf("closure request of %s: %w", user, err)
	}
	return &c, nil
}

// OpenClosures lists requests waiting for an admin, oldest first.
func OpenClosures(ctx context.Context, q postgres.Querier, limit int) ([]retention.ClosureRequest, error) {
	rows, err := q.Query(ctx, `SELECT `+closureColumns+` FROM account_closure_requests
		WHERE status = 'REQUESTED' ORDER BY requested_at, id LIMIT $1`, limit)
	if err != nil {
		return nil, fmt.Errorf("closure requests: %w", err)
	}
	defer rows.Close()
	var out []retention.ClosureRequest
	for rows.Next() {
		c, err := scanClosure(rows)
		if err != nil {
			return nil, fmt.Errorf("closure requests: %w", err)
		}
		out = append(out, c)
	}
	return out, rows.Err()
}
