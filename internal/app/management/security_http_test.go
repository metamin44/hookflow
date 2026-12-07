package management

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"net/netip"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"

	eventapp "github.com/metamin44/hookflow/internal/app/event"
	"github.com/metamin44/hookflow/internal/modules/apikey"
	platformcfg "github.com/metamin44/hookflow/internal/platform/config"
	"github.com/metamin44/hookflow/internal/platform/observability"
)

type secExecCall struct {
	sql  string
	args []any
}

type secKeyStore struct {
	mu         sync.Mutex
	records    map[string]apikey.AuthRecord
	queryCount atomic.Int32
	execCalls  []secExecCall
	execErr    error
}

func newSecKeyStore(records ...apikey.AuthRecord) *secKeyStore {
	byPrefix := make(map[string]apikey.AuthRecord, len(records))
	for _, r := range records {
		byPrefix[r.KeyPrefix] = r
	}
	return &secKeyStore{records: byPrefix}
}

func (s *secKeyStore) QueryRow(_ context.Context, _ string, args ...any) pgx.Row {
	s.queryCount.Add(1)
	if len(args) == 0 {
		return fakeRow{err: pgx.ErrNoRows}
	}
	prefix, _ := args[0].(string)
	s.mu.Lock()
	rec, ok := s.records[prefix]
	s.mu.Unlock()
	if !ok {
		return fakeRow{err: pgx.ErrNoRows}
	}
	return fakeRow{values: []any{
		rec.ID, rec.OrganizationID, rec.Name, rec.KeyPrefix,
		rec.SecretHash, rec.HashAlgorithm, rec.Scopes,
		rec.LastUsedAt, rec.ExpiresAt, rec.RevokedAt,
		rec.CreatedByUserID, rec.RevokedByUserID, rec.CreatedAt,
		rec.OrganizationStatus,
	}}
}

func (s *secKeyStore) Query(context.Context, string, ...any) (pgx.Rows, error) {
	return nil, errors.New("unexpected query on key store")
}

func (s *secKeyStore) Exec(_ context.Context, sql string, args ...any) (pgconn.CommandTag, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	copied := make([]any, len(args))
	copy(copied, args)
	s.execCalls = append(s.execCalls, secExecCall{sql: sql, args: copied})
	return pgconn.CommandTag{}, s.execErr
}

func (s *secKeyStore) snapshotExecCalls() []secExecCall {
	s.mu.Lock()
	defer s.mu.Unlock()
	out := make([]secExecCall, len(s.execCalls))
	copy(out, s.execCalls)
	return out
}

func (s *secKeyStore) setExecErr(err error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.execErr = err
}

var (
	_ apikey.Querier = (*secKeyStore)(nil)
	_ apikey.Execer  = (*secKeyStore)(nil)
)

type secEmptyRows struct {
	pgx.Rows
}

func (secEmptyRows) Close()     {}
func (secEmptyRows) Err() error { return nil }
func (secEmptyRows) Next() bool { return false }

type secEventDB struct {
	stubDatabase
	eventID   string
	eventType string
	payload   []byte
	destCount int
	now       time.Time
}

func (d secEventDB) QueryRow(context.Context, string, ...any) pgx.Row {
	return fakeRow{values: []any{
		d.eventID,
		d.eventType,
		d.now,
		d.now,
		0, 0, 0, 0, 0, 0, 0, 0,
		d.payload,
		d.destCount,
	}}
}

func (d secEventDB) Query(context.Context, string, ...any) (pgx.Rows, error) {
	return secEmptyRows{}, nil
}

type syncLogBuffer struct {
	mu  sync.Mutex
	buf bytes.Buffer
}

func (b *syncLogBuffer) Write(p []byte) (int, error) {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.buf.Write(p)
}

func (b *syncLogBuffer) raw() string {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.buf.String()
}

func (b *syncLogBuffer) entries(t *testing.T) []map[string]any {
	t.Helper()
	raw := strings.TrimSpace(b.raw())
	if raw == "" {
		return nil
	}
	lines := strings.Split(raw, "\n")
	out := make([]map[string]any, 0, len(lines))
	for _, line := range lines {
		var item map[string]any
		if err := json.Unmarshal([]byte(line), &item); err != nil {
			t.Fatalf("unmarshal log line %q: %v", line, err)
		}
		out = append(out, item)
	}
	return out
}

func makeAuthRecord(t *testing.T, id, orgID, name string, scopes []string) (string, apikey.AuthRecord) {
	t.Helper()
	token, prefix, err := apikey.Generate(nil)
	if err != nil {
		t.Fatalf("apikey.Generate: %v", err)
	}
	return token, apikey.AuthRecord{
		ID:                 id,
		OrganizationID:     orgID,
		Name:               name,
		KeyPrefix:          prefix,
		SecretHash:         hashedToken(t, token),
		HashAlgorithm:      apikey.Algorithm(),
		Scopes:             scopes,
		CreatedAt:          time.Date(2026, 11, 24, 0, 0, 0, 0, time.UTC),
		OrganizationStatus: "active",
	}
}

func TestLastUsedAtThrottleCacheLRUConcurrencyAndErrorTolerance(t *testing.T) {
	const (
		orgID  = "019a0000-0000-7000-8000-000000000101"
		keyID1 = "019a0000-0000-7000-8000-000000000201"
		keyID2 = "019a0000-0000-7000-8000-000000000202"
	)

	// 1. Default 60s throttle suppresses repeats < 60s and updates again at >= 60s.
	token1, rec1 := makeAuthRecord(t, keyID1, orgID, "k1", []string{apikey.ScopeEventsWrite})
	store := newSecKeyStore(rec1)
	auth, err := NewAuthenticator(store, apikey.NewVerifier())
	if err != nil {
		t.Fatalf("NewAuthenticator: %v", err)
	}
	if auth.lastUsed == nil || auth.lastUsed.interval != 60*time.Second || auth.lastUsed.maxEntries != 4096 {
		t.Fatalf("unexpected default throttle settings: %+v", auth.lastUsed)
	}

	var mu sync.Mutex
	now := time.Date(2026, 12, 1, 10, 0, 0, 0, time.UTC)
	auth.now = func() time.Time {
		mu.Lock()
		defer mu.Unlock()
		return now
	}
	advance := func(d time.Duration) {
		mu.Lock()
		now = now.Add(d)
		mu.Unlock()
	}

	if _, _, err := auth.Authenticate(context.Background(), "Bearer "+token1); err != nil {
		t.Fatalf("auth t=0: %v", err)
	}
	calls := store.snapshotExecCalls()
	if len(calls) != 1 {
		t.Fatalf("exec count at t=0 = %d, want 1", len(calls))
	}
	if calls[0].args[0] != orgID || calls[0].args[1] != keyID1 || calls[0].args[2] != float64(60) {
		t.Fatalf("unexpected TouchLastUsed args: %v", calls[0].args)
	}

	advance(30 * time.Second)
	if _, _, err := auth.Authenticate(context.Background(), "Bearer "+token1); err != nil {
		t.Fatalf("auth t+30s: %v", err)
	}
	advance(29 * time.Second)
	if _, _, err := auth.Authenticate(context.Background(), "Bearer "+token1); err != nil {
		t.Fatalf("auth t+59s: %v", err)
	}
	if got := len(store.snapshotExecCalls()); got != 1 {
		t.Fatalf("exec count within 60s window = %d, want 1", got)
	}

	advance(time.Second) // t+60s exact boundary
	if _, _, err := auth.Authenticate(context.Background(), "Bearer "+token1); err != nil {
		t.Fatalf("auth t+60s: %v", err)
	}
	if got := len(store.snapshotExecCalls()); got != 2 {
		t.Fatalf("exec count at t+60s = %d, want 2", got)
	}

	// 2. Positive-cache hits still record last_used_at once the throttle window elapses.
	cacheStore := newSecKeyStore(rec1)
	cachedAuth, err := NewAuthenticator(cacheStore, apikey.NewVerifier())
	if err != nil {
		t.Fatalf("NewAuthenticator(cache): %v", err)
	}
	cacheNow := time.Date(2026, 12, 1, 11, 0, 0, 0, time.UTC)
	cachedAuth.now = func() time.Time { return cacheNow }
	if err := cachedAuth.EnablePositiveCache(30 * time.Second); err != nil {
		t.Fatalf("EnablePositiveCache: %v", err)
	}
	cachedAuth.SetLastUsedThrottle(10*time.Second, 16)

	if _, _, err := cachedAuth.Authenticate(context.Background(), "Bearer "+token1); err != nil {
		t.Fatalf("cached auth initial: %v", err)
	}
	if cacheStore.queryCount.Load() != 1 || len(cacheStore.snapshotExecCalls()) != 1 {
		t.Fatalf("initial cached auth: queries=%d execs=%d, want 1, 1",
			cacheStore.queryCount.Load(), len(cacheStore.snapshotExecCalls()))
	}
	cacheNow = cacheNow.Add(15 * time.Second) // within 30s cache TTL, past 10s throttle
	if _, _, err := cachedAuth.Authenticate(context.Background(), "Bearer "+token1); err != nil {
		t.Fatalf("cached auth hit: %v", err)
	}
	if cacheStore.queryCount.Load() != 1 {
		t.Fatalf("expected positive cache hit (queries=%d), want 1", cacheStore.queryCount.Load())
	}
	if got := len(cacheStore.snapshotExecCalls()); got != 2 {
		t.Fatalf("exec count after cache-hit past throttle = %d, want 2", got)
	}

	// 3. LRU capacity and MRU promotion behavior.
	throttle := newLastUsedThrottle(60*time.Second, 3)
	t0 := time.Date(2026, 12, 1, 12, 0, 0, 0, time.UTC)
	if !throttle.allow("k1", t0) || !throttle.allow("k2", t0) || !throttle.allow("k3", t0) {
		t.Fatal("initial distinct entries should all be allowed")
	}
	// Touch k1 within window -> moves k1 to MRU; k2 becomes oldest (LRU).
	if throttle.allow("k1", t0.Add(time.Second)) {
		t.Fatal("k1 within throttle window should return false")
	}
	if !throttle.allow("k4", t0.Add(2*time.Second)) {
		t.Fatal("k4 should be allowed and evict LRU k2")
	}
	if len(throttle.entries) != 3 || throttle.lru.Len() != 3 {
		t.Fatalf("bounded LRU size = (%d, %d), want (3, 3)", len(throttle.entries), throttle.lru.Len())
	}
	if _, ok := throttle.entries["k2"]; ok {
		t.Fatal("expected k2 to be evicted as LRU")
	}
	if throttle.allow("k1", t0.Add(3*time.Second)) {
		t.Fatal("k1 was promoted to MRU and should remain throttled")
	}
	if !throttle.allow("k2", t0.Add(4*time.Second)) {
		t.Fatal("evicted k2 should be allowed again")
	}

	// 4. DB-error tolerance: failure writing last_used_at must not reject valid auth.
	store.setExecErr(errors.New("db write timeout"))
	advance(60 * time.Second)
	identity, scopes, err := auth.Authenticate(context.Background(), "Bearer "+token1)
	if err != nil {
		t.Fatalf("Authenticate failed on TouchLastUsed DB error: %v", err)
	}
	if identity.OrganizationID != orgID || identity.APIKeyID != keyID1 || !scopes.AllowsEventsWrite() {
		t.Fatalf("unexpected identity/scopes on TouchLastUsed error: %+v %+v", identity, scopes)
	}
	if got := len(store.snapshotExecCalls()); got != 3 {
		t.Fatalf("exec count after DB-error attempt = %d, want 3", got)
	}

	// 5. Concurrent access & bounded LRU stress under -race.
	token2, rec2 := makeAuthRecord(t, keyID2, orgID, "k2", []string{apikey.ScopeEventsWrite})
	raceStore := newSecKeyStore(rec1, rec2)
	raceAuth, err := NewAuthenticator(raceStore, apikey.NewVerifier())
	if err != nil {
		t.Fatalf("NewAuthenticator(race): %v", err)
	}
	if err := raceAuth.EnablePositiveCache(30 * time.Second); err != nil {
		t.Fatalf("EnablePositiveCache(race): %v", err)
	}
	raceAuth.SetLastUsedThrottle(5*time.Millisecond, 16)

	var wg sync.WaitGroup
	for g := 0; g < 8; g++ {
		wg.Add(1)
		go func(worker int) {
			defer wg.Done()
			tokens := []string{token1, token2}
			for i := 0; i < 40; i++ {
				tok := tokens[(worker+i)%len(tokens)]
				if _, _, err := raceAuth.Authenticate(context.Background(), "Bearer "+tok); err != nil {
					t.Errorf("concurrent Authenticate error: %v", err)
					return
				}
				// Drive high-cardinality LRU eviction concurrently as well.
				raceAuth.lastUsed.allow(fmt.Sprintf("synthetic-key-%d-%d", worker, i%24), time.Now())
			}
		}(g)
	}
	wg.Wait()
	raceAuth.lastUsed.mu.Lock()
	gotEntries, gotList := len(raceAuth.lastUsed.entries), raceAuth.lastUsed.lru.Len()
	raceAuth.lastUsed.mu.Unlock()
	if gotEntries > 16 || gotList != gotEntries {
		t.Fatalf("bounded LRU invariant violated: entries=%d list=%d max=16", gotEntries, gotList)
	}
}

func TestRequestMetaAndClientIPResolution(t *testing.T) {
	const (
		orgID = "019a0000-0000-7000-8000-000000000301"
		keyID = "019a0000-0000-7000-8000-000000000302"
	)
	token, rec := makeAuthRecord(t, keyID, orgID, "ingest", []string{apikey.ScopeEventsWrite})
	store := newSecKeyStore(rec)
	auth, err := NewAuthenticator(store, apikey.NewVerifier())
	if err != nil {
		t.Fatalf("NewAuthenticator: %v", err)
	}
	auth.SetLastUsedThrottle(0, 0)
	svc, err := NewService(stubDatabase{}, stubProvider{}, 10, discardLogger(), strings.NewReader("rand"))
	if err != nil {
		t.Fatalf("NewService: %v", err)
	}
	acceptor := &stubAcceptor{
		result: eventapp.Result{
			EventID:          "019a0000-0000-7000-8000-000000000399",
			DestinationCount: 1,
			ReceivedAt:       time.Date(2026, 12, 1, 12, 0, 0, 0, time.UTC),
		},
	}
	handler, err := NewHandler(svc, auth, acceptor, discardLogger())
	if err != nil {
		t.Fatalf("NewHandler: %v", err)
	}
	handler.SetTrustedProxyCIDRs([]netip.Prefix{
		netip.MustParsePrefix("10.0.0.0/8"),
		netip.MustParsePrefix("fd00::/8"),
	})

	cases := []struct {
		name       string
		remoteAddr string
		xffLines   []string
		wantIP     string
		wantOK     bool
	}{
		{
			name:       "direct ipv4",
			remoteAddr: "198.51.100.12:41234",
			wantIP:     "198.51.100.12",
			wantOK:     true,
		},
		{
			name:       "direct ipv6",
			remoteAddr: "[2001:db8::42]:443",
			wantIP:     "2001:db8::42",
			wantOK:     true,
		},
		{
			name:       "direct ipv4-mapped ipv6 unmapped",
			remoteAddr: "[::ffff:198.51.100.8]:443",
			wantIP:     "198.51.100.8",
			wantOK:     true,
		},
		{
			name:       "untrusted peer spoofing multi-line xff",
			remoteAddr: "198.51.100.7:5000",
			xffLines:   []string{"1.2.3.4", "203.0.113.55"},
			wantIP:     "198.51.100.7",
			wantOK:     true,
		},
		{
			name:       "trusted proxy single header chain",
			remoteAddr: "10.1.2.3:8080",
			xffLines:   []string{"1.1.1.1, 203.0.113.55, 10.9.9.9"},
			wantIP:     "203.0.113.55",
			wantOK:     true,
		},
		{
			name:       "trusted proxy multi-line xff resists spoofed first line",
			remoteAddr: "10.1.2.3:8080",
			xffLines:   []string{"1.2.3.4", "203.0.113.88, 10.0.0.5"},
			wantIP:     "203.0.113.88",
			wantOK:     true,
		},
		{
			name:       "trusted ipv6 proxy chain",
			remoteAddr: "[fd00::10]:8443",
			xffLines:   []string{"203.0.113.99, fd00::20"},
			wantIP:     "203.0.113.99",
			wantOK:     true,
		},
		{
			name:       "trusted proxy all entries trusted falls back to remote",
			remoteAddr: "10.1.2.3:8080",
			xffLines:   []string{"10.0.0.1", "10.0.0.2"},
			wantIP:     "10.1.2.3",
			wantOK:     true,
		},
		{
			name:       "trusted proxy blank xff lines fall back to remote",
			remoteAddr: "10.1.2.3:8080",
			xffLines:   []string{"   ", "\t"},
			wantIP:     "10.1.2.3",
			wantOK:     true,
		},
		{
			name:       "trusted proxy trailing blank entry fails closed to remote",
			remoteAddr: "10.1.2.3:8080",
			xffLines:   []string{"1.2.3.4", "203.0.113.88, "},
			wantIP:     "10.1.2.3",
			wantOK:     true,
		},
		{
			name:       "trusted proxy malformed trailing entry fails closed to remote",
			remoteAddr: "10.1.2.3:8080",
			xffLines:   []string{"203.0.113.88, not-an-ip"},
			wantIP:     "10.1.2.3",
			wantOK:     true,
		},
		{
			name:       "zoned ipv6 remote addr rejected",
			remoteAddr: "[fe80::1%eth0]:12345",
			wantIP:     "",
			wantOK:     false,
		},
		{
			name:       "zoned ipv6 inside xff fails closed to zone-free remote",
			remoteAddr: "10.1.2.3:8080",
			xffLines:   []string{"1.2.3.4, fe80::1%eth0"},
			wantIP:     "10.1.2.3",
			wantOK:     true,
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			req := httptest.NewRequest(http.MethodPost, eventsPath, strings.NewReader(`{"event_type":"order.created","payload":{"ok":true}}`))
			req.RemoteAddr = tc.remoteAddr
			for _, line := range tc.xffLines {
				req.Header.Add("X-Forwarded-For", line)
			}
			req.Header.Set("Authorization", "Bearer "+token)
			req.Header.Set("Idempotency-Key", "idem-"+tc.name)

			gotIP, gotOK := handler.clientIP(req)
			if gotOK != tc.wantOK || gotIP != tc.wantIP {
				t.Fatalf("clientIP = (%q, %t), want (%q, %t)", gotIP, gotOK, tc.wantIP, tc.wantOK)
			}
			meta := handler.requestMeta(req)
			if tc.wantOK {
				if meta.IP == nil || *meta.IP != tc.wantIP {
					t.Fatalf("requestMeta.IP = %v, want %q", meta.IP, tc.wantIP)
				}
			} else if meta.IP != nil {
				t.Fatalf("requestMeta.IP = %q, want nil", *meta.IP)
			}

			rec := httptest.NewRecorder()
			handler.ServeHTTP(rec, req)
			if rec.Code != http.StatusAccepted {
				t.Fatalf("ingest status = %d, want 202 (%s)", rec.Code, rec.Body.String())
			}
			if acceptor.input.APIKeyID != keyID || acceptor.input.SourceIP != tc.wantIP {
				t.Fatalf("AcceptEvent provenance = (apiKey=%q, sourceIP=%q), want (%q, %q)",
					acceptor.input.APIKeyID, acceptor.input.SourceIP, keyID, tc.wantIP)
			}
		})
	}
}

func TestSecurityLoggingAndSameTenantNoLeakage(t *testing.T) {
	const (
		callerOrgID  = "019a0000-0000-7000-8000-000000000401"
		foreignOrgID = "019a0000-0000-7000-8000-000000000402"
		upperOrgID   = "019A0000-0000-7000-8000-000000000401"
		writeKeyID   = "019a0000-0000-7000-8000-000000000411"
		readKeyID    = "019a0000-0000-7000-8000-000000000412"
		eventID      = "019a0000-0000-7000-8000-000000000421"
		secretPay    = "super-secret-payload-value-999"
		badToken     = "hf_live_invalid_secret_token_never_log_123456"
	)
	writeToken, writeRec := makeAuthRecord(t, writeKeyID, callerOrgID, "writer", []string{apikey.ScopeEventsWrite})
	readToken, readRec := makeAuthRecord(t, readKeyID, callerOrgID, "reader", []string{apikey.ScopeDeliveriesRead, apikey.ScopeEndpointsRead})

	store := newSecKeyStore(writeRec, readRec)
	auth, err := NewAuthenticator(store, apikey.NewVerifier())
	if err != nil {
		t.Fatalf("NewAuthenticator: %v", err)
	}
	auth.SetLastUsedThrottle(0, 0)

	evDB := secEventDB{
		eventID:   eventID,
		eventType: "invoice.paid",
		payload:   []byte(`{"secret":"` + secretPay + `"}`),
		destCount: 1,
		now:       time.Date(2026, 12, 1, 13, 0, 0, 0, time.UTC),
	}
	svc, err := NewService(evDB, stubProvider{}, 10, discardLogger(), strings.NewReader("rand"))
	if err != nil {
		t.Fatalf("NewService: %v", err)
	}

	var logBuf syncLogBuffer
	logger := slog.New(slog.NewJSONHandler(&logBuf, nil))
	handler, err := NewHandler(svc, auth, &stubAcceptor{}, logger)
	if err != nil {
		t.Fatalf("NewHandler: %v", err)
	}

	// 1. 401 auth failure log.
	req401 := httptest.NewRequest(http.MethodGet, "/v1/events", nil)
	req401.RemoteAddr = "198.51.100.30:4000"
	req401.Header.Set("Authorization", "Bearer "+badToken)
	rec401 := httptest.NewRecorder()
	handler.ServeHTTP(rec401, req401)
	if rec401.Code != http.StatusUnauthorized {
		t.Fatalf("401 status = %d", rec401.Code)
	}

	// 2. 403 forbidden (insufficient scope) log.
	req403 := httptest.NewRequest(http.MethodGet, "/v1/events/"+eventID, nil)
	req403.RemoteAddr = "198.51.100.31:4000"
	req403.Header.Set("Authorization", "Bearer "+writeToken)
	rec403 := httptest.NewRecorder()
	handler.ServeHTTP(rec403, req403)
	if rec403.Code != http.StatusForbidden {
		t.Fatalf("403 status = %d", rec403.Code)
	}

	// 3. sameTenant: canonical foreign UUID vs malformed path vs uppercase UUID.
	doOrgGet := func(orgSegment string) *httptest.ResponseRecorder {
		req := httptest.NewRequest(http.MethodGet, "/v1/organizations/"+orgSegment+"/endpoints", nil)
		req.RemoteAddr = "198.51.100.32:4000"
		req.Header.Set("Authorization", "Bearer "+readToken)
		rec := httptest.NewRecorder()
		handler.ServeHTTP(rec, req)
		return rec
	}
	recForeign := doOrgGet(foreignOrgID)
	recMalformed := doOrgGet("not-a-uuid")
	recUpper := doOrgGet(upperOrgID)

	for label, rec := range map[string]*httptest.ResponseRecorder{
		"foreign UUID":   recForeign,
		"malformed path": recMalformed,
		"uppercase UUID": recUpper,
	} {
		if rec.Code != http.StatusNotFound {
			t.Fatalf("%s status = %d, want 404", label, rec.Code)
		}
	}
	if recForeign.Body.String() != recMalformed.Body.String() || recForeign.Body.String() != recUpper.Body.String() {
		t.Fatalf("404 bodies differ between foreign/malformed/uppercase:\nforeign=%s\nmalformed=%s\nupper=%s",
			recForeign.Body.String(), recMalformed.Body.String(), recUpper.Body.String())
	}

	// 4. Successful payload read log.
	reqRead := httptest.NewRequest(http.MethodGet, "/v1/events/"+eventID, nil)
	reqRead.RemoteAddr = "198.51.100.33:4000"
	reqRead.Header.Set("Authorization", "Bearer "+readToken)
	recRead := httptest.NewRecorder()
	handler.ServeHTTP(recRead, reqRead)
	if recRead.Code != http.StatusOK || !strings.Contains(recRead.Body.String(), secretPay) {
		t.Fatalf("payload read = %d %s", recRead.Code, recRead.Body.String())
	}

	// Inspect structured logs: exact event types + zero credential/payload/target-org leakage.
	entries := logBuf.entries(t)
	counts := map[string]int{}
	for _, entry := range entries {
		ev, _ := entry["event"].(string)
		counts[ev]++
		switch ev {
		case "security.auth_failed":
			if entry["status"] != float64(401) || entry["client_ip"] != "198.51.100.30" || entry["request_id"] == "" {
				t.Fatalf("unexpected auth_failed log entry: %v", entry)
			}
		case "security.forbidden":
			if entry["status"] != float64(403) || entry["code"] != "insufficient_scope" ||
				entry["organization_id"] != callerOrgID || entry["api_key_id"] != writeKeyID {
				t.Fatalf("unexpected forbidden log entry: %v", entry)
			}
		case "security.cross_tenant_probe":
			if entry["status"] != float64(404) || entry["code"] != "not_found" ||
				entry["organization_id"] != callerOrgID || entry["api_key_id"] != readKeyID ||
				entry["route"] != "GET "+endpointsPath {
				t.Fatalf("unexpected cross_tenant_probe log entry: %v", entry)
			}
		case "security.payload_read":
			if entry["status"] != float64(200) || entry["event_id"] != eventID ||
				entry["organization_id"] != callerOrgID || entry["api_key_id"] != readKeyID {
				t.Fatalf("unexpected payload_read log entry: %v", entry)
			}
		default:
			t.Fatalf("unexpected security log event: %v", entry)
		}
	}
	if counts["security.auth_failed"] != 1 || counts["security.forbidden"] != 1 ||
		counts["security.cross_tenant_probe"] != 1 || counts["security.payload_read"] != 1 {
		t.Fatalf("unexpected security log event counts: %v (want 1 each; malformed/uppercase 404s must not alert)", counts)
	}

	allLogs := logBuf.raw()
	for _, sensitive := range []string{badToken, writeToken, readToken, secretPay, foreignOrgID} {
		if strings.Contains(allLogs, sensitive) {
			t.Fatalf("sensitive value %q leaked into logs: %s", sensitive, allLogs)
		}
	}
}

func TestUniversalV1SecurityHeadersAcrossStatuses(t *testing.T) {
	const (
		orgID      = "019a0000-0000-7000-8000-000000000501"
		foreignOrg = "019a0000-0000-7000-8000-000000000502"
		writeKeyID = "019a0000-0000-7000-8000-000000000511"
		readKeyID  = "019a0000-0000-7000-8000-000000000512"
		eventID    = "019a0000-0000-7000-8000-000000000521"
	)
	writeToken, writeRec := makeAuthRecord(t, writeKeyID, orgID, "writer", []string{apikey.ScopeEventsWrite})
	readToken, readRec := makeAuthRecord(t, readKeyID, orgID, "reader", []string{apikey.ScopeDeliveriesRead})
	store := newSecKeyStore(writeRec, readRec)
	auth, err := NewAuthenticator(store, apikey.NewVerifier())
	if err != nil {
		t.Fatalf("NewAuthenticator: %v", err)
	}
	auth.SetLastUsedThrottle(0, 0)

	now := time.Date(2026, 12, 1, 14, 0, 0, 0, time.UTC)
	svc, err := NewService(secEventDB{
		eventID:   eventID,
		eventType: "order.created",
		payload:   []byte(`{"ok":true}`),
		destCount: 1,
		now:       now,
	}, stubProvider{}, 10, discardLogger(), strings.NewReader("rand"))
	if err != nil {
		t.Fatalf("NewService: %v", err)
	}

	acceptor := &stubAcceptor{
		result: eventapp.Result{
			EventID:          eventID,
			DestinationCount: 1,
			ReceivedAt:       now,
		},
	}
	handler, err := NewHandler(svc, auth, acceptor, discardLogger())
	if err != nil {
		t.Fatalf("NewHandler: %v", err)
	}
	limiter := NewRateLimiter(platformcfg.APIRateLimit{
		Enabled:            true,
		PreAuthRPS:         1,
		PreAuthBurst:       1,
		IngestOrgRPS:       100,
		IngestOrgBurst:     100,
		ManagementOrgRPS:   100,
		ManagementOrgBurst: 100,
		MaxEntries:         64,
	}, observability.New())
	limiter.now = func() time.Time { return now }

	// Pre-consume burst for 198.51.100.77 so the 429 test request exceeds pre-auth IP burst.
	handler.SetRateLimiter(limiter)
	warmReq := httptest.NewRequest(http.MethodGet, "/v1/events", nil)
	warmReq.RemoteAddr = "198.51.100.77:5555"
	handler.ServeHTTP(httptest.NewRecorder(), warmReq)
	handler.SetRateLimiter(nil)

	cases := []struct {
		name       string
		method     string
		target     string
		token      string
		remoteAddr string
		body       string
		idemKey    string
		acceptErr  error
		wantStatus int
		checkBody  func(*testing.T, *httptest.ResponseRecorder)
	}{
		{
			name:       "200 payload read",
			method:     http.MethodGet,
			target:     "/v1/events/" + eventID,
			token:      readToken,
			remoteAddr: "198.51.100.10:1111",
			wantStatus: http.StatusOK,
		},
		{
			name:       "202 event accept",
			method:     http.MethodPost,
			target:     eventsPath,
			token:      writeToken,
			remoteAddr: "198.51.100.11:1111",
			body:       `{"event_type":"order.created","payload":{"id":1}}`,
			idemKey:    "k-202",
			wantStatus: http.StatusAccepted,
		},
		{
			name:       "401 unauthorized",
			method:     http.MethodGet,
			target:     eventsPath,
			remoteAddr: "198.51.100.12:1111",
			wantStatus: http.StatusUnauthorized,
		},
		{
			name:       "403 forbidden scope",
			method:     http.MethodGet,
			target:     "/v1/events/" + eventID,
			token:      writeToken,
			remoteAddr: "198.51.100.13:1111",
			wantStatus: http.StatusForbidden,
		},
		{
			name:       "404 unknown route",
			method:     http.MethodGet,
			target:     "/v1/does-not-exist",
			remoteAddr: "198.51.100.14:1111",
			wantStatus: http.StatusNotFound,
		},
		{
			name:       "404 cross-tenant probe",
			method:     http.MethodGet,
			target:     "/v1/organizations/" + foreignOrg + "/endpoints",
			token:      readToken,
			remoteAddr: "198.51.100.15:1111",
			wantStatus: http.StatusNotFound,
		},
		{
			name:       "405 method not allowed",
			method:     http.MethodDelete,
			target:     eventsPath,
			remoteAddr: "198.51.100.16:1111",
			wantStatus: http.StatusMethodNotAllowed,
		},
		{
			name:       "429 pre-auth rate limited",
			method:     http.MethodGet,
			target:     eventsPath,
			remoteAddr: "198.51.100.77:5555",
			wantStatus: http.StatusTooManyRequests,
			checkBody: func(t *testing.T, rec *httptest.ResponseRecorder) {
				if rec.Header().Get("Retry-After") == "" {
					t.Fatal("missing Retry-After on 429 response")
				}
			},
		},
		{
			name:       "500 internal error hides internal detail",
			method:     http.MethodPost,
			target:     eventsPath,
			token:      writeToken,
			remoteAddr: "198.51.100.18:1111",
			body:       `{"event_type":"order.created","payload":{"id":2}}`,
			idemKey:    "k-500",
			acceptErr:  errors.New("secret internal db boom"),
			wantStatus: http.StatusInternalServerError,
			checkBody: func(t *testing.T, rec *httptest.ResponseRecorder) {
				if strings.Contains(rec.Body.String(), "secret internal db boom") {
					t.Fatalf("500 response leaked internal error: %s", rec.Body.String())
				}
			},
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			if tc.wantStatus == http.StatusTooManyRequests {
				handler.SetRateLimiter(limiter)
				defer handler.SetRateLimiter(nil)
			}
			acceptor.err = tc.acceptErr
			var bodyReader *strings.Reader
			if tc.body != "" {
				bodyReader = strings.NewReader(tc.body)
			} else {
				bodyReader = strings.NewReader("")
			}
			req := httptest.NewRequest(tc.method, tc.target, bodyReader)
			req.RemoteAddr = tc.remoteAddr
			if tc.token != "" {
				req.Header.Set("Authorization", "Bearer "+tc.token)
			}
			if tc.idemKey != "" {
				req.Header.Set("Idempotency-Key", tc.idemKey)
			}
			rec := httptest.NewRecorder()
			handler.ServeHTTP(rec, req)

			if rec.Code != tc.wantStatus {
				t.Fatalf("status = %d, want %d (%s)", rec.Code, tc.wantStatus, rec.Body.String())
			}
			if got := rec.Header().Get("X-Content-Type-Options"); got != "nosniff" {
				t.Fatalf("X-Content-Type-Options = %q, want nosniff", got)
			}
			if got := rec.Header().Get("Cache-Control"); got != "no-store" {
				t.Fatalf("Cache-Control = %q, want no-store", got)
			}
			if got := rec.Header().Get(RequestIDHeader); !ValidRequestID(got) {
				t.Fatalf("%s = %q, want valid request id", RequestIDHeader, got)
			}
			if tc.checkBody != nil {
				tc.checkBody(t, rec)
			}
		})
	}
}

func TestRequestIDValidationGenerationPropagationAndLogInjectionDefense(t *testing.T) {
	svc, err := NewService(stubDatabase{}, stubProvider{}, 10, discardLogger(), strings.NewReader("rand"))
	if err != nil {
		t.Fatalf("NewService: %v", err)
	}
	auth, err := NewAuthenticator(newSecKeyStore(), apikey.NewVerifier())
	if err != nil {
		t.Fatalf("NewAuthenticator: %v", err)
	}
	var logBuf syncLogBuffer
	logger := slog.New(slog.NewJSONHandler(&logBuf, nil))
	handler, err := NewHandler(svc, auth, &stubAcceptor{}, logger)
	if err != nil {
		t.Fatalf("NewHandler: %v", err)
	}

	assertGeneratedAndClean := func(t *testing.T, name string, values []string) {
		t.Helper()
		t.Run(name, func(t *testing.T) {
			before := len(logBuf.raw())
			req := httptest.NewRequest(http.MethodGet, eventsPath, nil)
			req.RemoteAddr = "198.51.100.50:9000"
			for _, v := range values {
				req.Header.Add(RequestIDHeader, v)
			}
			rec := httptest.NewRecorder()
			handler.ServeHTTP(rec, req)

			gotID := rec.Header().Get(RequestIDHeader)
			if !ValidRequestID(gotID) || len(gotID) != 36 {
				t.Fatalf("response %s = %q, want 36-char generated UUIDv7", RequestIDHeader, gotID)
			}
			delta := logBuf.raw()[before:]
			var entry map[string]any
			if err := json.Unmarshal([]byte(strings.TrimSpace(delta)), &entry); err != nil {
				t.Fatalf("expected single clean JSON log line, got %q (%v)", delta, err)
			}
			if entry["request_id"] != gotID {
				t.Fatalf("logged request_id = %v, want %q", entry["request_id"], gotID)
			}
			for _, bad := range values {
				if bad != "" && strings.Contains(delta, bad) {
					t.Fatalf("rejected header input %q appeared in log output: %s", bad, delta)
				}
			}
		})
	}

	// 1. Valid request ID is echoed and propagated verbatim into logs.
	t.Run("valid id echoed and logged", func(t *testing.T) {
		const valid = "req-123_abc.def:42"
		before := len(logBuf.raw())
		req := httptest.NewRequest(http.MethodGet, eventsPath, nil)
		req.RemoteAddr = "198.51.100.50:9000"
		req.Header.Set(RequestIDHeader, valid)
		rec := httptest.NewRecorder()
		handler.ServeHTTP(rec, req)

		if got := rec.Header().Get(RequestIDHeader); got != valid {
			t.Fatalf("response %s = %q, want %q", RequestIDHeader, got, valid)
		}
		var entry map[string]any
		if err := json.Unmarshal([]byte(strings.TrimSpace(logBuf.raw()[before:])), &entry); err != nil {
			t.Fatalf("unmarshal log: %v", err)
		}
		if entry["request_id"] != valid {
			t.Fatalf("logged request_id = %v, want %q", entry["request_id"], valid)
		}
	})

	// 2. Missing, malformed, injection, oversized, empty, and multi-header cases.
	assertGeneratedAndClean(t, "missing header generates UUIDv7", nil)
	assertGeneratedAndClean(t, "empty header rejected", []string{""})
	assertGeneratedAndClean(t, "crlf injection rejected", []string{"abc\r\nX-Injected: yes"})
	assertGeneratedAndClean(t, "newline json log forgery rejected", []string{"abc\n{\"event\":\"forged\"}"})
	assertGeneratedAndClean(t, "spaces and quotes rejected", []string{`bad id "quote"`})
	assertGeneratedAndClean(t, "oversized 129 bytes rejected", []string{strings.Repeat("a", 129)})
	assertGeneratedAndClean(t, "multiple headers rejected", []string{"req-one", "req-two"})
}
