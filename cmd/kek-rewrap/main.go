// Command kek-rewrap performs concurrency-fenced rewrapping of endpoint secret
// envelopes onto the configured current KEK without decrypting webhook secret
// plaintext or mutating immutable delivery snapshots.
package main

import (
	"context"
	"flag"
	"fmt"
	"io"
	"os"
	"os/signal"
	"syscall"

	"github.com/metamin44/hookflow/internal/app/kekops"
	"github.com/metamin44/hookflow/internal/platform/config"
	"github.com/metamin44/hookflow/internal/platform/database"
	"github.com/metamin44/hookflow/internal/platform/kek"
)

const (
	exitSuccess = 0
	exitFailure = 1
	exitUsage   = 2
)

type dependencies struct {
	loadConfig   func() (config.Config, error)
	loadSecurity func() (config.DeliverySecurity, error)
	newProvider  func(config.DeliverySecurity) (kek.Provider, error)
	runRewrap    func(context.Context, config.Database, kek.Provider, kekops.RewrapOptions) (kekops.RewrapReport, error)
}

func defaultDependencies() dependencies {
	return dependencies{
		loadConfig:   config.Load,
		loadSecurity: config.LoadDeliverySecurity,
		newProvider: func(sec config.DeliverySecurity) (kek.Provider, error) {
			return kek.NewProvider(kek.FactoryConfig{
				Mode:             string(sec.Mode),
				Provider:         sec.Provider,
				KeyringPath:      sec.KeyringPath,
				CurrentKID:       sec.CurrentKID,
				AllowedKIDs:      sec.AllowedKIDs,
				AllowedProviders: sec.AllowedProviders,
			})
		},
		runRewrap: func(ctx context.Context, dbCfg config.Database, provider kek.Provider, opts kekops.RewrapOptions) (kekops.RewrapReport, error) {
			pool, err := database.NewPool(ctx, dbCfg)
			if err != nil {
				return kekops.RewrapReport{}, err
			}
			defer pool.Close()
			return kekops.RewrapEndpoints(ctx, pool.Raw(), provider, opts)
		},
	}
}

func main() {
	os.Exit(run(os.Args[1:], os.Stdout, os.Stderr, defaultDependencies()))
}

func run(args []string, stdout, stderr io.Writer, deps dependencies) int {
	fs := flag.NewFlagSet("kek-rewrap", flag.ContinueOnError)
	fs.SetOutput(stderr)
	dryRun := fs.Bool("dry-run", false, "report envelopes that would be rewrapped without mutating rows")
	batchSize := fs.Int("batch-size", 200, "rows per keyset page")
	maxRows := fs.Int("max-rows", 0, "optional cap on scanned rows (0 = unlimited)")
	fs.Usage = func() {
		_, _ = fmt.Fprintln(stderr, "usage: kek-rewrap [-dry-run] [-batch-size <n>] [-max-rows <n>]")
		fs.PrintDefaults()
	}
	if err := fs.Parse(args); err != nil {
		return exitUsage
	}
	if fs.NArg() != 0 || *batchSize <= 0 || *maxRows < 0 {
		fs.Usage()
		return exitUsage
	}

	cfg, err := deps.loadConfig()
	if err != nil {
		_, _ = fmt.Fprintf(stderr, "error: load database configuration: %v\n", err)
		return exitFailure
	}
	sec, err := deps.loadSecurity()
	if err != nil {
		_, _ = fmt.Fprintf(stderr, "error: load delivery security configuration: %v\n", err)
		return exitFailure
	}
	targetTag, ok := kek.ProviderTag(sec.Provider)
	if !ok {
		_, _ = fmt.Fprintln(stderr, "error: configured secret provider tag is invalid")
		return exitFailure
	}
	provider, err := deps.newProvider(sec)
	if err != nil {
		_, _ = fmt.Fprintf(stderr, "error: initialize KEK provider: %v\n", err)
		return exitFailure
	}
	if closer, ok := provider.(io.Closer); ok {
		defer func() { _ = closer.Close() }()
	}

	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()

	report, err := deps.runRewrap(ctx, cfg.Database, provider, kekops.RewrapOptions{
		TargetProvider: targetTag,
		BatchSize:      *batchSize,
		MaxRows:        *maxRows,
		DryRun:         *dryRun,
	})
	if err != nil {
		_, _ = fmt.Fprintf(stderr, "error: %v\n", err)
		return exitFailure
	}

	_, _ = fmt.Fprintf(stdout, "scanned=%d rewrapped=%d dry_run_candidates=%d already_current=%d skipped_empty=%d skipped_concurrent=%d failed=%d\n",
		report.Scanned, report.Rewrapped, report.DryRunCandidates, report.AlreadyCurrent,
		report.SkippedEmpty, report.SkippedConcurrent, report.Failed)
	for _, failure := range report.Failures {
		_, _ = fmt.Fprintf(stderr, "rewrap_failure table=%s row_id=%s reason=%s\n", failure.Table, failure.RowID, failure.Reason)
	}
	if report.Failed > 0 {
		return exitFailure
	}
	return exitSuccess
}
