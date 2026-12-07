package management

import (
	"context"
	"crypto/rand"
	"crypto/sha256"
	"crypto/tls"
	"errors"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"net/netip"
	"sort"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"

	eventapp "github.com/metamin44/hookflow/internal/app/event"
	"github.com/metamin44/hookflow/internal/modules/apikey"
	"github.com/metamin44/hookflow/internal/modules/membership"
	"github.com/metamin44/hookflow/internal/modules/session"
	"github.com/metamin44/hookflow/internal/modules/user"
	"github.com/metamin44/hookflow/internal/platform/config"
	"github.com/metamin44/hookflow/internal/platform/kek"
	"github.com/metamin44/hookflow/internal/platform/observability"
	"github.com/metamin44/hookflow/internal/platform/phc"
)

type stubSessionDB struct {
	authRow *session.AuthRecord
	authErr error
	memRow  *membership.AuthMembership
}

func (s *stubSessionDB) BeginTx(context.Context, pgx.TxOptions) (pgx.Tx, error) {
	return nil, context.DeadlineExceeded
}

func (s *stubSessionDB) QueryRow(_ context.Context, sql string, _ ...any) pgx.Row {
	if strings.Contains(sql, "FROM user_sessions") {
		if s.authErr != nil {
			return errPgRow{err: s.authErr}
		}
		if s.authRow != nil {
			r := s.authRow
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
		}
	}
	if strings.Contains(sql, "FROM organization_members") && s.memRow != nil {
		m := s.memRow
		return fnPgRow{scan: func(dest ...any) error {
			*dest[0].(*string) = m.MemberID
			*dest[1].(*string) = m.OrganizationID
			*dest[2].(*string) = m.OrganizationStatus
			*dest[3].(*string) = m.Role
			return nil
		}}
	}
	return errPgRow{err: pgx.ErrNoRows}
}

func (s *stubSessionDB) Query(context.Context, string, ...any) (pgx.Rows, error) {
	return nil, pgx.ErrNoRows
}

func (s *stubSessionDB) Exec(context.Context, string, ...any) (pgconn.CommandTag, error) {
	return pgconn.CommandTag{}, nil
}

type errPgRow struct{ err error }

func (r errPgRow) Scan(...any) error { return r.err }

type fnPgRow struct{ scan func(...any) error }

func (r fnPgRow) Scan(dest ...any) error { return r.scan(dest...) }

func TestRolePolicyMatrixLeastPrivilege(t *testing.T) {
	ownerScopes, ownerKeys, ownerPerms := RolePolicy(membership.RoleOwner)
	if ownerScopes.AllowsEventsWrite() || !ownerScopes.AllowsAuditRead() || !ownerScopes.AllowsSecretRotate() ||
		!ownerScopes.AllowsBillingWrite() || !ownerScopes.AllowsAPIKeysWrite() ||
		!ownerPerms.MembersWrite || !ownerPerms.ManageOwners || !ownerKeys.AllowsEventsWrite() {
		t.Fatalf("unexpected owner policy: scopes=%+v keys=%+v perms=%+v", ownerScopes, ownerKeys, ownerPerms)
	}

	adminScopes, adminKeys, adminPerms := RolePolicy(membership.RoleAdmin)
	if adminScopes.AllowsEventsWrite() || !adminScopes.AllowsAPIKeysWrite() ||
		!adminPerms.MembersWrite || adminPerms.ManageOwners || !adminKeys.AllowsEventsWrite() {
		t.Fatalf("unexpected admin policy: perms=%+v keys=%+v", adminPerms, adminKeys)
	}

	devScopes, devKeys, devPerms := RolePolicy(membership.RoleMember)
	if devScopes.AllowsEventsWrite() || !devScopes.AllowsEndpointWrite() || !devScopes.AllowsDeliveriesRetry() ||
		devScopes.AllowsSecretRotate() || devScopes.AllowsAuditRead() || devScopes.AllowsBillingWrite() ||
		devScopes.AllowsAPIKeysWrite() || devPerms.MembersWrite || devKeys.AllowsEventsWrite() || !devPerms.MembersRead {
		t.Fatalf("unexpected member policy: scopes=%+v keys=%+v perms=%+v", devScopes, devKeys, devPerms)
	}

	viewerScopes, _, viewerPerms := RolePolicy(membership.RoleViewer)
	if !viewerScopes.AllowsEndpointRead() || !viewerScopes.AllowsDeliveriesRead() ||
		viewerScopes.AllowsEndpointWrite() || viewerScopes.AllowsDeliveriesRetry() ||
		viewerScopes.AllowsAuditRead() || viewerScopes.AllowsAPIKeysWrite() || viewerPerms.MembersWrite {
		t.Fatalf("unexpected viewer policy: scopes=%+v perms=%+v", viewerScopes, viewerPerms)
	}

	unknownScopes, _, unknownPerms := RolePolicy("superuser")
	if unknownScopes.AllowsEndpointRead() || unknownPerms.MembersRead || unknownPerms.MembersWrite {
		t.Fatal("unknown role must grant zero capabilities")
	}
}

func TestCookieNamesFlagsCSRFAndCORS(t *testing.T) {
	saProd, err := NewSessionAuthenticator(&stubSessionDB{}, SessionConfig{
		AllowedOrigins: []string{"https://console.example.test"},
		IdleTTL:        24 * time.Hour,
		AbsoluteTTL:    7 * 24 * time.Hour,
		MaxActive:      5,
	}, nil)
	if err != nil {
		t.Fatal(err)
	}
	if saProd.CookieName() != prodSessionCookieName {
		t.Fatalf("prod cookie name = %q", saProd.CookieName())
	}
	cProd := saProd.sessionCookie("tok", time.Now().Add(time.Hour))
	if !cProd.HttpOnly || !cProd.Secure || cProd.SameSite != http.SameSiteLaxMode || cProd.Domain != "" || cProd.Path != "/" {
		t.Fatalf("unexpected prod cookie attributes: %+v", cProd)
	}

	saDev, err := NewSessionAuthenticator(&stubSessionDB{}, SessionConfig{
		CookieInsecureDev: true,
		IdleTTL:           time.Hour,
		AbsoluteTTL:       2 * time.Hour,
		MaxActive:         2,
	}, nil)
	if err != nil {
		t.Fatal(err)
	}
	if saDev.CookieName() != devSessionCookieName {
		t.Fatalf("dev cookie name = %q", saDev.CookieName())
	}
	cDev := saDev.sessionCookie("tok", time.Now().Add(time.Hour))
	if cDev.Secure || !cDev.HttpOnly {
		t.Fatalf("unexpected dev cookie attributes: %+v", cDev)
	}

	// CSRF checks on unsafe method: missing Origin rejected even with Sec-Fetch-Site: same-origin.
	reqMissingOrigin := httptest.NewRequest(http.MethodPost, "https://api.example.test/v1/auth/logout", nil)
	reqMissingOrigin.TLS = &tls.ConnectionState{}
	reqMissingOrigin.Header.Set("Sec-Fetch-Site", "same-origin")
	if err := saProd.validateCSRF(reqMissingOrigin, nil); err == nil || err.Code != "csrf_origin_required" {
		t.Fatalf("expected csrf_origin_required, got %+v", err)
	}

	// Untrusted cross-site Origin rejected.
	reqEvilOrigin := httptest.NewRequest(http.MethodPost, "https://api.example.test/v1/auth/logout", nil)
	reqEvilOrigin.TLS = &tls.ConnectionState{}
	reqEvilOrigin.Header.Set("Origin", "https://evil.example.net")
	reqEvilOrigin.Header.Set("Sec-Fetch-Site", "cross-site")
	if err := saProd.validateCSRF(reqEvilOrigin, nil); err == nil || err.Code != "csrf_origin_forbidden" {
		t.Fatalf("expected csrf_origin_forbidden, got %+v", err)
	}

	// Explicitly allowlisted Origin accepted cleanly and echoed without wildcard '*'.
	reqAllowedOrigin := httptest.NewRequest(http.MethodOptions, "https://api.example.test/v1/auth/me", nil)
	reqAllowedOrigin.Header.Set("Origin", "https://console.example.test")
	reqAllowedOrigin.Header.Set("Access-Control-Request-Method", "GET")
	rec := httptest.NewRecorder()
	if !saProd.applyCORS(rec, reqAllowedOrigin) {
		t.Fatal("expected preflight CORS handling")
	}
	if rec.Header().Get("Access-Control-Allow-Origin") != "https://console.example.test" ||
		rec.Header().Get("Access-Control-Allow-Credentials") != "true" {
		t.Fatalf("unexpected CORS headers: %+v", rec.Header())
	}
}

func TestHumanSessionRejectsMixedCredsAndEventsIngest(t *testing.T) {
	rawTok, _, _ := session.Generate(rand.Reader)
	orgID := "019a0000-0000-7000-8000-000000000010"
	now := time.Now().UTC()
	db := &stubSessionDB{
		authRow: &session.AuthRecord{
			Record: session.Record{
				ID:                   "019a0000-0000-7000-8000-000000000020",
				UserID:               "019a0000-0000-7000-8000-000000000030",
				ActiveOrganizationID: &orgID,
				IdleExpiresAt:        now.Add(time.Hour),
				AbsoluteExpiresAt:    now.Add(2 * time.Hour),
			},
			UserStatus: "active",
		},
		memRow: &membership.AuthMembership{
			MemberID:           "019a0000-0000-7000-8000-000000000040",
			OrganizationID:     orgID,
			OrganizationStatus: "active",
			Role:               membership.RoleOwner,
		},
	}

	logger := slog.New(slog.NewTextHandler(io.Discard, nil))
	svc, err := NewService(db, stubManagementProvider{}, 100, logger, rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	auth, err := NewAuthenticator(stubManagementKeyQuerier{}, apikey.NewVerifier())
	if err != nil {
		t.Fatal(err)
	}
	h, err := NewHandler(svc, auth, &stubManagementEvents{}, logger)
	if err != nil {
		t.Fatal(err)
	}
	sa, err := NewSessionAuthenticator(db, SessionConfig{
		CookieInsecureDev: true,
		IdleTTL:           time.Hour,
		AbsoluteTTL:       2 * time.Hour,
		MaxActive:         5,
	}, observability.New())
	if err != nil {
		t.Fatal(err)
	}
	h.SetSessionAuthenticator(sa)

	// 1. Mixed Bearer + Session Cookie must fail closed with 401 ambiguous_credentials.
	reqMixed := httptest.NewRequest(http.MethodGet, "http://api.example.test/v1/deliveries", nil)
	reqMixed.Header.Set("Authorization", "Bearer some-token")
	reqMixed.AddCookie(&http.Cookie{Name: devSessionCookieName, Value: rawTok})
	recMixed := httptest.NewRecorder()
	h.ServeHTTP(recMixed, reqMixed)
	if recMixed.Code != http.StatusUnauthorized || !strings.Contains(recMixed.Body.String(), "ambiguous_credentials") {
		t.Fatalf("mixed credentials = (%d, %s), want 401 ambiguous_credentials", recMixed.Code, recMixed.Body.String())
	}

	// 2. Authenticated Owner human session must still be rejected on POST /v1/events (403 api_key_required).
	reqIngest := httptest.NewRequest(http.MethodPost, "http://api.example.test/v1/events", strings.NewReader(`{"event_type":"a","payload":{}}`))
	reqIngest.Header.Set("Origin", "http://api.example.test")
	reqIngest.Header.Set("Content-Type", "application/json")
	reqIngest.Header.Set("Idempotency-Key", "k1")
	reqIngest.AddCookie(&http.Cookie{Name: devSessionCookieName, Value: rawTok})
	recIngest := httptest.NewRecorder()
	h.ServeHTTP(recIngest, reqIngest)
	if recIngest.Code != http.StatusForbidden || !strings.Contains(recIngest.Body.String(), "api_key_required") {
		t.Fatalf("human POST /v1/events = (%d, %s), want 403 api_key_required", recIngest.Code, recIngest.Body.String())
	}

	// 3. API key on /v1/auth/me must fail with 403 session_required.
	reqMeKey := httptest.NewRequest(http.MethodGet, "http://api.example.test/v1/auth/me", nil)
	reqMeKey.Header.Set("Authorization", "Bearer some-token")
	recMeKey := httptest.NewRecorder()
	h.ServeHTTP(recMeKey, reqMeKey)
	if recMeKey.Code != http.StatusForbidden || !strings.Contains(recMeKey.Body.String(), "session_required") {
		t.Fatalf("API key GET /v1/auth/me = (%d, %s), want 403 session_required", recMeKey.Code, recMeKey.Body.String())
	}
}

func TestLoginRateLimiterBounds(t *testing.T) {
	limiter := NewLoginRateLimiter(nil)
	now := time.Unix(1700000000, 0).UTC()
	limiter.SetClock(func() time.Time { return now })

	// First 5 attempts for same email pass, 6th throttles.
	for i := 0; i < 5; i++ {
		if ok, _ := limiter.Allow("192.0.2.1", "victim@example.test"); !ok {
			t.Fatalf("attempt %d unexpectedly throttled", i)
		}
	}
	if ok, retry := limiter.Allow("192.0.2.1", "victim@example.test"); ok || retry < 1 {
		t.Fatalf("6th attempt = (%t, %d), want (false, >=1)", ok, retry)
	}
}

type stubManagementProvider struct{}

func (stubManagementProvider) Wrap(context.Context, []byte, kek.Context) (kek.Wrapped, error) {
	return kek.Wrapped{}, context.DeadlineExceeded
}

func (stubManagementProvider) Unwrap(context.Context, kek.Wrapped, kek.Context) ([]byte, error) {
	return nil, context.DeadlineExceeded
}

func (stubManagementProvider) CurrentKID() string { return "stub-kid" }

type stubManagementKeyQuerier struct{}

func (stubManagementKeyQuerier) QueryRow(context.Context, string, ...any) pgx.Row {
	return errPgRow{err: pgx.ErrNoRows}
}

func (stubManagementKeyQuerier) Query(context.Context, string, ...any) (pgx.Rows, error) {
	return nil, pgx.ErrNoRows
}

type stubManagementEvents struct{}

func (stubManagementEvents) AcceptEvent(context.Context, eventapp.AcceptInput) (eventapp.Result, error) {
	return eventapp.Result{}, context.DeadlineExceeded
}

// memSessionDB provides a stateful transactional test double supporting
// per-user serialization and deterministic concurrency barriers for F-01/F-03/F-07.
type memSessionDB struct {
	mu       sync.Mutex
	userLock sync.Mutex
	dbNow    func() time.Time

	users         map[string]user.Record
	sessions      map[string]session.Record
	memberships   map[string]map[string]string // userID -> orgID -> role
	orgs          map[string]string            // orgID -> status
	auditCount    int
	secEventCount int

	onBeforeUserLock func(op string)
}

func newMemSessionDB(now time.Time) *memSessionDB {
	cur := now.UTC()
	return &memSessionDB{
		dbNow:       func() time.Time { return cur },
		users:       make(map[string]user.Record),
		sessions:    make(map[string]session.Record),
		memberships: make(map[string]map[string]string),
		orgs:        make(map[string]string),
	}
}

func (db *memSessionDB) nowUTC() time.Time {
	return db.dbNow().UTC()
}

func (db *memSessionDB) BeginTx(_ context.Context, _ pgx.TxOptions) (pgx.Tx, error) {
	return &memSessionTx{db: db}, nil
}

func (db *memSessionDB) QueryRow(_ context.Context, sql string, args ...any) pgx.Row {
	db.mu.Lock()
	defer db.mu.Unlock()
	return db.queryRowLocked(sql, args...)
}

func (db *memSessionDB) Query(_ context.Context, sql string, args ...any) (pgx.Rows, error) {
	db.mu.Lock()
	defer db.mu.Unlock()
	if strings.Contains(sql, "FROM organization_members m") && len(args) > 0 {
		uid, _ := args[0].(string)
		var items []membership.UserOrganization
		for orgID, role := range db.memberships[uid] {
			items = append(items, membership.UserOrganization{
				OrganizationID:     orgID,
				OrganizationName:   "org-" + orgID,
				OrganizationStatus: db.orgs[orgID],
				MemberID:           orgID,
				Role:               role,
			})
		}
		return &sliceRows{
			data: func() [][]any {
				rows := make([][]any, 0, len(items))
				for _, it := range items {
					rows = append(rows, []any{it.OrganizationID, it.OrganizationName, it.OrganizationStatus, it.MemberID, it.Role})
				}
				return rows
			}(),
		}, nil
	}
	return &sliceRows{}, nil
}

func (db *memSessionDB) Exec(_ context.Context, sql string, args ...any) (pgconn.CommandTag, error) {
	db.mu.Lock()
	defer db.mu.Unlock()
	db.execLocked(sql, args...)
	return pgconn.NewCommandTag("UPDATE 1"), nil
}

func (db *memSessionDB) queryRowLocked(sql string, args ...any) pgx.Row {
	now := db.nowUTC()
	switch {
	case strings.Contains(sql, "SELECT now()"):
		return fnPgRow{scan: func(dest ...any) error {
			*dest[0].(*time.Time) = now
			return nil
		}}
	case strings.Contains(sql, "FROM users WHERE id ="):
		uid := args[0].(string)
		u, ok := db.users[uid]
		if !ok {
			return errPgRow{err: pgx.ErrNoRows}
		}
		return userScanRow(u)
	case strings.Contains(sql, "FROM users WHERE lower(email)"):
		email := strings.ToLower(strings.TrimSpace(args[0].(string)))
		for _, u := range db.users {
			if strings.ToLower(u.Email) == email {
				return userScanRow(u)
			}
		}
		return errPgRow{err: pgx.ErrNoRows}
	case strings.Contains(sql, "FROM organization_members m") && strings.Contains(sql, "WHERE m.organization_id ="):
		orgID := args[0].(string)
		uid := args[1].(string)
		role, ok := db.memberships[uid][orgID]
		if !ok {
			return errPgRow{err: pgx.ErrNoRows}
		}
		st := db.orgs[orgID]
		return fnPgRow{scan: func(dest ...any) error {
			*dest[0].(*string) = orgID
			*dest[1].(*string) = orgID
			*dest[2].(*string) = st
			*dest[3].(*string) = role
			return nil
		}}
	case strings.Contains(sql, "UPDATE user_sessions") && strings.Contains(sql, "AND revoked_at IS NULL") && strings.Contains(sql, "AND idle_expires_at > now()"):
		uid := args[0].(string)
		sid := args[1].(string)
		rec, ok := db.sessions[sid]
		if !ok || rec.UserID != uid || rec.RevokedAt != nil || !rec.IdleExpiresAt.After(now) || !rec.AbsoluteExpiresAt.After(now) {
			return errPgRow{err: pgx.ErrNoRows}
		}
		rev := now
		rec.RevokedAt = &rev
		db.sessions[sid] = rec
		return fnPgRow{scan: func(dest ...any) error {
			*dest[0].(*string) = rec.ID
			return nil
		}}
	case strings.Contains(sql, "UPDATE user_sessions") && strings.Contains(sql, "COALESCE(revoked_at"):
		uid := args[0].(string)
		sid := args[1].(string)
		rec, ok := db.sessions[sid]
		if !ok || rec.UserID != uid {
			return errPgRow{err: pgx.ErrNoRows}
		}
		if rec.RevokedAt == nil {
			rev := now
			rec.RevokedAt = &rev
			db.sessions[sid] = rec
		}
		return fnPgRow{scan: func(dest ...any) error {
			*dest[0].(*string) = rec.ID
			return nil
		}}
	case strings.Contains(sql, "INSERT INTO user_sessions"):
		id := args[0].(string)
		uid := args[1].(string)
		activeOrg := args[2].(*string)
		hash := append([]byte(nil), args[3].([]byte)...)
		ip := args[4].(*string)
		ua := args[5].(*string)
		idleExp := args[6].(time.Time).UTC()
		absExp := args[7].(time.Time).UTC()
		if !idleExp.After(now) || absExp.Before(idleExp) {
			return errPgRow{err: &pgconn.PgError{Code: "23514", ConstraintName: "chk_user_sessions_expiry"}}
		}
		rec := session.Record{
			ID:                   id,
			UserID:               uid,
			ActiveOrganizationID: activeOrg,
			TokenHash:            hash,
			IP:                   ip,
			UserAgent:            ua,
			CreatedAt:            now,
			LastSeenAt:           now,
			IdleExpiresAt:        idleExp,
			AbsoluteExpiresAt:    absExp,
		}
		db.sessions[id] = rec
		return fnPgRow{scan: func(dest ...any) error {
			*dest[0].(*string) = rec.ID
			*dest[1].(*string) = rec.UserID
			*dest[2].(**string) = rec.ActiveOrganizationID
			*dest[3].(**string) = rec.IP
			*dest[4].(**string) = rec.UserAgent
			*dest[5].(*time.Time) = rec.CreatedAt
			*dest[6].(*time.Time) = rec.LastSeenAt
			*dest[7].(*time.Time) = rec.IdleExpiresAt
			*dest[8].(*time.Time) = rec.AbsoluteExpiresAt
			*dest[9].(**time.Time) = rec.RevokedAt
			return nil
		}}
	case strings.Contains(sql, "UPDATE users"):
		uid := args[0].(string)
		newHash := args[1].(string)
		u, ok := db.users[uid]
		if !ok {
			return errPgRow{err: pgx.ErrNoRows}
		}
		u.PasswordHash = &newHash
		if ns, ok := args[2].(*string); ok && ns != nil {
			u.Status = *ns
		}
		u.UpdatedAt = now
		db.users[uid] = u
		return userScanRow(u)
	case strings.Contains(sql, "INSERT INTO audit_logs"):
		db.auditCount++
		return fnPgRow{scan: func(dest ...any) error {
			*dest[0].(*string) = args[0].(string)
			return nil
		}}
	case strings.Contains(sql, "INSERT INTO user_security_events"):
		db.secEventCount++
		return fnPgRow{scan: func(dest ...any) error {
			*dest[0].(*string) = args[0].(string)
			return nil
		}}
	}
	return errPgRow{err: pgx.ErrNoRows}
}

func (db *memSessionDB) execLocked(sql string, args ...any) {
	now := db.nowUTC()
	switch {
	case strings.Contains(sql, "UPDATE user_sessions") && strings.Contains(sql, "SET revoked_at = now()") && strings.Contains(sql, "WHERE user_id = $1::uuid AND revoked_at IS NULL"):
		uid := args[0].(string)
		rev := now
		for id, s := range db.sessions {
			if s.UserID == uid && s.RevokedAt == nil {
				s.RevokedAt = &rev
				db.sessions[id] = s
			}
		}
	case strings.Contains(sql, "UPDATE user_sessions") && strings.Contains(sql, "OFFSET $3"):
		uid := args[0].(string)
		cutoff := args[1].(time.Time).UTC()
		maxActive := args[2].(int)
		var live []session.Record
		for _, s := range db.sessions {
			if s.UserID == uid && s.RevokedAt == nil && s.IdleExpiresAt.After(cutoff) && s.AbsoluteExpiresAt.After(cutoff) {
				live = append(live, s)
			}
		}
		sort.Slice(live, func(i, j int) bool {
			if !live[i].CreatedAt.Equal(live[j].CreatedAt) {
				return live[i].CreatedAt.After(live[j].CreatedAt)
			}
			return live[i].ID > live[j].ID
		})
		for i := maxActive; i < len(live); i++ {
			s := live[i]
			rev := now
			s.RevokedAt = &rev
			db.sessions[s.ID] = s
		}
	case strings.Contains(sql, "UPDATE users SET last_login_at"):
		uid := args[0].(string)
		if u, ok := db.users[uid]; ok {
			t := now
			u.LastLoginAt = &t
			u.UpdatedAt = t
			db.users[uid] = u
		}
	}
}

func userScanRow(u user.Record) pgx.Row {
	return fnPgRow{scan: func(dest ...any) error {
		*dest[0].(*string) = u.ID
		*dest[1].(*string) = u.Email
		*dest[2].(*string) = u.Name
		*dest[3].(**string) = u.PasswordHash
		*dest[4].(**time.Time) = u.PasswordUpdatedAt
		*dest[5].(*string) = u.Status
		*dest[6].(*bool) = u.MFAEnabled
		*dest[7].(**time.Time) = u.LastLoginAt
		*dest[8].(*time.Time) = u.CreatedAt
		*dest[9].(*time.Time) = u.UpdatedAt
		return nil
	}}
}

type memSessionTx struct {
	pgx.Tx
	db         *memSessionDB
	lockedUser bool
	rolledBack bool
	committed  bool
}

func (tx *memSessionTx) unlockUser() {
	if tx.lockedUser {
		tx.lockedUser = false
		tx.db.userLock.Unlock()
	}
}

func (tx *memSessionTx) Commit(context.Context) error {
	tx.committed = true
	tx.unlockUser()
	return nil
}

func (tx *memSessionTx) Rollback(context.Context) error {
	if !tx.committed && !tx.rolledBack {
		tx.rolledBack = true
	}
	tx.unlockUser()
	return nil
}

func (tx *memSessionTx) QueryRow(_ context.Context, sql string, args ...any) pgx.Row {
	if strings.Contains(sql, "FOR NO KEY UPDATE") && strings.Contains(sql, "FROM users") && !tx.lockedUser {
		if tx.db.onBeforeUserLock != nil {
			tx.db.onBeforeUserLock("user_lock")
		}
		tx.db.userLock.Lock()
		tx.lockedUser = true
	}
	tx.db.mu.Lock()
	defer tx.db.mu.Unlock()
	return tx.db.queryRowLocked(sql, args...)
}

func (tx *memSessionTx) Query(ctx context.Context, sql string, args ...any) (pgx.Rows, error) {
	return tx.db.Query(ctx, sql, args...)
}

func (tx *memSessionTx) Exec(_ context.Context, sql string, args ...any) (pgconn.CommandTag, error) {
	tx.db.mu.Lock()
	defer tx.db.mu.Unlock()
	tx.db.execLocked(sql, args...)
	return pgconn.NewCommandTag("UPDATE 1"), nil
}

type sliceRows struct {
	pgx.Rows
	data [][]any
	idx  int
}

func (r *sliceRows) Close()     {}
func (r *sliceRows) Err() error { return nil }
func (r *sliceRows) Next() bool { return r.idx < len(r.data) }
func (r *sliceRows) Scan(dest ...any) error {
	row := r.data[r.idx]
	r.idx++
	for i := range dest {
		switch ptr := dest[i].(type) {
		case *string:
			*ptr = row[i].(string)
		}
	}
	return nil
}

func countLiveSessions(db *memSessionDB, uid string) int {
	db.mu.Lock()
	defer db.mu.Unlock()
	n := 0
	for _, s := range db.sessions {
		if s.UserID == uid && s.RevokedAt == nil {
			n++
		}
	}
	return n
}

func TestF01SwitchOrganizationPreventsSessionResurrectionAndRaces(t *testing.T) {
	baseNow := time.Date(2026, 12, 3, 12, 0, 0, 0, time.UTC)
	userID := "019a0000-0000-7000-8000-000000000001"
	orgID := "019a0000-0000-7000-8000-000000000010"

	makeFixture := func() (*memSessionDB, *SessionAuthenticator, AuthenticatedHuman) {
		db := newMemSessionDB(baseNow)
		sessID := "019a0000-0000-7000-8000-000000000101"
		db.users[userID] = user.Record{
			ID: userID, Email: "owner@example.test", Name: "Owner", Status: user.StatusActive,
		}
		db.orgs[orgID] = "active"
		db.memberships[userID] = map[string]string{orgID: membership.RoleOwner}
		_, hash, _ := session.Generate(rand.Reader)
		db.sessions[sessID] = session.Record{
			ID:                sessID,
			UserID:            userID,
			TokenHash:         hash,
			CreatedAt:         baseNow.Add(-time.Minute),
			LastSeenAt:        baseNow.Add(-time.Minute),
			IdleExpiresAt:     baseNow.Add(time.Hour),
			AbsoluteExpiresAt: baseNow.Add(2 * time.Hour),
		}
		sa, err := NewSessionAuthenticator(db, SessionConfig{
			CookieInsecureDev: true,
			IdleTTL:           time.Hour,
			AbsoluteTTL:       2 * time.Hour,
			MaxActive:         5,
		}, nil)
		if err != nil {
			t.Fatal(err)
		}
		sa.SetClock(func() time.Time { return baseNow })
		auth := AuthenticatedHuman{
			Session: session.AuthRecord{
				Record:     db.sessions[sessID],
				UserStatus: user.StatusActive,
			},
			Identity: Identity{
				ActorType: "user",
				UserID:    userID,
				SessionID: sessID,
			},
		}
		return db, sa, auth
	}

	// 1. Org switch racing with Logout.
	t.Run("switch_vs_logout", func(t *testing.T) {
		db, sa, auth := makeFixture()
		entered := make(chan struct{})
		release := make(chan struct{})
		var once sync.Once
		db.onBeforeUserLock = func(string) {
			once.Do(func() {
				close(entered)
				<-release
			})
		}

		errCh := make(chan error, 1)
		go func() {
			_, err := sa.SwitchActiveOrganization(context.Background(), auth, orgID, RequestMeta{})
			errCh <- err
		}()
		<-entered
		if err := sa.Logout(context.Background(), auth.Identity, RequestMeta{}); err != nil {
			t.Fatalf("logout failed: %v", err)
		}
		close(release)
		err := <-errCh
		var httpErr *HTTPError
		if !errors.As(err, &httpErr) || httpErr.Code != "invalid_session" {
			t.Fatalf("switch after logout = %v, want invalid_session", err)
		}
		if live := countLiveSessions(db, userID); live != 0 {
			t.Fatalf("live session count = %d, want 0 (session resurrected)", live)
		}
	})

	// 2. Org switch racing with LogoutAll.
	t.Run("switch_vs_logout_all", func(t *testing.T) {
		db, sa, auth := makeFixture()
		entered := make(chan struct{})
		release := make(chan struct{})
		var once sync.Once
		db.onBeforeUserLock = func(string) {
			once.Do(func() {
				close(entered)
				<-release
			})
		}
		errCh := make(chan error, 1)
		go func() {
			_, err := sa.SwitchActiveOrganization(context.Background(), auth, orgID, RequestMeta{})
			errCh <- err
		}()
		<-entered
		if err := sa.LogoutAll(context.Background(), auth.Identity, RequestMeta{}); err != nil {
			t.Fatalf("logout-all failed: %v", err)
		}
		close(release)
		err := <-errCh
		var httpErr *HTTPError
		if !errors.As(err, &httpErr) || httpErr.Code != "invalid_session" {
			t.Fatalf("switch after logout-all = %v, want invalid_session", err)
		}
		if live := countLiveSessions(db, userID); live != 0 {
			t.Fatalf("live session count = %d, want 0", live)
		}
	})

	// 3. Two concurrent switches with the same original session: exactly one succeeds.
	t.Run("two_concurrent_switches", func(t *testing.T) {
		db, sa, auth := makeFixture()
		start := make(chan struct{})
		type outcome struct {
			res SwitchOrgResult
			err error
		}
		out := make(chan outcome, 2)
		for i := 0; i < 2; i++ {
			go func() {
				<-start
				r, err := sa.SwitchActiveOrganization(context.Background(), auth, orgID, RequestMeta{})
				out <- outcome{r, err}
			}()
		}
		close(start)
		o1, o2 := <-out, <-out
		successes := 0
		failures := 0
		for _, o := range []outcome{o1, o2} {
			if o.err == nil {
				successes++
			} else {
				var httpErr *HTTPError
				if !errors.As(o.err, &httpErr) || httpErr.Code != "invalid_session" {
					t.Fatalf("losing switch error = %v, want invalid_session", o.err)
				}
				failures++
			}
		}
		if successes != 1 || failures != 1 || countLiveSessions(db, userID) != 1 {
			t.Fatalf("concurrent switches: successes=%d failures=%d live=%d", successes, failures, countLiveSessions(db, userID))
		}
	})

	// 4. Disabled user transition racing with org switch.
	t.Run("switch_vs_disabled_user", func(t *testing.T) {
		db, sa, auth := makeFixture()
		entered := make(chan struct{})
		release := make(chan struct{})
		var once sync.Once
		db.onBeforeUserLock = func(string) {
			once.Do(func() {
				close(entered)
				<-release
			})
		}
		errCh := make(chan error, 1)
		go func() {
			_, err := sa.SwitchActiveOrganization(context.Background(), auth, orgID, RequestMeta{})
			errCh <- err
		}()
		<-entered
		db.mu.Lock()
		u := db.users[userID]
		u.Status = user.StatusDisabled
		db.users[userID] = u
		db.mu.Unlock()
		close(release)
		err := <-errCh
		var httpErr *HTTPError
		if !errors.As(err, &httpErr) || httpErr.Code != "invalid_session" {
			t.Fatalf("switch for disabled user = %v, want invalid_session", err)
		}
		if live := countLiveSessions(db, userID); live != 1 {
			// Original unrevoked row was not replaced by a newly minted session; no new session created.
			t.Fatalf("unexpected new session count = %d", live)
		}
	})
}

func TestF03ChangePasswordPreventsStaleOverwriteAndSessionResurrection(t *testing.T) {
	baseNow := time.Date(2026, 12, 3, 12, 0, 0, 0, time.UTC)
	userID := "019a0000-0000-7000-8000-000000000002"
	oldPW := "Initial-Secret-Password-123!"
	newPW1 := "Rotated-Secret-Password-456!"
	newPW2 := "Concurrent-Secret-Password-789!"

	newFixture := func() (*memSessionDB, *SessionAuthenticator, AuthenticatedHuman, string) {
		db := newMemSessionDB(baseNow)
		oldHash, err := phc.Hash(oldPW)
		if err != nil {
			t.Fatal(err)
		}
		sessID := "019a0000-0000-7000-8000-000000000201"
		db.users[userID] = user.Record{
			ID: userID, Email: "pwuser@example.test", Name: "PW User", Status: user.StatusActive, PasswordHash: &oldHash,
		}
		_, tokHash, _ := session.Generate(rand.Reader)
		db.sessions[sessID] = session.Record{
			ID:                sessID,
			UserID:            userID,
			TokenHash:         tokHash,
			CreatedAt:         baseNow.Add(-time.Minute),
			LastSeenAt:        baseNow.Add(-time.Minute),
			IdleExpiresAt:     baseNow.Add(time.Hour),
			AbsoluteExpiresAt: baseNow.Add(2 * time.Hour),
		}
		sa, err := NewSessionAuthenticator(db, SessionConfig{
			CookieInsecureDev: true,
			IdleTTL:           time.Hour,
			AbsoluteTTL:       2 * time.Hour,
			MaxActive:         5,
		}, nil)
		if err != nil {
			t.Fatal(err)
		}
		sa.SetClock(func() time.Time { return baseNow })
		auth := AuthenticatedHuman{
			Session: session.AuthRecord{
				Record:     db.sessions[sessID],
				UserStatus: user.StatusActive,
			},
			Identity: Identity{
				ActorType: "user",
				UserID:    userID,
				SessionID: sessID,
			},
		}
		return db, sa, auth, oldHash
	}

	// 1. Password change racing with LogoutAll.
	t.Run("change_password_vs_logout_all", func(t *testing.T) {
		db, sa, auth, oldHash := newFixture()
		entered := make(chan struct{})
		release := make(chan struct{})
		var once sync.Once
		db.onBeforeUserLock = func(string) {
			once.Do(func() {
				close(entered)
				<-release
			})
		}
		errCh := make(chan error, 1)
		go func() {
			_, _, err := sa.ChangePassword(context.Background(), auth, oldPW, newPW1, RequestMeta{})
			errCh <- err
		}()
		<-entered
		if err := sa.LogoutAll(context.Background(), auth.Identity, RequestMeta{}); err != nil {
			t.Fatal(err)
		}
		close(release)
		err := <-errCh
		var httpErr *HTTPError
		if !errors.As(err, &httpErr) || httpErr.Code != "invalid_session" {
			t.Fatalf("change password after logout-all = %v, want invalid_session", err)
		}
		if countLiveSessions(db, userID) != 0 {
			t.Fatal("password change resurrected a revoked session after logout-all")
		}
		if *db.users[userID].PasswordHash != oldHash {
			t.Fatal("password hash modified despite revoked session")
		}
	})

	// 2. Password change racing with individual session revocation.
	t.Run("change_password_vs_individual_session_revoke", func(t *testing.T) {
		db, sa, auth, oldHash := newFixture()
		entered := make(chan struct{})
		release := make(chan struct{})
		var once sync.Once
		db.onBeforeUserLock = func(string) {
			once.Do(func() {
				close(entered)
				<-release
			})
		}
		errCh := make(chan error, 1)
		go func() {
			_, _, err := sa.ChangePassword(context.Background(), auth, oldPW, newPW1, RequestMeta{})
			errCh <- err
		}()
		<-entered
		if err := sa.RevokeOwnedSession(context.Background(), auth.Identity, auth.Identity.SessionID, RequestMeta{}); err != nil {
			t.Fatal(err)
		}
		close(release)
		err := <-errCh
		var httpErr *HTTPError
		if !errors.As(err, &httpErr) || httpErr.Code != "invalid_session" {
			t.Fatalf("change password after single session revoke = %v, want invalid_session", err)
		}
		if countLiveSessions(db, userID) != 0 || *db.users[userID].PasswordHash != oldHash {
			t.Fatal("revoked session resurrected or password overwritten")
		}
	})

	// 3. Two concurrent password changes based on the same old password.
	t.Run("concurrent_change_password_same_old", func(t *testing.T) {
		db, sa, auth1, _ := newFixture()
		sess2ID := "019a0000-0000-7000-8000-000000000202"
		_, tok2Hash, _ := session.Generate(rand.Reader)
		db.sessions[sess2ID] = session.Record{
			ID: sess2ID, UserID: userID, TokenHash: tok2Hash,
			CreatedAt: baseNow.Add(-time.Minute), LastSeenAt: baseNow.Add(-time.Minute),
			IdleExpiresAt: baseNow.Add(time.Hour), AbsoluteExpiresAt: baseNow.Add(2 * time.Hour),
		}
		auth2 := auth1
		auth2.Session.Record = db.sessions[sess2ID]
		auth2.Identity.SessionID = sess2ID

		// Synchronize both calls right after Argon2id verify, before locking user row.
		var ready sync.WaitGroup
		ready.Add(2)
		release := make(chan struct{})
		db.onBeforeUserLock = func(string) {
			ready.Done()
			<-release
		}

		type res struct {
			pw  string
			err error
		}
		out := make(chan res, 2)
		go func() {
			_, _, err := sa.ChangePassword(context.Background(), auth1, oldPW, newPW1, RequestMeta{})
			out <- res{newPW1, err}
		}()
		go func() {
			_, _, err := sa.ChangePassword(context.Background(), auth2, oldPW, newPW2, RequestMeta{})
			out <- res{newPW2, err}
		}()
		ready.Wait()
		db.onBeforeUserLock = nil
		close(release)

		r1, r2 := <-out, <-out
		var winnerPW string
		var failErr error
		if r1.err == nil && r2.err != nil {
			winnerPW, failErr = r1.pw, r2.err
		} else if r2.err == nil && r1.err != nil {
			winnerPW, failErr = r2.pw, r1.err
		} else {
			t.Fatalf("expected 1 win + 1 fail, got r1=%v r2=%v", r1, r2)
		}
		var httpErr *HTTPError
		if !errors.As(failErr, &httpErr) || (httpErr.Code != "invalid_credentials" && httpErr.Code != "invalid_session") {
			t.Fatalf("unexpected losing error: %v", failErr)
		}
		if err := sa.verifier.Verify(context.Background(), winnerPW, *db.users[userID].PasswordHash); err != nil {
			t.Fatalf("stored hash does not match winner password: %v", err)
		}
		if countLiveSessions(db, userID) != 1 {
			t.Fatalf("live sessions = %d, want 1", countLiveSessions(db, userID))
		}
	})

	// 4. Operator password reset racing with authenticated password change.
	t.Run("operator_reset_vs_change_password", func(t *testing.T) {
		db, sa, auth, _ := newFixture()
		adminResetPW := "Operator-Reset-Passphrase-999!"
		adminHash, err := phc.Hash(adminResetPW)
		if err != nil {
			t.Fatal(err)
		}
		entered := make(chan struct{})
		release := make(chan struct{})
		var once sync.Once
		db.onBeforeUserLock = func(string) {
			once.Do(func() {
				close(entered)
				<-release
			})
		}
		errCh := make(chan error, 1)
		go func() {
			_, _, err := sa.ChangePassword(context.Background(), auth, oldPW, newPW1, RequestMeta{})
			errCh <- err
		}()
		<-entered
		db.mu.Lock()
		u := db.users[userID]
		u.PasswordHash = &adminHash
		db.users[userID] = u
		db.mu.Unlock()
		close(release)
		err = <-errCh
		var httpErr *HTTPError
		if !errors.As(err, &httpErr) || httpErr.Code != "invalid_credentials" {
			t.Fatalf("change password after operator hash change = %v, want invalid_credentials", err)
		}
		if *db.users[userID].PasswordHash != adminHash {
			t.Fatal("stale password change overwrote operator password reset")
		}
		_ = sha256.Size
	})
}

func TestF07SwitchOrganizationConsistentDBTimeAndNearExpiry(t *testing.T) {
	dbNow := time.Date(2026, 12, 3, 12, 0, 0, 0, time.UTC)
	userID := "019a0000-0000-7000-8000-000000000003"
	orgID := "019a0000-0000-7000-8000-000000000011"

	setup := func(goClock, dbClock, absExp time.Time) (*memSessionDB, *SessionAuthenticator, AuthenticatedHuman) {
		db := newMemSessionDB(dbClock)
		sessID := "019a0000-0000-7000-8000-000000000301"
		db.users[userID] = user.Record{ID: userID, Email: "skew@example.test", Name: "Skew", Status: user.StatusActive}
		db.orgs[orgID] = "active"
		db.memberships[userID] = map[string]string{orgID: membership.RoleOwner}
		_, tokHash, _ := session.Generate(rand.Reader)
		db.sessions[sessID] = session.Record{
			ID:                sessID,
			UserID:            userID,
			TokenHash:         tokHash,
			CreatedAt:         dbClock.Add(-time.Hour),
			LastSeenAt:        dbClock.Add(-time.Hour),
			IdleExpiresAt:     absExp,
			AbsoluteExpiresAt: absExp,
		}
		sa, err := NewSessionAuthenticator(db, SessionConfig{
			CookieInsecureDev: true,
			IdleTTL:           time.Hour,
			AbsoluteTTL:       2 * time.Hour,
			MaxActive:         5,
		}, nil)
		if err != nil {
			t.Fatal(err)
		}
		sa.SetClock(func() time.Time { return goClock })
		auth := AuthenticatedHuman{
			Session: session.AuthRecord{
				Record:     db.sessions[sessID],
				UserStatus: user.StatusActive,
			},
			Identity: Identity{ActorType: "user", UserID: userID, SessionID: sessID},
		}
		return db, sa, auth
	}

	// 1. Rotation near absolute expiry (1 second left in DB clock): clamps idleExp to absExp cleanly.
	db1, sa1, auth1 := setup(dbNow, dbNow, dbNow.Add(time.Second))
	res1, err := sa1.SwitchActiveOrganization(context.Background(), auth1, orgID, RequestMeta{})
	if err != nil {
		t.Fatalf("near-expiry switch failed: %v", err)
	}
	inserted1 := db1.sessions[res1.SessionID]
	if !inserted1.IdleExpiresAt.Equal(inserted1.AbsoluteExpiresAt) || !inserted1.IdleExpiresAt.After(inserted1.CreatedAt) {
		t.Fatalf("unexpected clamped session expiry: created=%v idle=%v abs=%v",
			inserted1.CreatedAt, inserted1.IdleExpiresAt, inserted1.AbsoluteExpiresAt)
	}

	// 2. Absolute expiry already reached at DB clock -> clean 401 invalid_session (not 500 CHECK error).
	_, sa2, auth2 := setup(dbNow.Add(-5*time.Minute), dbNow, dbNow)
	_, err = sa2.SwitchActiveOrganization(context.Background(), auth2, orgID, RequestMeta{})
	var httpErr *HTTPError
	if !errors.As(err, &httpErr) || httpErr.Code != "invalid_session" || httpErr.Status != http.StatusUnauthorized {
		t.Fatalf("at-expiry switch = %v, want 401 invalid_session", err)
	}

	// 3. Controlled clock skew: Go wall clock lags DB clock by 10m so absExp looks future to Go but is past in DB.
	// Must fail cleanly with 401 invalid_session instead of violating chk_user_sessions_expiry (500).
	_, sa3, auth3 := setup(dbNow.Add(-10*time.Minute), dbNow, dbNow.Add(-5*time.Millisecond))
	_, err = sa3.SwitchActiveOrganization(context.Background(), auth3, orgID, RequestMeta{})
	if !errors.As(err, &httpErr) || httpErr.Code != "invalid_session" || httpErr.Status != http.StatusUnauthorized {
		t.Fatalf("skewed clock switch = %v, want 401 invalid_session", err)
	}
}

func TestF09LoginHardeningAndConcurrentMaxActive(t *testing.T) {
	baseNow := time.Date(2026, 12, 3, 12, 0, 0, 0, time.UTC)
	activeUID := "019a0000-0000-7000-8000-000000000401"
	disabledUID := "019a0000-0000-7000-8000-000000000402"
	pw := "F09-Login-Strong-Passphrase!"

	pwHash, err := phc.Hash(pw)
	if err != nil {
		t.Fatal(err)
	}

	// 1. Malformed login JSON requests are subject to pre-auth IP rate limiting before decode.
	t.Run("malformed_json_hits_preauth_limiter", func(t *testing.T) {
		db := newMemSessionDB(baseNow)
		logger := slog.New(slog.NewTextHandler(io.Discard, nil))
		svc, _ := NewService(db, stubManagementProvider{}, 100, logger, rand.Reader)
		auth, _ := NewAuthenticator(stubManagementKeyQuerier{}, apikey.NewVerifier())
		h, _ := NewHandler(svc, auth, &stubManagementEvents{}, logger)
		sa, _ := NewSessionAuthenticator(db, SessionConfig{
			CookieInsecureDev: true,
			IdleTTL:           time.Hour,
			AbsoluteTTL:       2 * time.Hour,
			MaxActive:         3,
		}, nil)
		h.SetSessionAuthenticator(sa)
		limiter := NewRateLimiter(config.APIRateLimit{
			Enabled:            true,
			PreAuthRPS:         1,
			PreAuthBurst:       2,
			IngestOrgRPS:       100,
			IngestOrgBurst:     100,
			ManagementOrgRPS:   30,
			ManagementOrgBurst: 30,
			MaxEntries:         100,
		}, nil)
		limiter.now = func() time.Time { return baseNow }
		h.SetRateLimiter(limiter)

		for i := 0; i < 2; i++ {
			req := httptest.NewRequest(http.MethodPost, "http://api.example.test/v1/auth/login", strings.NewReader("{bad-json"))
			req.RemoteAddr = "203.0.113.10:12345"
			req.Header.Set("Content-Type", "application/json")
			rec := httptest.NewRecorder()
			h.ServeHTTP(rec, req)
			if rec.Code != http.StatusBadRequest {
				t.Fatalf("malformed attempt %d = %d, want 400", i, rec.Code)
			}
		}
		req3 := httptest.NewRequest(http.MethodPost, "http://api.example.test/v1/auth/login", strings.NewReader("{bad-json"))
		req3.RemoteAddr = "203.0.113.10:12345"
		req3.Header.Set("Content-Type", "application/json")
		rec3 := httptest.NewRecorder()
		h.ServeHTTP(rec3, req3)
		if rec3.Code != http.StatusTooManyRequests || !strings.Contains(rec3.Body.String(), "rate_limit_exceeded") || rec3.Header().Get("Retry-After") == "" {
			t.Fatalf("3rd malformed login = (%d, retry=%q, %s), want 429 rate_limit_exceeded",
				rec3.Code, rec3.Header().Get("Retry-After"), rec3.Body.String())
		}
	})

	// 2. Concurrent logins serialized under user lock enforce DefaultMaxActivePerUser strictly.
	t.Run("concurrent_logins_respect_max_active", func(t *testing.T) {
		db := newMemSessionDB(baseNow)
		db.users[activeUID] = user.Record{
			ID: activeUID, Email: "maxact@example.test", Name: "MaxActive", Status: user.StatusActive, PasswordHash: &pwHash,
		}
		maxActive := session.DefaultMaxActivePerUser
		sa, err := NewSessionAuthenticator(db, SessionConfig{
			CookieInsecureDev: true,
			IdleTTL:           time.Hour,
			AbsoluteTTL:       2 * time.Hour,
			MaxActive:         maxActive,
		}, nil)
		if err != nil {
			t.Fatal(err)
		}
		sa.loginLimiter = nil // Isolate DB transaction serialization from login burst limit.

		workers := maxActive + 3
		var ready sync.WaitGroup
		ready.Add(workers)
		release := make(chan struct{})
		db.onBeforeUserLock = func(string) {
			ready.Done()
			<-release
		}
		errCh := make(chan error, workers)
		for i := 0; i < workers; i++ {
			go func() {
				_, err := sa.Login(context.Background(), "maxact@example.test", pw, RequestMeta{})
				errCh <- err
			}()
		}
		ready.Wait()
		db.onBeforeUserLock = nil
		close(release)
		for i := 0; i < workers; i++ {
			if err := <-errCh; err != nil {
				t.Fatalf("concurrent login %d failed: %v", i, err)
			}
		}
		if live := countLiveSessions(db, activeUID); live != maxActive {
			t.Fatalf("live sessions after %d concurrent logins with MaxActive=%d = %d, want %d", workers, maxActive, live, maxActive)
		}
	})

	// 2b. Login returns the locked user's profile (not stale pre-lock snapshot).
	t.Run("returns_locked_user_profile", func(t *testing.T) {
		db := newMemSessionDB(baseNow)
		db.users[activeUID] = user.Record{
			ID: activeUID, Email: "profile@example.test", Name: "Stale Name", Status: user.StatusActive, MFAEnabled: false, PasswordHash: &pwHash,
		}
		sa, err := NewSessionAuthenticator(db, SessionConfig{
			CookieInsecureDev: true,
			IdleTTL:           time.Hour,
			AbsoluteTTL:       2 * time.Hour,
			MaxActive:         5,
		}, nil)
		if err != nil {
			t.Fatal(err)
		}
		db.onBeforeUserLock = func(string) {
			db.mu.Lock()
			u := db.users[activeUID]
			u.Name = "Updated Locked Name"
			u.MFAEnabled = true
			db.users[activeUID] = u
			db.mu.Unlock()
		}
		res, err := sa.Login(context.Background(), "profile@example.test", pw, RequestMeta{})
		if err != nil {
			t.Fatalf("Login failed: %v", err)
		}
		if res.User.Name != "Updated Locked Name" || !res.User.MFAEnabled {
			t.Fatalf("Login returned stale profile %+v, want locked Name='Updated Locked Name' and MFAEnabled=true", res.User)
		}
	})

	// 3. Administrative disable racing during Argon2id cannot mint a session.
	t.Run("disable_racing_with_login_mints_zero_sessions", func(t *testing.T) {
		db := newMemSessionDB(baseNow)
		db.users[activeUID] = user.Record{
			ID: activeUID, Email: "disable-race@example.test", Name: "Disable", Status: user.StatusActive, PasswordHash: &pwHash,
		}
		sa, _ := NewSessionAuthenticator(db, SessionConfig{
			CookieInsecureDev: true,
			IdleTTL:           time.Hour,
			AbsoluteTTL:       2 * time.Hour,
			MaxActive:         5,
		}, nil)
		entered := make(chan struct{})
		release := make(chan struct{})
		var once sync.Once
		db.onBeforeUserLock = func(string) {
			once.Do(func() {
				close(entered)
				<-release
			})
		}
		errCh := make(chan error, 1)
		go func() {
			_, err := sa.Login(context.Background(), "disable-race@example.test", pw, RequestMeta{})
			errCh <- err
		}()
		<-entered
		db.mu.Lock()
		u := db.users[activeUID]
		u.Status = user.StatusDisabled
		db.users[activeUID] = u
		db.mu.Unlock()
		close(release)

		err := <-errCh
		var httpErr *HTTPError
		if !errors.As(err, &httpErr) || httpErr.Code != "invalid_credentials" {
			t.Fatalf("login after concurrent disable = %v, want invalid_credentials", err)
		}
		if live := countLiveSessions(db, activeUID); live != 0 {
			t.Fatalf("live sessions = %d, want 0 after concurrent disable", live)
		}
	})

	// 4. Unknown and disabled accounts produce indistinguishable HTTP rejections.
	t.Run("unknown_and_disabled_indistinguishable", func(t *testing.T) {
		db := newMemSessionDB(baseNow)
		db.users[disabledUID] = user.Record{
			ID: disabledUID, Email: "disabled@example.test", Name: "Disabled", Status: user.StatusDisabled, PasswordHash: &pwHash,
		}
		sa, _ := NewSessionAuthenticator(db, SessionConfig{
			CookieInsecureDev: true,
			IdleTTL:           time.Hour,
			AbsoluteTTL:       2 * time.Hour,
			MaxActive:         5,
		}, nil)
		_, errUnknown := sa.Login(context.Background(), "missing@example.test", pw, RequestMeta{})
		_, errDisabled := sa.Login(context.Background(), "disabled@example.test", pw, RequestMeta{})
		var hu, hd *HTTPError
		if !errors.As(errUnknown, &hu) || !errors.As(errDisabled, &hd) ||
			hu.Status != hd.Status || hu.Code != hd.Code || hu.Detail != hd.Detail {
			t.Fatalf("unknown=%+v vs disabled=%+v differ", hu, hd)
		}
	})
}

func TestF12OriginAndProxyTrustBehavior(t *testing.T) {
	proxyCIDR := netip.MustParsePrefix("10.0.0.0/8")

	saProd, err := NewSessionAuthenticator(&stubSessionDB{}, SessionConfig{
		CookieInsecureDev: false,
		AllowedOrigins:    []string{"https://console.example.test"},
		IdleTTL:           time.Hour,
		AbsoluteTTL:       2 * time.Hour,
		MaxActive:         5,
	}, nil)
	if err != nil {
		t.Fatal(err)
	}

	// Production unconditionally expects https://; spoofed X-Forwarded-Proto: http from trusted or untrusted peer is ignored.
	reqProdUntrusted := httptest.NewRequest(http.MethodPost, "http://api.example.test/v1/auth/logout", nil)
	reqProdUntrusted.RemoteAddr = "198.51.100.5:443"
	reqProdUntrusted.Host = "api.example.test"
	reqProdUntrusted.Header.Set("X-Forwarded-Proto", "http")
	if got := saProd.expectedSelfOrigin(reqProdUntrusted, []netip.Prefix{proxyCIDR}); got != "https://api.example.test" {
		t.Fatalf("prod expectedSelfOrigin with spoofed proto = %q, want https://api.example.test", got)
	}
	// http:// origin must be rejected on CSRF in production.
	reqProdHTTPOrigin := httptest.NewRequest(http.MethodPost, "http://api.example.test/v1/auth/logout", nil)
	reqProdHTTPOrigin.RemoteAddr = "10.1.2.3:443"
	reqProdHTTPOrigin.Host = "api.example.test"
	reqProdHTTPOrigin.Header.Set("Origin", "http://api.example.test")
	reqProdHTTPOrigin.Header.Set("X-Forwarded-Proto", "http")
	if err := saProd.validateCSRF(reqProdHTTPOrigin, []netip.Prefix{proxyCIDR}); err == nil || err.Code != "csrf_origin_forbidden" {
		t.Fatalf("prod CSRF with http Origin = %+v, want csrf_origin_forbidden", err)
	}
	// Same-site subdomain listed in HOOKFLOW_ALLOWED_ORIGINS succeeds cleanly.
	reqSameSite := httptest.NewRequest(http.MethodPost, "https://api.example.test/v1/auth/logout", nil)
	reqSameSite.TLS = &tls.ConnectionState{}
	reqSameSite.Host = "api.example.test"
	reqSameSite.Header.Set("Origin", "https://console.example.test")
	reqSameSite.Header.Set("Sec-Fetch-Site", "same-site")
	if err := saProd.validateCSRF(reqSameSite, nil); err != nil {
		t.Fatalf("same-site allowlisted Origin rejected: %+v", err)
	}
	// Malformed Host with '@' or '/' fails closed.
	reqBadHost := httptest.NewRequest(http.MethodPost, "https://api.example.test/v1/auth/logout", nil)
	reqBadHost.Host = "user@evil.example.test"
	if got := saProd.expectedSelfOrigin(reqBadHost, nil); got != "" {
		t.Fatalf("malformed Host produced %q, want empty", got)
	}

	// Dev mode (CookieInsecureDev=true, r.TLS==nil): untrusted X-Forwarded-Proto stays http; trusted proxy upgrades to https.
	saDev, err := NewSessionAuthenticator(&stubSessionDB{}, SessionConfig{
		CookieInsecureDev: true,
		IdleTTL:           time.Hour,
		AbsoluteTTL:       2 * time.Hour,
		MaxActive:         5,
	}, nil)
	if err != nil {
		t.Fatal(err)
	}
	reqDevUntrusted := httptest.NewRequest(http.MethodPost, "http://localhost:8080/v1/auth/logout", nil)
	reqDevUntrusted.RemoteAddr = "198.51.100.9:1234"
	reqDevUntrusted.Header.Set("X-Forwarded-Proto", "https")
	if got := saDev.expectedSelfOrigin(reqDevUntrusted, []netip.Prefix{proxyCIDR}); got != "http://localhost:8080" {
		t.Fatalf("dev untrusted X-Forwarded-Proto altered origin to %q, want http://localhost:8080", got)
	}
	reqDevTrusted := httptest.NewRequest(http.MethodPost, "http://localhost:8080/v1/auth/logout", nil)
	reqDevTrusted.RemoteAddr = "10.0.0.5:1234"
	reqDevTrusted.Header.Set("X-Forwarded-Proto", "https")
	if got := saDev.expectedSelfOrigin(reqDevTrusted, []netip.Prefix{proxyCIDR}); got != "https://localhost:8080" {
		t.Fatalf("dev trusted X-Forwarded-Proto origin = %q, want https://localhost:8080", got)
	}
}
