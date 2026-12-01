package config

import (
	"fmt"
	"log/slog"
	"os"
	"strings"
)

// EnvLogLevel configures the minimum structured JSON log level for HookFlow processes.
const EnvLogLevel = "HOOKFLOW_LOG_LEVEL"

// LoadLogLevel reads HOOKFLOW_LOG_LEVEL, defaulting to slog.LevelInfo when unset
// or blank, and rejecting unrecognized values fail-closed.
func LoadLogLevel() (slog.Level, error) {
	return loadLogLevel(os.LookupEnv)
}

func loadLogLevel(getenv func(string) (string, bool)) (slog.Level, error) {
	raw, ok := getenv(EnvLogLevel)
	if !ok {
		return slog.LevelInfo, nil
	}
	switch strings.ToLower(strings.TrimSpace(raw)) {
	case "", "info":
		return slog.LevelInfo, nil
	case "debug":
		return slog.LevelDebug, nil
	case "warn", "warning":
		return slog.LevelWarn, nil
	case "error":
		return slog.LevelError, nil
	default:
		return 0, fmt.Errorf("%s must be one of debug, info, warn, error", EnvLogLevel)
	}
}
