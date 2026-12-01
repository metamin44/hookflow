package main

import (
	"context"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"os"
	"time"

	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/metamin44/hookflow/internal/app/outbox"
	"github.com/metamin44/hookflow/internal/app/publisher"
	"github.com/metamin44/hookflow/internal/platform/config"
	"github.com/metamin44/hookflow/internal/platform/database"
	"github.com/metamin44/hookflow/internal/platform/id"
	"github.com/metamin44/hookflow/internal/platform/observability"
)

const (
	startupTimeout         = 15 * time.Second
	defaultShutdownTimeout = 10 * time.Second
)

type pool interface {
	Ping(context.Context) error
	Close()
	Raw() *pgxpool.Pool
}

type relayRuntime interface {
	Start(context.Context) error
	Run(context.Context) error
	Close()
}

type dependencies struct {
	loadConfig      func() (config.Config, error)
	loadPublisher   func() (config.Publisher, error)
	loadRabbitMQ    func() (config.RabbitMQ, error)
	loadMetricsAddr func() (string, error)
	loadLogLevel    func() (slog.Level, error)
	newPool         func(context.Context, config.Database) (pool, error)
	newRelay        func(context.Context, pool, config.Publisher, config.RabbitMQ, string, *slog.Logger, *observability.Metrics) (relayRuntime, error)
	startMetrics    func(context.Context, string, *observability.Metrics, func(context.Context) error, *slog.Logger) (metricsServer, error)
	logOutput       io.Writer
	shutdownTimeout time.Duration
	onStarted       func()
}

type metricsServer interface {
	Close(context.Context) error
}

func defaultDependencies() dependencies {
	return dependencies{
		loadConfig: config.Load, loadPublisher: config.LoadPublisher,
		loadRabbitMQ: config.LoadRabbitMQ, loadMetricsAddr: config.LoadMetricsAddr,
		loadLogLevel: config.LoadLogLevel,
		newPool:      func(ctx context.Context, cfg config.Database) (pool, error) { return database.NewPool(ctx, cfg) },
		newRelay: func(ctx context.Context, db pool, cfg config.Publisher, rabbit config.RabbitMQ, processID string, logger *slog.Logger, metrics *observability.Metrics) (relayRuntime, error) {
			store := outbox.NewStore(db.Raw(), logger)
			session, err := publisher.NewSession(rabbit, cfg.ConfirmTimeout, logger, metrics)
			if err != nil {
				return nil, err
			}
			relay, err := publisher.NewRelay(publisher.Options{
				Config: cfg, RabbitMQ: rabbit, ProcessID: processID, Store: store,
				NewToken: outbox.RandomToken, Broker: session, Logger: logger, Metrics: metrics,
			})
			if err != nil {
				session.Close()
				return nil, err
			}
			if err := relay.Start(ctx); err != nil {
				session.Close()
				return nil, err
			}
			return relay, nil
		},
		startMetrics: func(ctx context.Context, address string, metrics *observability.Metrics, readiness func(context.Context) error, logger *slog.Logger) (metricsServer, error) {
			return observability.StartOperationalServer(ctx, address, metrics, readiness, logger)
		},
		logOutput: os.Stdout, shutdownTimeout: defaultShutdownTimeout,
	}
}

// newShutdownContext transfers cancellation ownership to run's deferred
// resource cleanup so it stays live across relay drain and pool close.
func newShutdownContext(timeout time.Duration) (context.Context, context.CancelFunc) {
	return context.WithTimeout(context.Background(), timeout)
}

func isClosed(done <-chan struct{}) bool {
	select {
	case <-done:
		return true
	default:
		return false
	}
}

func closePublisherResources(ctx context.Context, db pool, relay relayRuntime, metrics metricsServer, relayDone <-chan struct{}) error {
	var closeErr error
	if metrics != nil {
		metricsCtx, cancelMetrics := context.WithTimeout(context.Background(), 5*time.Second)
		closeErr = errors.Join(closeErr, metrics.Close(metricsCtx))
		cancelMetrics()
	}
	if relayDone != nil && !isClosed(relayDone) {
		return errors.Join(closeErr, errors.New("shutdown publisher: PostgreSQL pool left open because relay has not returned"))
	}
	if relay != nil {
		relay.Close()
	}
	closed := make(chan struct{})
	go func() {
		db.Close()
		close(closed)
	}()
	select {
	case <-closed:
	case <-ctx.Done():
		closeErr = errors.Join(closeErr, errors.New("shutdown publisher: PostgreSQL pool cleanup exceeded the overall deadline"))
	}
	return closeErr
}

func run(ctx context.Context, deps dependencies) (runErr error) {
	cfg, err := deps.loadConfig()
	if err != nil {
		return fmt.Errorf("load database configuration: %w", err)
	}
	publisherCfg, err := deps.loadPublisher()
	if err != nil {
		return fmt.Errorf("load publisher configuration: %w", err)
	}
	rabbitCfg, err := deps.loadRabbitMQ()
	if err != nil {
		return fmt.Errorf("load RabbitMQ configuration: %w", err)
	}
	metricsAddr, err := deps.loadMetricsAddr()
	if err != nil {
		return fmt.Errorf("load metrics configuration: %w", err)
	}
	logLevel := slog.LevelInfo
	if deps.loadLogLevel != nil {
		logLevel, err = deps.loadLogLevel()
		if err != nil {
			return fmt.Errorf("load log level configuration: %w", err)
		}
	}
	logger := slog.New(slog.NewJSONHandler(deps.logOutput, &slog.HandlerOptions{Level: logLevel}))
	metrics := observability.New()
	processID, err := id.NewV7()
	if err != nil {
		return fmt.Errorf("generate publisher process id: %w", err)
	}

	startupCtx, cancelStartup := context.WithTimeout(ctx, startupTimeout)
	defer cancelStartup()
	db, err := deps.newPool(startupCtx, cfg.Database)
	if err != nil {
		return fmt.Errorf("initialize PostgreSQL: %w", err)
	}
	if sp, ok := db.(interface{ Stat() *pgxpool.Stat }); ok {
		metrics.RegisterDBPoolStats(func() observability.DBPoolStats {
			stat := sp.Stat()
			if stat == nil {
				return nil
			}
			return stat
		})
	}
	timeout := deps.shutdownTimeout
	if timeout <= 0 {
		timeout = defaultShutdownTimeout
	}
	var shutdownCtx context.Context
	var cancelShutdown context.CancelFunc
	var relay relayRuntime
	var metricsHandle metricsServer
	var relayDone chan struct{}
	defer func() {
		if shutdownCtx == nil {
			shutdownCtx, cancelShutdown = newShutdownContext(timeout)
		}
		defer cancelShutdown()
		runErr = errors.Join(runErr, closePublisherResources(shutdownCtx, db, relay, metricsHandle, relayDone))
	}()

	relay, err = deps.newRelay(startupCtx, db, publisherCfg, rabbitCfg, processID, logger, metrics)
	cancelStartup()
	if err != nil {
		return fmt.Errorf("initialize publisher runtime: %w", err)
	}
	if metricsAddr != "" {
		pubReadiness := func(probeCtx context.Context) error {
			if metrics.Get("hookflow_publisher_ready") != 1 {
				return errors.New("publisher broker session not ready")
			}
			return db.Ping(probeCtx)
		}
		metricsHandle, err = deps.startMetrics(ctx, metricsAddr, metrics, pubReadiness, logger)
		if err != nil {
			return err
		}
	}

	runCtx, cancelRun := context.WithCancel(ctx)
	defer cancelRun()
	done := make(chan error, 1)
	relayDone = make(chan struct{})
	go func() {
		err := relay.Run(runCtx)
		close(relayDone)
		done <- err
	}()
	if deps.onStarted != nil {
		deps.onStarted()
	}
	logger.Info("publisher started")

	select {
	case <-ctx.Done():
		logger.Info("publisher shutdown requested")
	case err := <-done:
		cancelRun()
		if err != nil {
			return fmt.Errorf("run publisher: %w", err)
		}
		if ctx.Err() == nil {
			return errors.New("run publisher: stopped unexpectedly")
		}
		return nil
	}

	shutdownCtx, cancelShutdown = newShutdownContext(timeout)
	cancelRun()
	select {
	case err := <-done:
		if err != nil {
			return fmt.Errorf("shutdown publisher: %w", err)
		}
	case <-shutdownCtx.Done():
		return fmt.Errorf("shutdown publisher: timed out after %s", timeout)
	}
	logger.Info("publisher shutdown completed")
	return nil
}
