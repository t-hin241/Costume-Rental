package metrics

import (
	"context"
	"errors"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"
)

func TestRenderCountsRequestsByRoutePatternAndStatusClass(t *testing.T) {
	r := New()
	r.ObserveRequest("GET /api/v1/items/{id}", 200, 30*time.Millisecond)
	r.ObserveRequest("GET /api/v1/items/{id}", 404, 2*time.Second)
	r.ObserveRequest("POST /api/v1/bookings", 500, 20*time.Second)
	r.ObserveRequest("", 0, time.Millisecond)
	r.CountError("inventory.insufficient")
	r.CountError("inventory.insufficient")
	out := r.Render(context.Background())
	for _, want := range []string{
		`http_requests_total{route="GET /api/v1/items/{id}",status="2xx"} 1`,
		`http_requests_total{route="GET /api/v1/items/{id}",status="4xx"} 1`,
		`http_requests_total{route="POST /api/v1/bookings",status="5xx"} 1`,
		// Refused before routing; a handler that wrote nothing answered 200.
		`http_requests_total{route="unmatched",status="2xx"} 1`,
		// 30 ms falls in the 0.05 bucket, 2 s in 2.5; buckets are cumulative.
		`http_request_duration_seconds_bucket{route="GET /api/v1/items/{id}",le="0.025"} 0`,
		`http_request_duration_seconds_bucket{route="GET /api/v1/items/{id}",le="0.05"} 1`,
		`http_request_duration_seconds_bucket{route="GET /api/v1/items/{id}",le="2.5"} 2`,
		`http_request_duration_seconds_bucket{route="GET /api/v1/items/{id}",le="+Inf"} 2`,
		`http_request_duration_seconds_count{route="GET /api/v1/items/{id}"} 2`,
		// Slower than every bucket: only +Inf.
		`http_request_duration_seconds_bucket{route="POST /api/v1/bookings",le="10"} 0`,
		`http_request_duration_seconds_bucket{route="POST /api/v1/bookings",le="+Inf"} 1`,
		`api_errors_total{code="inventory.insufficient"} 2`,
		"# TYPE http_request_duration_seconds histogram",
	} {
		if !strings.Contains(out, want+"\n") && !strings.Contains(out, want) {
			t.Errorf("missing %q in\n%s", want, out)
		}
	}
}

func TestRenderReportsJobOutcomesAndLastSuccess(t *testing.T) {
	r := New()
	at := time.Unix(1_800_000_000, 0)
	r.JobRun("expire_holds", JobOK, at, 1500*time.Millisecond)
	r.JobRun("expire_holds", JobSkipped, at.Add(time.Minute), 0)
	r.JobRun("purge_support", JobFailed, at, time.Second)
	out := r.Render(context.Background())
	for _, want := range []string{
		`job_runs_total{job="expire_holds",outcome="ok"} 1`,
		`job_runs_total{job="expire_holds",outcome="skipped"} 1`,
		`job_runs_total{job="purge_support",outcome="error"} 1`,
		`job_last_success_timestamp_seconds{job="expire_holds"} 1800000000`,
		`job_last_failure_timestamp_seconds{job="purge_support"} 1800000000`,
		`job_last_duration_seconds{job="expire_holds"} 1.5`,
	} {
		if !strings.Contains(out, want) {
			t.Errorf("missing %q in\n%s", want, out)
		}
	}
	// A job that never succeeded has no success time (alerts treat it as stale).
	if strings.Contains(out, `job_last_success_timestamp_seconds{job="purge_support"}`) {
		t.Errorf("purge_support never succeeded:\n%s", out)
	}
}

func TestCollectorsAreReadOnScrapeAndAFailureIsReported(t *testing.T) {
	r := New()
	calls := 0
	r.Register(Collector{Name: "payments", Collect: func(context.Context) ([]Sample, error) {
		calls++
		return []Sample{
			{Name: "refunds_failed", Help: "Refunds that failed.", Value: 2},
			{Name: "payments_needing_review", Help: "Flagged.", Labels: []string{"kind", `a"b\c`}, Value: 1},
		}, nil
	}})
	r.Register(Collector{Name: "email_outbox", Collect: func(context.Context) ([]Sample, error) {
		return nil, errors.New("database down")
	}})
	out := r.Render(context.Background())
	for _, want := range []string{
		"refunds_failed 2\n",
		`payments_needing_review{kind="a\"b\\c"} 1`,
		`metrics_collector_up{collector="payments"} 1`,
		`metrics_collector_up{collector="email_outbox"} 0`,
	} {
		if !strings.Contains(out, want) {
			t.Errorf("missing %q in\n%s", want, out)
		}
	}
	if strings.Count(out, "# TYPE metrics_collector_up gauge") != 1 {
		t.Errorf("one header per metric name:\n%s", out)
	}
	r.Render(context.Background())
	if calls != 2 {
		t.Errorf("collector read %d times, want once per scrape", calls)
	}
}

func TestHandlerServesTextFormatToGetOnly(t *testing.T) {
	r := New()
	h := r.Handler()
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/metrics", nil))
	if rec.Code != http.StatusOK || !strings.HasPrefix(rec.Header().Get("Content-Type"), "text/plain; version=0.0.4") {
		t.Fatalf("GET = %d %q", rec.Code, rec.Header().Get("Content-Type"))
	}
	if !strings.Contains(rec.Body.String(), "process_start_time_seconds ") {
		t.Errorf("body:\n%s", rec.Body.String())
	}
	rec = httptest.NewRecorder()
	h.ServeHTTP(rec, httptest.NewRequest(http.MethodPost, "/metrics", nil))
	if rec.Code != http.StatusMethodNotAllowed {
		t.Errorf("POST = %d, want 405", rec.Code)
	}
}
