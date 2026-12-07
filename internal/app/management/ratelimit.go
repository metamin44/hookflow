package management

import (
	"container/list"
	"math"
	"net"
	"net/http"
	"net/netip"
	"strings"
	"sync"
	"time"

	"github.com/metamin44/hookflow/internal/platform/config"
	"github.com/metamin44/hookflow/internal/platform/observability"
)

// RateLimiter enforces bounded, in-process, per-replica token-bucket rate
// limits for pre-authentication (client IP + Bearer token prefix, executed
// before Argon2id/DummyVerify) and post-authentication per-organization traffic.
//
// Limits are per API replica (not globally exact across multiple replicas).
// Each bucket table is strictly bounded by MaxEntries using LRU eviction to
// resist high-cardinality / random-IP memory exhaustion attacks.
type RateLimiter struct {
	cfg     config.APIRateLimit
	metrics *observability.Metrics
	now     func() time.Time

	preAuthIP     *boundedBuckets
	preAuthPrefix *boundedBuckets
	orgIngest     *boundedBuckets
	orgManagement *boundedBuckets
}

// NewRateLimiter constructs a bounded per-replica rate limiter.
func NewRateLimiter(cfg config.APIRateLimit, metrics *observability.Metrics) *RateLimiter {
	maxEntries := cfg.MaxEntries
	if maxEntries <= 0 {
		maxEntries = 10000
	}
	return &RateLimiter{
		cfg:           cfg,
		metrics:       metrics,
		now:           time.Now,
		preAuthIP:     newBoundedBuckets(float64(max(1, cfg.PreAuthRPS)), float64(max(1, cfg.PreAuthBurst)), maxEntries),
		preAuthPrefix: newBoundedBuckets(float64(max(1, cfg.PreAuthRPS)), float64(max(1, cfg.PreAuthBurst)), maxEntries),
		orgIngest:     newBoundedBuckets(float64(max(1, cfg.IngestOrgRPS)), float64(max(1, cfg.IngestOrgBurst)), maxEntries),
		orgManagement: newBoundedBuckets(float64(max(1, cfg.ManagementOrgRPS)), float64(max(1, cfg.ManagementOrgBurst)), maxEntries),
	}
}

// AllowPreAuth checks per-IP and per-token-prefix pre-authentication budgets
// BEFORE expensive Argon2id verification or DummyVerify runs.
func (l *RateLimiter) AllowPreAuth(r *http.Request) (allowed bool, retryAfterSec int) {
	if l == nil || !l.cfg.Enabled {
		return true, 0
	}
	now := l.now()
	ip := extractClientIP(r, l.cfg.TrustedProxyCIDRs)
	if ok, retry := l.preAuthIP.allow(ip, now); !ok {
		l.metrics.Add("hookflow_api_rate_limited_preauth_total", 1)
		return false, retry
	}
	if prefix := bearerPrefixBucketKey(r.Header.Get("Authorization")); prefix != "" {
		if ok, retry := l.preAuthPrefix.allow(prefix, now); !ok {
			l.metrics.Add("hookflow_api_rate_limited_preauth_total", 1)
			return false, retry
		}
	}
	return true, 0
}

const (
	endpointTestPerMinute    = 10.0
	endpointTestRPS          = endpointTestPerMinute / 60.0
	endpointTestBurst        = 5.0
	defaultMaxEndpointTestID = 10000
)

// EndpointTestRateLimiter enforces the dedicated OD-16D-1 per-organization
// endpoint test/ping limit (10 requests/minute, burst 5).
type EndpointTestRateLimiter struct {
	metrics *observability.Metrics
	now     func() time.Time
	buckets *boundedBuckets
}

// NewEndpointTestRateLimiter builds a bounded per-replica limiter set to
// 10 requests/minute with burst 5.
func NewEndpointTestRateLimiter(metrics *observability.Metrics) *EndpointTestRateLimiter {
	return &EndpointTestRateLimiter{
		metrics: metrics,
		now:     time.Now,
		buckets: newBoundedBuckets(endpointTestRPS, endpointTestBurst, defaultMaxEndpointTestID),
	}
}

// Allow checks and consumes one token from the organization's endpoint-test bucket.
func (l *EndpointTestRateLimiter) Allow(organizationID string) (bool, int) {
	if l == nil || organizationID == "" {
		return true, 0
	}
	ok, retry := l.buckets.allow(organizationID, l.now())
	if !ok && l.metrics != nil {
		l.metrics.Add("hookflow_api_rate_limited_org_total", 1)
	}
	return ok, retry
}

// SetClock overrides the clock used for token refill (intended for tests).
func (l *EndpointTestRateLimiter) SetClock(now func() time.Time) {
	if l != nil && now != nil {
		l.now = now
	}
}

const (
	loginIPPerMinute    = 20.0
	loginIPRPS          = loginIPPerMinute / 60.0
	loginIPBurst        = 10.0
	loginEmailPerMinute = 10.0
	loginEmailRPS       = loginEmailPerMinute / 60.0
	loginEmailBurst     = 5.0
	defaultMaxLoginKeys = 10000
)

// LoginRateLimiter enforces bounded, per-replica per-IP and per-email login
// attempt budgets before Argon2id verification or dummy verification runs.
type LoginRateLimiter struct {
	metrics   *observability.Metrics
	now       func() time.Time
	ipBuckets *boundedBuckets
	emailBkts *boundedBuckets
}

// NewLoginRateLimiter constructs a bounded login rate limiter.
func NewLoginRateLimiter(metrics *observability.Metrics) *LoginRateLimiter {
	return &LoginRateLimiter{
		metrics:   metrics,
		now:       time.Now,
		ipBuckets: newBoundedBuckets(loginIPRPS, loginIPBurst, defaultMaxLoginKeys),
		emailBkts: newBoundedBuckets(loginEmailRPS, loginEmailBurst, defaultMaxLoginKeys),
	}
}

// Allow checks IP and normalized-email login budgets, counting each attempt.
func (l *LoginRateLimiter) Allow(ip, normalizedEmail string) (bool, int) {
	if l == nil {
		return true, 0
	}
	now := l.now()
	if ip != "" {
		if ok, retry := l.ipBuckets.allow(ip, now); !ok {
			if l.metrics != nil {
				l.metrics.Add("hookflow_api_rate_limited_preauth_total", 1)
			}
			return false, retry
		}
	}
	if normalizedEmail != "" {
		if ok, retry := l.emailBkts.allow(normalizedEmail, now); !ok {
			if l.metrics != nil {
				l.metrics.Add("hookflow_api_rate_limited_preauth_total", 1)
			}
			return false, retry
		}
	}
	return true, 0
}

// SetClock overrides the clock used for token refill (intended for tests).
func (l *LoginRateLimiter) SetClock(now func() time.Time) {
	if l != nil && now != nil {
		l.now = now
	}
}

// AllowOrganization checks post-authentication per-organization budgets.
func (l *RateLimiter) AllowOrganization(organizationID string, isIngest bool) (allowed bool, retryAfterSec int) {
	if l == nil || !l.cfg.Enabled || organizationID == "" {
		return true, 0
	}
	now := l.now()
	bucket := l.orgManagement
	if isIngest {
		bucket = l.orgIngest
	}
	if ok, retry := bucket.allow(organizationID, now); !ok {
		l.metrics.Add("hookflow_api_rate_limited_org_total", 1)
		return false, retry
	}
	return true, 0
}

// EntryCounts returns current in-memory bucket counts (used in tests/diagnostics).
func (l *RateLimiter) EntryCounts() (preAuthIP, preAuthPrefix, orgIngest, orgMgmt int) {
	if l == nil {
		return 0, 0, 0, 0
	}
	return l.preAuthIP.len(), l.preAuthPrefix.len(), l.orgIngest.len(), l.orgManagement.len()
}

// extractClientIP returns the peer RemoteAddr IP unless trustedProxies is
// explicitly configured and the immediate peer IP belongs to a trusted proxy
// CIDR, in which case the right-most untrusted X-Forwarded-For IP is returned.
// Arbitrary X-Forwarded-For headers from untrusted peers are never trusted.
func extractClientIP(r *http.Request, trustedProxies []netip.Prefix) string {
	addr := resolveClientIPAddr(r, trustedProxies)
	if !addr.IsValid() {
		return "unknown"
	}
	return addr.String()
}

func parsePeerAddr(remoteAddr string) netip.Addr {
	host := remoteAddr
	if h, _, err := net.SplitHostPort(remoteAddr); err == nil {
		host = h
	}
	addr, err := netip.ParseAddr(strings.TrimSpace(host))
	if err != nil || addr.Zone() != "" {
		return netip.Addr{}
	}
	return addr.Unmap()
}

func isTrustedProxy(addr netip.Addr, cidrs []netip.Prefix) bool {
	for _, prefix := range cidrs {
		if prefix.Contains(addr) {
			return true
		}
	}
	return false
}

// bearerPrefixBucketKey derives a bounded non-secret prefix key (at most 16
// bytes) from a Bearer header so floods targeting one token prefix are
// throttled before DummyVerify without storing full tokens.
func bearerPrefixBucketKey(authorization string) string {
	token, ok := bearerToken(authorization)
	if !ok {
		return ""
	}
	if len(token) > 16 {
		token = token[:16]
	}
	return token
}

type bucketEntry struct {
	key        string
	tokens     float64
	lastRefill time.Time
}

type boundedBuckets struct {
	mu         sync.Mutex
	rate       float64
	burst      float64
	maxEntries int
	entries    map[string]*list.Element
	lru        *list.List
}

func newBoundedBuckets(rate, burst float64, maxEntries int) *boundedBuckets {
	return &boundedBuckets{
		rate:       rate,
		burst:      burst,
		maxEntries: maxEntries,
		entries:    make(map[string]*list.Element),
		lru:        list.New(),
	}
}

func (b *boundedBuckets) len() int {
	b.mu.Lock()
	defer b.mu.Unlock()
	return len(b.entries)
}

func (b *boundedBuckets) allow(key string, now time.Time) (bool, int) {
	b.mu.Lock()
	defer b.mu.Unlock()

	if elem, ok := b.entries[key]; ok {
		b.lru.MoveToFront(elem)
		entry := elem.Value.(*bucketEntry)
		elapsed := now.Sub(entry.lastRefill).Seconds()
		if elapsed > 0 {
			entry.tokens = math.Min(b.burst, entry.tokens+elapsed*b.rate)
			entry.lastRefill = now
		}
		if entry.tokens >= 1.0 {
			entry.tokens -= 1.0
			return true, 0
		}
		needed := (1.0 - entry.tokens) / b.rate
		retrySec := int(math.Ceil(needed))
		if retrySec < 1 {
			retrySec = 1
		}
		return false, retrySec
	}

	// Evict least-recently-used entries before inserting to maintain strict memory cap.
	for len(b.entries) >= b.maxEntries {
		oldest := b.lru.Back()
		if oldest == nil {
			break
		}
		b.lru.Remove(oldest)
		delete(b.entries, oldest.Value.(*bucketEntry).key)
	}

	entry := &bucketEntry{
		key:        key,
		tokens:     b.burst - 1.0,
		lastRefill: now,
	}
	elem := b.lru.PushFront(entry)
	b.entries[key] = elem
	return true, 0
}
