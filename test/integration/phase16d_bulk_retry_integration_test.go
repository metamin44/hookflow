//go:build integration

package integration_test

import (
	"context"
	"encoding/json"
	"net/http"
	"sync"
	"testing"
	"time"

	"github.com/metamin44/hookflow/internal/modules/apikey"
)

type bulkRetryDoc struct {
	Summary struct {
		Requested int `json:"requested"`
		Retried   int `json:"retried"`
		Failed    int `json:"failed"`
	} `json:"summary"`
	Results []struct {
		DeliveryID    string `json:"delivery_id"`
		Status        string `json:"status"`
		NewDeliveryID string `json:"new_delivery_id"`
		EventID       string `json:"event_id"`
		EndpointID    string `json:"endpoint_id"`
		Generation    int    `json:"generation"`
		State         string `json:"state"`
		ErrorCode     string `json:"error_code"`
	} `json:"results"`
}

func TestBulkDeliveryRetryMixedOutcomesOrderingReplayAndConflictIntegration(t *testing.T) {
	f := newMgmtFixture(t, mgmtOptions{})
	f.cleanupOrgRows(f.orgID)
	token, _ := f.retryKey("endpoints:write", "deliveries:retry", "deliveries:read")

	epActive := f.createRetryEndpoint(token, "bulk-active")
	epPaused := f.createRetryEndpoint(token, "bulk-paused")
	wantStatus(t, f.do(http.MethodPatch, f.endpoint(epPaused.ID), token, `{"status":"paused"}`, "If-Match", "*"),
		http.StatusOK, "pause endpoint")

	evValid := mustID(t)
	f.seedRetryEvent(evValid, "order.created", time.Now().UTC().Add(24*time.Hour))
	evExpired := mustID(t)
	f.seedRetryEvent(evExpired, "order.created", time.Now().UTC().Add(-time.Minute))

	dEligible1 := f.seedRetrySource(evValid, epActive.ID, "failed", ptrTime(time.Now().UTC().Add(-time.Hour)), nil)
	evSucceeded := mustID(t)
	f.seedRetryEvent(evSucceeded, "order.created", time.Now().UTC().Add(24*time.Hour))
	dSucceeded := f.seedRetrySource(evSucceeded, epActive.ID, "succeeded", ptrTime(time.Now().UTC().Add(-time.Hour)), nil)
	// Note: unique (event_id, endpoint_id, generation) -> use separate event for second active delivery
	evValid2 := mustID(t)
	f.seedRetryEvent(evValid2, "order.created", time.Now().UTC().Add(24*time.Hour))
	dEligible2 := f.seedRetrySource(evValid2, epActive.ID, "failed", ptrTime(time.Now().UTC().Add(-time.Hour)), nil)

	evLeased := mustID(t)
	f.seedRetryEvent(evLeased, "order.created", time.Now().UTC().Add(24*time.Hour))
	dLeased := f.seedRetrySource(evLeased, epActive.ID, "failed", ptrTime(time.Now().UTC().Add(-time.Hour)), ptrTime(time.Now().UTC().Add(10*time.Minute)))

	dEventExpired := f.seedRetrySource(evExpired, epActive.ID, "failed", ptrTime(time.Now().UTC().Add(-time.Hour)), nil)
	dPausedEp := f.seedRetrySource(evValid2, epPaused.ID, "failed", ptrTime(time.Now().UTC().Add(-time.Hour)), nil)
	dNonexistent := mustID(t)

	// Foreign delivery owned by another tenant must report exact same "not_found" as dNonexistent.
	foreignOrg := mustID(t)
	if _, err := f.pool.Exec(context.Background(),
		`INSERT INTO organizations (id, name, status) VALUES ($1::uuid, $2, 'active')`,
		foreignOrg, "foreign-bulk-"+foreignOrg); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		_, _ = f.pool.Exec(context.Background(), `DELETE FROM organizations WHERE id = $1::uuid`, foreignOrg)
	})
	foreignTok := f.createKeyFor(foreignOrg, "f-ep", apikey.ScopeEndpointsWrite)
	foreignEpReply := f.do(http.MethodPost, "/v1/organizations/"+foreignOrg+"/endpoints", foreignTok,
		`{"name":"f","url":"https://receiver.invalid/f"}`)
	wantStatus(t, foreignEpReply, http.StatusCreated, "create foreign endpoint")
	foreignEp := decodeMgmt[endpointDoc](t, foreignEpReply)
	foreignEvent := mustID(t)
	if _, err := f.pool.Exec(context.Background(),
		`INSERT INTO events (id, organization_id, type, payload, destination_count, received_at, expires_at)
		 VALUES ($1::uuid, $2::uuid, 'order.created', '{"ok":true}'::jsonb, 1, now() - interval '2 hours', now() + interval '24 hours')`,
		foreignEvent, foreignOrg); err != nil {
		t.Fatal(err)
	}
	dForeign := mustID(t)
	f.seedDelivery(foreignOrg, seedDelivery{
		ID: dForeign, EventID: foreignEvent, EndpointID: foreignEp.ID,
		State: "failed", CreatedAt: time.Now().UTC().Add(-time.Hour),
		AttemptCount: 1, CompletedAt: ptrTime(time.Now().UTC()), Generation: 1,
	})

	orderedIDs := []string{
		dNonexistent,
		dEligible1,
		dSucceeded,
		dForeign,
		dLeased,
		dEventExpired,
		dPausedEp,
		dEligible2,
	}
	reqBytes, _ := json.Marshal(map[string]any{"delivery_ids": orderedIDs})
	reply := f.do(http.MethodPost, "/v1/deliveries/retry", token, string(reqBytes), "Idempotency-Key", "bulk-key-1")
	wantStatus(t, reply, http.StatusOK, "bulk retry")

	doc := decodeMgmt[bulkRetryDoc](t, reply)
	if doc.Summary.Requested != len(orderedIDs) || doc.Summary.Retried != 2 || doc.Summary.Failed != 6 {
		t.Fatalf("unexpected summary: %+v", doc.Summary)
	}
	wantCodes := []string{
		"not_found",
		"",
		"delivery_not_retryable",
		"not_found",
		"delivery_leased",
		"event_expired",
		"endpoint_ineligible",
		"",
	}
	for i, wantID := range orderedIDs {
		got := doc.Results[i]
		if got.DeliveryID != wantID {
			t.Fatalf("result[%d] delivery_id = %s, want %s (order mismatch)", i, got.DeliveryID, wantID)
		}
		if wantCodes[i] == "" {
			if got.Status != "retried" || got.Generation != 2 || got.State != "pending" || got.NewDeliveryID == "" {
				t.Fatalf("result[%d] unexpected retried payload: %+v", i, got)
			}
			if f.countOutboxFor(got.NewDeliveryID) != 1 {
				t.Fatalf("expected 1 outbox row for retried delivery %s", got.NewDeliveryID)
			}
		} else {
			if got.Status != "failed" || got.ErrorCode != wantCodes[i] {
				t.Fatalf("result[%d] = (%s, %s), want (failed, %s)", i, got.Status, got.ErrorCode, wantCodes[i])
			}
		}
	}

	// Verify exact idempotent replay preserves bytes/results and adds no generations or outbox rows.
	replay := f.do(http.MethodPost, "/v1/deliveries/retry", token, string(reqBytes), "Idempotency-Key", "bulk-key-1")
	wantStatus(t, replay, http.StatusOK, "bulk retry replay")
	if replay.header.Get("HookFlow-Idempotent-Replay") != "true" {
		t.Fatal("missing HookFlow-Idempotent-Replay: true")
	}
	replayDoc := decodeMgmt[bulkRetryDoc](t, replay)
	if replayDoc.Results[1].NewDeliveryID != doc.Results[1].NewDeliveryID ||
		replayDoc.Results[7].NewDeliveryID != doc.Results[7].NewDeliveryID {
		t.Fatalf("replay created different IDs: %+v vs %+v", replayDoc, doc)
	}

	// Conflicting request hash on live key -> 409 idempotency_key_conflict.
	conflictReq, _ := json.Marshal(map[string]any{"delivery_ids": []string{dEligible2, dEligible1}})
	wantProblem(t, f.do(http.MethodPost, "/v1/deliveries/retry", token, string(conflictReq), "Idempotency-Key", "bulk-key-1"),
		http.StatusConflict, "idempotency_key_conflict", "")

	// Source deliveries stayed completely immutable in state 'failed', generation 1.
	for _, srcID := range []string{dEligible1, dEligible2} {
		row := f.readRetryGridRow(srcID)
		if row.State != "failed" || row.Generation != 1 || row.ParentDeliveryID != nil {
			t.Fatalf("source delivery %s mutated: %+v", srcID, row)
		}
	}
	if f.auditCount("delivery.bulk_retried") != 1 {
		t.Fatalf("expected 1 bulk_retried audit row")
	}
}

func TestBulkRetryConcurrencyDeadlockFreeGenerationsAndRollbackIntegration(t *testing.T) {
	f := newMgmtFixture(t, mgmtOptions{})
	f.cleanupOrgRows(f.orgID)
	token, _ := f.retryKey("endpoints:write", "deliveries:retry")

	epA := f.createRetryEndpoint(token, "conc-a")
	epB := f.createRetryEndpoint(token, "conc-b")
	ev1 := mustID(t)
	ev2 := mustID(t)
	f.seedRetryEvent(ev1, "order.created", time.Now().UTC().Add(24*time.Hour))
	f.seedRetryEvent(ev2, "order.created", time.Now().UTC().Add(24*time.Hour))

	dA := f.seedRetrySource(ev1, epA.ID, "failed", ptrTime(time.Now().UTC().Add(-time.Hour)), nil)
	dB := f.seedRetrySource(ev2, epB.ID, "failed", ptrTime(time.Now().UTC().Add(-time.Hour)), nil)

	// Run concurrent reverse-ordered bulk retries + single retry to stress lock ordering (no deadlocks!).
	var wg sync.WaitGroup
	statuses := make(chan int, 6)
	wg.Add(3)
	go func() {
		defer wg.Done()
		body, _ := json.Marshal(map[string]any{"delivery_ids": []string{dA, dB}})
		statuses <- f.status(http.MethodPost, "/v1/deliveries/retry", token, string(body), "Idempotency-Key", "conc-bulk-ab")
	}()
	go func() {
		defer wg.Done()
		body, _ := json.Marshal(map[string]any{"delivery_ids": []string{dB, dA}})
		statuses <- f.status(http.MethodPost, "/v1/deliveries/retry", token, string(body), "Idempotency-Key", "conc-bulk-ba")
	}()
	go func() {
		defer wg.Done()
		statuses <- f.status(http.MethodPost, f.retryPath(dA), token, "", "Idempotency-Key", "conc-single-a")
	}()
	wg.Wait()
	close(statuses)
	for st := range statuses {
		if st != http.StatusOK && st != http.StatusCreated {
			t.Fatalf("concurrent retry failure status %d (possible deadlock)", st)
		}
	}

	// Verify unique monotonic generations (1, 2, 3, 4) for dA's lineage and (1, 2, 3) for dB's lineage.
	var genCountA, maxGenA int
	if err := f.pool.QueryRow(context.Background(),
		`SELECT count(*), max(generation) FROM deliveries WHERE organization_id = $1::uuid AND event_id = $2::uuid AND endpoint_id = $3::uuid`,
		f.orgID, ev1, epA.ID).Scan(&genCountA, &maxGenA); err != nil || genCountA != 4 || maxGenA != 4 {
		t.Fatalf("concurrent generations for dA lineage: count=%d max=%d err=%v", genCountA, maxGenA, err)
	}
	var genCountB, maxGenB int
	if err := f.pool.QueryRow(context.Background(),
		`SELECT count(*), max(generation) FROM deliveries WHERE organization_id = $1::uuid AND event_id = $2::uuid AND endpoint_id = $3::uuid`,
		f.orgID, ev2, epB.ID).Scan(&genCountB, &maxGenB); err != nil || genCountB != 3 || maxGenB != 3 {
		t.Fatalf("concurrent generations for dB lineage: count=%d max=%d err=%v", genCountB, maxGenB, err)
	}

	// Verify whole-transaction rollback when a DB failure occurs after InsertRetry + Outbox insert.
	beforeDeliveries := f.countDeliveries()
	var beforeOutbox int
	if err := f.pool.QueryRow(context.Background(),
		`SELECT count(*) FROM outbox_messages WHERE organization_id = $1::uuid`, f.orgID).Scan(&beforeOutbox); err != nil {
		t.Fatal(err)
	}
	if _, err := f.pool.Exec(context.Background(), `
		CREATE OR REPLACE FUNCTION test_fail_bulk_retry_insert() RETURNS trigger LANGUAGE plpgsql AS $$
		BEGIN
			IF NEW.idempotency_key = 'force-rollback-key' THEN
				RAISE EXCEPTION 'simulated database failure';
			END IF;
			RETURN NEW;
		END $$;
		CREATE TRIGGER trg_test_fail_bulk_retry
			BEFORE INSERT ON delivery_bulk_retry_requests
			FOR EACH ROW EXECUTE FUNCTION test_fail_bulk_retry_insert();
	`); err != nil {
		t.Fatalf("install rollback trigger: %v", err)
	}
	t.Cleanup(func() {
		_, _ = f.pool.Exec(context.Background(), `
			DROP TRIGGER IF EXISTS trg_test_fail_bulk_retry ON delivery_bulk_retry_requests;
			DROP FUNCTION IF EXISTS test_fail_bulk_retry_insert();
		`)
	})

	rollbackBody, _ := json.Marshal(map[string]any{"delivery_ids": []string{dA, dB}})
	wantProblem(t, f.do(http.MethodPost, "/v1/deliveries/retry", token, string(rollbackBody), "Idempotency-Key", "force-rollback-key"),
		http.StatusInternalServerError, "internal_error", "")
	if gotDeliveries := f.countDeliveries(); gotDeliveries != beforeDeliveries {
		t.Fatalf("rollback leaked deliveries: got %d want %d", gotDeliveries, beforeDeliveries)
	}
	var afterOutbox int
	if err := f.pool.QueryRow(context.Background(),
		`SELECT count(*) FROM outbox_messages WHERE organization_id = $1::uuid`, f.orgID).Scan(&afterOutbox); err != nil {
		t.Fatal(err)
	}
	if afterOutbox != beforeOutbox {
		t.Fatalf("rollback leaked outbox rows: got %d want %d", afterOutbox, beforeOutbox)
	}

	// Verify expired key takeover creates clean new generation.
	if _, err := f.pool.Exec(context.Background(),
		`UPDATE delivery_bulk_retry_requests SET created_at = now() - interval '73 hours', expires_at = now() - interval '1 hour' WHERE organization_id = $1::uuid AND idempotency_key = 'conc-bulk-ab'`,
		f.orgID); err != nil {
		t.Fatal(err)
	}
	bodyAB, _ := json.Marshal(map[string]any{"delivery_ids": []string{dA}})
	wantStatus(t, f.do(http.MethodPost, "/v1/deliveries/retry", token, string(bodyAB), "Idempotency-Key", "conc-bulk-ab"),
		http.StatusOK, "expired bulk retry takeover")
}
