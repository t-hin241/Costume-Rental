// Package jobs runs the background jobs of cmd/server. Each pass first takes
// a lock named after the job that every instance shares, so with several
// instances only one does the work and the others skip that pass (decision
// D56). The jobs stay idempotent: the lock saves work, it does not make them
// correct.
package jobs

import (
	"context"
	"log/slog"
	"time"

	"webee_rentor/internal/platform/metrics"
)

// Locks hands out one lock per job name across every instance.
type Locks interface {
	// TryLock takes the lock without waiting. ok is false when another
	// instance holds it. release must be called once the pass is done.
	TryLock(ctx context.Context, name string) (release func(), ok bool, err error)
}

// Recorder receives the outcome of each pass (metrics.Registry).
type Recorder interface {
	JobRun(name, outcome string, at time.Time, took time.Duration)
}

// Outcomes reported to the Recorder.
const (
	OutcomeOK      = metrics.JobOK
	OutcomeFailed  = metrics.JobFailed
	OutcomeSkipped = metrics.JobSkipped
)

// Job is one periodic task.
type Job struct {
	Name    string
	Every   time.Duration
	AtStart bool // also run one pass when the loop starts
	Pass    func(ctx context.Context) error
}

// Runner runs jobs under their lock and reports each pass.
type Runner struct {
	locks    Locks
	recorder Recorder
	now      func() time.Time
}

// New returns a runner. locks and recorder may be nil (no lock, no record):
// tests and single-instance tools only.
func New(locks Locks, recorder Recorder) *Runner {
	return &Runner{locks: locks, recorder: recorder, now: time.Now}
}

// Run repeats the job every j.Every until ctx ends.
func (r *Runner) Run(ctx context.Context, j Job) {
	if j.AtStart {
		r.Once(ctx, j)
	}
	t := time.NewTicker(j.Every)
	defer t.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-t.C:
			r.Once(ctx, j)
		}
	}
}

// Once runs one pass if this instance gets the job's lock and reports the
// outcome. A lock that cannot be checked (the lock connection is down) does
// not stop the job: the pass runs anyway, which is safe because every job is
// idempotent, and an outage of the jobs would be worse than duplicate work.
func (r *Runner) Once(ctx context.Context, j Job) string {
	if r.locks != nil {
		release, ok, err := r.locks.TryLock(ctx, j.Name)
		switch {
		case err != nil:
			if ctx.Err() != nil {
				return OutcomeSkipped
			}
			slog.WarnContext(ctx, "job lock unavailable; running without it", "job", j.Name, "error", err)
		case !ok:
			r.record(j.Name, OutcomeSkipped, r.now(), 0)
			return OutcomeSkipped
		default:
			defer release()
		}
	}
	start := r.now()
	err := j.Pass(ctx)
	took := r.now().Sub(start)
	if err != nil {
		if ctx.Err() == nil { // not a pass cut short by shutdown
			slog.ErrorContext(ctx, "job failed", "job", j.Name, "error", err)
		}
		r.record(j.Name, OutcomeFailed, start, took)
		return OutcomeFailed
	}
	r.record(j.Name, OutcomeOK, start, took)
	return OutcomeOK
}

func (r *Runner) record(name, outcome string, at time.Time, took time.Duration) {
	if r.recorder != nil {
		r.recorder.JobRun(name, outcome, at, took)
	}
}
