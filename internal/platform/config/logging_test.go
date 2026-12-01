package config

import (
	"log/slog"
	"strings"
	"testing"
)

func TestLoadLogLevel(t *testing.T) {
	t.Parallel()

	cases := []struct {
		name      string
		value     string
		set       bool
		want      slog.Level
		wantError bool
	}{
		{name: "unset defaults to info", set: false, want: slog.LevelInfo},
		{name: "empty defaults to info", value: "", set: true, want: slog.LevelInfo},
		{name: "whitespace defaults to info", value: "   \t ", set: true, want: slog.LevelInfo},
		{name: "debug lowercase", value: "debug", set: true, want: slog.LevelDebug},
		{name: "DEBUG uppercase trimmed", value: " DEBUG ", set: true, want: slog.LevelDebug},
		{name: "info", value: "info", set: true, want: slog.LevelInfo},
		{name: "warn", value: "warn", set: true, want: slog.LevelWarn},
		{name: "warning alias", value: "WARNING", set: true, want: slog.LevelWarn},
		{name: "error", value: "error", set: true, want: slog.LevelError},
		{name: "invalid trace rejected", value: "trace", set: true, wantError: true},
		{name: "invalid numeric rejected", value: "10", set: true, wantError: true},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			got, err := loadLogLevel(func(key string) (string, bool) {
				if key == EnvLogLevel && tc.set {
					return tc.value, true
				}
				return "", false
			})
			if tc.wantError {
				if err == nil {
					t.Fatalf("loadLogLevel(%q) succeeded, want error", tc.value)
				}
				if strings.Contains(err.Error(), tc.value) {
					t.Fatalf("error echoed raw input %q: %v", tc.value, err)
				}
				return
			}
			if err != nil {
				t.Fatalf("loadLogLevel(%q) error = %v", tc.value, err)
			}
			if got != tc.want {
				t.Fatalf("loadLogLevel(%q) = %v, want %v", tc.value, got, tc.want)
			}
		})
	}
}
