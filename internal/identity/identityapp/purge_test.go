package identityapp_test

import (
	"context"
	"slices"
	"testing"
	"time"

	"webee_rentor/internal/identity"
	"webee_rentor/internal/identity/identitypg"
	"webee_rentor/internal/platform/postgres"
	"webee_rentor/internal/platform/postgres/pgtest"
)

// Decision D55: spent tokens and challenges go; sessions that ended more
// than 30 days ago go, except each user's latest; anything still usable
// stays; running again deletes nothing more.
func TestPurgeKeepsWhatIsStillUsable(t *testing.T) {
	ctx := context.Background()
	// A database of its own: the purge reads every row of the tables.
	url := pgtest.NewDatabase(t)
	if err := postgres.Migrate(url); err != nil {
		t.Fatal(err)
	}
	pool, err := postgres.Open(ctx, postgres.Config{DSN: url})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(pool.Close)
	e := newAuthEnvOn(t, &pgtest.Fixture{Pool: pool, Prefix: "purge"})
	now := e.clock.Now()
	day := 24 * time.Hour

	// A real account: its verification link was used at sign-up, and its
	// session is in use.
	active := e.register(t, "active@example.test")
	live := e.login(t, "active@example.test", password)
	old, quiet := e.register(t, "old@example.test"), e.register(t, "quiet@example.test")

	exec := func(q string, args ...any) {
		t.Helper()
		if _, err := pool.Exec(ctx, q, args...); err != nil {
			t.Fatal(err)
		}
	}
	token := func(table, hash string, user identity.UserID, created, expires time.Time, used bool) {
		t.Helper()
		var usedAt *time.Time
		if used {
			usedAt = &created
		}
		extra, values := "", ""
		if table == "login_challenges" {
			extra, values = ", enroll", ", false"
		}
		exec(`INSERT INTO `+table+` (token_hash, user_id, created_at, expires_at, used_at`+extra+`) VALUES ($1, $2, $3, $4, $5`+values+`)`,
			[]byte(hash), user, created, expires, usedAt)
	}
	token("password_reset_tokens", "reset-live", active, now.Add(-time.Minute), now.Add(29*time.Minute), false)
	token("password_reset_tokens", "reset-used", active, now.Add(-time.Minute), now.Add(29*time.Minute), true)
	token("password_reset_tokens", "reset-expired", active, now.Add(-time.Hour), now.Add(-30*time.Minute), false)
	token("email_verification_tokens", "verify-live", quiet, now.Add(-time.Hour), now.Add(23*time.Hour), false)
	token("login_challenges", "challenge-live", active, now.Add(-time.Minute), now.Add(4*time.Minute), false)
	token("login_challenges", "challenge-expired", active, now.Add(-10*time.Minute), now.Add(-5*time.Minute), false)

	session := func(id string, user identity.UserID, created, expires time.Time, revoked *time.Time) {
		t.Helper()
		exec(`INSERT INTO sessions (id, token_hash, user_id, created_at, expires_at, last_seen_at, revoked_at) VALUES ($1, $2, $3, $4, $5, $4, $6)`,
			id, []byte(id), user, created, expires, revoked)
	}
	ago := func(days int) time.Time { return now.Add(-time.Duration(days) * day) }
	revokedLongAgo := ago(31)
	session("ended-31", active, ago(38), ago(31), nil)
	session("ended-29", active, ago(36), ago(29), nil)
	session("revoked-31", active, ago(32), now.Add(day), &revokedLongAgo)
	// Users who stopped coming: only their latest session remains.
	session("old-only", old, ago(407), ago(400), nil)
	session("quiet-older", quiet, ago(300), ago(293), nil)
	session("quiet-latest", quiet, ago(200), ago(193), nil)
	lastSeen := func(user identity.UserID) time.Time {
		t.Helper()
		var at time.Time
		if err := pool.QueryRow(ctx, `SELECT max(coalesce(last_seen_at, created_at)) FROM sessions WHERE user_id = $1`, user).Scan(&at); err != nil {
			t.Fatal(err)
		}
		return at
	}
	before := map[identity.UserID]time.Time{active: lastSeen(active), old: lastSeen(old), quiet: lastSeen(quiet)}
	var verifiesBefore int
	if err := pool.QueryRow(ctx, `SELECT count(*) FROM email_verification_tokens WHERE used_at IS NOT NULL`).Scan(&verifiesBefore); err != nil || verifiesBefore != 3 {
		t.Fatalf("sign-up links used: %d, %v", verifiesBefore, err)
	}

	// A batch of one per table, then the rest.
	first, err := e.svc.PurgeSpent(ctx, 1)
	if err != nil || first != (identitypg.Purged{ResetTokens: 1, VerifyTokens: 1, Challenges: 1, Sessions: 1}) {
		t.Fatalf("first batch %+v, %v", first, err)
	}
	rest, err := e.svc.PurgeSpent(ctx, 100)
	if err != nil || rest != (identitypg.Purged{ResetTokens: 1, VerifyTokens: 2, Sessions: 2}) {
		t.Fatalf("second batch %+v, %v", rest, err)
	}
	if again, err := e.svc.PurgeSpent(ctx, 100); err != nil || again.Total() != 0 {
		t.Fatalf("a repeat purge deleted %+v, %v", again, err)
	}

	left := func(q string, args ...any) []string {
		t.Helper()
		rows, err := pool.Query(ctx, q, args...)
		if err != nil {
			t.Fatal(err)
		}
		defer rows.Close()
		var out []string
		for rows.Next() {
			var s string
			if err := rows.Scan(&s); err != nil {
				t.Fatal(err)
			}
			out = append(out, s)
		}
		return out
	}
	tokens := left(`SELECT convert_from(token_hash, 'UTF8') FROM password_reset_tokens
		UNION ALL SELECT convert_from(token_hash, 'UTF8') FROM email_verification_tokens
		UNION ALL SELECT convert_from(token_hash, 'UTF8') FROM login_challenges ORDER BY 1`)
	if want := []string{"challenge-live", "reset-live", "verify-live"}; !slices.Equal(tokens, want) {
		t.Fatalf("tokens left %v, want %v", tokens, want)
	}
	sessions := left(`SELECT id FROM sessions WHERE id <> $1 ORDER BY id`, live.Session.ID)
	if want := []string{"ended-29", "old-only", "quiet-latest"}; !slices.Equal(sessions, want) {
		t.Fatalf("sessions left %v, want %v", sessions, want)
	}
	e.principal(t, live.Token)
	for user, at := range before {
		if got := lastSeen(user); !got.Equal(at) {
			t.Errorf("last activity of %s moved from %v to %v", user, at, got)
		}
	}
	var audits int
	if err := pool.QueryRow(ctx, `SELECT count(*) FROM audit_events WHERE action = 'identity.auth_records_purged'`).Scan(&audits); err != nil || audits != 2 {
		t.Fatalf("one audit per batch that deleted something: %d, %v", audits, err)
	}
}
