package main

import (
	"bytes"
	"context"
	"errors"
	"io"
	"log/slog"
	"net"
	"net/http"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/metamin44/hookflow/internal/app/management"
	"github.com/metamin44/hookflow/internal/modules/event"
	"github.com/metamin44/hookflow/internal/platform/config"
	"github.com/metamin44/hookflow/internal/platform/observability"
)

type fakePool struct {
	pingFn     func(context.Context) error
	pingErr    error
	closeCount atomic.Int32
}

type trackingListener struct {
	net.Listener
	closed atomic.Bool
}

func (l *trackingListener) Close() error {
	l.closed.Store(true)
	return l.Listener.Close()
}

func (p *fakePool) Ping(ctx context.Context) error {
	if p.pingFn != nil {
		return p.pingFn(ctx)
	}
	return p.pingErr
}

func (p *fakePool) Close() {
	p.closeCount.Add(1)
}

func testDatabaseConfig() config.Config {
	return config.Config{
		Database: config.Database{
			Name:     "hookflow_dev",
			User:     "hookflow",
			Password: "unit-test-password",
			Host:     "127.0.0.1",
			Port:     5433,
			SSLMode:  "disable",
		},
	}
}

func happyDependencies(p *fakePool) dependencies {
	return dependencies{
		loadConfig: func() (config.Config, error) {
			return testDatabaseConfig(), nil
		},
		loadAPIConfig: func() (config.API, error) {
			return config.API{Addr: "127.0.0.1:0"}, nil
		},
		loadDeliverySecurity: func() (config.DeliverySecurity, error) {
			return config.DeliverySecurity{Mode: config.ModeDevelopment}, nil
		},
		loadEndpointLimits: func() (config.EndpointLimits, error) {
			return config.EndpointLimits{MaxActivePerOrganization: 100}, nil
		},
		newManagement: func(pool, config.API, config.DeliverySecurity, config.EndpointLimits, *observability.Metrics, *slog.Logger) (managementRoutes, io.Closer, error) {
			return func(*http.ServeMux) {}, nil, nil
		},
		newPool: func(context.Context, config.Database) (pool, error) {
			return p, nil
		},
		loadMetricsAddr: func() (string, error) { return "", nil },
		startMetrics: func(ctx context.Context, address string, metrics *observability.Metrics, logger *slog.Logger) (metricsServer, error) {
			return observability.StartServer(ctx, address, metrics, logger)
		},
		listen:          net.Listen,
		logOutput:       io.Discard,
		shutdownTimeout: time.Second,
	}
}

func TestRunDatabaseConfigurationFailure(t *testing.T) {
	sentinel := errors.New("database configuration failed")
	poolCalled := false
	deps := dependencies{
		loadConfig: func() (config.Config, error) {
			return config.Config{}, sentinel
		},
		loadAPIConfig: func() (config.API, error) {
			t.Fatal("API configuration was loaded after database failure")
			return config.API{}, nil
		},
		newPool: func(context.Context, config.Database) (pool, error) {
			poolCalled = true
			return &fakePool{}, nil
		},
	}

	err := run(context.Background(), deps)
	if !errors.Is(err, sentinel) {
		t.Fatalf("run() error = %v, want wrapped sentinel", err)
	}
	if poolCalled {
		t.Fatal("database pool was created after configuration failure")
	}
}

func TestRunAPIConfigurationFailure(t *testing.T) {
	sentinel := errors.New("API configuration failed")
	poolCalled := false
	deps := happyDependencies(&fakePool{})
	deps.loadAPIConfig = func() (config.API, error) {
		return config.API{}, sentinel
	}
	deps.newPool = func(context.Context, config.Database) (pool, error) {
		poolCalled = true
		return &fakePool{}, nil
	}

	err := run(context.Background(), deps)
	if !errors.Is(err, sentinel) {
		t.Fatalf("run() error = %v, want wrapped sentinel", err)
	}
	if poolCalled {
		t.Fatal("database pool was created after API configuration failure")
	}
}

func TestRunDeliverySecurityConfigurationFailure(t *testing.T) {
	sentinel := errors.New("security configuration failed")
	deps := happyDependencies(&fakePool{})
	deps.loadDeliverySecurity = func() (config.DeliverySecurity, error) {
		return config.DeliverySecurity{}, sentinel
	}
	deps.newPool = func(context.Context, config.Database) (pool, error) {
		t.Fatal("database pool was created after a security configuration failure")
		return nil, nil
	}

	err := run(context.Background(), deps)
	if !errors.Is(err, sentinel) {
		t.Fatalf("run() error = %v, want wrapped sentinel", err)
	}
}

func TestRunManagementInitializationFailureClosesPool(t *testing.T) {
	sentinel := errors.New("management initialization failed")
	p := &fakePool{}
	deps := happyDependencies(p)
	deps.newManagement = func(pool, config.API, config.DeliverySecurity, config.EndpointLimits, *observability.Metrics, *slog.Logger) (managementRoutes, io.Closer, error) {
		return nil, nil, sentinel
	}
	deps.listen = func(string, string) (net.Listener, error) {
		t.Fatal("listener was opened after a management initialization failure")
		return nil, nil
	}

	err := run(context.Background(), deps)
	if !errors.Is(err, sentinel) {
		t.Fatalf("run() error = %v, want wrapped sentinel", err)
	}
	if got := p.closeCount.Load(); got != 1 {
		t.Fatalf("pool Close() calls = %d, want 1", got)
	}
}

func TestRunDatabaseInitializationFailure(t *testing.T) {
	sentinel := errors.New("database initialization failed")
	deps := happyDependencies(&fakePool{})
	deps.newPool = func(context.Context, config.Database) (pool, error) {
		return nil, sentinel
	}
	deps.listen = func(string, string) (net.Listener, error) {
		t.Fatal("listener was opened after database initialization failure")
		return nil, nil
	}

	err := run(context.Background(), deps)
	if !errors.Is(err, sentinel) {
		t.Fatalf("run() error = %v, want wrapped sentinel", err)
	}
}

func TestRunListenFailureClosesPool(t *testing.T) {
	sentinel := errors.New("listen failed")
	p := &fakePool{}
	deps := happyDependencies(p)
	deps.listen = func(string, string) (net.Listener, error) {
		return nil, sentinel
	}

	err := run(context.Background(), deps)
	if !errors.Is(err, sentinel) {
		t.Fatalf("run() error = %v, want wrapped sentinel", err)
	}
	if got := p.closeCount.Load(); got != 1 {
		t.Fatalf("pool Close() calls = %d, want 1", got)
	}
}

func TestRunStartsServesAndShutsDown(t *testing.T) {
	p := &fakePool{}
	var logs bytes.Buffer
	deps := happyDependencies(p)
	deps.logOutput = &logs
	started := make(chan string, 1)
	deps.onStarted = func(listener net.Listener) {
		started <- listener.Addr().String()
	}

	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()

	done := make(chan error, 1)
	go func() {
		done <- run(ctx, deps)
	}()

	addr := waitForStart(t, started, done)
	client := &http.Client{Timeout: 2 * time.Second}

	for _, path := range []string{"/health/live", "/health/ready"} {
		resp, err := client.Get("http://" + addr + path)
		if err != nil {
			t.Fatalf("GET %s: %v", path, err)
		}
		_, _ = io.Copy(io.Discard, resp.Body)
		_ = resp.Body.Close()
		if resp.StatusCode != http.StatusOK {
			t.Fatalf("GET %s status = %d, want 200", path, resp.StatusCode)
		}
	}

	cancel()
	select {
	case err := <-done:
		if err != nil {
			t.Fatalf("run() error: %v", err)
		}
	case <-time.After(3 * time.Second):
		t.Fatal("run() did not stop after context cancellation")
	}

	if got := p.closeCount.Load(); got != 1 {
		t.Fatalf("pool Close() calls = %d, want 1", got)
	}
	for _, message := range []string{"starting API", "HTTP server listening", "shutdown completed"} {
		if !strings.Contains(logs.String(), message) {
			t.Fatalf("logs do not contain %q: %s", message, logs.String())
		}
	}
	if strings.Contains(logs.String(), "unit-test-password") {
		t.Fatalf("logs contain the database password: %s", logs.String())
	}
}

func TestRunShutdownTimeoutForcesClose(t *testing.T) {
	entered := make(chan struct{})
	release := make(chan struct{})
	finished := make(chan struct{})
	var enteredOnce, finishedOnce sync.Once

	p := &fakePool{
		pingFn: func(context.Context) error {
			enteredOnce.Do(func() { close(entered) })
			<-release
			finishedOnce.Do(func() { close(finished) })
			return nil
		},
	}
	deps := happyDependencies(p)
	deps.shutdownTimeout = 50 * time.Millisecond
	started := make(chan string, 1)
	deps.onStarted = func(listener net.Listener) {
		started <- listener.Addr().String()
	}

	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()

	done := make(chan error, 1)
	go func() {
		done <- run(ctx, deps)
	}()

	addr := waitForStart(t, started, done)

	clientDone := make(chan struct{})
	go func() {
		defer close(clientDone)
		client := &http.Client{Timeout: 2 * time.Second}
		resp, err := client.Get("http://" + addr + "/health/ready")
		if err == nil {
			_, _ = io.Copy(io.Discard, resp.Body)
			_ = resp.Body.Close()
		}
	}()

	select {
	case <-entered:
	case <-time.After(2 * time.Second):
		t.Fatal("readiness handler did not begin")
	}

	cancel()

	select {
	case err := <-done:
		if err == nil {
			t.Fatal("run() succeeded, want a shutdown timeout error")
		}
		if !errors.Is(err, context.DeadlineExceeded) {
			t.Fatalf("run() error = %v, want a wrapped deadline error", err)
		}
		if !strings.Contains(err.Error(), "PostgreSQL pool left open") {
			t.Fatalf("run() error = %v, want pool-left-open safety diagnostic", err)
		}
	case <-time.After(2 * time.Second):
		t.Fatal("run() did not stop after shutdown timeout")
	}

	if got := p.closeCount.Load(); got != 0 {
		t.Fatalf("pool Close() calls while handler was active = %d, want 0", got)
	}

	close(release)
	select {
	case <-finished:
	case <-time.After(2 * time.Second):
		t.Fatal("blocked readiness handler did not finish")
	}
	select {
	case <-clientDone:
	case <-time.After(2 * time.Second):
		t.Fatal("HTTP client did not finish")
	}
}

type recordingMetricsServer struct {
	closeCtxErr atomic.Value
	closed      atomic.Int32
}

func (m *recordingMetricsServer) Close(ctx context.Context) error {
	m.closed.Add(1)
	if err := ctx.Err(); err != nil {
		m.closeCtxErr.Store(err)
	}
	return ctx.Err()
}

func (m *recordingMetricsServer) Addr() string { return "127.0.0.1:0" }

func TestRunShutdownClosesMetricsWithFreshContextAfterServerTimeout(t *testing.T) {
	entered := make(chan struct{})
	release := make(chan struct{})
	var enteredOnce sync.Once

	p := &fakePool{
		pingFn: func(context.Context) error {
			enteredOnce.Do(func() { close(entered) })
			<-release
			return nil
		},
	}
	metricsSrv := &recordingMetricsServer{}
	deps := happyDependencies(p)
	deps.shutdownTimeout = 50 * time.Millisecond
	deps.loadMetricsAddr = func() (string, error) { return "127.0.0.1:0", nil }
	deps.startMetrics = func(context.Context, string, *observability.Metrics, *slog.Logger) (metricsServer, error) {
		return metricsSrv, nil
	}
	started := make(chan string, 1)
	deps.onStarted = func(listener net.Listener) { started <- listener.Addr().String() }

	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	done := make(chan error, 1)
	go func() { done <- run(ctx, deps) }()
	addr := waitForStart(t, started, done)

	go func() {
		client := &http.Client{Timeout: 2 * time.Second}
		if resp, err := client.Get("http://" + addr + "/health/ready"); err == nil {
			_, _ = io.Copy(io.Discard, resp.Body)
			_ = resp.Body.Close()
		}
	}()
	<-entered
	cancel()

	select {
	case err := <-done:
		if !errors.Is(err, context.DeadlineExceeded) {
			t.Fatalf("run() error = %v, want wrapped deadline error", err)
		}
	case <-time.After(2 * time.Second):
		t.Fatal("run() did not stop after shutdown timeout")
	}
	close(release)
	if got := metricsSrv.closed.Load(); got != 1 {
		t.Fatalf("metrics Close() calls = %d, want 1", got)
	}
	if err := metricsSrv.closeCtxErr.Load(); err != nil {
		t.Fatalf("metrics Close() received canceled/expired context: %v", err)
	}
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

func TestRunPoolCloseIsBoundedOnShutdown(t *testing.T) {
	p := &blockingClosePool{started: make(chan struct{}), release: make(chan struct{}), finished: make(chan struct{})}
	deps := happyDependencies(&p.fakePool)
	deps.newPool = func(context.Context, config.Database) (pool, error) { return p, nil }
	deps.shutdownTimeout = 50 * time.Millisecond
	started := make(chan string, 1)
	deps.onStarted = func(listener net.Listener) { started <- listener.Addr().String() }

	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	done := make(chan error, 1)
	go func() { done <- run(ctx, deps) }()
	waitForStart(t, started, done)
	cancel()
	<-p.started
	select {
	case err := <-done:
		if err == nil || !strings.Contains(err.Error(), "pool cleanup exceeded") {
			t.Fatalf("error = %v, want pool cleanup timeout", err)
		}
	case <-time.After(2 * time.Second):
		t.Fatal("blocking pool Close() hung API shutdown")
	}
	close(p.release)
	<-p.finished
}

func TestRunMetricsConfigurationFailurePrecedesPool(t *testing.T) {
	sentinel := errors.New("invalid metrics address")
	deps := happyDependencies(&fakePool{})
	deps.loadMetricsAddr = func() (string, error) { return "", sentinel }
	deps.newPool = func(context.Context, config.Database) (pool, error) {
		t.Fatal("database pool was created after invalid metrics configuration")
		return nil, nil
	}
	if err := run(context.Background(), deps); !errors.Is(err, sentinel) {
		t.Fatalf("run() error = %v, want metrics configuration sentinel", err)
	}
}

func TestRunMetricsStartupFailureClosesListenerAndPool(t *testing.T) {
	sentinel := errors.New("metrics bind failed")
	p := &fakePool{}
	deps := happyDependencies(p)
	deps.loadMetricsAddr = func() (string, error) { return "127.0.0.1:0", nil }
	listener, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	tracked := &trackingListener{Listener: listener}
	deps.listen = func(string, string) (net.Listener, error) { return tracked, nil }
	deps.startMetrics = func(context.Context, string, *observability.Metrics, *slog.Logger) (metricsServer, error) {
		return nil, sentinel
	}
	deps.onStarted = func(net.Listener) { t.Error("API started after metrics startup failure") }
	if err := run(context.Background(), deps); !errors.Is(err, sentinel) {
		t.Fatalf("run() error = %v, want metrics startup sentinel", err)
	}
	if !tracked.closed.Load() {
		t.Fatal("API listener remained open after metrics startup failure")
	}
	if got := p.closeCount.Load(); got != 1 {
		t.Fatalf("pool Close() calls = %d, want 1", got)
	}
}

func TestRunDoesNotStartMetricsWhenDisabled(t *testing.T) {
	deps := happyDependencies(&fakePool{})
	var metricsStartCalled atomic.Bool
	deps.startMetrics = func(context.Context, string, *observability.Metrics, *slog.Logger) (metricsServer, error) {
		metricsStartCalled.Store(true)
		return nil, nil
	}
	apiStarted := make(chan string, 1)
	deps.onStarted = func(listener net.Listener) { apiStarted <- listener.Addr().String() }
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan error, 1)
	go func() { done <- run(ctx, deps) }()
	waitForStart(t, apiStarted, done)
	cancel()
	if err := <-done; err != nil {
		t.Fatalf("run() error: %v", err)
	}
	if metricsStartCalled.Load() {
		t.Fatal("metrics listener started while disabled")
	}
}

func TestRunExposesAPIListenerMetricsWithoutPublicRoute(t *testing.T) {
	p := &fakePool{}
	deps := happyDependencies(p)
	deps.loadMetricsAddr = func() (string, error) { return "127.0.0.1:0", nil }
	metricsSeen := make(chan *observability.Metrics, 1)
	deps.newManagement = func(_ pool, _ config.API, _ config.DeliverySecurity, _ config.EndpointLimits, metrics *observability.Metrics, _ *slog.Logger) (managementRoutes, io.Closer, error) {
		metricsSeen <- metrics
		if metrics == nil {
			return nil, nil, errors.New("nil metrics registry")
		}
		metrics.Add(event.InexactNumberMetric, 2)
		return func(*http.ServeMux) {}, nil, nil
	}
	apiStarted := make(chan string, 1)
	metricsStarted := make(chan string, 1)
	deps.onStarted = func(listener net.Listener) { apiStarted <- listener.Addr().String() }
	deps.onMetricsStarted = func(address string) { metricsStarted <- address }

	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	done := make(chan error, 1)
	go func() { done <- run(ctx, deps) }()
	apiAddr := waitForStart(t, apiStarted, done)
	var metricsAddr string
	select {
	case metricsAddr = <-metricsStarted:
	case err := <-done:
		t.Fatalf("run exited before metrics startup: %v", err)
	case <-time.After(2 * time.Second):
		t.Fatal("metrics listener did not start")
	}
	select {
	case metrics := <-metricsSeen:
		if metrics == nil {
			t.Fatal("management composition received a nil metrics registry")
		}
	case <-time.After(time.Second):
		t.Fatal("management composition did not receive metrics")
	}

	client := &http.Client{Timeout: time.Second}
	response, err := client.Get("http://" + metricsAddr + "/metrics")
	if err != nil {
		t.Fatalf("scrape API metrics: %v", err)
	}
	body, _ := io.ReadAll(response.Body)
	_ = response.Body.Close()
	if response.StatusCode != http.StatusOK || !strings.Contains(string(body), event.InexactNumberMetric+" 2") {
		t.Fatalf("metrics response = %d %q", response.StatusCode, body)
	}
	if strings.Contains(string(body), "{") {
		t.Fatalf("metrics response contains labels: %q", body)
	}
	response, err = client.Get("http://" + apiAddr + "/metrics")
	if err != nil {
		t.Fatalf("probe public API metrics route: %v", err)
	}
	_, _ = io.Copy(io.Discard, response.Body)
	_ = response.Body.Close()
	if response.StatusCode != http.StatusNotFound {
		t.Fatalf("public API /metrics status = %d, want 404", response.StatusCode)
	}

	cancel()
	select {
	case err := <-done:
		if err != nil {
			t.Fatalf("run() error: %v", err)
		}
	case <-time.After(3 * time.Second):
		t.Fatal("run did not stop after cancellation")
	}
	if response, err := client.Get("http://" + metricsAddr + "/metrics"); err == nil {
		_, _ = io.Copy(io.Discard, response.Body)
		_ = response.Body.Close()
		t.Fatal("metrics listener remained reachable after shutdown")
	}
	if got := p.closeCount.Load(); got != 1 {
		t.Fatalf("pool Close() calls = %d, want 1", got)
	}
}

func TestRunAPIMetricsListenerRestrictsRoutesAndRejectsInvalidLogLevel(t *testing.T) {
	t.Run("invalid log level fails startup", func(t *testing.T) {
		deps := happyDependencies(&fakePool{})
		deps.loadLogLevel = func() (slog.Level, error) {
			return 0, errors.New("HOOKFLOW_LOG_LEVEL must be one of debug, info, warn, error")
		}
		err := run(context.Background(), deps)
		if err == nil || !strings.Contains(err.Error(), "load log level configuration") {
			t.Fatalf("run() error = %v, want log level failure", err)
		}
	})

	t.Run("metrics listener serves only exact /metrics and respects HOOKFLOW_LOG_LEVEL", func(t *testing.T) {
		p := &fakePool{}
		deps := happyDependencies(p)
		var logs bytes.Buffer
		deps.logOutput = &logs
		deps.loadLogLevel = func() (slog.Level, error) { return slog.LevelWarn, nil }
		deps.loadMetricsAddr = func() (string, error) { return "127.0.0.1:0", nil }
		metricsStarted := make(chan string, 1)
		deps.onMetricsStarted = func(addr string) { metricsStarted <- addr }

		ctx, cancel := context.WithCancel(context.Background())
		defer cancel()
		done := make(chan error, 1)
		go func() { done <- run(ctx, deps) }()

		var metricsAddr string
		select {
		case metricsAddr = <-metricsStarted:
		case err := <-done:
			t.Fatalf("run exited early: %v", err)
		case <-time.After(2 * time.Second):
			t.Fatal("metrics listener did not start")
		}

		client := &http.Client{Timeout: time.Second}
		for _, path := range []string{"/", "/metrics/", "/metrics/extra", "/health/live", "/health/ready"} {
			req, _ := http.NewRequestWithContext(context.Background(), http.MethodGet, "http://"+metricsAddr+path, nil)
			resp, err := client.Do(req)
			if err != nil {
				t.Fatalf("GET %s: %v", path, err)
			}
			_, _ = io.Copy(io.Discard, resp.Body)
			_ = resp.Body.Close()
			if resp.StatusCode != http.StatusNotFound {
				t.Fatalf("GET %s on API metrics listener = %d, want 404", path, resp.StatusCode)
			}
		}

		cancel()
		if err := <-done; err != nil {
			t.Fatalf("run() error: %v", err)
		}
		// LevelWarn suppresses Info startup messages.
		if strings.Contains(logs.String(), `"starting API"`) {
			t.Fatalf("expected WARN log level to filter INFO messages: %s", logs.String())
		}
	})
}

func waitForStart(t *testing.T, started <-chan string, done <-chan error) string {
	t.Helper()
	select {
	case addr := <-started:
		return addr
	case err := <-done:
		t.Fatalf("run() exited before starting: %v", err)
	case <-time.After(2 * time.Second):
		t.Fatal("API server did not start")
	}
	return ""
}

type trackingCloser struct {
	closeCount atomic.Int32
	onClose    func()
}

func (c *trackingCloser) Close() error {
	c.closeCount.Add(1)
	if c.onClose != nil {
		c.onClose()
	}
	return nil
}

func TestRunClosesKEKProviderOnCleanShutdownAndListenFailure(t *testing.T) {
	t.Run("clean shutdown closes provider after drain", func(t *testing.T) {
		p := &fakePool{}
		deps := happyDependencies(p)
		closer := &trackingCloser{}
		deps.newManagement = func(pool, config.API, config.DeliverySecurity, config.EndpointLimits, *observability.Metrics, *slog.Logger) (managementRoutes, io.Closer, error) {
			return func(*http.ServeMux) {}, closer, nil
		}
		started := make(chan string, 1)
		deps.onStarted = func(listener net.Listener) { started <- listener.Addr().String() }

		ctx, cancel := context.WithCancel(context.Background())
		done := make(chan error, 1)
		go func() { done <- run(ctx, deps) }()

		waitForStart(t, started, done)
		if got := closer.closeCount.Load(); got != 0 {
			t.Fatalf("provider closed while server active (%d)", got)
		}

		cancel()
		select {
		case err := <-done:
			if err != nil {
				t.Fatalf("run() error = %v", err)
			}
		case <-time.After(3 * time.Second):
			t.Fatal("run() did not stop after cancellation")
		}
		if got := closer.closeCount.Load(); got != 1 {
			t.Fatalf("provider Close() calls = %d, want 1", got)
		}
		if got := p.closeCount.Load(); got != 1 {
			t.Fatalf("pool Close() calls = %d, want 1", got)
		}
	})

	t.Run("early listen failure closes provider and pool", func(t *testing.T) {
		p := &fakePool{}
		deps := happyDependencies(p)
		closer := &trackingCloser{}
		deps.newManagement = func(pool, config.API, config.DeliverySecurity, config.EndpointLimits, *observability.Metrics, *slog.Logger) (managementRoutes, io.Closer, error) {
			return func(*http.ServeMux) {}, closer, nil
		}
		deps.listen = func(string, string) (net.Listener, error) {
			return nil, errors.New("port already in use")
		}

		err := run(context.Background(), deps)
		if err == nil || !strings.Contains(err.Error(), "port already in use") {
			t.Fatalf("run() error = %v, want listen failure", err)
		}
		if got := closer.closeCount.Load(); got != 1 {
			t.Fatalf("provider Close() calls = %d, want 1", got)
		}
		if got := p.closeCount.Load(); got != 1 {
			t.Fatalf("pool Close() calls = %d, want 1", got)
		}
	})
}

func TestRunDoesNotCloseKEKProviderWhileActiveHandlerRemains(t *testing.T) {
	entered := make(chan struct{})
	release := make(chan struct{})
	finished := make(chan struct{})
	var enteredOnce, finishedOnce sync.Once

	p := &fakePool{
		pingFn: func(context.Context) error {
			enteredOnce.Do(func() { close(entered) })
			<-release
			finishedOnce.Do(func() { close(finished) })
			return nil
		},
	}
	deps := happyDependencies(p)
	deps.shutdownTimeout = 50 * time.Millisecond
	closer := &trackingCloser{}
	deps.newManagement = func(pool, config.API, config.DeliverySecurity, config.EndpointLimits, *observability.Metrics, *slog.Logger) (managementRoutes, io.Closer, error) {
		return func(*http.ServeMux) {}, closer, nil
	}
	started := make(chan string, 1)
	deps.onStarted = func(listener net.Listener) { started <- listener.Addr().String() }

	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	done := make(chan error, 1)
	go func() { done <- run(ctx, deps) }()

	addr := waitForStart(t, started, done)
	clientDone := make(chan struct{})
	go func() {
		defer close(clientDone)
		client := &http.Client{Timeout: 2 * time.Second}
		resp, err := client.Get("http://" + addr + "/health/ready")
		if err == nil {
			_, _ = io.Copy(io.Discard, resp.Body)
			_ = resp.Body.Close()
		}
	}()

	select {
	case <-entered:
	case <-time.After(2 * time.Second):
		t.Fatal("readiness handler did not begin")
	}

	cancel()
	select {
	case err := <-done:
		if err == nil || !errors.Is(err, context.DeadlineExceeded) {
			t.Fatalf("run() error = %v, want deadline exceeded", err)
		}
	case <-time.After(2 * time.Second):
		t.Fatal("run() did not exit after shutdown timeout")
	}

	if got := closer.closeCount.Load(); got != 0 {
		t.Fatalf("provider Close() calls while active handler remained = %d, want 0", got)
	}
	if got := p.closeCount.Load(); got != 0 {
		t.Fatalf("pool Close() calls while active handler remained = %d, want 0", got)
	}

	close(release)
	select {
	case <-finished:
	case <-time.After(2 * time.Second):
		t.Fatal("blocked readiness handler did not finish")
	}
	<-clientDone
}

func TestRunPropagatesAndSanitizesRequestIDHeader(t *testing.T) {
	p := &fakePool{}
	deps := happyDependencies(p)
	var seenCtxIDs sync.Map
	deps.newManagement = func(pool, config.API, config.DeliverySecurity, config.EndpointLimits, *observability.Metrics, *slog.Logger) (managementRoutes, io.Closer, error) {
		return func(mux *http.ServeMux) {
			mux.HandleFunc("GET /v1/probe-reqid", func(w http.ResponseWriter, r *http.Request) {
				reqID := management.RequestIDFromContext(r.Context())
				seenCtxIDs.Store(r.URL.RawQuery, reqID)
				w.WriteHeader(http.StatusOK)
			})
		}, nil, nil
	}
	started := make(chan string, 1)
	deps.onStarted = func(listener net.Listener) { started <- listener.Addr().String() }

	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	done := make(chan error, 1)
	go func() { done <- run(ctx, deps) }()

	addr := waitForStart(t, started, done)
	client := &http.Client{Timeout: 2 * time.Second}

	// 1. Valid X-Request-Id echoed and propagated into request context.
	reqValid, err := http.NewRequest(http.MethodGet, "http://"+addr+"/v1/probe-reqid?case=valid", nil)
	if err != nil {
		t.Fatal(err)
	}
	const validID = "req_2026-01.trace:42"
	reqValid.Header.Set(management.RequestIDHeader, validID)
	respValid, err := client.Do(reqValid)
	if err != nil {
		t.Fatalf("valid request failed: %v", err)
	}
	_, _ = io.Copy(io.Discard, respValid.Body)
	_ = respValid.Body.Close()
	if got := respValid.Header.Get(management.RequestIDHeader); got != validID {
		t.Fatalf("valid X-Request-Id response = %q, want %q", got, validID)
	}
	if ctxID, _ := seenCtxIDs.Load("case=valid"); ctxID != validID {
		t.Fatalf("valid context request_id = %q, want %q", ctxID, validID)
	}

	// 2. Missing X-Request-Id generates a valid UUIDv7-compatible ID.
	respMissing, err := client.Get("http://" + addr + "/v1/probe-reqid?case=missing")
	if err != nil {
		t.Fatalf("missing-header request failed: %v", err)
	}
	_, _ = io.Copy(io.Discard, respMissing.Body)
	_ = respMissing.Body.Close()
	genID := respMissing.Header.Get(management.RequestIDHeader)
	if !management.ValidRequestID(genID) || len(genID) != 36 {
		t.Fatalf("generated X-Request-Id = %q, want valid 36-char UUIDv7", genID)
	}
	if ctxID, _ := seenCtxIDs.Load("case=missing"); ctxID != genID {
		t.Fatalf("missing-header context request_id = %q, want %q", ctxID, genID)
	}

	// 3. Invalid X-Request-Id (spaces/quotes) and duplicate headers are rejected & replaced.
	for _, tc := range []struct {
		name    string
		query   string
		headers []string
	}{
		{name: "invalid chars", query: "case=invalid", headers: []string{`bad "log" injection`}},
		{name: "duplicate headers", query: "case=dup", headers: []string{"req-1", "req-2"}},
	} {
		req, err := http.NewRequest(http.MethodGet, "http://"+addr+"/v1/probe-reqid?"+tc.query, nil)
		if err != nil {
			t.Fatal(err)
		}
		for _, v := range tc.headers {
			req.Header.Add(management.RequestIDHeader, v)
		}
		resp, err := client.Do(req)
		if err != nil {
			t.Fatalf("%s request failed: %v", tc.name, err)
		}
		_, _ = io.Copy(io.Discard, resp.Body)
		_ = resp.Body.Close()
		got := resp.Header.Get(management.RequestIDHeader)
		if !management.ValidRequestID(got) || got == tc.headers[0] {
			t.Fatalf("%s X-Request-Id = %q, want sanitized replacement", tc.name, got)
		}
		if ctxID, _ := seenCtxIDs.Load(tc.query); ctxID != got {
			t.Fatalf("%s context request_id = %q, want %q", tc.name, ctxID, got)
		}
	}

	cancel()
	select {
	case err := <-done:
		if err != nil {
			t.Fatalf("run() error = %v", err)
		}
	case <-time.After(3 * time.Second):
		t.Fatal("run() did not stop")
	}
}

func TestRunRejectsInsecureDevCookieInProduction(t *testing.T) {
	// 1. Production DeliverySecurity + CookieInsecureDev=true fails before opening PostgreSQL.
	p1 := &fakePool{}
	poolCalled := false
	deps1 := happyDependencies(p1)
	deps1.loadDeliverySecurity = func() (config.DeliverySecurity, error) {
		return config.DeliverySecurity{Mode: config.ModeProduction}, nil
	}
	deps1.loadAPIConfig = func() (config.API, error) {
		return config.API{
			Addr:    "127.0.0.1:0",
			Session: config.APISession{CookieInsecureDev: true},
		}, nil
	}
	deps1.newPool = func(context.Context, config.Database) (pool, error) {
		poolCalled = true
		return p1, nil
	}
	if err := run(context.Background(), deps1); err == nil || !strings.Contains(err.Error(), config.EnvSessionCookieInsecureDev) {
		t.Fatalf("run() in production with insecure dev cookie = %v, want rejection referencing %s", err, config.EnvSessionCookieInsecureDev)
	}
	if poolCalled {
		t.Fatal("database pool must not be opened when insecure dev cookie is rejected in production")
	}

	// 2. Production Database config ModeProduction + CookieInsecureDev=true also fails closed.
	deps2 := happyDependencies(&fakePool{})
	deps2.loadConfig = func() (config.Config, error) {
		cfg := testDatabaseConfig()
		cfg.Mode = config.ModeProduction
		return cfg, nil
	}
	deps2.loadAPIConfig = deps1.loadAPIConfig
	deps2.newPool = deps1.newPool
	if err := run(context.Background(), deps2); err == nil || !strings.Contains(err.Error(), config.EnvSessionCookieInsecureDev) {
		t.Fatalf("run() with DB production mode and insecure dev cookie = %v, want error", err)
	}

	// 3. Direct call to defaultManagementRoutes also rejects production insecure dev cookie.
	if _, _, err := defaultManagementRoutes(&fakePool{}, config.API{
		Session: config.APISession{CookieInsecureDev: true},
	}, config.DeliverySecurity{Mode: config.ModeProduction}, config.EndpointLimits{MaxActivePerOrganization: 10}, nil, slog.New(slog.NewTextHandler(io.Discard, nil))); err == nil {
		t.Fatal("defaultManagementRoutes must reject CookieInsecureDev in production mode")
	}

	// 4. Development mode with CookieInsecureDev=true and Production mode with CookieInsecureDev=false pass startup config check.
	depsDev := happyDependencies(&fakePool{})
	depsDev.loadAPIConfig = deps1.loadAPIConfig
	if _, err := loadAPIStartupConfig(depsDev); err != nil {
		t.Fatalf("development mode with CookieInsecureDev=true unexpectedly failed: %v", err)
	}
	depsProdSecure := happyDependencies(&fakePool{})
	depsProdSecure.loadDeliverySecurity = func() (config.DeliverySecurity, error) {
		return config.DeliverySecurity{Mode: config.ModeProduction}, nil
	}
	if _, err := loadAPIStartupConfig(depsProdSecure); err != nil {
		t.Fatalf("production mode with secure cookies unexpectedly failed: %v", err)
	}
}
