//go:build integration

package database

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"errors"
	"os"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/golang-migrate/migrate/v4"
	pgmigrate "github.com/golang-migrate/migrate/v4/database/postgres"
	filesource "github.com/golang-migrate/migrate/v4/source/file"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/jackc/pgx/v5/stdlib"
)

func latestMigrationVersion(t *testing.T) uint {
	t.Helper()
	dir, err := ResolveMigrationsDir("")
	if err != nil {
		t.Fatalf("ResolveMigrationsDir() error: %v", err)
	}
	entries, err := os.ReadDir(dir)
	if err != nil {
		t.Fatalf("ReadDir(%s) error: %v", dir, err)
	}
	ups := make(map[uint]bool)
	downs := make(map[uint]bool)
	var maxVersion uint
	for _, entry := range entries {
		if entry.IsDir() {
			continue
		}
		name := entry.Name()
		isUp := strings.HasSuffix(name, ".up.sql")
		isDown := strings.HasSuffix(name, ".down.sql")
		if !isUp && !isDown {
			continue
		}
		prefix, _, ok := strings.Cut(name, "_")
		if !ok {
			t.Fatalf("unexpected migration filename: %s", name)
		}
		parsed, err := strconv.ParseUint(prefix, 10, 32)
		if err != nil || parsed == 0 {
			t.Fatalf("invalid migration version in %s: %v", name, err)
		}
		ver := uint(parsed)
		if isUp {
			ups[ver] = true
			if ver > maxVersion {
				maxVersion = ver
			}
		} else {
			downs[ver] = true
		}
	}
	if len(ups) == 0 || len(ups) != len(downs) {
		t.Fatalf("migration pair mismatch: up=%d down=%d", len(ups), len(downs))
	}
	for ver := range ups {
		if !downs[ver] {
			t.Fatalf("migration %d missing matching down file", ver)
		}
	}
	return maxVersion
}

func TestMigrationRunnerIntegration(t *testing.T) {
	dbcfg := integrationConfig(t)
	wantVersion := latestMigrationVersion(t)

	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()

	runner, err := NewRunner(ctx, dbcfg, "")
	if err != nil {
		t.Fatalf("NewRunner() error: %v", err)
	}
	defer func() {
		if closeErr := runner.Close(); closeErr != nil {
			t.Errorf("Close() error: %v", closeErr)
		}
	}()

	version, dirty, err := runner.Version()
	if err != nil {
		t.Fatalf("Version() error: %v", err)
	}
	if version != wantVersion || dirty {
		t.Fatalf("migration state = (version %d, dirty %t), want (%d, false)", version, dirty, wantVersion)
	}

	changed, err := runner.Up()
	if err != nil {
		t.Fatalf("Up() error: %v", err)
	}
	if changed {
		t.Fatalf("Up() applied migrations unexpectedly; the database should already be at version %d", wantVersion)
	}
}

func TestMigration0015IndexesConstraintAndNonPublicSchemaIntegration(t *testing.T) {
	dbcfg := integrationConfig(t)
	wantVersion := latestMigrationVersion(t)
	if wantVersion < 15 {
		t.Fatalf("expected at least 15 migrations, got %d", wantVersion)
	}

	ctx, cancel := context.WithTimeout(context.Background(), 60*time.Second)
	defer cancel()

	pool, err := NewPool(ctx, dbcfg)
	if err != nil {
		t.Fatalf("NewPool() error: %v", err)
	}
	t.Cleanup(pool.Close)

	// 1. Verify all four migration 0015 indexes exist on public schema.
	wantIndexes := []string{
		"idx_outbox_publishing_locked",
		"idx_deliveries_live_created",
		"idx_deliveries_org_endpoint_completed",
		"idx_outbox_published_created",
	}
	assertSchemaIndexes(t, ctx, pool.Raw(), "public", wantIndexes, true)

	// 2. Verify stricter chk_org_subs_period NULL handling inside a rolled-back transaction.
	verifyPeriodConstraint(t, ctx, pool.Raw())

	// 3. Apply all migrations in a non-public schema and prove idem_assert_linked(),
	// migration 0015 invalid-row guard, 0015 down/up rollback, and full down/up.
	var suffix [6]byte
	if _, err := rand.Read(suffix[:]); err != nil {
		t.Fatalf("generate schema suffix: %v", err)
	}
	schemaName := "hookflow_nonpub_" + hex.EncodeToString(suffix[:])
	quotedSchema := pgx.Identifier{schemaName}.Sanitize()

	if _, err := pool.Raw().Exec(ctx, "CREATE SCHEMA "+quotedSchema); err != nil {
		t.Fatalf("create isolated schema %s: %v", schemaName, err)
	}
	t.Cleanup(func() {
		cleanCtx, cleanCancel := context.WithTimeout(context.Background(), 15*time.Second)
		defer cleanCancel()
		if _, err := pool.Raw().Exec(cleanCtx, "DROP SCHEMA IF EXISTS "+quotedSchema+" CASCADE"); err != nil {
			t.Errorf("drop isolated schema %s: %v", schemaName, err)
		}
	})

	dir, err := ResolveMigrationsDir("")
	if err != nil {
		t.Fatalf("ResolveMigrationsDir() error: %v", err)
	}
	sourceURL, err := migrationSourceURL(dir)
	if err != nil {
		t.Fatalf("migrationSourceURL() error: %v", err)
	}
	src, err := new(filesource.File).Open(sourceURL)
	if err != nil {
		t.Fatalf("open migration source: %v", err)
	}
	connCfg, err := newConnConfig(dbcfg)
	if err != nil {
		_ = src.Close()
		t.Fatalf("newConnConfig() error: %v", err)
	}
	connCfg.RuntimeParams["search_path"] = schemaName

	sqlDB := stdlib.OpenDB(*connCfg)
	if err := sqlDB.PingContext(ctx); err != nil {
		_ = sqlDB.Close()
		_ = src.Close()
		t.Fatalf("ping schema db: %v", err)
	}
	driver, err := pgmigrate.WithInstance(sqlDB, &pgmigrate.Config{SchemaName: schemaName})
	if err != nil {
		_ = sqlDB.Close()
		_ = src.Close()
		t.Fatalf("WithInstance(%s) error: %v", schemaName, err)
	}
	m, err := migrate.NewWithInstance("file", src, "postgres", driver)
	if err != nil {
		_ = driver.Close()
		_ = src.Close()
		t.Fatalf("NewWithInstance(%s) error: %v", schemaName, err)
	}
	defer func() {
		sErr, dErr := m.Close()
		if closeErr := errors.Join(sErr, dErr); closeErr != nil {
			t.Errorf("close schema migrator: %v", closeErr)
		}
	}()

	if err := m.Up(); err != nil {
		t.Fatalf("schema %s Up() error: %v", schemaName, err)
	}
	ver, dirty, err := m.Version()
	if err != nil || ver != wantVersion || dirty {
		t.Fatalf("schema %s Version() = (%d, %t, %v), want (%d, false, nil)", schemaName, ver, dirty, err, wantVersion)
	}
	assertSchemaIndexes(t, ctx, pool.Raw(), schemaName, wantIndexes, true)

	// Open a pgxpool scoped exclusively to schemaName (public NOT on search_path).
	poolCfg, err := NewPoolConfig(dbcfg)
	if err != nil {
		t.Fatalf("NewPoolConfig() error: %v", err)
	}
	poolCfg.ConnConfig.RuntimeParams["search_path"] = schemaName
	schemaPool, err := pgxpool.NewWithConfig(ctx, poolCfg)
	if err != nil {
		t.Fatalf("pgxpool.NewWithConfig(%s) error: %v", schemaName, err)
	}
	defer schemaPool.Close()

	// Prove idem_assert_linked() works in the non-public schema across all 3 paths.
	verifyIdemTriggerInSchema(t, ctx, schemaPool)

	// Prove migration 0015 down removes the 4 indexes and up fails closed on an invalid row.
	if err := m.Migrate(14); err != nil {
		t.Fatalf("schema %s Migrate(14) error: %v", schemaName, err)
	}
	ver, dirty, err = m.Version()
	if err != nil || ver != 14 || dirty {
		t.Fatalf("schema %s Version() after Migrate(14) = (%d, %t, %v), want (14, false, nil)", schemaName, ver, dirty, err)
	}
	assertSchemaIndexes(t, ctx, pool.Raw(), schemaName, wantIndexes, false)

	// Under version 14, (NULL, now()) bypasses chk_org_subs_period.
	badOrgID := "019a0000-0000-7000-8000-000000000101"
	badSubID := "019a0000-0000-7000-8000-000000000102"
	if _, err := schemaPool.Exec(ctx,
		`INSERT INTO organizations (id, name, status) VALUES ($1::uuid, 'bad-period-org', 'active')`,
		badOrgID,
	); err != nil {
		t.Fatalf("seed org for invalid-row guard: %v", err)
	}
	if _, err := schemaPool.Exec(ctx,
		`INSERT INTO organization_subscriptions (id, organization_id, plan, status, current_period_start, current_period_end)
		 VALUES ($1::uuid, $2::uuid, 'pro', 'active', NULL, now() + interval '1 day')`,
		badSubID, badOrgID,
	); err != nil {
		t.Fatalf("seed legacy invalid period row under v14: %v", err)
	}
	if err := m.Up(); err == nil {
		t.Fatal("migration 0015 Up() succeeded despite invalid organization_subscriptions period row")
	}
	// Confirm the invalid row was NOT silently deleted or rewritten.
	var stillNullStart bool
	if err := schemaPool.QueryRow(ctx,
		`SELECT current_period_start IS NULL AND current_period_end IS NOT NULL
		   FROM organization_subscriptions WHERE id = $1::uuid`,
		badSubID,
	).Scan(&stillNullStart); err != nil || !stillNullStart {
		t.Fatalf("invalid row was mutated or missing after failed 0015 Up(): stillNullStart=%t err=%v", stillNullStart, err)
	}

	// Recover dirty test schema, remove the synthetic invalid row, and prove 0015 Up() + full down/up.
	if err := m.Force(14); err != nil {
		t.Fatalf("Force(14) on isolated test schema: %v", err)
	}
	if _, err := schemaPool.Exec(ctx, `DELETE FROM organizations WHERE id = $1::uuid`, badOrgID); err != nil {
		t.Fatalf("cleanup invalid-row org: %v", err)
	}
	if err := m.Up(); err != nil {
		t.Fatalf("schema %s clean Up() after removing invalid row: %v", schemaName, err)
	}
	assertSchemaIndexes(t, ctx, pool.Raw(), schemaName, wantIndexes, true)

	// Prove full down all -> up all inside the isolated schema.
	if err := m.Steps(-int(wantVersion)); err != nil {
		t.Fatalf("schema %s full Steps(-%d) error: %v", schemaName, wantVersion, err)
	}
	if _, _, err := m.Version(); !errors.Is(err, migrate.ErrNilVersion) {
		t.Fatalf("schema %s Version() after full down = %v, want migrate.ErrNilVersion", schemaName, err)
	}
	if err := m.Up(); err != nil {
		t.Fatalf("schema %s re-Up() after full down error: %v", schemaName, err)
	}
	ver, dirty, err = m.Version()
	if err != nil || ver != wantVersion || dirty {
		t.Fatalf("schema %s final Version() = (%d, %t, %v), want (%d, false, nil)", schemaName, ver, dirty, err, wantVersion)
	}
}

func assertSchemaIndexes(t *testing.T, ctx context.Context, pool *pgxpool.Pool, schema string, indexes []string, wantPresent bool) {
	t.Helper()
	for _, idx := range indexes {
		var exists bool
		if err := pool.QueryRow(ctx,
			`SELECT EXISTS (SELECT 1 FROM pg_indexes WHERE schemaname = $1 AND indexname = $2)`,
			schema, idx,
		).Scan(&exists); err != nil {
			t.Fatalf("check index %s.%s: %v", schema, idx, err)
		}
		if exists != wantPresent {
			t.Fatalf("index %s.%s exists=%t, want %t", schema, idx, exists, wantPresent)
		}
	}
}

func verifyPeriodConstraint(t *testing.T, ctx context.Context, pool *pgxpool.Pool) {
	t.Helper()
	tx, err := pool.Begin(ctx)
	if err != nil {
		t.Fatalf("begin period constraint tx: %v", err)
	}
	defer func() { _ = tx.Rollback(ctx) }()

	orgID := "019a0000-0000-7000-8000-000000000201"
	if _, err := tx.Exec(ctx,
		`INSERT INTO organizations (id, name, status) VALUES ($1::uuid, 'period-check-org', 'active')`,
		orgID,
	); err != nil {
		t.Fatalf("insert test org: %v", err)
	}

	now := time.Now().UTC().Truncate(time.Microsecond)
	later := now.Add(24 * time.Hour)

	cases := []struct {
		name    string
		id      string
		status  string
		start   *time.Time
		end     *time.Time
		wantErr bool
	}{
		{"null start and null end allowed", "019a0000-0000-7000-8000-000000000202", "canceled", nil, nil, false},
		{"non-null start and null end allowed", "019a0000-0000-7000-8000-000000000203", "canceled", &now, nil, false},
		{"valid range allowed", "019a0000-0000-7000-8000-000000000204", "canceled", &now, &later, false},
		{"null start with non-null end rejected", "019a0000-0000-7000-8000-000000000205", "canceled", nil, &later, true},
		{"end equal to start rejected", "019a0000-0000-7000-8000-000000000206", "canceled", &now, &now, true},
		{"end before start rejected", "019a0000-0000-7000-8000-000000000207", "canceled", &later, &now, true},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			if _, err := tx.Exec(ctx, `SAVEPOINT period_case`); err != nil {
				t.Fatalf("savepoint: %v", err)
			}
			_, err := tx.Exec(ctx,
				`INSERT INTO organization_subscriptions
				     (id, organization_id, plan, status, current_period_start, current_period_end)
				 VALUES ($1::uuid, $2::uuid, 'pro', $3, $4::timestamptz, $5::timestamptz)`,
				tc.id, orgID, tc.status, tc.start, tc.end,
			)
			if tc.wantErr {
				var pgErr *pgconn.PgError
				if !errors.As(err, &pgErr) || pgErr.Code != "23514" || pgErr.ConstraintName != "chk_org_subs_period" {
					t.Fatalf("insert err = %v, want SQLSTATE 23514 on chk_org_subs_period", err)
				}
			} else if err != nil {
				t.Fatalf("insert valid period row failed: %v", err)
			}
			if _, err := tx.Exec(ctx, `ROLLBACK TO SAVEPOINT period_case`); err != nil {
				t.Fatalf("rollback savepoint: %v", err)
			}
		})
	}
}

func verifyIdemTriggerInSchema(t *testing.T, ctx context.Context, schemaPool *pgxpool.Pool) {
	t.Helper()
	orgID := "019a0000-0000-7000-8000-000000000301"
	eventID := "019a0000-0000-7000-8000-000000000302"
	hash := make([]byte, 32)
	hash[0] = 0x42

	if _, err := schemaPool.Exec(ctx,
		`INSERT INTO organizations (id, name, status) VALUES ($1::uuid, 'nonpub-org', 'active')`,
		orgID,
	); err != nil {
		t.Fatalf("seed non-public org: %v", err)
	}
	if _, err := schemaPool.Exec(ctx,
		`INSERT INTO events (id, organization_id, type, payload, destination_count, received_at, expires_at)
		 VALUES ($1::uuid, $2::uuid, 'order.created', '{"ok":true}'::jsonb, 0, now(), now() + interval '1 day')`,
		eventID, orgID,
	); err != nil {
		t.Fatalf("seed non-public event: %v", err)
	}

	// Case 1: committing an unlinked idempotency_record MUST fail with check_violation (23514).
	tx1, err := schemaPool.Begin(ctx)
	if err != nil {
		t.Fatalf("begin unlinked tx: %v", err)
	}
	if _, err := tx1.Exec(ctx,
		`INSERT INTO idempotency_records (id, organization_id, idempotency_key, request_hash, event_id, expires_at)
		 VALUES ('019a0000-0000-7000-8000-000000000303'::uuid, $1::uuid, 'unlinked-key', $2, NULL, now() + interval '1 hour')`,
		orgID, hash,
	); err != nil {
		_ = tx1.Rollback(ctx)
		t.Fatalf("insert unlinked record: %v", err)
	}
	commitErr := tx1.Commit(ctx)
	var pgErr *pgconn.PgError
	if !errors.As(commitErr, &pgErr) || pgErr.Code != "23514" {
		t.Fatalf("commit unlinked idempotency record err = %v, want SQLSTATE 23514", commitErr)
	}

	// Case 2: insert with NULL event_id, then link event_id before commit MUST succeed.
	tx2, err := schemaPool.Begin(ctx)
	if err != nil {
		t.Fatalf("begin linked tx: %v", err)
	}
	linkedID := "019a0000-0000-7000-8000-000000000304"
	if _, err := tx2.Exec(ctx,
		`INSERT INTO idempotency_records (id, organization_id, idempotency_key, request_hash, event_id, expires_at)
		 VALUES ($1::uuid, $2::uuid, 'linked-key', $3, NULL, now() + interval '1 hour')`,
		linkedID, orgID, hash,
	); err != nil {
		_ = tx2.Rollback(ctx)
		t.Fatalf("insert record before link: %v", err)
	}
	if _, err := tx2.Exec(ctx,
		`UPDATE idempotency_records SET event_id = $2::uuid WHERE id = $1::uuid`,
		linkedID, eventID,
	); err != nil {
		_ = tx2.Rollback(ctx)
		t.Fatalf("link event_id: %v", err)
	}
	if err := tx2.Commit(ctx); err != nil {
		t.Fatalf("commit linked idempotency record failed: %v", err)
	}

	// Case 3: insert with NULL event_id, then delete row before commit MUST succeed (NOT FOUND branch).
	tx3, err := schemaPool.Begin(ctx)
	if err != nil {
		t.Fatalf("begin deleted tx: %v", err)
	}
	deletedID := "019a0000-0000-7000-8000-000000000305"
	if _, err := tx3.Exec(ctx,
		`INSERT INTO idempotency_records (id, organization_id, idempotency_key, request_hash, event_id, expires_at)
		 VALUES ($1::uuid, $2::uuid, 'deleted-key', $3, NULL, now() + interval '1 hour')`,
		deletedID, orgID, hash,
	); err != nil {
		_ = tx3.Rollback(ctx)
		t.Fatalf("insert record before delete: %v", err)
	}
	if _, err := tx3.Exec(ctx, `DELETE FROM idempotency_records WHERE id = $1::uuid`, deletedID); err != nil {
		_ = tx3.Rollback(ctx)
		t.Fatalf("delete unlinked record before commit: %v", err)
	}
	if err := tx3.Commit(ctx); err != nil {
		t.Fatalf("commit deleted idempotency record failed: %v", err)
	}

	// Clean up seeded org inside isolated schema before rollback checks.
	if _, err := schemaPool.Exec(ctx, `DELETE FROM organizations WHERE id = $1::uuid`, orgID); err != nil {
		t.Fatalf("cleanup non-public org: %v", err)
	}
}

func TestMigration0017AuditLogIndexesRollbackAndNonPublicSchemaIntegration(t *testing.T) {
	dbcfg := integrationConfig(t)
	wantVersion := latestMigrationVersion(t)
	if wantVersion < 17 {
		t.Fatalf("expected at least 17 migrations, got %d", wantVersion)
	}

	ctx, cancel := context.WithTimeout(context.Background(), 60*time.Second)
	defer cancel()

	pool, err := NewPool(ctx, dbcfg)
	if err != nil {
		t.Fatalf("NewPool() error: %v", err)
	}
	t.Cleanup(pool.Close)

	phase12AuditIndexes := []string{
		"idx_audit_org_time",
		"idx_audit_target",
		"idx_audit_action",
	}
	phase16BAuditIndexes := []string{
		"idx_audit_org_occurred_id",
		"idx_audit_org_action_occurred",
		"idx_audit_org_target_occurred",
	}

	assertSchemaIndexes(t, ctx, pool.Raw(), "public", phase12AuditIndexes, true)
	assertSchemaIndexes(t, ctx, pool.Raw(), "public", phase16BAuditIndexes, true)

	var suffix [6]byte
	if _, err := rand.Read(suffix[:]); err != nil {
		t.Fatalf("generate schema suffix: %v", err)
	}
	schemaName := "hookflow_m0017_" + hex.EncodeToString(suffix[:])
	quotedSchema := pgx.Identifier{schemaName}.Sanitize()

	if _, err := pool.Raw().Exec(ctx, "CREATE SCHEMA "+quotedSchema); err != nil {
		t.Fatalf("create isolated schema %s: %v", schemaName, err)
	}
	t.Cleanup(func() {
		cleanCtx, cleanCancel := context.WithTimeout(context.Background(), 15*time.Second)
		defer cleanCancel()
		if _, err := pool.Raw().Exec(cleanCtx, "DROP SCHEMA IF EXISTS "+quotedSchema+" CASCADE"); err != nil {
			t.Errorf("drop isolated schema %s: %v", schemaName, err)
		}
	})

	dir, err := ResolveMigrationsDir("")
	if err != nil {
		t.Fatalf("ResolveMigrationsDir() error: %v", err)
	}
	sourceURL, err := migrationSourceURL(dir)
	if err != nil {
		t.Fatalf("migrationSourceURL() error: %v", err)
	}
	src, err := new(filesource.File).Open(sourceURL)
	if err != nil {
		t.Fatalf("open migration source: %v", err)
	}
	connCfg, err := newConnConfig(dbcfg)
	if err != nil {
		_ = src.Close()
		t.Fatalf("newConnConfig() error: %v", err)
	}
	connCfg.RuntimeParams["search_path"] = schemaName

	sqlDB := stdlib.OpenDB(*connCfg)
	if err := sqlDB.PingContext(ctx); err != nil {
		_ = sqlDB.Close()
		_ = src.Close()
		t.Fatalf("ping schema db: %v", err)
	}
	driver, err := pgmigrate.WithInstance(sqlDB, &pgmigrate.Config{SchemaName: schemaName})
	if err != nil {
		_ = sqlDB.Close()
		_ = src.Close()
		t.Fatalf("WithInstance(%s) error: %v", schemaName, err)
	}
	m, err := migrate.NewWithInstance("file", src, "postgres", driver)
	if err != nil {
		_ = driver.Close()
		_ = src.Close()
		t.Fatalf("NewWithInstance(%s) error: %v", schemaName, err)
	}
	defer func() {
		sErr, dErr := m.Close()
		if closeErr := errors.Join(sErr, dErr); closeErr != nil {
			t.Errorf("close schema migrator: %v", closeErr)
		}
	}()

	// Migrate cleanly to version 17 and verify both Phase 12 and Phase 16B indexes exist.
	if err := m.Migrate(17); err != nil {
		t.Fatalf("schema %s Migrate(17) error: %v", schemaName, err)
	}
	ver, dirty, err := m.Version()
	if err != nil || ver != 17 || dirty {
		t.Fatalf("schema %s Version() after Migrate(17) = (%d, %t, %v), want (17, false, nil)", schemaName, ver, dirty, err)
	}
	assertSchemaIndexes(t, ctx, pool.Raw(), schemaName, phase12AuditIndexes, true)
	assertSchemaIndexes(t, ctx, pool.Raw(), schemaName, phase16BAuditIndexes, true)

	// Roll migration 0017 down: all 3 Phase 16B indexes must vanish while all 3 Phase 12 indexes remain.
	if err := m.Migrate(16); err != nil {
		t.Fatalf("schema %s Migrate(16) rollback error: %v", schemaName, err)
	}
	ver, dirty, err = m.Version()
	if err != nil || ver != 16 || dirty {
		t.Fatalf("schema %s Version() after Migrate(16) = (%d, %t, %v), want (16, false, nil)", schemaName, ver, dirty, err)
	}
	assertSchemaIndexes(t, ctx, pool.Raw(), schemaName, phase16BAuditIndexes, false)
	assertSchemaIndexes(t, ctx, pool.Raw(), schemaName, phase12AuditIndexes, true)

	// Migrate back up to 17 and verify version 17 (dirty=false) and all indexes present.
	if err := m.Migrate(17); err != nil {
		t.Fatalf("schema %s re-Migrate(17) error: %v", schemaName, err)
	}
	ver, dirty, err = m.Version()
	if err != nil || ver != 17 || dirty {
		t.Fatalf("schema %s Version() after re-Migrate(17) = (%d, %t, %v), want (17, false, nil)", schemaName, ver, dirty, err)
	}
	assertSchemaIndexes(t, ctx, pool.Raw(), schemaName, phase12AuditIndexes, true)
	assertSchemaIndexes(t, ctx, pool.Raw(), schemaName, phase16BAuditIndexes, true)
}

func TestMigration0018BulkRetryAndAPIKeyIndexRollbackAndNonPublicSchemaIntegration(t *testing.T) {
	dbcfg := integrationConfig(t)
	wantVersion := latestMigrationVersion(t)
	if wantVersion < 18 {
		t.Fatalf("expected at least 18 migrations, got %d", wantVersion)
	}

	ctx, cancel := context.WithTimeout(context.Background(), 60*time.Second)
	defer cancel()

	pool, err := NewPool(ctx, dbcfg)
	if err != nil {
		t.Fatalf("NewPool() error: %v", err)
	}
	t.Cleanup(pool.Close)

	phase18Indexes := []string{
		"idx_bulk_retry_expiry",
		"idx_api_keys_org_created_id",
	}

	assertSchemaIndexes(t, ctx, pool.Raw(), "public", phase18Indexes, true)

	var suffix [6]byte
	if _, err := rand.Read(suffix[:]); err != nil {
		t.Fatalf("generate schema suffix: %v", err)
	}
	schemaName := "hookflow_m0018_" + hex.EncodeToString(suffix[:])
	quotedSchema := pgx.Identifier{schemaName}.Sanitize()

	if _, err := pool.Raw().Exec(ctx, "CREATE SCHEMA "+quotedSchema); err != nil {
		t.Fatalf("create isolated schema %s: %v", schemaName, err)
	}
	t.Cleanup(func() {
		cleanCtx, cleanCancel := context.WithTimeout(context.Background(), 15*time.Second)
		defer cleanCancel()
		if _, err := pool.Raw().Exec(cleanCtx, "DROP SCHEMA IF EXISTS "+quotedSchema+" CASCADE"); err != nil {
			t.Errorf("drop isolated schema %s: %v", schemaName, err)
		}
	})

	dir, err := ResolveMigrationsDir("")
	if err != nil {
		t.Fatalf("ResolveMigrationsDir() error: %v", err)
	}
	sourceURL, err := migrationSourceURL(dir)
	if err != nil {
		t.Fatalf("migrationSourceURL() error: %v", err)
	}
	src, err := new(filesource.File).Open(sourceURL)
	if err != nil {
		t.Fatalf("open migration source: %v", err)
	}
	connCfg, err := newConnConfig(dbcfg)
	if err != nil {
		_ = src.Close()
		t.Fatalf("newConnConfig() error: %v", err)
	}
	connCfg.RuntimeParams["search_path"] = schemaName

	sqlDB := stdlib.OpenDB(*connCfg)
	if err := sqlDB.PingContext(ctx); err != nil {
		_ = sqlDB.Close()
		_ = src.Close()
		t.Fatalf("ping schema db: %v", err)
	}
	driver, err := pgmigrate.WithInstance(sqlDB, &pgmigrate.Config{SchemaName: schemaName})
	if err != nil {
		_ = sqlDB.Close()
		_ = src.Close()
		t.Fatalf("WithInstance(%s) error: %v", schemaName, err)
	}
	m, err := migrate.NewWithInstance("file", src, "postgres", driver)
	if err != nil {
		_ = driver.Close()
		_ = src.Close()
		t.Fatalf("NewWithInstance(%s) error: %v", schemaName, err)
	}
	defer func() {
		sErr, dErr := m.Close()
		if closeErr := errors.Join(sErr, dErr); closeErr != nil {
			t.Errorf("close schema migrator: %v", closeErr)
		}
	}()

	// Migrate cleanly to version 18 and verify table + indexes exist.
	if err := m.Migrate(18); err != nil {
		t.Fatalf("schema %s Migrate(18) error: %v", schemaName, err)
	}
	ver, dirty, err := m.Version()
	if err != nil || ver != 18 || dirty {
		t.Fatalf("schema %s Version() after Migrate(18) = (%d, %t, %v), want (18, false, nil)", schemaName, ver, dirty, err)
	}
	assertSchemaIndexes(t, ctx, pool.Raw(), schemaName, phase18Indexes, true)

	var tableReg *string
	if err := pool.Raw().QueryRow(ctx, `SELECT to_regclass($1)::text`, schemaName+".delivery_bulk_retry_requests").Scan(&tableReg); err != nil || tableReg == nil {
		t.Fatalf("expected delivery_bulk_retry_requests table in schema %s (reg=%v, err=%v)", schemaName, tableReg, err)
	}

	// Roll migration 0018 down: table and both Phase 16D indexes must vanish cleanly.
	if err := m.Migrate(17); err != nil {
		t.Fatalf("schema %s Migrate(17) rollback error: %v", schemaName, err)
	}
	ver, dirty, err = m.Version()
	if err != nil || ver != 17 || dirty {
		t.Fatalf("schema %s Version() after Migrate(17) = (%d, %t, %v), want (17, false, nil)", schemaName, ver, dirty, err)
	}
	assertSchemaIndexes(t, ctx, pool.Raw(), schemaName, phase18Indexes, false)
	tableReg = nil
	if err := pool.Raw().QueryRow(ctx, `SELECT to_regclass($1)::text`, schemaName+".delivery_bulk_retry_requests").Scan(&tableReg); err != nil || tableReg != nil {
		t.Fatalf("expected delivery_bulk_retry_requests table removed in schema %s after down (reg=%v, err=%v)", schemaName, tableReg, err)
	}

	// Re-apply migration 0018 cleanly.
	if err := m.Migrate(18); err != nil {
		t.Fatalf("schema %s re-Migrate(18) error: %v", schemaName, err)
	}
	ver, dirty, err = m.Version()
	if err != nil || ver != 18 || dirty {
		t.Fatalf("schema %s Version() after re-Migrate(18) = (%d, %t, %v), want (18, false, nil)", schemaName, ver, dirty, err)
	}
	assertSchemaIndexes(t, ctx, pool.Raw(), schemaName, phase18Indexes, true)
}

func TestMigration0019HumanIdentityAndSessionsRollbackAndNonPublicSchemaIntegration(t *testing.T) {
	dbcfg := integrationConfig(t)
	wantVersion := latestMigrationVersion(t)
	if wantVersion < 19 {
		t.Fatalf("expected at least 19 migrations, got %d", wantVersion)
	}

	ctx, cancel := context.WithTimeout(context.Background(), 60*time.Second)
	defer cancel()

	pool, err := NewPool(ctx, dbcfg)
	if err != nil {
		t.Fatalf("NewPool() error: %v", err)
	}
	t.Cleanup(pool.Close)

	phase19Indexes := []string{
		"idx_user_sessions_user_live",
		"idx_user_sessions_expiry",
		"uq_org_invitations_live_email",
		"idx_org_invitations_org_created",
		"idx_org_invitations_expiry",
		"idx_user_sec_events_user_time",
		"idx_user_sec_events_type_time",
		"idx_members_org_role",
		"idx_members_org_created_id",
	}

	assertSchemaIndexes(t, ctx, pool.Raw(), "public", phase19Indexes, true)

	var suffix [6]byte
	if _, err := rand.Read(suffix[:]); err != nil {
		t.Fatalf("generate schema suffix: %v", err)
	}
	schemaName := "hookflow_m0019_" + hex.EncodeToString(suffix[:])
	quotedSchema := pgx.Identifier{schemaName}.Sanitize()

	if _, err := pool.Raw().Exec(ctx, "CREATE SCHEMA "+quotedSchema); err != nil {
		t.Fatalf("create isolated schema %s: %v", schemaName, err)
	}
	t.Cleanup(func() {
		cleanCtx, cleanCancel := context.WithTimeout(context.Background(), 15*time.Second)
		defer cleanCancel()
		if _, err := pool.Raw().Exec(cleanCtx, "DROP SCHEMA IF EXISTS "+quotedSchema+" CASCADE"); err != nil {
			t.Errorf("drop isolated schema %s: %v", schemaName, err)
		}
	})

	dir, err := ResolveMigrationsDir("")
	if err != nil {
		t.Fatalf("ResolveMigrationsDir() error: %v", err)
	}
	sourceURL, err := migrationSourceURL(dir)
	if err != nil {
		t.Fatalf("migrationSourceURL() error: %v", err)
	}
	src, err := new(filesource.File).Open(sourceURL)
	if err != nil {
		t.Fatalf("open migration source: %v", err)
	}
	connCfg, err := newConnConfig(dbcfg)
	if err != nil {
		_ = src.Close()
		t.Fatalf("newConnConfig() error: %v", err)
	}
	connCfg.RuntimeParams["search_path"] = schemaName

	sqlDB := stdlib.OpenDB(*connCfg)
	if err := sqlDB.PingContext(ctx); err != nil {
		_ = sqlDB.Close()
		_ = src.Close()
		t.Fatalf("ping schema db: %v", err)
	}
	driver, err := pgmigrate.WithInstance(sqlDB, &pgmigrate.Config{SchemaName: schemaName})
	if err != nil {
		_ = sqlDB.Close()
		_ = src.Close()
		t.Fatalf("WithInstance(%s) error: %v", schemaName, err)
	}
	m, err := migrate.NewWithInstance("file", src, "postgres", driver)
	if err != nil {
		_ = driver.Close()
		_ = src.Close()
		t.Fatalf("NewWithInstance(%s) error: %v", schemaName, err)
	}
	defer func() {
		sErr, dErr := m.Close()
		if closeErr := errors.Join(sErr, dErr); closeErr != nil {
			t.Errorf("close schema migrator: %v", closeErr)
		}
	}()

	phase19Tables := []string{"user_sessions", "organization_invitations", "user_security_events"}

	if err := m.Migrate(19); err != nil {
		t.Fatalf("schema %s Migrate(19) error: %v", schemaName, err)
	}
	ver, dirty, err := m.Version()
	if err != nil || ver != 19 || dirty {
		t.Fatalf("schema %s Version() after Migrate(19) = (%d, %t, %v), want (19, false, nil)", schemaName, ver, dirty, err)
	}
	assertSchemaIndexes(t, ctx, pool.Raw(), schemaName, phase19Indexes, true)
	for _, tbl := range phase19Tables {
		var reg *string
		if err := pool.Raw().QueryRow(ctx, `SELECT to_regclass($1)::text`, schemaName+"."+tbl).Scan(&reg); err != nil || reg == nil {
			t.Fatalf("expected table %s in schema %s (reg=%v, err=%v)", tbl, schemaName, reg, err)
		}
	}

	if err := m.Migrate(18); err != nil {
		t.Fatalf("schema %s Migrate(18) rollback error: %v", schemaName, err)
	}
	ver, dirty, err = m.Version()
	if err != nil || ver != 18 || dirty {
		t.Fatalf("schema %s Version() after Migrate(18) = (%d, %t, %v), want (18, false, nil)", schemaName, ver, dirty, err)
	}
	assertSchemaIndexes(t, ctx, pool.Raw(), schemaName, phase19Indexes, false)
	for _, tbl := range phase19Tables {
		var reg *string
		if err := pool.Raw().QueryRow(ctx, `SELECT to_regclass($1)::text`, schemaName+"."+tbl).Scan(&reg); err != nil || reg != nil {
			t.Fatalf("expected table %s removed in schema %s after down (reg=%v, err=%v)", tbl, schemaName, reg, err)
		}
	}

	if err := m.Migrate(19); err != nil {
		t.Fatalf("schema %s re-Migrate(19) error: %v", schemaName, err)
	}
	ver, dirty, err = m.Version()
	if err != nil || ver != 19 || dirty {
		t.Fatalf("schema %s Version() after re-Migrate(19) = (%d, %t, %v), want (19, false, nil)", schemaName, ver, dirty, err)
	}
	assertSchemaIndexes(t, ctx, pool.Raw(), schemaName, phase19Indexes, true)
}
