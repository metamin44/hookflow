package observability

import (
	"context"
	"io"
	"log/slog"
	"net"
	"net/http"
	"strings"
	"testing"
	"time"
)

func TestStartServerRejectsWildcardBind(t *testing.T) {
	logger := slog.New(slog.NewTextHandler(io.Discard, nil))
	server, err := StartServer(context.Background(), "0.0.0.0:0", New(), logger)
	if err == nil {
		_ = server.Close(context.Background())
		t.Fatal("StartServer accepted an unspecified bind address")
	}
	if !strings.Contains(err.Error(), "unspecified address") {
		t.Fatalf("error = %v, want unsafe-bind rejection", err)
	}
}

func TestStartServerBindsLoopback(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	logger := slog.New(slog.NewTextHandler(io.Discard, nil))
	server, err := StartServer(ctx, "127.0.0.1:0", New(), logger)
	if err != nil {
		t.Fatalf("StartServer() error: %v", err)
	}
	host, _, err := net.SplitHostPort(server.Addr())
	if err != nil {
		_ = server.Close(context.Background())
		t.Fatalf("SplitHostPort(%q): %v", server.Addr(), err)
	}
	if ip := net.ParseIP(host); ip == nil || !ip.IsLoopback() {
		_ = server.Close(context.Background())
		t.Fatalf("bound host = %q, want loopback", host)
	}
	shutdownCtx, shutdownCancel := context.WithTimeout(context.Background(), time.Second)
	defer shutdownCancel()
	if err := server.Close(shutdownCtx); err != nil {
		t.Fatalf("Close() error: %v", err)
	}
}

func TestStartServerNilLoggerAndCloseBeforeCancelStopsWatcher(t *testing.T) {
	// Never-canceled parent context verifies Close() unblocks and exits the
	// watcher goroutine rather than leaking it forever.
	server, err := StartServer(context.Background(), "127.0.0.1:0", nil, nil)
	if err != nil {
		t.Fatalf("StartServer(nil metrics, nil logger) error: %v", err)
	}
	shutdownCtx, cancel := context.WithTimeout(context.Background(), time.Second)
	defer cancel()
	if err := server.Close(shutdownCtx); err != nil {
		t.Fatalf("Close() error: %v", err)
	}
	select {
	case <-server.watchDone:
	case <-time.After(time.Second):
		t.Fatal("metrics context-watcher goroutine leaked after Close()")
	}
	// Second Close must be idempotent.
	if err := server.Close(shutdownCtx); err != nil {
		t.Fatalf("second Close() error: %v", err)
	}
}

func TestStartServerRestrictsToExactGETMetricsOnly(t *testing.T) {
	metrics := New()
	metrics.Set("hookflow_ingest_number_inexact_total", 7)

	srv, err := StartServer(context.Background(), "127.0.0.1:0", metrics, slog.New(slog.NewTextHandler(io.Discard, nil)))
	if err != nil {
		t.Fatalf("StartServer: %v", err)
	}
	t.Cleanup(func() {
		ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
		defer cancel()
		_ = srv.Close(ctx)
	})

	client := &http.Client{Timeout: 2 * time.Second}
	base := "http://" + srv.Addr()
	do := func(method, path string) int {
		t.Helper()
		req, err := http.NewRequestWithContext(context.Background(), method, base+path, nil)
		if err != nil {
			t.Fatal(err)
		}
		resp, err := client.Do(req)
		if err != nil {
			t.Fatalf("%s %s: %v", method, path, err)
		}
		_, _ = io.Copy(io.Discard, resp.Body)
		_ = resp.Body.Close()
		return resp.StatusCode
	}

	if code := do(http.MethodGet, "/metrics"); code != http.StatusOK {
		t.Fatalf("GET /metrics = %d, want 200", code)
	}
	for _, disallowedPath := range []string{"/", "/metrics/", "/metrics/extra", "/health/live", "/health/ready", "/debug/pprof/"} {
		if code := do(http.MethodGet, disallowedPath); code != http.StatusNotFound {
			t.Fatalf("GET %s = %d, want 404", disallowedPath, code)
		}
	}
	for _, disallowedMethod := range []string{http.MethodPost, http.MethodHead, http.MethodPut} {
		if code := do(disallowedMethod, "/metrics"); code != http.StatusMethodNotAllowed {
			t.Fatalf("%s /metrics = %d, want 405", disallowedMethod, code)
		}
	}
}
