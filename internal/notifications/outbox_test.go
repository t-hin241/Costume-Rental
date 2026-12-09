package notifications_test

import (
	"bytes"
	"context"
	"errors"
	"sync"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"webee_rentor/internal/notifications"
	"webee_rentor/internal/platform/postgres"
	"webee_rentor/internal/platform/postgres/pgtest"
	"webee_rentor/internal/platform/secretbox"
)

func TestMain(m *testing.M) { pgtest.Main(m, nil) }

func box(t *testing.T) *secretbox.Box {
	t.Helper()
	b, err := secretbox.New(bytes.Repeat([]byte{7}, 32))
	if err != nil {
		t.Fatal(err)
	}
	return b
}

// emptyOutbox gives a database whose outbox holds nothing yet.
func emptyOutbox(t *testing.T) (*pgxpool.Pool, *notifications.Outbox, *pgtest.Clock) {
	t.Helper()
	pool := pgtest.Pool(t)
	if _, err := pool.Exec(context.Background(), `DELETE FROM notification_outbox`); err != nil {
		t.Fatal(err)
	}
	clock := pgtest.NewClock(pgtest.Now)
	o, err := notifications.NewOutbox(box(t))
	if err != nil {
		t.Fatal(err)
	}
	return pool, o.Apply(notifications.WithOutboxClock(clock.Now)), clock
}

func dispatcher(t *testing.T, pool *pgxpool.Pool, s notifications.Sender, clock *pgtest.Clock) *notifications.Dispatcher {
	t.Helper()
	cfg := notifications.DefaultDispatchConfig()
	cfg.Attempts, cfg.Batch = 3, 50
	d, err := notifications.NewDispatcher(pool, box(t), s, cfg)
	if err != nil {
		t.Fatal(err)
	}
	return d.WithClock(clock.Now)
}

func count(t *testing.T, pool *pgxpool.Pool, where string) int {
	t.Helper()
	var n int
	if err := pool.QueryRow(context.Background(), `SELECT count(*) FROM notification_outbox WHERE `+where).Scan(&n); err != nil {
		t.Fatal(err)
	}
	return n
}

var msg = notifications.Message{Kind: "test", To: "khach@example.test", Subject: "Chủ đề", Body: "Nội dung bí mật #token=ABC"}

// T06: a message lives and dies with its transaction, a key stores it once,
// and its content is sealed at rest.
func TestOutboxFollowsTheTransaction(t *testing.T) {
	pool, o, _ := emptyOutbox(t)
	ctx := context.Background()
	boom := errors.New("business rule failed")
	err := postgres.InTx(ctx, pool, func(tx pgx.Tx) error {
		if err := o.Put(ctx, tx, "", msg); err != nil {
			return err
		}
		return boom
	})
	if !errors.Is(err, boom) || count(t, pool, "true") != 0 {
		t.Fatalf("a rolled-back change left %d messages", count(t, pool, "true"))
	}
	for range 2 {
		if err := postgres.InTx(ctx, pool, func(tx pgx.Tx) error { return o.Put(ctx, tx, "remind:x:1", msg) }); err != nil {
			t.Fatal(err)
		}
	}
	if err := postgres.InTx(ctx, pool, func(tx pgx.Tx) error { return o.Put(ctx, tx, "", msg) }); err != nil {
		t.Fatal(err)
	}
	if n := count(t, pool, "status = 'PENDING'"); n != 2 {
		t.Fatalf("pending = %d, want 2 (one keyed, one plain)", n)
	}
	var raw []byte
	if err := pool.QueryRow(ctx, `SELECT payload FROM notification_outbox LIMIT 1`).Scan(&raw); err != nil {
		t.Fatal(err)
	}
	for _, plain := range []string{msg.To, "token=ABC", "Chủ đề"} {
		if bytes.Contains(raw, []byte(plain)) {
			t.Fatalf("%q is stored in clear", plain)
		}
	}
}

// T06: delivery is retried with a growing wait, errors never keep the
// address, a message is given up after the last attempt, and finished
// messages lose their content and are purged later.
func TestDispatcherRetriesAndForgets(t *testing.T) {
	pool, o, clock := emptyOutbox(t)
	ctx := context.Background()
	if err := postgres.InTx(ctx, pool, func(tx pgx.Tx) error { return o.Put(ctx, tx, "", msg) }); err != nil {
		t.Fatal(err)
	}
	s := &fakeSender{failures: 1}
	d := dispatcher(t, pool, s, clock)
	if n, err := d.SendDue(ctx); err != nil || n != 0 {
		t.Fatalf("first round sent %d, %v", n, err)
	}
	var lastErr string
	if err := pool.QueryRow(ctx, `SELECT last_error FROM notification_outbox`).Scan(&lastErr); err != nil {
		t.Fatal(err)
	}
	if lastErr == "" || bytes.Contains([]byte(lastErr), []byte("khach@example")) {
		t.Fatalf("stored error %q must not hold the address", lastErr)
	}
	if n, _ := d.SendDue(ctx); n != 0 {
		t.Fatal("a retry before its wait was sent")
	}
	clock.Set(pgtest.Now.Add(time.Minute))
	if n, err := d.SendDue(ctx); err != nil || n != 1 || len(s.messages()) != 1 || s.messages()[0].Body != msg.Body {
		t.Fatalf("retry sent %d, %v", n, err)
	}
	if count(t, pool, "status = 'SENT' AND payload IS NULL") != 1 {
		t.Fatal("a sent message keeps its content")
	}

	if err := postgres.InTx(ctx, pool, func(tx pgx.Tx) error { return o.Put(ctx, tx, "", msg) }); err != nil {
		t.Fatal(err)
	}
	s.failures = 10
	for i := range 3 {
		clock.Set(pgtest.Now.Add(time.Duration(i+2) * time.Hour))
		_, _ = d.SendDue(ctx)
	}
	if count(t, pool, "status = 'FAILED' AND payload IS NULL AND attempts = 3") != 1 {
		t.Fatal("the message was not given up after three attempts")
	}

	clock.Set(pgtest.Now.Add(31 * 24 * time.Hour))
	if n, err := d.Purge(ctx); err != nil || n != 2 || count(t, pool, "true") != 0 {
		t.Fatalf("purged %d, %v", n, err)
	}
}

// slowSender counts deliveries per body and takes its time, so concurrent
// dispatchers overlap.
type slowSender struct {
	mu    sync.Mutex
	count map[string]int
}

func (s *slowSender) Send(_ context.Context, m notifications.Message) error {
	time.Sleep(5 * time.Millisecond)
	s.mu.Lock()
	defer s.mu.Unlock()
	s.count[m.Body]++
	return nil
}

// T06: dispatchers running at once never send one message twice.
func TestDispatchersInParallelSendEachMessageOnce(t *testing.T) {
	pool, o, clock := emptyOutbox(t)
	ctx := context.Background()
	const n = 30
	for i := range n {
		m := msg
		m.Body = string(rune('A' + i))
		if err := postgres.InTx(ctx, pool, func(tx pgx.Tx) error { return o.Put(ctx, tx, "", m) }); err != nil {
			t.Fatal(err)
		}
	}
	s := &slowSender{count: map[string]int{}}
	var wg sync.WaitGroup
	for range 4 {
		d := dispatcher(t, pool, s, clock)
		wg.Add(1)
		go func() {
			defer wg.Done()
			for {
				if sent, err := d.SendDue(ctx); err != nil || sent == 0 {
					return
				}
			}
		}()
	}
	wg.Wait()
	if len(s.count) != n {
		t.Fatalf("delivered %d distinct messages, want %d", len(s.count), n)
	}
	for body, c := range s.count {
		if c != 1 {
			t.Fatalf("message %q sent %d times", body, c)
		}
	}
}

// crashSender delivers, then the process "dies" before the result is saved.
type crashSender struct {
	cancel context.CancelFunc
	sent   int
}

func (c *crashSender) Send(context.Context, notifications.Message) error {
	c.sent++
	if c.cancel != nil {
		c.cancel()
		c.cancel = nil
	}
	return nil
}

// T06: a crash after delivery but before the result is saved sends the
// message again (at least once) and adds no new message.
func TestDispatcherDeliversAtLeastOnce(t *testing.T) {
	pool, o, clock := emptyOutbox(t)
	ctx := context.Background()
	if err := postgres.InTx(ctx, pool, func(tx pgx.Tx) error { return o.Put(ctx, tx, "remind:once", msg) }); err != nil {
		t.Fatal(err)
	}
	crashCtx, cancel := context.WithCancel(ctx)
	s := &crashSender{cancel: cancel}
	d := dispatcher(t, pool, s, clock)
	if _, err := d.SendDue(crashCtx); err == nil {
		t.Fatal("the round survived the crash")
	}
	if count(t, pool, "status = 'PENDING'") != 1 {
		t.Fatal("the unconfirmed message is no longer pending")
	}
	if n, err := d.SendDue(ctx); err != nil || n != 1 || s.sent != 2 || count(t, pool, "true") != 1 {
		t.Fatalf("after restart: sent %d (%d deliveries), %v, rows %d", n, s.sent, err, count(t, pool, "true"))
	}
}
