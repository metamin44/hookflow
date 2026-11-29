package main

import (
	"bytes"
	"context"
	"errors"
	"strings"
	"testing"
	"time"

	"github.com/metamin44/hookflow/internal/platform/config"
)

func testBootstrapConfig() config.RabbitMQ {
	return config.RabbitMQ{
		Mode:                config.ModeDevelopment,
		URI:                 "amqp://127.0.0.1:5672/",
		ManagementURL:       "http://127.0.0.1:15672",
		VHost:               "/",
		Heartbeat:           10 * time.Second,
		ConnectTimeout:      5 * time.Second,
		ReconnectMinBackoff: 500 * time.Millisecond,
		ReconnectMaxBackoff: 10 * time.Second,
	}
}

func TestBrokerBootstrapUsageErrors(t *testing.T) {
	for _, args := range [][]string{nil, {"unknown"}, {"apply", "extra"}} {
		var out, errOut bytes.Buffer
		code := run(args, &out, &errOut, defaultDependencies())
		if code != exitUsage {
			t.Fatalf("run(%v) = %d, want %d (stderr=%q)", args, code, exitUsage, errOut.String())
		}
		if !strings.Contains(errOut.String(), "usage: broker-bootstrap") {
			t.Fatalf("stderr missing usage for %v: %q", args, errOut.String())
		}
	}
}

func TestBrokerBootstrapApplyAndVerify(t *testing.T) {
	var applied, verified bool
	deps := dependencies{
		loadConfig: func() (config.RabbitMQ, error) { return testBootstrapConfig(), nil },
		apply: func(_ context.Context, cfg config.RabbitMQ) error {
			applied = true
			if cfg.ConnectionName != "hookflow-broker-bootstrap-apply" {
				return errors.New("unexpected connection name")
			}
			return nil
		},
		verify: func(_ context.Context, cfg config.RabbitMQ) error {
			verified = true
			if cfg.ConnectionName != "hookflow-broker-bootstrap-verify" {
				return errors.New("unexpected connection name")
			}
			return nil
		},
	}

	var out, errOut bytes.Buffer
	if code := run([]string{"apply"}, &out, &errOut, deps); code != exitSuccess {
		t.Fatalf("apply exit = %d, want 0 (stderr=%q)", code, errOut.String())
	}
	if !applied || !strings.Contains(out.String(), "applied") {
		t.Fatalf("apply did not report success: applied=%t stdout=%q", applied, out.String())
	}

	out.Reset()
	errOut.Reset()
	if code := run([]string{"verify"}, &out, &errOut, deps); code != exitSuccess {
		t.Fatalf("verify exit = %d, want 0 (stderr=%q)", code, errOut.String())
	}
	if !verified || !strings.Contains(out.String(), "verified") {
		t.Fatalf("verify did not report success: verified=%t stdout=%q", verified, out.String())
	}
}

func TestBrokerBootstrapFailureExitCodes(t *testing.T) {
	var out, errOut bytes.Buffer
	code := run([]string{"apply"}, &out, &errOut, dependencies{
		loadConfig: func() (config.RabbitMQ, error) { return config.RabbitMQ{}, errors.New("missing mode") },
	})
	if code != exitFailure {
		t.Fatalf("config error exit = %d, want %d", code, exitFailure)
	}

	out.Reset()
	errOut.Reset()
	code = run([]string{"verify"}, &out, &errOut, dependencies{
		loadConfig: func() (config.RabbitMQ, error) { return testBootstrapConfig(), nil },
		verify:     func(context.Context, config.RabbitMQ) error { return errors.New("policy missing") },
	})
	if code != exitFailure || !strings.Contains(errOut.String(), "policy missing") {
		t.Fatalf("verify error = (%d, %q), want failure with reason", code, errOut.String())
	}
}
