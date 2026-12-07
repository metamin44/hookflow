package retention

import (
	"context"
	"log/slog"
	"time"

	"github.com/metamin44/hookflow/internal/platform/observability"
)

// Purger is the bounded batch deletion surface executed by Runner.
type Purger interface {
	PurgeRetryRequestsBatch(ctx context.Context, now time.Time, retention time.Duration, limit int) (int, error)
	PurgePublishedOutboxBatch(ctx context.Context, cutoff time.Time, limit int) (int, error)
	PurgeLeafDeliveryAttemptsBatch(ctx context.Context, cutoff time.Time, limit int) (int, error)
	PurgeLeafDeliveriesBatch(ctx context.Context, now time.Time, cutoff time.Time, limit int) (int, error)
	PurgeEventsBatch(ctx context.Context, now time.Time, cutoff time.Time, limit int) (int, error)
	ScrubSoftDeletedEndpointSecretsBatch(ctx context.Context, now time.Time, grace time.Duration, limit int) (int, error)
	PurgeExpiredSessionsBatch(ctx context.Context, now time.Time, grace time.Duration, limit int) (int, error)
	PurgeExpiredInvitationsBatch(ctx context.Context, now time.Time, grace time.Duration, limit int) (int, error)
}

// Runner periodically executes bounded, leaf-first retention batches.
// Audit logs (>= 365d) are intentionally preserved untouched.
type Runner struct {
	purger  Purger
	policy  Policy
	logger  *slog.Logger
	metrics *observability.Metrics
	now     func() time.Time
}

// NewRunner builds a retention runner.
func NewRunner(purger Purger, policy Policy, logger *slog.Logger, metrics *observability.Metrics) *Runner {
	if logger == nil {
		logger = slog.Default()
	}
	return &Runner{
		purger:  purger,
		policy:  policy,
		logger:  logger,
		metrics: metrics,
		now:     time.Now,
	}
}

// Run validates the policy and executes periodic bounded retention passes until
// ctx is canceled. Transient database errors are logged, counted, and retried
// on the next tick.
func (r *Runner) Run(ctx context.Context) error {
	if r.purger == nil {
		return ErrNilPurger
	}
	if err := r.policy.Validate(); err != nil {
		return err
	}
	ticker := time.NewTicker(r.policy.Interval)
	defer ticker.Stop()

	for {
		select {
		case <-ctx.Done():
			return nil
		case <-ticker.C:
			_, _ = r.RunOnce(ctx)
		}
	}
}

// RunOnce executes up to MaxBatchesPerTick bounded batches per table in strict
// child/leaf-first order: retry_requests -> outbox -> delivery_attempts ->
// leaf deliveries -> events -> optional soft-deleted endpoint secret scrub.
func (r *Runner) RunOnce(ctx context.Context) (BatchResult, error) {
	if r.purger == nil {
		return BatchResult{}, ErrNilPurger
	}
	if err := r.policy.Validate(); err != nil {
		return BatchResult{}, err
	}

	now := r.now().UTC()
	var total BatchResult

	runTable := func(name string, fn func(context.Context) (int, error)) (int, error) {
		deleted := 0
		for batch := 0; batch < r.policy.MaxBatchesPerTick; batch++ {
			if ctx.Err() != nil {
				return deleted, ctx.Err()
			}
			n, err := fn(ctx)
			if err != nil {
				if ctx.Err() != nil {
					return deleted, ctx.Err()
				}
				r.metrics.Add("hookflow_retention_errors_total", 1)
				r.logger.Error("retention purge batch failed", "table", name, "error_class", "database")
				return deleted, err
			}
			deleted += n
			if n < r.policy.BatchSize {
				break
			}
		}
		if deleted > 0 {
			r.metrics.Add("hookflow_retention_"+name+"_deleted_total", int64(deleted))
		}
		return deleted, nil
	}

	var firstErr error
	var err error
	total.RetryRequestsDeleted, err = runTable("retry_requests", func(c context.Context) (int, error) {
		return r.purger.PurgeRetryRequestsBatch(c, now, r.policy.RetryRequestsRetention, r.policy.BatchSize)
	})
	if err != nil && firstErr == nil {
		firstErr = err
	}

	total.OutboxDeleted, err = runTable("outbox_messages", func(c context.Context) (int, error) {
		return r.purger.PurgePublishedOutboxBatch(c, now.Add(-r.policy.OutboxRetention), r.policy.BatchSize)
	})
	if err != nil && firstErr == nil {
		firstErr = err
	}

	delCutoff := now.Add(-r.policy.DeliveriesRetention)
	total.AttemptsDeleted, err = runTable("delivery_attempts", func(c context.Context) (int, error) {
		return r.purger.PurgeLeafDeliveryAttemptsBatch(c, delCutoff, r.policy.BatchSize)
	})
	if err != nil && firstErr == nil {
		firstErr = err
	}

	total.DeliveriesDeleted, err = runTable("deliveries", func(c context.Context) (int, error) {
		return r.purger.PurgeLeafDeliveriesBatch(c, now, delCutoff, r.policy.BatchSize)
	})
	if err != nil && firstErr == nil {
		firstErr = err
	}

	total.EventsDeleted, err = runTable("events", func(c context.Context) (int, error) {
		return r.purger.PurgeEventsBatch(c, now, now.Add(-r.policy.EventsRetention), r.policy.BatchSize)
	})
	if err != nil && firstErr == nil {
		firstErr = err
	}

	if r.policy.EndpointSecretScrubGrace > 0 {
		total.EndpointsScrubbed, err = runTable("endpoints_scrubbed", func(c context.Context) (int, error) {
			return r.purger.ScrubSoftDeletedEndpointSecretsBatch(c, now, r.policy.EndpointSecretScrubGrace, r.policy.BatchSize)
		})
		if err != nil && firstErr == nil {
			firstErr = err
		}
	}

	total.SessionsDeleted, err = runTable("user_sessions", func(c context.Context) (int, error) {
		return r.purger.PurgeExpiredSessionsBatch(c, now, r.policy.SessionsRetention, r.policy.BatchSize)
	})
	if err != nil && firstErr == nil {
		firstErr = err
	}

	total.InvitationsDeleted, err = runTable("organization_invitations", func(c context.Context) (int, error) {
		return r.purger.PurgeExpiredInvitationsBatch(c, now, r.policy.InvitationsRetention, r.policy.BatchSize)
	})
	if err != nil && firstErr == nil {
		firstErr = err
	}

	return total, firstErr
}

// ErrNilPurger indicates Runner was constructed without a Purger.
var ErrNilPurger = errNilPurger("retention: purger is required")

type errNilPurger string

func (e errNilPurger) Error() string { return string(e) }
