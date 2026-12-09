package jobs_test

import (
	"context"
	"errors"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"webee_rentor/internal/platform/jobs"
	"webee_rentor/internal/platform/postgres"
	"webee_rentor/internal/platform/postgres/pgtest"
)

func TestMain(m *testing.M) { pgtest.Main(m, nil) }

type fakeLocks struct {
	ok       bool
	err      error
	released int
}

func (f *fakeLocks) TryLock(context.Context, string) (func(), bool, error) {
	if f.err != nil || !f.ok {
		return nil, false, f.err
	}
	return func() { f.released++ }, true, nil
}

type outcomes struct {
	mu  sync.Mutex
	got []string
}

func (o *outcomes) JobRun(name, outcome string, _ time.Time, _ time.Duration) {
	o.mu.Lock()
	defer o.mu.Unlock()
	o.got = append(o.got, name+":"+outcome)
}

func TestOnceRunsUnderTheLockAndReleasesIt(t *testing.T) {
	locks, rec := &fakeLocks{ok: true}, &outcomes{}
	r := jobs.New(locks, rec)
	ran := 0
	j := jobs.Job{Name: "expire_holds", Pass: func(context.Context) error { ran++; return nil }}
	if got := r.Once(context.Background(), j); got != jobs.OutcomeOK || ran != 1 || locks.released != 1 {
		t.Fatalf("outcome %s, ran %d, released %d", got, ran, locks.released)
	}
	j.Pass = func(context.Context) error { return errors.New("boom") }
	if got := r.Once(context.Background(), j); got != jobs.OutcomeFailed || locks.released != 2 {
		t.Fatalf("failed pass: outcome %s, released %d", got, locks.released)
	}
	if want := []string{"expire_holds:ok", "expire_holds:error"}; len(rec.got) != 2 || rec.got[0] != want[0] || rec.got[1] != want[1] {
		t.Errorf("recorded %v, want %v", rec.got, want)
	}
}

func TestOnceSkipsWhenAnotherInstanceHoldsTheLock(t *testing.T) {
	rec := &outcomes{}
	r := jobs.New(&fakeLocks{ok: false}, rec)
	j := jobs.Job{Name: "purge_support", Pass: func(context.Context) error { t.Error("ran without the lock"); return nil }}
	if got := r.Once(context.Background(), j); got != jobs.OutcomeSkipped {
		t.Fatalf("outcome %s", got)
	}
	if len(rec.got) != 1 || rec.got[0] != "purge_support:skipped" {
		t.Errorf("recorded %v", rec.got)
	}
}

// A broken lock connection must not stop hold expiry: the pass runs anyway
// (the jobs are idempotent).
func TestOnceRunsAnywayWhenTheLockCannotBeChecked(t *testing.T) {
	r := jobs.New(&fakeLocks{err: errors.New("connection refused")}, nil)
	ran := false
	j := jobs.Job{Name: "expire_holds", Pass: func(context.Context) error { ran = true; return nil }}
	if got := r.Once(context.Background(), j); got != jobs.OutcomeOK || !ran {
		t.Fatalf("outcome %s, ran %v", got, ran)
	}
}

// Two instances (each its own lock connection and runner) start the same pass
// together: exactly one does the work, the other skips without error. Once the
// first finishes, the next pass can go to either.
func TestOnlyOneInstanceRunsAPass(t *testing.T) {
	url := pgtest.URL(t)
	newInstance := func() (*jobs.Runner, *outcomes) {
		locks, err := postgres.NewJobLocks(postgres.Config{DSN: url, ConnectTimeout: 5 * time.Second})
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(locks.Close)
		rec := &outcomes{}
		return jobs.New(locks, rec), rec
	}
	a, recA := newInstance()
	b, recB := newInstance()

	for round := range 3 {
		var working atomic.Int32
		started, finish := make(chan struct{}), make(chan struct{})
		j := jobs.Job{Name: "expire_holds", Pass: func(context.Context) error {
			if working.Add(1) == 1 {
				close(started)
			}
			<-finish
			return nil
		}}
		results := make(chan string, 2)
		go func() { results <- a.Once(context.Background(), j) }()
		<-started // one instance holds the lock and is working
		go func() { results <- b.Once(context.Background(), j) }()
		second := <-results // the other skips while the first still works
		close(finish)
		first := <-results
		if first != jobs.OutcomeOK || second != jobs.OutcomeSkipped || working.Load() != 1 {
			t.Fatalf("round %d: outcomes %s/%s, %d passes worked", round, first, second, working.Load())
		}
	}
	if len(recA.got) != 3 || len(recB.got) != 3 {
		t.Errorf("recorded %v and %v", recA.got, recB.got)
	}

	// Different jobs do not block each other.
	ran := false
	holding, hold, done := make(chan struct{}), make(chan struct{}), make(chan struct{})
	go func() {
		defer close(done)
		a.Once(context.Background(), jobs.Job{Name: "purge_support", Pass: func(context.Context) error { close(holding); <-hold; return nil }})
	}()
	<-holding
	if got := b.Once(context.Background(), jobs.Job{Name: "send_reminders", Pass: func(context.Context) error { ran = true; return nil }}); got != jobs.OutcomeOK || !ran {
		t.Errorf("another job: %s", got)
	}
	close(hold)
	<-done
}

// Closing an instance's connection (a crash) frees its locks for the others.
func TestALostConnectionFreesTheLock(t *testing.T) {
	url := pgtest.URL(t)
	cfg := postgres.Config{DSN: url, ConnectTimeout: 5 * time.Second}
	a, err := postgres.NewJobLocks(cfg)
	if err != nil {
		t.Fatal(err)
	}
	b, err := postgres.NewJobLocks(cfg)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(b.Close)
	ctx := context.Background()
	if _, ok, err := a.TryLock(ctx, "recognize_revenue"); err != nil || !ok {
		t.Fatalf("first lock: %v %v", ok, err)
	}
	if _, ok, err := b.TryLock(ctx, "recognize_revenue"); err != nil || ok {
		t.Fatalf("second instance got a held lock: %v %v", ok, err)
	}
	a.Close()
	release, ok, err := b.TryLock(ctx, "recognize_revenue")
	if err != nil || !ok {
		t.Fatalf("after the holder closed: %v %v", ok, err)
	}
	release()
	// A released lock can be taken again, by anyone.
	if release, ok, err := a.TryLock(ctx, "recognize_revenue"); err != nil || !ok {
		t.Fatalf("reconnect and lock: %v %v", ok, err)
	} else {
		release()
	}
	a.Close()
}
