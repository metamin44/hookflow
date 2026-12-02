package main

import (
	"bytes"
	"context"
	"errors"
	"strings"
	"testing"
	"time"

	"github.com/metamin44/hookflow/internal/modules/apikey"
	"github.com/metamin44/hookflow/internal/platform/config"
)

func TestParseScopeFlag(t *testing.T) {
	valid := []struct {
		name     string
		input    string
		provided bool
		want     []string
	}{
		{"omitted defaults via service", "", false, nil},
		{"one", "events:write", true, []string{"events:write"}},
		{"many", " events:write , endpoints:read ", true, []string{"endpoints:read", "events:write"}},
		{"api key scopes", " api_keys:read , api_keys:write ", true, []string{"api_keys:read", "api_keys:write"}},
	}
	for _, tc := range valid {
		t.Run(tc.name, func(t *testing.T) {
			got, err := parseScopeFlag(tc.input, tc.provided)
			if err != nil {
				t.Fatalf("parseScopeFlag(%q, %v) err = %v", tc.input, tc.provided, err)
			}
			if len(got) != len(tc.want) {
				t.Fatalf("parseScopeFlag(%q, %v) = %v, want %v", tc.input, tc.provided, got, tc.want)
			}
			for i := range got {
				if got[i] != tc.want[i] {
					t.Fatalf("parseScopeFlag(%q, %v)[%d] = %q, want %q", tc.input, tc.provided, i, got[i], tc.want[i])
				}
			}
		})
	}

	invalid := []struct {
		name  string
		input string
	}{
		{"explicit empty", ""},
		{"explicit spaces", "   "},
		{"comma only", ","},
		{"trailing comma", "events:write,"},
		{"consecutive commas", "events:write,,endpoints:read"},
		{"typo scope", "endpoint:read"},
		{"mixed valid and typo", "events:write,typo"},
		{"wildcard", "*"},
	}
	for _, tc := range invalid {
		t.Run("reject "+tc.name, func(t *testing.T) {
			if _, err := parseScopeFlag(tc.input, true); !errors.Is(err, apikey.ErrInvalidScope) {
				t.Fatalf("parseScopeFlag(%q, true) err = %v, want ErrInvalidScope", tc.input, err)
			}
		})
	}
}

func TestFormatTime(t *testing.T) {
	value := time.Date(2030, 1, 2, 3, 4, 5, 0, time.FixedZone("offset", 3*3600))
	if got := formatTime(&value); got != "2030-01-02T00:04:05Z" {
		t.Fatalf("formatTime(offset) = %q", got)
	}
	if got := formatTime(nil); got != "never" {
		t.Fatalf("formatTime(nil) = %q, want never", got)
	}
}

func TestRunRejectsMissingOrUnknownCommandBeforeConfiguration(t *testing.T) {
	deps := dependencies{
		loadConfig: func() (config.Config, error) {
			t.Fatal("configuration was loaded before command validation")
			return config.Config{}, nil
		},
	}
	for _, args := range [][]string{nil, {"unknown"}} {
		var stdout, stderr bytes.Buffer
		if err := run(context.Background(), args, &stdout, &stderr, deps); err == nil {
			t.Fatalf("run(%v) returned no error", args)
		}
		if !strings.Contains(stderr.String(), "usage: apikey") {
			t.Fatalf("run(%v) did not print usage", args)
		}
	}
	if !strings.Contains(usage, "api_keys:read") || !strings.Contains(usage, "api_keys:write") {
		t.Fatalf("usage missing new api_keys scopes: %s", usage)
	}
}
