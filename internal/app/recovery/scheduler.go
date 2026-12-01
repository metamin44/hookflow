package recovery

import (
	"context"
	"errors"
	"log/slog"
	"time"

	"github.com/metamin44/hookflow/internal/platform/observability"
)

const (
	metricRecoveryRunsTotal              = "hookflow_recovery_runs_total"
	metricRecoveryErrorsTotal            = "hookflow_recovery_errors_total"
	metricRecoveryRunDurationSeconds     = "hookflow_recovery_run_duration_seconds"
	metricRecoveryLastSuccessTimestamp   = "hookflow_recovery_last_success_timestamp_seconds"
	metricRecoveryPassItemsTotal         = "hookflow_recovery_pass_items_total"
	metricRecoveryOldestCandidateAgeSecs = "hookflow_recovery_oldest_candidate_age_seconds"
)

// Runner is one bounded Recovery invocation.
type Runner interface {
	Run(context.Context) (Report, error)
}

// Scheduler runs fixed-delay Recovery invocations. A single goroutine means
// invocations never overlap; the next cadence starts after the prior run ends.
type Scheduler struct {
	runner  Runner
	cadence time.Duration
	logger  *slog.Logger
	metrics *observability.Metrics
	now     func() time.Time
}

// NewScheduler validates the cadence and runner.
func NewScheduler(runner Runner, cadence time.Duration, logger *slog.Logger) (*Scheduler, error) {
	if runner == nil {
		return nil, errors.New("recovery runner is required")
	}
	if cadence <= 0 {
		return nil, errors.New("recovery cadence must be positive")
	}
	if logger == nil {
		logger = slog.Default()
	}
	return &Scheduler{runner: runner, cadence: cadence, logger: logger, now: time.Now}, nil
}

// SetMetrics attaches a low-cardinality observability registry to the scheduler.
func (s *Scheduler) SetMetrics(metrics *observability.Metrics) {
	if s == nil {
		return
	}
	s.metrics = metrics
	if metrics == nil {
		return
	}
	metrics.Describe(metricRecoveryErrorsTotal, observability.TypeCounter, "Total failed recovery scheduler invocations.")
	metrics.Add(metricRecoveryErrorsTotal, 0)
	metrics.AddCounter(metricRecoveryRunsTotal, "Total recovery scheduler invocations by outcome.", 0, observability.Label{Name: "outcome", Value: "success"})
	metrics.AddCounter(metricRecoveryRunsTotal, "Total recovery scheduler invocations by outcome.", 0, observability.Label{Name: "outcome", Value: "error"})
	metrics.SetGauge(metricRecoveryLastSuccessTimestamp, "Unix timestamp of the last successful recovery scheduler invocation.", 0)
}

// Run executes immediately, then waits a full cadence after each completion.
// Errors are observable and never permanently stop future invocations.
func (s *Scheduler) Run(ctx context.Context) error {
	for {
		if ctx.Err() != nil {
			return nil //nolint:nilerr // Context cancellation is normal scheduler shutdown.
		}
		nowFn := s.now
		if nowFn == nil {
			nowFn = time.Now
		}
		started := nowFn()
		report, err := s.runner.Run(ctx)
		elapsed := nowFn().Sub(started)
		if err != nil {
			if ctx.Err() == nil {
				s.logger.Error("recovery invocation failed", "duration", elapsed.String(), "error_class", "database")
				s.recordFailure(report, elapsed)
			} else {
				s.recordPassReports(report, true)
			}
		} else {
			s.logger.Info("recovery scheduler invocation completed",
				"duration", report.Duration.String(),
				"expire_applied", report.Expire.Applied,
				"repair_applied", report.Repair.Applied,
				"rearm_applied", report.ReArm.Applied,
				"stale_applied", report.Stale.Applied,
			)
			s.recordSuccess(report, elapsed, nowFn())
		}

		timer := time.NewTimer(s.cadence)
		select {
		case <-ctx.Done():
			if !timer.Stop() {
				<-timer.C
			}
			return nil
		case <-timer.C:
		}
	}
}

func (s *Scheduler) recordFailure(report Report, elapsed time.Duration) {
	if s.metrics == nil {
		return
	}
	s.metrics.Add(metricRecoveryErrorsTotal, 1)
	s.metrics.AddCounter(metricRecoveryRunsTotal, "Total recovery scheduler invocations by outcome.", 1, observability.Label{Name: "outcome", Value: "error"})
	s.metrics.ObserveHistogram(metricRecoveryRunDurationSeconds, "Duration of recovery scheduler invocations in seconds.", elapsed.Seconds(), observability.DefaultSweepDurationBuckets)
	s.recordPassReports(report, true)
}

func (s *Scheduler) recordSuccess(report Report, elapsed time.Duration, completedAt time.Time) {
	if s.metrics == nil {
		return
	}
	duration := report.Duration
	if duration <= 0 {
		duration = elapsed
	}
	s.metrics.AddCounter(metricRecoveryRunsTotal, "Total recovery scheduler invocations by outcome.", 1, observability.Label{Name: "outcome", Value: "success"})
	s.metrics.ObserveHistogram(metricRecoveryRunDurationSeconds, "Duration of recovery scheduler invocations in seconds.", duration.Seconds(), observability.DefaultSweepDurationBuckets)
	s.metrics.SetGauge(metricRecoveryLastSuccessTimestamp, "Unix timestamp of the last successful recovery scheduler invocation.", float64(completedAt.Unix()))
	s.recordPassReports(report, false)
}

func passExecuted(p PassReport) bool {
	return p.Pass != "" || p.Selected > 0 || p.Applied > 0 || p.Deferred > 0 || p.Ineligible > 0 || p.OldestCandidateAge > 0 || p.Duration > 0
}

func (s *Scheduler) recordPassReports(report Report, onlyExecuted bool) {
	if s.metrics == nil {
		return
	}
	passes := []struct {
		label  string
		report PassReport
	}{
		{label: "expire", report: report.Expire},
		{label: "repair", report: report.Repair},
		{label: "rearm", report: report.ReArm},
		{label: "stale", report: report.Stale},
	}
	for _, p := range passes {
		if onlyExecuted && !passExecuted(p.report) {
			continue
		}
		results := []struct {
			name  string
			count int
		}{
			{name: "selected", count: p.report.Selected},
			{name: "applied", count: p.report.Applied},
			{name: "deferred", count: p.report.Deferred},
			{name: "ineligible", count: p.report.Ineligible},
		}
		for _, r := range results {
			if r.count < 0 {
				continue
			}
			s.metrics.AddCounter(
				metricRecoveryPassItemsTotal,
				"Total recovery candidates processed by pass and result.",
				int64(r.count),
				observability.Label{Name: "pass", Value: p.label},
				observability.Label{Name: "result", Value: r.name},
			)
		}
		ageSecs := p.report.OldestCandidateAge.Seconds()
		if ageSecs < 0 {
			ageSecs = 0
		}
		s.metrics.SetGauge(
			metricRecoveryOldestCandidateAgeSecs,
			"Age in seconds of the oldest candidate observed during a recovery pass.",
			ageSecs,
			observability.Label{Name: "pass", Value: p.label},
		)
	}
}
