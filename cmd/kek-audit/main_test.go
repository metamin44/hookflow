package main

import (
	"bytes"
	"context"
	"strings"
	"testing"

	"github.com/metamin44/hookflow/internal/app/kekops"
	"github.com/metamin44/hookflow/internal/platform/config"
)

func TestKEKAuditCLIExitCodesAndZeroSecretOutput(t *testing.T) {
	var out, errOut bytes.Buffer
	if code := run([]string{"-batch-size=0"}, &out, &errOut, defaultDependencies()); code != exitUsage {
		t.Fatalf("bad flag exit = %d, want %d", code, exitUsage)
	}

	deps := dependencies{
		loadConfig: func() (config.Config, error) { return config.Config{Mode: config.ModeDevelopment}, nil },
		loadSecurity: func() (config.DeliverySecurity, error) {
			return config.DeliverySecurity{AllowedKIDs: []string{"kek-1", "kek-2"}}, nil
		},
		runAudit: func(context.Context, config.Database, kekops.AuditOptions) (kekops.AuditReport, error) {
			return kekops.AuditReport{
				EndpointsScanned: 2,
				Counts: map[kekops.ReferenceKey]int{
					{Table: "endpoints", Provider: "file", KID: "kek-2"}: 2,
				},
			}, nil
		},
	}

	out.Reset()
	errOut.Reset()
	if code := run([]string{"-check-retire-kid=kek-1"}, &out, &errOut, deps); code != exitSuccess {
		t.Fatalf("retire-safe exit = %d, want 0 (stderr=%q)", code, errOut.String())
	}
	if !strings.Contains(out.String(), "retire_safe=true kid=kek-1") {
		t.Fatalf("unexpected stdout: %q", out.String())
	}

	out.Reset()
	errOut.Reset()
	if code := run([]string{"-check-retire-kid=kek-2"}, &out, &errOut, deps); code != exitFailure {
		t.Fatalf("retire-blocked exit = %d, want 1", code)
	}
	if !strings.Contains(errOut.String(), "retire check failed: kid=kek-2 refs=2") {
		t.Fatalf("unexpected stderr: %q", errOut.String())
	}
}
