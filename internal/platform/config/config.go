// Package config loads HookFlow configuration from the process environment.
package config

import (
	"fmt"
	"os"
	"slices"
	"strconv"
	"strings"
	"time"
)

// Environment variable names for PostgreSQL configuration.
const (
	EnvDBName = "HOOKFLOW_DB_NAME"
	EnvDBUser = "HOOKFLOW_DB_USER"
	// #nosec G101 -- environment variable name constant, not a hardcoded credential.
	EnvDBPassword                        = "HOOKFLOW_DB_PASSWORD"
	EnvDBHost                            = "HOOKFLOW_DB_HOST"
	EnvDBPort                            = "HOOKFLOW_DB_PORT"
	EnvDBSSLMode                         = "HOOKFLOW_DB_SSLMODE"
	EnvDBSSLRootCert                     = "HOOKFLOW_DB_SSLROOTCERT"
	EnvDBTargetSessionAttrs              = "HOOKFLOW_DB_TARGET_SESSION_ATTRS"
	EnvDBMaxConns                        = "HOOKFLOW_DB_MAX_CONNS"
	EnvDBMinConns                        = "HOOKFLOW_DB_MIN_CONNS"
	EnvDBMaxConnLifetime                 = "HOOKFLOW_DB_MAX_CONN_LIFETIME"
	EnvDBMaxConnIdleTime                 = "HOOKFLOW_DB_MAX_CONN_IDLE_TIME"
	EnvDBHealthCheckPeriod               = "HOOKFLOW_DB_HEALTH_CHECK_PERIOD"
	EnvDBStatementTimeout                = "HOOKFLOW_DB_STATEMENT_TIMEOUT"
	EnvDBLockTimeout                     = "HOOKFLOW_DB_LOCK_TIMEOUT"
	EnvDBIdleInTransactionSessionTimeout = "HOOKFLOW_DB_IDLE_IN_TRANSACTION_SESSION_TIMEOUT"
)

const (
	defaultDBTargetSessionAttrs     = "read-write"
	defaultDBMinConns               = int32(2)
	defaultDBMaxConnLifetime        = 30 * time.Minute
	defaultDBMaxConnIdleTime        = 5 * time.Minute
	defaultDBHealthCheckPeriod      = 30 * time.Second
	defaultDBStatementTimeout       = 30 * time.Second
	defaultDBLockTimeout            = 5 * time.Second
	defaultDBIdleInTxSessionTimeout = 30 * time.Second
)

var requiredDatabaseKeys = []string{
	EnvDBName,
	EnvDBUser,
	EnvDBPassword,
	EnvDBHost,
	EnvDBPort,
	EnvDBSSLMode,
}

var allowedSSLModes = []string{
	"disable",
	"allow",
	"prefer",
	"require",
	"verify-ca",
	"verify-full",
}

var productionSSLModes = []string{
	"require",
	"verify-ca",
	"verify-full",
}

var allowedTargetSessionAttrs = []string{
	"any",
	"read-write",
	"read-only",
	"primary",
	"standby",
	"prefer-standby",
}

// Config is the environment-driven application configuration.
type Config struct {
	Mode     DeploymentMode
	Database Database
}

// Database contains the PostgreSQL connection, TLS, pool, and session timeout
// settings.
type Database struct {
	Name                            string
	User                            string
	Password                        string
	Host                            string
	Port                            uint16
	SSLMode                         string
	SSLRootCert                     string
	TargetSessionAttrs              string
	MaxConns                        int32
	MinConns                        int32
	MaxConnLifetime                 time.Duration
	MaxConnIdleTime                 time.Duration
	HealthCheckPeriod               time.Duration
	StatementTimeout                time.Duration
	StatementTimeoutExplicit        bool
	LockTimeout                     time.Duration
	LockTimeoutExplicit             bool
	IdleInTransactionSessionTimeout time.Duration
}

// ValidateForMode validates PostgreSQL connection, TLS, pool, and session
// timeout invariants for the given deployment mode.
func (d Database) ValidateForMode(mode DeploymentMode) error {
	switch mode {
	case ModeDevelopment, ModeProduction:
	default:
		return fmt.Errorf("%s must be %s or %s", EnvDeploymentMode, ModeDevelopment, ModeProduction)
	}
	if !slices.Contains(allowedSSLModes, d.SSLMode) {
		return fmt.Errorf("%s must be one of: %s", EnvDBSSLMode, strings.Join(allowedSSLModes, ", "))
	}
	if mode == ModeProduction && !slices.Contains(productionSSLModes, d.SSLMode) {
		return fmt.Errorf("%s in production must be one of: %s", EnvDBSSLMode, strings.Join(productionSSLModes, ", "))
	}
	if d.SSLRootCert != "" {
		if err := validateCertPath(EnvDBSSLRootCert, d.SSLRootCert); err != nil {
			return err
		}
		if d.SSLMode == "disable" {
			return fmt.Errorf("%s cannot be set when %s is disable", EnvDBSSLRootCert, EnvDBSSLMode)
		}
	}
	if d.TargetSessionAttrs != "" && !slices.Contains(allowedTargetSessionAttrs, d.TargetSessionAttrs) {
		return fmt.Errorf("%s must be one of: %s", EnvDBTargetSessionAttrs, strings.Join(allowedTargetSessionAttrs, ", "))
	}
	if d.MaxConns < 0 {
		return fmt.Errorf("%s must be a positive integer", EnvDBMaxConns)
	}
	if d.MinConns < 0 {
		return fmt.Errorf("%s must not be negative", EnvDBMinConns)
	}
	if d.MaxConns > 0 && d.MinConns > d.MaxConns {
		return fmt.Errorf("%s must not exceed %s", EnvDBMinConns, EnvDBMaxConns)
	}
	if d.MaxConnLifetime < 0 {
		return fmt.Errorf("%s must be positive", EnvDBMaxConnLifetime)
	}
	if d.MaxConnIdleTime < 0 {
		return fmt.Errorf("%s must be positive", EnvDBMaxConnIdleTime)
	}
	if d.HealthCheckPeriod < 0 {
		return fmt.Errorf("%s must be positive", EnvDBHealthCheckPeriod)
	}
	if d.StatementTimeout < 0 {
		return fmt.Errorf("%s must not be negative", EnvDBStatementTimeout)
	}
	if d.LockTimeout < 0 {
		return fmt.Errorf("%s must not be negative", EnvDBLockTimeout)
	}
	if d.IdleInTransactionSessionTimeout < 0 {
		return fmt.Errorf("%s must not be negative", EnvDBIdleInTransactionSessionTimeout)
	}
	return nil
}

// Load reads and validates configuration from the process environment.
func Load() (Config, error) {
	return load(os.LookupEnv)
}

func load(getenv func(string) (string, bool)) (Config, error) {
	mode, err := loadDeploymentMode(getenv)
	if err != nil {
		return Config{}, err
	}

	values := make(map[string]string, len(requiredDatabaseKeys))
	missing := make([]string, 0, len(requiredDatabaseKeys))

	for _, key := range requiredDatabaseKeys {
		value, ok := getenv(key)
		if !ok || value == "" {
			missing = append(missing, key)
			continue
		}
		values[key] = value
	}
	if len(missing) > 0 {
		return Config{}, fmt.Errorf("missing required environment variables: %s", strings.Join(missing, ", "))
	}

	port, err := strconv.ParseUint(values[EnvDBPort], 10, 16)
	if err != nil || port == 0 {
		return Config{}, fmt.Errorf("%s must be an integer between 1 and 65535", EnvDBPort)
	}

	db := Database{
		Name:                            values[EnvDBName],
		User:                            values[EnvDBUser],
		Password:                        values[EnvDBPassword],
		Host:                            values[EnvDBHost],
		Port:                            uint16(port),
		SSLMode:                         strings.TrimSpace(values[EnvDBSSLMode]),
		TargetSessionAttrs:              defaultDBTargetSessionAttrs,
		MinConns:                        defaultDBMinConns,
		MaxConnLifetime:                 defaultDBMaxConnLifetime,
		MaxConnIdleTime:                 defaultDBMaxConnIdleTime,
		HealthCheckPeriod:               defaultDBHealthCheckPeriod,
		StatementTimeout:                defaultDBStatementTimeout,
		LockTimeout:                     defaultDBLockTimeout,
		IdleInTransactionSessionTimeout: defaultDBIdleInTxSessionTimeout,
	}

	if rawCert, ok := getenv(EnvDBSSLRootCert); ok {
		if strings.ContainsAny(rawCert, "\x00\r\n") {
			return Config{}, fmt.Errorf("%s must be a valid file path without control characters", EnvDBSSLRootCert)
		}
		trimmed := strings.TrimSpace(rawCert)
		if trimmed == "" {
			return Config{}, fmt.Errorf("%s must not be empty when set", EnvDBSSLRootCert)
		}
		db.SSLRootCert = trimmed
	}

	if rawAttrs, ok := getenv(EnvDBTargetSessionAttrs); ok {
		trimmed := strings.TrimSpace(rawAttrs)
		if trimmed == "" {
			return Config{}, fmt.Errorf("%s must not be empty when set", EnvDBTargetSessionAttrs)
		}
		db.TargetSessionAttrs = trimmed
	}

	if rawMax, ok := getenv(EnvDBMaxConns); ok {
		parsed, err := requiredPositiveInt32(EnvDBMaxConns, rawMax)
		if err != nil {
			return Config{}, err
		}
		db.MaxConns = parsed
	}

	minConnsExplicit := false
	if rawMin, ok := getenv(EnvDBMinConns); ok {
		parsed, err := nonNegativeInt32(EnvDBMinConns, rawMin)
		if err != nil {
			return Config{}, err
		}
		db.MinConns = parsed
		minConnsExplicit = true
	}
	if !minConnsExplicit && db.MaxConns > 0 && db.MinConns > db.MaxConns {
		db.MinConns = db.MaxConns
	}

	db.MaxConnLifetime, err = positiveDurationWithDefault(getenv, EnvDBMaxConnLifetime, db.MaxConnLifetime)
	if err != nil {
		return Config{}, err
	}
	db.MaxConnIdleTime, err = positiveDurationWithDefault(getenv, EnvDBMaxConnIdleTime, db.MaxConnIdleTime)
	if err != nil {
		return Config{}, err
	}
	db.HealthCheckPeriod, err = positiveDurationWithDefault(getenv, EnvDBHealthCheckPeriod, db.HealthCheckPeriod)
	if err != nil {
		return Config{}, err
	}
	_, db.StatementTimeoutExplicit = getenv(EnvDBStatementTimeout)
	db.StatementTimeout, err = nonNegativeDurationWithDefault(getenv, EnvDBStatementTimeout, db.StatementTimeout)
	if err != nil {
		return Config{}, err
	}
	_, db.LockTimeoutExplicit = getenv(EnvDBLockTimeout)
	db.LockTimeout, err = nonNegativeDurationWithDefault(getenv, EnvDBLockTimeout, db.LockTimeout)
	if err != nil {
		return Config{}, err
	}
	db.IdleInTransactionSessionTimeout, err = nonNegativeDurationWithDefault(getenv, EnvDBIdleInTransactionSessionTimeout, db.IdleInTransactionSessionTimeout)
	if err != nil {
		return Config{}, err
	}

	if err := db.ValidateForMode(mode); err != nil {
		return Config{}, err
	}

	return Config{
		Mode:     mode,
		Database: db,
	}, nil
}

func validateCertPath(key, path string) error {
	if strings.TrimSpace(path) == "" || strings.ContainsAny(path, "\x00\r\n") {
		return fmt.Errorf("%s must be a valid file path without control characters", key)
	}
	return nil
}

func requiredPositiveInt32(key, value string) (int32, error) {
	parsed, err := strconv.ParseInt(strings.TrimSpace(value), 10, 32)
	if err != nil || parsed <= 0 {
		return 0, fmt.Errorf("%s must be a positive 32-bit integer", key)
	}
	return int32(parsed), nil
}

func nonNegativeInt32(key, value string) (int32, error) {
	parsed, err := strconv.ParseInt(strings.TrimSpace(value), 10, 32)
	if err != nil || parsed < 0 {
		return 0, fmt.Errorf("%s must be a non-negative 32-bit integer", key)
	}
	return int32(parsed), nil
}

func nonNegativeDurationWithDefault(getenv func(string) (string, bool), key string, fallback time.Duration) (time.Duration, error) {
	value, ok := getenv(key)
	if !ok {
		return fallback, nil
	}
	trimmed := strings.TrimSpace(value)
	if trimmed == "" {
		return 0, fmt.Errorf("%s must be a non-negative duration", key)
	}
	if trimmed == "0" {
		return 0, nil
	}
	parsed, err := time.ParseDuration(trimmed)
	if err != nil || parsed < 0 {
		return 0, fmt.Errorf("%s must be a non-negative duration", key)
	}
	return parsed, nil
}
