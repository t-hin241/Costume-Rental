package postgres

import (
	"context"
	"errors"
	"fmt"
	"sync"
	"time"

	"github.com/jackc/pgx/v5"
)

// JobLocks hands out session advisory locks, one per job name, on a single
// connection of its own (outside the pool, so a long pass never takes a pool
// connection just to hold its lock). Every instance asks the same database, so
// only one instance at a time holds a job's lock. If the connection drops, the
// server releases its locks and the next call reconnects.
//
// The locks use the two-key form under the class hashtext('jobs'), a key space
// separate from the one-key transaction locks of the repositories.
type JobLocks struct {
	cfg  *pgx.ConnConfig
	mu   sync.Mutex
	conn *pgx.Conn
}

// NewJobLocks prepares the lock connection; it connects on first use.
func NewJobLocks(c Config) (*JobLocks, error) {
	cfg, err := pgx.ParseConfig(c.DSN)
	if err != nil {
		// The parse error may echo the DSN, which can hold a password.
		return nil, errors.New("postgres: invalid DATABASE_URL")
	}
	if c.ConnectTimeout > 0 {
		cfg.ConnectTimeout = c.ConnectTimeout
	}
	cfg.RuntimeParams["timezone"] = "UTC"
	if c.StatementTimeout > 0 {
		cfg.RuntimeParams["statement_timeout"] = fmt.Sprint(c.StatementTimeout.Milliseconds())
	}
	return &JobLocks{cfg: cfg}, nil
}

// TryLock takes the lock of the named job without waiting.
func (l *JobLocks) TryLock(ctx context.Context, name string) (func(), bool, error) {
	l.mu.Lock()
	defer l.mu.Unlock()
	if l.conn == nil || l.conn.IsClosed() {
		conn, err := pgx.ConnectConfig(ctx, l.cfg)
		if err != nil {
			return nil, false, fmt.Errorf("job lock connection: %w", err)
		}
		l.conn = conn
	}
	var ok bool
	if err := l.conn.QueryRow(ctx, `SELECT pg_try_advisory_lock(hashtext('jobs'), hashtext($1))`, name).Scan(&ok); err != nil {
		l.dropLocked()
		return nil, false, fmt.Errorf("job lock %s: %w", name, err)
	}
	if !ok {
		return nil, false, nil
	}
	conn := l.conn
	return func() { l.unlock(conn, name) }, true, nil
}

func (l *JobLocks) unlock(conn *pgx.Conn, name string) {
	l.mu.Lock()
	defer l.mu.Unlock()
	if l.conn != conn {
		return // the connection was replaced: its locks went with it
	}
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	if _, err := conn.Exec(ctx, `SELECT pg_advisory_unlock(hashtext('jobs'), hashtext($1))`, name); err != nil {
		// Closing the session is the sure way to release the lock.
		l.dropLocked()
	}
}

func (l *JobLocks) dropLocked() {
	if l.conn != nil {
		ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer cancel()
		_ = l.conn.Close(ctx) // closing releases every lock of the session
		l.conn = nil
	}
}

// Close releases every lock and closes the connection.
func (l *JobLocks) Close() {
	l.mu.Lock()
	defer l.mu.Unlock()
	l.dropLocked()
}
