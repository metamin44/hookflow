//go:build integration

package integration_test

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/metamin44/hookflow/internal/modules/apikey"
	"github.com/metamin44/hookflow/internal/modules/audit"
)

type auditLogDoc struct {
	ID         string          `json:"id"`
	ActorType  string          `json:"actor_type"`
	ActorID    *string         `json:"actor_id"`
	Action     string          `json:"action"`
	TargetType *string         `json:"target_type"`
	TargetID   *string         `json:"target_id"`
	IP         *string         `json:"ip"`
	UserAgent  *string         `json:"user_agent"`
	Metadata   json.RawMessage `json:"metadata"`
	OccurredAt time.Time       `json:"occurred_at"`
}

type auditLogsPageDoc struct {
	AuditLogs  []auditLogDoc `json:"audit_logs"`
	NextCursor string        `json:"next_cursor"`
}

func TestAuditLogsReadAuthorizationIsolationAndExposureIntegration(t *testing.T) {
	f := newMgmtFixture(t, mgmtOptions{maxActive: 5})
	auditToken, auditKeyID := f.createKey("audit-reader", apikey.ScopeAuditRead)
	noAuditToken, _ := f.createKey("all-other-scopes",
		apikey.ScopeEventsWrite,
		apikey.ScopeEndpointsRead,
		apikey.ScopeEndpointsWrite,
		apikey.ScopeSecretsRotate,
		apikey.ScopeBillingRead,
		apikey.ScopeBillingWrite,
		apikey.ScopeDeliveriesRead,
		apikey.ScopeDeliveriesRetry,
		apikey.ScopeOperationsRead,
	)
	writeToken, writeKeyID := f.createKey("writer",
		apikey.ScopeEndpointsRead,
		apikey.ScopeEndpointsWrite,
		apikey.ScopeSecretsRotate,
		apikey.ScopeBillingRead,
		apikey.ScopeBillingWrite,
	)
	_, tempKeyID := f.createKey("temp-revoke", apikey.ScopeEventsWrite)

	otherOrg := mustID(t)
	if _, err := f.pool.Exec(context.Background(),
		`INSERT INTO organizations (id, name, status) VALUES ($1::uuid, $2, 'active')`,
		otherOrg, "audit-other-"+otherOrg,
	); err != nil {
		t.Fatalf("insert second organization: %v", err)
	}
	f.cleanupSecondOrg(otherOrg)
	otherAuditToken := f.createKeyFor(otherOrg, "other-audit", apikey.ScopeAuditRead)

	const (
		secretHeaderVal = "TOP-SECRET-HEADER-VAL-16B"
		customUA        = "hookflow-audit-integ/1.0"
	)

	// Drive real mutations through existing management/billing/apikey services.
	created := f.createEndpoint(writeToken,
		fmt.Sprintf(`{"name":"audit-ep","url":"https://example.test/audit","http_headers":{"x-api-secret":%q}}`, secretHeaderVal),
		"User-Agent", customUA)
	epSecret := created.Secret
	if !strings.HasPrefix(epSecret, "whsec_") {
		t.Fatalf("unexpected endpoint secret prefix: %q", epSecret)
	}

	paused := f.do(http.MethodPatch, f.endpoint(created.ID), writeToken, `{"status":"paused"}`, "If-Match", "*", "User-Agent", customUA)
	wantStatus(t, paused, http.StatusOK, "pause endpoint")
	activated := f.do(http.MethodPatch, f.endpoint(created.ID), writeToken, `{"status":"active"}`, "If-Match", "*", "User-Agent", customUA)
	wantStatus(t, activated, http.StatusOK, "activate endpoint")
	rotated := f.do(http.MethodPost, f.endpoint(created.ID)+"/secret/rotate", writeToken, "", "If-Match", "*", "User-Agent", customUA)
	wantStatus(t, rotated, http.StatusOK, "rotate secret")
	rotatedSecret := decodeMgmt[struct {
		Secret string `json:"secret"`
	}](t, rotated).Secret

	subReply := f.do(http.MethodPost, f.endpoint(created.ID)+"/subscriptions", writeToken, `{"event_type":"order.created"}`, "User-Agent", customUA)
	wantStatus(t, subReply, http.StatusCreated, "create subscription")
	subID := decodeMgmt[struct {
		ID string `json:"id"`
	}](t, subReply).ID
	wantStatus(t, f.do(http.MethodDelete, f.endpoint(created.ID)+"/subscriptions/"+subID, writeToken, "", "User-Agent", customUA),
		http.StatusOK, "deactivate subscription")
	wantStatus(t, f.do(http.MethodDelete, f.endpoint(created.ID), writeToken, "", "User-Agent", customUA),
		http.StatusNoContent, "delete endpoint")
	wantStatus(t, f.do(http.MethodPut, f.orgPath()+"/subscription", writeToken, `{"plan":"pro","status":"active"}`, "User-Agent", customUA),
		http.StatusCreated, "put org subscription")
	if _, _, err := f.access.Revoke(context.Background(), f.orgID, tempKeyID); err != nil {
		t.Fatalf("revoke temp key: %v", err)
	}

	// Seed an IPv6 audit row to assert host(ip) strips /128 CIDR suffixes.
	if err := audit.Insert(context.Background(), f.pool, audit.Record{
		ID:             mustID(t),
		OrganizationID: f.orgID,
		ActorType:      audit.ActorSystem,
		Action:         "audit.ipv6_probe",
		TargetType:     audit.TargetAPIKey,
		TargetID:       &auditKeyID,
		IP:             ptr("2001:db8::1/128"),
		UserAgent:      ptr("ipv6-probe-ua/2.0"),
		Metadata:       map[string]any{"probe": true},
	}); err != nil {
		t.Fatalf("seed ipv6 audit row: %v", err)
	}

	// Seed an audit row in the second org that must never leak to f.orgID.
	foreignTarget := mustID(t)
	if err := audit.Insert(context.Background(), f.pool, audit.Record{
		ID:             mustID(t),
		OrganizationID: otherOrg,
		ActorType:      audit.ActorService,
		Action:         "foreign.secret_action",
		TargetType:     audit.TargetEndpoint,
		TargetID:       &foreignTarget,
		IP:             ptr("198.51.100.77"),
		UserAgent:      ptr("foreign-ua"),
		Metadata:       map[string]any{"foreign": "yes"},
	}); err != nil {
		t.Fatalf("seed foreign audit row: %v", err)
	}

	auditPath := f.orgPath() + "/audit-logs"

	// Authorization matrix checks.
	wantProblem(t, f.do(http.MethodGet, auditPath, "", ""), http.StatusUnauthorized, "invalid_api_key", "")
	forbid := f.do(http.MethodGet, auditPath, noAuditToken, "")
	wantProblem(t, forbid, http.StatusForbidden, "insufficient_scope", "")
	if strings.Contains(string(forbid.body), customUA) || strings.Contains(string(forbid.body), "127.0.0.1") {
		t.Fatalf("forbidden response disclosed audit metadata: %s", string(forbid.body))
	}

	// Cross-tenant isolation & absence of single-record GET endpoint.
	wantProblem(t, f.do(http.MethodGet, "/v1/organizations/"+otherOrg+"/audit-logs", auditToken, ""), http.StatusNotFound, "not_found", "")
	wantProblem(t, f.do(http.MethodGet, auditPath, otherAuditToken, ""), http.StatusNotFound, "not_found", "")
	wantProblem(t, f.do(http.MethodGet, auditPath+"/"+mustID(t), auditToken, ""), http.StatusNotFound, "not_found", "")

	// Read-only method enforcement.
	for _, method := range []string{http.MethodPost, http.MethodPut, http.MethodPatch, http.MethodDelete} {
		rep := f.do(method, auditPath, auditToken, `{}`)
		wantStatus(t, rep, http.StatusMethodNotAllowed, "method "+method)
		if rep.header.Get("Allow") != "GET" {
			t.Fatalf("%s Allow = %q, want GET", method, rep.header.Get("Allow"))
		}
	}

	// Authorized fetch and content / redaction checks.
	reply := f.do(http.MethodGet, auditPath+"?page_size=100", auditToken, "")
	wantStatus(t, reply, http.StatusOK, "list audit logs")
	if reply.header.Get("Cache-Control") != "no-store" || reply.header.Get("X-Content-Type-Options") != "nosniff" {
		t.Fatalf("missing security headers: %+v", reply.header)
	}
	rawBody := string(reply.body)
	for _, forbidden := range []string{
		secretHeaderVal, epSecret, rotatedSecret, auditToken, noAuditToken, writeToken,
		"foreign.secret_action", "foreign-ua", "198.51.100.77", `"organization_id"`,
	} {
		if strings.Contains(rawBody, forbidden) {
			t.Fatalf("audit response leaked forbidden substring %q", forbidden)
		}
	}

	var rawMap struct {
		AuditLogs []map[string]any `json:"audit_logs"`
	}
	if err := json.Unmarshal(reply.body, &rawMap); err != nil {
		t.Fatalf("unmarshal raw audit response: %v", err)
	}
	for _, item := range rawMap.AuditLogs {
		if _, hasOrg := item["organization_id"]; hasOrg {
			t.Fatalf("audit log entry unexpectedly contains organization_id: %+v", item)
		}
	}

	page := decodeMgmt[auditLogsPageDoc](t, reply)
	seenActions := make(map[string]bool)
	var sawIPv4Host, sawIPv6Host, sawCustomUA bool
	for _, row := range page.AuditLogs {
		seenActions[row.Action] = true
		if row.IP != nil {
			if strings.Contains(*row.IP, "/") {
				t.Fatalf("IP %q must use host notation without CIDR mask", *row.IP)
			}
			if *row.IP == "127.0.0.1" {
				sawIPv4Host = true
			}
			if *row.IP == "2001:db8::1" {
				sawIPv6Host = true
			}
		}
		if row.UserAgent != nil && *row.UserAgent == customUA {
			sawCustomUA = true
		}
		if row.Action == "endpoint.created" && (row.ActorID == nil || *row.ActorID != writeKeyID) {
			t.Fatalf("endpoint.created actor_id = %v, want %s", row.ActorID, writeKeyID)
		}
	}
	for _, wantAction := range []string{
		"endpoint.created", "endpoint.paused", "endpoint.activated", "endpoint.secret_rotated", "endpoint.deleted",
		"subscription.created", "subscription.deactivated", "organization_subscription.created",
		"apikey.created", "apikey.revoked", "audit.ipv6_probe",
	} {
		if !seenActions[wantAction] {
			t.Fatalf("missing expected audit action %q (saw %v)", wantAction, seenActions)
		}
	}
	if !sawIPv4Host || !sawIPv6Host || !sawCustomUA {
		t.Fatalf("host/UA checks failed: ipv4=%v ipv6=%v ua=%v", sawIPv4Host, sawIPv6Host, sawCustomUA)
	}

	// Suspended and archived organizations keep read-only audit access.
	for _, orgStatus := range []string{"suspended", "archived"} {
		if _, err := f.pool.Exec(context.Background(),
			`UPDATE organizations SET status = $1 WHERE id = $2::uuid`, orgStatus, f.orgID); err != nil {
			t.Fatalf("set org status %s: %v", orgStatus, err)
		}
		wantStatus(t, f.do(http.MethodGet, auditPath, auditToken, ""), http.StatusOK, "list audit logs on "+orgStatus+" org")
	}
}

func TestAuditLogsFiltersPaginationAndCursorSecurityIntegration(t *testing.T) {
	f := newMgmtFixture(t, mgmtOptions{})
	auditToken, auditKeyID := f.createKey("audit-reader", apikey.ScopeAuditRead)
	otherAuditToken, _ := f.createKey("audit-reader-2", apikey.ScopeAuditRead)
	comboToken, _ := f.createKey("ep-and-audit", apikey.ScopeEndpointsWrite, apikey.ScopeAuditRead)

	// Clear setup apikey.created rows so our seeded sequence counts are exact.
	if _, err := f.pool.Exec(context.Background(), `DELETE FROM audit_logs WHERE organization_id = $1::uuid`, f.orgID); err != nil {
		t.Fatalf("clear seed org audit logs: %v", err)
	}

	otherOrg := mustID(t)
	if _, err := f.pool.Exec(context.Background(),
		`INSERT INTO organizations (id, name, status) VALUES ($1::uuid, $2, 'active')`,
		otherOrg, "audit-filter-other-"+otherOrg,
	); err != nil {
		t.Fatalf("insert second organization: %v", err)
	}
	f.cleanupSecondOrg(otherOrg)

	base := time.Date(2026, 12, 1, 12, 0, 0, 0, time.UTC)
	actor1 := auditKeyID
	actor2 := mustID(t)
	targetEP := "11111111-0000-4000-8000-000000000001"
	targetSub := "11111111-0000-4000-8000-000000000002"
	targetOrgSub := "11111111-0000-4000-8000-000000000003"
	targetKey := "11111111-0000-4000-8000-000000000004"
	targetDel := "11111111-0000-4000-8000-000000000005"

	type seededRow struct {
		id         string
		actorType  string
		actorID    *string
		action     string
		targetType string
		targetID   string
		occurredAt time.Time
	}

	seeded := make([]seededRow, 0, 62)
	for i := 1; i <= 62; i++ {
		idStr := fmt.Sprintf("e16b0000-0000-4000-8000-%012x", i)
		occ := base.Add(time.Duration(i) * time.Second)
		// Share occurred_at across rows 49..53 to stress page-50 default boundary tie-breaking.
		if i >= 49 && i <= 53 {
			occ = base.Add(50 * time.Second)
		}
		actorType := audit.ActorAPIKey
		actorPtr := &actor1
		action := "endpoint.updated"
		tType := audit.TargetEndpoint
		tID := targetEP
		switch i % 5 {
		case 0:
			actorType = audit.ActorService
			actorPtr = nil
			action = "apikey.created"
			tType = audit.TargetAPIKey
			tID = targetKey
		case 1:
			actorType = audit.ActorUser
			actorPtr = &actor2
			action = "subscription.created"
			tType = audit.TargetSubscription
			tID = targetSub
		case 2:
			actorType = audit.ActorSystem
			actorPtr = nil
			action = "organization_subscription.updated"
			tType = audit.TargetOrganizationSubscription
			tID = targetOrgSub
		case 3:
			action = "delivery.retried"
			tType = audit.TargetDelivery
			tID = targetDel
		}
		if _, err := f.pool.Exec(context.Background(),
			`INSERT INTO audit_logs
			     (id, organization_id, actor_type, actor_id, action, target_type, target_id, metadata, occurred_at)
			 VALUES ($1::uuid, $2::uuid, $3, $4::uuid, $5, $6, $7::uuid, $8::jsonb, $9)`,
			idStr, f.orgID, actorType, actorPtr, action, tType, tID, fmt.Sprintf(`{"seq":%d}`, i), occ,
		); err != nil {
			t.Fatalf("insert seeded audit row %d: %v", i, err)
		}
		seeded = append(seeded, seededRow{idStr, actorType, actorPtr, action, tType, tID, occ})
	}

	// Also insert a matching row in otherOrg to verify strict tenant isolation across all filters.
	if _, err := f.pool.Exec(context.Background(),
		`INSERT INTO audit_logs
		     (id, organization_id, actor_type, actor_id, action, target_type, target_id, metadata, occurred_at)
		 VALUES ($1::uuid, $2::uuid, $3, $4::uuid, $5, $6, $7::uuid, '{}'::jsonb, $8)`,
		mustID(t), otherOrg, audit.ActorAPIKey, actor1, "endpoint.updated", audit.TargetEndpoint, targetEP, base.Add(100*time.Second),
	); err != nil {
		t.Fatalf("insert second org audit row: %v", err)
	}

	auditPath := f.orgPath() + "/audit-logs"

	// 1. Default page_size=50 & page_size=100 & small multi-page keyset tie stability.
	p1Reply := f.do(http.MethodGet, auditPath, auditToken, "")
	wantStatus(t, p1Reply, http.StatusOK, "default audit page 1")
	p1 := decodeMgmt[auditLogsPageDoc](t, p1Reply)
	if len(p1.AuditLogs) != 50 || p1.NextCursor == "" {
		t.Fatalf("default page 1 = %d cursor=%q, want 50 non-empty", len(p1.AuditLogs), p1.NextCursor)
	}
	p2Reply := f.do(http.MethodGet, auditPath+"?cursor="+p1.NextCursor, auditToken, "")
	wantStatus(t, p2Reply, http.StatusOK, "default audit page 2")
	p2 := decodeMgmt[auditLogsPageDoc](t, p2Reply)
	if len(p2.AuditLogs) != 12 || p2.NextCursor != "" {
		t.Fatalf("default page 2 = %d cursor=%q, want 12 empty", len(p2.AuditLogs), p2.NextCursor)
	}

	pMax := decodeMgmt[auditLogsPageDoc](t, f.do(http.MethodGet, auditPath+"?page_size=100", auditToken, ""))
	if len(pMax.AuditLogs) != 62 || pMax.NextCursor != "" {
		t.Fatalf("page_size=100 = %d cursor=%q, want 62 empty", len(pMax.AuditLogs), pMax.NextCursor)
	}

	var walkedIDs []string
	var cur string
	seen := make(map[string]struct{}, 62)
	for {
		path := auditPath + "?page_size=7"
		if cur != "" {
			path += "&cursor=" + cur
		}
		page := decodeMgmt[auditLogsPageDoc](t, f.do(http.MethodGet, path, auditToken, ""))
		for _, item := range page.AuditLogs {
			if _, dup := seen[item.ID]; dup {
				t.Fatalf("duplicate audit id %s across pages", item.ID)
			}
			seen[item.ID] = struct{}{}
			walkedIDs = append(walkedIDs, item.ID)
		}
		if page.NextCursor == "" {
			break
		}
		cur = page.NextCursor
	}
	if len(walkedIDs) != 62 {
		t.Fatalf("walked %d entries, want 62", len(walkedIDs))
	}
	for i := 1; i < len(pMax.AuditLogs); i++ {
		prev := pMax.AuditLogs[i-1]
		curr := pMax.AuditLogs[i]
		if prev.OccurredAt.Before(curr.OccurredAt) || (prev.OccurredAt.Equal(curr.OccurredAt) && prev.ID <= curr.ID) {
			t.Fatalf("ordering violated at %d: prev=(%v,%s) curr=(%v,%s)", i, prev.OccurredAt, prev.ID, curr.OccurredAt, curr.ID)
		}
	}
	for i := range walkedIDs {
		if walkedIDs[i] != pMax.AuditLogs[i].ID {
			t.Fatalf("paged walk mismatch at %d: %s vs %s", i, walkedIDs[i], pMax.AuditLogs[i].ID)
		}
	}

	// 2. Principal query shapes P1-P6 and empty page.
	expectedCount := func(pred func(seededRow) bool) int {
		n := 0
		for _, row := range seeded {
			if pred(row) {
				n++
			}
		}
		return n
	}
	from := base.Add(10 * time.Second)
	to := base.Add(30 * time.Second)

	filterCases := []struct {
		name  string
		query string
		want  int
	}{
		{"empty result", "?action=endpoint.secret_rotated", 0},
		{"P1 half-open window", fmt.Sprintf("?occurred_from=%s&occurred_to=%s&page_size=100", from.Format(time.RFC3339), to.Format(time.RFC3339)),
			expectedCount(func(r seededRow) bool { return !r.occurredAt.Before(from) && r.occurredAt.Before(to) })},
		{"P2 action", "?action=apikey.created&page_size=100",
			expectedCount(func(r seededRow) bool { return r.action == "apikey.created" })},
		{"P3 target_type and target_id", "?target_type=endpoint&target_id=" + targetEP + "&page_size=100",
			expectedCount(func(r seededRow) bool { return r.targetType == audit.TargetEndpoint && r.targetID == targetEP })},
		{"P4 target_type only", "?target_type=endpoint_subscription&page_size=100",
			expectedCount(func(r seededRow) bool { return r.targetType == audit.TargetSubscription })},
		{"P5 actor_type and actor_id", "?actor_type=user&actor_id=" + actor2 + "&page_size=100",
			expectedCount(func(r seededRow) bool {
				return r.actorType == audit.ActorUser && r.actorID != nil && *r.actorID == actor2
			})},
		{"P6 combined action and target", "?action=delivery.retried&target_type=delivery&target_id=" + targetDel + "&page_size=100",
			expectedCount(func(r seededRow) bool { return r.action == "delivery.retried" && r.targetID == targetDel })},
	}
	for _, tc := range filterCases {
		t.Run(tc.name, func(t *testing.T) {
			rep := f.do(http.MethodGet, auditPath+tc.query, auditToken, "")
			wantStatus(t, rep, http.StatusOK, tc.name)
			doc := decodeMgmt[auditLogsPageDoc](t, rep)
			if len(doc.AuditLogs) != tc.want || doc.NextCursor != "" {
				t.Fatalf("%s: got %d cursor=%q, want %d empty", tc.name, len(doc.AuditLogs), doc.NextCursor, tc.want)
			}
		})
	}

	// 3. Filter validation rejections.
	badQueries := []struct {
		query string
		code  string
		field string
	}{
		{"?target_id=" + targetEP, "missing_target_type", "target_type"},
		{"?target_type=organization", "invalid_target_type", "target_type"},
		{"?actor_type=superuser", "invalid_actor_type", "actor_type"},
		{"?action=BadAction", "invalid_action", "action"},
		{"?actor_id=not-uuid", "invalid_actor_id", "actor_id"},
		{"?target_type=endpoint&target_id=NOT-LOWER", "invalid_target_id", "target_id"},
		{"?occurred_from=bad-ts", "invalid_time_window", "occurred_from"},
		{"?occurred_from=2026-12-02T00:00:00Z&occurred_to=2026-12-01T00:00:00Z", "invalid_time_window", "occurred_to"},
		{"?page_size=0", "invalid_page_size", "page_size"},
		{"?page_size=101", "invalid_page_size", "page_size"},
		{"?unknown=1", "unknown_filter", "unknown"},
		{"?action=endpoint.updated&action=apikey.created", "invalid_filter", "action"},
	}
	for _, bad := range badQueries {
		wantProblem(t, f.do(http.MethodGet, auditPath+bad.query, auditToken, ""), http.StatusBadRequest, bad.code, bad.field)
	}

	// 4. Cursor misuse checks: tampered, different bearer token, different route, different filters.
	wantProblem(t, f.do(http.MethodGet, auditPath+"?cursor=tampered", auditToken, ""), http.StatusBadRequest, "invalid_cursor", "cursor")
	wantProblem(t, f.do(http.MethodGet, auditPath+"?cursor="+p1.NextCursor, otherAuditToken, ""), http.StatusBadRequest, "invalid_cursor", "cursor")
	wantProblem(t, f.do(http.MethodGet, auditPath+"?action=endpoint.updated&cursor="+p1.NextCursor, auditToken, ""), http.StatusBadRequest, "invalid_cursor", "cursor")

	f.createEndpoint(comboToken, `{"name":"cursor-ep-1","url":"https://example.test/cursor-1"}`)
	f.createEndpoint(comboToken, `{"name":"cursor-ep-2","url":"https://example.test/cursor-2"}`)
	epPage := decodeMgmt[struct {
		NextCursor string `json:"next_cursor"`
	}](t, f.do(http.MethodGet, f.endpoints()+"?page_size=1", comboToken, ""))
	if epPage.NextCursor == "" {
		t.Fatal("expected non-empty endpoint next_cursor for cross-route test")
	}
	wantProblem(t, f.do(http.MethodGet, auditPath+"?cursor="+epPage.NextCursor, comboToken, ""), http.StatusBadRequest, "invalid_cursor", "cursor")
}

func TestAuditLogsMigration0017IndexesAndExplainEligibilityIntegration(t *testing.T) {
	f := newMgmtFixture(t, mgmtOptions{})
	otherOrgs := make([]string, 3)
	for i := range otherOrgs {
		org := mustID(t)
		if _, err := f.pool.Exec(context.Background(),
			`INSERT INTO organizations (id, name, status) VALUES ($1::uuid, $2, 'active')`,
			org, fmt.Sprintf("explain-other-%d-%s", i+1, org),
		); err != nil {
			t.Fatalf("insert additional organization %d: %v", i+1, err)
		}
		f.cleanupSecondOrg(org)
		otherOrgs[i] = org
	}

	// 1. Verify all 3 Migration 0017 indexes and 3 existing 0012 indexes exist on public.audit_logs
	// with their expected keyset columns and partial index predicates.
	for _, wantIdx := range []struct {
		name  string
		parts []string
	}{
		{
			name:  "idx_audit_org_time",
			parts: []string{"(organization_id, occurred_at DESC)"},
		},
		{
			name:  "idx_audit_target",
			parts: []string{"(target_type, target_id, occurred_at DESC)"},
		},
		{
			name:  "idx_audit_action",
			parts: []string{"(action, occurred_at DESC)"},
		},
		{
			name:  "idx_audit_org_occurred_id",
			parts: []string{"(organization_id, occurred_at DESC, id DESC)"},
		},
		{
			name:  "idx_audit_org_action_occurred",
			parts: []string{"(organization_id, action, occurred_at DESC, id DESC)"},
		},
		{
			name: "idx_audit_org_target_occurred",
			parts: []string{
				"(organization_id, target_type, target_id, occurred_at DESC, id DESC)",
				"WHERE",
				"target_type IS NOT NULL",
				"target_id IS NOT NULL",
			},
		},
	} {
		var indexDef string
		if err := f.pool.QueryRow(context.Background(),
			`SELECT indexdef FROM pg_indexes WHERE schemaname = 'public' AND tablename = 'audit_logs' AND indexname = $1`,
			wantIdx.name,
		).Scan(&indexDef); err != nil {
			t.Fatalf("check pg_indexes %s: %v", wantIdx.name, err)
		}
		for _, part := range wantIdx.parts {
			if !strings.Contains(indexDef, part) {
				t.Fatalf("index %s definition %q missing expected clause %q", wantIdx.name, indexDef, part)
			}
		}
	}

	// 2. Seed deterministic multi-organization fixture (4 orgs x 2,000 rows = 8,000 rows)
	// in sorted organization_id order with all 5 current allowlisted target_type values.
	orgs := []string{f.orgID, otherOrgs[0], otherOrgs[1], otherOrgs[2]}
	slices.Sort(orgs)
	fOrgIdx := slices.Index(orgs, f.orgID) + 1
	fOrgPrefix := fmt.Sprintf("019b%04x-", fOrgIdx)

	base := time.Date(2026, 12, 1, 0, 0, 0, 0, time.UTC)
	targetEP := "22222222-0000-4000-8000-000000000001"
	for i, org := range orgs {
		orgPrefix := fmt.Sprintf("019b%04x-0000-7000-8000-", i+1)
		if _, err := f.pool.Exec(context.Background(),
			`INSERT INTO audit_logs
			     (id, organization_id, actor_type, actor_id, action, target_type, target_id, ip, user_agent, metadata, occurred_at)
			 SELECT
			     ($2::text || lpad(to_hex(g), 12, '0'))::uuid,
			     $1::uuid,
			     CASE WHEN g % 7 = 0 THEN 'system' ELSE 'api_key' END,
			     CASE
			         WHEN g % 7 = 0 THEN NULL
			         ELSE ('11111111-0000-4000-8000-' || lpad(to_hex((g % 10) + 1), 12, '0'))::uuid
			     END,
			     CASE
			         WHEN g % 100 = 3 THEN 'apikey.revoked'
			         WHEN g % 5 = 0 THEN 'endpoint.updated'
			         WHEN g % 5 = 1 THEN 'subscription.created'
			         WHEN g % 5 = 2 THEN 'organization_subscription.updated'
			         WHEN g % 5 = 3 THEN 'apikey.created'
			         ELSE 'delivery.retried'
			     END,
			     CASE g % 5
			         WHEN 0 THEN 'endpoint'
			         WHEN 1 THEN 'endpoint_subscription'
			         WHEN 2 THEN 'organization_subscription'
			         WHEN 3 THEN 'api_key'
			         ELSE 'delivery'
			     END,
			     CASE
			         WHEN g % 25 = 0 THEN $3::uuid
			         ELSE ('22222222-0000-4000-8000-' || lpad(to_hex((g % 50) + 2), 12, '0'))::uuid
			     END,
			     ('203.0.113.' || ((g % 250) + 1)::text)::inet,
			     'hookflow-admin-cli/1.0 (explain-fixture-agent-padding-for-realistic-heap-width)',
			     jsonb_build_object('seq', g, 'field', 'enabled', 'source', 'explain-fixture'),
			     $4::timestamptz + (g * interval '1 second')
			 FROM generate_series(1, 2000) AS g`,
			org, orgPrefix, targetEP, base,
		); err != nil {
			t.Fatalf("seed explain fixture for org %d: %v", i+1, err)
		}
	}
	if _, err := f.pool.Exec(context.Background(), `ANALYZE audit_logs`); err != nil {
		t.Fatalf("ANALYZE audit_logs: %v", err)
	}

	ctx := context.Background()
	explainPlan := func(sqlText string, args ...any) string {
		rows, qErr := f.pool.Query(ctx, sqlText, args...)
		if qErr != nil {
			t.Fatalf("EXPLAIN failed for %s: %v", sqlText, qErr)
		}
		defer rows.Close()
		var lines []string
		for rows.Next() {
			var line string
			if scanErr := rows.Scan(&line); scanErr != nil {
				t.Fatalf("scan EXPLAIN line: %v", scanErr)
			}
			lines = append(lines, line)
		}
		if rowsErr := rows.Err(); rowsErr != nil {
			t.Fatalf("EXPLAIN rows err: %v", rowsErr)
		}
		return strings.Join(lines, "\n")
	}

	// Exact production 10-column projection from internal/modules/audit/read.go without artificial planner settings.
	const prodAuditSelect = `SELECT a.id::text, a.actor_type, a.actor_id::text, a.action,
		a.target_type, a.target_id::text, host(a.ip), a.user_agent, a.metadata, a.occurred_at
		FROM audit_logs a
		WHERE a.organization_id = $1::uuid`
	const (
		explainP1 = "EXPLAIN (FORMAT TEXT) " + prodAuditSelect +
			" AND (a.occurred_at, a.id) < ($2::timestamptz, $3::uuid) ORDER BY a.occurred_at DESC, a.id DESC LIMIT $4"
		explainP2 = "EXPLAIN (FORMAT TEXT) " + prodAuditSelect +
			" AND a.action = $2::text AND (a.occurred_at, a.id) < ($3::timestamptz, $4::uuid) ORDER BY a.occurred_at DESC, a.id DESC LIMIT $5"
		explainP3 = "EXPLAIN (FORMAT TEXT) " + prodAuditSelect +
			" AND a.target_type = $2::text AND a.target_id = $3::uuid AND (a.occurred_at, a.id) < ($4::timestamptz, $5::uuid) ORDER BY a.occurred_at DESC, a.id DESC LIMIT $6"
		explainP4 = "EXPLAIN (FORMAT TEXT) " + prodAuditSelect +
			" AND a.target_type = $2::text AND (a.occurred_at, a.id) < ($3::timestamptz, $4::uuid) ORDER BY a.occurred_at DESC, a.id DESC LIMIT $5"
	)

	cursorTime := base.Add(1600 * time.Second)
	cursorID := fmt.Sprintf("019b%04x-0000-7000-8000-%012x", fOrgIdx, 1600)

	cases := []struct {
		name           string
		explainSQL     string
		args           []any
		wantIndex      string
		allowedIndexes []string
		forbidIndexes  []string
		forbidSort     bool
	}{
		{
			name:          "P1 timeline keyset",
			explainSQL:    explainP1,
			args:          []any{f.orgID, cursorTime, cursorID, 51},
			wantIndex:     "idx_audit_org_occurred_id",
			forbidIndexes: []string{"idx_audit_action", "idx_audit_target"},
			forbidSort:    true,
		},
		{
			name:          "P2 action keyset",
			explainSQL:    explainP2,
			args:          []any{f.orgID, "apikey.revoked", cursorTime, cursorID, 51},
			wantIndex:     "idx_audit_org_action_occurred",
			forbidIndexes: []string{"idx_audit_action", "idx_audit_target"},
			forbidSort:    true,
		},
		{
			name:          "P3 target_type and target_id keyset",
			explainSQL:    explainP3,
			args:          []any{f.orgID, audit.TargetEndpoint, targetEP, cursorTime, cursorID, 51},
			wantIndex:     "idx_audit_org_target_occurred",
			forbidIndexes: []string{"idx_audit_action", "idx_audit_target"},
			forbidSort:    true,
		},
		{
			name:           "P4 target_type only keyset",
			explainSQL:     explainP4,
			args:           []any{f.orgID, audit.TargetEndpoint, cursorTime, cursorID, 51},
			allowedIndexes: []string{"idx_audit_org_occurred_id", "idx_audit_org_time"},
			forbidIndexes:  []string{"idx_audit_target", "idx_audit_action", "idx_audit_org_target_occurred"},
		},
	}

	for _, tc := range cases {
		plan := explainPlan(tc.explainSQL, tc.args...)
		t.Logf("%s plan:\n%s", tc.name, plan)
		if tc.wantIndex != "" && !strings.Contains(plan, tc.wantIndex) {
			t.Fatalf("%s plan did not use %s:\n%s", tc.name, tc.wantIndex, plan)
		}
		for _, badIdx := range tc.forbidIndexes {
			if strings.Contains(plan, badIdx) {
				t.Fatalf("%s plan used forbidden index %s:\n%s", tc.name, badIdx, plan)
			}
		}
		if len(tc.allowedIndexes) > 0 && (strings.Contains(plan, "Index Scan") || strings.Contains(plan, "Index Only Scan") || strings.Contains(plan, "Bitmap Index Scan")) {
			matched := false
			for _, okIdx := range tc.allowedIndexes {
				if strings.Contains(plan, okIdx) {
					matched = true
					break
				}
			}
			if !matched {
				t.Fatalf("%s index plan did not use any allowed index (%v):\n%s", tc.name, tc.allowedIndexes, plan)
			}
		}
		if tc.forbidSort || (len(tc.allowedIndexes) > 0 && strings.Contains(plan, "idx_audit_org_occurred_id") && !strings.Contains(plan, "Bitmap Index Scan")) {
			if strings.Contains(plan, "Sort  (") || strings.Contains(plan, "Incremental Sort") {
				t.Fatalf("%s plan unexpectedly required a sort node:\n%s", tc.name, plan)
			}
		}
	}

	// 3. Execute the production query helper on the multi-org fixture and verify org isolation and host(ip).
	checkListPage := func(name string, filter audit.Filter, limit int, checkEntry func(audit.Entry)) {
		t.Helper()
		entries, hasMore, err := audit.ListPage(ctx, f.pool, f.orgID, filter, &cursorTime, cursorID, limit)
		if err != nil {
			t.Fatalf("%s audit.ListPage error: %v", name, err)
		}
		if len(entries) != limit || !hasMore {
			t.Fatalf("%s ListPage got len=%d hasMore=%t, want len=%d hasMore=true", name, len(entries), hasMore, limit)
		}
		for i, entry := range entries {
			if !strings.HasPrefix(entry.ID, fOrgPrefix) {
				t.Fatalf("%s entry[%d] id=%s leaked from another organization (want prefix %s)", name, i, entry.ID, fOrgPrefix)
			}
			if entry.IP == nil || strings.Contains(*entry.IP, "/") {
				t.Fatalf("%s entry[%d] ip=%v, want non-nil host notation without CIDR", name, i, entry.IP)
			}
			checkEntry(entry)
		}
	}

	checkListPage("P2 action filter", audit.Filter{Action: "apikey.revoked"}, 10, func(e audit.Entry) {
		if e.Action != "apikey.revoked" {
			t.Fatalf("unexpected action %q", e.Action)
		}
	})
	checkListPage("P3 target filter", audit.Filter{TargetType: audit.TargetEndpoint, TargetID: targetEP}, 50, func(e audit.Entry) {
		if e.TargetType == nil || *e.TargetType != audit.TargetEndpoint || e.TargetID == nil || *e.TargetID != targetEP {
			t.Fatalf("unexpected target (%v, %v)", e.TargetType, e.TargetID)
		}
	})
	checkListPage("P4 target_type filter", audit.Filter{TargetType: audit.TargetEndpoint}, 50, func(e audit.Entry) {
		if e.TargetType == nil || *e.TargetType != audit.TargetEndpoint {
			t.Fatalf("unexpected target_type %v", e.TargetType)
		}
	})
}
