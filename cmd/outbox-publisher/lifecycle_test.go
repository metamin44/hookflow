package main

import (
	"context"
	"errors"
	"io"
	"log/slog"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/metamin44/hookflow/internal/platform/config"
	"github.com/metamin44/hookflow/internal/platform/observability"
)

type fakePool struct{ closed int }

func (p *fakePool) Ping(context.Context) error { return nil }
func (p *fakePool) Close()                     { p.closed++ }
func (p *fakePool) Raw() *pgxpool.Pool         { return nil }

type fakeRelay struct {
	start  func(context.Context) error
	run    func(context.Context) error
	closed int
}

func (r *fakeRelay) Start(ctx context.Context) error {
	if r.start != nil {
		return r.start(ctx)
	}
	return nil
}
func (r *fakeRelay) Run(ctx context.Context) error {
	if r.run != nil {
		return r.run(ctx)
	}
	<-ctx.Done()
	return nil
}
func (r *fakeRelay) Close() { r.closed++ }

func testDependencies(t *testing.T) (dependencies, *fakePool, *fakeRelay) {
	t.Helper()
	db := &fakePool{}
	relay := &fakeRelay{}
	deps := dependencies{
		loadConfig: func() (config.Config, error) { return config.Config{}, nil },
		loadPublisher: func() (config.Publisher, error) {
			return config.Publisher{BatchSize: 1, MaxClaims: 1, LeaseDuration: 30 * time.Second, PollInterval: time.Second, ReapInterval: time.Second, BackoffBase: time.Second, BackoffCap: time.Second, BackoffMin: time.Millisecond, ConfirmTimeout: time.Second}, nil
		},
		loadRabbitMQ: func() (config.RabbitMQ, error) {
			return config.RabbitMQ{URI: "amqp://user:password@localhost:5672/", ManagementURL: "http://localhost:15672", VHost: "/", Heartbeat: time.Second, ConnectTimeout: time.Second, ReconnectMinBackoff: time.Millisecond, ReconnectMaxBackoff: time.Second}, nil
		},
		loadMetricsAddr: func() (string, error) { return "", nil },
		newPool:         func(context.Context, config.Database) (pool, error) { return db, nil },
		newRelay: func(context.Context, pool, config.Publisher, config.RabbitMQ, string, *slog.Logger, *observability.Metrics) (relayRuntime, error) {
			return relay, nil
		},
		logOutput: io.Discard, shutdownTimeout: time.Second,
	}
	return deps, db, relay
}

func TestRunStartsAndStops(t *testing.T) {
	deps, db, relay := testDependencies(t)
	started := make(chan struct{})
	deps.onStarted = func() { close(started) }
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan error, 1)
	go func() { done <- run(ctx, deps) }()
	<-started
	cancel()
	if err := <-done; err != nil {
		t.Fatal(err)
	}
	if db.closed != 1 || relay.closed != 1 {
		t.Fatalf("closed db=%d relay=%d", db.closed, relay.closed)
	}
}

func TestRunFailsClosedOnStartupError(t *testing.T) {
	deps, db, relay := testDependencies(t)
	deps.newRelay = func(context.Context, pool, config.Publisher, config.RabbitMQ, string, *slog.Logger, *observability.Metrics) (relayRuntime, error) {
		return nil, errors.New("topology mismatch")
	}
	if err := run(context.Background(), deps); err == nil {
		t.Fatal("run succeeded after startup failure")
	}
	if db.closed != 1 || relay.closed != 0 {
		t.Fatalf("closed db=%d relay=%d", db.closed, relay.closed)
	}
}

func TestRunReturnsRelayError(t *testing.T) {
	deps, _, _ := testDependencies(t)
	deps.newRelay = func(context.Context, pool, config.Publisher, config.RabbitMQ, string, *slog.Logger, *observability.Metrics) (relayRuntime, error) {
		return &fakeRelay{run: func(context.Context) error { return errors.New("loop failed") }}, nil
	}
	if err := run(context.Background(), deps); err == nil {
		t.Fatal("run succeeded despite relay error")
	}
}

func TestRunUnexpectedNilRelayExitReturnsError(t *testing.T) {
	deps, db, relay := testDependencies(t)
	relay.run = func(context.Context) error { return nil }
	err := run(context.Background(), deps)
	if err == nil || !strings.Contains(err.Error(), "stopped unexpectedly") {
		t.Fatalf("run() error = %v, want unexpected-stop error", err)
	}
	if db.closed != 1 || relay.closed != 1 {
		t.Fatalf("closed db=%d relay=%d, want 1/1 after clean return", db.closed, relay.closed)
	}
}

func TestRunShutdownTimeoutLeavesPoolAndRelayOpen(t *testing.T) {
	deps, db, relay := testDependencies(t)
	release := make(chan struct{})
	returned := make(chan struct{})
	relay.run = func(context.Context) error {
		defer close(returned)
		<-release
		return nil
	}
	deps.shutdownTimeout = 30 * time.Millisecond
	started := make(chan struct{})
	deps.onStarted = func() { close(started) }

	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	done := make(chan error, 1)
	go func() { done <- run(ctx, deps) }()
	<-started
	cancel()

	select {
	case err := <-done:
		if err == nil || !strings.Contains(err.Error(), "timed out") || !strings.Contains(err.Error(), "pool left open") {
			t.Fatalf("error = %v, want timeout + pool-left-open safety diagnostic", err)
		}
	case <-time.After(time.Second):
		t.Fatal("shutdown timeout did not return")
	}
	if db.closed != 0 || relay.closed != 0 {
		t.Fatalf("closed db=%d relay=%d while relay was still active, want 0/0", db.closed, relay.closed)
	}
	close(release)
	<-returned
}

type blockingClosePool struct {
	fakePool
	started  chan struct{}
	release  chan struct{}
	finished chan struct{}
}

func (p *blockingClosePool) Close() {
	close(p.started)
	<-p.release
	p.fakePool.Close()
	close(p.finished)
}

func TestRunPoolCleanupCannotBypassShutdownDeadline(t *testing.T) {
	deps, _, _ := testDependencies(t)
	db := &blockingClosePool{started: make(chan struct{}), release: make(chan struct{}), finished: make(chan struct{})}
	deps.newPool = func(context.Context, config.Database) (pool, error) { return db, nil }
	deps.shutdownTimeout = 50 * time.Millisecond
	started := make(chan struct{})
	deps.onStarted = func() { close(started) }

	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	done := make(chan error, 1)
	go func() { done <- run(ctx, deps) }()
	<-started
	cancel()
	<-db.started
	select {
	case err := <-done:
		if err == nil || !strings.Contains(err.Error(), "pool cleanup exceeded") {
			t.Fatalf("error = %v, want pool cleanup timeout", err)
		}
	case <-time.After(time.Second):
		t.Fatal("pool cleanup bypassed shutdown deadline")
	}
	close(db.release)
	<-db.finished
}

type noopMetricsServer struct{}

func (noopMetricsServer) Close(context.Context) error { return nil }

func TestRunOperationalReadinessRequiresBrokerAndDatabase(t *testing.T) {
	deps, _, _ := testDependencies(t)
	deps.loadMetricsAddr = func() (string, error) { return "127.0.0.1:0", nil }
	var readinessFn func(context.Context) error
	var capturedMetrics *observability.Metrics
	deps.startMetrics = func(_ context.Context, _ string, metrics *observability.Metrics, readiness func(context.Context) error, _ *slog.Logger) (metricsServer, error) {
		capturedMetrics = metrics
		readinessFn = readiness
		return noopMetricsServer{}, nil
	}
	started := make(chan struct{})
	deps.onStarted = func() { close(started) }
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan error, 1)
	go func() { done <- run(ctx, deps) }()
	<-started

	var testErr error
	switch {
	case readinessFn == nil:
		testErr = errors.New("expected readiness callback to be passed to startMetrics")
	case readinessFn(context.Background()) == nil:
		testErr = errors.New("expected readiness failure when hookflow_publisher_ready != 1")
	default:
		capturedMetrics.Set("hookflow_publisher_ready", 1)
		if err := readinessFn(context.Background()); err != nil {
			testErr = err
		}
	}
	cancel()
	if err := <-done; err != nil {
		t.Fatal(err)
	}
	if testErr != nil {
		t.Fatal(testErr)
	}
}

func TestRunPublisherRejectsInvalidLogLevel(t *testing.T) {
	deps, _, _ := testDependencies(t)
	deps.loadLogLevel = func() (slog.Level, error) {
		return 0, errors.New("invalid log level")
	}
	if err := run(context.Background(), deps); err == nil || !strings.Contains(err.Error(), "load log level configuration") {
		t.Fatalf("run() error = %v, want log level failure", err)
	}
}
