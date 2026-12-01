package database

import (
	"context"
	"crypto/tls"
	"math"
	"strings"
	"testing"
	"time"

	"github.com/metamin44/hookflow/internal/platform/config"
)

func testDatabaseConfig() config.Database {
	return config.Database{
		Name:     "hookflow_dev",
		User:     "hookflow",
		Password: "unit-test-password",
		Host:     "127.0.0.1",
		Port:     5433,
		SSLMode:  "disable",
	}
}

func TestNewPoolConfig(t *testing.T) {
	cfg := testDatabaseConfig()

	poolConfig, err := NewPoolConfig(cfg)
	if err != nil {
		t.Fatalf("NewPoolConfig() error: %v", err)
	}

	if poolConfig.ConnConfig.Host != cfg.Host {
		t.Fatalf("host = %q, want %q", poolConfig.ConnConfig.Host, cfg.Host)
	}
	if poolConfig.ConnConfig.Port != cfg.Port {
		t.Fatalf("port = %d, want %d", poolConfig.ConnConfig.Port, cfg.Port)
	}
	if poolConfig.ConnConfig.Database != cfg.Name {
		t.Fatalf("database = %q, want %q", poolConfig.ConnConfig.Database, cfg.Name)
	}
	if poolConfig.ConnConfig.User != cfg.User {
		t.Fatalf("user = %q, want %q", poolConfig.ConnConfig.User, cfg.User)
	}
	if poolConfig.ConnConfig.Password != cfg.Password {
		t.Fatal("database password was not applied to the pool configuration")
	}
	if poolConfig.ConnConfig.TLSConfig != nil {
		t.Fatal("sslmode=disable unexpectedly produced a TLS configuration")
	}
	if poolConfig.MaxConns == 0 {
		t.Fatal("pgxpool default MaxConns was not applied")
	}
	if poolConfig.MinConns != 0 {
		t.Fatalf("MinConns = %d, want pgxpool default 0", poolConfig.MinConns)
	}
}

func TestPoolSizeValidation(t *testing.T) {
	if _, err := NewPoolWithSize(context.Background(), testDatabaseConfig(), -1); err == nil {
		t.Fatal("negative pool size accepted")
	}
	if _, err := NewPoolWithSize(context.Background(), testDatabaseConfig(), math.MaxInt32+1); err == nil {
		t.Fatal("pool size that overflows pgx int32 was accepted")
	}
}

func TestNewPoolConfigRequiresTLS(t *testing.T) {
	cfg := testDatabaseConfig()
	cfg.SSLMode = "require"

	poolConfig, err := NewPoolConfig(cfg)
	if err != nil {
		t.Fatalf("NewPoolConfig() error: %v", err)
	}
	if poolConfig.ConnConfig.TLSConfig == nil {
		t.Fatal("sslmode=require did not produce a TLS configuration")
	}
}

func TestNewConnConfig(t *testing.T) {
	cfg := testDatabaseConfig()

	connConfig, err := newConnConfig(cfg)
	if err != nil {
		t.Fatalf("newConnConfig() error: %v", err)
	}
	if connConfig.Host != cfg.Host || connConfig.Port != cfg.Port || connConfig.Database != cfg.Name || connConfig.User != cfg.User {
		t.Fatal("connection configuration does not match validated settings")
	}
	if connConfig.Password != cfg.Password {
		t.Fatal("database password was not applied to the connection configuration")
	}
}

func TestConnectionURLOmitsPassword(t *testing.T) {
	cfg := testDatabaseConfig()

	connectionString := connectionURL(cfg)
	if strings.Contains(connectionString, cfg.Password) {
		t.Fatal("connection URL contains the database password")
	}
	if !strings.Contains(connectionString, "sslmode=disable") {
		t.Fatal("connection URL does not include the SSL mode")
	}
}

func TestNewPoolConfigErrorDoesNotLeakPassword(t *testing.T) {
	cfg := testDatabaseConfig()
	cfg.SSLMode = "bogus"

	_, err := NewPoolConfig(cfg)
	if err == nil {
		t.Fatal("NewPoolConfig() accepted an invalid SSL mode")
	}
	if strings.Contains(err.Error(), cfg.Password) {
		t.Fatal("pool configuration error contains the database password")
	}
}

func TestNewConnConfigErrorDoesNotLeakPassword(t *testing.T) {
	cfg := testDatabaseConfig()
	cfg.SSLMode = "bogus"

	_, err := newConnConfig(cfg)
	if err == nil {
		t.Fatal("newConnConfig() accepted an invalid SSL mode")
	}
	if strings.Contains(err.Error(), cfg.Password) {
		t.Fatal("connection configuration error contains the database password")
	}
}

func TestNewPoolConfigAppliesSizingTimeoutsTLSFloorAndTargetSessionAttrs(t *testing.T) {
	cfg := testDatabaseConfig()
	cfg.SSLMode = "require"
	cfg.TargetSessionAttrs = "read-write"
	cfg.MaxConns = 12
	cfg.MinConns = 3
	cfg.MaxConnLifetime = 25 * time.Minute
	cfg.MaxConnIdleTime = 4 * time.Minute
	cfg.HealthCheckPeriod = 20 * time.Second
	cfg.StatementTimeout = 15 * time.Second
	cfg.LockTimeout = 3 * time.Second
	cfg.IdleInTransactionSessionTimeout = 20 * time.Second

	poolConfig, err := NewPoolConfig(cfg)
	if err != nil {
		t.Fatalf("NewPoolConfig() error: %v", err)
	}
	if poolConfig.MaxConns != 12 || poolConfig.MinConns != 3 {
		t.Fatalf("pool size = (%d, %d), want (12, 3)", poolConfig.MaxConns, poolConfig.MinConns)
	}
	if poolConfig.MaxConnLifetime != 25*time.Minute || poolConfig.MaxConnIdleTime != 4*time.Minute || poolConfig.HealthCheckPeriod != 20*time.Second {
		t.Fatalf("pool lifetimes = (%s, %s, %s)", poolConfig.MaxConnLifetime, poolConfig.MaxConnIdleTime, poolConfig.HealthCheckPeriod)
	}
	if poolConfig.ConnConfig.TLSConfig == nil || poolConfig.ConnConfig.TLSConfig.MinVersion < tls.VersionTLS12 {
		t.Fatalf("TLSConfig = %+v, want MinVersion >= TLS 1.2", poolConfig.ConnConfig.TLSConfig)
	}
	if got := poolConfig.ConnConfig.RuntimeParams["statement_timeout"]; got != "15000" {
		t.Fatalf("statement_timeout = %q, want 15000", got)
	}
	if got := poolConfig.ConnConfig.RuntimeParams["lock_timeout"]; got != "3000" {
		t.Fatalf("lock_timeout = %q, want 3000", got)
	}
	if got := poolConfig.ConnConfig.RuntimeParams["idle_in_transaction_session_timeout"]; got != "20000" {
		t.Fatalf("idle_in_transaction_session_timeout = %q, want 20000", got)
	}
	if !strings.Contains(connectionURL(cfg), "target_session_attrs=read-write") {
		t.Fatalf("connectionURL missing target_session_attrs: %s", connectionURL(cfg))
	}

	// Migrations (newConnConfig) must keep idle_in_transaction_session_timeout and TLS floor
	// while omitting short runtime statement_timeout and lock_timeout.
	connConfig, err := newConnConfig(cfg)
	if err != nil {
		t.Fatalf("newConnConfig() error: %v", err)
	}
	if connConfig.TLSConfig == nil || connConfig.TLSConfig.MinVersion < tls.VersionTLS12 {
		t.Fatalf("migration TLSConfig = %+v, want MinVersion >= TLS 1.2", connConfig.TLSConfig)
	}
	if _, ok := connConfig.RuntimeParams["statement_timeout"]; ok {
		t.Fatal("migration connConfig unexpectedly set statement_timeout")
	}
	if _, ok := connConfig.RuntimeParams["lock_timeout"]; ok {
		t.Fatal("migration connConfig unexpectedly set lock_timeout")
	}
	if got := connConfig.RuntimeParams["idle_in_transaction_session_timeout"]; got != "20000" {
		t.Fatalf("migration idle_in_transaction_session_timeout = %q, want 20000", got)
	}
}

func TestMigrationAndRuntimeTimeoutOverrides(t *testing.T) {
	t.Run("migration omits default timeouts when env vars are unset", func(t *testing.T) {
		cfg := testDatabaseConfig()
		cfg.StatementTimeout = 30 * time.Second
		cfg.StatementTimeoutExplicit = false
		cfg.LockTimeout = 5 * time.Second
		cfg.LockTimeoutExplicit = false
		cfg.IdleInTransactionSessionTimeout = 30 * time.Second

		connConfig, err := newConnConfig(cfg)
		if err != nil {
			t.Fatalf("newConnConfig() error: %v", err)
		}
		if _, ok := connConfig.RuntimeParams["statement_timeout"]; ok {
			t.Fatalf("unexpected statement_timeout on default migration conn: %q", connConfig.RuntimeParams["statement_timeout"])
		}
		if _, ok := connConfig.RuntimeParams["lock_timeout"]; ok {
			t.Fatalf("unexpected lock_timeout on default migration conn: %q", connConfig.RuntimeParams["lock_timeout"])
		}
		if got := connConfig.RuntimeParams["idle_in_transaction_session_timeout"]; got != "30000" {
			t.Fatalf("idle_in_transaction_session_timeout = %q, want 30000", got)
		}
	})

	t.Run("migration applies explicitly configured positive timeouts", func(t *testing.T) {
		cfg := testDatabaseConfig()
		cfg.StatementTimeout = 120 * time.Second
		cfg.StatementTimeoutExplicit = true
		cfg.LockTimeout = 15 * time.Second
		cfg.LockTimeoutExplicit = true
		cfg.IdleInTransactionSessionTimeout = 30 * time.Second

		connConfig, err := newConnConfig(cfg)
		if err != nil {
			t.Fatalf("newConnConfig() error: %v", err)
		}
		if got := connConfig.RuntimeParams["statement_timeout"]; got != "120000" {
			t.Fatalf("statement_timeout = %q, want 120000", got)
		}
		if got := connConfig.RuntimeParams["lock_timeout"]; got != "15000" {
			t.Fatalf("lock_timeout = %q, want 15000", got)
		}
	})

	t.Run("migration treats explicit zero timeouts as disabled", func(t *testing.T) {
		cfg := testDatabaseConfig()
		cfg.StatementTimeout = 0
		cfg.StatementTimeoutExplicit = true
		cfg.LockTimeout = 0
		cfg.LockTimeoutExplicit = true

		connConfig, err := newConnConfig(cfg)
		if err != nil {
			t.Fatalf("newConnConfig() error: %v", err)
		}
		if _, ok := connConfig.RuntimeParams["statement_timeout"]; ok {
			t.Fatalf("explicit zero statement_timeout should remain disabled, got %q", connConfig.RuntimeParams["statement_timeout"])
		}
		if _, ok := connConfig.RuntimeParams["lock_timeout"]; ok {
			t.Fatalf("explicit zero lock_timeout should remain disabled, got %q", connConfig.RuntimeParams["lock_timeout"])
		}
	})

	t.Run("runtime pool retains defaults and honors explicit zero", func(t *testing.T) {
		defaultsCfg := testDatabaseConfig()
		defaultsCfg.StatementTimeout = 30 * time.Second
		defaultsCfg.LockTimeout = 5 * time.Second
		defaultsCfg.IdleInTransactionSessionTimeout = 30 * time.Second

		poolConfig, err := NewPoolConfig(defaultsCfg)
		if err != nil {
			t.Fatalf("NewPoolConfig(defaults) error: %v", err)
		}
		if got := poolConfig.ConnConfig.RuntimeParams["statement_timeout"]; got != "30000" {
			t.Fatalf("runtime statement_timeout = %q, want 30000", got)
		}
		if got := poolConfig.ConnConfig.RuntimeParams["lock_timeout"]; got != "5000" {
			t.Fatalf("runtime lock_timeout = %q, want 5000", got)
		}

		zeroCfg := defaultsCfg
		zeroCfg.StatementTimeout = 0
		zeroCfg.StatementTimeoutExplicit = true
		zeroCfg.LockTimeout = 0
		zeroCfg.LockTimeoutExplicit = true

		zeroPoolConfig, err := NewPoolConfig(zeroCfg)
		if err != nil {
			t.Fatalf("NewPoolConfig(zero) error: %v", err)
		}
		if _, ok := zeroPoolConfig.ConnConfig.RuntimeParams["statement_timeout"]; ok {
			t.Fatalf("runtime explicit zero statement_timeout should be disabled, got %q", zeroPoolConfig.ConnConfig.RuntimeParams["statement_timeout"])
		}
		if _, ok := zeroPoolConfig.ConnConfig.RuntimeParams["lock_timeout"]; ok {
			t.Fatalf("runtime explicit zero lock_timeout should be disabled, got %q", zeroPoolConfig.ConnConfig.RuntimeParams["lock_timeout"])
		}
	})
}

func TestPoolStatNilClosedSafetyAndIdempotentClose(t *testing.T) {
	var nilPool *Pool
	if got := nilPool.Stat(); got != nil {
		t.Fatalf("(*Pool)(nil).Stat() = %v, want nil", got)
	}
	nilPool.Close()

	emptyPool := &Pool{}
	if got := emptyPool.Stat(); got != nil {
		t.Fatalf("empty Pool.Stat() = %v, want nil", got)
	}
	emptyPool.Close()
	emptyPool.Close()
	if got := emptyPool.Stat(); got != nil {
		t.Fatalf("closed Pool.Stat() = %v, want nil", got)
	}
}
