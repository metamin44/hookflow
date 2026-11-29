//go:build integration

package kekops

import (
	"bytes"
	"context"
	"crypto/rand"
	"encoding/base64"
	"encoding/json"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/metamin44/hookflow/internal/platform/config"
	"github.com/metamin44/hookflow/internal/platform/database"
	"github.com/metamin44/hookflow/internal/platform/id"
	"github.com/metamin44/hookflow/internal/platform/kek"
	"github.com/metamin44/hookflow/internal/platform/secrets"
)

func sealTestSecret(t *testing.T, p kek.Provider, orgID, epID string, plaintext []byte) string {
	t.Helper()
	oUUID, err := secrets.ParseUUID(orgID)
	if err != nil {
		t.Fatal(err)
	}
	eUUID, err := secrets.ParseUUID(epID)
	if err != nil {
		t.Fatal(err)
	}
	dek, err := secrets.NewDEK(secrets.DefaultReader())
	if err != nil {
		t.Fatal(err)
	}
	nonce, err := secrets.NewNonce(secrets.DefaultReader())
	if err != nil {
		t.Fatal(err)
	}
	aad, err := secrets.BuildAAD(secrets.AlgorithmAES256GCM, secrets.PurposeWebhookSecret, nonce, oUUID, eUUID)
	if err != nil {
		t.Fatal(err)
	}
	ct, tag, err := secrets.Seal(dek, nonce, plaintext, aad[:])
	if err != nil {
		t.Fatal(err)
	}
	wrapped, err := p.Wrap(context.Background(), dek, kek.Context{OrganizationID: [16]byte(oUUID), EndpointID: [16]byte(eUUID)})
	if err != nil {
		t.Fatal(err)
	}
	encoded, err := (secrets.Envelope{
		Version:    secrets.EnvelopeVersion,
		Algorithm:  secrets.AlgorithmAES256GCM,
		Purpose:    secrets.PurposeWebhookSecret,
		KID:        wrapped.KID,
		Provider:   wrapped.Provider,
		WrappedDEK: wrapped.Blob,
		Nonce:      nonce,
		Ciphertext: ct,
		Tag:        tag,
	}).Encode()
	if err != nil {
		t.Fatal(err)
	}
	return encoded
}

func makeKeyring(t *testing.T, current string, keys map[string][]byte) string {
	t.Helper()
	enc := make(map[string]string, len(keys))
	for k, v := range keys {
		enc[k] = base64.RawURLEncoding.EncodeToString(v)
	}
	raw, err := json.Marshal(map[string]any{"current": current, "keys": enc})
	if err != nil {
		t.Fatal(err)
	}
	path := filepath.Join(t.TempDir(), "ring.json")
	if err := os.WriteFile(path, raw, 0o600); err != nil {
		t.Fatal(err)
	}
	return path
}

func TestKEKAuditAndFencedRewrapIntegration(t *testing.T) {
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

	k1 := make([]byte, 32)
	k2 := make([]byte, 32)
	_, _ = rand.Read(k1)
	_, _ = rand.Read(k2)
	p1, err := kek.NewFileProvider(makeKeyring(t, "kek-1", map[string][]byte{"kek-1": k1}), "kek-1", kek.FileOptions{AllowedKIDs: []string{"kek-1"}})
	if err != nil {
		t.Fatal(err)
	}
	p2, err := kek.NewFileProvider(makeKeyring(t, "kek-2", map[string][]byte{"kek-1": k1, "kek-2": k2}), "kek-2", kek.FileOptions{AllowedKIDs: []string{"kek-1", "kek-2"}})
	if err != nil {
		t.Fatal(err)
	}

	orgID, _ := id.NewV7()
	epActive, _ := id.NewV7()
	epSoftDeleted, _ := id.NewV7()
	epMalformed, _ := id.NewV7()
	evID, _ := id.NewV7()
	delID, _ := id.NewV7()

	t.Cleanup(func() {
		cleanCtx, cleanCancel := context.WithTimeout(context.Background(), 10*time.Second)
		defer cleanCancel()
		_, _ = pool.Raw().Exec(cleanCtx, `DELETE FROM organizations WHERE id = $1::uuid`, orgID)
	})

	if _, err := pool.Raw().Exec(ctx, `INSERT INTO organizations (id, name, status) VALUES ($1::uuid, 'kekops-test', 'active')`, orgID); err != nil {
		t.Fatal(err)
	}
	activePlain := []byte("active-endpoint-secret-1234567890")
	envActiveV1 := sealTestSecret(t, p1, orgID, epActive, activePlain)
	envSoftV1 := sealTestSecret(t, p1, orgID, epSoftDeleted, []byte("soft-deleted-secret-1234567890"))

	if _, err := pool.Raw().Exec(ctx,
		`INSERT INTO endpoints (id, organization_id, name, url, secret_encrypted, status)
		 VALUES ($1::uuid, $2::uuid, 'active-ep', 'https://example.com/a', $3, 'active')`,
		epActive, orgID, envActiveV1,
	); err != nil {
		t.Fatal(err)
	}
	if _, err := pool.Raw().Exec(ctx,
		`INSERT INTO endpoints (id, organization_id, name, url, secret_encrypted, status, deleted_at)
		 VALUES ($1::uuid, $2::uuid, 'deleted-ep', 'https://example.com/d', $3, 'active', now() - interval '2 days')`,
		epSoftDeleted, orgID, envSoftV1,
	); err != nil {
		t.Fatal(err)
	}
	if _, err := pool.Raw().Exec(ctx,
		`INSERT INTO endpoints (id, organization_id, name, url, secret_encrypted, status)
		 VALUES ($1::uuid, $2::uuid, 'bad-ep', 'https://example.com/b', 'not-a-valid-envelope', 'active')`,
		epMalformed, orgID,
	); err != nil {
		t.Fatal(err)
	}
	if _, err := pool.Raw().Exec(ctx,
		`INSERT INTO events (id, organization_id, type, payload, destination_count, received_at, expires_at)
		 VALUES ($1::uuid, $2::uuid, 'order.created', '{"ok":true}'::jsonb, 1, now(), now() + interval '1 day')`,
		evID, orgID,
	); err != nil {
		t.Fatal(err)
	}
	if _, err := pool.Raw().Exec(ctx,
		`INSERT INTO deliveries (id, organization_id, event_id, endpoint_id, url, secret_encrypted, state, dispatch_seq, next_attempt_at)
		 VALUES ($1::uuid, $2::uuid, $3::uuid, $4::uuid, 'https://example.com/a', $5, 'pending', 1, now())`,
		delID, orgID, evID, epActive, envActiveV1,
	); err != nil {
		t.Fatal(err)
	}

	// 1. Audit must detect both active + soft-deleted endpoints, delivery snapshot, AND malformed row.
	before, err := Audit(ctx, pool.Raw(), AuditOptions{
		BatchSize:        2,
		AllowedKIDs:      []string{"kek-1", "kek-2"},
		AllowedProviders: []string{kek.ProviderLocalFile},
	})
	if err != nil {
		t.Fatalf("Audit before: %v", err)
	}
	if got := before.Counts[ReferenceKey{Table: "endpoints", Provider: kek.ProviderLocalFile, KID: "kek-1"}]; got < 2 {
		t.Fatalf("endpoints kek-1 refs = %d, want >= 2 (active + soft-deleted)", got)
	}
	if got := before.Counts[ReferenceKey{Table: "deliveries", Provider: kek.ProviderLocalFile, KID: "kek-1"}]; got < 1 {
		t.Fatalf("deliveries kek-1 refs = %d, want >= 1", got)
	}
	if len(before.MalformedFindings) == 0 {
		t.Fatal("Audit missed malformed endpoint envelope")
	}
	if before.CanRetire("kek-1") {
		t.Fatal("CanRetire(kek-1) returned true while live references and malformed rows exist")
	}

	// 2. Dry-run rewrap must not mutate rows.
	dryRep, err := RewrapEndpoints(ctx, pool.Raw(), p2, RewrapOptions{
		TargetProvider: secrets.ProviderLocalFile,
		BatchSize:      2,
		DryRun:         true,
	})
	if err != nil {
		t.Fatalf("DryRun rewrap: %v", err)
	}
	if dryRep.Rewrapped != 0 || dryRep.DryRunCandidates < 2 || dryRep.Failed < 1 {
		t.Fatalf("unexpected dry-run report: %+v", dryRep)
	}

	// 3. Real rewrap updates active + soft-deleted endpoints, leaves malformed counted as failed,
	//    and leaves delivery snapshot untouched.
	rep, err := RewrapEndpoints(ctx, pool.Raw(), p2, RewrapOptions{
		TargetProvider: secrets.ProviderLocalFile,
		BatchSize:      2,
	})
	if err != nil {
		t.Fatalf("RewrapEndpoints: %v", err)
	}
	if rep.Rewrapped < 2 || rep.Failed < 1 {
		t.Fatalf("unexpected rewrap report: %+v", rep)
	}

	// Verify active endpoint now uses kek-2 and decrypts to exact original plaintext.
	var storedActive, storedDel string
	if err := pool.Raw().QueryRow(ctx, `SELECT secret_encrypted FROM endpoints WHERE id = $1::uuid`, epActive).Scan(&storedActive); err != nil {
		t.Fatal(err)
	}
	if err := pool.Raw().QueryRow(ctx, `SELECT secret_encrypted FROM deliveries WHERE id = $1::uuid`, delID).Scan(&storedDel); err != nil {
		t.Fatal(err)
	}
	if storedDel != envActiveV1 {
		t.Fatal("delivery secret snapshot was unexpectedly mutated by RewrapEndpoints")
	}
	envAfter, err := secrets.Decode(storedActive)
	if err != nil || envAfter.KID != "kek-2" {
		t.Fatalf("rewrapped active endpoint envelope = (%+v, %v), want KID kek-2", envAfter, err)
	}
	oUUID, _ := secrets.ParseUUID(orgID)
	eUUID, _ := secrets.ParseUUID(epActive)
	gotDEK, err := p2.Unwrap(ctx, kek.Wrapped{KID: envAfter.KID, Provider: envAfter.Provider, Blob: envAfter.WrappedDEK}, kek.Context{OrganizationID: [16]byte(oUUID), EndpointID: [16]byte(eUUID)})
	if err != nil {
		t.Fatalf("Unwrap rewrapped active endpoint: %v", err)
	}
	aad, _ := envAfter.BuildAAD(oUUID, eUUID)
	gotPlain, err := secrets.Open(gotDEK, envAfter.Nonce, envAfter.Ciphertext, envAfter.Tag, aad[:])
	if err != nil || !bytes.Equal(gotPlain, activePlain) {
		t.Fatalf("decrypted plaintext mismatch after rewrap: err=%v", err)
	}

	// 4. Prove CAS fence against concurrent secret rotation: seed a kek-1 endpoint,
	//    rotate it mid-rewrap via a wrapping provider, confirm SkippedConcurrent == 1
	//    and the concurrently rotated secret survives.
	epRace, _ := id.NewV7()
	envRaceOld := sealTestSecret(t, p1, orgID, epRace, []byte("old-secret-before-rotation-123456"))
	envRaceNew := sealTestSecret(t, p2, orgID, epRace, []byte("rotated-secret-wins-cas-123456789"))
	if _, err := pool.Raw().Exec(ctx,
		`INSERT INTO endpoints (id, organization_id, name, url, secret_encrypted, status)
		 VALUES ($1::uuid, $2::uuid, 'race-ep', 'https://example.com/r', $3, 'active')`,
		epRace, orgID, envRaceOld,
	); err != nil {
		t.Fatal(err)
	}

	racingProvider := &concurrentRotateProvider{
		inner: p2,
		onRewrap: func() {
			_, _ = pool.Raw().Exec(ctx, `UPDATE endpoints SET secret_encrypted = $2 WHERE id = $1::uuid`, epRace, envRaceNew)
		},
	}
	raceRep, err := RewrapEndpoints(ctx, pool.Raw(), racingProvider, RewrapOptions{
		TargetProvider: secrets.ProviderLocalFile,
		BatchSize:      10,
	})
	if err != nil {
		t.Fatalf("concurrent rewrap: %v", err)
	}
	if raceRep.SkippedConcurrent < 1 {
		t.Fatalf("expected SkippedConcurrent >= 1, got %+v", raceRep)
	}
	var finalRaceSecret string
	if err := pool.Raw().QueryRow(ctx, `SELECT secret_encrypted FROM endpoints WHERE id = $1::uuid`, epRace).Scan(&finalRaceSecret); err != nil {
		t.Fatal(err)
	}
	if finalRaceSecret != envRaceNew {
		t.Fatal("CAS fence failed: concurrent secret rotation was overwritten by stale rewrap")
	}

	// 5. Remove malformed endpoint and verify kek-1 STILL cannot retire because
	//    the delivery snapshot still references kek-1.
	if _, err := pool.Raw().Exec(ctx, `DELETE FROM endpoints WHERE id = $1::uuid`, epMalformed); err != nil {
		t.Fatal(err)
	}
	mid, err := Audit(ctx, pool.Raw(), AuditOptions{AllowedKIDs: []string{"kek-1", "kek-2"}, AllowedProviders: []string{kek.ProviderLocalFile}})
	if err != nil {
		t.Fatal(err)
	}
	if mid.CanRetire("kek-1") {
		t.Fatal("CanRetire(kek-1) returned true while retained delivery snapshot still references kek-1")
	}

	// 6. Remove delivery snapshot; now kek-1 has 0 refs across all tables -> safe to retire!
	if _, err := pool.Raw().Exec(ctx, `DELETE FROM deliveries WHERE id = $1::uuid`, delID); err != nil {
		t.Fatal(err)
	}
	after, err := Audit(ctx, pool.Raw(), AuditOptions{AllowedKIDs: []string{"kek-1", "kek-2"}, AllowedProviders: []string{kek.ProviderLocalFile}})
	if err != nil {
		t.Fatal(err)
	}
	if !after.CanRetire("kek-1") {
		t.Fatalf("CanRetire(kek-1) = false after clearing all refs; report=%+v", after)
	}
}

type concurrentRotateProvider struct {
	inner    kek.Provider
	onRewrap func()
	fired    bool
}

func (p *concurrentRotateProvider) CurrentKID() string { return p.inner.CurrentKID() }
func (p *concurrentRotateProvider) Wrap(ctx context.Context, dek []byte, c kek.Context) (kek.Wrapped, error) {
	return p.inner.Wrap(ctx, dek, c)
}
func (p *concurrentRotateProvider) Unwrap(ctx context.Context, w kek.Wrapped, c kek.Context) ([]byte, error) {
	if !p.fired && p.onRewrap != nil {
		p.fired = true
		p.onRewrap()
	}
	return p.inner.Unwrap(ctx, w, c)
}
