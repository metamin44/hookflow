// Command retention-purge executes one bounded, leaf-first retention pass
// (OD-P14-06) including the owner-approved 30-day soft-deleted endpoint secret
// scrub policy. It is designed for one-shot operator runs or scheduled CronJob
// invocation without holding long locks or touching audit logs.
package main

import (
	"context"
	"flag"
	"fmt"
	"io"
	"log/slog"
	"os"
	"os/signal"
	"syscall"
	"time"

	"github.com/metamin44/hookflow/internal/app/retention"
	"github.com/metamin44/hookflow/internal/platform/config"
	"github.com/metamin44/hookflow/internal/platform/database"
	"github.com/metamin44/hookflow/internal/platform/observability"
)

const (
	exitSuccess = 0
	exitFailure = 1
	exitUsage   = 2
)

type dependencies struct {
	loadConfig   func() (config.Config, error)
	loadLogLevel func() (slog.Level, error)
	runPurge     func(context.Context, config.Database, retention.Policy, *slog.Logger) (retention.BatchResult, error)
}

func defaultDependencies() dependencies {
	return dependencies{
		loadConfig:   config.Load,
		loadLogLevel: config.LoadLogLevel,
		runPurge: func(ctx context.Context, dbCfg config.Database, policy retention.Policy, logger *slog.Logger) (retention.BatchResult, error) {
			pool, err := database.NewPool(ctx, dbCfg)
			if err != nil {
				return retention.BatchResult{}, err
			}
			defer pool.Close()
			store, err := retention.NewStore(pool.Raw())
			if err != nil {
				return retention.BatchResult{}, err
			}
			runner := retention.NewRunner(store, policy, logger, observability.New())
			return runner.RunOnce(ctx)
		},
	}
}

func main() {
	os.Exit(run(os.Args[1:], os.Stdout, os.Stderr, defaultDependencies()))
}

func run(args []string, stdout, stderr io.Writer, deps dependencies) int {
	policy := retention.DefaultPolicy()

	fs := flag.NewFlagSet("retention-purge", flag.ContinueOnError)
	fs.SetOutput(stderr)
	batchSize := fs.Int("batch-size", policy.BatchSize, "maximum rows deleted or scrubbed per transaction")
	maxBatches := fs.Int("max-batches", policy.MaxBatchesPerTick, "maximum bounded batches per table in this invocation")
	scrubGrace := fs.Duration("scrub-grace", policy.EndpointSecretScrubGrace, "grace duration after endpoint soft-delete before scrubbing secret_encrypted (0 disables)")
	fs.Usage = func() {
		_, _ = fmt.Fprintln(stderr, "usage: retention-purge [-batch-size <n>] [-max-batches <n>] [-scrub-grace <duration>]")
		fs.PrintDefaults()
	}
	if err := fs.Parse(args); err != nil {
		return exitUsage
	}
	if fs.NArg() != 0 {
		fs.Usage()
		return exitUsage
	}

	policy.BatchSize = *batchSize
	policy.MaxBatchesPerTick = *maxBatches
	policy.EndpointSecretScrubGrace = *scrubGrace
	if err := policy.Validate(); err != nil {
		_, _ = fmt.Fprintf(stderr, "error: invalid retention policy: %v\n", err)
		return exitUsage
	}

	cfg, err := deps.loadConfig()
	if err != nil {
		_, _ = fmt.Fprintf(stderr, "error: load database configuration: %v\n", err)
		return exitFailure
	}
	logLevel := slog.LevelInfo
	if deps.loadLogLevel != nil {
		logLevel, err = deps.loadLogLevel()
		if err != nil {
			_, _ = fmt.Fprintf(stderr, "error: load log level configuration: %v\n", err)
			return exitFailure
		}
	}

	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()

	logger := slog.New(slog.NewJSONHandler(stderr, &slog.HandlerOptions{Level: logLevel}))
	started := time.Now()
	result, err := deps.runPurge(ctx, cfg.Database, policy, logger)
	elapsed := time.Since(started)
	if err != nil {
		_, _ = fmt.Fprintf(stderr, "error: retention purge failed: %v\n", err)
		return exitFailure
	}

	_, _ = fmt.Fprintf(stdout,
		"retry_requests_deleted=%d outbox_deleted=%d attempts_deleted=%d deliveries_deleted=%d events_deleted=%d endpoints_scrubbed=%d duration_ms=%d\n",
		result.RetryRequestsDeleted, result.OutboxDeleted, result.AttemptsDeleted,
		result.DeliveriesDeleted, result.EventsDeleted, result.EndpointsScrubbed,
		elapsed.Milliseconds(),
	)
	return exitSuccess
}
