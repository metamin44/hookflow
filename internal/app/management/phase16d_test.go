package management

import (
	"bytes"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/metamin44/hookflow/internal/app/accesskeys"
	"github.com/metamin44/hookflow/internal/modules/apikey"
	"github.com/metamin44/hookflow/internal/platform/observability"
)

func TestEndpointTestHTTPValidationRateLimitAndMetrics(t *testing.T) {
	const (
		orgID      = "019a0000-0000-7000-8000-000000000101"
		foreignOrg = "019a0000-0000-7000-8000-000000000199"
		endpointID = "019a0000-0000-7000-8000-000000000102"
	)
	readToken, readRec := makeAuthRecord(t, "019a0000-0000-7000-8000-000000000111", orgID, "reader", []string{apikey.ScopeEndpointsRead})
	writeToken, writeRec := makeAuthRecord(t, "019a0000-0000-7000-8000-000000000112", orgID, "writer", []string{apikey.ScopeEndpointsWrite})
	store := newSecKeyStore(readRec, writeRec)
	auth, err := NewAuthenticator(store, apikey.NewVerifier())
	if err != nil {
		t.Fatal(err)
	}
	auth.SetLastUsedThrottle(0, 0)

	svc, err := NewService(stubDatabase{}, stubProvider{}, 10, discardLogger(), strings.NewReader("rand"))
	if err != nil {
		t.Fatal(err)
	}
	handler, err := NewHandler(svc, auth, &stubEventAcceptor{}, discardLogger())
	if err != nil {
		t.Fatal(err)
	}
	metrics := observability.New()
	handler.SetMetrics(metrics)

	now := time.Date(2026, 12, 3, 12, 0, 0, 0, time.UTC)
	var mu sync.Mutex
	handler.SetEndpointTestRateLimitClock(func() time.Time {
		mu.Lock()
		defer mu.Unlock()
		return now
	})

	doReq := func(method, target, token, idemKey, body string) *httptest.ResponseRecorder {
		req := httptest.NewRequest(method, target, strings.NewReader(body))
		req.RemoteAddr = "198.51.100.10:1234"
		if token != "" {
			req.Header.Set("Authorization", "Bearer "+token)
		}
		if idemKey != "" {
			req.Header.Set("Idempotency-Key", idemKey)
		}
		rec := httptest.NewRecorder()
		handler.ServeHTTP(rec, req)
		return rec
	}

	target := "/v1/organizations/" + orgID + "/endpoints/" + endpointID + "/test"

	// Wrong method -> 405 Allow: POST.
	methodRec := doReq(http.MethodGet, target, writeToken, "", "")
	if methodRec.Code != http.StatusMethodNotAllowed || methodRec.Header().Get("Allow") != "POST" {
		t.Fatalf("GET test status=%d allow=%q", methodRec.Code, methodRec.Header().Get("Allow"))
	}

	// Cross-tenant -> 404.
	if code := doReq(http.MethodPost, "/v1/organizations/"+foreignOrg+"/endpoints/"+endpointID+"/test", writeToken, "k1", "").Code; code != http.StatusNotFound {
		t.Fatalf("foreign org status = %d, want 404", code)
	}

	// Scope endpoints:read is insufficient (OD-16D-5 requires endpoints:write).
	if code := doReq(http.MethodPost, target, readToken, "k1", "").Code; code != http.StatusForbidden {
		t.Fatalf("endpoints:read status = %d, want 403", code)
	}

	// Invalid endpoint UUID -> 404.
	if code := doReq(http.MethodPost, "/v1/organizations/"+orgID+"/endpoints/not-a-uuid/test", writeToken, "k1", "").Code; code != http.StatusNotFound {
		t.Fatalf("bad endpoint UUID status = %d, want 404", code)
	}

	// Missing Idempotency-Key -> 400.
	if code := doReq(http.MethodPost, target, writeToken, "", "{}").Code; code != http.StatusBadRequest {
		t.Fatalf("missing key status = %d, want 400", code)
	}

	// Non-empty / unknown-field / invalid JSON body -> 400.
	for _, body := range []string{`[]`, `{"extra":true}`, `{"a":1,"a":2}`, `{`} {
		if code := doReq(http.MethodPost, target, writeToken, "k1", body).Code; code != http.StatusBadRequest {
			t.Fatalf("invalid body %q status = %d, want 400", body, code)
		}
	}

	// Dedicated rate limiter unit test: burst 5 allowed, 6th rejected with Retry-After,
	// 1 token refills after 6 seconds (10 requests/minute).
	limiter := NewEndpointTestRateLimiter(metrics)
	limiter.SetClock(func() time.Time {
		mu.Lock()
		defer mu.Unlock()
		return now
	})
	for i := 0; i < 5; i++ {
		if ok, _ := limiter.Allow(orgID); !ok {
			t.Fatalf("burst request %d unexpectedly throttled", i)
		}
	}
	if ok, retry := limiter.Allow(orgID); ok || retry < 1 {
		t.Fatalf("6th request = (%v, %d), want throttled", ok, retry)
	}
	if ok, _ := limiter.Allow(foreignOrg); !ok {
		t.Fatal("other org was throttled")
	}
	mu.Lock()
	now = now.Add(6 * time.Second)
	mu.Unlock()
	if ok, _ := limiter.Allow(orgID); !ok {
		t.Fatal("expected 1 token refill after 6s at 10 req/min")
	}

	// Concurrent stress on EndpointTestRateLimiter under -race.
	concurrentLimiter := NewEndpointTestRateLimiter(metrics)
	var allowedCount atomic.Int32
	var wg sync.WaitGroup
	for i := 0; i < 20; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			if ok, _ := concurrentLimiter.Allow(orgID); ok {
				allowedCount.Add(1)
			}
		}()
	}
	wg.Wait()
	if allowedCount.Load() != 5 {
		t.Fatalf("concurrent burst allowed = %d, want exactly 5", allowedCount.Load())
	}

	// Check metrics pattern allowlist includes endpointTestPath.
	if _, ok := allowedRoutePatterns[endpointTestPath]; !ok {
		t.Fatalf("endpointTestPath %q missing from allowedRoutePatterns", endpointTestPath)
	}
}

func TestBulkRetryHTTPValidationAndHashDeterminism(t *testing.T) {
	const (
		orgID = "019a0000-0000-7000-8000-000000000201"
		d1    = "019a0000-0000-7000-8000-000000000211"
		d2    = "019a0000-0000-7000-8000-000000000212"
	)
	readToken, readRec := makeAuthRecord(t, "019a0000-0000-7000-8000-000000000221", orgID, "reader", []string{apikey.ScopeDeliveriesRead})
	retryToken, retryRec := makeAuthRecord(t, "019a0000-0000-7000-8000-000000000222", orgID, "retrier", []string{apikey.ScopeDeliveriesRetry})
	store := newSecKeyStore(readRec, retryRec)
	auth, err := NewAuthenticator(store, apikey.NewVerifier())
	if err != nil {
		t.Fatal(err)
	}
	auth.SetLastUsedThrottle(0, 0)

	svc, err := NewService(stubDatabase{}, stubProvider{}, 10, discardLogger(), strings.NewReader("rand"))
	if err != nil {
		t.Fatal(err)
	}
	handler, err := NewHandler(svc, auth, &stubEventAcceptor{}, discardLogger())
	if err != nil {
		t.Fatal(err)
	}

	doReq := func(method, token, idemKey, body string) *httptest.ResponseRecorder {
		req := httptest.NewRequest(method, bulkRetryPath, strings.NewReader(body))
		if token != "" {
			req.Header.Set("Authorization", "Bearer "+token)
		}
		if idemKey != "" {
			req.Header.Set("Idempotency-Key", idemKey)
		}
		rec := httptest.NewRecorder()
		handler.ServeHTTP(rec, req)
		return rec
	}

	// Verify GET /v1/deliveries/retry does not collide with GET /v1/deliveries/{delivery_id} and returns 405.
	getRec := doReq(http.MethodGet, retryToken, "", "")
	if getRec.Code != http.StatusMethodNotAllowed || getRec.Header().Get("Allow") != "POST" {
		t.Fatalf("GET bulk retry status=%d allow=%q", getRec.Code, getRec.Header().Get("Allow"))
	}

	// Scope deliveries:read is rejected (requires deliveries:retry).
	if code := doReq(http.MethodPost, readToken, "k1", `{"delivery_ids":["`+d1+`"]}`).Code; code != http.StatusForbidden {
		t.Fatalf("deliveries:read status = %d, want 403", code)
	}

	// Missing Idempotency-Key -> 400.
	if code := doReq(http.MethodPost, retryToken, "", `{"delivery_ids":["`+d1+`"]}`).Code; code != http.StatusBadRequest {
		t.Fatalf("missing key status = %d, want 400", code)
	}

	// Over-limit 101 IDs -> 400.
	manyIDs := make([]string, 101)
	for i := range manyIDs {
		manyIDs[i] = strings.Replace(d1, "0211", string([]byte{'1', byte('0' + (i/10)%10), byte('0' + i%10), '0'}), 1)
	}
	// Construct valid canonical unique 101 UUIDs cleanly:
	for i := range manyIDs {
		manyIDs[i] = "019a0000-0000-7000-8000-000000001" + strings.ReplaceAll(strings.ToLower(string([]byte{'0' + byte(i/100), '0' + byte((i/10)%10), '0' + byte(i%10)})), "", "")
	}
	overLimitBody, _ := json.Marshal(map[string]any{"delivery_ids": manyIDs})

	invalidBodies := []string{
		`{}`,
		`{"delivery_ids":null}`,
		`{"delivery_ids":[]}`,
		`{"delivery_ids":["not-a-uuid"]}`,
		`{"delivery_ids":["` + strings.ToUpper(d1) + `"]}`,
		`{"delivery_ids":["` + d1 + `","` + d1 + `"]}`,
		`{"delivery_ids":["` + d1 + `"],"extra":1}`,
		`{"delivery_ids":["` + d1 + `"],"id":"x"}`,
		string(overLimitBody),
	}
	for _, body := range invalidBodies {
		rec := doReq(http.MethodPost, retryToken, "k1", body)
		if rec.Code != http.StatusBadRequest {
			t.Fatalf("invalid body %s status = %d, want 400 (%s)", body, rec.Code, rec.Body.String())
		}
	}

	// Hash order sensitivity (preserves request ordering).
	h12 := bulkRetryRequestHash([]string{d1, d2})
	h21 := bulkRetryRequestHash([]string{d2, d1})
	if len(h12) != 32 || bytes.Equal(h12, h21) {
		t.Fatal("bulkRetryRequestHash must be 32 bytes and preserve order")
	}
	if !bytes.Equal(h12, bulkRetryRequestHash([]string{d1, d2})) {
		t.Fatal("bulkRetryRequestHash not deterministic")
	}

	if _, ok := allowedRoutePatterns[bulkRetryPath]; !ok {
		t.Fatalf("bulkRetryPath %q missing from allowedRoutePatterns", bulkRetryPath)
	}
}

func TestAPIKeysHTTPValidationMappingAndMetrics(t *testing.T) {
	const (
		orgID   = "019a0000-0000-7000-8000-000000000301"
		key1ID  = "019a0000-0000-7000-8000-000000000311"
		key2ID  = "019a0000-0000-7000-8000-000000000312"
		eventID = "019a0000-0000-7000-8000-000000000313"
	)
	readToken, readRec := makeAuthRecord(t, key1ID, orgID, "reader", []string{apikey.ScopeAPIKeysRead})
	writeToken, writeRec := makeAuthRecord(t, key2ID, orgID, "writer", []string{apikey.ScopeAPIKeysWrite})
	otherToken, otherRec := makeAuthRecord(t, "019a0000-0000-7000-8000-000000000319", orgID, "other", []string{apikey.ScopeEndpointsWrite})

	store := newSecKeyStore(readRec, writeRec, otherRec)
	auth, err := NewAuthenticator(store, apikey.NewVerifier())
	if err != nil {
		t.Fatal(err)
	}
	auth.SetLastUsedThrottle(0, 0)

	svc, err := NewService(stubDatabase{}, stubProvider{}, 10, discardLogger(), strings.NewReader("rand"))
	if err != nil {
		t.Fatal(err)
	}
	handler, err := NewHandler(svc, auth, &stubEventAcceptor{}, discardLogger())
	if err != nil {
		t.Fatal(err)
	}

	doReq := func(method, target, token, body string) *httptest.ResponseRecorder {
		req := httptest.NewRequest(method, target, strings.NewReader(body))
		req.Header.Set("Authorization", "Bearer "+token)
		rec := httptest.NewRecorder()
		handler.ServeHTTP(rec, req)
		return rec
	}

	colPath := "/v1/organizations/" + orgID + "/api-keys"
	itemPath := colPath + "/" + key2ID

	// Method not allowed.
	if rec := doReq(http.MethodDelete, colPath, writeToken, ""); rec.Code != http.StatusMethodNotAllowed {
		t.Fatalf("DELETE collection = %d, want 405", rec.Code)
	}
	if rec := doReq(http.MethodPatch, itemPath, writeToken, `{}`); rec.Code != http.StatusMethodNotAllowed {
		t.Fatalf("PATCH item = %d, want 405", rec.Code)
	}

	// Scope checks.
	if rec := doReq(http.MethodGet, colPath, otherToken, ""); rec.Code != http.StatusForbidden {
		t.Fatalf("GET with endpoints:write = %d, want 403", rec.Code)
	}
	if rec := doReq(http.MethodPost, colPath, readToken, `{"name":"x","scopes":["api_keys:read"]}`); rec.Code != http.StatusForbidden {
		t.Fatalf("POST with api_keys:read = %d, want 403", rec.Code)
	}
	if rec := doReq(http.MethodDelete, itemPath, readToken, ""); rec.Code != http.StatusForbidden {
		t.Fatalf("DELETE with api_keys:read = %d, want 403", rec.Code)
	}

	// Invalid key ID -> 404.
	if rec := doReq(http.MethodGet, colPath+"/invalid-id", readToken, ""); rec.Code != http.StatusNotFound {
		t.Fatalf("GET invalid key id = %d, want 404", rec.Code)
	}

	// Create JSON decoding rejections.
	for _, body := range []string{
		`{"name":"missing-scopes"}`,
		`{"name":"empty-scopes","scopes":[]}`,
		`{"name":"comma-scopes","scopes":["events:write,billing:read"]}`,
		`{"name":"","scopes":["api_keys:read"]}`,
		`{"name":"bad-exp","scopes":["api_keys:read"],"expires_at":"not-a-time"}`,
		`{"name":"forbidden","scopes":["api_keys:read"],"secret_hash":"x"}`,
		`{"name":"unknown","scopes":["api_keys:read"],"extra":1}`,
	} {
		if rec := doReq(http.MethodPost, colPath, writeToken, body); rec.Code != http.StatusBadRequest {
			t.Fatalf("POST invalid body %s = %d, want 400 (%s)", body, rec.Code, rec.Body.String())
		}
	}

	// List query decoding checks.
	if _, appErr := decodeAPIKeyListQuery(url.Values{"status": {"active"}, "page_size": {"25"}}); appErr != nil {
		t.Fatalf("valid query failed: %+v", appErr)
	}
	for _, badQuery := range []url.Values{
		{"status": {"expired"}},
		{"unknown": {"1"}},
		{"page_size": {"0"}},
		{"page_size": {"101"}},
	} {
		if _, appErr := decodeAPIKeyListQuery(badQuery); appErr == nil || appErr.Status != http.StatusBadRequest {
			t.Fatalf("bad query %v = %+v, want 400", badQuery, appErr)
		}
	}

	// mapAPIKeyError contract check.
	for _, tc := range []struct {
		err      error
		wantCode string
		wantHTTP int
	}{
		{accesskeys.ErrSelfRevocationForbidden, "self_revocation_forbidden", http.StatusConflict},
		{accesskeys.ErrActiveKeyCap, "active_api_key_cap", http.StatusConflict},
		{accesskeys.ErrNameConflict, "api_key_name_conflict", http.StatusConflict},
		{accesskeys.ErrScopeEscalation, "insufficient_scope", http.StatusForbidden},
		{accesskeys.ErrInvalidExpiry, "invalid_expires_at", http.StatusBadRequest},
		{accesskeys.ErrMissingScopes, "invalid_scopes", http.StatusBadRequest},
	} {
		var mapped *HTTPError
		if !errors.As(mapAPIKeyError(tc.err), &mapped) || mapped.Status != tc.wantHTTP || mapped.Code != tc.wantCode {
			t.Fatalf("mapAPIKeyError(%v) = %+v, want (%d, %s)", tc.err, mapped, tc.wantHTTP, tc.wantCode)
		}
	}

	if _, ok := allowedRoutePatterns[apiKeysPath]; !ok {
		t.Fatalf("apiKeysPath %q missing from allowedRoutePatterns", apiKeysPath)
	}
	if _, ok := allowedRoutePatterns[apiKeyPath]; !ok {
		t.Fatalf("apiKeyPath %q missing from allowedRoutePatterns", apiKeyPath)
	}
	_ = eventID
}
