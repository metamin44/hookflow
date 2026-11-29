// Command kek-audit inspects actual database KEK envelope references across
// endpoints (including soft-deleted rows) and deliveries without decrypting or
// printing any secret material.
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
)

const (
	exitSuccess = 0
	exitFailure = 1
	exitUsage   = 2
)

type dependencies struct {
	loadConfig   func() (config.Config, error)
	loadSecurity func() (config.DeliverySecurity, error)
	runAudit     func(context.Context, config.Database, kekops.AuditOptions) (kekops.AuditReport, error)
}

func defaultDependencies() dependencies {
	return dependencies{
		loadConfig:   config.Load,
		loadSecurity: config.LoadDeliverySecurity,
		runAudit: func(ctx context.Context, dbCfg config.Database, opts kekops.AuditOptions) (kekops.AuditReport, error) {
			pool, err := database.NewPool(ctx, dbCfg)
			if err != nil {
				return kekops.AuditReport{}, err
			}
			defer pool.Close()
			return kekops.Audit(ctx, pool.Raw(), opts)
		},
	}
}

func main() {
	os.Exit(run(os.Args[1:], os.Stdout, os.Stderr, defaultDependencies()))
}

func run(args []string, stdout, stderr io.Writer, deps dependencies) int {
	fs := flag.NewFlagSet("kek-audit", flag.ContinueOnError)
	fs.SetOutput(stderr)
	retireKID := fs.String("check-retire-kid", "", "fail if the named KID still has database references or malformed envelopes exist")
	batchSize := fs.Int("batch-size", 500, "rows per keyset audit page")
	fs.Usage = func() {
		_, _ = fmt.Fprintln(stderr, "usage: kek-audit [-check-retire-kid <kid>] [-batch-size <n>]")
		fs.PrintDefaults()
	}
	if err := fs.Parse(args); err != nil {
		return exitUsage
	}
	if fs.NArg() != 0 || *batchSize <= 0 {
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

	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()

	report, err := deps.runAudit(ctx, cfg.Database, kekops.AuditOptions{
		BatchSize:        *batchSize,
		AllowedKIDs:      sec.AllowedKIDs,
		AllowedProviders: sec.AllowedProviders,
		CheckRetireKID:   *retireKID,
	})
	if err != nil {
		_, _ = fmt.Fprintf(stderr, "error: %v\n", err)
		return exitFailure
	}

	_, _ = fmt.Fprintf(stdout, "endpoints_scanned=%d endpoints_empty=%d deliveries_scanned=%d deliveries_live=%d deliveries_terminal=%d deliveries_empty=%d\n",
		report.EndpointsScanned, report.EndpointsEmpty, report.DeliveriesScanned,
		report.DeliveriesLive, report.DeliveriesTerminal, report.DeliveriesEmpty)
	for _, key := range report.SortedKeys() {
		_, _ = fmt.Fprintf(stdout, "ref table=%s provider=%s kid=%s count=%d\n",
			key.Table, key.Provider, key.KID, report.Counts[key])
	}
	for _, finding := range report.MalformedFindings {
		_, _ = fmt.Fprintf(stdout, "malformed table=%s row_id=%s reason=%s\n", finding.Table, finding.RowID, finding.Reason)
	}
	for _, finding := range report.UnallowlistedFinding {
		_, _ = fmt.Fprintf(stdout, "unallowlisted table=%s row_id=%s reason=%s\n", finding.Table, finding.RowID, finding.Reason)
	}

	if *retireKID != "" {
		if !report.CanRetire(*retireKID) {
			_, _ = fmt.Fprintf(stderr, "retire check failed: kid=%s refs=%d malformed=%d\n",
				*retireKID, report.ReferencesForKID(*retireKID), len(report.MalformedFindings))
			return exitFailure
		}
		_, _ = fmt.Fprintf(stdout, "retire_safe=true kid=%s\n", *retireKID)
	}
	if len(report.MalformedFindings) > 0 || len(report.UnallowlistedFinding) > 0 {
		return exitFailure
	}
	return exitSuccess
}
