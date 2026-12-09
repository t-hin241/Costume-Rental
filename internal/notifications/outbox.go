package notifications

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"regexp"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"webee_rentor/internal/platform/ids"
	"webee_rentor/internal/platform/postgres"
	"webee_rentor/internal/platform/secretbox"
)

// Outbox stores messages in the business transaction (T06): rolled back
// with it, committed with it, sent afterwards by a Dispatcher. Recipient,
// subject and body are sealed at rest; they may carry an account link
// token and personal data.
type Outbox struct {
	box   *secretbox.Box
	now   func() time.Time
	newID func() string
}

// NewOutbox builds an outbox sealing messages with box.
func NewOutbox(box *secretbox.Box) (*Outbox, error) {
	if box == nil {
		return nil, errors.New("notifications: the outbox needs a secret box")
	}
	return &Outbox{box: box, now: time.Now, newID: ids.New}, nil
}

// OutboxOption configures an outbox, for tests.
type OutboxOption func(*Outbox)

// WithOutboxClock replaces time.Now.
func WithOutboxClock(now func() time.Time) OutboxOption { return func(o *Outbox) { o.now = now } }

// Apply sets options.
func (o *Outbox) Apply(opts ...OutboxOption) *Outbox {
	for _, f := range opts {
		f(o)
	}
	return o
}

type payload struct {
	To      string `json:"to"`
	Subject string `json:"subject"`
	Body    string `json:"body"`
}

func sealContext(id string) string { return "notification:" + id }

// Put stores m in the caller's transaction q. A non-empty key makes the
// message unique: putting the same key again stores nothing (reminders).
// An empty key always stores a new message.
func (o *Outbox) Put(ctx context.Context, q postgres.Querier, key string, m Message) error {
	if strings.TrimSpace(m.To) == "" || strings.TrimSpace(m.Kind) == "" {
		return errors.New("notifications: a message needs a recipient and a kind")
	}
	id := o.newID()
	if key == "" {
		key = "message:" + id
	}
	data, err := json.Marshal(payload{To: m.To, Subject: m.Subject, Body: m.Body})
	if err != nil {
		return fmt.Errorf("encode %s message: %w", m.Kind, err)
	}
	now := o.now().UTC()
	if _, err := q.Exec(ctx, `
		INSERT INTO notification_outbox (id, dedupe_key, kind, payload, status, next_attempt_at, created_at)
		VALUES ($1, $2, $3, $4, 'PENDING', $5, $5)
		ON CONFLICT (dedupe_key) DO NOTHING`, id, key, m.Kind, o.box.Seal(data, sealContext(id)), now); err != nil {
		return fmt.Errorf("queue %s message: %w", m.Kind, err)
	}
	return nil
}

// DispatchConfig bounds the background sender.
type DispatchConfig struct {
	Interval time.Duration // how often pending messages are looked for
	Batch    int           // messages sent per round
	Timeout  time.Duration // per delivery attempt
	Attempts int           // attempts before a message is given up
	Backoff  time.Duration // wait after the first failure, doubled after each
	Keep     time.Duration // how long finished rows are kept
}

// DefaultDispatchConfig suits a single shop: retries over about four hours.
func DefaultDispatchConfig() DispatchConfig {
	return DispatchConfig{Interval: 5 * time.Second, Batch: 20, Timeout: 15 * time.Second, Attempts: 8, Backoff: time.Minute, Keep: 30 * 24 * time.Hour}
}

// Dispatcher sends stored messages. Each message is locked with FOR UPDATE
// SKIP LOCKED while it is sent, so several dispatchers never send one
// message twice at the same time; a crash before the result is saved sends
// it again (at least once).
type Dispatcher struct {
	pool   *pgxpool.Pool
	box    *secretbox.Box
	sender Sender
	cfg    DispatchConfig
	now    func() time.Time
}

// NewDispatcher builds a dispatcher.
func NewDispatcher(pool *pgxpool.Pool, box *secretbox.Box, sender Sender, cfg DispatchConfig) (*Dispatcher, error) {
	if pool == nil || box == nil || sender == nil || cfg.Interval <= 0 || cfg.Batch < 1 || cfg.Timeout <= 0 || cfg.Attempts < 1 || cfg.Backoff < 0 || cfg.Keep <= 0 {
		return nil, errors.New("notifications: invalid dispatcher configuration")
	}
	return &Dispatcher{pool: pool, box: box, sender: sender, cfg: cfg, now: time.Now}, nil
}

// WithClock replaces time.Now, for tests.
func (d *Dispatcher) WithClock(now func() time.Time) *Dispatcher {
	d.now = now
	return d
}

// Run sends pending messages until ctx ends, and purges finished rows
// older than Keep once an hour.
func (d *Dispatcher) Run(ctx context.Context) {
	send := time.NewTicker(d.cfg.Interval)
	defer send.Stop()
	purge := time.NewTicker(time.Hour)
	defer purge.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-send.C:
			if _, err := d.SendDue(ctx); err != nil && ctx.Err() == nil {
				slog.ErrorContext(ctx, "email dispatch failed", "error", err)
			}
		case <-purge.C:
			if _, err := d.Purge(ctx); err != nil && ctx.Err() == nil {
				slog.ErrorContext(ctx, "email outbox purge failed", "error", err)
			}
		}
	}
}

// SendDue sends up to Batch messages that are due and returns how many
// were delivered.
func (d *Dispatcher) SendDue(ctx context.Context) (int, error) {
	sent := 0
	for range d.cfg.Batch {
		done, ok, err := d.sendOne(ctx)
		if err != nil || !ok {
			return sent, err
		}
		if done {
			sent++
		}
	}
	return sent, nil
}

// sendOne handles the next due message: ok is false when none is due, done
// when it was delivered.
func (d *Dispatcher) sendOne(ctx context.Context) (done, ok bool, err error) {
	err = postgres.InTx(ctx, d.pool, func(tx pgx.Tx) error {
		done, ok = false, false
		now := d.now().UTC()
		var id, kind string
		var sealed []byte
		var attempts int
		err := tx.QueryRow(ctx, `SELECT id, kind, payload, attempts FROM notification_outbox
			WHERE status = 'PENDING' AND next_attempt_at <= $1
			ORDER BY next_attempt_at, id LIMIT 1 FOR UPDATE SKIP LOCKED`, now).Scan(&id, &kind, &sealed, &attempts)
		if errors.Is(err, pgx.ErrNoRows) {
			return nil
		}
		if err != nil {
			return fmt.Errorf("read outbox: %w", err)
		}
		ok = true
		var p payload
		plain, err := d.box.Open(sealed, sealContext(id))
		if err == nil {
			err = json.Unmarshal(plain, &p)
		}
		if err != nil {
			// Unreadable (key rotated without migrating): give up at once.
			slog.ErrorContext(ctx, "email unreadable, given up", "kind", kind, "message_id", id)
			return d.finish(ctx, tx, id, "FAILED", attempts+1, "unreadable payload", now)
		}
		sendCtx, cancel := context.WithTimeout(ctx, d.cfg.Timeout)
		sendErr := d.sender.Send(sendCtx, Message{Kind: kind, To: p.To, Subject: p.Subject, Body: p.Body})
		cancel()
		if sendErr == nil {
			done = true
			return d.finish(ctx, tx, id, "SENT", attempts+1, "", now)
		}
		reason := redact(sendErr.Error(), p.To)
		attempts++
		if attempts >= d.cfg.Attempts {
			slog.ErrorContext(ctx, "email not delivered, given up", "kind", kind, "message_id", id, "attempts", attempts, "error", reason)
			return d.finish(ctx, tx, id, "FAILED", attempts, reason, now)
		}
		slog.WarnContext(ctx, "email not delivered, will retry", "kind", kind, "message_id", id, "attempts", attempts, "error", reason)
		wait := d.cfg.Backoff << (attempts - 1)
		_, err = tx.Exec(ctx, `UPDATE notification_outbox SET attempts = $2, next_attempt_at = $3, last_error = $4 WHERE id = $1`,
			id, attempts, now.Add(wait), reason)
		return err
	})
	return done, ok, err
}

// finish ends a message as SENT or FAILED and clears its sealed content.
func (d *Dispatcher) finish(ctx context.Context, tx pgx.Tx, id, status string, attempts int, reason string, now time.Time) error {
	_, err := tx.Exec(ctx, `UPDATE notification_outbox SET status = $2, attempts = $3, last_error = $4, finished_at = $5, payload = NULL
		WHERE id = $1`, id, status, attempts, reason, now)
	return err
}

// Purge deletes messages finished longer than Keep ago.
func (d *Dispatcher) Purge(ctx context.Context) (int64, error) {
	tag, err := d.pool.Exec(ctx, `DELETE FROM notification_outbox WHERE status <> 'PENDING' AND finished_at < $1`, d.now().UTC().Add(-d.cfg.Keep))
	if err != nil {
		return 0, fmt.Errorf("purge outbox: %w", err)
	}
	return tag.RowsAffected(), nil
}

// redact keeps the recipient out of logs and stored errors (a mail server
// may echo it back) and bounds the length.
func redact(msg, recipient string) string {
	if recipient != "" {
		msg = regexp.MustCompile(`(?i)`+regexp.QuoteMeta(recipient)).ReplaceAllLiteralString(msg, "<recipient>")
	}
	if len(msg) > 300 {
		msg = msg[:300]
	}
	return msg
}

// OutboxHealth is what operators watch in the email outbox.
type OutboxHealth struct {
	Pending  int // waiting to be sent
	Retrying int // waiting after at least one failed attempt
	Failed   int // given up (kept until purged after Keep)
	// OldestPending is how long the oldest waiting message has waited.
	OldestPending time.Duration
}

// ReadOutboxHealth counts the outbox rows by state, for the metrics.
func ReadOutboxHealth(ctx context.Context, q postgres.Querier, now time.Time) (OutboxHealth, error) {
	var h OutboxHealth
	var oldest *time.Time
	err := q.QueryRow(ctx, `
		SELECT count(*) FILTER (WHERE status = 'PENDING'),
		       count(*) FILTER (WHERE status = 'PENDING' AND attempts > 0),
		       count(*) FILTER (WHERE status = 'FAILED'),
		       min(created_at) FILTER (WHERE status = 'PENDING')
		FROM notification_outbox`).Scan(&h.Pending, &h.Retrying, &h.Failed, &oldest)
	if err != nil {
		return OutboxHealth{}, fmt.Errorf("outbox health: %w", err)
	}
	if oldest != nil {
		h.OldestPending = max(now.Sub(*oldest), 0)
	}
	return h, nil
}
