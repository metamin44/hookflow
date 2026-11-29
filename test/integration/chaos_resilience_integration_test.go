//go:build integration

package integration_test

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"sync/atomic"
	"testing"
	"time"

	"github.com/metamin44/hookflow/internal/app/outbox"
	"github.com/metamin44/hookflow/internal/app/publisher"
	"github.com/metamin44/hookflow/internal/app/recovery"
	"github.com/metamin44/hookflow/internal/platform/config"
	"github.com/metamin44/hookflow/internal/platform/kek"
)

type toggleKEKProvider struct {
	inner       kek.Provider
	unavailable atomic.Bool
}

func (p *toggleKEKProvider) CurrentKID() string { return p.inner.CurrentKID() }

func (p *toggleKEKProvider) Wrap(ctx context.Context, dek []byte, wrapCtx kek.Context) (kek.Wrapped, error) {
	if p.unavailable.Load() {
		return kek.Wrapped{}, fmt.Errorf("%w: injected chaos outage", kek.ErrTransient)
	}
	return p.inner.Wrap(ctx, dek, wrapCtx)
}

func (p *toggleKEKProvider) Unwrap(ctx context.Context, w kek.Wrapped, wrapCtx kek.Context) ([]byte, error) {
	if p.unavailable.Load() {
		return nil, fmt.Errorf("%w: injected chaos outage", kek.ErrTransient)
	}
	return p.inner.Unwrap(ctx, w, wrapCtx)
}

func runRecoveryOnce(t *testing.T, f *fixture, staleAfter time.Duration) recovery.Report {
	t.Helper()
	sweep, err := recovery.NewSweep(f.pool, recovery.Options{
		Budget: recovery.Budget{
			Total:  15 * time.Second,
			Expire: recovery.PassBudget{MaxCandidates: 50, MaxDuration: 3 * time.Second},
			Repair: recovery.PassBudget{MaxCandidates: 50, MaxDuration: 3 * time.Second},
			ReArm:  recovery.PassBudget{MaxCandidates: 50, MaxDuration: 3 * time.Second},
			Stale:  recovery.PassBudget{MaxCandidates: 50, MaxDuration: 3 * time.Second},
		},
		StalePublishedAfter: staleAfter,
		BuildMessage:        recovery.BuildMessage,
		Logger:              f.logger,
	})
	if err != nil {
		t.Fatalf("create recovery sweep: %v", err)
	}
	report, err := sweep.Run(context.Background())
	if err != nil {
		t.Fatalf("run recovery sweep: %v", err)
	}
	return report
}

// TestChaosSecretProviderOutageAndRecovery injects a transient KEK provider
// outage, verifies OD-P14-07 Option 2A paced retry with zero attempts/expiry,
// restores the provider, and confirms end-to-end signed delivery succeeds.
func TestChaosSecretProviderOutageAndRecovery(t *testing.T) {
	f := newFixture(t)

	var received atomic.Int32
	receiver := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("webhook-signature") == "" {
			w.WriteHeader(http.StatusUnauthorized)
			return
		}
		received.Add(1)
		w.WriteHeader(http.StatusOK)
	}))
	defer receiver.Close()

	flaky := &toggleKEKProvider{inner: f.provider}
	flaky.unavailable.Store(true)

	secretEnvelope := f.sealSecret(t, []byte("whsec_chaos_recovery_secret_0123456789"))
	seeded := f.seedDelivery(t, deliverySeed{
		state:  "pending",
		url:    deliveryTestURL,
		secret: secretEnvelope,
	})
	outbox1 := f.seedOutbox(t, seeded.id, 1, "published", time.Now().Add(-time.Second), time.Now().Add(-time.Second))

	cfg := testWorkerConfig(1)
	cfg.DecryptFailurePacing = 50 * time.Millisecond
	runtime, _, _ := f.newWorkerWith(t, cfg, pinnedClient(t, receiver), testSecurityConfig(), flaky, nil)
	consumer := f.newConsumer(t, cfg, runtime)
	run := startConsumer(t, consumer)
	defer run.stop(t)

	eventually(t, 8*time.Second, "worker ready", func() error {
		if f.metricValue(t, "hookflow_worker_ready") != 1 {
			return fmt.Errorf("worker not ready")
		}
		return nil
	})

	f.publishPointer(t, seeded.id, outbox1, 1)

	// Under KEK outage: delivery remains pending with dispatch_seq=2 (zero HTTP
	// attempts so it does not enter 'retrying'), and KEK unwrap error metric incremented.
	var seq2OutboxID string
	eventually(t, 8*time.Second, "paced retry scheduled after KEK outage", func() error {
		rec := f.readDelivery(t, seeded.id)
		if rec.state != "pending" || rec.dispatchSeq != 2 {
			return fmt.Errorf("state=%s dispatch_seq=%d", rec.state, rec.dispatchSeq)
		}
		outboxes := f.readOutboxes(t, seeded.id)
		if len(outboxes) != 2 || outboxes[1].sequence != 2 {
			return fmt.Errorf("outbox count=%d", len(outboxes))
		}
		seq2OutboxID = outboxes[1].id
		return nil
	})
	if got := f.attemptCount(t, seeded.id); got != 0 {
		t.Fatalf("attempt_count during KEK outage = %d, want 0", got)
	}
	if got := received.Load(); got != 0 {
		t.Fatalf("receiver hits during KEK outage = %d, want 0", got)
	}
	if got := f.metricValue(t, "hookflow_kek_unwrap_errors_total"); got < 1 {
		t.Fatalf("hookflow_kek_unwrap_errors_total = %d, want >= 1", got)
	}

	// Restore the KEK provider, make the paced retry immediately due, mark
	// seq=2 published, and dispatch pointer.
	flaky.unavailable.Store(false)
	if _, err := f.pool.Exec(context.Background(),
		`UPDATE deliveries SET next_attempt_at = clock_timestamp() - interval '1 second'
		  WHERE id = $1::uuid`, seeded.id,
	); err != nil {
		t.Fatalf("make paced retry due: %v", err)
	}
	if _, err := f.pool.Exec(context.Background(),
		`UPDATE outbox_messages SET status = 'published', published_at = clock_timestamp(), available_at = clock_timestamp() - interval '1 second'
		  WHERE id = $1::uuid`, seq2OutboxID,
	); err != nil {
		t.Fatalf("mark seq 2 outbox published: %v", err)
	}
	f.publishPointer(t, seeded.id, seq2OutboxID, 2)

	eventually(t, 8*time.Second, "delivery succeeds after KEK recovery", func() error {
		rec := f.readDelivery(t, seeded.id)
		if rec.state != "succeeded" {
			return fmt.Errorf("state=%s", rec.state)
		}
		return nil
	})
	if got := received.Load(); got != 1 {
		t.Fatalf("receiver hits after KEK recovery = %d, want 1", got)
	}
	if got := f.attemptCount(t, seeded.id); got != 1 {
		t.Fatalf("attempt_count after KEK recovery = %d, want 1", got)
	}
}

// TestChaosWorkerLeaseExpiryAndStaleWorkerFencing proves that when a worker
// stalls past its lease, Recovery advances generation N+1, a replacement worker
// completes the delivery, and the returning stale worker is fenced without
// duplicate attempt rows or corrupted accounting.
func TestChaosWorkerLeaseExpiryAndStaleWorkerFencing(t *testing.T) {
	f := newFixture(t)

	httpStarted := make(chan struct{})
	releaseFirst := make(chan struct{})
	var httpCalls atomic.Int32
	receiver := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		n := httpCalls.Add(1)
		if n == 1 {
			close(httpStarted)
			<-releaseFirst
		}
		w.WriteHeader(http.StatusOK)
	}))
	defer receiver.Close()

	seeded := f.seedDelivery(t, deliverySeed{
		state: "pending",
		url:   deliveryTestURL,
	})
	outbox1 := f.seedOutbox(t, seeded.id, 1, "published", time.Now().Add(-time.Second), time.Now().Add(-time.Second))

	cfg := testWorkerConfig(2)
	cfg.HTTPDeadline = 4 * time.Second
	cfg.LeaseDuration = 6 * time.Second
	runtime, _, _ := f.newWorker(t, cfg, pinnedClient(t, receiver))
	consumer := f.newConsumer(t, cfg, runtime)
	run := startConsumer(t, consumer)
	defer run.stop(t)

	eventually(t, 8*time.Second, "worker ready", func() error {
		if f.metricValue(t, "hookflow_worker_ready") != 1 {
			return fmt.Errorf("worker not ready")
		}
		return nil
	})

	f.publishPointer(t, seeded.id, outbox1, 1)

	select {
	case <-httpStarted:
	case <-time.After(8 * time.Second):
		t.Fatal("first worker never reached HTTP receiver")
	}

	// Simulate lease expiry while first worker is stalled in HTTP.
	f.expireWorkerLease(t, seeded.id)
	summary := runRecoveryOnce(t, f, time.Minute)
	if summary.Stale.Applied != 1 {
		t.Fatalf("recovery stale applied = %d, want 1", summary.Stale.Applied)
	}

	outboxes := f.readOutboxes(t, seeded.id)
	if len(outboxes) != 2 || outboxes[1].sequence != 2 {
		t.Fatalf("expected generation 2 outbox row after recovery, got %+v", outboxes)
	}
	if _, err := f.pool.Exec(context.Background(),
		`UPDATE outbox_messages SET status = 'published', published_at = clock_timestamp(), available_at = clock_timestamp()
		  WHERE id = $1::uuid`, outboxes[1].id,
	); err != nil {
		t.Fatalf("mark seq 2 outbox published: %v", err)
	}
	f.publishPointer(t, seeded.id, outboxes[1].id, 2)

	// Generation 2 completes cleanly before stale worker 1 finishes HTTP.
	eventually(t, 8*time.Second, "generation 2 succeeds", func() error {
		rec := f.readDelivery(t, seeded.id)
		if rec.state != "succeeded" || rec.dispatchSeq != 2 {
			return fmt.Errorf("state=%s seq=%d", rec.state, rec.dispatchSeq)
		}
		return nil
	})

	// Release stale worker 1 and confirm its completion is fenced.
	close(releaseFirst)
	eventually(t, 8*time.Second, "queue drained after stale worker finishes", func() error {
		info := f.queueInfo(t, "hookflow.dispatch.q")
		if info.MessagesReady != 0 || info.MessagesUnacknowledged != 0 {
			return fmt.Errorf("ready=%d unacked=%d", info.MessagesReady, info.MessagesUnacknowledged)
		}
		return nil
	})

	rec := f.readDelivery(t, seeded.id)
	if rec.state != "succeeded" || rec.attemptCount != 1 {
		t.Fatalf("post-fence delivery state=%s attempt_count=%d, want succeeded/1", rec.state, rec.attemptCount)
	}
	if got := f.attemptCount(t, seeded.id); got != 1 {
		t.Fatalf("committed delivery_attempts = %d, want 1 (stale worker must be fenced)", got)
	}
	if got := httpCalls.Load(); got != 2 {
		t.Fatalf("HTTP calls = %d, want 2 (at-least-once delivery semantics)", got)
	}
}

// TestChaosBrokerDisconnectReconnectAndRecovery force-closes the Worker's
// RabbitMQ connection, verifies automatic reconnect + readiness restoration,
// and confirms Recovery N+1 delivers work whose prior pointer was lost.
func TestChaosBrokerDisconnectReconnectAndRecovery(t *testing.T) {
	f := newFixture(t)

	var hits atomic.Int32
	receiver := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		hits.Add(1)
		w.WriteHeader(http.StatusOK)
	}))
	defer receiver.Close()

	cfg := testWorkerConfig(1)
	runtime, _, _ := f.newWorker(t, cfg, pinnedClient(t, receiver))
	consumer := f.newConsumer(t, cfg, runtime)
	run := startConsumer(t, consumer)
	defer run.stop(t)

	eventually(t, 8*time.Second, "initial worker ready", func() error {
		if f.metricValue(t, "hookflow_worker_ready") != 1 {
			return fmt.Errorf("worker not ready")
		}
		return nil
	})

	connName := f.waitOwnConnection(t, f.consumerConnectionName)
	f.closeConnection(t, connName)

	eventually(t, 12*time.Second, "worker reconnects after broker disconnect", func() error {
		if f.metricValue(t, "hookflow_worker_reconnect_total") < 1 {
			return fmt.Errorf("reconnect count is 0")
		}
		if f.metricValue(t, "hookflow_worker_ready") != 1 {
			return fmt.Errorf("worker not ready after reconnect")
		}
		return nil
	})

	// Seed a delivery whose seq=1 pointer was "lost" during the outage
	// (published_at older than StalePublishedAfter), run Recovery, and confirm
	// the reconnected worker delivers the generated seq=2 pointer.
	seeded := f.seedDelivery(t, deliverySeed{state: "pending", url: deliveryTestURL})
	old := time.Now().Add(-10 * time.Minute)
	f.seedOutbox(t, seeded.id, 1, "published", old, old)

	summary := runRecoveryOnce(t, f, 2*time.Minute)
	if summary.Stale.Applied != 1 {
		t.Fatalf("recovery stale applied = %d, want 1", summary.Stale.Applied)
	}
	outboxes := f.readOutboxes(t, seeded.id)
	if len(outboxes) != 2 || outboxes[1].sequence != 2 {
		t.Fatalf("expected seq=2 outbox row, got %+v", outboxes)
	}
	if _, err := f.pool.Exec(context.Background(),
		`UPDATE outbox_messages SET status = 'published', published_at = clock_timestamp(), available_at = clock_timestamp()
		  WHERE id = $1::uuid`, outboxes[1].id,
	); err != nil {
		t.Fatalf("mark seq=2 published: %v", err)
	}
	f.publishPointer(t, seeded.id, outboxes[1].id, 2)

	eventually(t, 8*time.Second, "reconnected worker delivers recovered work", func() error {
		rec := f.readDelivery(t, seeded.id)
		if rec.state != "succeeded" {
			return fmt.Errorf("state=%s", rec.state)
		}
		return nil
	})
	if got := hits.Load(); got != 1 {
		t.Fatalf("receiver hits = %d, want 1", got)
	}
}

// TestChaosPublisherAmbiguousLeaseReapAndDeliver simulates a crashed publisher
// leaving an outbox row stuck in 'publishing' (ambiguous publish), verifies
// lease reaping returns it to pending, and confirms real Publisher + Worker
// deliver it end-to-end.
func TestChaosPublisherAmbiguousLeaseReapAndDeliver(t *testing.T) {
	f := newFixture(t)

	var hits atomic.Int32
	receiver := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		hits.Add(1)
		w.WriteHeader(http.StatusOK)
	}))
	defer receiver.Close()

	seeded := f.seedDelivery(t, deliverySeed{state: "pending", url: deliveryTestURL})
	outboxID := f.seedOutbox(t, seeded.id, 1, "pending", time.Now().Add(-time.Second), time.Time{})

	// Claim as a crashed publisher, then age its lease.
	claim := f.claimOne(t)
	if claim.MessageID != outboxID {
		t.Fatalf("claimed outbox id = %s, want %s", claim.MessageID, outboxID)
	}
	f.agePublisherLease(t, outboxID)

	store := outbox.NewStore(f.pool, f.logger)
	reaped, err := store.ReapExpired(context.Background(), outbox.ReapOptions{
		BatchSize:     10,
		MaxClaims:     5,
		LeaseDuration: 500 * time.Millisecond,
		Backoff:       func(int) (time.Duration, error) { return 10 * time.Millisecond, nil },
	})
	if err != nil {
		t.Fatalf("reap expired publisher lease: %v", err)
	}
	if len(reaped.Reaped) != 1 || reaped.Reaped[0].Status != "pending" {
		t.Fatalf("reaped leases = %+v, want 1 pending", reaped.Reaped)
	}

	// Start real Publisher + Worker and verify end-to-end delivery.
	pubRabbit := f.rabbit
	pubRabbit.ConnectionName = "hookflow-integration-chaos-pub-" + mustID(t)
	pubRabbit.Heartbeat = 2 * time.Second
	pubRabbit.ConnectTimeout = time.Second
	pubRabbit.ReconnectMinBackoff = 10 * time.Millisecond
	pubRabbit.ReconnectMaxBackoff = 20 * time.Millisecond

	pubCfg := config.Publisher{
		BatchSize:      10,
		MaxClaims:      5,
		LeaseDuration:  6 * time.Second,
		PollInterval:   20 * time.Millisecond,
		ReapInterval:   50 * time.Millisecond,
		BackoffBase:    10 * time.Millisecond,
		BackoffCap:     50 * time.Millisecond,
		BackoffMin:     5 * time.Millisecond,
		ConfirmTimeout: 500 * time.Millisecond,
	}
	session, err := publisher.NewSession(pubRabbit, pubCfg.ConfirmTimeout, f.logger, f.metrics)
	if err != nil {
		t.Fatalf("new publisher session: %v", err)
	}
	defer session.Close()

	relay, err := publisher.NewRelay(publisher.Options{
		Config: pubCfg, RabbitMQ: pubRabbit, ProcessID: "chaos-pub-" + mustID(t),
		Store: store, NewToken: outbox.RandomToken, Broker: session, Logger: f.logger, Metrics: f.metrics,
	})
	if err != nil {
		t.Fatalf("new publisher relay: %v", err)
	}
	if err := relay.Start(context.Background()); err != nil {
		t.Fatalf("start publisher relay: %v", err)
	}

	pubCtx, pubCancel := context.WithCancel(context.Background())
	pubDone := make(chan error, 1)
	go func() { pubDone <- relay.Run(pubCtx) }()
	t.Cleanup(func() {
		pubCancel()
		if runErr := <-pubDone; runErr != nil {
			t.Errorf("publisher relay run: %v", runErr)
		}
	})

	workerCfg := testWorkerConfig(1)
	runtime, _, _ := f.newWorker(t, workerCfg, pinnedClient(t, receiver))
	consumer := f.newConsumer(t, workerCfg, runtime)
	run := startConsumer(t, consumer)
	defer run.stop(t)

	eventually(t, 10*time.Second, "reaped outbox message published and delivered", func() error {
		rec := f.readDelivery(t, seeded.id)
		if rec.state != "succeeded" {
			return fmt.Errorf("state=%s", rec.state)
		}
		return nil
	})
	if got := hits.Load(); got != 1 {
		t.Fatalf("receiver hits = %d, want 1", got)
	}
}

// TestChaosMalformedSecretEnvelopeFailsClosedPermanently verifies that a
// corrupt secret envelope fails closed permanently without HTTP egress or retries.
func TestChaosMalformedSecretEnvelopeFailsClosedPermanently(t *testing.T) {
	f := newFixture(t)

	var hits atomic.Int32
	receiver := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		hits.Add(1)
		w.WriteHeader(http.StatusOK)
	}))
	defer receiver.Close()

	// Valid prefix with corrupt payload triggers permanent ReasonSecretInvalid.
	corruptEnvelope := "hfse1.not-valid-base64!!!"
	seeded := f.seedDelivery(t, deliverySeed{
		state:  "pending",
		url:    deliveryTestURL,
		secret: corruptEnvelope,
	})
	outbox1 := f.seedOutbox(t, seeded.id, 1, "published", time.Now().Add(-time.Second), time.Now().Add(-time.Second))

	cfg := testWorkerConfig(1)
	runtime, _, _ := f.newWorker(t, cfg, pinnedClient(t, receiver))
	consumer := f.newConsumer(t, cfg, runtime)
	run := startConsumer(t, consumer)
	defer run.stop(t)

	eventually(t, 8*time.Second, "worker ready", func() error {
		if f.metricValue(t, "hookflow_worker_ready") != 1 {
			return fmt.Errorf("worker not ready")
		}
		return nil
	})

	f.publishPointer(t, seeded.id, outbox1, 1)

	eventually(t, 8*time.Second, "malformed secret terminalizes permanently", func() error {
		rec := f.readDelivery(t, seeded.id)
		if rec.state != "failed" {
			return fmt.Errorf("state=%s", rec.state)
		}
		return nil
	})
	if got := hits.Load(); got != 0 {
		t.Fatalf("receiver hits for malformed secret = %d, want 0", got)
	}
	if got := f.attemptCount(t, seeded.id); got != 0 {
		t.Fatalf("attempt_count for malformed secret = %d, want 0", got)
	}
	if outboxes := f.readOutboxes(t, seeded.id); len(outboxes) != 1 {
		raw, _ := json.Marshal(outboxes)
		t.Fatalf("expected no retry outbox rows for permanent secret error, got %s", raw)
	}
}
