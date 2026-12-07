//go:build integration

package database

import (
	"context"
	"testing"
	"time"

	"github.com/metamin44/hookflow/internal/platform/config"
)

func integrationConfig(t *testing.T) config.Database {
	t.Helper()

	cfg, err := config.Load()
	if err != nil {
		t.Skipf("integration database configuration unavailable: %v", err)
	}
	return cfg.Database
}

func TestPoolIntegration(t *testing.T) {
	dbcfg := integrationConfig(t)

	ctx, cancel := context.WithTimeout(context.Background(), 15*time.Second)
	defer cancel()

	pool, err := NewPool(ctx, dbcfg)
	if err != nil {
		t.Fatalf("NewPool() error: %v", err)
	}
	defer pool.Close()

	wantVersion := latestMigrationVersion(t)
	var version uint
	var dirty bool
	if err := pool.Raw().QueryRow(ctx, "SELECT version, dirty FROM schema_migrations LIMIT 1").Scan(&version, &dirty); err != nil {
		t.Fatalf("read schema_migrations: %v", err)
	}
	if version != wantVersion || dirty {
		t.Fatalf("migration state = (version %d, dirty %t), want (%d, false)", version, dirty, wantVersion)
	}

	var tableCount int
	if err := pool.Raw().QueryRow(ctx, "SELECT count(*) FROM information_schema.tables WHERE table_schema = 'public' AND table_name NOT IN ('schema_migrations', 'schema_lock')").Scan(&tableCount); err != nil {
		t.Fatalf("count application tables: %v", err)
	}
	if tableCount != 18 {
		t.Fatalf("application table count = %d, want 18", tableCount)
	}

	// Verify PostgreSQL session timeouts configured via RuntimeParams are active.
	var stmtTimeout, lockTimeout, idleTxTimeout string
	if err := pool.Raw().QueryRow(ctx,
		`SELECT current_setting('statement_timeout'),
		        current_setting('lock_timeout'),
		        current_setting('idle_in_transaction_session_timeout')`,
	).Scan(&stmtTimeout, &lockTimeout, &idleTxTimeout); err != nil {
		t.Fatalf("read session timeouts: %v", err)
	}
	if dbcfg.StatementTimeout > 0 && stmtTimeout == "0" {
		t.Fatalf("statement_timeout = %q, want non-zero", stmtTimeout)
	}
	if dbcfg.LockTimeout > 0 && lockTimeout == "0" {
		t.Fatalf("lock_timeout = %q, want non-zero", lockTimeout)
	}
	if dbcfg.IdleInTransactionSessionTimeout > 0 && idleTxTimeout == "0" {
		t.Fatalf("idle_in_transaction_session_timeout = %q, want non-zero", idleTxTimeout)
	}
}
