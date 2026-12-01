// Package database provides PostgreSQL connection and migration infrastructure.
package database

import (
	"context"
	"crypto/tls"
	"fmt"
	"math"
	"net"
	"net/url"
	"strconv"
	"sync"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/metamin44/hookflow/internal/platform/config"
)

// Pool owns a PostgreSQL connection pool.
type Pool struct {
	mu     sync.RWMutex
	closed bool
	pool   *pgxpool.Pool
}

// NewPoolConfig builds a pgxpool configuration from validated settings,
// applying TLS settings, target_session_attrs, pool sizing/lifetimes, and
// PostgreSQL session timeouts.
func NewPoolConfig(cfg config.Database) (*pgxpool.Config, error) {
	poolConfig, err := pgxpool.ParseConfig(connectionURL(cfg))
	if err != nil {
		return nil, fmt.Errorf("invalid PostgreSQL pool configuration: %w", err)
	}
	poolConfig.ConnConfig.Password = cfg.Password
	enforceTLSFloor(poolConfig.ConnConfig)
	applyRuntimeTimeouts(poolConfig.ConnConfig, cfg, true)

	if cfg.MaxConns < 0 {
		return nil, fmt.Errorf("PostgreSQL pool max connections must not be negative")
	}
	if cfg.MinConns < 0 {
		return nil, fmt.Errorf("PostgreSQL pool min connections must not be negative")
	}
	if cfg.MaxConns > 0 {
		poolConfig.MaxConns = cfg.MaxConns
	}
	if cfg.MinConns > 0 {
		if poolConfig.MaxConns > 0 && cfg.MinConns > poolConfig.MaxConns {
			return nil, fmt.Errorf("PostgreSQL pool min connections (%d) exceeds max connections (%d)", cfg.MinConns, poolConfig.MaxConns)
		}
		poolConfig.MinConns = cfg.MinConns
	}
	if cfg.MaxConnLifetime > 0 {
		poolConfig.MaxConnLifetime = cfg.MaxConnLifetime
	}
	if cfg.MaxConnIdleTime > 0 {
		poolConfig.MaxConnIdleTime = cfg.MaxConnIdleTime
	}
	if cfg.HealthCheckPeriod > 0 {
		poolConfig.HealthCheckPeriod = cfg.HealthCheckPeriod
	}
	return poolConfig, nil
}

// newConnConfig builds a direct pgx.ConnConfig for migrations and admin tasks.
// It preserves TLS, target_session_attrs, and idle_in_transaction_session_timeout.
// Default statement_timeout and lock_timeout values are omitted so schema DDL
// migrations do not abort mid-flight and dirty schema_migrations, while explicit
// operator overrides (positive durations or 0 to disable) are honored.
func newConnConfig(cfg config.Database) (*pgx.ConnConfig, error) {
	connConfig, err := pgx.ParseConfig(connectionURL(cfg))
	if err != nil {
		return nil, fmt.Errorf("invalid PostgreSQL connection configuration: %w", err)
	}
	connConfig.Password = cfg.Password
	enforceTLSFloor(connConfig)
	applyRuntimeTimeouts(connConfig, cfg, false)
	return connConfig, nil
}

func enforceTLSFloor(connConfig *pgx.ConnConfig) {
	if connConfig.TLSConfig != nil && connConfig.TLSConfig.MinVersion < tls.VersionTLS12 {
		connConfig.TLSConfig.MinVersion = tls.VersionTLS12
	}
}

func applyRuntimeTimeouts(connConfig *pgx.ConnConfig, cfg config.Database, includeDefaults bool) {
	if connConfig.RuntimeParams == nil {
		connConfig.RuntimeParams = make(map[string]string)
	}
	if (includeDefaults || cfg.StatementTimeoutExplicit) && cfg.StatementTimeout > 0 {
		connConfig.RuntimeParams["statement_timeout"] = durationMillis(cfg.StatementTimeout)
	}
	if (includeDefaults || cfg.LockTimeoutExplicit) && cfg.LockTimeout > 0 {
		connConfig.RuntimeParams["lock_timeout"] = durationMillis(cfg.LockTimeout)
	}
	if cfg.IdleInTransactionSessionTimeout > 0 {
		connConfig.RuntimeParams["idle_in_transaction_session_timeout"] = durationMillis(cfg.IdleInTransactionSessionTimeout)
	}
}

func durationMillis(d time.Duration) string {
	ms := d.Milliseconds()
	if ms < 1 {
		ms = 1
	}
	return strconv.FormatInt(ms, 10)
}

func connectionURL(cfg config.Database) string {
	u := &url.URL{
		Scheme: "postgres",
		User:   url.User(cfg.User),
		Host:   net.JoinHostPort(cfg.Host, strconv.Itoa(int(cfg.Port))),
		Path:   "/" + cfg.Name,
	}
	query := u.Query()
	query.Set("sslmode", cfg.SSLMode)
	if cfg.SSLRootCert != "" {
		query.Set("sslrootcert", cfg.SSLRootCert)
	}
	if cfg.TargetSessionAttrs != "" {
		query.Set("target_session_attrs", cfg.TargetSessionAttrs)
	}
	u.RawQuery = query.Encode()
	return u.String()
}

// NewPool creates a PostgreSQL pool with configured settings and verifies
// connectivity with Ping.
func NewPool(ctx context.Context, cfg config.Database) (*Pool, error) {
	return NewPoolWithSize(ctx, cfg, 0)
}

// NewPoolWithSize creates a PostgreSQL pool with an explicit maximum connection
// count override. Zero uses cfg.MaxConns (or pgxpool defaults if also zero).
func NewPoolWithSize(ctx context.Context, cfg config.Database, maxConnections int) (*Pool, error) {
	if maxConnections < 0 {
		return nil, fmt.Errorf("PostgreSQL pool size must not be negative")
	}
	if int64(maxConnections) > math.MaxInt32 {
		return nil, fmt.Errorf("PostgreSQL pool size must fit a signed 32-bit integer")
	}
	if maxConnections > 0 {
		cfg.MaxConns = int32(maxConnections)
		if cfg.MinConns > cfg.MaxConns {
			cfg.MinConns = cfg.MaxConns
		}
	}
	poolConfig, err := NewPoolConfig(cfg)
	if err != nil {
		return nil, err
	}

	raw, err := pgxpool.NewWithConfig(ctx, poolConfig)
	if err != nil {
		return nil, fmt.Errorf("create PostgreSQL connection pool: %w", err)
	}

	p := &Pool{pool: raw}
	if err := p.Ping(ctx); err != nil {
		p.Close()
		return nil, fmt.Errorf("verify PostgreSQL connection: %w", err)
	}
	return p, nil
}

// Ping verifies that the pool can reach PostgreSQL.
func (p *Pool) Ping(ctx context.Context) error {
	return p.pool.Ping(ctx)
}

// Close releases the pool and all of its connections. It is safe to call
// repeatedly and concurrently with Stat.
func (p *Pool) Close() {
	if p == nil {
		return
	}
	p.mu.Lock()
	if p.closed {
		p.mu.Unlock()
		return
	}
	p.closed = true
	raw := p.pool
	p.mu.Unlock()
	if raw != nil {
		raw.Close()
	}
}

// Stat returns the current pgxpool statistics snapshot, or nil when the pool
// is nil or closed.
func (p *Pool) Stat() *pgxpool.Stat {
	if p == nil {
		return nil
	}
	p.mu.RLock()
	defer p.mu.RUnlock()
	if p.closed || p.pool == nil {
		return nil
	}
	return p.pool.Stat()
}

// Raw returns the underlying pgxpool.Pool for repositories and health checks.
func (p *Pool) Raw() *pgxpool.Pool {
	return p.pool
}
