package management

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"net/netip"
	"strconv"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	eventapp "github.com/metamin44/hookflow/internal/app/event"
	"github.com/metamin44/hookflow/internal/modules/apikey"
	"github.com/metamin44/hookflow/internal/platform/config"
	"github.com/metamin44/hookflow/internal/platform/observability"
)

func TestRateLimiterPreAuthBeforeDummyVerifyAndRFC9457(t *testing.T) {
	var dbLookups atomic.Int32
	keys := &countingKeyStore{onQuery: func() { dbLookups.Add(1) }}
	auth, err := NewAuthenticator(keys, apikey.NewVerifier())
	if err != nil {
		t.Fatal(err)
	}
	handler, err := NewHandler(&Service{}, auth, &stubEventAcceptor{}, nil)
	if err != nil {
		t.Fatal(err)
	}

	metrics := observability.New()
	limiter := NewRateLimiter(config.APIRateLimit{
		Enabled:            true,
		PreAuthRPS:         1,
		PreAuthBurst:       2,
		IngestOrgRPS:       10,
		IngestOrgBurst:     10,
		ManagementOrgRPS:   10,
		ManagementOrgBurst: 10,
		MaxEntries:         100,
	}, metrics)
	now := time.Date(2026, 5, 1, 12, 0, 0, 0, time.UTC)
	limiter.now = func() time.Time { return now }
	handler.SetRateLimiter(limiter)

	// Send 5 invalid-token requests from the same IP; only first 2 reach auth/DummyVerify.
	// Requests 3..5 must be rejected with 429 RFC 9457 + Retry-After BEFORE DB/DummyVerify.
	var got429 int
	for i := 0; i < 5; i++ {
		req := httptest.NewRequest(http.MethodGet, "/v1/events", nil)
		req.RemoteAddr = "198.51.100.10:55555"
		// Spoofed X-Forwarded-For from an untrusted peer MUST be ignored!
		req.Header.Set("X-Forwarded-For", fmt.Sprintf("203.0.113.%d", i+1))
		req.Header.Set("Authorization", "Bearer invalid-token-value")
		rec := httptest.NewRecorder()
		handler.ServeHTTP(rec, req)

		if i < 2 {
			if rec.Code != http.StatusUnauthorized {
				t.Fatalf("req %d status = %d, want 401", i, rec.Code)
			}
			continue
		}
		if rec.Code != http.StatusTooManyRequests {
			t.Fatalf("req %d status = %d, want 429", i, rec.Code)
		}
		got429++
		if ct := rec.Header().Get("Content-Type"); ct != "application/problem+json" {
			t.Fatalf("Content-Type = %q, want application/problem+json", ct)
		}
		retryAfter, err := strconv.Atoi(rec.Header().Get("Retry-After"))
		if err != nil || retryAfter < 1 {
			t.Fatalf("Retry-After = %q, want integer >= 1", rec.Header().Get("Retry-After"))
		}
		var p problem
		if err := json.Unmarshal(rec.Body.Bytes(), &p); err != nil {
			t.Fatalf("decode problem: %v", err)
		}
		if p.Status != http.StatusTooManyRequests || p.Code != "rate_limit_exceeded" {
			t.Fatalf("unexpected problem body: %+v", p)
		}
	}
	if got429 != 3 {
		t.Fatalf("got %d 429 responses, want 3", got429)
	}
	if lookups := dbLookups.Load(); lookups != 0 {
		t.Fatalf("malformed token triggered %d DB lookups, want 0", lookups)
	}

	// A different client IP must remain completely isolated and unaffected.
	otherReq := httptest.NewRequest(http.MethodGet, "/v1/events", nil)
	otherReq.RemoteAddr = "198.51.100.99:44444"
	otherReq.Header.Set("Authorization", "Bearer other-token")
	otherRec := httptest.NewRecorder()
	handler.ServeHTTP(otherRec, otherReq)
	if otherRec.Code != http.StatusUnauthorized {
		t.Fatalf("isolated IP status = %d, want 401 (not 429)", otherRec.Code)
	}
}

func TestRateLimiterBoundedMemoryEvictionAndConcurrency(t *testing.T) {
	const maxEntries = 32
	limiter := NewRateLimiter(config.APIRateLimit{
		Enabled:            true,
		PreAuthRPS:         5,
		PreAuthBurst:       5,
		IngestOrgRPS:       5,
		IngestOrgBurst:     5,
		ManagementOrgRPS:   5,
		ManagementOrgBurst: 5,
		MaxEntries:         maxEntries,
	}, observability.New())

	// Simulate high-cardinality random-IP flood across concurrent goroutines under -race.
	var wg sync.WaitGroup
	for g := 0; g < 8; g++ {
		wg.Add(1)
		go func(worker int) {
			defer wg.Done()
			for i := 0; i < 64; i++ {
				req := httptest.NewRequest(http.MethodPost, "/v1/events", nil)
				req.RemoteAddr = fmt.Sprintf("203.0.%d.%d:1234", worker, i)
				_, _ = limiter.AllowPreAuth(req)
				_, _ = limiter.AllowOrganization(fmt.Sprintf("org-%d-%d", worker, i), true)
			}
		}(g)
	}
	wg.Wait()

	ipCount, prefixCount, ingestCount, mgmtCount := limiter.EntryCounts()
	if ipCount > maxEntries || prefixCount > maxEntries || ingestCount > maxEntries || mgmtCount > maxEntries {
		t.Fatalf("limiter exceeded MaxEntries=%d: ip=%d prefix=%d ingest=%d mgmt=%d",
			maxEntries, ipCount, prefixCount, ingestCount, mgmtCount)
	}
}

func TestRateLimiterTrustedProxyCIDRHandling(t *testing.T) {
	trusted := []netip.Prefix{netip.MustParsePrefix("10.0.0.0/8")}

	// Untrusted peer spoofing X-Forwarded-For -> RemoteAddr used.
	reqUntrusted := httptest.NewRequest(http.MethodGet, "/v1/events", nil)
	reqUntrusted.RemoteAddr = "198.51.100.7:9999"
	reqUntrusted.Header.Set("X-Forwarded-For", "1.2.3.4")
	if got := extractClientIP(reqUntrusted, trusted); got != "198.51.100.7" {
		t.Fatalf("untrusted XFF returned %q, want RemoteAddr 198.51.100.7", got)
	}

	// Trusted proxy peer -> right-most untrusted X-Forwarded-For IP used.
	reqTrusted := httptest.NewRequest(http.MethodGet, "/v1/events", nil)
	reqTrusted.RemoteAddr = "10.1.2.3:9999"
	reqTrusted.Header.Set("X-Forwarded-For", "1.1.1.1, 203.0.113.55, 10.9.9.9")
	if got := extractClientIP(reqTrusted, trusted); got != "203.0.113.55" {
		t.Fatalf("trusted XFF returned %q, want 203.0.113.55", got)
	}

	// Empty trusted proxy list -> ALWAYS RemoteAddr.
	if got := extractClientIP(reqTrusted, nil); got != "10.1.2.3" {
		t.Fatalf("default (no trusted proxy) returned %q, want RemoteAddr 10.1.2.3", got)
	}
}

func TestPositiveAuthCacheDefaultDisabledAndOptInBounded(t *testing.T) {
	rawToken, prefix, err := apikey.Generate(nil)
	if err != nil {
		t.Fatal(err)
	}
	hash, err := apikey.Hash(rawToken)
	if err != nil {
		t.Fatal(err)
	}
	now := time.Date(2026, 5, 1, 12, 0, 0, 0, time.UTC)
	keyExp := now.Add(20 * time.Second)
	store := &fakeKeyStore{
		record: apikey.AuthRecord{
			ID:                 "019a0000-0000-7000-8000-000000000901",
			OrganizationID:     "019a0000-0000-7000-8000-000000000902",
			Name:               "cache-test",
			KeyPrefix:          prefix,
			SecretHash:         hash,
			HashAlgorithm:      apikey.Algorithm(),
			Scopes:             []string{"events:write"},
			ExpiresAt:          &keyExp,
			CreatedAt:          now.Add(-time.Hour),
			OrganizationStatus: "active",
		},
	}

	// 1. Default Authenticator has ZERO cache: every valid request hits DB + Argon2id.
	auth, err := NewAuthenticator(store, apikey.NewVerifier())
	if err != nil {
		t.Fatal(err)
	}
	auth.now = func() time.Time { return now }
	if _, _, err := auth.Authenticate(context.Background(), "Bearer "+rawToken); err != nil {
		t.Fatalf("auth 1: %v", err)
	}
	if _, _, err := auth.Authenticate(context.Background(), "Bearer "+rawToken); err != nil {
		t.Fatalf("auth 2: %v", err)
	}
	if store.calls != 2 {
		t.Fatalf("zero-cache default performed %d lookups, want 2", store.calls)
	}

	// 2. TTL > 30s must fail closed.
	if err := auth.EnablePositiveCache(31 * time.Second); err == nil {
		t.Fatal("EnablePositiveCache accepted TTL > 30s")
	}

	// 3. Opt-in 30s cache caches positive hits using HMAC digest and respects key ExpiresAt (20s).
	if err := auth.EnablePositiveCache(30 * time.Second); err != nil {
		t.Fatalf("EnablePositiveCache(30s): %v", err)
	}
	store.calls = 0
	if _, _, err := auth.Authenticate(context.Background(), "Bearer "+rawToken); err != nil {
		t.Fatalf("cached auth 1: %v", err)
	}
	if _, _, err := auth.Authenticate(context.Background(), "Bearer "+rawToken); err != nil {
		t.Fatalf("cached auth 2: %v", err)
	}
	if store.calls != 1 {
		t.Fatalf("opt-in cache performed %d lookups, want 1", store.calls)
	}
	// Advance past key ExpiresAt (20s < 30s TTL): cache entry MUST have expired and re-verify fails!
	now = now.Add(21 * time.Second)
	if _, _, err := auth.Authenticate(context.Background(), "Bearer "+rawToken); err == nil {
		t.Fatal("expired key was served from positive auth cache past key ExpiresAt")
	}
}

type countingKeyStore struct {
	onQuery func()
}

func (s *countingKeyStore) QueryRow(_ context.Context, _ string, _ ...any) pgx.Row {
	if s.onQuery != nil {
		s.onQuery()
	}
	return errRow{err: pgx.ErrNoRows}
}
func (s *countingKeyStore) Query(_ context.Context, _ string, _ ...any) (pgx.Rows, error) {
	return nil, pgx.ErrNoRows
}

type errRow struct{ err error }

func (r errRow) Scan(...any) error { return r.err }

type stubEventAcceptor struct{}

func (s *stubEventAcceptor) AcceptEvent(context.Context, eventapp.AcceptInput) (eventapp.Result, error) {
	return eventapp.Result{}, nil
}
