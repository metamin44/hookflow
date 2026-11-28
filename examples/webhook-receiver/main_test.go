package main

import (
	"bytes"
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"sync/atomic"
	"testing"
	"time"

	"github.com/metamin44/hookflow/sdk/go/webhook"
)

const (
	testDelivery1 = "11111111-1111-4111-8111-111111111111"
	testDelivery2 = "22222222-2222-4222-8222-222222222222"
	testEventUUID = "aaaaaaaa-aaaa-4aaa-8aaa-aaaaaaaaaaaa"
)

func syntheticSecret(seed byte) string {
	raw := make([]byte, webhook.SecretRawLength)
	for i := range raw {
		raw[i] = seed + byte(i)
	}
	return webhook.SecretPrefix + base64.StdEncoding.EncodeToString(raw)
}

func discardLogger() *slog.Logger {
	return slog.New(slog.NewTextHandler(io.Discard, nil))
}

func TestWebhookReceiverScenarios(t *testing.T) {
	currentSecret := syntheticSecret(0x11)
	previousSecret := syntheticSecret(0x22)
	wrongSecret := syntheticSecret(0x33)
	now := time.Date(2026, 11, 28, 12, 0, 0, 0, time.UTC)

	cfg := config{
		CurrentSecret:  currentSecret,
		PreviousSecret: previousSecret,
		MaxBodyBytes:   128,
		Tolerance:      webhook.DefaultTolerance,
		DedupeTTL:      time.Hour,
		DedupeMaxSize:  100,
	}
	verifier, err := buildVerifier(cfg, func() time.Time { return now })
	if err != nil {
		t.Fatalf("buildVerifier: %v", err)
	}
	deduper := newDemoInMemoryDeduplicator(cfg.DedupeTTL, cfg.DedupeMaxSize, func() time.Time { return now })

	var processed atomic.Int32
	mux := newMux(verifier, deduper, discardLogger(), func(_ context.Context, _ *webhook.Delivery, _ map[string]any) error {
		processed.Add(1)
		return nil
	})

	sendSigned := func(t *testing.T, deliveryID, secret string, body []byte, ts time.Time, extra map[string]string) *httptest.ResponseRecorder {
		t.Helper()
		headers, err := webhook.Sign(deliveryID, secret, body, ts)
		if err != nil {
			t.Fatalf("Sign: %v", err)
		}
		for k, v := range extra {
			headers.Set(k, v)
		}
		req := httptest.NewRequest(http.MethodPost, "/webhooks", bytes.NewReader(body))
		req.Header = headers
		rec := httptest.NewRecorder()
		mux.ServeHTTP(rec, req)
		return rec
	}

	t.Run("valid delivery accepted", func(t *testing.T) {
		rec := sendSigned(t, testDelivery1, currentSecret, []byte(`{"order_id":"ord_1"}`), now, map[string]string{
			webhook.HeaderEventID: testEventUUID,
		})
		if rec.Code != http.StatusOK {
			t.Fatalf("status = %d, want 200; body=%s", rec.Code, rec.Body.String())
		}
		if processed.Load() != 1 {
			t.Fatalf("processed = %d, want 1", processed.Load())
		}
	})

	t.Run("duplicate delivery deduplicated by signed webhook-id", func(t *testing.T) {
		// Simulate an automatic retry: same webhook-id, fresh timestamp and signature.
		rec := sendSigned(t, testDelivery1, currentSecret, []byte(`{"order_id":"ord_1"}`), now.Add(30*time.Second), nil)
		if rec.Code != http.StatusOK {
			t.Fatalf("status = %d, want 200", rec.Code)
		}
		var resp map[string]string
		if err := json.Unmarshal(rec.Body.Bytes(), &resp); err != nil {
			t.Fatal(err)
		}
		if resp["status"] != "duplicate" {
			t.Fatalf("status field = %q, want duplicate", resp["status"])
		}
		if processed.Load() != 1 {
			t.Fatalf("duplicate re-invoked handler: processed = %d", processed.Load())
		}
	})

	t.Run("previous secret accepted during rotation and untrusted event id does not collide", func(t *testing.T) {
		// Different signed webhook-id with the same untrusted X-HookFlow-Event-Id
		// must still be processed at the delivery layer.
		rec := sendSigned(t, testDelivery2, previousSecret, []byte(`{"order_id":"ord_1"}`), now, map[string]string{
			webhook.HeaderEventID: testEventUUID,
		})
		if rec.Code != http.StatusOK {
			t.Fatalf("status = %d, want 200; body=%s", rec.Code, rec.Body.String())
		}
		if processed.Load() != 2 {
			t.Fatalf("processed = %d, want 2", processed.Load())
		}
	})

	t.Run("invalid signature rejected", func(t *testing.T) {
		rec := sendSigned(t, "33333333-3333-4333-8333-333333333333", wrongSecret, []byte(`{"order_id":"ord_2"}`), now, nil)
		if rec.Code != http.StatusUnauthorized {
			t.Fatalf("status = %d, want 401", rec.Code)
		}
	})

	t.Run("tampered body rejected", func(t *testing.T) {
		headers, err := webhook.Sign("44444444-4444-4444-8444-444444444444", currentSecret, []byte(`{"amount":100}`), now)
		if err != nil {
			t.Fatal(err)
		}
		req := httptest.NewRequest(http.MethodPost, "/webhooks", bytes.NewReader([]byte(`{"amount":999}`)))
		req.Header = headers
		rec := httptest.NewRecorder()
		mux.ServeHTTP(rec, req)
		if rec.Code != http.StatusUnauthorized {
			t.Fatalf("status = %d, want 401", rec.Code)
		}
	})

	t.Run("stale timestamp rejected", func(t *testing.T) {
		stale := now.Add(-webhook.DefaultTolerance - time.Second)
		rec := sendSigned(t, "55555555-5555-4555-8555-555555555555", currentSecret, []byte(`{"order_id":"ord_3"}`), stale, nil)
		if rec.Code != http.StatusUnauthorized {
			t.Fatalf("status = %d, want 401", rec.Code)
		}
	})

	t.Run("oversized body rejected with 413", func(t *testing.T) {
		big := append([]byte(`{"data":"`), append(bytes.Repeat([]byte("x"), 140), []byte(`"}`)...)...)
		rec := sendSigned(t, "66666666-6666-4666-8666-666666666666", currentSecret, big, now, nil)
		if rec.Code != http.StatusRequestEntityTooLarge {
			t.Fatalf("status = %d, want 413", rec.Code)
		}
	})

	t.Run("wrong HTTP method returns 405 with Allow header", func(t *testing.T) {
		req := httptest.NewRequest(http.MethodGet, "/webhooks", nil)
		rec := httptest.NewRecorder()
		mux.ServeHTTP(rec, req)
		if rec.Code != http.StatusMethodNotAllowed || rec.Header().Get("Allow") != http.MethodPost {
			t.Fatalf("status=%d allow=%q, want 405 POST", rec.Code, rec.Header().Get("Allow"))
		}
	})
}

func TestWebhookReceiverFailureAllowsRetryAndDeduplicatesAfterSuccess(t *testing.T) {
	secret := syntheticSecret(0x55)
	now := time.Date(2026, 11, 28, 12, 0, 0, 0, time.UTC)
	verifier, err := buildVerifier(config{
		CurrentSecret: secret,
		MaxBodyBytes:  webhook.DefaultMaxBodyBytes,
		Tolerance:     webhook.DefaultTolerance,
	}, func() time.Time { return now })
	if err != nil {
		t.Fatal(err)
	}
	deduper := newDemoInMemoryDeduplicator(time.Hour, 100, func() time.Time { return now })

	var attempts atomic.Int32
	var shouldFail atomic.Bool
	shouldFail.Store(true)
	mux := newMux(verifier, deduper, discardLogger(), func(_ context.Context, _ *webhook.Delivery, _ map[string]any) error {
		attempts.Add(1)
		if shouldFail.Load() {
			return errors.New("downstream database temporarily unavailable")
		}
		return nil
	})

	send := func(t *testing.T, id string, body []byte, ts time.Time) *httptest.ResponseRecorder {
		t.Helper()
		h, err := webhook.Sign(id, secret, body, ts)
		if err != nil {
			t.Fatal(err)
		}
		req := httptest.NewRequest(http.MethodPost, "/webhooks", bytes.NewReader(body))
		req.Header = h
		rec := httptest.NewRecorder()
		mux.ServeHTTP(rec, req)
		return rec
	}

	const retryID = "77777777-7777-4777-8777-777777777777"
	body := []byte(`{"order_id":"ord_retry"}`)

	// Attempt 1: business handler fails with 500 -> must NOT poison deduplication.
	rec1 := send(t, retryID, body, now)
	if rec1.Code != http.StatusInternalServerError {
		t.Fatalf("attempt 1 status = %d, want 500", rec1.Code)
	}
	if attempts.Load() != 1 {
		t.Fatalf("attempt 1 handler calls = %d, want 1", attempts.Load())
	}

	// Attempt 2: automatic retry with same webhook-id must invoke handler and succeed.
	shouldFail.Store(false)
	rec2 := send(t, retryID, body, now.Add(15*time.Second))
	if rec2.Code != http.StatusOK {
		t.Fatalf("attempt 2 status = %d, want 200; body=%s", rec2.Code, rec2.Body.String())
	}
	var resp2 map[string]string
	if err := json.Unmarshal(rec2.Body.Bytes(), &resp2); err != nil {
		t.Fatal(err)
	}
	if resp2["status"] != "accepted" || attempts.Load() != 2 {
		t.Fatalf("attempt 2 resp=%v calls=%d, want accepted / 2", resp2, attempts.Load())
	}

	// Attempt 3: duplicate after success returns 200 duplicate without re-running handler.
	rec3 := send(t, retryID, body, now.Add(30*time.Second))
	if rec3.Code != http.StatusOK {
		t.Fatalf("attempt 3 status = %d, want 200", rec3.Code)
	}
	var resp3 map[string]string
	if err := json.Unmarshal(rec3.Body.Bytes(), &resp3); err != nil {
		t.Fatal(err)
	}
	if resp3["status"] != "duplicate" || attempts.Load() != 2 {
		t.Fatalf("attempt 3 resp=%v calls=%d, want duplicate / 2", resp3, attempts.Load())
	}

	// Malformed JSON (400) must not pollute deduplication state either.
	const badJSONID = "88888888-8888-4888-8888-888888888888"
	badRec := send(t, badJSONID, []byte(`[]`), now)
	if badRec.Code != http.StatusBadRequest {
		t.Fatalf("non-object JSON status = %d, want 400", badRec.Code)
	}
	goodRec := send(t, badJSONID, []byte(`{"ok":true}`), now.Add(time.Second))
	if goodRec.Code != http.StatusOK || attempts.Load() != 3 {
		t.Fatalf("follow-up valid JSON status=%d calls=%d, want 200 / 3", goodRec.Code, attempts.Load())
	}
}

func TestWebhookReceiverConcurrentInFlightDeduplication(t *testing.T) {
	secret := syntheticSecret(0x66)
	now := time.Date(2026, 11, 28, 12, 0, 0, 0, time.UTC)
	verifier, err := buildVerifier(config{
		CurrentSecret: secret,
		MaxBodyBytes:  webhook.DefaultMaxBodyBytes,
		Tolerance:     webhook.DefaultTolerance,
	}, func() time.Time { return now })
	if err != nil {
		t.Fatal(err)
	}

	runCase := func(t *testing.T, firstErr error, wantAfterStatus string, wantFinalCalls int32) {
		t.Helper()
		deduper := newDemoInMemoryDeduplicator(time.Hour, 100, func() time.Time { return now })
		started := make(chan struct{})
		release := make(chan struct{})
		var calls atomic.Int32

		mux := newMux(verifier, deduper, discardLogger(), func(_ context.Context, _ *webhook.Delivery, _ map[string]any) error {
			n := calls.Add(1)
			if n == 1 {
				close(started)
				<-release
				return firstErr
			}
			return nil
		})

		const id = "99999999-9999-4999-8999-999999999999"
		body := []byte(`{"order_id":"ord_race"}`)
		makeReq := func(ts time.Time) *http.Request {
			h, err := webhook.Sign(id, secret, body, ts)
			if err != nil {
				t.Fatal(err)
			}
			req := httptest.NewRequest(http.MethodPost, "/webhooks", bytes.NewReader(body))
			req.Header = h
			return req
		}

		firstDone := make(chan int, 1)
		go func() {
			rec := httptest.NewRecorder()
			mux.ServeHTTP(rec, makeReq(now))
			firstDone <- rec.Code
		}()

		select {
		case <-started:
		case <-time.After(2 * time.Second):
			t.Fatal("first request did not enter business handler")
		}

		// Concurrent duplicate arrives while first request is in flight: must get 503
		// without executing business handler concurrently.
		rec2 := httptest.NewRecorder()
		mux.ServeHTTP(rec2, makeReq(now.Add(time.Second)))
		if rec2.Code != http.StatusServiceUnavailable {
			t.Fatalf("concurrent in-flight status = %d, want 503", rec2.Code)
		}
		if calls.Load() != 1 {
			t.Fatalf("concurrent duplicate executed handler: calls = %d, want 1", calls.Load())
		}

		close(release)
		firstCode := <-firstDone
		if firstErr == nil && firstCode != http.StatusOK {
			t.Fatalf("first request status = %d, want 200", firstCode)
		}
		if firstErr != nil && firstCode != http.StatusInternalServerError {
			t.Fatalf("first request status = %d, want 500", firstCode)
		}

		// Follow-up request after first request finishes.
		rec3 := httptest.NewRecorder()
		mux.ServeHTTP(rec3, makeReq(now.Add(2*time.Second)))
		if rec3.Code != http.StatusOK {
			t.Fatalf("third request status = %d, want 200", rec3.Code)
		}
		var resp3 map[string]string
		if err := json.Unmarshal(rec3.Body.Bytes(), &resp3); err != nil {
			t.Fatal(err)
		}
		if resp3["status"] != wantAfterStatus || calls.Load() != wantFinalCalls {
			t.Fatalf("third request resp=%v calls=%d, want %q / %d", resp3, calls.Load(), wantAfterStatus, wantFinalCalls)
		}
	}

	t.Run("first succeeds then third deduplicated", func(t *testing.T) {
		runCase(t, nil, "duplicate", 1)
	})
	t.Run("first fails then third processes", func(t *testing.T) {
		runCase(t, errors.New("boom"), "accepted", 2)
	})
}

func TestDeduplicatorEvictionPreservesInFlightEntries(t *testing.T) {
	now := time.Date(2026, 11, 28, 12, 0, 0, 0, time.UTC)
	deduper := newDemoInMemoryDeduplicator(time.Hour, 2, func() time.Time { return now })

	if got := deduper.Begin("in-flight-id"); got != dedupeAcquired {
		t.Fatalf("Begin(in-flight-id) = %v, want acquired", got)
	}
	if got := deduper.Begin("completed-old"); got != dedupeAcquired {
		t.Fatalf("Begin(completed-old) = %v, want acquired", got)
	}
	deduper.Complete("completed-old")

	// Capacity is 2; adding a third entry must evict completed-old, NEVER in-flight-id.
	now = now.Add(time.Minute)
	if got := deduper.Begin("completed-new"); got != dedupeAcquired {
		t.Fatalf("Begin(completed-new) = %v, want acquired", got)
	}
	deduper.Complete("completed-new")

	if got := deduper.Begin("in-flight-id"); got != dedupeInFlight {
		t.Fatalf("in-flight entry was evicted: Begin = %v, want in-flight", got)
	}
	// Abort on completed entry must be a no-op.
	deduper.Abort("completed-new")
	if got := deduper.Begin("completed-new"); got != dedupeDuplicate {
		t.Fatalf("Abort removed completed entry: Begin = %v, want duplicate", got)
	}
}

func TestRunServerGracefulShutdown(t *testing.T) {
	secret := syntheticSecret(0x44)
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()

	ready := make(chan string, 1)
	errCh := make(chan error, 1)
	go func() {
		errCh <- runServer(ctx, config{
			ListenAddr:    "127.0.0.1:0",
			CurrentSecret: secret,
			MaxBodyBytes:  webhook.DefaultMaxBodyBytes,
			Tolerance:     webhook.DefaultTolerance,
			DedupeTTL:     time.Hour,
			DedupeMaxSize: 100,
		}, discardLogger(), ready)
	}()

	var addr string
	select {
	case addr = <-ready:
	case err := <-errCh:
		t.Fatalf("server exited prematurely: %v", err)
	case <-time.After(3 * time.Second):
		t.Fatal("timed out waiting for server startup")
	}

	req, err := http.NewRequestWithContext(context.Background(), http.MethodGet, "http://"+addr+"/healthz", nil)
	if err != nil {
		t.Fatal(err)
	}
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatalf("GET /healthz: %v", err)
	}
	_ = resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("/healthz status = %d, want 200", resp.StatusCode)
	}

	cancel()
	select {
	case err := <-errCh:
		if err != nil {
			t.Fatalf("graceful shutdown error: %v", err)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("timed out waiting for graceful shutdown")
	}
}
