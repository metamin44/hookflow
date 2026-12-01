package main

import (
	"bytes"
	"context"
	"errors"
	"log/slog"
	"strings"
	"testing"
	"time"

	"github.com/metamin44/hookflow/internal/app/retention"
	"github.com/metamin44/hookflow/internal/platform/config"
)

func TestRunDefaultPolicyUses30DayScrubGrace(t *testing.T) {
	t.Parallel()

	var captured retention.Policy
	var stdout, stderr bytes.Buffer
	code := run(nil, &stdout, &stderr, dependencies{
		loadConfig: func() (config.Config, error) { return config.Config{}, nil },
		runPurge: func(_ context.Context, _ config.Database, policy retention.Policy, _ *slog.Logger) (retention.BatchResult, error) {
			captured = policy
			return retention.BatchResult{
				RetryRequestsDeleted: 2,
				OutboxDeleted:        3,
				AttemptsDeleted:      4,
				DeliveriesDeleted:    5,
				EventsDeleted:        6,
				EndpointsScrubbed:    1,
			}, nil
		},
	})
	if code != exitSuccess {
		t.Fatalf("exit code = %d, stderr=%s", code, stderr.String())
	}
	if captured.EndpointSecretScrubGrace != 30*24*time.Hour {
		t.Fatalf("EndpointSecretScrubGrace = %s, want 720h (30d)", captured.EndpointSecretScrubGrace)
	}
	out := stdout.String()
	for _, want := range []string{
		"retry_requests_deleted=2",
		"outbox_deleted=3",
		"attempts_deleted=4",
		"deliveries_deleted=5",
		"events_deleted=6",
		"endpoints_scrubbed=1",
	} {
		if !strings.Contains(out, want) {
			t.Fatalf("stdout %q missing %q", out, want)
		}
	}
}

func TestRunRejectsInvalidFlagsAndConfigFailures(t *testing.T) {
	t.Parallel()

	var stdout, stderr bytes.Buffer
	if code := run([]string{"-scrub-grace=-1h"}, &stdout, &stderr, dependencies{}); code != exitUsage {
		t.Fatalf("negative scrub grace exit = %d, want %d", code, exitUsage)
	}
	if code := run([]string{"-batch-size=0"}, &stdout, &stderr, dependencies{}); code != exitUsage {
		t.Fatalf("zero batch size exit = %d, want %d", code, exitUsage)
	}
	if code := run([]string{"extra-arg"}, &stdout, &stderr, dependencies{}); code != exitUsage {
		t.Fatalf("extra arg exit = %d, want %d", code, exitUsage)
	}

	stderr.Reset()
	code := run(nil, &stdout, &stderr, dependencies{
		loadConfig: func() (config.Config, error) {
			return config.Config{}, errors.New("HOOKFLOW_DEPLOYMENT_MODE is required")
		},
	})
	if code != exitFailure {
		t.Fatalf("config error exit = %d, want %d", code, exitFailure)
	}

	stderr.Reset()
	code = run(nil, &stdout, &stderr, dependencies{
		loadConfig: func() (config.Config, error) { return config.Config{}, nil },
		runPurge: func(context.Context, config.Database, retention.Policy, *slog.Logger) (retention.BatchResult, error) {
			return retention.BatchResult{}, errors.New("db unavailable")
		},
	})
	if code != exitFailure {
		t.Fatalf("purge error exit = %d, want %d", code, exitFailure)
	}

	stderr.Reset()
	code = run(nil, &stdout, &stderr, dependencies{
		loadConfig: func() (config.Config, error) { return config.Config{}, nil },
		loadLogLevel: func() (slog.Level, error) {
			return 0, errors.New("HOOKFLOW_LOG_LEVEL must be one of debug, info, warn, error")
		},
	})
	if code != exitFailure || !strings.Contains(stderr.String(), "load log level configuration") {
		t.Fatalf("invalid log level exit=%d stderr=%q", code, stderr.String())
	}
}
