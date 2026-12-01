package observability

import (
	"fmt"
	"math"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"time"
)

func TestMetricsHandler(t *testing.T) {
	metrics := New()
	metrics.Set("hookflow_broker_ready", 1)
	metrics.Add("hookflow_publisher_confirmed_total", 2)

	recorder := httptest.NewRecorder()
	metrics.Handler().ServeHTTP(recorder, httptest.NewRequest(http.MethodGet, "/metrics", nil))
	if recorder.Code != http.StatusOK {
		t.Fatalf("status = %d", recorder.Code)
	}
	body := recorder.Body.String()
	for _, want := range []string{
		"# TYPE hookflow_broker_ready gauge",
		"hookflow_broker_ready 1",
		"# TYPE hookflow_publisher_confirmed_total counter",
		"hookflow_publisher_confirmed_total 2",
	} {
		if !strings.Contains(body, want) {
			t.Fatalf("metrics body missing %q: %s", want, body)
		}
	}
}

func TestMetricsConcurrentAdd(t *testing.T) {
	metrics := New()
	metrics.Set("hookflow_worker_completed_total", 0)
	var wait sync.WaitGroup
	for range 8 {
		wait.Add(1)
		go func() {
			defer wait.Done()
			for range 1000 {
				metrics.Add("hookflow_worker_completed_total", 1)
			}
		}()
	}
	wait.Wait()
	if got := metrics.render(); !strings.Contains(got, "hookflow_worker_completed_total 8000") {
		t.Fatalf("unexpected metrics: %s", got)
	}
}

func TestMetricsRejectsPost(t *testing.T) {
	recorder := httptest.NewRecorder()
	New().Handler().ServeHTTP(recorder, httptest.NewRequest(http.MethodPost, "/metrics", nil))
	if recorder.Code != http.StatusMethodNotAllowed {
		t.Fatalf("status = %d, want 405", recorder.Code)
	}
	if allow := recorder.Header().Get("Allow"); allow != http.MethodGet {
		t.Fatalf("Allow = %q, want GET", allow)
	}
}

func TestMetricsHandlerRejectsNonMetricsPath(t *testing.T) {
	recorder := httptest.NewRecorder()
	New().Handler().ServeHTTP(recorder, httptest.NewRequest(http.MethodGet, "/metrics/extra", nil))
	if recorder.Code != http.StatusNotFound {
		t.Fatalf("status = %d, want 404", recorder.Code)
	}
}

func TestMetricsLabeledHistogramSeriesCapAndHelpMetadata(t *testing.T) {
	m := New()
	m.Describe("hookflow_broker_ready", TypeGauge, "Broker session readiness.")
	m.Set("hookflow_broker_ready", 1)
	m.AddCounter("hookflow_test_events_total", "Test events processed.", 3,
		Label{Name: "b_label", Value: "two\"quote\nline"},
		Label{Name: "a_label", Value: `one\slash`},
	)
	m.SetGauge("hookflow_test_age_seconds", "Age in seconds.", 12.5, Label{Name: "pass", Value: "expire"})

	buckets := []float64{0.1, 0.5, 1.0}
	m.ObserveHistogram("hookflow_test_duration_seconds", "Test duration.", 0.05, buckets, Label{Name: "route", Value: "/v1/events"})
	m.ObserveHistogram("hookflow_test_duration_seconds", "Test duration.", 0.30, buckets, Label{Name: "route", Value: "/v1/events"})
	m.ObserveHistogram("hookflow_test_duration_seconds", "Test duration.", 2.00, buckets, Label{Name: "route", Value: "/v1/events"})
	// NaN/Inf ignored; negative clamped to 0.
	m.ObserveHistogram("hookflow_test_duration_seconds", "Test duration.", math.NaN(), buckets, Label{Name: "route", Value: "/v1/events"})
	m.ObserveHistogram("hookflow_test_duration_seconds", "Test duration.", math.Inf(1), buckets, Label{Name: "route", Value: "/v1/events"})
	m.ObserveHistogram("hookflow_test_duration_seconds", "Test duration.", -1, buckets, Label{Name: "route", Value: "/v1/events"})

	// Overflow counter starts at 0 before cap is reached, then tracks drops.
	if got := m.Get(metricSeriesDroppedTotal); got != 0 {
		t.Fatalf("series dropped before overflow = %d, want 0", got)
	}

	// Verify series cap at maxSeriesPerMetric across counter + histogram families.
	for i := 0; i < maxSeriesPerMetric+50; i++ {
		m.AddCounter("hookflow_bounded_series_total", "Bounded series metric.", 1, Label{Name: "idx", Value: fmt.Sprintf("%d", i)})
	}
	for i := 0; i < maxSeriesPerMetric+10; i++ {
		m.ObserveHistogram("hookflow_bounded_hist_seconds", "Bounded histogram.", 0.1, buckets, Label{Name: "idx", Value: fmt.Sprintf("%d", i)})
	}
	if got := m.Get(metricSeriesDroppedTotal); got != 60 {
		t.Fatalf("hookflow_metrics_series_dropped_total = %d, want 60", got)
	}
	// Overflow counter must remain protected against overwriting or recursion.
	m.Set(metricSeriesDroppedTotal, 9999)
	m.Add(metricSeriesDroppedTotal, 9999)
	if got := m.Get(metricSeriesDroppedTotal); got != 60 {
		t.Fatalf("hookflow_metrics_series_dropped_total mutated externally to %d, want 60", got)
	}
	m.mu.RLock()
	fam := m.families["hookflow_bounded_series_total"]
	m.mu.RUnlock()
	fam.mu.RLock()
	seriesCount := len(fam.series)
	fam.mu.RUnlock()
	if seriesCount != maxSeriesPerMetric {
		t.Fatalf("series count = %d, want cap %d", seriesCount, maxSeriesPerMetric)
	}

	rendered := m.render()
	for _, want := range []string{
		"# HELP hookflow_broker_ready Broker session readiness.",
		"# TYPE hookflow_broker_ready gauge",
		"# TYPE hookflow_metrics_series_dropped_total counter",
		"hookflow_metrics_series_dropped_total 60",
		`hookflow_test_events_total{a_label="one\\slash",b_label="two\"quote\nline"} 3`,
		`hookflow_test_age_seconds{pass="expire"} 12.5`,
		"# HELP hookflow_test_duration_seconds Test duration.",
		"# TYPE hookflow_test_duration_seconds histogram",
		`hookflow_test_duration_seconds_bucket{route="/v1/events",le="0.1"} 2`,
		`hookflow_test_duration_seconds_bucket{route="/v1/events",le="0.5"} 3`,
		`hookflow_test_duration_seconds_bucket{route="/v1/events",le="1"} 3`,
		`hookflow_test_duration_seconds_bucket{route="/v1/events",le="+Inf"} 4`,
		`hookflow_test_duration_seconds_sum{route="/v1/events"} 2.35`,
		`hookflow_test_duration_seconds_count{route="/v1/events"} 4`,
	} {
		if !strings.Contains(rendered, want) {
			t.Fatalf("rendered metrics missing %q:\n%s", want, rendered)
		}
	}
}

type fakeDBPoolStats struct {
	maxConns, totalConns, acquiredConns, idleConns, constructing int32
	acquireCount, emptyCount, canceledCount, newConns            int64
	maxLifetimeDestroy, maxIdleDestroy                           int64
	acquireDuration, emptyWait                                   time.Duration
}

func (f fakeDBPoolStats) MaxConns() int32                     { return f.maxConns }
func (f fakeDBPoolStats) TotalConns() int32                   { return f.totalConns }
func (f fakeDBPoolStats) AcquiredConns() int32                { return f.acquiredConns }
func (f fakeDBPoolStats) IdleConns() int32                    { return f.idleConns }
func (f fakeDBPoolStats) ConstructingConns() int32            { return f.constructing }
func (f fakeDBPoolStats) AcquireCount() int64                 { return f.acquireCount }
func (f fakeDBPoolStats) AcquireDuration() time.Duration      { return f.acquireDuration }
func (f fakeDBPoolStats) EmptyAcquireCount() int64            { return f.emptyCount }
func (f fakeDBPoolStats) EmptyAcquireWaitTime() time.Duration { return f.emptyWait }
func (f fakeDBPoolStats) CanceledAcquireCount() int64         { return f.canceledCount }
func (f fakeDBPoolStats) NewConnsCount() int64                { return f.newConns }
func (f fakeDBPoolStats) MaxLifetimeDestroyCount() int64      { return f.maxLifetimeDestroy }
func (f fakeDBPoolStats) MaxIdleDestroyCount() int64          { return f.maxIdleDestroy }

func TestRegisterDBPoolStatsAndConcurrentScrape(t *testing.T) {
	m := New()

	var mu sync.RWMutex
	stats := &fakeDBPoolStats{
		maxConns:           16,
		totalConns:         8,
		acquiredConns:      3,
		idleConns:          4,
		constructing:       1,
		acquireCount:       42,
		acquireDuration:    1500 * time.Millisecond,
		emptyCount:         2,
		emptyWait:          250 * time.Millisecond,
		canceledCount:      1,
		newConns:           9,
		maxLifetimeDestroy: 3,
		maxIdleDestroy:     4,
	}
	m.RegisterDBPoolStats(func() DBPoolStats {
		mu.RLock()
		defer mu.RUnlock()
		if stats == nil {
			return nil
		}
		return stats
	})

	rendered := m.render()
	for _, want := range []string{
		"# TYPE hookflow_db_pool_max_conns gauge",
		"# HELP hookflow_db_pool_empty_acquire_total Cumulative successful PostgreSQL pool acquisitions that waited because the pool was empty.",
		"hookflow_db_pool_max_conns 16",
		"hookflow_db_pool_total_conns 8",
		"hookflow_db_pool_acquired_conns 3",
		"hookflow_db_pool_idle_conns 4",
		"hookflow_db_pool_constructing_conns 1",
		"hookflow_db_pool_acquire_total 42",
		"hookflow_db_pool_acquire_duration_seconds_total 1.5",
		"hookflow_db_pool_empty_acquire_total 2",
		"hookflow_db_pool_empty_acquire_wait_seconds_total 0.25",
		"hookflow_db_pool_canceled_acquire_total 1",
		"hookflow_db_pool_new_conns_total 9",
		"hookflow_db_pool_max_lifetime_destroy_total 3",
		"hookflow_db_pool_max_idle_destroy_total 4",
	} {
		if !strings.Contains(rendered, want) {
			t.Fatalf("pool metrics missing %q:\n%s", want, rendered)
		}
	}

	// Concurrent histogram updates + scrapes + pool closure returning nil must remain race-free.
	var wg sync.WaitGroup
	for g := 0; g < 6; g++ {
		wg.Add(1)
		go func(id int) {
			defer wg.Done()
			for i := 0; i < 50; i++ {
				m.ObserveHistogram("hookflow_concurrent_duration_seconds", "Concurrent latency.", 0.02*float64(i%5+1), DefaultHTTPDurationBuckets, Label{Name: "method", Value: "GET"})
				_ = m.render()
				if id == 0 && i == 25 {
					mu.Lock()
					stats = nil
					mu.Unlock()
				}
			}
		}(g)
	}
	wg.Wait()

	// Closed/nil snapshot must not emit stale pool stats or panic.
	afterClose := m.render()
	if strings.Contains(afterClose, "hookflow_db_pool_max_conns") {
		t.Fatalf("expected nil pool stats to emit nothing after close, got:\n%s", afterClose)
	}
}

func TestMetricsOverflowConcurrencyAndCollectorDeduplication(t *testing.T) {
	t.Run("concurrent overflow accounting is exact", func(t *testing.T) {
		m := New()
		var wg sync.WaitGroup
		const workers = 6
		const perWorker = 150
		for w := 0; w < workers; w++ {
			wg.Add(1)
			go func(worker int) {
				defer wg.Done()
				for i := 0; i < perWorker; i++ {
					m.AddCounter("hookflow_concurrent_cap_total", "Concurrent cap test.", 1,
						Label{Name: "k", Value: fmt.Sprintf("%d-%d", worker, i)})
					if i%30 == 0 {
						_ = m.render()
					}
				}
			}(w)
		}
		wg.Wait()

		wantDropped := int64(workers*perWorker - maxSeriesPerMetric)
		if got := m.Get(metricSeriesDroppedTotal); got != wantDropped {
			t.Fatalf("concurrent dropped total = %d, want %d", got, wantDropped)
		}
		rendered := m.render()
		wantLine := fmt.Sprintf("hookflow_metrics_series_dropped_total %d", wantDropped)
		if !strings.Contains(rendered, wantLine) {
			t.Fatalf("rendered missing %q:\n%s", wantLine, rendered)
		}
	})

	t.Run("deduplicates scalar and collector collisions deterministically", func(t *testing.T) {
		m := New()
		m.Set("hookflow_db_pool_acquired_conns", 99)
		m.SetGauge("hookflow_collision_gauge", "Collision gauge.", 1, Label{Name: "slot", Value: "a"})

		// First collector overrides scalar and labeled family.
		m.RegisterCollector(func() []Sample {
			return []Sample{
				{Name: "hookflow_db_pool_acquired_conns", Kind: TypeGauge, Help: "Acquired.", Value: 4},
				{Name: "hookflow_collision_gauge", Kind: TypeGauge, Help: "Collision gauge.", Labels: []Label{{Name: "slot", Value: "a"}}, Value: 2},
			}
		})
		// Second collector overrides first collector (last registered collector wins).
		m.RegisterCollector(func() []Sample {
			return []Sample{
				{Name: "hookflow_db_pool_acquired_conns", Kind: TypeGauge, Help: "Acquired.", Value: 7},
			}
		})

		rendered := m.render()
		countSamples := func(prefix string) int {
			n := 0
			for _, line := range strings.Split(rendered, "\n") {
				if strings.HasPrefix(line, "#") {
					continue
				}
				if strings.HasPrefix(line, prefix) {
					n++
				}
			}
			return n
		}
		if n := countSamples("hookflow_db_pool_acquired_conns "); n != 1 {
			t.Fatalf("expected 1 sample for hookflow_db_pool_acquired_conns, got %d:\n%s", n, rendered)
		}
		if !strings.Contains(rendered, "hookflow_db_pool_acquired_conns 7\n") {
			t.Fatalf("expected last collector value 7 to win:\n%s", rendered)
		}
		if n := countSamples(`hookflow_collision_gauge{slot="a"}`); n != 1 {
			t.Fatalf("expected 1 sample for hookflow_collision_gauge{slot=\"a\"}, got %d:\n%s", n, rendered)
		}
		if !strings.Contains(rendered, `hookflow_collision_gauge{slot="a"} 2`) {
			t.Fatalf("expected collector value 2 to override static gauge:\n%s", rendered)
		}
		// Overwrites must NOT be counted as cardinality drops.
		if got := m.Get(metricSeriesDroppedTotal); got != 0 {
			t.Fatalf("collision overwrites incremented dropped counter to %d, want 0", got)
		}
	})
}
