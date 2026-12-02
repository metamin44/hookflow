package management

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"net/url"
	"reflect"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
	"github.com/jackc/pgx/v5/pgtype"

	"github.com/metamin44/hookflow/internal/modules/apikey"
	"github.com/metamin44/hookflow/internal/modules/audit"
	"github.com/metamin44/hookflow/internal/modules/history"
	"github.com/metamin44/hookflow/internal/platform/observability"
)

func TestDecodeAuditLogListQuery(t *testing.T) {
	validActorID := "019a0000-0000-7000-8000-000000000010"
	validTargetID := "019a0000-0000-7000-8000-000000000020"

	t.Run("defaults and full filter combination", func(t *testing.T) {
		q, appErr := decodeAuditLogListQuery(url.Values{})
		if appErr != nil {
			t.Fatalf("empty query err = %v", appErr)
		}
		if q.PageSize != 50 {
			t.Fatalf("default PageSize = %d, want 50", q.PageSize)
		}

		values := url.Values{
			"action":        {"endpoint.updated"},
			"actor_type":    {audit.ActorAPIKey},
			"actor_id":      {validActorID},
			"target_type":   {audit.TargetEndpoint},
			"target_id":     {validTargetID},
			"occurred_from": {"2026-12-01T00:00:00Z"},
			"occurred_to":   {"2026-12-02T00:00:00Z"},
			"page_size":     {"100"},
			"cursor":        {"abc.def"},
		}
		full, appErr := decodeAuditLogListQuery(values)
		if appErr != nil {
			t.Fatalf("full query err = %v", appErr)
		}
		if full.Action != "endpoint.updated" || full.ActorType != audit.ActorAPIKey ||
			full.ActorID != validActorID || full.TargetType != audit.TargetEndpoint ||
			full.TargetID != validTargetID || full.PageSize != 100 || full.Cursor != "abc.def" {
			t.Fatalf("decoded = %+v", full)
		}

		targetTypeOnly, appErr := decodeAuditLogListQuery(url.Values{"target_type": {audit.TargetAPIKey}})
		if appErr != nil || targetTypeOnly.TargetType != audit.TargetAPIKey || targetTypeOnly.TargetID != "" {
			t.Fatalf("target_type only = %+v, err=%v", targetTypeOnly, appErr)
		}
	})

	invalidCases := []struct {
		name   string
		values url.Values
		code   string
		field  string
	}{
		{"unknown param", url.Values{"foo": {"bar"}}, "unknown_filter", "foo"},
		{"duplicate action", url.Values{"action": {"endpoint.created", "endpoint.deleted"}}, "invalid_filter", "action"},
		{"empty action", url.Values{"action": {""}}, "invalid_action", "action"},
		{"wildcard action", url.Values{"action": {"endpoint.*"}}, "invalid_action", "action"},
		{"uppercase action", url.Values{"action": {"Endpoint.created"}}, "invalid_action", "action"},
		{"unknown actor_type", url.Values{"actor_type": {"admin"}}, "invalid_actor_type", "actor_type"},
		{"malformed actor_id", url.Values{"actor_id": {"not-a-uuid"}}, "invalid_actor_id", "actor_id"},
		{"uppercase actor_id", url.Values{"actor_id": {strings.ToUpper(validActorID)}}, "invalid_actor_id", "actor_id"},
		{"unknown target_type", url.Values{"target_type": {"organization"}}, "invalid_target_type", "target_type"},
		{"malformed target_id", url.Values{"target_type": {audit.TargetEndpoint}, "target_id": {"bad"}}, "invalid_target_id", "target_id"},
		{"target_id without target_type", url.Values{"target_id": {validTargetID}}, "missing_target_type", "target_type"},
		{"invalid occurred_from", url.Values{"occurred_from": {"not-a-time"}}, "invalid_time_window", "occurred_from"},
		{"invalid occurred_to", url.Values{"occurred_to": {"2026-12-01"}}, "invalid_time_window", "occurred_to"},
		{"reversed window", url.Values{"occurred_from": {"2026-12-02T00:00:00Z"}, "occurred_to": {"2026-12-02T00:00:00Z"}}, "invalid_time_window", "occurred_to"},
		{"page_size zero", url.Values{"page_size": {"0"}}, "invalid_page_size", "page_size"},
		{"page_size over max", url.Values{"page_size": {"101"}}, "invalid_page_size", "page_size"},
		{"page_size non int", url.Values{"page_size": {"abc"}}, "invalid_page_size", "page_size"},
		{"empty cursor", url.Values{"cursor": {""}}, "invalid_cursor", "cursor"},
		{"oversized cursor", url.Values{"cursor": {strings.Repeat("a", maxCursorBytes+1)}}, "invalid_cursor", "cursor"},
	}

	for _, tc := range invalidCases {
		t.Run(tc.name, func(t *testing.T) {
			_, appErr := decodeAuditLogListQuery(tc.values)
			if appErr == nil || appErr.Status != http.StatusBadRequest || appErr.Code != tc.code || appErr.Field != tc.field {
				t.Fatalf("got err = %+v, want 400 %s/%s", appErr, tc.code, tc.field)
			}
		})
	}
}

func TestAuditFilterFingerprintSensitivity(t *testing.T) {
	baseTime := time.Date(2026, 12, 1, 0, 0, 0, 0, time.UTC)
	base := auditFilterFingerprint(audit.Filter{})
	variants := []audit.Filter{
		{Action: "endpoint.created"},
		{ActorType: audit.ActorAPIKey},
		{ActorID: "019a0000-0000-7000-8000-000000000010"},
		{TargetType: audit.TargetEndpoint},
		{TargetType: audit.TargetEndpoint, TargetID: "019a0000-0000-7000-8000-000000000020"},
		{OccurredFrom: &baseTime},
		{OccurredTo: &baseTime},
	}
	seen := map[string]struct{}{base: {}}
	for i, f := range variants {
		fp := auditFilterFingerprint(f)
		if _, dup := seen[fp]; dup {
			t.Fatalf("variant %d collided with earlier fingerprint %q", i, fp)
		}
		seen[fp] = struct{}{}
	}
}

type auditFakeDB struct {
	stubDatabase
	rows [][]any
}

func (db *auditFakeDB) Query(context.Context, string, ...any) (pgx.Rows, error) {
	return &auditFakeRows{data: db.rows}, nil
}

type auditFakeRows struct {
	data [][]any
	idx  int
}

func (r *auditFakeRows) Close()                                       {}
func (r *auditFakeRows) Err() error                                   { return nil }
func (r *auditFakeRows) CommandTag() pgconn.CommandTag                { return pgconn.CommandTag{} }
func (r *auditFakeRows) FieldDescriptions() []pgconn.FieldDescription { return nil }
func (r *auditFakeRows) Values() ([]any, error)                       { return nil, nil }
func (r *auditFakeRows) RawValues() [][]byte                          { return nil }
func (r *auditFakeRows) Conn() *pgx.Conn                              { return nil }
func (r *auditFakeRows) TypeMap() *pgtype.Map                         { return nil }
func (r *auditFakeRows) Next() bool {
	if r.idx >= len(r.data) {
		return false
	}
	r.idx++
	return true
}
func (r *auditFakeRows) Scan(dest ...any) error {
	row := r.data[r.idx-1]
	for i := range dest {
		if row[i] == nil {
			dv := reflect.ValueOf(dest[i])
			dv.Elem().Set(reflect.Zero(dv.Elem().Type()))
			continue
		}
		reflect.ValueOf(dest[i]).Elem().Set(reflect.ValueOf(row[i]))
	}
	return nil
}

func TestAuditLogsHTTPAuthorizationHeadersMetricsAndPayload(t *testing.T) {
	const (
		orgID      = "019a0000-0000-7000-8000-000000000301"
		otherOrgID = "019a0000-0000-7000-8000-000000000302"
		keyAudit   = "019a0000-0000-7000-8000-000000000311"
		keyNoAudit = "019a0000-0000-7000-8000-000000000312"
		row1ID     = "019a0000-0000-7000-8000-000000000401"
		row2ID     = "019a0000-0000-7000-8000-000000000402"
	)

	auditToken, auditRec := makeAuthRecord(t, keyAudit, orgID, "auditor", []string{apikey.ScopeAuditRead})
	noAuditToken, noAuditRec := makeAuthRecord(t, keyNoAudit, orgID, "non-auditor", []string{
		apikey.ScopeEventsWrite,
		apikey.ScopeEndpointsRead,
		apikey.ScopeEndpointsWrite,
		apikey.ScopeSecretsRotate,
		apikey.ScopeBillingRead,
		apikey.ScopeBillingWrite,
		apikey.ScopeDeliveriesRead,
		apikey.ScopeDeliveriesRetry,
		apikey.ScopeOperationsRead,
	})
	auth, err := NewAuthenticator(newSecKeyStore(auditRec, noAuditRec), apikey.NewVerifier())
	if err != nil {
		t.Fatalf("NewAuthenticator: %v", err)
	}
	auth.SetLastUsedThrottle(0, 0)

	actorID := keyAudit
	targetType := audit.TargetEndpoint
	targetID := "019a0000-0000-7000-8000-000000000501"
	ip := "203.0.113.42"
	ua := "hookflow-test-agent/1.0"
	occ1 := time.Date(2026, 12, 1, 15, 0, 0, 0, time.UTC)
	occ2 := time.Date(2026, 12, 1, 14, 0, 0, 0, time.UTC)

	fakeDB := &auditFakeDB{
		rows: [][]any{
			{row1ID, audit.ActorAPIKey, &actorID, "endpoint.updated", &targetType, &targetID, &ip, &ua, []byte(`{"fields":["url"]}`), occ1},
			{row2ID, audit.ActorService, (*string)(nil), "apikey.created", (*string)(nil), (*string)(nil), (*string)(nil), (*string)(nil), []byte(`{"name":"deploy"}`), occ2},
		},
	}
	svc, err := NewService(fakeDB, stubProvider{}, 100, discardLogger(), strings.NewReader("rand"))
	if err != nil {
		t.Fatalf("NewService: %v", err)
	}
	handler, err := NewHandler(svc, auth, noopEvents{}, discardLogger())
	if err != nil {
		t.Fatalf("NewHandler: %v", err)
	}
	metrics := observability.New()
	handler.SetMetrics(metrics)

	basePath := "/v1/organizations/" + orgID + "/audit-logs"

	// Unauthenticated -> 401
	unauthRec := httptest.NewRecorder()
	unauthReq := httptest.NewRequest(http.MethodGet, basePath, nil)
	handler.ServeHTTP(unauthRec, unauthReq)
	if unauthRec.Code != http.StatusUnauthorized {
		t.Fatalf("unauthenticated status = %d, want 401", unauthRec.Code)
	}

	// All 9 non-audit scopes combined -> 403 insufficient_scope (never discloses IP/UA)
	forbidRec := httptest.NewRecorder()
	forbidReq := httptest.NewRequest(http.MethodGet, basePath, nil)
	forbidReq.Header.Set("Authorization", "Bearer "+noAuditToken)
	handler.ServeHTTP(forbidRec, forbidReq)
	if forbidRec.Code != http.StatusForbidden {
		t.Fatalf("missing audit:read status = %d, want 403", forbidRec.Code)
	}
	if strings.Contains(forbidRec.Body.String(), ip) || strings.Contains(forbidRec.Body.String(), ua) {
		t.Fatalf("403 body leaked audit fields: %s", forbidRec.Body.String())
	}

	// Cross-tenant & non-canonical UUIDs -> uniform 404 not_found
	for _, path := range []string{
		"/v1/organizations/" + otherOrgID + "/audit-logs",
		"/v1/organizations/" + strings.ToUpper(orgID) + "/audit-logs",
		basePath + "/" + row1ID, // single-record endpoint intentionally absent
	} {
		rec := httptest.NewRecorder()
		req := httptest.NewRequest(http.MethodGet, path, nil)
		req.Header.Set("Authorization", "Bearer "+auditToken)
		handler.ServeHTTP(rec, req)
		if rec.Code != http.StatusNotFound {
			t.Fatalf("GET %s = %d, want 404", path, rec.Code)
		}
	}

	// Unsupported methods -> 405 Allow: GET
	for _, method := range []string{http.MethodPost, http.MethodPut, http.MethodPatch, http.MethodDelete} {
		rec := httptest.NewRecorder()
		req := httptest.NewRequest(method, basePath, strings.NewReader(`{}`))
		req.Header.Set("Authorization", "Bearer "+auditToken)
		handler.ServeHTTP(rec, req)
		if rec.Code != http.StatusMethodNotAllowed || rec.Header().Get("Allow") != "GET" {
			t.Fatalf("%s %s = %d Allow=%q, want 405 Allow=GET", method, basePath, rec.Code, rec.Header().Get("Allow"))
		}
	}

	// Authorized request with page_size=1 returns first row + next_cursor, omitting organization_id
	okRec := httptest.NewRecorder()
	okReq := httptest.NewRequest(http.MethodGet, basePath+"?page_size=1", nil)
	okReq.Header.Set("Authorization", "Bearer "+auditToken)
	okReq.Header.Set(RequestIDHeader, "req-audit-1")
	handler.ServeHTTP(okRec, okReq)
	if okRec.Code != http.StatusOK {
		t.Fatalf("authorized GET = %d body=%s", okRec.Code, okRec.Body.String())
	}
	if okRec.Header().Get("Cache-Control") != "no-store" ||
		okRec.Header().Get("X-Content-Type-Options") != "nosniff" ||
		okRec.Header().Get(RequestIDHeader) != "req-audit-1" {
		t.Fatalf("missing security headers: %+v", okRec.Header())
	}

	var decoded struct {
		AuditLogs  []map[string]any `json:"audit_logs"`
		NextCursor string           `json:"next_cursor"`
	}
	if err := json.Unmarshal(okRec.Body.Bytes(), &decoded); err != nil {
		t.Fatalf("unmarshal response: %v", err)
	}
	if len(decoded.AuditLogs) != 1 || decoded.NextCursor == "" {
		t.Fatalf("response = %+v, want 1 row and non-empty next_cursor", decoded)
	}
	item := decoded.AuditLogs[0]
	if _, hasOrg := item["organization_id"]; hasOrg {
		t.Fatalf("response unexpectedly exposed organization_id: %+v", item)
	}
	if item["ip"] != ip || item["user_agent"] != ua {
		t.Fatalf("ip=%v user_agent=%v, want %q / %q", item["ip"], item["user_agent"], ip, ua)
	}

	// Reusing cursor with a modified filter returns 400 invalid_cursor
	mismatchRec := httptest.NewRecorder()
	mismatchReq := httptest.NewRequest(http.MethodGet, basePath+"?action=endpoint.created&cursor="+decoded.NextCursor, nil)
	mismatchReq.Header.Set("Authorization", "Bearer "+auditToken)
	handler.ServeHTTP(mismatchRec, mismatchReq)
	if mismatchRec.Code != http.StatusBadRequest || !strings.Contains(mismatchRec.Body.String(), `"invalid_cursor"`) {
		t.Fatalf("filter mismatch cursor = %d %s, want 400 invalid_cursor", mismatchRec.Code, mismatchRec.Body.String())
	}

	// Cross-org and cross-route cursors signed with the same bearer token reject with 400 invalid_cursor.
	sameCodec, err := history.NewCodec(history.KeyFromToken(auditToken))
	if err != nil {
		t.Fatalf("history.NewCodec: %v", err)
	}
	crossOrgCur, err := sameCodec.Encode(history.Cursor{
		Kind:           history.CursorAuditLogs,
		OrganizationID: otherOrgID,
		Filters:        auditFilterFingerprint(audit.Filter{}),
		Time:           occ1,
		ID:             row1ID,
	})
	if err != nil {
		t.Fatalf("encode cross-org cursor: %v", err)
	}
	crossRouteCur, err := sameCodec.Encode(history.Cursor{
		Kind:           history.CursorEvents,
		OrganizationID: orgID,
		Filters:        history.Fingerprint(history.CursorEvents, "", "", "", ""),
		Time:           occ1,
		ID:             row1ID,
	})
	if err != nil {
		t.Fatalf("encode cross-route cursor: %v", err)
	}
	for label, cur := range map[string]string{"cross-org": crossOrgCur, "cross-route": crossRouteCur} {
		rec := httptest.NewRecorder()
		req := httptest.NewRequest(http.MethodGet, basePath+"?cursor="+cur, nil)
		req.Header.Set("Authorization", "Bearer "+auditToken)
		handler.ServeHTTP(rec, req)
		if rec.Code != http.StatusBadRequest || !strings.Contains(rec.Body.String(), `"invalid_cursor"`) {
			t.Fatalf("%s same-token cursor = %d %s, want 400 invalid_cursor", label, rec.Code, rec.Body.String())
		}
	}

	// Route pattern must be registered in metrics allowlist (not "unmatched")
	scrapeRec := httptest.NewRecorder()
	metrics.Handler().ServeHTTP(scrapeRec, httptest.NewRequest(http.MethodGet, "/metrics", nil))
	prom := scrapeRec.Body.String()
	if scrapeRec.Code != http.StatusOK || !strings.Contains(prom, `route="/v1/organizations/{organization_id}/audit-logs"`) {
		t.Fatalf("metrics status=%d output missing registered auditLogsPath route label:\n%s", scrapeRec.Code, prom)
	}
}
