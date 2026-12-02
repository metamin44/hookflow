//go:build integration

package integration_test

import (
	"context"
	"encoding/base64"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/metamin44/hookflow/internal/app/accesskeys"
	eventapp "github.com/metamin44/hookflow/internal/app/event"
	"github.com/metamin44/hookflow/internal/app/management"
	"github.com/metamin44/hookflow/internal/modules/apikey"
	"github.com/metamin44/hookflow/internal/platform/config"
	"github.com/metamin44/hookflow/internal/platform/database"
	"github.com/metamin44/hookflow/internal/platform/kek"
	"github.com/metamin44/hookflow/internal/platform/secrets"
)

type apiKeyDoc struct {
	ID             string     `json:"id"`
	OrganizationID string     `json:"organization_id"`
	Name           string     `json:"name"`
	KeyPrefix      string     `json:"key_prefix"`
	HashAlgorithm  string     `json:"hash_algorithm"`
	Scopes         []string   `json:"scopes"`
	LastUsedAt     *time.Time `json:"last_used_at"`
	ExpiresAt      *time.Time `json:"expires_at"`
	RevokedAt      *time.Time `json:"revoked_at"`
	CreatedAt      time.Time  `json:"created_at"`
	APIKey         string     `json:"api_key,omitempty"`
}

func TestAPIKeysHTTPLifecycleSecurityPaginationCacheAndAuditIntegration(t *testing.T) {
	f := newMgmtFixture(t, mgmtOptions{})
	adminScopes := []string{
		apikey.ScopeAPIKeysWrite,
		apikey.ScopeEndpointsRead,
		apikey.ScopeEndpointsWrite,
		apikey.ScopeEventsWrite,
		apikey.ScopeAuditRead,
	}
	adminToken, adminKeyID := f.createKey("admin-key", adminScopes...)
	keysPath := f.orgPath() + "/api-keys"

	// 1. Create child API key with strict subset of scopes; raw token returned once & authenticates.
	futureExp := time.Now().UTC().Add(48 * time.Hour).Truncate(time.Second)
	createReply := f.do(http.MethodPost, keysPath, adminToken,
		fmt.Sprintf(`{"name":"child-endpoints","scopes":["endpoints:read"],"expires_at":%q}`, futureExp.Format(time.RFC3339)),
		"User-Agent", "hookflow-test-agent/1.0")
	wantStatus(t, createReply, http.StatusCreated, "create api key")
	if createReply.header.Get("Cache-Control") != "no-store" {
		t.Fatalf("Cache-Control = %q, want no-store", createReply.header.Get("Cache-Control"))
	}
	created := decodeMgmt[apiKeyDoc](t, createReply)
	if created.APIKey == "" || createReply.header.Get("Location") != keysPath+"/"+created.ID {
		t.Fatalf("unexpected create response: doc=%+v loc=%q", created, createReply.header.Get("Location"))
	}
	wantStatus(t, f.do(http.MethodGet, f.endpoints(), created.APIKey, ""), http.StatusOK, "child key authenticates")

	// Verify DB left created_by_user_id NULL and audit attributed ActorAPIKey + IP/UA without leaking secret.
	var createdByUser *string
	if err := f.pool.QueryRow(context.Background(),
		`SELECT created_by_user_id::text FROM api_keys WHERE id = $1::uuid`, created.ID).Scan(&createdByUser); err != nil || createdByUser != nil {
		t.Fatalf("created_by_user_id = %v err=%v, want NULL", createdByUser, err)
	}
	var actorType, actorID string
	var ua *string
	var metaText string
	if err := f.pool.QueryRow(context.Background(),
		`SELECT actor_type, actor_id::text, user_agent, metadata::text FROM audit_logs
		 WHERE organization_id = $1::uuid AND action = 'apikey.created' AND target_id = $2::uuid`,
		f.orgID, created.ID).Scan(&actorType, &actorID, &ua, &metaText); err != nil {
		t.Fatalf("read audit row: %v", err)
	}
	if actorType != "api_key" || actorID != adminKeyID || ua == nil || *ua != "hookflow-test-agent/1.0" {
		t.Fatalf("audit attribution mismatch: type=%q actor=%q ua=%v", actorType, actorID, ua)
	}
	if strings.Contains(metaText, created.APIKey) || strings.Contains(metaText, "$argon2id$") {
		t.Fatalf("audit metadata leaked secret material: %s", metaText)
	}

	// 2. Scope escalation rejection (403 insufficient_scope) & duplicate/invalid expiry rejections.
	wantProblem(t, f.do(http.MethodPost, keysPath, adminToken, `{"name":"esc","scopes":["billing:write"]}`),
		http.StatusForbidden, "insufficient_scope", "")
	wantProblem(t, f.do(http.MethodPost, keysPath, adminToken, `{"name":"child-endpoints","scopes":["events:write"]}`),
		http.StatusConflict, "api_key_name_conflict", "")
	wantProblem(t, f.do(http.MethodPost, keysPath, adminToken, `{"name":"missing-scopes"}`),
		http.StatusBadRequest, "invalid_scopes", "scopes")
	wantProblem(t, f.do(http.MethodPost, keysPath, adminToken,
		fmt.Sprintf(`{"name":"past-exp","scopes":["events:write"],"expires_at":%q}`, time.Now().UTC().Add(-time.Minute).Format(time.RFC3339))),
		http.StatusBadRequest, "invalid_expires_at", "expires_at")

	// 3. Single Get returns metadata only without secret_hash or api_key.
	getReply := f.do(http.MethodGet, keysPath+"/"+created.ID, adminToken, "")
	wantStatus(t, getReply, http.StatusOK, "get api key")
	if strings.Contains(string(getReply.body), "secret_hash") || strings.Contains(string(getReply.body), created.APIKey) || strings.Contains(string(getReply.body), `"api_key"`) {
		t.Fatalf("GET response leaked secret material: %s", getReply.body)
	}

	// 4. Self-revocation rejected (409 self_revocation_forbidden).
	wantProblem(t, f.do(http.MethodDelete, keysPath+"/"+adminKeyID, adminToken, ""),
		http.StatusConflict, "self_revocation_forbidden", "")

	// 5. Revoke child key is idempotent (only 1 apikey.revoked audit row) + child immediately 401.
	rev1 := f.do(http.MethodDelete, keysPath+"/"+created.ID, adminToken, "")
	wantStatus(t, rev1, http.StatusOK, "revoke child key 1")
	if decodeMgmt[apiKeyDoc](t, rev1).RevokedAt == nil {
		t.Fatal("expected revoked_at populated")
	}
	rev2 := f.do(http.MethodDelete, keysPath+"/"+created.ID, adminToken, "")
	wantStatus(t, rev2, http.StatusOK, "revoke child key idempotent")
	if f.auditCount("apikey.revoked") != 1 {
		t.Fatalf("expected 1 apikey.revoked audit row")
	}
	wantProblem(t, f.do(http.MethodGet, f.endpoints(), created.APIKey, ""), http.StatusUnauthorized, "invalid_api_key", "")

	// Verify revoked_by_user_id remains NULL.
	var revokedByUser *string
	if err := f.pool.QueryRow(context.Background(),
		`SELECT revoked_by_user_id::text FROM api_keys WHERE id = $1::uuid`, created.ID).Scan(&revokedByUser); err != nil || revokedByUser != nil {
		t.Fatalf("revoked_by_user_id = %v err=%v, want NULL", revokedByUser, err)
	}

	// 6. Pagination + status filters + cursor filter binding.
	for i := 0; i < 4; i++ {
		wantStatus(t, f.do(http.MethodPost, keysPath, adminToken,
			fmt.Sprintf(`{"name":"page-key-%d","scopes":["endpoints:read"]}`, i)), http.StatusCreated, "create page key")
	}
	p1Reply := f.do(http.MethodGet, keysPath+"?status=active&page_size=2", adminToken, "")
	wantStatus(t, p1Reply, http.StatusOK, "list active page 1")
	p1 := decodeMgmt[struct {
		APIKeys    []apiKeyDoc `json:"api_keys"`
		NextCursor string      `json:"next_cursor"`
	}](t, p1Reply)
	if len(p1.APIKeys) != 2 || p1.NextCursor == "" {
		t.Fatalf("page 1 = %+v", p1)
	}
	// Cursor issued for status=active MUST fail on status=revoked.
	wantProblem(t, f.do(http.MethodGet, keysPath+"?status=revoked&cursor="+p1.NextCursor, adminToken, ""),
		http.StatusBadRequest, "invalid_cursor", "cursor")
	revokedPage := decodeMgmt[struct {
		APIKeys []apiKeyDoc `json:"api_keys"`
	}](t, f.do(http.MethodGet, keysPath+"?status=revoked", adminToken, ""))
	if len(revokedPage.APIKeys) != 1 || revokedPage.APIKeys[0].ID != created.ID {
		t.Fatalf("revoked filter = %+v, want only %s", revokedPage.APIKeys, created.ID)
	}

	// 7. Cross-tenant isolation (404 on List/Get/Create/Delete).
	foreignOrg := mustID(t)
	if _, err := f.pool.Exec(context.Background(),
		`INSERT INTO organizations (id, name, status) VALUES ($1::uuid, $2, 'active')`,
		foreignOrg, "foreign-ak-"+foreignOrg); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		_, _ = f.pool.Exec(context.Background(), `DELETE FROM organizations WHERE id = $1::uuid`, foreignOrg)
	})
	foreignTok := f.createKeyFor(foreignOrg, "f-admin", apikey.ScopeAPIKeysWrite)
	wantProblem(t, f.do(http.MethodGet, keysPath, foreignTok, ""), http.StatusNotFound, "not_found", "")
	wantProblem(t, f.do(http.MethodGet, keysPath+"/"+created.ID, foreignTok, ""), http.StatusNotFound, "not_found", "")
	wantProblem(t, f.do(http.MethodPost, keysPath, foreignTok, `{"name":"x","scopes":["api_keys:read"]}`), http.StatusNotFound, "not_found", "")
	wantProblem(t, f.do(http.MethodDelete, keysPath+"/"+created.ID, foreignTok, ""), http.StatusNotFound, "not_found", "")

	// 8. CLI service wrapper still creates with ActorService (ActorID NULL).
	var cliActorType string
	var cliActorID *string
	if err := f.pool.QueryRow(context.Background(),
		`SELECT actor_type, actor_id::text FROM audit_logs WHERE organization_id = $1::uuid AND action = 'apikey.created' AND target_id = $2::uuid`,
		f.orgID, adminKeyID).Scan(&cliActorType, &cliActorID); err != nil || cliActorType != "service" || cliActorID != nil {
		t.Fatalf("CLI audit actor mismatch: type=%q id=%v err=%v", cliActorType, cliActorID, err)
	}
}

func TestAPIKeysActiveCapAndLocalPositiveCacheEvictionIntegration(t *testing.T) {
	cfg, err := config.Load()
	if err != nil {
		t.Skipf("integration database configuration unavailable: %v", err)
	}
	pool, err := database.NewPool(context.Background(), cfg.Database)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(pool.Close)

	ringPath := filepath.Join(t.TempDir(), "keyring.json")
	_ = os.WriteFile(ringPath, []byte(fmt.Sprintf(`{"current":"dev-1","keys":{"dev-1":%q}}`,
		base64.RawURLEncoding.EncodeToString(make([]byte, secrets.DEKSize)))), 0o600)
	provider, err := kek.NewFileProvider(ringPath, "dev-1", kek.FileOptions{})
	if err != nil {
		t.Fatal(err)
	}
	svc, err := management.NewService(pool.Raw(), provider, 8, mgmtLogger(), secrets.DefaultReader())
	if err != nil {
		t.Fatal(err)
	}
	auth, err := management.NewAuthenticator(pool.Raw(), apikey.NewVerifier())
	if err != nil {
		t.Fatal(err)
	}
	// Enable opt-in positive auth cache (30s) to prove HTTP DELETE evicts immediately.
	if err := auth.EnablePositiveCache(30 * time.Second); err != nil {
		t.Fatal(err)
	}
	ingester, _ := eventapp.NewService(pool.Raw(), eventapp.Options{})
	handler, err := management.NewHandler(svc, auth, ingester, mgmtLogger())
	if err != nil {
		t.Fatal(err)
	}
	mux := http.NewServeMux()
	handler.Register(mux)
	srv := httptest.NewServer(mux)
	t.Cleanup(srv.Close)

	orgID := mustID(t)
	if _, err := pool.Raw().Exec(context.Background(),
		`INSERT INTO organizations (id, name, status) VALUES ($1::uuid, $2, 'active')`, orgID, "cap-"+orgID); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		_, _ = pool.Raw().Exec(context.Background(), `DELETE FROM organizations WHERE id = $1::uuid`, orgID)
	})

	akSvc, err := accesskeys.NewService(pool.Raw(), secrets.DefaultReader())
	if err != nil {
		t.Fatal(err)
	}
	adminToken, _, err := akSvc.Create(context.Background(), orgID, "cap-admin", []string{apikey.ScopeAPIKeysWrite, apikey.ScopeEndpointsRead}, nil)
	if err != nil {
		t.Fatal(err)
	}

	httpReq := func(method, path, token, body string) int {
		var rdr io.Reader
		if body != "" {
			rdr = strings.NewReader(body)
		}
		req, _ := http.NewRequest(method, srv.URL+path, rdr)
		req.Header.Set("Authorization", "Bearer "+token)
		if body != "" {
			req.Header.Set("Content-Type", "application/json")
		}
		resp, err := (&http.Client{Timeout: 10 * time.Second}).Do(req)
		if err != nil {
			t.Fatal(err)
		}
		_ = resp.Body.Close()
		return resp.StatusCode
	}

	// Create 1 key via HTTP and warm positive cache with it, then revoke and verify immediate 401.
	createReq, _ := http.NewRequest(http.MethodPost, srv.URL+"/v1/organizations/"+orgID+"/api-keys",
		strings.NewReader(`{"name":"cached-victim","scopes":["endpoints:read"]}`))
	createReq.Header.Set("Authorization", "Bearer "+adminToken)
	createReq.Header.Set("Content-Type", "application/json")
	createResp, err := (&http.Client{Timeout: 10 * time.Second}).Do(createReq)
	if err != nil {
		t.Fatal(err)
	}
	var victim apiKeyDoc
	_ = json.NewDecoder(createResp.Body).Decode(&victim)
	_ = createResp.Body.Close()

	// Warm positive auth cache.
	if st := httpReq(http.MethodGet, "/v1/organizations/"+orgID+"/endpoints", victim.APIKey, ""); st != http.StatusOK {
		t.Fatalf("warm cache status = %d, want 200", st)
	}
	// Revoke through HTTP -> must immediately evict local cache.
	if st := httpReq(http.MethodDelete, "/v1/organizations/"+orgID+"/api-keys/"+victim.ID, adminToken, ""); st != http.StatusOK {
		t.Fatalf("revoke status = %d, want 200", st)
	}
	if st := httpReq(http.MethodGet, "/v1/organizations/"+orgID+"/endpoints", victim.APIKey, ""); st != http.StatusUnauthorized {
		t.Fatalf("evicted key after revoke returned status = %d, want 401 immediately", st)
	}

	// Verify 50 active-key cap by creating remaining 49 active keys (already have cap-admin = 1).
	for i := 1; i < accesskeys.MaxActivePerOrganization; i++ {
		if _, _, err := akSvc.Create(context.Background(), orgID, fmt.Sprintf("fill-%d", i), []string{apikey.ScopeEndpointsRead}, nil); err != nil {
			t.Fatalf("seed fill key %d: %v", i, err)
		}
	}
	if st := httpReq(http.MethodPost, "/v1/organizations/"+orgID+"/api-keys", adminToken, `{"name":"over-cap","scopes":["endpoints:read"]}`); st != http.StatusConflict {
		t.Fatalf("51st active key status = %d, want 409 active_api_key_cap", st)
	}
}
