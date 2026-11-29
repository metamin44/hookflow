package config

import (
	"strings"
	"testing"
	"time"
)

func baseEnv() map[string]string {
	return map[string]string{
		EnvDeploymentMode: string(ModeDevelopment),
		EnvDBName:         "hookflow_dev",
		EnvDBUser:         "hookflow",
		EnvDBPassword:     "unit-test-password",
		EnvDBHost:         "127.0.0.1",
		EnvDBPort:         "5433",
		EnvDBSSLMode:      "disable",
	}
}

func lookupFrom(env map[string]string) func(string) (string, bool) {
	return func(key string) (string, bool) {
		value, ok := env[key]
		return value, ok
	}
}

func TestLoadValid(t *testing.T) {
	cfg, err := load(lookupFrom(baseEnv()))
	if err != nil {
		t.Fatalf("load() error: %v", err)
	}

	if cfg.Database.Name != "hookflow_dev" {
		t.Fatalf("database name = %q", cfg.Database.Name)
	}
	if cfg.Database.User != "hookflow" {
		t.Fatalf("database user = %q", cfg.Database.User)
	}
	if cfg.Database.Password != "unit-test-password" {
		t.Fatal("database password was not loaded")
	}
	if cfg.Database.Host != "127.0.0.1" {
		t.Fatalf("database host = %q", cfg.Database.Host)
	}
	if cfg.Database.Port != 5433 {
		t.Fatalf("database port = %d", cfg.Database.Port)
	}
	if cfg.Database.SSLMode != "disable" {
		t.Fatalf("database ssl mode = %q", cfg.Database.SSLMode)
	}
}

func TestLoadReadsEnvironment(t *testing.T) {
	for key, value := range baseEnv() {
		t.Setenv(key, value)
	}

	cfg, err := Load()
	if err != nil {
		t.Fatalf("Load() error: %v", err)
	}
	if cfg.Database.Port != 5433 {
		t.Fatalf("database port = %d", cfg.Database.Port)
	}
}

func TestLoadMissingRequired(t *testing.T) {
	for _, key := range requiredDatabaseKeys {
		t.Run(key, func(t *testing.T) {
			env := baseEnv()
			delete(env, key)

			_, err := load(lookupFrom(env))
			if err == nil {
				t.Fatalf("load() succeeded with %s missing", key)
			}
			if !strings.Contains(err.Error(), key) {
				t.Fatalf("error does not identify %s: %v", key, err)
			}
		})
	}
}

func TestLoadMultipleMissing(t *testing.T) {
	env := baseEnv()
	delete(env, EnvDBUser)
	delete(env, EnvDBPassword)

	_, err := load(lookupFrom(env))
	if err == nil {
		t.Fatal("load() succeeded with required values missing")
	}
	if !strings.Contains(err.Error(), EnvDBUser) || !strings.Contains(err.Error(), EnvDBPassword) {
		t.Fatalf("error does not identify both missing variables: %v", err)
	}
}

func TestLoadEmptyRequiredValue(t *testing.T) {
	env := baseEnv()
	env[EnvDBName] = ""

	_, err := load(lookupFrom(env))
	if err == nil {
		t.Fatal("load() succeeded with an empty required value")
	}
	if !strings.Contains(err.Error(), EnvDBName) {
		t.Fatalf("error does not identify %s: %v", EnvDBName, err)
	}
}

func TestLoadInvalidPort(t *testing.T) {
	tests := []string{
		"not-a-number",
		"-1",
		"0",
		"65536",
	}

	for _, value := range tests {
		t.Run(value, func(t *testing.T) {
			env := baseEnv()
			env[EnvDBPort] = value

			_, err := load(lookupFrom(env))
			if err == nil {
				t.Fatal("load() succeeded with an invalid port")
			}
			if !strings.Contains(err.Error(), EnvDBPort) {
				t.Fatalf("error does not identify %s: %v", EnvDBPort, err)
			}
		})
	}
}

func TestLoadPortBoundaries(t *testing.T) {
	for _, value := range []string{"1", "65535"} {
		t.Run(value, func(t *testing.T) {
			env := baseEnv()
			env[EnvDBPort] = value

			if _, err := load(lookupFrom(env)); err != nil {
				t.Fatalf("load() rejected valid port %s: %v", value, err)
			}
		})
	}
}

func TestLoadInvalidSSLMode(t *testing.T) {
	env := baseEnv()
	env[EnvDBSSLMode] = "bogus"

	_, err := load(lookupFrom(env))
	if err == nil {
		t.Fatal("load() succeeded with an invalid SSL mode")
	}
	if !strings.Contains(err.Error(), EnvDBSSLMode) {
		t.Fatalf("error does not identify %s: %v", EnvDBSSLMode, err)
	}
	for _, mode := range allowedSSLModes {
		if !strings.Contains(err.Error(), mode) {
			t.Fatalf("error does not list supported SSL mode %q: %v", mode, err)
		}
	}
}

func TestLoadSupportedSSLModes(t *testing.T) {
	for _, mode := range allowedSSLModes {
		t.Run(mode, func(t *testing.T) {
			env := baseEnv()
			env[EnvDBSSLMode] = mode

			cfg, err := load(lookupFrom(env))
			if err != nil {
				t.Fatalf("load() rejected supported SSL mode %q: %v", mode, err)
			}
			if cfg.Database.SSLMode != mode {
				t.Fatalf("database ssl mode = %q, want %q", cfg.Database.SSLMode, mode)
			}
		})
	}
}

func TestLoadErrorDoesNotLeakPassword(t *testing.T) {
	env := baseEnv()
	env[EnvDBPassword] = "unit-test-secret-do-not-log"
	env[EnvDBPort] = "not-a-port"

	_, err := load(lookupFrom(env))
	if err == nil {
		t.Fatal("load() succeeded with an invalid port")
	}
	if strings.Contains(err.Error(), env[EnvDBPassword]) {
		t.Fatal("configuration error contains the database password")
	}
}

func TestLoadRequiresExplicitDeploymentMode(t *testing.T) {
	for _, value := range []string{"", "staging"} {
		t.Run("mode_"+value, func(t *testing.T) {
			env := baseEnv()
			if value == "" {
				delete(env, EnvDeploymentMode)
			} else {
				env[EnvDeploymentMode] = value
			}
			_, err := load(lookupFrom(env))
			if err == nil || !strings.Contains(err.Error(), EnvDeploymentMode) {
				t.Fatalf("load() error = %v, want %s error", err, EnvDeploymentMode)
			}
		})
	}
}

func TestLoadProductionSSLModePolicy(t *testing.T) {
	for _, sslMode := range []string{"disable", "allow", "prefer"} {
		t.Run("reject_"+sslMode, func(t *testing.T) {
			env := baseEnv()
			env[EnvDeploymentMode] = string(ModeProduction)
			env[EnvDBSSLMode] = sslMode
			if _, err := load(lookupFrom(env)); err == nil {
				t.Fatalf("production accepted insecure sslmode %q", sslMode)
			}
		})
	}
	for _, sslMode := range productionSSLModes {
		t.Run("accept_"+sslMode, func(t *testing.T) {
			env := baseEnv()
			env[EnvDeploymentMode] = string(ModeProduction)
			env[EnvDBSSLMode] = sslMode
			cfg, err := load(lookupFrom(env))
			if err != nil {
				t.Fatalf("production rejected sslmode %q: %v", sslMode, err)
			}
			if cfg.Mode != ModeProduction || cfg.Database.SSLMode != sslMode {
				t.Fatalf("got mode=%q sslmode=%q", cfg.Mode, cfg.Database.SSLMode)
			}
		})
	}
}

func TestLoadDatabasePoolTimeoutsAndTLSOptions(t *testing.T) {
	cfg, err := load(lookupFrom(baseEnv()))
	if err != nil {
		t.Fatalf("load() defaults error: %v", err)
	}
	if cfg.Database.TargetSessionAttrs != "read-write" ||
		cfg.Database.MinConns != 2 ||
		cfg.Database.MaxConnLifetime != 30*time.Minute ||
		cfg.Database.MaxConnIdleTime != 5*time.Minute ||
		cfg.Database.HealthCheckPeriod != 30*time.Second ||
		cfg.Database.StatementTimeout != 30*time.Second ||
		cfg.Database.StatementTimeoutExplicit ||
		cfg.Database.LockTimeout != 5*time.Second ||
		cfg.Database.LockTimeoutExplicit ||
		cfg.Database.IdleInTransactionSessionTimeout != 30*time.Second {
		t.Fatalf("unexpected database defaults: %+v", cfg.Database)
	}

	env := baseEnv()
	env[EnvDeploymentMode] = string(ModeProduction)
	env[EnvDBSSLMode] = "verify-full"
	env[EnvDBSSLRootCert] = "/etc/ssl/certs/pg-ca.pem"
	env[EnvDBTargetSessionAttrs] = "primary"
	env[EnvDBMaxConns] = "16"
	env[EnvDBMinConns] = "4"
	env[EnvDBMaxConnLifetime] = "45m"
	env[EnvDBMaxConnIdleTime] = "10m"
	env[EnvDBHealthCheckPeriod] = "15s"
	env[EnvDBStatementTimeout] = "0"
	env[EnvDBLockTimeout] = "2s"
	env[EnvDBIdleInTransactionSessionTimeout] = "20s"
	cfg, err = load(lookupFrom(env))
	if err != nil {
		t.Fatalf("load() overrides error: %v", err)
	}
	if cfg.Database.SSLRootCert != "/etc/ssl/certs/pg-ca.pem" ||
		cfg.Database.TargetSessionAttrs != "primary" ||
		cfg.Database.MaxConns != 16 || cfg.Database.MinConns != 4 ||
		cfg.Database.StatementTimeout != 0 || !cfg.Database.StatementTimeoutExplicit ||
		cfg.Database.LockTimeout != 2*time.Second || !cfg.Database.LockTimeoutExplicit ||
		cfg.Database.IdleInTransactionSessionTimeout != 20*time.Second {
		t.Fatalf("unexpected database overrides: %+v", cfg.Database)
	}

	// Default MinConns clamps to MaxConns when MaxConns=1 and MinConns is unset.
	clampEnv := baseEnv()
	clampEnv[EnvDBMaxConns] = "1"
	clamped, err := load(lookupFrom(clampEnv))
	if err != nil {
		t.Fatalf("load() with MaxConns=1 error: %v", err)
	}
	if clamped.Database.MinConns != 1 {
		t.Fatalf("MinConns = %d, want 1", clamped.Database.MinConns)
	}

	// Explicit MinConns > MaxConns fails closed.
	badMin := baseEnv()
	badMin[EnvDBMaxConns] = "4"
	badMin[EnvDBMinConns] = "5"
	if _, err := load(lookupFrom(badMin)); err == nil {
		t.Fatal("accepted MinConns > MaxConns")
	}

	// SSLRootCert with sslmode=disable fails closed.
	badCert := baseEnv()
	badCert[EnvDBSSLRootCert] = "/etc/ssl/ca.pem"
	if _, err := load(lookupFrom(badCert)); err == nil {
		t.Fatal("accepted SSLRootCert with sslmode=disable")
	}

	// Invalid target_session_attrs and negative timeouts fail closed.
	badAttrs := baseEnv()
	badAttrs[EnvDBTargetSessionAttrs] = "invalid"
	if _, err := load(lookupFrom(badAttrs)); err == nil {
		t.Fatal("accepted invalid target_session_attrs")
	}
	badTimeout := baseEnv()
	badTimeout[EnvDBStatementTimeout] = "-1s"
	if _, err := load(lookupFrom(badTimeout)); err == nil {
		t.Fatal("accepted negative statement_timeout")
	}
}
