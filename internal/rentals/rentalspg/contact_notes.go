package rentalspg

import (
	"context"
	"fmt"

	"github.com/jackc/pgx/v5"

	"webee_rentor/internal/identity"
	"webee_rentor/internal/platform/postgres"
	"webee_rentor/internal/rentals"
)

// InsertContactNote stores a staff note on reaching a customer.
func InsertContactNote(ctx context.Context, q postgres.Querier, n rentals.ContactNote) error {
	_, err := q.Exec(ctx, `
		INSERT INTO booking_contact_notes (id, booking_id, outcome, note, actor_id, at)
		VALUES ($1, $2, $3, $4, $5, $6)`, n.ID, n.BookingID, n.Outcome, n.Note, n.Actor.ID, n.At.UTC())
	if err != nil {
		return fmt.Errorf("insert contact note of booking %s: %w", n.BookingID, err)
	}
	return nil
}

const contactNoteColumns = `id, booking_id, outcome, note, actor_id, at`

func collectContactNotes(rows pgx.Rows) ([]rentals.ContactNote, error) {
	out, err := pgx.CollectRows(rows, func(r pgx.CollectableRow) (rentals.ContactNote, error) {
		var n rentals.ContactNote
		var actor string
		if err := r.Scan(&n.ID, &n.BookingID, &n.Outcome, &n.Note, &actor, &n.At); err != nil {
			return n, err
		}
		n.Actor, n.At = identity.UserActor(identity.UserID(actor)), n.At.UTC()
		return n, nil
	})
	if err != nil {
		return nil, fmt.Errorf("scan contact notes: %w", err)
	}
	return out, nil
}

// ContactNotesOf lists a booking's contact notes, newest first.
func ContactNotesOf(ctx context.Context, q postgres.Querier, id rentals.BookingID, limit int) ([]rentals.ContactNote, error) {
	rows, err := q.Query(ctx, `SELECT `+contactNoteColumns+` FROM booking_contact_notes
		WHERE booking_id = $1 ORDER BY at DESC, id DESC LIMIT $2`, id, limit)
	if err != nil {
		return nil, fmt.Errorf("read contact notes of booking %s: %w", id, err)
	}
	return collectContactNotes(rows)
}

// LatestContactNotes returns the newest contact note of each booking that
// has one.
func LatestContactNotes(ctx context.Context, q postgres.Querier, ids []rentals.BookingID) (map[rentals.BookingID]rentals.ContactNote, error) {
	if len(ids) == 0 {
		return map[rentals.BookingID]rentals.ContactNote{}, nil
	}
	keys := make([]string, len(ids))
	for i, id := range ids {
		keys[i] = string(id)
	}
	rows, err := q.Query(ctx, `SELECT DISTINCT ON (booking_id) `+contactNoteColumns+` FROM booking_contact_notes
		WHERE booking_id = ANY($1) ORDER BY booking_id, at DESC, id DESC`, keys)
	if err != nil {
		return nil, fmt.Errorf("read latest contact notes: %w", err)
	}
	notes, err := collectContactNotes(rows)
	if err != nil {
		return nil, err
	}
	out := make(map[rentals.BookingID]rentals.ContactNote, len(notes))
	for _, n := range notes {
		out[n.BookingID] = n
	}
	return out, nil
}
