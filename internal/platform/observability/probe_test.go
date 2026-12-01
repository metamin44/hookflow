package observability

import (
	"context"
	"errors"
	"io"
	"log/slog"
	"net/http"
	"strings"
	"sync/atomic"
	"testing"
	"time"
)

func TestOperationalServerLivenessReadinessAndMetrics(t *testing.T) {
	metrics := New()
	metrics.Set("hookflow_worker_ready", 0)
	metrics.Set("hookflow_db_pool_acquired_conns", 3)

	var ready atomic.Bool
	srv, err := StartOperationalServer(
		context.Background(),
		"127.0.0.1:0",
		metrics,
		func(context.Context) error {
			if !ready.Load() {
				return errors.New("dependency not ready")
			}
			return nil
		},
		slog.New(slog.NewTextHandler(io.Discard, nil)),
	)
	if err != nil {
		t.Fatalf("StartOperationalServer: %v", err)
	}
	t.Cleanup(func() {
		ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
		defer cancel()
		_ = srv.Close(ctx)
	})

	base := "http://" + srv.Addr()
	client := &http.Client{Timeout: 2 * time.Second}

	// 1. /health/live is 200 even while /health/ready is 503.
	resp, err := client.Get(base + "/health/live")
	if err != nil || resp.StatusCode != http.StatusOK {
		t.Fatalf("/health/live = (%v, %v), want 200", resp, err)
	}
	_ = resp.Body.Close()

	resp, err = client.Get(base + "/health/ready")
	if err != nil || resp.StatusCode != http.StatusServiceUnavailable {
		t.Fatalf("/health/ready while unhealthy = (%v, %v), want 503", resp, err)
	}
	_ = resp.Body.Close()

	// 2. Flip dependency ready -> /health/ready returns 200.
	ready.Store(true)
	resp, err = client.Get(base + "/health/ready")
	if err != nil || resp.StatusCode != http.StatusOK {
		t.Fatalf("/health/ready while healthy = (%v, %v), want 200", resp, err)
	}
	_ = resp.Body.Close()

	// 3. /metrics exposes Prometheus text with gauge type for _conns and _ready.
	resp, err = client.Get(base + "/metrics")
	if err != nil || resp.StatusCode != http.StatusOK {
		t.Fatalf("/metrics = (%v, %v), want 200", resp, err)
	}
	body, _ := io.ReadAll(resp.Body)
	_ = resp.Body.Close()
	text := string(body)
	if !strings.Contains(text, "# TYPE hookflow_db_pool_acquired_conns gauge") ||
		!strings.Contains(text, "hookflow_db_pool_acquired_conns 3") {
		t.Fatalf("unexpected /metrics output:\n%s", text)
	}

	// 4. Unregistered root or subpath routes must return 404 (strict endpoint isolation).
	for _, disallowed := range []string{"/", "/metrics/", "/metrics/extra", "/health/live/extra"} {
		req, err := http.NewRequestWithContext(context.Background(), http.MethodGet, base+disallowed, nil)
		if err != nil {
			t.Fatal(err)
		}
		r2, err := client.Do(req)
		if err != nil {
			t.Fatalf("GET %s: %v", disallowed, err)
		}
		_ = r2.Body.Close()
		if r2.StatusCode != http.StatusNotFound {
			t.Fatalf("GET %s = %d, want 404", disallowed, r2.StatusCode)
		}
	}
}
