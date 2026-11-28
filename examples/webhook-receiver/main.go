// Command webhook-receiver is a runnable example HTTP server demonstrating
// safe HookFlow webhook signature verification using the official Go SDK.
//
// Security properties demonstrated:
//   - Reads current and optional previous whsec_ signing secrets from
//     environment variables; never logs secrets or raw payloads.
//   - Enforces a bounded request-body size limit before verification.
//   - Verifies Standard Webhooks v1 HMAC-SHA256 signatures and 5-minute replay
//     tolerance over the exact raw HTTP request body bytes before JSON decoding.
//   - Performs delivery-level deduplication keyed strictly on the signed
//     webhook-id header (Delivery.ID), NEVER trusting the unsigned
//     X-HookFlow-Event-Id correlation header.
//   - Uses hardened HTTP server timeouts and graceful shutdown on SIGINT/SIGTERM.
//
// IMPORTANT: The in-memory deduplication map included in this example is
// strictly for local demonstration. Production receivers MUST persist
// processed delivery IDs (and application-level idempotency IDs embedded inside
// the signed JSON payload) in durable shared storage such as PostgreSQL
// (UNIQUE constraint) or Redis.
package main

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"net"
	"net/http"
	"os"
	"os/signal"
	"strconv"
	"sync"
	"syscall"
	"time"

	"github.com/metamin44/hookflow/sdk/go/webhook"
)

const (
	defaultListenAddr      = "127.0.0.1:9000"
	defaultDedupeTTL       = 24 * time.Hour
	defaultDedupeMaxEntry  = 10_000
	defaultShutdownTimeout = 10 * time.Second
)

type config struct {
	ListenAddr     string
	CurrentSecret  string
	PreviousSecret string
	MaxBodyBytes   int64
	Tolerance      time.Duration
	DedupeTTL      time.Duration
	DedupeMaxSize  int
}

func loadConfigFromEnv() (config, error) {
	cfg := config{
		ListenAddr:     envOrDefault("RECEIVER_ADDR", defaultListenAddr),
		CurrentSecret:  os.Getenv("HOOKFLOW_WEBHOOK_SECRET"),
		PreviousSecret: os.Getenv("HOOKFLOW_WEBHOOK_PREVIOUS_SECRET"),
		MaxBodyBytes:   webhook.DefaultMaxBodyBytes,
		Tolerance:      webhook.DefaultTolerance,
		DedupeTTL:      defaultDedupeTTL,
		DedupeMaxSize:  defaultDedupeMaxEntry,
	}
	if cfg.CurrentSecret == "" {
		return config{}, errors.New("HOOKFLOW_WEBHOOK_SECRET environment variable is required")
	}
	if raw := os.Getenv("RECEIVER_MAX_BODY_BYTES"); raw != "" {
		n, err := strconv.ParseInt(raw, 10, 64)
		if err != nil || n <= 0 {
			return config{}, errors.New("RECEIVER_MAX_BODY_BYTES must be a positive integer")
		}
		cfg.MaxBodyBytes = n
	}
	if raw := os.Getenv("RECEIVER_TOLERANCE"); raw != "" {
		d, err := time.ParseDuration(raw)
		if err != nil || d <= 0 {
			return config{}, errors.New("RECEIVER_TOLERANCE must be a positive Go duration")
		}
		cfg.Tolerance = d
	}
	return cfg, nil
}

func envOrDefault(name, fallback string) string {
	if value := os.Getenv(name); value != "" {
		return value
	}
	return fallback
}

// demoInMemoryDeduplicator provides bounded, concurrency-safe delivery-level
// deduplication strictly for local demonstration.
//
// DO NOT USE IN PRODUCTION: process restarts or multiple replicas lose this
// state. Use durable shared storage (for example, a PostgreSQL table with a
// UNIQUE constraint on delivery_id) in production.
type demoInMemoryDeduplicator struct {
	mu       sync.Mutex
	ttl      time.Duration
	maxItems int
	now      func() time.Time
	seen     map[string]time.Time
}

func newDemoInMemoryDeduplicator(ttl time.Duration, maxItems int, now func() time.Time) *demoInMemoryDeduplicator {
	if now == nil {
		now = time.Now
	}
	return &demoInMemoryDeduplicator{
		ttl:      ttl,
		maxItems: maxItems,
		now:      now,
		seen:     make(map[string]time.Time),
	}
}

// MarkIfNew records deliveryID if unseen (or expired) and returns true when
// deliveryID was already seen within TTL.
func (d *demoInMemoryDeduplicator) MarkIfNew(deliveryID string) (duplicate bool) {
	now := d.now()
	d.mu.Lock()
	defer d.mu.Unlock()

	if exp, ok := d.seen[deliveryID]; ok && exp.After(now) {
		return true
	}
	if len(d.seen) >= d.maxItems {
		d.evictLocked(now)
	}
	d.seen[deliveryID] = now.Add(d.ttl)
	return false
}

func (d *demoInMemoryDeduplicator) evictLocked(now time.Time) {
	for k, exp := range d.seen {
		if !exp.After(now) {
			delete(d.seen, k)
		}
	}
	if len(d.seen) < d.maxItems {
		return
	}
	var oldestKey string
	var oldestTime time.Time
	for k, exp := range d.seen {
		if oldestKey == "" || exp.Before(oldestTime) {
			oldestKey = k
			oldestTime = exp
		}
	}
	if oldestKey != "" {
		delete(d.seen, oldestKey)
	}
}

// DeliveryHandler processes one cryptographically verified, non-duplicate
// webhook payload.
type DeliveryHandler func(ctx context.Context, delivery *webhook.Delivery, payload map[string]any) error

func newMux(verifier *webhook.Verifier, deduper *demoInMemoryDeduplicator, logger *slog.Logger, onDelivery DeliveryHandler) *http.ServeMux {
	if logger == nil {
		logger = slog.Default()
	}
	mux := http.NewServeMux()
	mux.HandleFunc("/healthz", func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodGet {
			w.Header().Set("Allow", http.MethodGet)
			writeJSON(w, http.StatusMethodNotAllowed, map[string]string{"error": "method_not_allowed"})
			return
		}
		writeJSON(w, http.StatusOK, map[string]string{"status": "ok"})
	})
	mux.HandleFunc("/webhooks", func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodPost {
			w.Header().Set("Allow", http.MethodPost)
			writeJSON(w, http.StatusMethodNotAllowed, map[string]string{"error": "method_not_allowed"})
			return
		}

		// Step 1: Read raw body within configured size limit and verify
		// Standard Webhooks v1 HMAC-SHA256 signature + timestamp tolerance
		// BEFORE decoding JSON.
		delivery, err := verifier.VerifyRequest(r)
		if err != nil {
			status, code := classifyVerificationError(err)
			logger.Warn("rejected webhook request", "status", status, "code", code)
			writeJSON(w, status, map[string]string{"error": code})
			return
		}

		// Step 2: Delivery-level deduplication keyed strictly on the signed
		// webhook-id header (delivery.ID). Do NOT trust the unsigned
		// X-HookFlow-Event-Id header for security-sensitive deduplication.
		if deduper.MarkIfNew(delivery.ID) {
			logger.Info("ignored duplicate webhook delivery", "delivery_id", delivery.ID)
			writeJSON(w, http.StatusOK, map[string]string{
				"status":      "duplicate",
				"delivery_id": delivery.ID,
			})
			return
		}

		// Step 3: Decode the verified raw JSON object payload. For
		// business-level deduplication across manual delivery retries, inspect
		// an application-owned ID embedded inside this signed JSON payload.
		var payload map[string]any
		if err := json.Unmarshal(delivery.Body, &payload); err != nil || payload == nil {
			logger.Warn("verified webhook body is not a JSON object", "delivery_id", delivery.ID)
			writeJSON(w, http.StatusBadRequest, map[string]string{"error": "invalid_json_object"})
			return
		}

		if onDelivery != nil {
			if err := onDelivery(r.Context(), delivery, payload); err != nil {
				logger.Error("webhook business handler failed", "delivery_id", delivery.ID)
				writeJSON(w, http.StatusInternalServerError, map[string]string{"error": "processing_failed"})
				return
			}
		}

		logger.Info("accepted verified webhook delivery",
			"delivery_id", delivery.ID,
			"signed_at", delivery.Timestamp.Format(time.RFC3339),
			"payload_bytes", len(delivery.Body),
		)
		writeJSON(w, http.StatusOK, map[string]string{
			"status":      "accepted",
			"delivery_id": delivery.ID,
		})
	})
	return mux
}

func classifyVerificationError(err error) (int, string) {
	switch {
	case errors.Is(err, webhook.ErrBodyTooLarge):
		return http.StatusRequestEntityTooLarge, "payload_too_large"
	case errors.Is(err, webhook.ErrTimestampOutsideTolerance):
		return http.StatusUnauthorized, "timestamp_outside_tolerance"
	case errors.Is(err, webhook.ErrMissingHeader):
		return http.StatusUnauthorized, "missing_webhook_header"
	case errors.Is(err, webhook.ErrInvalidID), errors.Is(err, webhook.ErrInvalidTimestamp):
		return http.StatusUnauthorized, "invalid_webhook_header"
	default:
		return http.StatusUnauthorized, "invalid_signature"
	}
}

func buildVerifier(cfg config, clock func() time.Time) (*webhook.Verifier, error) {
	opts := []webhook.Option{
		webhook.WithMaxBodyBytes(cfg.MaxBodyBytes),
		webhook.WithTolerance(cfg.Tolerance),
	}
	if cfg.PreviousSecret != "" {
		opts = append(opts, webhook.WithPreviousSecrets(cfg.PreviousSecret))
	}
	if clock != nil {
		opts = append(opts, webhook.WithClock(clock))
	}
	return webhook.NewVerifier(cfg.CurrentSecret, opts...)
}

func newHTTPServer(addr string, handler http.Handler) *http.Server {
	return &http.Server{
		Addr:              addr,
		Handler:           handler,
		ReadHeaderTimeout: 5 * time.Second,
		ReadTimeout:       10 * time.Second,
		WriteTimeout:      10 * time.Second,
		IdleTimeout:       60 * time.Second,
		MaxHeaderBytes:    1 << 16,
	}
}

func runServer(ctx context.Context, cfg config, logger *slog.Logger, ready chan<- string) error {
	verifier, err := buildVerifier(cfg, nil)
	if err != nil {
		return fmt.Errorf("configure webhook verifier: %w", err)
	}
	deduper := newDemoInMemoryDeduplicator(cfg.DedupeTTL, cfg.DedupeMaxSize, nil)
	mux := newMux(verifier, deduper, logger, nil)
	server := newHTTPServer(cfg.ListenAddr, mux)

	var lc net.ListenConfig
	listener, err := lc.Listen(ctx, "tcp", cfg.ListenAddr)
	if err != nil {
		return fmt.Errorf("listen %s: %w", cfg.ListenAddr, err)
	}
	logger.Info("webhook receiver listening",
		"addr", listener.Addr().String(),
		"dedup_mode", "demo_in_memory_only",
	)
	logger.Warn("using demo-only in-memory deduplication; use durable shared storage in production")
	if ready != nil {
		ready <- listener.Addr().String()
	}

	errCh := make(chan error, 1)
	go func() {
		if serveErr := server.Serve(listener); serveErr != nil && !errors.Is(serveErr, http.ErrServerClosed) {
			errCh <- serveErr
			return
		}
		errCh <- nil
	}()

	select {
	case serveErr := <-errCh:
		return serveErr
	case <-ctx.Done():
		shutdownCtx, cancel := context.WithTimeout(context.WithoutCancel(ctx), defaultShutdownTimeout)
		defer cancel()
		if shutdownErr := server.Shutdown(shutdownCtx); shutdownErr != nil {
			return fmt.Errorf("graceful shutdown: %w", shutdownErr)
		}
		return <-errCh
	}
}

func writeJSON(w http.ResponseWriter, status int, payload any) {
	w.Header().Set("Content-Type", "application/json; charset=utf-8")
	w.Header().Set("Cache-Control", "no-store")
	w.WriteHeader(status)
	_ = json.NewEncoder(w).Encode(payload)
}

func main() {
	logger := slog.New(slog.NewJSONHandler(os.Stdout, &slog.HandlerOptions{Level: slog.LevelInfo}))
	cfg, err := loadConfigFromEnv()
	if err != nil {
		logger.Error("configuration error", "error", err.Error())
		os.Exit(1)
	}
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()

	if err := runServer(ctx, cfg, logger, nil); err != nil {
		logger.Error("receiver exited with error", "error", err.Error())
		os.Exit(1)
	}
}
