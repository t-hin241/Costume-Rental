package identitypg

import (
	"context"
	"fmt"
	"time"

	"webee_rentor/internal/platform/postgres"
)

// Purged counts the rows one purge deleted.
type Purged struct {
	ResetTokens  int
	VerifyTokens int
	Challenges   int
	Sessions     int
}

// Total is the number of rows deleted.
func (p Purged) Total() int { return p.ResetTokens + p.VerifyTokens + p.Challenges + p.Sessions }

// spentTokens are the single-use tables whose rows are of no use once used
// or expired: an unknown token is refused exactly like a spent one.
var spentTokens = []string{"password_reset_tokens", "email_verification_tokens", "login_challenges"}

// PurgeSpent deletes, at most limit rows per table, the emailed tokens and
// login challenges that were used or have expired by now, and the sessions
// that ended (expired or revoked) before sessionsBefore except the latest
// session of each user (decision D55).
func PurgeSpent(ctx context.Context, q postgres.Querier, now, sessionsBefore time.Time, limit int) (Purged, error) {
	var p Purged
	counts := []*int{&p.ResetTokens, &p.VerifyTokens, &p.Challenges}
	for i, table := range spentTokens {
		tag, err := q.Exec(ctx, `DELETE FROM `+table+` WHERE token_hash IN (
			SELECT token_hash FROM `+table+` WHERE used_at IS NOT NULL OR expires_at <= $1 LIMIT $2)`, now.UTC(), limit)
		if err != nil {
			return p, fmt.Errorf("purge %s: %w", table, err)
		}
		*counts[i] = int(tag.RowsAffected())
	}
	// The newest session of a user (by last use, then id) has no newer one,
	// so it never qualifies, however many purges run at once.
	tag, err := q.Exec(ctx, `DELETE FROM sessions WHERE id IN (
		SELECT s.id FROM sessions s
		WHERE (s.expires_at < $1 OR s.revoked_at < $1)
			AND EXISTS (SELECT 1 FROM sessions n WHERE n.user_id = s.user_id
				AND (coalesce(n.last_seen_at, n.created_at), n.id) > (coalesce(s.last_seen_at, s.created_at), s.id))
		LIMIT $2)`, sessionsBefore.UTC(), limit)
	if err != nil {
		return p, fmt.Errorf("purge sessions: %w", err)
	}
	p.Sessions = int(tag.RowsAffected())
	return p, nil
}
