package observability

import "time"

// DBPoolStats captures the read-only pool statistics surface exposed by
// *pgxpool.Stat without coupling observability to pgxpool.
type DBPoolStats interface {
	MaxConns() int32
	TotalConns() int32
	AcquiredConns() int32
	IdleConns() int32
	ConstructingConns() int32
	AcquireCount() int64
	AcquireDuration() time.Duration
	EmptyAcquireCount() int64
	EmptyAcquireWaitTime() time.Duration
	CanceledAcquireCount() int64
	NewConnsCount() int64
	MaxLifetimeDestroyCount() int64
	MaxIdleDestroyCount() int64
}

// RegisterDBPoolStats registers a pull collector that exports PostgreSQL
// connection pool statistics on /metrics scrapes. The callback must return an
// untyped nil when the pool is unavailable or closed.
func (m *Metrics) RegisterDBPoolStats(fn func() DBPoolStats) {
	if m == nil || fn == nil {
		return
	}
	m.RegisterCollector(func() []Sample {
		stat := fn()
		if stat == nil {
			return nil
		}
		return []Sample{
			{
				Name:  "hookflow_db_pool_max_conns",
				Kind:  TypeGauge,
				Help:  "Maximum configured connections in the PostgreSQL pool.",
				Value: float64(stat.MaxConns()),
			},
			{
				Name:  "hookflow_db_pool_total_conns",
				Kind:  TypeGauge,
				Help:  "Total connections currently managed by the PostgreSQL pool.",
				Value: float64(stat.TotalConns()),
			},
			{
				Name:  "hookflow_db_pool_acquired_conns",
				Kind:  TypeGauge,
				Help:  "Currently acquired PostgreSQL pool connections.",
				Value: float64(stat.AcquiredConns()),
			},
			{
				Name:  "hookflow_db_pool_idle_conns",
				Kind:  TypeGauge,
				Help:  "Currently idle PostgreSQL pool connections.",
				Value: float64(stat.IdleConns()),
			},
			{
				Name:  "hookflow_db_pool_constructing_conns",
				Kind:  TypeGauge,
				Help:  "PostgreSQL pool connections currently being established.",
				Value: float64(stat.ConstructingConns()),
			},
			{
				Name:  "hookflow_db_pool_acquire_total",
				Kind:  TypeCounter,
				Help:  "Cumulative successful PostgreSQL pool connection acquisitions.",
				Value: float64(stat.AcquireCount()),
			},
			{
				Name:    "hookflow_db_pool_acquire_duration_seconds_total",
				Kind:    TypeCounter,
				Help:    "Cumulative time spent acquiring PostgreSQL pool connections in seconds.",
				Value:   stat.AcquireDuration().Seconds(),
				IsFloat: true,
			},
			{
				Name:  "hookflow_db_pool_empty_acquire_total",
				Kind:  TypeCounter,
				Help:  "Cumulative successful PostgreSQL pool acquisitions that waited because the pool was empty.",
				Value: float64(stat.EmptyAcquireCount()),
			},
			{
				Name:    "hookflow_db_pool_empty_acquire_wait_seconds_total",
				Kind:    TypeCounter,
				Help:    "Cumulative wait duration for PostgreSQL pool acquisitions when no idle connection was available in seconds.",
				Value:   stat.EmptyAcquireWaitTime().Seconds(),
				IsFloat: true,
			},
			{
				Name:  "hookflow_db_pool_canceled_acquire_total",
				Kind:  TypeCounter,
				Help:  "Cumulative PostgreSQL pool connection acquisitions canceled by context.",
				Value: float64(stat.CanceledAcquireCount()),
			},
			{
				Name:  "hookflow_db_pool_new_conns_total",
				Kind:  TypeCounter,
				Help:  "Cumulative new PostgreSQL connections opened by the pool.",
				Value: float64(stat.NewConnsCount()),
			},
			{
				Name:  "hookflow_db_pool_max_lifetime_destroy_total",
				Kind:  TypeCounter,
				Help:  "Cumulative PostgreSQL connections closed due to MaxConnLifetime.",
				Value: float64(stat.MaxLifetimeDestroyCount()),
			},
			{
				Name:  "hookflow_db_pool_max_idle_destroy_total",
				Kind:  TypeCounter,
				Help:  "Cumulative PostgreSQL connections closed due to MaxConnIdleTime.",
				Value: float64(stat.MaxIdleDestroyCount()),
			},
		}
	})
}
