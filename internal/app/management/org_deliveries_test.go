package management

import (
	"context"
	"crypto/rand"
	"encoding/json"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
	"github.com/jackc/pgx/v5/pgtype"

	"github.com/metamin44/hookflow/internal/modules/apikey"
	"github.com/metamin44/hookflow/internal/modules/endpoint"
	"github.com/metamin44/hookflow/internal/modules/membership"
	"github.com/metamin44/hookflow/internal/modules/organization"
	"github.com/metamin44/hookflow/internal/modules/session"
	"github.com/metamin44/hookflow/internal/modules/user"
	"github.com/metamin44/hookflow/internal/platform/observability"
)

const (
	testOrgA       = "0194f474-7f65-7b4d-a9a7-6f59e0d3a001"
	testOrgB       = "0194f474-7f65-7b4d-a9a7-6f59e0d3a002"
	testOrgC       = "0194f474-7f65-7b4d-a9a7-6f59e0d3a003"
	testUserID     = "0194f474-7f65-7b4d-a9a7-6f59e0d3d001"
	testSessionID  = "0194f474-7f65-7b4d-a9a7-6f59e0d3e001"
	testEventA     = "0194f474-7f65-7b4d-a9a7-6f59e0d3e101"
	testEventB     = "0194f474-7f65-7b4d-a9a7-6f59e0d3e102"
	testEndpointA  = "0194f474-7f65-7b4d-a9a7-6f59e0d3c101"
	testDeliveryA  = "0194f474-7f65-7b4d-a9a7-6f59e0d3f101"
	testDeliveryA2 = "0194f474-7f65-7b4d-a9a7-6f59e0d3f102"
	testDeliveryB  = "0194f474-7f65-7b4d-a9a7-6f59e0d3f201"
)

type deliveryRowsStub struct {
	pgx.Rows
	rows [][]any
	idx  int
}

func (r *deliveryRowsStub) Close()                                       {}
func (r *deliveryRowsStub) Err() error                                   { return nil }
func (r *deliveryRowsStub) CommandTag() pgconn.CommandTag                { return pgconn.CommandTag{} }
func (r *deliveryRowsStub) FieldDescriptions() []pgconn.FieldDescription { return nil }
func (r *deliveryRowsStub) Next() bool {
	if r.idx >= len(r.rows) {
		return false
	}
	r.idx++
	return true
}
func (r *deliveryRowsStub) Scan(dest ...any) error {
	return fakeRow{values: r.rows[r.idx-1]}.Scan(dest...)
}
func (r *deliveryRowsStub) Values() ([]any, error) { return r.rows[r.idx-1], nil }
func (r *deliveryRowsStub) RawValues() [][]byte    { return nil }
func (r *deliveryRowsStub) Conn() *pgx.Conn        { return nil }

type orgDeliveryTestDB struct {
	sessionRow     *session.AuthRecord
	memberships    map[string]membership.AuthMembership
	orgStatuses    map[string]string
	deliveryRows   map[string][][]any
	detailRows     map[string][]any
	attemptRows    map[string][][]any
	eventRows      map[string][][]any
	txCalls        int
	queriedOrgIDs  []string
	retriedOrgIDs  []string
	fixedNow       time.Time
	endpointSecret string
}

func (db *orgDeliveryTestDB) BeginTx(context.Context, pgx.TxOptions) (pgx.Tx, error) {
	db.txCalls++
	return &orgDeliveryTestTx{db: db}, nil
}

func (db *orgDeliveryTestDB) Exec(context.Context, string, ...any) (pgconn.CommandTag, error) {
	return pgconn.CommandTag{}, nil
}

func (db *orgDeliveryTestDB) QueryRow(_ context.Context, sql string, args ...any) pgx.Row {
	switch {
	case strings.Contains(sql, "FROM user_sessions"):
		if db.sessionRow == nil {
			return errPgRow{err: pgx.ErrNoRows}
		}
		r := db.sessionRow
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

	case strings.Contains(sql, "SELECT EXISTS (SELECT 1 FROM deliveries"):
		orgID, _ := args[0].(string)
		delID, _ := args[1].(string)
		db.queriedOrgIDs = append(db.queriedOrgIDs, orgID)
		_, ok := db.detailRows[orgID+"|"+delID]
		return fakeRow{values: []any{ok}}

	case strings.Contains(sql, "FROM deliveries d") && strings.Contains(sql, "JOIN events e"):
		orgID, _ := args[0].(string)
		delID, _ := args[1].(string)
		db.queriedOrgIDs = append(db.queriedOrgIDs, orgID)
		row, ok := db.detailRows[orgID+"|"+delID]
		if !ok {
			return errPgRow{err: pgx.ErrNoRows}
		}
		return fakeRow{values: row}
	}
	return errPgRow{err: pgx.ErrNoRows}
}

func (db *orgDeliveryTestDB) Query(_ context.Context, sql string, args ...any) (pgx.Rows, error) {
	orgID, _ := args[0].(string)
	db.queriedOrgIDs = append(db.queriedOrgIDs, orgID)

	switch {
	case strings.Contains(sql, "FROM events e"):
		return &deliveryRowsStub{rows: db.eventRows[orgID]}, nil
	case strings.Contains(sql, "FROM deliveries d"):
		return &deliveryRowsStub{rows: db.deliveryRows[orgID]}, nil
	case strings.Contains(sql, "FROM delivery_attempts"):
		delID, _ := args[1].(string)
		return &deliveryRowsStub{rows: db.attemptRows[orgID+"|"+delID]}, nil
	}
	return &deliveryRowsStub{}, nil
}

type orgDeliveryTestTx struct {
	pgx.Tx
	db *orgDeliveryTestDB
}

func (tx *orgDeliveryTestTx) Commit(context.Context) error   { return nil }
func (tx *orgDeliveryTestTx) Rollback(context.Context) error { return nil }

func (tx *orgDeliveryTestTx) Query(_ context.Context, sql string, args ...any) (pgx.Rows, error) {
	if strings.Contains(sql, "SELECT d.id::text, d.event_id::text, d.endpoint_id::text") {
		orgID, _ := args[0].(string)
		ids, _ := args[1].([]string)
		var out [][]any
		for _, id := range ids {
			if orgID == testOrgA && id == testDeliveryA {
				out = append(out, []any{testDeliveryA, testEventA, testEndpointA})
			}
		}
		return &deliveryRowsStub{rows: out}, nil
	}
	return &deliveryRowsStub{}, nil
}

func (tx *orgDeliveryTestTx) Exec(context.Context, string, ...any) (pgconn.CommandTag, error) {
	return pgconn.NewCommandTag("INSERT 0 1"), nil
}

func (tx *orgDeliveryTestTx) QueryRow(_ context.Context, sql string, args ...any) pgx.Row {
	switch {
	case strings.Contains(sql, "FROM organizations") && strings.Contains(sql, "FOR NO KEY UPDATE"):
		orgID, _ := args[0].(string)
		tx.db.retriedOrgIDs = append(tx.db.retriedOrgIDs, orgID)
		status, ok := tx.db.orgStatuses[orgID]
		if !ok {
			return errPgRow{err: pgx.ErrNoRows}
		}
		return fakeRow{values: []any{status}}

	case strings.Contains(sql, "FROM organization_members"):
		orgID, _ := args[0].(string)
		m, ok := tx.db.memberships[orgID]
		if !ok {
			return errPgRow{err: pgx.ErrNoRows}
		}
		return fakeRow{values: []any{
			m.MemberID, m.OrganizationID, testUserID,
			"dev@example.test", "Dev User", user.StatusActive, m.Role,
			(*string)(nil), tx.db.fixedNow, tx.db.fixedNow, tx.db.fixedNow,
		}}

	case strings.Contains(sql, "SELECT clock_timestamp()"):
		return fakeRow{values: []any{tx.db.fixedNow}}

	case strings.Contains(sql, "FROM delivery_retry_requests"),
		strings.Contains(sql, "FROM delivery_bulk_retry_requests"):
		return errPgRow{err: pgx.ErrNoRows}

	case strings.Contains(sql, "SELECT d.id::text, d.event_id::text, d.endpoint_id::text"):
		orgID, _ := args[0].(string)
		delID, _ := args[1].(string)
		if orgID == testOrgA && delID == testDeliveryA {
			return fakeRow{values: []any{testDeliveryA, testEventA, testEndpointA}}
		}
		return errPgRow{err: pgx.ErrNoRows}

	case strings.Contains(sql, "FROM endpoints") && strings.Contains(sql, "FOR NO KEY UPDATE"):
		orgID, _ := args[0].(string)
		epID, _ := args[1].(string)
		if orgID == testOrgA && epID == testEndpointA {
			return fakeRow{values: []any{
				testEndpointA, testOrgA, "Primary", pgtype.Text{}, "https://hooks.example.test/receive",
				tx.db.endpointSecret, "v1", []byte(`{}`), endpoint.StatusActive, pgtype.Timestamptz{},
			}}
		}
		return errPgRow{err: pgx.ErrNoRows}

	case strings.Contains(sql, "FOR UPDATE OF d"):
		orgID, _ := args[0].(string)
		delID, _ := args[1].(string)
		if orgID == testOrgA && delID == testDeliveryA {
			return fakeRow{values: []any{
				testDeliveryA, testOrgA, testEventA, testEndpointA,
				"failed", 1, 1, 3, "", pgtype.Timestamptz{},
				tx.db.fixedNow.Add(24 * time.Hour), "order.created",
			}}
		}
		return errPgRow{err: pgx.ErrNoRows}

	case strings.Contains(sql, "FROM endpoint_subscriptions"):
		return errPgRow{err: pgx.ErrNoRows}

	case strings.Contains(sql, "COALESCE(MAX(generation), 0) + 1"):
		return fakeRow{values: []any{2}}

	case strings.Contains(sql, "INSERT INTO deliveries"),
		strings.Contains(sql, "INSERT INTO outbox_messages"),
		strings.Contains(sql, "INSERT INTO delivery_retry_requests"),
		strings.Contains(sql, "INSERT INTO delivery_bulk_retry_requests"),
		strings.Contains(sql, "INSERT INTO audit_logs"):
		id, _ := args[0].(string)
		return fakeRow{values: []any{id}}
	}
	return errPgRow{err: pgx.ErrNoRows}
}

func makeDeliverySummaryRow(id, eventID, endpointID, state string, createdAt time.Time) []any {
	status := 500
	diag := "upstream failed"
	return []any{
		id, eventID, endpointID, state,
		3, false, 1, (*string)(nil),
		createdAt, (*time.Time)(nil), &createdAt, &createdAt,
		&status, (*time.Time)(nil), &diag,
	}
}

func makeDeliveryDetailRow(id, eventID, endpointID, state string, createdAt time.Time) []any {
	base := makeDeliverySummaryRow(id, eventID, endpointID, state, createdAt)
	return append(base, createdAt, "order.created")
}

func newOrgDeliveryFixture(t *testing.T, activeSessionOrg *string, orgARole string) (*Handler, *orgDeliveryTestDB, string, string, *observability.Metrics) {
	t.Helper()
	now := time.Date(2026, 11, 24, 12, 0, 0, 0, time.UTC)

	rawSessTok, _, err := session.Generate(rand.Reader)
	if err != nil {
		t.Fatalf("session.Generate() = %v", err)
	}
	rawAPIKey, prefix := tokenFixture(t)
	keyHash := hashedToken(t, rawAPIKey)

	db := &orgDeliveryTestDB{
		fixedNow:       now,
		endpointSecret: "v1:kms:encrypted-stub",
		sessionRow: &session.AuthRecord{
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
		orgStatuses: map[string]string{
			testOrgA: organization.StatusActive,
			testOrgB: organization.StatusActive,
		},
		deliveryRows: map[string][][]any{
			testOrgA: {
				makeDeliverySummaryRow(testDeliveryA, testEventA, testEndpointA, "failed", now),
				makeDeliverySummaryRow(testDeliveryA2, testEventA, testEndpointA, "succeeded", now.Add(-time.Minute)),
			},
			testOrgB: {
				makeDeliverySummaryRow(testDeliveryB, testEventB, testEndpointA, "succeeded", now),
			},
		},
		detailRows: map[string][]any{
			testOrgA + "|" + testDeliveryA: makeDeliveryDetailRow(testDeliveryA, testEventA, testEndpointA, "failed", now),
			testOrgB + "|" + testDeliveryB: makeDeliveryDetailRow(testDeliveryB, testEventB, testEndpointA, "succeeded", now),
		},
		attemptRows: map[string][][]any{
			testOrgA + "|" + testDeliveryA: {
				{1, "retryable_failure", func() *int { s := 500; return &s }(), func() *string { c := "http_status"; return &c }(), func() *string { m := "500"; return &m }(), func() *int { d := 42; return &d }(), now, now},
			},
		},
		eventRows: map[string][][]any{
			testOrgB: {
				{testEventB, "invoice.paid", now, now, 1, 1, 0, 0, 0, 1, 0, 0},
			},
		},
	}

	logger := slog.New(slog.NewTextHandler(io.Discard, nil))
	svc, err := NewService(db, stubManagementProvider{}, 100, logger, rand.Reader)
	if err != nil {
		t.Fatalf("NewService() = %v", err)
	}
	auth, _ := authenticatorFixture(t, apikey.AuthRecord{
		ID:                 "0194f474-7f65-7b4d-a9a7-6f59e0d39001",
		OrganizationID:     testOrgA,
		Name:               "Org A Delivery Key",
		KeyPrefix:          prefix,
		SecretHash:         keyHash,
		HashAlgorithm:      "argon2id",
		Scopes:             []string{apikey.ScopeDeliveriesRead, apikey.ScopeDeliveriesRetry},
		CreatedAt:          now.Add(-time.Hour),
		OrganizationStatus: organization.StatusActive,
	}, rawAPIKey)

	metrics := observability.New()
	h, err := NewHandler(svc, auth, &stubManagementEvents{}, logger)
	if err != nil {
		t.Fatalf("NewHandler() = %v", err)
	}
	h.SetMetrics(metrics)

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

	return h, db, rawSessTok, rawAPIKey, metrics
}

func TestOrgScopedDeliveriesCookieCrossTabIsolationAndRBAC(t *testing.T) {
	// Shared cookie session has ActiveOrganizationID = Org B (owner), while
	// Tab A requests /v1/organizations/{Org A}/deliveries* where the user is member.
	activeOrgB := testOrgB
	h, db, sessTok, _, _ := newOrgDeliveryFixture(t, &activeOrgB, membership.RoleMember)

	// 1. List deliveries for Org A must bind strictly to Org A, never return Org B records.
	reqList := httptest.NewRequest(http.MethodGet, "http://api.example.test/v1/organizations/"+testOrgA+"/deliveries?page_size=1", nil)
	reqList.AddCookie(&http.Cookie{Name: devSessionCookieName, Value: sessTok})
	recList := httptest.NewRecorder()
	h.ServeHTTP(recList, reqList)
	if recList.Code != http.StatusOK {
		t.Fatalf("GET org A deliveries = (%d, %s), want 200", recList.Code, recList.Body.String())
	}
	var listResp deliveriesListResponse
	if err := json.Unmarshal(recList.Body.Bytes(), &listResp); err != nil {
		t.Fatalf("decode list: %v", err)
	}
	if len(listResp.Deliveries) != 1 || listResp.Deliveries[0].ID != testDeliveryA {
		t.Fatalf("unexpected deliveries = %+v, want [%s]", listResp.Deliveries, testDeliveryA)
	}
	if strings.Contains(recList.Body.String(), testDeliveryB) {
		t.Fatalf("Org B delivery leaked into Org A response: %s", recList.Body.String())
	}
	if listResp.NextCursor == "" {
		t.Fatal("expected next_cursor for page_size=1 with 2 Org A rows")
	}

	// 2. Cursor minted under Org A must be rejected when replayed under Org B.
	reqBadCursor := httptest.NewRequest(http.MethodGet, "http://api.example.test/v1/organizations/"+testOrgB+"/deliveries?page_size=1&cursor="+listResp.NextCursor, nil)
	reqBadCursor.AddCookie(&http.Cookie{Name: devSessionCookieName, Value: sessTok})
	recBadCursor := httptest.NewRecorder()
	h.ServeHTTP(recBadCursor, reqBadCursor)
	if recBadCursor.Code != http.StatusBadRequest || !strings.Contains(recBadCursor.Body.String(), "invalid_cursor") {
		t.Fatalf("cross-org cursor replay = (%d, %s), want 400 invalid_cursor", recBadCursor.Code, recBadCursor.Body.String())
	}

	// 3. Detail and attempts for Org A succeed despite active_organization_id == Org B.
	for _, path := range []string{
		"/v1/organizations/" + testOrgA + "/deliveries/" + testDeliveryA,
		"/v1/organizations/" + testOrgA + "/deliveries/" + testDeliveryA + "/attempts",
	} {
		req := httptest.NewRequest(http.MethodGet, "http://api.example.test"+path, nil)
		req.AddCookie(&http.Cookie{Name: devSessionCookieName, Value: sessTok})
		rec := httptest.NewRecorder()
		h.ServeHTTP(rec, req)
		if rec.Code != http.StatusOK {
			t.Fatalf("GET %s = (%d, %s), want 200", path, rec.Code, rec.Body.String())
		}
	}

	// 4. Org A role (viewer) governs permissions even though user is owner in active Org B.
	db.memberships[testOrgA] = membership.AuthMembership{
		MemberID:           "0194f474-7f65-7b4d-a9a7-6f59e0d3b001",
		OrganizationID:     testOrgA,
		OrganizationStatus: organization.StatusActive,
		Role:               membership.RoleViewer,
	}
	reqViewerRetry := httptest.NewRequest(http.MethodPost, "http://api.example.test/v1/organizations/"+testOrgA+"/deliveries/"+testDeliveryA+"/retry", nil)
	reqViewerRetry.Header.Set("Origin", "http://api.example.test")
	reqViewerRetry.Header.Set("Idempotency-Key", "idem-viewer-1")
	reqViewerRetry.AddCookie(&http.Cookie{Name: devSessionCookieName, Value: sessTok})
	recViewerRetry := httptest.NewRecorder()
	h.ServeHTTP(recViewerRetry, reqViewerRetry)
	if recViewerRetry.Code != http.StatusForbidden || !strings.Contains(recViewerRetry.Body.String(), "insufficient_scope") {
		t.Fatalf("viewer retry in Org A = (%d, %s), want 403 insufficient_scope", recViewerRetry.Code, recViewerRetry.Body.String())
	}

	// 5. Non-member org (Org C) and non-canonical UUID return masked 404 not_found.
	for _, badOrg := range []string{testOrgC, strings.ToUpper(testOrgA), "not-a-uuid"} {
		req := httptest.NewRequest(http.MethodGet, "http://api.example.test/v1/organizations/"+badOrg+"/deliveries", nil)
		req.AddCookie(&http.Cookie{Name: devSessionCookieName, Value: sessTok})
		rec := httptest.NewRecorder()
		h.ServeHTTP(rec, req)
		if rec.Code != http.StatusNotFound || !strings.Contains(rec.Body.String(), "not_found") {
			t.Fatalf("GET org %q deliveries = (%d, %s), want 404 not_found", badOrg, rec.Code, rec.Body.String())
		}
	}
}

func TestOrgScopedAndLegacyDeliveriesBearerAndCookiePolicies(t *testing.T) {
	activeOrgB := testOrgB
	h, db, sessTok, apiKeyA, _ := newOrgDeliveryFixture(t, &activeOrgB, membership.RoleMember)

	// 1. Cookie session is rejected with 403 api_key_required on ALL FIVE legacy top-level delivery routes.
	legacyRequests := []struct {
		method string
		path   string
		body   string
	}{
		{http.MethodGet, deliveriesPath, ""},
		{http.MethodGet, deliveriesPath + "/" + testDeliveryA, ""},
		{http.MethodGet, deliveriesPath + "/" + testDeliveryA + "/attempts", ""},
		{http.MethodPost, deliveriesPath + "/" + testDeliveryA + "/retry", ""},
		{http.MethodPost, bulkRetryPath, `{"delivery_ids":["` + testDeliveryA + `"]}`},
	}
	for _, tc := range legacyRequests {
		req := httptest.NewRequest(tc.method, "http://api.example.test"+tc.path, strings.NewReader(tc.body))
		req.AddCookie(&http.Cookie{Name: devSessionCookieName, Value: sessTok})
		if tc.method == http.MethodPost {
			req.Header.Set("Origin", "http://api.example.test")
			req.Header.Set("Idempotency-Key", "idem-legacy-cookie")
			if tc.body != "" {
				req.Header.Set("Content-Type", "application/json")
			}
		}
		rec := httptest.NewRecorder()
		h.ServeHTTP(rec, req)
		if rec.Code != http.StatusForbidden || !strings.Contains(rec.Body.String(), "api_key_required") {
			t.Fatalf("cookie %s %s = (%d, %s), want 403 api_key_required", tc.method, tc.path, rec.Code, rec.Body.String())
		}
	}

	// Even when session has NO active organization, legacy delivery routes return 403 api_key_required.
	db.sessionRow.ActiveOrganizationID = nil
	reqNoOrgLegacy := httptest.NewRequest(http.MethodGet, "http://api.example.test"+deliveriesPath, nil)
	reqNoOrgLegacy.AddCookie(&http.Cookie{Name: devSessionCookieName, Value: sessTok})
	recNoOrgLegacy := httptest.NewRecorder()
	h.ServeHTTP(recNoOrgLegacy, reqNoOrgLegacy)
	if recNoOrgLegacy.Code != http.StatusForbidden || !strings.Contains(recNoOrgLegacy.Body.String(), "api_key_required") {
		t.Fatalf("cookie (no active org) GET /v1/deliveries = (%d, %s), want 403 api_key_required", recNoOrgLegacy.Code, recNoOrgLegacy.Body.String())
	}
	db.sessionRow.ActiveOrganizationID = &activeOrgB

	// 2. Legacy top-level Events route now also enforces Bearer-only policy (Phase 16F-3D OD-16F3D-01),
	//    while organization-scoped Events accepts human cookie sessions.
	reqEvents := httptest.NewRequest(http.MethodGet, "http://api.example.test/v1/events", nil)
	reqEvents.AddCookie(&http.Cookie{Name: devSessionCookieName, Value: sessTok})
	recEvents := httptest.NewRecorder()
	h.ServeHTTP(recEvents, reqEvents)
	if recEvents.Code != http.StatusForbidden || !strings.Contains(recEvents.Body.String(), "api_key_required") {
		t.Fatalf("cookie GET /v1/events = (%d, %s), want 403 api_key_required", recEvents.Code, recEvents.Body.String())
	}
	reqOrgEvents := httptest.NewRequest(http.MethodGet, "http://api.example.test/v1/organizations/"+testOrgB+"/events", nil)
	reqOrgEvents.AddCookie(&http.Cookie{Name: devSessionCookieName, Value: sessTok})
	recOrgEvents := httptest.NewRecorder()
	h.ServeHTTP(recOrgEvents, reqOrgEvents)
	if recOrgEvents.Code != http.StatusOK {
		t.Fatalf("cookie GET /v1/organizations/OrgB/events = (%d, %s), want 200", recOrgEvents.Code, recOrgEvents.Body.String())
	}

	// 3. Bearer API key for Org A works on Org A org-scoped routes and legacy top-level routes,
	//    and is rejected with 404 on Org B org-scoped routes.
	for _, path := range []string{
		"/v1/organizations/" + testOrgA + "/deliveries",
		"/v1/organizations/" + testOrgA + "/deliveries/" + testDeliveryA,
		"/v1/organizations/" + testOrgA + "/deliveries/" + testDeliveryA + "/attempts",
		deliveriesPath,
		deliveriesPath + "/" + testDeliveryA,
		deliveriesPath + "/" + testDeliveryA + "/attempts",
	} {
		req := httptest.NewRequest(http.MethodGet, "http://api.example.test"+path, nil)
		req.Header.Set("Authorization", "Bearer "+apiKeyA)
		rec := httptest.NewRecorder()
		h.ServeHTTP(rec, req)
		if rec.Code != http.StatusOK {
			t.Fatalf("Bearer Org A GET %s = (%d, %s), want 200", path, rec.Code, rec.Body.String())
		}
	}

	// Cross-tenant Bearer key on Org B returns 404 not_found.
	reqCrossTenant := httptest.NewRequest(http.MethodGet, "http://api.example.test/v1/organizations/"+testOrgB+"/deliveries", nil)
	reqCrossTenant.Header.Set("Authorization", "Bearer "+apiKeyA)
	recCrossTenant := httptest.NewRecorder()
	h.ServeHTTP(recCrossTenant, reqCrossTenant)
	if recCrossTenant.Code != http.StatusNotFound || !strings.Contains(recCrossTenant.Body.String(), "not_found") {
		t.Fatalf("Bearer Org A GET Org B = (%d, %s), want 404 not_found", recCrossTenant.Code, recCrossTenant.Body.String())
	}
}

func TestOrgScopedAndLegacyRetryLocationCrossTenantAndBulk(t *testing.T) {
	activeOrgB := testOrgB
	h, db, sessTok, apiKeyA, _ := newOrgDeliveryFixture(t, &activeOrgB, membership.RoleMember)

	// 1. Cookie retry on Org A (while active session org is Org B) executes under Org A
	//    and returns org-scoped Location header.
	reqOrgRetry := httptest.NewRequest(http.MethodPost, "http://api.example.test/v1/organizations/"+testOrgA+"/deliveries/"+testDeliveryA+"/retry", nil)
	reqOrgRetry.Header.Set("Origin", "http://api.example.test")
	reqOrgRetry.Header.Set("Idempotency-Key", "idem-org-retry-1")
	reqOrgRetry.AddCookie(&http.Cookie{Name: devSessionCookieName, Value: sessTok})
	recOrgRetry := httptest.NewRecorder()
	h.ServeHTTP(recOrgRetry, reqOrgRetry)
	if recOrgRetry.Code != http.StatusCreated {
		t.Fatalf("org-scoped cookie retry = (%d, %s), want 201", recOrgRetry.Code, recOrgRetry.Body.String())
	}
	var orgRetryResp retryDeliveryResponse
	if err := json.Unmarshal(recOrgRetry.Body.Bytes(), &orgRetryResp); err != nil {
		t.Fatalf("decode org retry: %v", err)
	}
	wantOrgLoc := "/v1/organizations/" + testOrgA + "/deliveries/" + orgRetryResp.ID
	if got := recOrgRetry.Header().Get("Location"); got != wantOrgLoc {
		t.Fatalf("org-scoped retry Location = %q, want %q", got, wantOrgLoc)
	}
	if len(db.retriedOrgIDs) == 0 || db.retriedOrgIDs[len(db.retriedOrgIDs)-1] != testOrgA {
		t.Fatalf("retry locked org = %v, want %s", db.retriedOrgIDs, testOrgA)
	}

	// 2. Legacy Bearer retry preserves top-level Location format (/v1/deliveries/{new_id}).
	reqLegacyRetry := httptest.NewRequest(http.MethodPost, "http://api.example.test"+deliveriesPath+"/"+testDeliveryA+"/retry", nil)
	reqLegacyRetry.Header.Set("Authorization", "Bearer "+apiKeyA)
	reqLegacyRetry.Header.Set("Idempotency-Key", "idem-legacy-retry-1")
	recLegacyRetry := httptest.NewRecorder()
	h.ServeHTTP(recLegacyRetry, reqLegacyRetry)
	if recLegacyRetry.Code != http.StatusCreated {
		t.Fatalf("legacy Bearer retry = (%d, %s), want 201", recLegacyRetry.Code, recLegacyRetry.Body.String())
	}
	var legacyRetryResp retryDeliveryResponse
	if err := json.Unmarshal(recLegacyRetry.Body.Bytes(), &legacyRetryResp); err != nil {
		t.Fatalf("decode legacy retry: %v", err)
	}
	wantLegacyLoc := deliveriesPath + "/" + legacyRetryResp.ID
	if got := recLegacyRetry.Header().Get("Location"); got != wantLegacyLoc {
		t.Fatalf("legacy retry Location = %q, want %q", got, wantLegacyLoc)
	}

	// 3. Org-scoped bulk retry works with cookie session bound to Org A.
	reqOrgBulk := httptest.NewRequest(http.MethodPost, "http://api.example.test/v1/organizations/"+testOrgA+"/deliveries/retry",
		strings.NewReader(`{"delivery_ids":["`+testDeliveryA+`"]}`))
	reqOrgBulk.Header.Set("Origin", "http://api.example.test")
	reqOrgBulk.Header.Set("Content-Type", "application/json")
	reqOrgBulk.Header.Set("Idempotency-Key", "idem-org-bulk-1")
	reqOrgBulk.AddCookie(&http.Cookie{Name: devSessionCookieName, Value: sessTok})
	recOrgBulk := httptest.NewRecorder()
	h.ServeHTTP(recOrgBulk, reqOrgBulk)
	if recOrgBulk.Code != http.StatusOK {
		t.Fatalf("org-scoped bulk retry = (%d, %s), want 200", recOrgBulk.Code, recOrgBulk.Body.String())
	}
	var bulkResp BulkRetryResponse
	if err := json.Unmarshal(recOrgBulk.Body.Bytes(), &bulkResp); err != nil {
		t.Fatalf("decode bulk retry: %v", err)
	}
	if bulkResp.Summary.Requested != 1 || bulkResp.Summary.Retried != 1 || bulkResp.Summary.Failed != 0 {
		t.Fatalf("unexpected bulk summary = %+v", bulkResp.Summary)
	}

	// 4. Cross-tenant retry (Bearer Org A targeting Org B) fails with 404 before opening a transaction.
	txBefore := db.txCalls
	reqCrossRetry := httptest.NewRequest(http.MethodPost, "http://api.example.test/v1/organizations/"+testOrgB+"/deliveries/"+testDeliveryB+"/retry", nil)
	reqCrossRetry.Header.Set("Authorization", "Bearer "+apiKeyA)
	reqCrossRetry.Header.Set("Idempotency-Key", "idem-cross-1")
	recCrossRetry := httptest.NewRecorder()
	h.ServeHTTP(recCrossRetry, reqCrossRetry)
	if recCrossRetry.Code != http.StatusNotFound || db.txCalls != txBefore {
		t.Fatalf("cross-tenant retry = (%d, txDelta=%d), want (404, 0)", recCrossRetry.Code, db.txCalls-txBefore)
	}
}

func TestOrgScopedDeliveriesMetricsAndMethodNotAllowed(t *testing.T) {
	activeOrgA := testOrgA
	h, _, sessTok, _, metrics := newOrgDeliveryFixture(t, &activeOrgA, membership.RoleMember)

	// 1. All 5 new org-scoped route patterns must be in allowedRoutePatterns.
	for _, pattern := range []string{
		orgDeliveriesPath,
		orgDeliveryPath,
		orgAttemptsPath,
		orgRetryPath,
		orgBulkRetryPath,
	} {
		if _, ok := allowedRoutePatterns[pattern]; !ok {
			t.Fatalf("route pattern %q missing from allowedRoutePatterns", pattern)
		}
	}

	// 2. Method-not-allowed behavior, including GET .../deliveries/retry (must not collide with {delivery_id}).
	mnaCases := []struct {
		method string
		path   string
		allow  string
	}{
		{http.MethodPost, "/v1/organizations/" + testOrgA + "/deliveries", "GET"},
		{http.MethodDelete, "/v1/organizations/" + testOrgA + "/deliveries/" + testDeliveryA, "GET"},
		{http.MethodPost, "/v1/organizations/" + testOrgA + "/deliveries/" + testDeliveryA + "/attempts", "GET"},
		{http.MethodGet, "/v1/organizations/" + testOrgA + "/deliveries/" + testDeliveryA + "/retry", "POST"},
		{http.MethodGet, "/v1/organizations/" + testOrgA + "/deliveries/retry", "POST"},
		{http.MethodDelete, "/v1/organizations/" + testOrgA + "/deliveries/retry", "POST"},
	}
	for _, tc := range mnaCases {
		req := httptest.NewRequest(tc.method, "http://api.example.test"+tc.path, nil)
		rec := httptest.NewRecorder()
		h.ServeHTTP(rec, req)
		if rec.Code != http.StatusMethodNotAllowed || rec.Header().Get("Allow") != tc.allow {
			t.Fatalf("%s %s = (%d, Allow=%q), want (405, Allow=%q)", tc.method, tc.path, rec.Code, rec.Header().Get("Allow"), tc.allow)
		}
	}

	// 3. Metrics output records bounded route pattern label rather than raw org/delivery UUIDs.
	reqList := httptest.NewRequest(http.MethodGet, "http://api.example.test/v1/organizations/"+testOrgA+"/deliveries", nil)
	reqList.AddCookie(&http.Cookie{Name: devSessionCookieName, Value: sessTok})
	recList := httptest.NewRecorder()
	h.ServeHTTP(recList, reqList)
	if recList.Code != http.StatusOK {
		t.Fatalf("GET org deliveries = %d", recList.Code)
	}
	scrapeRec := httptest.NewRecorder()
	metrics.Handler().ServeHTTP(scrapeRec, httptest.NewRequest(http.MethodGet, "/metrics", nil))
	rendered := scrapeRec.Body.String()
	if scrapeRec.Code != http.StatusOK || !strings.Contains(rendered, `route="`+orgDeliveriesPath+`"`) {
		t.Fatalf("metrics status=%d output missing bounded route label %q:\n%s", scrapeRec.Code, orgDeliveriesPath, rendered)
	}
	if strings.Contains(rendered, testOrgA) {
		t.Fatalf("metrics output leaked raw organization UUID:\n%s", rendered)
	}
}
