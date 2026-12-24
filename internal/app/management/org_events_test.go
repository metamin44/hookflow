package management

import (
	"bytes"
	"context"
	"crypto/rand"
	"encoding/json"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"

	eventapp "github.com/metamin44/hookflow/internal/app/event"
	"github.com/metamin44/hookflow/internal/modules/apikey"
	"github.com/metamin44/hookflow/internal/modules/history"
	"github.com/metamin44/hookflow/internal/modules/membership"
	"github.com/metamin44/hookflow/internal/modules/organization"
	"github.com/metamin44/hookflow/internal/modules/session"
	"github.com/metamin44/hookflow/internal/modules/user"
	"github.com/metamin44/hookflow/internal/platform/config"
	"github.com/metamin44/hookflow/internal/platform/observability"
)

const (
	testEventA2 = "0194f474-7f65-7b4d-a9a7-6f59e0d3e103"
)

type orgEventsTestDB struct {
	sessions        map[string]*session.AuthRecord
	memberships     map[string]membership.AuthMembership
	eventListRows   map[string][][]any
	eventDetailRows map[string][]any
	eventDeliveries map[string][][]any
	queriedOrgIDs   []string
	queriedFilters  [][]any
	fixedNow        time.Time
}

func (db *orgEventsTestDB) BeginTx(context.Context, pgx.TxOptions) (pgx.Tx, error) {
	return &orgDeliveryTestTx{}, nil
}

func (db *orgEventsTestDB) Exec(context.Context, string, ...any) (pgconn.CommandTag, error) {
	return pgconn.CommandTag{}, nil
}

func (db *orgEventsTestDB) QueryRow(_ context.Context, sql string, args ...any) pgx.Row {
	switch {
	case strings.Contains(sql, "FROM user_sessions"):
		var hashKey string
		switch h := args[0].(type) {
		case []byte:
			hashKey = string(h)
		case string:
			hashKey = h
		}
		r, ok := db.sessions[hashKey]
		if !ok || r == nil {
			return errPgRow{err: pgx.ErrNoRows}
		}
		return fnPgRow{scan: func(dest ...any) error {
			*dest[0].(*string) = r.ID
			*dest[1].(*string) = r.UserID
			*dest[2].(**string) = r.ActiveOrganizationID
			*dest[3].(**string) = r.IP
			*dest[4].(**string) = r.UserAgent
			*dest[5].(*time.Time) = r.CreatedAt
			*dest[6].(*time.Time) = r.LastSeenAt
			*dest[7].(*time.Time) = r.IdleExpiresAt
			*dest[8].(*time.Time) = r.AbsoluteExpiresAt
			*dest[9].(**time.Time) = r.RevokedAt
			*dest[10].(*string) = r.UserEmail
			*dest[11].(*string) = r.UserName
			*dest[12].(*string) = r.UserStatus
			return nil
		}}

	case strings.Contains(sql, "FROM organization_members"):
		orgID, _ := args[0].(string)
		m, ok := db.memberships[orgID]
		if !ok {
			return errPgRow{err: pgx.ErrNoRows}
		}
		return fnPgRow{scan: func(dest ...any) error {
			*dest[0].(*string) = m.MemberID
			*dest[1].(*string) = m.OrganizationID
			*dest[2].(*string) = m.OrganizationStatus
			*dest[3].(*string) = m.Role
			return nil
		}}

	case strings.Contains(sql, "FROM events e") && strings.Contains(sql, "e.payload"):
		orgID, _ := args[0].(string)
		eventID, _ := args[1].(string)
		db.queriedOrgIDs = append(db.queriedOrgIDs, orgID)
		row, ok := db.eventDetailRows[orgID+"|"+eventID]
		if !ok {
			return errPgRow{err: pgx.ErrNoRows}
		}
		return fakeRow{values: row}
	}
	return errPgRow{err: pgx.ErrNoRows}
}

func (db *orgEventsTestDB) Query(_ context.Context, sql string, args ...any) (pgx.Rows, error) {
	orgID, _ := args[0].(string)
	db.queriedOrgIDs = append(db.queriedOrgIDs, orgID)

	switch {
	case strings.Contains(sql, "FROM events e"):
		db.queriedFilters = append(db.queriedFilters, append([]any(nil), args...))
		allRows := db.eventListRows[orgID]
		typeFilter, _ := args[1].(string)
		var afterTime *time.Time
		switch v := args[5].(type) {
		case time.Time:
			afterTime = &v
		case *time.Time:
			afterTime = v
		}
		afterID, _ := args[6].(string)
		limit, _ := args[7].(int)

		var filtered [][]any
		for _, row := range allRows {
			rowID := row[0].(string)
			rowType := row[1].(string)
			rowTime := row[2].(time.Time)
			if typeFilter != "" && rowType != typeFilter {
				continue
			}
			if afterTime != nil {
				if rowTime.After(*afterTime) || (rowTime.Equal(*afterTime) && rowID >= afterID) {
					continue
				}
			}
			filtered = append(filtered, row)
			if limit > 0 && len(filtered) >= limit {
				break
			}
		}
		return &deliveryRowsStub{rows: filtered}, nil

	case strings.Contains(sql, "FROM deliveries d") && strings.Contains(sql, "d.event_id = $2::uuid"):
		eventID, _ := args[1].(string)
		return &deliveryRowsStub{rows: db.eventDeliveries[orgID+"|"+eventID]}, nil
	}
	return &deliveryRowsStub{}, nil
}

func makeEventSummaryRow(id, eventType string, receivedAt time.Time) []any {
	return []any{
		id, eventType, receivedAt, receivedAt,
		1, 1, 0, 0, 0, 0, 1, 0,
	}
}

func makeEventDetailRow(id, eventType string, receivedAt time.Time, payloadJSON string, destinationCount int) []any {
	base := makeEventSummaryRow(id, eventType, receivedAt)
	return append(base, []byte(payloadJSON), destinationCount)
}

type orgEventsFixture struct {
	handler         *Handler
	db              *orgEventsTestDB
	sessTok         string
	sessTok2        string
	apiKeyOrgA      string
	apiKeyWriteOnly string
	metrics         *observability.Metrics
	logBuf          *bytes.Buffer
	acceptor        *stubAcceptor
	fixedNow        time.Time
}

func newOrgEventsFixture(t *testing.T, activeSessionOrg *string, orgARole string, limiterCfg *config.APIRateLimit) *orgEventsFixture {
	t.Helper()
	now := time.Date(2026, 12, 12, 15, 0, 0, 0, time.UTC)

	rawSessTok, hash1, err := session.Generate(rand.Reader)
	if err != nil {
		t.Fatalf("session.Generate(1) = %v", err)
	}
	rawSessTok2, hash2, err := session.Generate(rand.Reader)
	if err != nil {
		t.Fatalf("session.Generate(2) = %v", err)
	}

	rawKeyA, prefixA, err := apikey.Generate(rand.Reader)
	if err != nil {
		t.Fatalf("apikey.Generate(A) = %v", err)
	}
	keyHashA := hashedToken(t, rawKeyA)
	rawKeyWriteOnly, prefixWriteOnly, err := apikey.Generate(rand.Reader)
	if err != nil {
		t.Fatalf("apikey.Generate(writeOnly) = %v", err)
	}
	keyHashWriteOnly := hashedToken(t, rawKeyWriteOnly)

	sess1 := &session.AuthRecord{
		ID:                   testSessionID,
		UserID:               testUserID,
		ActiveOrganizationID: activeSessionOrg,
		CreatedAt:            now.Add(-time.Hour),
		LastSeenAt:           now.Add(-time.Minute),
		IdleExpiresAt:        now.Add(time.Hour),
		AbsoluteExpiresAt:    now.Add(24 * time.Hour),
		UserEmail:            "dev@example.test",
		UserName:             "Dev User",
		UserStatus:           user.StatusActive,
	}
	sess2 := &session.AuthRecord{
		ID:                   "0194f474-7f65-7b4d-a9a7-6f59e0d3e002",
		UserID:               testUserID,
		ActiveOrganizationID: activeSessionOrg,
		CreatedAt:            now.Add(-30 * time.Minute),
		LastSeenAt:           now.Add(-time.Minute),
		IdleExpiresAt:        now.Add(time.Hour),
		AbsoluteExpiresAt:    now.Add(24 * time.Hour),
		UserEmail:            "dev@example.test",
		UserName:             "Dev User",
		UserStatus:           user.StatusActive,
	}

	db := &orgEventsTestDB{
		fixedNow: now,
		sessions: map[string]*session.AuthRecord{
			string(hash1): sess1,
			string(hash2): sess2,
		},
		memberships: map[string]membership.AuthMembership{
			testOrgA: {
				MemberID:           "0194f474-7f65-7b4d-a9a7-6f59e0d3b001",
				OrganizationID:     testOrgA,
				OrganizationStatus: organization.StatusActive,
				Role:               orgARole,
			},
			testOrgB: {
				MemberID:           "0194f474-7f65-7b4d-a9a7-6f59e0d3b002",
				OrganizationID:     testOrgB,
				OrganizationStatus: organization.StatusActive,
				Role:               membership.RoleOwner,
			},
		},
		eventListRows: map[string][][]any{
			testOrgA: {
				makeEventSummaryRow(testEventA, "order.created", now),
				makeEventSummaryRow(testEventA2, "order.paid", now.Add(-time.Minute)),
			},
			testOrgB: {
				makeEventSummaryRow(testEventB, "invoice.paid", now),
			},
		},
		eventDetailRows: map[string][]any{
			testOrgA + "|" + testEventA: makeEventDetailRow(testEventA, "order.created", now, `{"order_id":"ord_org_a","amount":4200}`, 1),
			testOrgB + "|" + testEventB: makeEventDetailRow(testEventB, "invoice.paid", now, `{"invoice_id":"inv_org_b"}`, 1),
		},
		eventDeliveries: map[string][][]any{
			testOrgA + "|" + testEventA: {
				makeDeliverySummaryRow(testDeliveryA, testEventA, testEndpointA, "failed", now),
			},
			testOrgB + "|" + testEventB: {
				makeDeliverySummaryRow(testDeliveryB, testEventB, testEndpointA, "succeeded", now),
			},
		},
	}

	var logBuf bytes.Buffer
	logger := slog.New(slog.NewJSONHandler(&logBuf, nil))

	svc, err := NewService(db, stubManagementProvider{}, 100, logger, rand.Reader)
	if err != nil {
		t.Fatalf("NewService() = %v", err)
	}

	keyStore := &multiKeyQuerier{
		records: map[string]apikey.AuthRecord{
			prefixA: {
				ID:                 "0194f474-7f65-7b4d-a9a7-6f59e0d39011",
				OrganizationID:     testOrgA,
				Name:               "Org A Events Key",
				KeyPrefix:          prefixA,
				SecretHash:         keyHashA,
				HashAlgorithm:      "argon2id",
				Scopes:             []string{apikey.ScopeDeliveriesRead, apikey.ScopeEventsWrite},
				CreatedAt:          now.Add(-time.Hour),
				OrganizationStatus: organization.StatusActive,
			},
			prefixWriteOnly: {
				ID:                 "0194f474-7f65-7b4d-a9a7-6f59e0d39012",
				OrganizationID:     testOrgA,
				Name:               "Org A Ingest Only Key",
				KeyPrefix:          prefixWriteOnly,
				SecretHash:         keyHashWriteOnly,
				HashAlgorithm:      "argon2id",
				Scopes:             []string{apikey.ScopeEventsWrite},
				CreatedAt:          now.Add(-time.Hour),
				OrganizationStatus: organization.StatusActive,
			},
		},
	}
	auth, err := NewAuthenticator(keyStore, apikey.NewVerifier())
	if err != nil {
		t.Fatalf("NewAuthenticator() = %v", err)
	}
	auth.now = func() time.Time { return now }

	acceptor := &stubAcceptor{
		result: eventapp.Result{
			EventID:          testEventA,
			DestinationCount: 1,
			ReceivedAt:       now,
		},
	}
	metrics := observability.New()
	h, err := NewHandler(svc, auth, acceptor, logger)
	if err != nil {
		t.Fatalf("NewHandler() = %v", err)
	}
	h.SetMetrics(metrics)
	if limiterCfg != nil {
		limiter := NewRateLimiter(*limiterCfg, metrics)
		limiter.now = func() time.Time { return now }
		h.SetRateLimiter(limiter)
	}

	sa, err := NewSessionAuthenticator(db, SessionConfig{
		CookieInsecureDev: true,
		IdleTTL:           time.Hour,
		AbsoluteTTL:       24 * time.Hour,
		MaxActive:         5,
	}, metrics)
	if err != nil {
		t.Fatalf("NewSessionAuthenticator() = %v", err)
	}
	sa.now = func() time.Time { return now }
	h.SetSessionAuthenticator(sa)

	return &orgEventsFixture{
		handler:         h,
		db:              db,
		sessTok:         rawSessTok,
		sessTok2:        rawSessTok2,
		apiKeyOrgA:      rawKeyA,
		apiKeyWriteOnly: rawKeyWriteOnly,
		metrics:         metrics,
		logBuf:          &logBuf,
		acceptor:        acceptor,
		fixedNow:        now,
	}
}

type multiKeyQuerier struct {
	records map[string]apikey.AuthRecord
}

func (m *multiKeyQuerier) Query(context.Context, string, ...any) (pgx.Rows, error) {
	return &deliveryRowsStub{}, nil
}

func (m *multiKeyQuerier) QueryRow(_ context.Context, _ string, args ...any) pgx.Row {
	prefix, _ := args[0].(string)
	rec, ok := m.records[prefix]
	if !ok {
		return errPgRow{err: pgx.ErrNoRows}
	}
	return fakeRow{values: []any{
		rec.ID, rec.OrganizationID, rec.Name, rec.KeyPrefix,
		rec.SecretHash, rec.HashAlgorithm, rec.Scopes,
		rec.LastUsedAt, rec.ExpiresAt, rec.RevokedAt,
		rec.CreatedByUserID, rec.RevokedByUserID, rec.CreatedAt,
		rec.OrganizationStatus,
	}}
}

func TestOrgScopedEventsCookieCrossTabIsolationAndAuth(t *testing.T) {
	// Shared cookie session has active_organization_id = Org B (owner), while
	// Tab A requests /v1/organizations/{Org A}/events* where the user is viewer.
	activeOrgB := testOrgB
	fx := newOrgEventsFixture(t, &activeOrgB, membership.RoleViewer, nil)

	// 1. Scoped list binds strictly to Org A despite session.active_organization_id == Org B.
	reqList := httptest.NewRequest(http.MethodGet, "http://api.example.test/v1/organizations/"+testOrgA+"/events", nil)
	reqList.AddCookie(&http.Cookie{Name: devSessionCookieName, Value: fx.sessTok})
	recList := httptest.NewRecorder()
	fx.handler.ServeHTTP(recList, reqList)
	if recList.Code != http.StatusOK {
		t.Fatalf("GET org A events = (%d, %s), want 200", recList.Code, recList.Body.String())
	}
	if recList.Header().Get("Cache-Control") != "no-store" || recList.Header().Get(RequestIDHeader) == "" {
		t.Fatalf("unexpected headers: Cache-Control=%q X-Request-Id=%q", recList.Header().Get("Cache-Control"), recList.Header().Get(RequestIDHeader))
	}
	var listResp eventsListResponse
	if err := json.Unmarshal(recList.Body.Bytes(), &listResp); err != nil {
		t.Fatalf("decode events list: %v", err)
	}
	if len(listResp.Events) != 2 || listResp.Events[0].ID != testEventA || listResp.Events[1].ID != testEventA2 {
		t.Fatalf("unexpected org A events = %+v", listResp.Events)
	}
	if strings.Contains(recList.Body.String(), testEventB) || strings.Contains(recList.Body.String(), "ord_org_a") {
		t.Fatalf("Org B event or payload leaked into list response: %s", recList.Body.String())
	}

	// 2. Scoped detail binds strictly to Org A and preserves payload + inline deliveries intact.
	reqDetail := httptest.NewRequest(http.MethodGet, "http://api.example.test/v1/organizations/"+testOrgA+"/events/"+testEventA, nil)
	reqDetail.AddCookie(&http.Cookie{Name: devSessionCookieName, Value: fx.sessTok})
	recDetail := httptest.NewRecorder()
	fx.handler.ServeHTTP(recDetail, reqDetail)
	if recDetail.Code != http.StatusOK {
		t.Fatalf("GET org A event detail = (%d, %s), want 200", recDetail.Code, recDetail.Body.String())
	}
	var detail history.EventDetail
	if err := json.Unmarshal(recDetail.Body.Bytes(), &detail); err != nil {
		t.Fatalf("decode event detail: %v", err)
	}
	if detail.ID != testEventA || detail.DestinationCount != 1 || len(detail.Deliveries) != 1 || detail.Deliveries[0].ID != testDeliveryA {
		t.Fatalf("unexpected event detail = %+v", detail)
	}
	if string(detail.Payload) != `{"order_id":"ord_org_a","amount":4200}` {
		t.Fatalf("event detail payload = %s, want untouched original JSON", string(detail.Payload))
	}

	// 3. Changing active_organization_id to nil or switching orgs does NOT alter scoped Org A requests.
	for _, s := range fx.db.sessions {
		s.ActiveOrganizationID = nil
	}
	reqNoActive := httptest.NewRequest(http.MethodGet, "http://api.example.test/v1/organizations/"+testOrgA+"/events/"+testEventA, nil)
	reqNoActive.AddCookie(&http.Cookie{Name: devSessionCookieName, Value: fx.sessTok})
	recNoActive := httptest.NewRecorder()
	fx.handler.ServeHTTP(recNoActive, reqNoActive)
	if recNoActive.Code != http.StatusOK {
		t.Fatalf("GET org A event with nil active org = (%d, %s), want 200", recNoActive.Code, recNoActive.Body.String())
	}

	// 4. Suspended and archived organizations retain read access for Events.
	for _, status := range []string{organization.StatusSuspended, organization.StatusArchived} {
		m := fx.db.memberships[testOrgA]
		m.OrganizationStatus = status
		fx.db.memberships[testOrgA] = m
		req := httptest.NewRequest(http.MethodGet, "http://api.example.test/v1/organizations/"+testOrgA+"/events", nil)
		req.AddCookie(&http.Cookie{Name: devSessionCookieName, Value: fx.sessTok})
		rec := httptest.NewRecorder()
		fx.handler.ServeHTTP(rec, req)
		if rec.Code != http.StatusOK {
			t.Fatalf("GET org A events (%s) = (%d, %s), want 200", status, rec.Code, rec.Body.String())
		}
	}

	// 5. Non-member org (Org C), non-canonical org UUID, and invalid event UUID return non-disclosing 404.
	for _, path := range []string{
		"/v1/organizations/" + testOrgC + "/events",
		"/v1/organizations/" + testOrgC + "/events/" + testEventA,
		"/v1/organizations/" + strings.ToUpper(testOrgA) + "/events",
		"/v1/organizations/not-a-uuid/events",
		"/v1/organizations/" + testOrgA + "/events/not-a-uuid",
		"/v1/organizations/" + testOrgA + "/events/" + strings.ToUpper(testEventA),
		"/v1/organizations/" + testOrgA + "/events/" + testEventB, // event belongs to Org B, not Org A
	} {
		req := httptest.NewRequest(http.MethodGet, "http://api.example.test"+path, nil)
		req.AddCookie(&http.Cookie{Name: devSessionCookieName, Value: fx.sessTok})
		rec := httptest.NewRecorder()
		fx.handler.ServeHTTP(rec, req)
		if rec.Code != http.StatusNotFound || !strings.Contains(rec.Body.String(), "not_found") {
			t.Fatalf("GET %s = (%d, %s), want 404 not_found", path, rec.Code, rec.Body.String())
		}
	}

	// 6. Live authoritative authorization: unknown role fails closed with 403; revoked membership returns 404.
	fx.db.memberships[testOrgA] = membership.AuthMembership{
		MemberID:           "0194f474-7f65-7b4d-a9a7-6f59e0d3b001",
		OrganizationID:     testOrgA,
		OrganizationStatus: organization.StatusActive,
		Role:               "unrecognized_role",
	}
	reqBadRole := httptest.NewRequest(http.MethodGet, "http://api.example.test/v1/organizations/"+testOrgA+"/events", nil)
	reqBadRole.AddCookie(&http.Cookie{Name: devSessionCookieName, Value: fx.sessTok})
	recBadRole := httptest.NewRecorder()
	fx.handler.ServeHTTP(recBadRole, reqBadRole)
	if recBadRole.Code != http.StatusForbidden || !strings.Contains(recBadRole.Body.String(), "insufficient_scope") {
		t.Fatalf("unknown role GET org A events = (%d, %s), want 403 insufficient_scope", recBadRole.Code, recBadRole.Body.String())
	}

	delete(fx.db.memberships, testOrgA)
	reqRemoved := httptest.NewRequest(http.MethodGet, "http://api.example.test/v1/organizations/"+testOrgA+"/events", nil)
	reqRemoved.AddCookie(&http.Cookie{Name: devSessionCookieName, Value: fx.sessTok})
	recRemoved := httptest.NewRecorder()
	fx.handler.ServeHTTP(recRemoved, reqRemoved)
	if recRemoved.Code != http.StatusNotFound || !strings.Contains(recRemoved.Body.String(), "not_found") {
		t.Fatalf("removed member GET org A events = (%d, %s), want 404 not_found", recRemoved.Code, recRemoved.Body.String())
	}
}

func TestOrgScopedAndLegacyEventsBearerAndPOSTCompatibility(t *testing.T) {
	activeOrgB := testOrgB
	fx := newOrgEventsFixture(t, &activeOrgB, membership.RoleMember, nil)

	// 1. Valid Bearer key for Org A succeeds on both org-scoped and legacy top-level GET routes.
	for _, path := range []string{
		"/v1/organizations/" + testOrgA + "/events",
		"/v1/organizations/" + testOrgA + "/events/" + testEventA,
		eventsPath,
		eventsPath + "/" + testEventA,
	} {
		req := httptest.NewRequest(http.MethodGet, "http://api.example.test"+path, nil)
		req.Header.Set("Authorization", "Bearer "+fx.apiKeyOrgA)
		rec := httptest.NewRecorder()
		fx.handler.ServeHTTP(rec, req)
		if rec.Code != http.StatusOK {
			t.Fatalf("Bearer Org A GET %s = (%d, %s), want 200", path, rec.Code, rec.Body.String())
		}
	}

	// 2. Bearer API key without deliveries:read returns 403 insufficient_scope on scoped and legacy GET routes.
	for _, path := range []string{
		"/v1/organizations/" + testOrgA + "/events",
		"/v1/organizations/" + testOrgA + "/events/" + testEventA,
		eventsPath,
		eventsPath + "/" + testEventA,
	} {
		req := httptest.NewRequest(http.MethodGet, "http://api.example.test"+path, nil)
		req.Header.Set("Authorization", "Bearer "+fx.apiKeyWriteOnly)
		rec := httptest.NewRecorder()
		fx.handler.ServeHTTP(rec, req)
		if rec.Code != http.StatusForbidden || !strings.Contains(rec.Body.String(), "insufficient_scope") {
			t.Fatalf("write-only key GET %s = (%d, %s), want 403 insufficient_scope", path, rec.Code, rec.Body.String())
		}
	}

	// 3. Cross-organization Bearer key mismatch on scoped routes returns non-disclosing 404.
	for _, path := range []string{
		"/v1/organizations/" + testOrgB + "/events",
		"/v1/organizations/" + testOrgB + "/events/" + testEventB,
	} {
		req := httptest.NewRequest(http.MethodGet, "http://api.example.test"+path, nil)
		req.Header.Set("Authorization", "Bearer "+fx.apiKeyOrgA)
		rec := httptest.NewRecorder()
		fx.handler.ServeHTTP(rec, req)
		if rec.Code != http.StatusNotFound || !strings.Contains(rec.Body.String(), "not_found") {
			t.Fatalf("cross-tenant Bearer GET %s = (%d, %s), want 404 not_found", path, rec.Code, rec.Body.String())
		}
	}

	// 4. POST /v1/events remains unchanged: Bearer with events:write succeeds (202); Cookie rejected (403 api_key_required).
	reqPostBearer := httptest.NewRequest(http.MethodPost, "http://api.example.test/v1/events",
		strings.NewReader(`{"event_type":"order.created","payload":{"ok":true}}`))
	reqPostBearer.Header.Set("Authorization", "Bearer "+fx.apiKeyWriteOnly)
	reqPostBearer.Header.Set("Idempotency-Key", "idem-post-1")
	reqPostBearer.Header.Set("Content-Type", "application/json")
	recPostBearer := httptest.NewRecorder()
	fx.handler.ServeHTTP(recPostBearer, reqPostBearer)
	if recPostBearer.Code != http.StatusAccepted {
		t.Fatalf("Bearer POST /v1/events = (%d, %s), want 202", recPostBearer.Code, recPostBearer.Body.String())
	}

	reqPostCookie := httptest.NewRequest(http.MethodPost, "http://api.example.test/v1/events",
		strings.NewReader(`{"event_type":"order.created","payload":{"ok":true}}`))
	reqPostCookie.Header.Set("Origin", "http://api.example.test")
	reqPostCookie.Header.Set("Idempotency-Key", "idem-post-cookie")
	reqPostCookie.AddCookie(&http.Cookie{Name: devSessionCookieName, Value: fx.sessTok})
	recPostCookie := httptest.NewRecorder()
	fx.handler.ServeHTTP(recPostCookie, reqPostCookie)
	if recPostCookie.Code != http.StatusForbidden || !strings.Contains(recPostCookie.Body.String(), "api_key_required") {
		t.Fatalf("Cookie POST /v1/events = (%d, %s), want 403 api_key_required", recPostCookie.Code, recPostCookie.Body.String())
	}
}

func TestLegacyEventsCookieRejectionAndAuthPrecedence(t *testing.T) {
	activeOrgB := testOrgB
	fx := newOrgEventsFixture(t, &activeOrgB, membership.RoleOwner, nil)

	legacyPaths := []string{
		eventsPath,
		eventsPath + "/" + testEventA,
	}

	// 1. Valid Cookie session is rejected with 403 api_key_required on both legacy GET routes.
	for _, path := range legacyPaths {
		req := httptest.NewRequest(http.MethodGet, "http://api.example.test"+path, nil)
		req.AddCookie(&http.Cookie{Name: devSessionCookieName, Value: fx.sessTok})
		rec := httptest.NewRecorder()
		fx.handler.ServeHTTP(rec, req)
		if rec.Code != http.StatusForbidden || !strings.Contains(rec.Body.String(), "api_key_required") {
			t.Fatalf("cookie GET %s = (%d, %s), want 403 api_key_required", path, rec.Code, rec.Body.String())
		}
	}

	// Valid Cookie session with no active organization still returns 403 api_key_required (not no_active_organization).
	for _, s := range fx.db.sessions {
		s.ActiveOrganizationID = nil
	}
	for _, path := range legacyPaths {
		req := httptest.NewRequest(http.MethodGet, "http://api.example.test"+path, nil)
		req.AddCookie(&http.Cookie{Name: devSessionCookieName, Value: fx.sessTok})
		rec := httptest.NewRecorder()
		fx.handler.ServeHTTP(rec, req)
		if rec.Code != http.StatusForbidden || !strings.Contains(rec.Body.String(), "api_key_required") {
			t.Fatalf("cookie (no active org) GET %s = (%d, %s), want 403 api_key_required", path, rec.Code, rec.Body.String())
		}
	}

	// 2. Malformed or expired Cookie preserves 401 invalid_session (must NOT become 403 api_key_required).
	for _, path := range legacyPaths {
		reqMalformed := httptest.NewRequest(http.MethodGet, "http://api.example.test"+path, nil)
		reqMalformed.AddCookie(&http.Cookie{Name: devSessionCookieName, Value: "not-a-valid-session-token"})
		recMalformed := httptest.NewRecorder()
		fx.handler.ServeHTTP(recMalformed, reqMalformed)
		if recMalformed.Code != http.StatusUnauthorized || !strings.Contains(recMalformed.Body.String(), "invalid_session") {
			t.Fatalf("malformed cookie GET %s = (%d, %s), want 401 invalid_session", path, recMalformed.Code, recMalformed.Body.String())
		}
	}

	// Expired session cookie also preserves 401 invalid_session.
	for _, s := range fx.db.sessions {
		s.IdleExpiresAt = fx.fixedNow.Add(-time.Minute)
	}
	for _, path := range legacyPaths {
		reqExpired := httptest.NewRequest(http.MethodGet, "http://api.example.test"+path, nil)
		reqExpired.AddCookie(&http.Cookie{Name: devSessionCookieName, Value: fx.sessTok})
		recExpired := httptest.NewRecorder()
		fx.handler.ServeHTTP(recExpired, reqExpired)
		if recExpired.Code != http.StatusUnauthorized || !strings.Contains(recExpired.Body.String(), "invalid_session") {
			t.Fatalf("expired cookie GET %s = (%d, %s), want 401 invalid_session", path, recExpired.Code, recExpired.Body.String())
		}
	}

	// 3. Ambiguous credentials (Authorization header + session cookie) preserve 401 ambiguous_credentials
	//    on BOTH legacy and organization-scoped routes.
	for _, path := range []string{
		eventsPath,
		eventsPath + "/" + testEventA,
		"/v1/organizations/" + testOrgA + "/events",
		"/v1/organizations/" + testOrgA + "/events/" + testEventA,
	} {
		reqAmbig := httptest.NewRequest(http.MethodGet, "http://api.example.test"+path, nil)
		reqAmbig.Header.Set("Authorization", "Bearer "+fx.apiKeyOrgA)
		reqAmbig.AddCookie(&http.Cookie{Name: devSessionCookieName, Value: fx.sessTok})
		recAmbig := httptest.NewRecorder()
		fx.handler.ServeHTTP(recAmbig, reqAmbig)
		if recAmbig.Code != http.StatusUnauthorized || !strings.Contains(recAmbig.Body.String(), "ambiguous_credentials") {
			t.Fatalf("ambiguous GET %s = (%d, %s), want 401 ambiguous_credentials", path, recAmbig.Code, recAmbig.Body.String())
		}
	}
}

func TestOrgScopedEventsFiltersAndCursorBinding(t *testing.T) {
	activeOrgB := testOrgB
	fx := newOrgEventsFixture(t, &activeOrgB, membership.RoleMember, nil)

	// 1. Existing filter validation remains enforced (unknown, repeated, invalid type/uuid/window/page_size).
	badQueries := []struct {
		query string
		code  string
	}{
		{"unknown_param=1", "unknown_filter"},
		{"type=order.created&type=order.paid", "invalid_filter"},
		{"type=Order.Created", "invalid_event_type"},
		{"endpoint_id=not-a-uuid", "invalid_endpoint_id"},
		{"endpoint_id=" + strings.ToUpper(testEndpointA), "invalid_endpoint_id"},
		{"received_from=2026-12-12T12:00:00Z&received_to=2026-12-12T12:00:00Z", "invalid_time_window"},
		{"page_size=101", "invalid_page_size"},
		{"page_size=0", "invalid_page_size"},
	}
	for _, tc := range badQueries {
		req := httptest.NewRequest(http.MethodGet, "http://api.example.test/v1/organizations/"+testOrgA+"/events?"+tc.query, nil)
		req.AddCookie(&http.Cookie{Name: devSessionCookieName, Value: fx.sessTok})
		rec := httptest.NewRecorder()
		fx.handler.ServeHTTP(rec, req)
		if rec.Code != http.StatusBadRequest || !strings.Contains(rec.Body.String(), tc.code) {
			t.Fatalf("GET org A events?%s = (%d, %s), want 400 %s", tc.query, rec.Code, rec.Body.String(), tc.code)
		}
	}

	// 2. Keyset pagination on org-scoped route with cookie session works page 1 -> page 2.
	reqP1 := httptest.NewRequest(http.MethodGet, "http://api.example.test/v1/organizations/"+testOrgA+"/events?page_size=1", nil)
	reqP1.AddCookie(&http.Cookie{Name: devSessionCookieName, Value: fx.sessTok})
	recP1 := httptest.NewRecorder()
	fx.handler.ServeHTTP(recP1, reqP1)
	if recP1.Code != http.StatusOK {
		t.Fatalf("page 1 = (%d, %s), want 200", recP1.Code, recP1.Body.String())
	}
	var page1 eventsListResponse
	if err := json.Unmarshal(recP1.Body.Bytes(), &page1); err != nil {
		t.Fatalf("decode page 1: %v", err)
	}
	if len(page1.Events) != 1 || page1.Events[0].ID != testEventA || page1.NextCursor == "" {
		t.Fatalf("unexpected page 1 = %+v", page1)
	}

	reqP2 := httptest.NewRequest(http.MethodGet, "http://api.example.test/v1/organizations/"+testOrgA+"/events?page_size=1&cursor="+page1.NextCursor, nil)
	reqP2.AddCookie(&http.Cookie{Name: devSessionCookieName, Value: fx.sessTok})
	recP2 := httptest.NewRecorder()
	fx.handler.ServeHTTP(recP2, reqP2)
	if recP2.Code != http.StatusOK {
		t.Fatalf("page 2 = (%d, %s), want 200", recP2.Code, recP2.Body.String())
	}
	var page2 eventsListResponse
	if err := json.Unmarshal(recP2.Body.Bytes(), &page2); err != nil {
		t.Fatalf("decode page 2: %v", err)
	}
	if len(page2.Events) != 1 || page2.Events[0].ID != testEventA2 || page2.NextCursor != "" {
		t.Fatalf("unexpected page 2 = %+v", page2)
	}

	// 3. Cursor binding checks: tampered, cross-org, changed-filter, and rotated-session must all return 400 invalid_cursor.
	tampered := page1.NextCursor[:len(page1.NextCursor)-1] + "X"
	if tampered == page1.NextCursor {
		tampered = page1.NextCursor[:len(page1.NextCursor)-1] + "Y"
	}
	cursorRejectCases := []struct {
		name   string
		path   string
		cookie string
	}{
		{"tampered", "/v1/organizations/" + testOrgA + "/events?page_size=1&cursor=" + tampered, fx.sessTok},
		{"cross-org", "/v1/organizations/" + testOrgB + "/events?page_size=1&cursor=" + page1.NextCursor, fx.sessTok},
		{"changed-filter", "/v1/organizations/" + testOrgA + "/events?page_size=1&type=order.created&cursor=" + page1.NextCursor, fx.sessTok},
		{"different-session", "/v1/organizations/" + testOrgA + "/events?page_size=1&cursor=" + page1.NextCursor, fx.sessTok2},
	}
	for _, tc := range cursorRejectCases {
		req := httptest.NewRequest(http.MethodGet, "http://api.example.test"+tc.path, nil)
		req.AddCookie(&http.Cookie{Name: devSessionCookieName, Value: tc.cookie})
		rec := httptest.NewRecorder()
		fx.handler.ServeHTTP(rec, req)
		if rec.Code != http.StatusBadRequest || !strings.Contains(rec.Body.String(), "invalid_cursor") {
			t.Fatalf("%s cursor replay = (%d, %s), want 400 invalid_cursor", tc.name, rec.Code, rec.Body.String())
		}
	}

	// 4. Cross-route cursor isolation (same Bearer key, same org, same filters):
	//    - Legacy /v1/events cursor MUST be rejected on /v1/organizations/{org}/events.
	//    - Org-scoped cursor MUST be rejected on legacy /v1/events.
	reqLegacyP1 := httptest.NewRequest(http.MethodGet, "http://api.example.test/v1/events?page_size=1", nil)
	reqLegacyP1.Header.Set("Authorization", "Bearer "+fx.apiKeyOrgA)
	recLegacyP1 := httptest.NewRecorder()
	fx.handler.ServeHTTP(recLegacyP1, reqLegacyP1)
	if recLegacyP1.Code != http.StatusOK {
		t.Fatalf("Bearer legacy page 1 = (%d, %s), want 200", recLegacyP1.Code, recLegacyP1.Body.String())
	}
	var legacyPage1 eventsListResponse
	if err := json.Unmarshal(recLegacyP1.Body.Bytes(), &legacyPage1); err != nil || legacyPage1.NextCursor == "" {
		t.Fatalf("decode legacy page 1 = (%+v, err=%v)", legacyPage1, err)
	}

	reqScopedP1 := httptest.NewRequest(http.MethodGet, "http://api.example.test/v1/organizations/"+testOrgA+"/events?page_size=1", nil)
	reqScopedP1.Header.Set("Authorization", "Bearer "+fx.apiKeyOrgA)
	recScopedP1 := httptest.NewRecorder()
	fx.handler.ServeHTTP(recScopedP1, reqScopedP1)
	if recScopedP1.Code != http.StatusOK {
		t.Fatalf("Bearer scoped page 1 = (%d, %s), want 200", recScopedP1.Code, recScopedP1.Body.String())
	}
	var scopedPage1 eventsListResponse
	if err := json.Unmarshal(recScopedP1.Body.Bytes(), &scopedPage1); err != nil || scopedPage1.NextCursor == "" {
		t.Fatalf("decode scoped page 1 = (%+v, err=%v)", scopedPage1, err)
	}

	// Replay legacy cursor on org-scoped route -> 400 invalid_cursor.
	reqCrossToScoped := httptest.NewRequest(http.MethodGet, "http://api.example.test/v1/organizations/"+testOrgA+"/events?page_size=1&cursor="+legacyPage1.NextCursor, nil)
	reqCrossToScoped.Header.Set("Authorization", "Bearer "+fx.apiKeyOrgA)
	recCrossToScoped := httptest.NewRecorder()
	fx.handler.ServeHTTP(recCrossToScoped, reqCrossToScoped)
	if recCrossToScoped.Code != http.StatusBadRequest || !strings.Contains(recCrossToScoped.Body.String(), "invalid_cursor") {
		t.Fatalf("legacy cursor on org-scoped route = (%d, %s), want 400 invalid_cursor", recCrossToScoped.Code, recCrossToScoped.Body.String())
	}

	// Replay org-scoped cursor on legacy route -> 400 invalid_cursor.
	reqCrossToLegacy := httptest.NewRequest(http.MethodGet, "http://api.example.test/v1/events?page_size=1&cursor="+scopedPage1.NextCursor, nil)
	reqCrossToLegacy.Header.Set("Authorization", "Bearer "+fx.apiKeyOrgA)
	recCrossToLegacy := httptest.NewRecorder()
	fx.handler.ServeHTTP(recCrossToLegacy, reqCrossToLegacy)
	if recCrossToLegacy.Code != http.StatusBadRequest || !strings.Contains(recCrossToLegacy.Body.String(), "invalid_cursor") {
		t.Fatalf("org-scoped cursor on legacy route = (%d, %s), want 400 invalid_cursor", recCrossToLegacy.Code, recCrossToLegacy.Body.String())
	}
}

func TestOrgScopedEventsAuditRateLimitMetricsAndMethodNotAllowed(t *testing.T) {
	activeOrgB := testOrgB
	limiterCfg := &config.APIRateLimit{
		Enabled:            true,
		PreAuthRPS:         100,
		PreAuthBurst:       100,
		IngestOrgRPS:       100,
		IngestOrgBurst:     100,
		ManagementOrgRPS:   1,
		ManagementOrgBurst: 2,
		MaxEntries:         100,
	}
	fx := newOrgEventsFixture(t, &activeOrgB, membership.RoleMember, limiterCfg)

	// 1. Both org-scoped event route patterns must be in allowedRoutePatterns.
	for _, pattern := range []string{orgEventsPath, orgEventPath} {
		if _, ok := allowedRoutePatterns[pattern]; !ok {
			t.Fatalf("route pattern %q missing from allowedRoutePatterns", pattern)
		}
	}

	// 2. Event Detail read emits security.payload_read attributed to Org A (not active Org B).
	reqDetail := httptest.NewRequest(http.MethodGet, "http://api.example.test/v1/organizations/"+testOrgA+"/events/"+testEventA, nil)
	reqDetail.RemoteAddr = "198.51.100.10:12345"
	reqDetail.AddCookie(&http.Cookie{Name: devSessionCookieName, Value: fx.sessTok})
	recDetail := httptest.NewRecorder()
	fx.handler.ServeHTTP(recDetail, reqDetail)
	if recDetail.Code != http.StatusOK {
		t.Fatalf("GET org A event detail = (%d, %s), want 200", recDetail.Code, recDetail.Body.String())
	}
	logOutput := fx.logBuf.String()
	for _, want := range []string{
		`"event":"security.payload_read"`,
		`"organization_id":"` + testOrgA + `"`,
		`"actor_type":"user"`,
		`"user_id":"` + testUserID + `"`,
		`"event_id":"` + testEventA + `"`,
		`"route":"GET ` + orgEventPath + `"`,
	} {
		if !strings.Contains(logOutput, want) {
			t.Fatalf("security.payload_read log missing %s:\n%s", want, logOutput)
		}
	}
	if strings.Contains(logOutput, testOrgB) {
		t.Fatalf("security.payload_read log attributed to active Org B instead of scoped Org A:\n%s", logOutput)
	}

	// 3. Per-organization rate limiting: second Org A request consumes burst=2, third returns 429 + Retry-After.
	reqList := httptest.NewRequest(http.MethodGet, "http://api.example.test/v1/organizations/"+testOrgA+"/events", nil)
	reqList.RemoteAddr = "198.51.100.10:12345"
	reqList.AddCookie(&http.Cookie{Name: devSessionCookieName, Value: fx.sessTok})
	recList := httptest.NewRecorder()
	fx.handler.ServeHTTP(recList, reqList)
	if recList.Code != http.StatusOK {
		t.Fatalf("second Org A request = (%d, %s), want 200", recList.Code, recList.Body.String())
	}

	reqLimited := httptest.NewRequest(http.MethodGet, "http://api.example.test/v1/organizations/"+testOrgA+"/events", nil)
	reqLimited.RemoteAddr = "198.51.100.10:12345"
	reqLimited.AddCookie(&http.Cookie{Name: devSessionCookieName, Value: fx.sessTok})
	recLimited := httptest.NewRecorder()
	fx.handler.ServeHTTP(recLimited, reqLimited)
	if recLimited.Code != http.StatusTooManyRequests || recLimited.Header().Get("Retry-After") == "" {
		t.Fatalf("third Org A request = (%d, Retry-After=%q, body=%s), want 429 with Retry-After",
			recLimited.Code, recLimited.Header().Get("Retry-After"), recLimited.Body.String())
	}

	// 3b. Pre-auth rate limit takes precedence over 403 api_key_required on legacy cookie routes.
	preAuthCfg := &config.APIRateLimit{
		Enabled:            true,
		PreAuthRPS:         1,
		PreAuthBurst:       1,
		IngestOrgRPS:       100,
		IngestOrgBurst:     100,
		ManagementOrgRPS:   100,
		ManagementOrgBurst: 100,
		MaxEntries:         100,
	}
	fxPreAuth := newOrgEventsFixture(t, &activeOrgB, membership.RoleMember, preAuthCfg)
	reqPre1 := httptest.NewRequest(http.MethodGet, "http://api.example.test"+eventsPath, nil)
	reqPre1.RemoteAddr = "198.51.100.77:5555"
	reqPre1.AddCookie(&http.Cookie{Name: devSessionCookieName, Value: fxPreAuth.sessTok})
	recPre1 := httptest.NewRecorder()
	fxPreAuth.handler.ServeHTTP(recPre1, reqPre1)
	if recPre1.Code != http.StatusForbidden || !strings.Contains(recPre1.Body.String(), "api_key_required") {
		t.Fatalf("first legacy cookie request = (%d, %s), want 403 api_key_required", recPre1.Code, recPre1.Body.String())
	}
	reqPre2 := httptest.NewRequest(http.MethodGet, "http://api.example.test"+eventsPath, nil)
	reqPre2.RemoteAddr = "198.51.100.77:5555"
	reqPre2.AddCookie(&http.Cookie{Name: devSessionCookieName, Value: fxPreAuth.sessTok})
	recPre2 := httptest.NewRecorder()
	fxPreAuth.handler.ServeHTTP(recPre2, reqPre2)
	if recPre2.Code != http.StatusTooManyRequests || recPre2.Header().Get("Retry-After") == "" {
		t.Fatalf("rate-limited legacy cookie request = (%d, Retry-After=%q, body=%s), want 429 with Retry-After",
			recPre2.Code, recPre2.Header().Get("Retry-After"), recPre2.Body.String())
	}

	// 4. Method-not-allowed and Allow headers on org-scoped and legacy routes.
	mnaCases := []struct {
		method string
		path   string
		allow  string
	}{
		{http.MethodPost, "/v1/organizations/" + testOrgA + "/events", "GET"},
		{http.MethodDelete, "/v1/organizations/" + testOrgA + "/events", "GET"},
		{http.MethodPost, "/v1/organizations/" + testOrgA + "/events/" + testEventA, "GET"},
		{http.MethodPatch, "/v1/organizations/" + testOrgA + "/events/" + testEventA, "GET"},
		{http.MethodDelete, "/v1/events", "GET, POST"},
		{http.MethodDelete, "/v1/events/" + testEventA, "GET"},
	}
	for _, tc := range mnaCases {
		req := httptest.NewRequest(tc.method, "http://api.example.test"+tc.path, nil)
		rec := httptest.NewRecorder()
		fx.handler.ServeHTTP(rec, req)
		if rec.Code != http.StatusMethodNotAllowed || rec.Header().Get("Allow") != tc.allow {
			t.Fatalf("%s %s = (%d, Allow=%q), want (405, Allow=%q)", tc.method, tc.path, rec.Code, rec.Header().Get("Allow"), tc.allow)
		}
	}

	// 5. Metrics output records bounded route patterns without leaking raw org or event UUIDs.
	scrapeRec := httptest.NewRecorder()
	fx.metrics.Handler().ServeHTTP(scrapeRec, httptest.NewRequest(http.MethodGet, "/metrics", nil))
	rendered := scrapeRec.Body.String()
	for _, pattern := range []string{orgEventsPath, orgEventPath} {
		if !strings.Contains(rendered, `route="`+pattern+`"`) {
			t.Fatalf("metrics output missing bounded route label %q:\n%s", pattern, rendered)
		}
	}
	if strings.Contains(rendered, testOrgA) || strings.Contains(rendered, testEventA) {
		t.Fatalf("metrics output leaked raw UUID:\n%s", rendered)
	}
}
