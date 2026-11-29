package main

import (
	"bytes"
	"context"
	"strings"
	"testing"

	"github.com/metamin44/hookflow/internal/app/kekops"
	"github.com/metamin44/hookflow/internal/platform/config"
	"github.com/metamin44/hookflow/internal/platform/kek"
)

func TestKEKRewrapCLIExitCodes(t *testing.T) {
	var out, errOut bytes.Buffer
	if code := run([]string{"-batch-size=0"}, &out, &errOut, defaultDependencies()); code != exitUsage {
		t.Fatalf("bad flag exit = %d, want %d", code, exitUsage)
	}

	deps := dependencies{
		loadConfig: func() (config.Config, error) { return config.Config{Mode: config.ModeDevelopment}, nil },
		loadSecurity: func() (config.DeliverySecurity, error) {
			return config.DeliverySecurity{Mode: config.ModeDevelopment, Provider: kek.ProviderLocalFile}, nil
		},
		newProvider: func(config.DeliverySecurity) (kek.Provider, error) {
			return kek.NewMemoryProvider("kek-2", map[string][]byte{"kek-2": make([]byte, 32)}, nil)
		},
		runRewrap: func(context.Context, config.Database, kek.Provider, kekops.RewrapOptions) (kekops.RewrapReport, error) {
			return kekops.RewrapReport{Scanned: 3, Rewrapped: 2, SkippedConcurrent: 1}, nil
		},
	}

	out.Reset()
	errOut.Reset()
	if code := run([]string{"-dry-run"}, &out, &errOut, deps); code != exitSuccess {
		t.Fatalf("rewrap exit = %d, want 0 (stderr=%q)", code, errOut.String())
	}
	if !strings.Contains(out.String(), "rewrapped=2") || !strings.Contains(out.String(), "skipped_concurrent=1") {
		t.Fatalf("unexpected stdout: %q", out.String())
	}

	deps.runRewrap = func(context.Context, config.Database, kek.Provider, kekops.RewrapOptions) (kekops.RewrapReport, error) {
		return kekops.RewrapReport{Scanned: 1, Failed: 1, Failures: []kekops.Finding{{Table: "endpoints", RowID: "id-1", Reason: "malformed_envelope"}}}, nil
	}
	out.Reset()
	errOut.Reset()
	if code := run(nil, &out, &errOut, deps); code != exitFailure {
		t.Fatalf("rewrap failure exit = %d, want 1", code)
	}
	if !strings.Contains(errOut.String(), "malformed_envelope") {
		t.Fatalf("unexpected stderr: %q", errOut.String())
	}
}
