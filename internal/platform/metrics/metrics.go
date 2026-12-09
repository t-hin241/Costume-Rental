// Package metrics counts what operators watch: request errors and latency by
// route, error codes, background job runs, and figures read from the database
// when scraped (pool, payments that need a look, emails not sent). It serves
// them in the Prometheus text format on an internal listener only (decision
// D56). Labels are route patterns, error codes and job names: never personal
// data or configuration.
package metrics

import (
	"context"
	"fmt"
	"log/slog"
	"net/http"
	"slices"
	"sort"
	"strconv"
	"strings"
	"sync"
	"time"
)

// Buckets of the request duration histogram, in seconds.
var durationBuckets = []float64{0.025, 0.05, 0.1, 0.25, 0.5, 1, 2.5, 5, 10}

// Sample is one value read when scraped. Labels are name/value pairs.
type Sample struct {
	Name   string
	Help   string
	Labels []string
	Value  float64
}

// Collector reads gauges at scrape time, for example from the database.
type Collector struct {
	Name    string
	Collect func(ctx context.Context) ([]Sample, error)
}

// Registry holds the counters of one process. It is safe for concurrent use.
type Registry struct {
	mu         sync.Mutex
	started    time.Time
	requests   map[[2]string]uint64 // route, status class
	durations  map[string]*histogram
	errors     map[string]uint64
	jobs       map[string]*jobStats
	collectors []Collector
}

type histogram struct {
	counts []uint64 // per bucket, not cumulative; the last is +Inf
	sum    float64
	count  uint64
}

type jobStats struct {
	runs        map[string]uint64 // by outcome
	lastSuccess time.Time
	lastFailure time.Time
	lastTook    time.Duration
}

// Job outcomes.
const (
	JobOK      = "ok"
	JobFailed  = "error"
	JobSkipped = "skipped" // another instance held the job's lock
)

// New returns an empty registry.
func New() *Registry {
	return &Registry{
		started: time.Now(), requests: map[[2]string]uint64{}, durations: map[string]*histogram{},
		errors: map[string]uint64{}, jobs: map[string]*jobStats{},
	}
}

// Register adds a collector read on every scrape.
func (r *Registry) Register(c Collector) {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.collectors = append(r.collectors, c)
}

// ObserveRequest counts one answered request. route is the matched pattern
// ("GET /api/v1/items/{id}"), never the raw path, so IDs stay out.
func (r *Registry) ObserveRequest(route string, status int, took time.Duration) {
	if route == "" {
		route = "unmatched" // refused before routing (cross-origin, preflight)
	}
	if status == 0 {
		status = http.StatusOK // the handler wrote nothing: net/http sends 200
	}
	class := strconv.Itoa(status/100) + "xx"
	r.mu.Lock()
	defer r.mu.Unlock()
	r.requests[[2]string{route, class}]++
	h := r.durations[route]
	if h == nil {
		h = &histogram{counts: make([]uint64, len(durationBuckets)+1)}
		r.durations[route] = h
	}
	s := took.Seconds()
	i, _ := slices.BinarySearch(durationBuckets, s)
	h.counts[i]++
	h.sum += s
	h.count++
}

// CountError counts one error answer by its stable code.
func (r *Registry) CountError(code string) {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.errors[code]++
}

// JobRun records one pass of a background job.
func (r *Registry) JobRun(name, outcome string, at time.Time, took time.Duration) {
	r.mu.Lock()
	defer r.mu.Unlock()
	j := r.jobs[name]
	if j == nil {
		j = &jobStats{runs: map[string]uint64{}}
		r.jobs[name] = j
	}
	j.runs[outcome]++
	switch outcome {
	case JobOK:
		j.lastSuccess, j.lastTook = at, took
	case JobFailed:
		j.lastFailure, j.lastTook = at, took
	}
}

// Handler serves the metrics. Mount it on an internal listener only.
func (r *Registry) Handler() http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, req *http.Request) {
		if req.Method != http.MethodGet && req.Method != http.MethodHead {
			w.Header().Set("Allow", "GET, HEAD")
			http.Error(w, "method not allowed", http.StatusMethodNotAllowed)
			return
		}
		ctx, cancel := context.WithTimeout(req.Context(), 5*time.Second)
		defer cancel()
		w.Header().Set("Content-Type", "text/plain; version=0.0.4; charset=utf-8")
		w.Header().Set("Cache-Control", "no-store")
		_, _ = w.Write([]byte(r.Render(ctx))) // nothing useful to do on a write error
	})
}

// Render writes every metric in the Prometheus text format.
func (r *Registry) Render(ctx context.Context) string {
	r.mu.Lock()
	collectors := slices.Clone(r.collectors)
	r.mu.Unlock()
	// Collectors run outside the lock: they may query the database.
	var gauges []Sample
	for _, c := range collectors {
		samples, err := c.Collect(ctx)
		ok := 1.0
		if err != nil {
			slog.WarnContext(ctx, "metrics collector failed", "collector", c.Name, "error", err)
			ok = 0
		} else {
			gauges = append(gauges, samples...)
		}
		gauges = append(gauges, Sample{Name: "metrics_collector_up", Help: "1 if the collector could read its figures on this scrape.",
			Labels: []string{"collector", c.Name}, Value: ok})
	}

	var b strings.Builder
	r.mu.Lock()
	writeHeader(&b, "process_start_time_seconds", "gauge", "When this process started (Unix time).")
	fmt.Fprintf(&b, "process_start_time_seconds %d\n", r.started.Unix())

	writeHeader(&b, "http_requests_total", "counter", "Answered requests by route pattern and status class.")
	for _, k := range sortedKeys(r.requests, func(a, b [2]string) bool { return a[0] < b[0] || a[0] == b[0] && a[1] < b[1] }) {
		fmt.Fprintf(&b, "http_requests_total{route=%s,status=%s} %d\n", quote(k[0]), quote(k[1]), r.requests[k])
	}
	writeHeader(&b, "http_request_duration_seconds", "histogram", "Request duration by route pattern.")
	for _, route := range sortedKeys(r.durations, func(a, b string) bool { return a < b }) {
		h := r.durations[route]
		var cum uint64
		for i, le := range durationBuckets {
			cum += h.counts[i]
			fmt.Fprintf(&b, "http_request_duration_seconds_bucket{route=%s,le=%s} %d\n", quote(route), quote(formatFloat(le)), cum)
		}
		fmt.Fprintf(&b, "http_request_duration_seconds_bucket{route=%s,le=\"+Inf\"} %d\n", quote(route), h.count)
		fmt.Fprintf(&b, "http_request_duration_seconds_sum{route=%s} %s\n", quote(route), formatFloat(h.sum))
		fmt.Fprintf(&b, "http_request_duration_seconds_count{route=%s} %d\n", quote(route), h.count)
	}
	writeHeader(&b, "api_errors_total", "counter", "Error answers by stable error code.")
	for _, code := range sortedKeys(r.errors, func(a, b string) bool { return a < b }) {
		fmt.Fprintf(&b, "api_errors_total{code=%s} %d\n", quote(code), r.errors[code])
	}

	names := sortedKeys(r.jobs, func(a, b string) bool { return a < b })
	writeHeader(&b, "job_runs_total", "counter", "Background job passes by outcome; skipped means another instance ran it.")
	for _, name := range names {
		j := r.jobs[name]
		for _, outcome := range sortedKeys(j.runs, func(a, b string) bool { return a < b }) {
			fmt.Fprintf(&b, "job_runs_total{job=%s,outcome=%s} %d\n", quote(name), quote(outcome), j.runs[outcome])
		}
	}
	writeHeader(&b, "job_last_success_timestamp_seconds", "gauge", "When the job last finished a pass without error on this instance (Unix time).")
	for _, name := range names {
		if t := r.jobs[name].lastSuccess; !t.IsZero() {
			fmt.Fprintf(&b, "job_last_success_timestamp_seconds{job=%s} %d\n", quote(name), t.Unix())
		}
	}
	writeHeader(&b, "job_last_failure_timestamp_seconds", "gauge", "When a pass of the job last failed on this instance (Unix time).")
	for _, name := range names {
		if t := r.jobs[name].lastFailure; !t.IsZero() {
			fmt.Fprintf(&b, "job_last_failure_timestamp_seconds{job=%s} %d\n", quote(name), t.Unix())
		}
	}
	writeHeader(&b, "job_last_duration_seconds", "gauge", "How long the last pass that did work took.")
	for _, name := range names {
		if j := r.jobs[name]; !j.lastSuccess.IsZero() || !j.lastFailure.IsZero() {
			fmt.Fprintf(&b, "job_last_duration_seconds{job=%s} %s\n", quote(name), formatFloat(j.lastTook.Seconds()))
		}
	}
	r.mu.Unlock()

	sort.SliceStable(gauges, func(i, j int) bool { return gauges[i].Name < gauges[j].Name })
	for i, s := range gauges {
		if i == 0 || gauges[i-1].Name != s.Name {
			writeHeader(&b, s.Name, "gauge", s.Help)
		}
		b.WriteString(s.Name)
		if len(s.Labels) > 0 {
			b.WriteByte('{')
			for k := 0; k+1 < len(s.Labels); k += 2 {
				if k > 0 {
					b.WriteByte(',')
				}
				b.WriteString(s.Labels[k] + "=" + quote(s.Labels[k+1]))
			}
			b.WriteByte('}')
		}
		b.WriteString(" " + formatFloat(s.Value) + "\n")
	}
	return b.String()
}

func writeHeader(b *strings.Builder, name, kind, help string) {
	fmt.Fprintf(b, "# HELP %s %s\n# TYPE %s %s\n", name, help, name, kind)
}

// quote escapes a label value as the text format requires.
func quote(v string) string {
	v = strings.NewReplacer(`\`, `\\`, `"`, `\"`, "\n", `\n`).Replace(v)
	return `"` + v + `"`
}

func formatFloat(v float64) string { return strconv.FormatFloat(v, 'g', -1, 64) }

func sortedKeys[K comparable, V any](m map[K]V, less func(a, b K) bool) []K {
	keys := make([]K, 0, len(m))
	for k := range m {
		keys = append(keys, k)
	}
	sort.Slice(keys, func(i, j int) bool { return less(keys[i], keys[j]) })
	return keys
}
