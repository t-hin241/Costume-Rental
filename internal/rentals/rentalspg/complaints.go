package rentalspg

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"time"

	"github.com/jackc/pgx/v5"

	"webee_rentor/internal/delivery"
	"webee_rentor/internal/identity"
	"webee_rentor/internal/inventory"
	"webee_rentor/internal/platform/postgres"
	"webee_rentor/internal/rentals"
)

// StoredComplaint is a delivery complaint with its write version.
type StoredComplaint struct {
	Complaint *rentals.DeliveryComplaint
	Version   Version
}

const complaintColumns = `id, booking_id, kind, assets, description, evidence, raised_by_kind, raised_by_id, raised_at,
	status, fault, decided_by_kind, decided_by_id, decided_at, decision_note, credit, version`

// SaveComplaint inserts (v == 0) or updates a delivery complaint and returns
// the new version. A concurrent change is reported as postgres.ErrStale.
func SaveComplaint(ctx context.Context, q postgres.Querier, c *rentals.DeliveryComplaint, v Version, now time.Time) (Version, error) {
	var credit *string
	if c.Credit != nil {
		doc, err := json.Marshal(c.Credit)
		if err != nil {
			return 0, fmt.Errorf("encode complaint %s credit: %w", c.ID, err)
		}
		credit = ptr(string(doc))
	}
	var fault, decidedKind, decidedID *string
	if c.Fault != "" {
		fault = ptr(string(c.Fault))
	}
	if c.DecidedBy != nil {
		decidedKind, decidedID = ptr(string(c.DecidedBy.Kind)), &c.DecidedBy.ID
	}
	assets := make([]string, len(c.Assets))
	for i, a := range c.Assets {
		assets[i] = string(a)
	}
	evidence := append([]string{}, c.Evidence...)
	if v == 0 {
		_, err := q.Exec(ctx, `
			INSERT INTO delivery_complaints (id, booking_id, kind, assets, description, evidence, raised_by_kind, raised_by_id,
				raised_at, status, fault, decided_by_kind, decided_by_id, decided_at, decision_note, credit)
			VALUES ($1, $2, $3, $4, $5, $6, $7, $8, $9, $10, $11, $12, $13, $14, $15, $16)`,
			c.ID, c.BookingID, c.Kind, assets, c.Description, evidence, c.RaisedBy.Kind, c.RaisedBy.ID, c.RaisedAt.UTC(),
			c.Status, fault, decidedKind, decidedID, c.DecidedAt, c.DecisionNote, credit)
		if err != nil {
			return 0, fmt.Errorf("insert complaint %s: %w", c.ID, err)
		}
		return 1, nil
	}
	tag, err := q.Exec(ctx, `
		UPDATE delivery_complaints SET status = $2, fault = $3, decided_by_kind = $4, decided_by_id = $5, decided_at = $6,
			decision_note = $7, credit = $8, version = version + 1
		WHERE id = $1 AND version = $9`,
		c.ID, c.Status, fault, decidedKind, decidedID, c.DecidedAt, c.DecisionNote, credit, int(v))
	if err != nil {
		return 0, fmt.Errorf("update complaint %s: %w", c.ID, err)
	}
	if tag.RowsAffected() == 0 {
		return 0, fmt.Errorf("complaint %s version %d: %w", c.ID, v, postgres.ErrStale)
	}
	return v + 1, nil
}

// LoadComplaint reads one complaint, locked for update when asked. Lock it
// only while holding its booking's lock.
func LoadComplaint(ctx context.Context, q postgres.Querier, id rentals.ComplaintID, lock bool) (*rentals.DeliveryComplaint, Version, error) {
	sql := `SELECT ` + complaintColumns + ` FROM delivery_complaints WHERE id = $1`
	if lock {
		sql += ` FOR UPDATE`
	}
	c, v, err := scanComplaint(q.QueryRow(ctx, sql, id))
	if errors.Is(err, pgx.ErrNoRows) {
		return nil, 0, postgres.NotFound(err, fmt.Sprintf("complaint %s", id))
	}
	return c, v, err
}

// ComplaintsOfBooking lists a booking's complaints, oldest first.
func ComplaintsOfBooking(ctx context.Context, q postgres.Querier, id rentals.BookingID) ([]StoredComplaint, error) {
	return queryComplaints(ctx, q, `SELECT `+complaintColumns+` FROM delivery_complaints WHERE booking_id = $1 ORDER BY raised_at, id`, id)
}

// OpenComplaints lists complaints waiting for staff (OPEN or ACCEPTED, not
// remedied yet), oldest first, at most limit.
func OpenComplaints(ctx context.Context, q postgres.Querier, limit int) ([]StoredComplaint, error) {
	return queryComplaints(ctx, q, `SELECT `+complaintColumns+` FROM delivery_complaints
		WHERE status IN ('OPEN', 'ACCEPTED') ORDER BY raised_at, id LIMIT $1`, limit)
}

func queryComplaints(ctx context.Context, q postgres.Querier, sql string, args ...any) ([]StoredComplaint, error) {
	rows, err := q.Query(ctx, sql, args...)
	if err != nil {
		return nil, fmt.Errorf("read complaints: %w", err)
	}
	defer rows.Close()
	var out []StoredComplaint
	for rows.Next() {
		c, v, err := scanComplaint(rows)
		if err != nil {
			return nil, err
		}
		out = append(out, StoredComplaint{Complaint: c, Version: v})
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("read complaints: %w", err)
	}
	return out, nil
}

func scanComplaint(row pgx.Row) (*rentals.DeliveryComplaint, Version, error) {
	var c rentals.DeliveryComplaint
	var assets []string
	var raisedKind, raisedID string
	var fault, decidedKind, decidedID *string
	var credit []byte
	var v int
	err := row.Scan(&c.ID, &c.BookingID, &c.Kind, &assets, &c.Description, &c.Evidence, &raisedKind, &raisedID, &c.RaisedAt,
		&c.Status, &fault, &decidedKind, &decidedID, &c.DecidedAt, &c.DecisionNote, &credit, &v)
	if errors.Is(err, pgx.ErrNoRows) {
		return nil, 0, err
	}
	if err != nil {
		return nil, 0, fmt.Errorf("scan complaint: %w", err)
	}
	for _, a := range assets {
		c.Assets = append(c.Assets, inventory.AssetID(a))
	}
	c.RaisedBy = identity.Actor{Kind: identity.ActorKind(raisedKind), ID: raisedID}
	c.RaisedAt = c.RaisedAt.UTC()
	if fault != nil {
		c.Fault = delivery.Fault(*fault)
	}
	if decidedKind != nil && decidedID != nil {
		c.DecidedBy = &identity.Actor{Kind: identity.ActorKind(*decidedKind), ID: *decidedID}
	}
	c.DecidedAt = postgres.UTCPtr(c.DecidedAt)
	if len(credit) > 0 {
		c.Credit = &rentals.ServiceCredit{}
		if err := json.Unmarshal(credit, c.Credit); err != nil {
			return nil, 0, fmt.Errorf("decode complaint %s credit: %w", c.ID, err)
		}
	}
	return &c, Version(v), nil
}

func ptr[T any](v T) *T { return &v }

// EvidenceUploadedBy reports whether every named photo was uploaded by user
// (table evidence_files, written by mediaapp). No names is true. The rows
// stay locked until the transaction ends, so the orphan sweep (D55) cannot
// delete a photo a complaint is being saved with.
func EvidenceUploadedBy(ctx context.Context, q postgres.Querier, names []string, user identity.UserID) (bool, error) {
	if len(names) == 0 {
		return true, nil
	}
	var n int
	if err := q.QueryRow(ctx, `SELECT count(*) FROM (
		SELECT name FROM evidence_files WHERE name = ANY($1) AND uploaded_by = $2 FOR SHARE) f`,
		names, user).Scan(&n); err != nil {
		return false, fmt.Errorf("check evidence: %w", err)
	}
	return n == len(names), nil
}
