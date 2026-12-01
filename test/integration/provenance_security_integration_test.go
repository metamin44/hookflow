//go:build integration

package integration_test

import (
	"bytes"
	"context"
	"io"
	"net/http"
	"net/http/httptest"
	"net/netip"
	"testing"
	"time"

	eventapp "github.com/metamin44/hookflow/internal/app/event"
	"github.com/metamin44/hookflow/internal/app/management"
	"github.com/metamin44/hookflow/internal/modules/apikey"
)

func doEventRequestToURL(t *testing.T, client *http.Client, baseURL, token, idemKey, xff string, body []byte) mgmtReply {
	t.Helper()
	request, err := http.NewRequest(http.MethodPost, baseURL+eventsEndpoint, bytes.NewReader(body))
	if err != nil {
		t.Fatalf("build ingestion request: %v", err)
	}
	if token != "" {
		request.Header.Set("Authorization", "Bearer "+token)
	}
	request.Header.Set("Content-Type", "application/json")
	if idemKey != "" {
		request.Header.Set("Idempotency-Key", idemKey)
	}
	if xff != "" {
		request.Header.Set("X-Forwarded-For", xff)
	}
	response, err := client.Do(request)
	if err != nil {
		t.Fatalf("send ingestion request: %v", err)
	}
	defer func() { _ = response.Body.Close() }()
	data, err := io.ReadAll(response.Body)
	if err != nil {
		t.Fatalf("read ingestion response: %v", err)
	}
	return mgmtReply{status: response.StatusCode, header: response.Header, body: data}
}

func TestEventProvenanceAndReplayPreservesOrigin(t *testing.T) {
	f := newMgmtFixture(t, mgmtOptions{})

	token1, keyID1 := f.createKey("prov-origin", apikey.ScopeEventsWrite, apikey.ScopeEndpointsWrite)
	token2, keyID2 := f.createKey("prov-replay", apikey.ScopeEventsWrite)
	if keyID1 == "" || keyID2 == "" || keyID1 == keyID2 {
		t.Fatalf("expected distinct API key IDs, got %q and %q", keyID1, keyID2)
	}

	endpoint := f.createEndpoint(token1, `{"name":"prov-hook","url":"https://example.test/prov-hook"}`)
	sub := f.do(http.MethodPost, f.endpoint(endpoint.ID)+"/subscriptions", token1, `{"event_type":"provenance.test"}`)
	if sub.status != http.StatusCreated {
		t.Fatalf("create subscription = %d %s", sub.status, sub.body)
	}

	auth, err := management.NewAuthenticator(f.pool, apikey.NewVerifier())
	if err != nil {
		t.Fatalf("NewAuthenticator: %v", err)
	}
	ingester, err := eventapp.NewService(f.pool, eventapp.Options{})
	if err != nil {
		t.Fatalf("eventapp.NewService: %v", err)
	}
	handler, err := management.NewHandler(f.service, auth, ingester, mgmtLogger())
	if err != nil {
		t.Fatalf("management.NewHandler: %v", err)
	}
	handler.SetTrustedProxyCIDRs([]netip.Prefix{
		netip.MustParsePrefix("127.0.0.0/8"),
		netip.MustParsePrefix("::1/128"),
	})
	mux := http.NewServeMux()
	handler.Register(mux)
	proxyServer := httptest.NewServer(mux)
	t.Cleanup(proxyServer.Close)

	body := []byte(`{"event_type":"provenance.test","payload":{"step":1}}`)
	first := doEventRequestToURL(t, f.client, proxyServer.URL, token1, "prov-idem-1", "203.0.113.10", body)
	if first.status != http.StatusAccepted {
		t.Fatalf("first ingest = %d %s", first.status, first.body)
	}
	if got := first.header.Get("X-Content-Type-Options"); got != "nosniff" {
		t.Fatalf("X-Content-Type-Options = %q, want nosniff", got)
	}
	if got := first.header.Get("Cache-Control"); got != "no-store" {
		t.Fatalf("Cache-Control = %q, want no-store", got)
	}
	if got := first.header.Get(management.RequestIDHeader); !management.ValidRequestID(got) {
		t.Fatalf("%s = %q, want valid request id", management.RequestIDHeader, got)
	}
	accepted := decodeMgmt[ingestAPIResponse](t, first)

	var gotKeyID, gotSourceIP *string
	if err := f.pool.QueryRow(context.Background(),
		`SELECT api_key_id::text, host(source_ip) FROM events WHERE organization_id = $1::uuid AND id = $2::uuid`,
		f.orgID, accepted.EventID,
	).Scan(&gotKeyID, &gotSourceIP); err != nil {
		t.Fatalf("query stored event provenance: %v", err)
	}
	if gotKeyID == nil || *gotKeyID != keyID1 {
		t.Fatalf("stored api_key_id = %v, want %q", gotKeyID, keyID1)
	}
	if gotSourceIP == nil || *gotSourceIP != "203.0.113.10" {
		t.Fatalf("stored source_ip = %v, want 203.0.113.10", gotSourceIP)
	}

	// Idempotent replay with a different key and X-Forwarded-For must return the
	// exact same response bytes and preserve original api_key_id and source_ip.
	replay := doEventRequestToURL(t, f.client, proxyServer.URL, token2, "prov-idem-1", "198.51.100.77", body)
	if replay.status != http.StatusAccepted {
		t.Fatalf("replay ingest = %d %s", replay.status, replay.body)
	}
	if got := replay.header.Get("HookFlow-Idempotent-Replay"); got != "true" {
		t.Fatalf("HookFlow-Idempotent-Replay = %q, want true", got)
	}
	if !bytes.Equal(replay.body, first.body) {
		t.Fatalf("replay body differs from original:\nfirst=%s\nreplay=%s", first.body, replay.body)
	}

	var replayKeyID, replaySourceIP *string
	if err := f.pool.QueryRow(context.Background(),
		`SELECT api_key_id::text, host(source_ip) FROM events WHERE organization_id = $1::uuid AND id = $2::uuid`,
		f.orgID, accepted.EventID,
	).Scan(&replayKeyID, &replaySourceIP); err != nil {
		t.Fatalf("re-query stored event provenance: %v", err)
	}
	if replayKeyID == nil || *replayKeyID != keyID1 {
		t.Fatalf("replay overwrote api_key_id to %v, want %q", replayKeyID, keyID1)
	}
	if replaySourceIP == nil || *replaySourceIP != "203.0.113.10" {
		t.Fatalf("replay overwrote source_ip to %v, want 203.0.113.10", replaySourceIP)
	}

	// Untrusted proxy server (f.server has no TrustedProxyCIDRs) ignores spoofed XFF.
	direct := doEventRequestToURL(t, f.client, f.server.URL, token1, "prov-idem-2", "1.2.3.4", body)
	if direct.status != http.StatusAccepted {
		t.Fatalf("direct ingest = %d %s", direct.status, direct.body)
	}
	directResp := decodeMgmt[ingestAPIResponse](t, direct)
	var directKeyID, directSourceIP *string
	if err := f.pool.QueryRow(context.Background(),
		`SELECT api_key_id::text, host(source_ip) FROM events WHERE organization_id = $1::uuid AND id = $2::uuid`,
		f.orgID, directResp.EventID,
	).Scan(&directKeyID, &directSourceIP); err != nil {
		t.Fatalf("query direct event provenance: %v", err)
	}
	if directKeyID == nil || *directKeyID != keyID1 {
		t.Fatalf("direct api_key_id = %v, want %q", directKeyID, keyID1)
	}
	if directSourceIP == nil || (*directSourceIP != "127.0.0.1" && *directSourceIP != "::1") {
		t.Fatalf("direct source_ip = %v, want loopback (spoofed 1.2.3.4 must be ignored)", directSourceIP)
	}
}

func TestAPIKeyLastUsedDBGuardAcrossIndependentAuthenticators(t *testing.T) {
	f := newMgmtFixture(t, mgmtOptions{})
	token, keyID := f.createKey("last-used-guard", apikey.ScopeEventsWrite)

	readLastUsed := func() *time.Time {
		t.Helper()
		var ts *time.Time
		if err := f.pool.QueryRow(context.Background(),
			`SELECT last_used_at FROM api_keys WHERE organization_id = $1::uuid AND id = $2::uuid`,
			f.orgID, keyID,
		).Scan(&ts); err != nil {
			t.Fatalf("query last_used_at: %v", err)
		}
		return ts
	}

	if ts := readLastUsed(); ts != nil {
		t.Fatalf("initial last_used_at = %v, want nil", *ts)
	}

	authA, err := management.NewAuthenticator(f.pool, apikey.NewVerifier())
	if err != nil {
		t.Fatalf("NewAuthenticator A: %v", err)
	}
	authB, err := management.NewAuthenticator(f.pool, apikey.NewVerifier())
	if err != nil {
		t.Fatalf("NewAuthenticator B: %v", err)
	}

	if _, _, err := authA.Authenticate(context.Background(), "Bearer "+token); err != nil {
		t.Fatalf("authA.Authenticate: %v", err)
	}
	t1 := readLastUsed()
	if t1 == nil {
		t.Fatal("last_used_at remained nil after first Authenticate")
	}

	// Independent replica (authB) has a cold in-memory throttle; PostgreSQL
	// 60-second interval guard must prevent rewriting last_used_at.
	if _, _, err := authB.Authenticate(context.Background(), "Bearer "+token); err != nil {
		t.Fatalf("authB.Authenticate: %v", err)
	}
	t2 := readLastUsed()
	if t2 == nil || !t2.Equal(*t1) {
		t.Fatalf("DB guard failed across replicas: t1=%v t2=%v", t1, t2)
	}

	// Backdate last_used_at past 60s and confirm a fresh authenticator updates it.
	var aged time.Time
	if err := f.pool.QueryRow(context.Background(),
		`UPDATE api_keys SET last_used_at = now() - interval '61 seconds'
		 WHERE organization_id = $1::uuid AND id = $2::uuid
		 RETURNING last_used_at`,
		f.orgID, keyID,
	).Scan(&aged); err != nil {
		t.Fatalf("backdate last_used_at: %v", err)
	}

	authC, err := management.NewAuthenticator(f.pool, apikey.NewVerifier())
	if err != nil {
		t.Fatalf("NewAuthenticator C: %v", err)
	}
	if _, _, err := authC.Authenticate(context.Background(), "Bearer "+token); err != nil {
		t.Fatalf("authC.Authenticate: %v", err)
	}
	t3 := readLastUsed()
	if t3 == nil || !t3.After(aged) {
		t.Fatalf("last_used_at not refreshed after 61s: aged=%v t3=%v", aged, t3)
	}
}
