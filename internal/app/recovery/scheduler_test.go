package recovery

import (
	"context"
	"errors"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"strconv"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/metamin44/hookflow/internal/platform/observability"
)

type fakeRunner struct {
	calls atomic.Int64
	run   func(context.Context) (Report, error)
}

func (r *fakeRunner) Run(ctx context.Context) (Report, error) {
	r.calls.Add(1)
	if r.run != nil {
		return r.run(ctx)
	}
	return Report{}, nil
}

func TestSchedulerRunsImmediatelyAndStops(t *testing.T) {
	runner := &fakeRunner{}
	scheduler, err := NewScheduler(runner, time.Hour, slog.New(slog.NewTextHandler(io.Discard, nil)))
	if err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan error, 1)
	go func() { done <- scheduler.Run(ctx) }()
	deadline := time.After(time.Second)
	for runner.calls.Load() == 0 {
		select {
		case <-deadline:
			t.Fatal("scheduler did not run immediately")
		default:
			time.Sleep(time.Millisecond)
		}
	}
	cancel()
	if err := <-done; err != nil {
		t.Fatalf("Run() error: %v", err)
	}
}

func TestSchedulerContinuesAfterFailure(t *testing.T) {
	var runner *fakeRunner
	runner = &fakeRunner{run: func(context.Context) (Report, error) {
		if runner.calls.Load() == 1 {
			return Report{}, errors.New("temporary database failure")
		}
		return Report{}, nil
	}}
	scheduler, err := NewScheduler(runner, 5*time.Millisecond, slog.New(slog.NewTextHandler(io.Discard, nil)))
	if err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithTimeout(context.Background(), 100*time.Millisecond)
	defer cancel()
	if err := scheduler.Run(ctx); err != nil {
		t.Fatal(err)
	}
	if runner.calls.Load() < 2 {
		t.Fatal("scheduler stopped after a recoverable error")
	}
}

func TestSchedulerRejectsInvalidOptions(t *testing.T) {
	if _, err := NewScheduler(nil, time.Second, nil); err == nil {
		t.Fatal("nil runner accepted")
	}
	if _, err := NewScheduler(&fakeRunner{}, 0, nil); err == nil {
		t.Fatal("zero cadence accepted")
	}
}

func TestSchedulerMetricsSuccessErrorAndCancellation(t *testing.T) {
	var seq atomic.Int32
	runner := &fakeRunner{run: func(context.Context) (Report, error) {
		if seq.Add(1) == 1 {
			return Report{
				Expire:   PassReport{Pass: "expire", Selected: 3, Applied: 2, Deferred: 1, Ineligible: 0, OldestCandidateAge: 15 * time.Second},
				Repair:   PassReport{Pass: "repair", Selected: 4, Applied: 4},
				ReArm:    PassReport{Pass: "rearm", Selected: 2, Applied: 1, Ineligible: 1},
				Stale:    PassReport{Pass: "stale", Selected: 5, Applied: 3, Deferred: 2, OldestCandidateAge: 45 * time.Second},
				Duration: 250 * time.Millisecond,
			}, nil
		}
		return Report{}, errors.New("db lock timeout")
	}}

	scheduler, err := NewScheduler(runner, 5*time.Millisecond, slog.New(slog.NewTextHandler(io.Discard, nil)))
	if err != nil {
		t.Fatal(err)
	}
	metrics := observability.New()
	scheduler.SetMetrics(metrics)

	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan error, 1)
	go func() { done <- scheduler.Run(ctx) }()

	deadline := time.After(2 * time.Second)
	for seq.Load() < 2 {
		select {
		case <-deadline:
			cancel()
			t.Fatal("scheduler did not complete both success and error runs")
		default:
			time.Sleep(2 * time.Millisecond)
		}
	}
	cancel()
	if err := <-done; err != nil {
		t.Fatalf("Run() error = %v", err)
	}

	if got := metrics.Get(metricRecoveryErrorsTotal); got < 1 {
		t.Fatalf("hookflow_recovery_errors_total = %d, want >= 1", got)
	}

	rec := httptest.NewRecorder()
	metrics.Handler().ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/metrics", nil))
	body := rec.Body.String()
	for _, want := range []string{
		`# HELP hookflow_recovery_runs_total`,
		`hookflow_recovery_runs_total{outcome="success"} 1`,
		`hookflow_recovery_runs_total{outcome="error"}`,
		`hookflow_recovery_pass_items_total{pass="expire",result="applied"} 2`,
		`hookflow_recovery_pass_items_total{pass="stale",result="deferred"} 2`,
		`hookflow_recovery_oldest_candidate_age_seconds{pass="stale"} 45`,
		`# TYPE hookflow_recovery_run_duration_seconds histogram`,
		`# TYPE hookflow_recovery_last_success_timestamp_seconds gauge`,
	} {
		if !strings.Contains(body, want) {
			t.Fatalf("recovery metrics missing %q:\n%s", want, body)
		}
	}

	// Context cancellation on Runner error must NOT increment error counter.
	errBefore := metrics.Get(metricRecoveryErrorsTotal)
	cancelCtx, cancelNow := context.WithCancel(context.Background())
	cancelNow()
	canceledRunner := &fakeRunner{run: func(context.Context) (Report, error) { return Report{}, context.Canceled }}
	s2, _ := NewScheduler(canceledRunner, time.Hour, nil)
	s2.SetMetrics(metrics)
	if err := s2.Run(cancelCtx); err != nil {
		t.Fatal(err)
	}
	if got := metrics.Get(metricRecoveryErrorsTotal); got != errBefore {
		t.Fatalf("cancellation mutated errors counter: %d -> %d", errBefore, got)
	}
}

func TestSchedulerMetricsRecordsPartialCommittedPassesOnFailureAndCancellation(t *testing.T) {
	t0 := time.Date(2026, 12, 1, 12, 0, 0, 0, time.UTC)
	var current atomic.Int64
	current.Store(t0.Unix())

	metrics := observability.New()
	nowFn := func() time.Time { return time.Unix(current.Load(), 0).UTC() }

	ctx, cancel := context.WithCancel(context.Background())
	var runSeq atomic.Int32
	runner := &fakeRunner{run: func(context.Context) (Report, error) {
		switch runSeq.Add(1) {
		case 1:
			// Initial success seeds non-zero stale oldest candidate age and t0 timestamp.
			return Report{
				Expire:   PassReport{Pass: "expire", Selected: 1, Applied: 1, OldestCandidateAge: 10 * time.Second},
				Repair:   PassReport{Pass: "repair"},
				ReArm:    PassReport{Pass: "re-arm"},
				Stale:    PassReport{Pass: "stale", Selected: 2, Applied: 2, OldestCandidateAge: 45 * time.Second},
				Duration: 100 * time.Millisecond,
			}, nil
		case 2:
			// Advance clock to prove last_success_timestamp_seconds stays at t0;
			// Expire commits 3 rows before Repair fails.
			current.Store(t0.Add(2 * time.Minute).Unix())
			return Report{
				Expire: PassReport{Pass: "expire", Selected: 4, Applied: 3, Deferred: 1, OldestCandidateAge: 12 * time.Second},
				Repair: PassReport{Pass: "repair", Selected: 1},
			}, errors.New("repair pass db error")
		default:
			// Cancellation mid-invocation after Expire committed 2 more rows.
			current.Store(t0.Add(4 * time.Minute).Unix())
			cancel()
			return Report{
				Expire: PassReport{Pass: "expire", Selected: 2, Applied: 2, OldestCandidateAge: 20 * time.Second},
			}, context.Canceled
		}
	}}

	scheduler, err := NewScheduler(runner, 5*time.Millisecond, slog.New(slog.NewTextHandler(io.Discard, nil)))
	if err != nil {
		t.Fatal(err)
	}
	scheduler.now = nowFn
	scheduler.SetMetrics(metrics)
	if err := scheduler.Run(ctx); err != nil {
		t.Fatal(err)
	}

	rec := httptest.NewRecorder()
	metrics.Handler().ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/metrics", nil))
	body := rec.Body.String()

	for _, want := range []string{
		`hookflow_recovery_runs_total{outcome="success"} 1`,
		`hookflow_recovery_runs_total{outcome="error"} 1`,
		`hookflow_recovery_errors_total 1`,
		`hookflow_recovery_pass_items_total{pass="expire",result="applied"} 6`,
		`hookflow_recovery_pass_items_total{pass="expire",result="selected"} 7`,
		`hookflow_recovery_pass_items_total{pass="repair",result="selected"} 1`,
		`hookflow_recovery_oldest_candidate_age_seconds{pass="expire"} 20`,
		`hookflow_recovery_oldest_candidate_age_seconds{pass="stale"} 45`,
	} {
		if !strings.Contains(body, want) {
			t.Fatalf("partial-pass metrics missing %q:\n%s", want, body)
		}
	}
	wantLastSuccess := "hookflow_recovery_last_success_timestamp_seconds " + strconv.FormatFloat(float64(t0.Unix()), 'g', -1, 64)
	if !strings.Contains(body, wantLastSuccess) {
		t.Fatalf("expected last_success_timestamp_seconds to stay %q:\n%s", wantLastSuccess, body)
	}
}
