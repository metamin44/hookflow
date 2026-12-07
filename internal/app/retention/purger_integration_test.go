//go:build integration

package retention

import (
	"bytes"
	"context"
	"io"
	"log/slog"
	"sync"
	"testing"
	"time"

	"github.com/metamin44/hookflow/internal/app/kekops"
	"github.com/metamin44/hookflow/internal/platform/config"
	"github.com/metamin44/hookflow/internal/platform/database"
	"github.com/metamin44/hookflow/internal/platform/id"
	"github.com/metamin44/hookflow/internal/platform/kek"
	"github.com/metamin44/hookflow/internal/platform/observability"
	"github.com/metamin44/hookflow/internal/platform/secrets"
)

func TestRetentionPurgerLeafFirstBoundariesSnapshotsAndConcurrencyIntegration(t *testing.T) {
	cfg, err := config.Load()
	if err != nil {
		t.Skipf("database config unavailable: %v", err)
	}
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()
	pool, err := database.NewPool(ctx, cfg.Database)
	if err != nil {
		t.Fatalf("NewPool: %v", err)
	}
	t.Cleanup(pool.Close)

	store, err := NewStore(pool.Raw())
	if err != nil {
		t.Fatal(err)
	}

	orgID, _ := id.NewV7()
	epActive, _ := id.NewV7()
	epDeletedLive, _ := id.NewV7()
	epDeletedIdle, _ := id.NewV7()
	t.Cleanup(func() {
		cleanCtx, cleanCancel := context.WithTimeout(context.Background(), 10*time.Second)
		defer cleanCancel()
		_, _ = pool.Raw().Exec(cleanCtx, `DELETE FROM organizations WHERE id = $1::uuid`, orgID)
	})

	now := time.Now().UTC().Truncate(time.Second)
	old95d := now.Add(-95 * 24 * time.Hour)
	recent85d := now.Add(-85 * 24 * time.Hour)
	old8d := now.Add(-8 * 24 * time.Hour)
	recent5d := now.Add(-5 * 24 * time.Hour)
	old80h := now.Add(-80 * time.Hour)

	if _, err := pool.Raw().Exec(ctx, `INSERT INTO organizations (id, name, status) VALUES ($1::uuid, 'retention-test', 'active')`, orgID); err != nil {
		t.Fatal(err)
	}
	if _, err := pool.Raw().Exec(ctx,
		`INSERT INTO endpoints (id, organization_id, name, url, secret_encrypted, status)
		 VALUES ($1::uuid, $2::uuid, 'ep-active', 'https://example.com/a', 'hfse1.active', 'active')`,
		epActive, orgID,
	); err != nil {
		t.Fatal(err)
	}
	if _, err := pool.Raw().Exec(ctx,
		`INSERT INTO endpoints (id, organization_id, name, url, secret_encrypted, status, deleted_at)
		 VALUES ($1::uuid, $2::uuid, 'ep-del-live', 'https://example.com/dl', 'hfse1.dellive', 'active', $3),
		        ($4::uuid, $2::uuid, 'ep-del-idle', 'https://example.com/di', 'hfse1.delidle', 'active', $3)`,
		epDeletedLive, orgID, old95d, epDeletedIdle,
	); err != nil {
		t.Fatal(err)
	}

	// 1. Old event (95d) with 2-generation terminal retry chain (gen 1 -> gen 2) + attempts + expired retry request + old published outbox.
	evOld, _ := id.NewV7()
	delOldGen1, _ := id.NewV7()
	delOldGen2, _ := id.NewV7()
	attOld1, _ := id.NewV7()
	attOld2, _ := id.NewV7()
	retryReqOld, _ := id.NewV7()
	outboxOldPub, _ := id.NewV7()
	outboxRecentPub, _ := id.NewV7()
	outboxOldPend, _ := id.NewV7()

	if _, err := pool.Raw().Exec(ctx,
		`INSERT INTO events (id, organization_id, type, payload, destination_count, received_at, expires_at)
		 VALUES ($1::uuid, $2::uuid, 'order.old', '{"ok":true}'::jsonb, 1, $3, $4)`,
		evOld, orgID, old95d, old95d.Add(24*time.Hour),
	); err != nil {
		t.Fatal(err)
	}
	if _, err := pool.Raw().Exec(ctx,
		`INSERT INTO deliveries (id, organization_id, event_id, endpoint_id, url, secret_encrypted, state, dispatch_seq, generation, created_at, completed_at)
		 VALUES ($1::uuid, $2::uuid, $3::uuid, $4::uuid, 'https://example.com/a', 'hfse1.oldsnap1', 'failed', 1, 1, $5, $5)`,
		delOldGen1, orgID, evOld, epActive, old95d,
	); err != nil {
		t.Fatal(err)
	}
	if _, err := pool.Raw().Exec(ctx,
		`INSERT INTO deliveries (id, organization_id, event_id, endpoint_id, url, secret_encrypted, state, dispatch_seq, generation, parent_delivery_id, created_at, completed_at)
		 VALUES ($1::uuid, $2::uuid, $3::uuid, $4::uuid, 'https://example.com/a', 'hfse1.oldsnap2', 'succeeded', 1, 2, $5::uuid, $6, $6)`,
		delOldGen2, orgID, evOld, epActive, delOldGen1, old95d.Add(time.Minute),
	); err != nil {
		t.Fatal(err)
	}
	if _, err := pool.Raw().Exec(ctx,
		`INSERT INTO delivery_attempts (id, organization_id, delivery_id, attempt_number, request_url, outcome, started_at, finished_at)
		 VALUES ($1::uuid, $2::uuid, $3::uuid, 1, 'https://example.com/a', 'terminal_failure', $5, $5),
		        ($4::uuid, $2::uuid, $6::uuid, 1, 'https://example.com/a', 'success', $5, $5)`,
		attOld1, orgID, delOldGen1, attOld2, old95d, delOldGen2,
	); err != nil {
		t.Fatal(err)
	}
	if _, err := pool.Raw().Exec(ctx,
		`INSERT INTO delivery_retry_requests (id, organization_id, source_delivery_id, new_delivery_id, idempotency_key, request_hash, created_at, expires_at)
		 VALUES ($1::uuid, $2::uuid, $3::uuid, $4::uuid, 'retry-old-key', $7, $5, $6)`,
		retryReqOld, orgID, delOldGen1, delOldGen2, old80h, old80h.Add(72*time.Hour), make([]byte, 32),
	); err != nil {
		t.Fatal(err)
	}

	// 2. Recent event (85d, within 90d retention) with terminal delivery snapshot that MUST survive!
	evRecent, _ := id.NewV7()
	delRecent, _ := id.NewV7()
	if _, err := pool.Raw().Exec(ctx,
		`INSERT INTO events (id, organization_id, type, payload, destination_count, received_at, expires_at)
		 VALUES ($1::uuid, $2::uuid, 'order.recent', '{"ok":true}'::jsonb, 1, $3, $4)`,
		evRecent, orgID, recent85d, recent85d.Add(24*time.Hour),
	); err != nil {
		t.Fatal(err)
	}
	if _, err := pool.Raw().Exec(ctx,
		`INSERT INTO deliveries (id, organization_id, event_id, endpoint_id, url, secret_encrypted, state, dispatch_seq, generation, created_at, completed_at)
		 VALUES ($1::uuid, $2::uuid, $3::uuid, $4::uuid, 'https://example.com/a', 'hfse1.keep90d', 'succeeded', 1, 1, $5, $5)`,
		delRecent, orgID, evRecent, epActive, recent85d,
	); err != nil {
		t.Fatal(err)
	}

	// 3. Old event (95d) with gen 1 terminal parent AND gen 2 LIVE pending retry on epDeletedLive:
	//    NEITHER gen 1 NOR gen 2 NOR evLiveChain NOR epDeletedLive's secret may be deleted/scrubbed!
	evLiveChain, _ := id.NewV7()
	delLiveParent, _ := id.NewV7()
	delLiveChild, _ := id.NewV7()
	if _, err := pool.Raw().Exec(ctx,
		`INSERT INTO events (id, organization_id, type, payload, destination_count, received_at, expires_at)
		 VALUES ($1::uuid, $2::uuid, 'order.livechain', '{"ok":true}'::jsonb, 1, $3, $4)`,
		evLiveChain, orgID, old95d, now.Add(24*time.Hour),
	); err != nil {
		t.Fatal(err)
	}
	if _, err := pool.Raw().Exec(ctx,
		`INSERT INTO deliveries (id, organization_id, event_id, endpoint_id, url, secret_encrypted, state, dispatch_seq, generation, created_at, completed_at)
		 VALUES ($1::uuid, $2::uuid, $3::uuid, $4::uuid, 'https://example.com/dl', 'hfse1.parentlive', 'failed', 1, 1, $5, $5)`,
		delLiveParent, orgID, evLiveChain, epDeletedLive, old95d,
	); err != nil {
		t.Fatal(err)
	}
	if _, err := pool.Raw().Exec(ctx,
		`INSERT INTO deliveries (id, organization_id, event_id, endpoint_id, url, secret_encrypted, state, dispatch_seq, generation, parent_delivery_id, created_at, next_attempt_at)
		 VALUES ($1::uuid, $2::uuid, $3::uuid, $4::uuid, 'https://example.com/dl', 'hfse1.childlive', 'pending', 1, 2, $5::uuid, $6, $7)`,
		delLiveChild, orgID, evLiveChain, epDeletedLive, delLiveParent, old95d.Add(time.Minute), now.Add(time.Minute),
	); err != nil {
		t.Fatal(err)
	}

	// Seed outbox messages: old published (8d -> purge), recent published (5d -> keep), old pending (8d -> keep).
	if _, err := pool.Raw().Exec(ctx,
		`INSERT INTO outbox_messages (id, organization_id, delivery_id, sequence, kind, topic, payload, status, created_at, available_at, published_at)
		 VALUES ($1::uuid, $2::uuid, $3::uuid, 1, 'delivery.dispatch', 'delivery', '{}'::jsonb, 'published', $4, $4, $4),
		        ($5::uuid, $2::uuid, $3::uuid, 2, 'delivery.retry', 'delivery', '{}'::jsonb, 'published', $6, $6, $6),
		        ($7::uuid, $2::uuid, $8::uuid, 1, 'delivery.dispatch', 'delivery', '{}'::jsonb, 'pending', $4, $4, NULL)`,
		outboxOldPub, orgID, delRecent, old8d,
		outboxRecentPub, recent5d,
		outboxOldPend, delLiveChild,
	); err != nil {
		t.Fatal(err)
	}

	// Seed audit log older than 400 days -> MUST NOT be purged in V1.
	auditID, _ := id.NewV7()
	if _, err := pool.Raw().Exec(ctx,
		`INSERT INTO audit_logs (id, organization_id, actor_type, action, target_type, target_id, occurred_at)
		 VALUES ($1::uuid, $2::uuid, 'system', 'endpoint.created', 'endpoint', $3::uuid, $4)`,
		auditID, orgID, epActive, now.Add(-400*24*time.Hour),
	); err != nil {
		t.Fatal(err)
	}

	// Run bounded partial batches (BatchSize=1) across two concurrent runners (-race + SKIP LOCKED proof).
	policy := DefaultPolicy()
	policy.BatchSize = 1
	policy.MaxBatchesPerTick = 5
	metrics := observability.New()
	r1 := NewRunner(store, policy, slog.New(slog.NewTextHandler(io.Discard, nil)), metrics)
	r2 := NewRunner(store, policy, slog.New(slog.NewTextHandler(io.Discard, nil)), metrics)
	r1.now = func() time.Time { return now }
	r2.now = func() time.Time { return now }

	var wg sync.WaitGroup
	errs := make(chan error, 6)
	for round := 0; round < 3; round++ {
		wg.Add(2)
		go func() { defer wg.Done(); _, err := r1.RunOnce(ctx); errs <- err }()
		go func() { defer wg.Done(); _, err := r2.RunOnce(ctx); errs <- err }()
		wg.Wait()
	}
	close(errs)
	for err := range errs {
		if err != nil {
			t.Fatalf("concurrent RunOnce error: %v", err)
		}
	}

	exists := func(table, rowID string) bool {
		var ok bool
		if err := pool.Raw().QueryRow(ctx, "SELECT EXISTS(SELECT 1 FROM "+table+" WHERE id = $1::uuid)", rowID).Scan(&ok); err != nil {
			t.Fatalf("exists(%s): %v", table, err)
		}
		return ok
	}

	// Old expired/terminal chain must be completely purged (leaf gen 2 -> root gen 1 -> event).
	for _, gone := range []struct{ table, id string }{
		{"delivery_retry_requests", retryReqOld},
		{"outbox_messages", outboxOldPub},
		{"delivery_attempts", attOld1},
		{"delivery_attempts", attOld2},
		{"deliveries", delOldGen2},
		{"deliveries", delOldGen1},
		{"events", evOld},
	} {
		if exists(gone.table, gone.id) {
			t.Fatalf("expected %s %s to be purged", gone.table, gone.id)
		}
	}

	// Recent 85d delivery snapshot, recent outbox, live pending outbox, live chain, and audit_log MUST survive!
	for _, kept := range []struct{ table, id string }{
		{"events", evRecent},
		{"deliveries", delRecent},
		{"outbox_messages", outboxRecentPub},
		{"outbox_messages", outboxOldPend},
		{"events", evLiveChain},
		{"deliveries", delLiveParent},
		{"deliveries", delLiveChild},
		{"audit_logs", auditID},
	} {
		if !exists(kept.table, kept.id) {
			t.Fatalf("expected %s %s to be preserved", kept.table, kept.id)
		}
	}
	var keptSnap string
	if err := pool.Raw().QueryRow(ctx, `SELECT secret_encrypted FROM deliveries WHERE id = $1::uuid`, delRecent).Scan(&keptSnap); err != nil || keptSnap != "hfse1.keep90d" {
		t.Fatalf("90d delivery secret snapshot corrupted or lost: %q, err=%v", keptSnap, err)
	}

	// Under DefaultPolicy() (owner-approved 30d grace), the idle soft-deleted
	// endpoint (deleted 95d ago) MUST be scrubbed while the soft-deleted endpoint
	// with a live pending delivery MUST retain its secret!
	var idleSec, liveSec string
	if err := pool.Raw().QueryRow(ctx, `SELECT secret_encrypted FROM endpoints WHERE id = $1::uuid`, epDeletedIdle).Scan(&idleSec); err != nil || idleSec != "" {
		t.Fatalf("default 30d policy did not scrub idle soft-deleted endpoint secret: %q", idleSec)
	}
	if err := pool.Raw().QueryRow(ctx, `SELECT secret_encrypted FROM endpoints WHERE id = $1::uuid`, epDeletedLive).Scan(&liveSec); err != nil || liveSec != "hfse1.dellive" {
		t.Fatalf("soft-deleted endpoint with live delivery was wrongly scrubbed: %q", liveSec)
	}

	// Re-running scrub is idempotent (0 rows affected).
	again, err := store.ScrubSoftDeletedEndpointSecretsBatch(ctx, now, DefaultEndpointSecretScrubGrace, 10)
	if err != nil {
		t.Fatalf("idempotent ScrubSoftDeletedEndpointSecretsBatch: %v", err)
	}
	if again != 0 {
		t.Fatalf("idempotent scrub returned %d, want 0", again)
	}
}

func sealRetentionTestEnvelope(t *testing.T, provider kek.Provider, orgID, endpointID string, plaintext []byte) string {
	t.Helper()
	orgUUID, err := secrets.ParseUUID(orgID)
	if err != nil {
		t.Fatalf("ParseUUID(org): %v", err)
	}
	epUUID, err := secrets.ParseUUID(endpointID)
	if err != nil {
		t.Fatalf("ParseUUID(ep): %v", err)
	}
	dek := bytes.Repeat([]byte{0x42}, secrets.DEKSize)
	nonce := bytes.Repeat([]byte{0x24}, secrets.NonceSize)
	aad, err := secrets.BuildAAD(secrets.AlgorithmAES256GCM, secrets.PurposeWebhookSecret, nonce, orgUUID, epUUID)
	if err != nil {
		t.Fatalf("BuildAAD: %v", err)
	}
	ct, tag, err := secrets.Seal(dek, nonce, plaintext, aad[:])
	if err != nil {
		t.Fatalf("Seal: %v", err)
	}
	wrapped, err := provider.Wrap(context.Background(), dek, kek.Context{OrganizationID: orgUUID, EndpointID: epUUID})
	if err != nil {
		t.Fatalf("Wrap: %v", err)
	}
	env := secrets.Envelope{
		Version:    secrets.EnvelopeVersion,
		Algorithm:  secrets.AlgorithmAES256GCM,
		Purpose:    secrets.PurposeWebhookSecret,
		KID:        wrapped.KID,
		Provider:   wrapped.Provider,
		WrappedDEK: wrapped.Blob,
		Nonce:      nonce,
		Ciphertext: ct,
		Tag:        tag,
	}
	encoded, err := env.Encode()
	if err != nil {
		t.Fatalf("Encode: %v", err)
	}
	return encoded
}

// TestEndpointSecretScrub30DayGraceBoundariesDependenciesConcurrencyAndKEKAuditIntegration
// verifies the owner-approved 30-day soft-deleted endpoint secret-scrub grace
// period across exact time boundaries, live/leased/outbox dependencies, delivery
// snapshot preservation, KEK audit retirement accounting, idempotency, retry
// after delivery completion, and concurrent kek-rewrap races.
func TestEndpointSecretScrub30DayGraceBoundariesDependenciesConcurrencyAndKEKAuditIntegration(t *testing.T) {
	cfg, err := config.Load()
	if err != nil {
		t.Skipf("database config unavailable: %v", err)
	}
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()
	pool, err := database.NewPool(ctx, cfg.Database)
	if err != nil {
		t.Fatalf("NewPool: %v", err)
	}
	t.Cleanup(pool.Close)

	store, err := NewStore(pool.Raw())
	if err != nil {
		t.Fatal(err)
	}

	orgID, _ := id.NewV7()
	t.Cleanup(func() {
		cleanCtx, cleanCancel := context.WithTimeout(context.Background(), 10*time.Second)
		defer cleanCancel()
		_, _ = pool.Raw().Exec(cleanCtx, `DELETE FROM organizations WHERE id = $1::uuid`, orgID)
	})
	if _, err := pool.Raw().Exec(ctx, `INSERT INTO organizations (id, name, status) VALUES ($1::uuid, 'scrub-30d-test', 'active')`, orgID); err != nil {
		t.Fatal(err)
	}

	providerOld, err := kek.NewMemoryProvider("kek-scrub-old", map[string][]byte{
		"kek-scrub-old": bytes.Repeat([]byte{0x11}, secrets.DEKSize),
	}, nil)
	if err != nil {
		t.Fatal(err)
	}
	providerNew, err := kek.NewMemoryProvider("kek-scrub-new", map[string][]byte{
		"kek-scrub-old": bytes.Repeat([]byte{0x11}, secrets.DEKSize),
		"kek-scrub-new": bytes.Repeat([]byte{0x22}, secrets.DEKSize),
	}, nil)
	if err != nil {
		t.Fatal(err)
	}

	now := time.Now().UTC().Truncate(time.Second)
	belowGrace := now.Add(-DefaultEndpointSecretScrubGrace + time.Minute) // 29d23h59m
	exactGrace := now.Add(-DefaultEndpointSecretScrubGrace)               // 30d0h0m
	pastGrace := now.Add(-DefaultEndpointSecretScrubGrace - time.Hour)    // 30d1h

	epActive, _ := id.NewV7()
	epBelowGrace, _ := id.NewV7()
	epExactGrace, _ := id.NewV7()
	epRetryingDep, _ := id.NewV7()
	epActiveOutboxDep, _ := id.NewV7()
	epRaceTarget, _ := id.NewV7()

	secActive := sealRetentionTestEnvelope(t, providerOld, orgID, epActive, []byte("whsec_active_01234567890123456789"))
	secBelow := sealRetentionTestEnvelope(t, providerOld, orgID, epBelowGrace, []byte("whsec_below_012345678901234567890"))
	secExact := sealRetentionTestEnvelope(t, providerOld, orgID, epExactGrace, []byte("whsec_exact_012345678901234567890"))
	secRetrying := sealRetentionTestEnvelope(t, providerOld, orgID, epRetryingDep, []byte("whsec_retry_012345678901234567890"))
	secOutbox := sealRetentionTestEnvelope(t, providerOld, orgID, epActiveOutboxDep, []byte("whsec_outbx_012345678901234567890"))
	secRace := sealRetentionTestEnvelope(t, providerOld, orgID, epRaceTarget, []byte("whsec_racet_012345678901234567890"))

	insertEP := func(epID, name, secret string, deletedAt *time.Time) {
		t.Helper()
		if _, err := pool.Raw().Exec(ctx,
			`INSERT INTO endpoints (id, organization_id, name, url, secret_encrypted, status, deleted_at)
			 VALUES ($1::uuid, $2::uuid, $3, 'https://example.com/hook', $4, 'active', $5)`,
			epID, orgID, name, secret, deletedAt,
		); err != nil {
			t.Fatalf("insert endpoint %s: %v", name, err)
		}
	}
	insertEP(epActive, "active", secActive, nil)
	insertEP(epBelowGrace, "below-30d", secBelow, &belowGrace)
	insertEP(epExactGrace, "exact-30d", secExact, &exactGrace)
	insertEP(epRetryingDep, "retrying-dep", secRetrying, &pastGrace)
	insertEP(epActiveOutboxDep, "outbox-dep", secOutbox, &pastGrace)
	insertEP(epRaceTarget, "race-target", secRace, &pastGrace)

	// Seed a terminal 40-day-old delivery snapshot on epExactGrace (within 90d retention):
	// scrubbing epExactGrace MUST preserve deliveries.secret_encrypted byte-for-byte.
	evSnap, _ := id.NewV7()
	delSnap, _ := id.NewV7()
	day40 := now.Add(-40 * 24 * time.Hour)
	if _, err := pool.Raw().Exec(ctx,
		`INSERT INTO events (id, organization_id, type, payload, destination_count, received_at, expires_at)
		 VALUES ($1::uuid, $2::uuid, 'order.snap', '{}'::jsonb, 1, $3, $4)`,
		evSnap, orgID, day40, day40.Add(24*time.Hour),
	); err != nil {
		t.Fatal(err)
	}
	if _, err := pool.Raw().Exec(ctx,
		`INSERT INTO deliveries (id, organization_id, event_id, endpoint_id, url, secret_encrypted, state, dispatch_seq, generation, created_at, completed_at)
		 VALUES ($1::uuid, $2::uuid, $3::uuid, $4::uuid, 'https://example.com/hook', $5, 'succeeded', 1, 1, $6, $6)`,
		delSnap, orgID, evSnap, epExactGrace, secExact, day40,
	); err != nil {
		t.Fatal(err)
	}

	// Seed a retrying delivery on epRetryingDep -> MUST block scrubbing until terminal.
	evRetry, _ := id.NewV7()
	delRetry, _ := id.NewV7()
	if _, err := pool.Raw().Exec(ctx,
		`INSERT INTO events (id, organization_id, type, payload, destination_count, received_at, expires_at)
		 VALUES ($1::uuid, $2::uuid, 'order.retry', '{}'::jsonb, 1, $3, $4)`,
		evRetry, orgID, pastGrace, now.Add(24*time.Hour),
	); err != nil {
		t.Fatal(err)
	}
	if _, err := pool.Raw().Exec(ctx,
		`INSERT INTO deliveries (id, organization_id, event_id, endpoint_id, url, secret_encrypted, state, dispatch_seq, generation, created_at, next_attempt_at)
		 VALUES ($1::uuid, $2::uuid, $3::uuid, $4::uuid, 'https://example.com/hook', $5, 'retrying', 1, 1, $6, $7)`,
		delRetry, orgID, evRetry, epRetryingDep, secRetrying, pastGrace, now.Add(time.Minute),
	); err != nil {
		t.Fatal(err)
	}

	// Seed a terminal delivery with a still-pending outbox row on epActiveOutboxDep -> MUST block scrubbing.
	evOutbox, _ := id.NewV7()
	delOutbox, _ := id.NewV7()
	outboxPendingID, _ := id.NewV7()
	if _, err := pool.Raw().Exec(ctx,
		`INSERT INTO events (id, organization_id, type, payload, destination_count, received_at, expires_at)
		 VALUES ($1::uuid, $2::uuid, 'order.outbox', '{}'::jsonb, 1, $3, $4)`,
		evOutbox, orgID, pastGrace, now.Add(24*time.Hour),
	); err != nil {
		t.Fatal(err)
	}
	if _, err := pool.Raw().Exec(ctx,
		`INSERT INTO deliveries (id, organization_id, event_id, endpoint_id, url, secret_encrypted, state, dispatch_seq, generation, created_at, completed_at)
		 VALUES ($1::uuid, $2::uuid, $3::uuid, $4::uuid, 'https://example.com/hook', $5, 'succeeded', 1, 1, $6, $6)`,
		delOutbox, orgID, evOutbox, epActiveOutboxDep, secOutbox, pastGrace,
	); err != nil {
		t.Fatal(err)
	}
	if _, err := pool.Raw().Exec(ctx,
		`INSERT INTO outbox_messages (id, organization_id, delivery_id, sequence, kind, topic, payload, status, created_at, available_at)
		 VALUES ($1::uuid, $2::uuid, $3::uuid, 1, 'delivery.dispatch', 'delivery', '{}'::jsonb, 'pending', $4, $4)`,
		outboxPendingID, orgID, delOutbox, pastGrace,
	); err != nil {
		t.Fatal(err)
	}

	// Race concurrent scrub + kekops.RewrapEndpoints on the same database state!
	var wg sync.WaitGroup
	var scrubErr, rewrapErr error
	wg.Add(2)
	go func() {
		defer wg.Done()
		_, scrubErr = store.ScrubSoftDeletedEndpointSecretsBatch(ctx, now, DefaultEndpointSecretScrubGrace, 50)
	}()
	go func() {
		defer wg.Done()
		_, rewrapErr = kekops.RewrapEndpoints(ctx, pool.Raw(), providerNew, kekops.RewrapOptions{
			TargetProvider: secrets.ProviderLocalFile,
			BatchSize:      50,
		})
	}()
	wg.Wait()
	if scrubErr != nil {
		t.Fatalf("concurrent scrub error: %v", scrubErr)
	}
	if rewrapErr != nil {
		t.Fatalf("concurrent rewrap error: %v", rewrapErr)
	}

	// Run one deterministic follow-up scrub pass (if rewrap committed first on epExactGrace or epRaceTarget,
	// this verifies retry convergence without ever resurrecting a scrubbed secret).
	if _, err := store.ScrubSoftDeletedEndpointSecretsBatch(ctx, now, DefaultEndpointSecretScrubGrace, 50); err != nil {
		t.Fatalf("converge scrub pass: %v", err)
	}

	readEP := func(epID string) string {
		t.Helper()
		var s string
		if err := pool.Raw().QueryRow(ctx, `SELECT secret_encrypted FROM endpoints WHERE id = $1::uuid`, epID).Scan(&s); err != nil {
			t.Fatalf("read endpoint %s: %v", epID, err)
		}
		return s
	}

	// Active, below-30d, retrying-dep, and active-outbox-dep endpoints MUST NOT be scrubbed.
	if readEP(epActive) == "" {
		t.Fatal("active endpoint secret was wrongly scrubbed")
	}
	if readEP(epBelowGrace) == "" {
		t.Fatal("soft-deleted endpoint below 30d grace (29d23h59m) was wrongly scrubbed")
	}
	if readEP(epRetryingDep) == "" {
		t.Fatal("soft-deleted endpoint with retrying delivery was wrongly scrubbed")
	}
	if readEP(epActiveOutboxDep) == "" {
		t.Fatal("soft-deleted endpoint with pending outbox row was wrongly scrubbed")
	}

	// Exact-30d and past-30d idle endpoints MUST be scrubbed.
	if got := readEP(epExactGrace); got != "" {
		t.Fatalf("exact-30d idle endpoint secret = %q, want empty", got)
	}
	if got := readEP(epRaceTarget); got != "" {
		t.Fatalf("race-target idle endpoint secret = %q, want empty", got)
	}

	// Delivery secret snapshot on epExactGrace MUST remain untouched for its 90d horizon!
	var snapAfter string
	if err := pool.Raw().QueryRow(ctx, `SELECT secret_encrypted FROM deliveries WHERE id = $1::uuid`, delSnap).Scan(&snapAfter); err != nil || snapAfter != secExact {
		t.Fatalf("delivery secret snapshot changed after endpoint scrub: got=%q err=%v", snapAfter, err)
	}

	// KEK audit MUST still block retiring kek-scrub-old because delSnap (40d) still references it!
	auditReport, err := kekops.Audit(ctx, pool.Raw(), kekops.AuditOptions{BatchSize: 100})
	if err != nil {
		t.Fatalf("kekops.Audit: %v", err)
	}
	if auditReport.CanRetire("kek-scrub-old") {
		t.Fatal("kek-audit wrongly allowed retiring kek-scrub-old while 40d delivery snapshot still references it")
	}
	if got := auditReport.Counts[kekops.ReferenceKey{Table: "deliveries", Provider: kek.ProviderLocalFile, KID: "kek-scrub-old"}]; got < 1 {
		t.Fatalf("kek-audit deliveries refs for kek-scrub-old = %d, want >= 1", got)
	}

	// Once retrying delivery completes and pending outbox is published, a retry
	// scrub pass cleanly scrubs both previously protected endpoints.
	if _, err := pool.Raw().Exec(ctx,
		`UPDATE deliveries SET state = 'succeeded', next_attempt_at = NULL, completed_at = $2 WHERE id = $1::uuid`,
		delRetry, now,
	); err != nil {
		t.Fatal(err)
	}
	if _, err := pool.Raw().Exec(ctx,
		`UPDATE outbox_messages SET status = 'published', published_at = $2 WHERE id = $1::uuid`,
		outboxPendingID, now,
	); err != nil {
		t.Fatal(err)
	}
	scrubbedAfterClear, err := store.ScrubSoftDeletedEndpointSecretsBatch(ctx, now, DefaultEndpointSecretScrubGrace, 50)
	if err != nil {
		t.Fatalf("post-clear scrub: %v", err)
	}
	if scrubbedAfterClear != 2 {
		t.Fatalf("post-clear scrubbed = %d, want 2", scrubbedAfterClear)
	}
	if readEP(epRetryingDep) != "" || readEP(epActiveOutboxDep) != "" {
		t.Fatal("endpoints not scrubbed after dependencies completed")
	}

	// Idempotency check: next scrub returns 0.
	if n, err := store.ScrubSoftDeletedEndpointSecretsBatch(ctx, now, DefaultEndpointSecretScrubGrace, 50); err != nil || n != 0 {
		t.Fatalf("idempotent scrub = (%d, %v), want (0, nil)", n, err)
	}
}

func TestRetentionPurgerSessionsAndInvitationsIntegration(t *testing.T) {
	cfg, err := config.Load()
	if err != nil {
		t.Skipf("database config unavailable: %v", err)
	}
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()
	pool, err := database.NewPool(ctx, cfg.Database)
	if err != nil {
		t.Fatalf("NewPool: %v", err)
	}
	t.Cleanup(pool.Close)

	mustID := func() string {
		v, err := id.NewV7()
		if err != nil {
			t.Fatal(err)
		}
		return v
	}
	orgID := mustID()
	userID := mustID()
	t.Cleanup(func() {
		_, _ = pool.Raw().Exec(context.Background(), `DELETE FROM organizations WHERE id = $1::uuid`, orgID)
		_, _ = pool.Raw().Exec(context.Background(), `DELETE FROM users WHERE id = $1::uuid`, userID)
	})
	if _, err := pool.Raw().Exec(ctx,
		`INSERT INTO organizations (id, name, status) VALUES ($1::uuid, $2, 'active')`,
		orgID, "ret-ident-"+orgID); err != nil {
		t.Fatal(err)
	}
	if _, err := pool.Raw().Exec(ctx,
		`INSERT INTO users (id, email, name, status) VALUES ($1::uuid, $2, 'Ret User', 'active')`,
		userID, "ret-"+userID+"@example.test"); err != nil {
		t.Fatal(err)
	}

	now := time.Now().UTC().Truncate(time.Second)
	oldTime := now.Add(-40 * 24 * time.Hour)
	oldExpiry := now.Add(-35 * 24 * time.Hour)
	freshExpiry := now.Add(24 * time.Hour)

	sessOld := mustID()
	sessLive := mustID()
	invOld := mustID()
	invLive := mustID()

	if _, err := pool.Raw().Exec(ctx,
		`INSERT INTO user_sessions (id, user_id, token_hash, created_at, last_seen_at, idle_expires_at, absolute_expires_at)
		 VALUES ($1::uuid, $2::uuid, $3, $4, $4, $5, $5),
		        ($6::uuid, $2::uuid, $7, $8, $8, $9, $9)`,
		sessOld, userID, bytes.Repeat([]byte{0x01}, 32), oldTime, oldExpiry,
		sessLive, bytes.Repeat([]byte{0x02}, 32), now, freshExpiry,
	); err != nil {
		t.Fatal(err)
	}
	if _, err := pool.Raw().Exec(ctx,
		`INSERT INTO organization_invitations (id, organization_id, email, role, token_hash, created_at, expires_at)
		 VALUES ($1::uuid, $2::uuid, $3, 'member', $4, $5, $6),
		        ($7::uuid, $2::uuid, $8, 'viewer', $9, $10, $11)`,
		invOld, orgID, "old-"+orgID+"@example.test", bytes.Repeat([]byte{0x03}, 32), oldTime, oldExpiry,
		invLive, "live-"+orgID+"@example.test", bytes.Repeat([]byte{0x04}, 32), now, freshExpiry,
	); err != nil {
		t.Fatal(err)
	}

	store, err := NewStore(pool.Raw())
	if err != nil {
		t.Fatal(err)
	}
	if _, err := store.PurgeExpiredSessionsBatch(ctx, now, DefaultSessionsRetention, 50); err != nil {
		t.Fatalf("PurgeExpiredSessionsBatch: %v", err)
	}
	if _, err := store.PurgeExpiredInvitationsBatch(ctx, now, DefaultInvitationsRetention, 50); err != nil {
		t.Fatalf("PurgeExpiredInvitationsBatch: %v", err)
	}

	exists := func(table, rowID string) bool {
		var ok bool
		if err := pool.Raw().QueryRow(ctx, "SELECT EXISTS(SELECT 1 FROM "+table+" WHERE id = $1::uuid)", rowID).Scan(&ok); err != nil {
			t.Fatal(err)
		}
		return ok
	}
	if exists("user_sessions", sessOld) || !exists("user_sessions", sessLive) {
		t.Fatal("unexpected session retention outcome")
	}
	if exists("organization_invitations", invOld) || !exists("organization_invitations", invLive) {
		t.Fatal("unexpected invitation retention outcome")
	}
}
