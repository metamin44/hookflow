package management

import (
	"context"
	"crypto/rand"
	"encoding/json"
	"errors"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
	"github.com/jackc/pgx/v5/pgtype"

	"github.com/metamin44/hookflow/internal/modules/apikey"
	"github.com/metamin44/hookflow/internal/modules/audit"
	"github.com/metamin44/hookflow/internal/modules/endpoint"
	"github.com/metamin44/hookflow/internal/modules/membership"
	"github.com/metamin44/hookflow/internal/modules/session"
	"github.com/metamin44/hookflow/internal/modules/user"
	"github.com/metamin44/hookflow/internal/platform/kek"
	"github.com/metamin44/hookflow/internal/platform/observability"
)

func TestMembersDecodersRejectUnknownAndInvalidFields(t *testing.T) {
	if _, _, err := decodeInvitationRequest(map[string]json.RawMessage{
		"email": json.RawMessage(`"user@example.test"`),
		"role":  json.RawMessage(`"member"`),
		"extra": json.RawMessage(`true`),
	}); err == nil || err.Code != "unknown_field" {
		t.Fatalf("expected unknown_field, got %+v", err)
	}
	if _, err := decodeInvitationTokenField(map[string]json.RawMessage{
		"token": json.RawMessage(`""`),
	}); err == nil || err.Code != "invalid_invitation_token" {
		t.Fatalf("expected invalid_invitation_token, got %+v", err)
	}
	if _, err := decodeMemberRoleRequest(map[string]json.RawMessage{}); err == nil || err.Code != "invalid_role" {
		t.Fatalf("expected invalid_role, got %+v", err)
	}
}

func TestAdminAndMemberPrivilegeEscalationGuards(t *testing.T) {
	logger := slog.New(slog.NewTextHandler(io.Discard, nil))
	svc, err := NewService(&stubSessionDB{}, stubManagementProvider{}, 100, logger, rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	ident := Identity{
		ActorType:      audit.ActorUser,
		UserID:         "019a0000-0000-7000-8000-000000000001",
		OrganizationID: "019a0000-0000-7000-8000-000000000002",
		Role:           membership.RoleAdmin,
	}

	// Admin cannot invite owner.
	_, _, adminPerms := RolePolicy(membership.RoleAdmin)
	if _, err := svc.CreateInvitation(context.Background(), ident, adminPerms, RequestMeta{}, "newowner@example.test", membership.RoleOwner); err == nil {
		t.Fatal("expected admin inviting owner to be rejected")
	} else if !strings.Contains(err.Error(), "insufficient_role") {
		t.Fatalf("expected insufficient_role, got %v", err)
	}

	// Member cannot create invitations or update/remove members.
	_, _, memberPerms := RolePolicy(membership.RoleMember)
	if _, err := svc.CreateInvitation(context.Background(), ident, memberPerms, RequestMeta{}, "x@example.test", membership.RoleViewer); err == nil {
		t.Fatal("expected member invitation creation to be rejected")
	}
	if _, err := svc.UpdateMemberRole(context.Background(), ident, memberPerms, RequestMeta{}, "019a0000-0000-7000-8000-000000000003", membership.RoleViewer); err == nil {
		t.Fatal("expected member role update to be rejected")
	}
	if err := svc.RemoveMember(context.Background(), ident, memberPerms, RequestMeta{}, "019a0000-0000-7000-8000-000000000003"); err == nil {
		t.Fatal("expected member removal to be rejected")
	}
}

func TestHumanRoleScopeAttenuationOnAPIKeyCreate(t *testing.T) {
	logger := slog.New(slog.NewTextHandler(io.Discard, nil))
	svc, err := NewService(&stubSessionDB{}, stubManagementProvider{}, 100, logger, rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	// Member has empty maxKeyScopes -> requesting any scope fails closed before tx.
	identMember := Identity{
		ActorType:      audit.ActorUser,
		UserID:         "019a0000-0000-7000-8000-000000000001",
		OrganizationID: "019a0000-0000-7000-8000-000000000002",
		Role:           membership.RoleMember,
	}
	_, _, err = svc.CreateAPIKey(context.Background(), identMember, apikey.Set{}, RequestMeta{}, CreateAPIKeyInput{
		Name:   "escalate",
		Scopes: []string{apikey.ScopeEventsWrite},
	})
	if err == nil || !strings.Contains(err.Error(), "insufficient_scope") {
		t.Fatalf("expected insufficient_scope attenuation rejection, got %v", err)
	}
}

type mockMemberTxDB struct {
	stubSessionDB
	tx *mockSimpleTx
}

func (m *mockMemberTxDB) BeginTx(context.Context, pgx.TxOptions) (pgx.Tx, error) {
	return m.tx, nil
}

type mockSimpleTx struct {
	pgx.Tx
	queryRow func(sql string, args ...any) pgx.Row
}

func (tx *mockSimpleTx) Commit(context.Context) error   { return nil }
func (tx *mockSimpleTx) Rollback(context.Context) error { return nil }
func (tx *mockSimpleTx) QueryRow(_ context.Context, sql string, args ...any) pgx.Row {
	return tx.queryRow(sql, args...)
}

func TestHumanSessionCanListMembersWithoutAPIKey(t *testing.T) {
	rawTok, _, _ := session.Generate(rand.Reader)
	orgID := "019a0000-0000-7000-8000-000000000010"
	now := time.Now().UTC()
	db := &mockMemberTxDB{
		stubSessionDB: stubSessionDB{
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
				Role:               membership.RoleAdmin,
			},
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

	// API key must be rejected on /members (403 session_required).
	reqAPIKey := httptest.NewRequest(http.MethodGet, "http://api.example.test/v1/organizations/"+orgID+"/members", nil)
	reqAPIKey.Header.Set("Authorization", "Bearer fake-token")
	recAPIKey := httptest.NewRecorder()
	h.ServeHTTP(recAPIKey, reqAPIKey)
	if recAPIKey.Code != http.StatusForbidden || !strings.Contains(recAPIKey.Body.String(), "session_required") {
		t.Fatalf("API key GET /members = (%d, %s), want 403 session_required", recAPIKey.Code, recAPIKey.Body.String())
	}

	// Verify Admin inviting owner returns 403 insufficient_role via HTTP with valid CSRF Origin.
	reqInviteOwner := httptest.NewRequest(http.MethodPost, "http://api.example.test/v1/organizations/"+orgID+"/invitations",
		strings.NewReader(`{"email":"boss@example.test","role":"owner"}`))
	reqInviteOwner.Header.Set("Origin", "http://api.example.test")
	reqInviteOwner.Header.Set("Content-Type", "application/json")
	reqInviteOwner.AddCookie(&http.Cookie{Name: devSessionCookieName, Value: rawTok})
	recInvite := httptest.NewRecorder()
	h.ServeHTTP(recInvite, reqInviteOwner)
	if recInvite.Code != http.StatusForbidden || !strings.Contains(recInvite.Body.String(), "insufficient_role") {
		t.Fatalf("admin invite owner = (%d, %s), want 403 insufficient_role", recInvite.Code, recInvite.Body.String())
	}
}

// memOrgWriteDB models transactional organization.Lock serialization and live
// membership/api-key/endpoint state for testing F-02 authorization TOCTOU races.
type memOrgWriteDB struct {
	mu      sync.Mutex
	orgLock sync.Mutex

	orgStatus string
	members   map[string]membership.Member // userID -> Member
	keys      map[string]apikey.Metadata   // keyID -> Metadata
	endpoints map[string]endpoint.Record
	invCount  int
	keyCount  int
	auditLog  []string

	onBeforeOrgLock func()
}

func (db *memOrgWriteDB) BeginTx(_ context.Context, _ pgx.TxOptions) (pgx.Tx, error) {
	return &memOrgWriteTx{db: db}, nil
}

func (db *memOrgWriteDB) QueryRow(ctx context.Context, sql string, args ...any) pgx.Row {
	db.mu.Lock()
	defer db.mu.Unlock()
	return db.queryRowLocked(sql, args...)
}

func (db *memOrgWriteDB) Query(context.Context, string, ...any) (pgx.Rows, error) {
	return &sliceRows{}, nil
}

func (db *memOrgWriteDB) Exec(_ context.Context, sql string, args ...any) (pgconn.CommandTag, error) {
	return pgconn.NewCommandTag("OK"), nil
}

func (db *memOrgWriteDB) queryRowLocked(sql string, args ...any) pgx.Row {
	now := time.Now().UTC()
	switch {
	case strings.Contains(sql, "SELECT clock_timestamp()"):
		return fnPgRow{scan: func(dest ...any) error {
			*dest[0].(*time.Time) = now
			return nil
		}}
	case strings.Contains(sql, "SELECT status FROM organizations"):
		if db.orgStatus == "" {
			return errPgRow{err: pgx.ErrNoRows}
		}
		return fnPgRow{scan: func(dest ...any) error {
			*dest[0].(*string) = db.orgStatus
			return nil
		}}
	case strings.Contains(sql, "FROM organization_members m") && strings.Contains(sql, "AND m.user_id ="):
		uid := args[1].(string)
		m, ok := db.members[uid]
		if !ok {
			return errPgRow{err: pgx.ErrNoRows}
		}
		return memberScanRow(m)
	case strings.Contains(sql, "FROM organization_members m") && strings.Contains(sql, "AND m.id ="):
		mid := args[1].(string)
		for _, m := range db.members {
			if m.ID == mid {
				return memberScanRow(m)
			}
		}
		return errPgRow{err: pgx.ErrNoRows}
	case strings.Contains(sql, "FROM users WHERE lower(email)"):
		return errPgRow{err: pgx.ErrNoRows}
	case strings.Contains(sql, "SELECT count(*)") && strings.Contains(sql, "FROM api_keys"):
		return fnPgRow{scan: func(dest ...any) error {
			*dest[0].(*int) = 0
			return nil
		}}
	case strings.Contains(sql, "INSERT INTO api_keys"):
		db.keyCount++
		return fnPgRow{scan: func(dest ...any) error {
			*dest[0].(*string) = args[0].(string)
			*dest[1].(*time.Time) = now
			return nil
		}}
	case strings.Contains(sql, "UPDATE api_keys"):
		kid := args[1].(string)
		k, ok := db.keys[kid]
		if !ok || k.RevokedAt != nil {
			return errPgRow{err: pgx.ErrNoRows}
		}
		k.RevokedAt = &now
		if revBy, ok := args[2].(*string); ok {
			k.RevokedByUserID = revBy
		}
		db.keys[kid] = k
		return fnPgRow{scan: func(dest ...any) error {
			*dest[0].(*string) = k.ID
			*dest[1].(*string) = k.OrganizationID
			*dest[2].(*string) = k.Name
			*dest[3].(*string) = k.KeyPrefix
			*dest[4].(*string) = k.HashAlgorithm
			*dest[5].(*[]string) = k.Scopes
			*dest[6].(**time.Time) = k.LastUsedAt
			*dest[7].(**time.Time) = k.ExpiresAt
			*dest[8].(**time.Time) = k.RevokedAt
			*dest[9].(**string) = k.CreatedByUserID
			*dest[10].(**string) = k.RevokedByUserID
			*dest[11].(*time.Time) = k.CreatedAt
			return nil
		}}
	case strings.Contains(sql, "INSERT INTO organization_invitations"):
		db.invCount++
		return fnPgRow{scan: func(dest ...any) error {
			*dest[0].(*string) = args[0].(string)
			*dest[1].(*string) = args[1].(string)
			*dest[2].(*string) = args[2].(string)
			*dest[3].(*string) = args[3].(string)
			*dest[4].(**string) = args[5].(*string)
			*dest[5].(**string) = nil
			*dest[6].(*time.Time) = args[6].(time.Time)
			*dest[7].(**time.Time) = nil
			*dest[8].(**time.Time) = nil
			*dest[9].(*time.Time) = now
			return nil
		}}
	case strings.Contains(sql, "DELETE FROM organization_members"):
		return errPgRow{err: pgx.ErrNoRows}
	case strings.Contains(sql, "FROM endpoints"):
		eid := args[1].(string)
		ep, ok := db.endpoints[eid]
		if !ok {
			return errPgRow{err: pgx.ErrNoRows}
		}
		return fnPgRow{scan: func(dest ...any) error {
			*dest[0].(*string) = ep.ID
			*dest[1].(*string) = ep.OrganizationID
			*dest[2].(*string) = ep.Name
			*dest[3].(*pgtype.Text) = pgtype.Text{Valid: false}
			*dest[4].(*string) = ep.URL
			*dest[5].(*string) = ep.SecretEncrypted
			*dest[6].(*string) = ep.SigningScheme
			*dest[7].(*[]byte) = []byte("{}")
			*dest[8].(*string) = ep.Status
			*dest[9].(*pgtype.Timestamptz) = pgtype.Timestamptz{Valid: false}
			return nil
		}}
	case strings.Contains(sql, "INSERT INTO audit_logs"):
		db.auditLog = append(db.auditLog, args[4].(string))
		return fnPgRow{scan: func(dest ...any) error {
			*dest[0].(*string) = args[0].(string)
			return nil
		}}
	}
	return errPgRow{err: pgx.ErrNoRows}
}

func memberScanRow(m membership.Member) pgx.Row {
	return fnPgRow{scan: func(dest ...any) error {
		*dest[0].(*string) = m.ID
		*dest[1].(*string) = m.OrganizationID
		*dest[2].(*string) = m.UserID
		*dest[3].(*string) = m.Email
		*dest[4].(*string) = m.Name
		*dest[5].(*string) = m.UserStatus
		*dest[6].(*string) = m.Role
		*dest[7].(**string) = m.InvitedBy
		*dest[8].(*time.Time) = m.JoinedAt
		*dest[9].(*time.Time) = m.CreatedAt
		*dest[10].(*time.Time) = m.UpdatedAt
		return nil
	}}
}

type stubSuccessProvider struct{}

func (stubSuccessProvider) Wrap(context.Context, []byte, kek.Context) (kek.Wrapped, error) {
	return kek.Wrapped{KID: "stub-kid", Provider: 1, Blob: []byte("stub-wrapped-dek-blob-material")}, nil
}

func (stubSuccessProvider) Unwrap(context.Context, kek.Wrapped, kek.Context) ([]byte, error) {
	return make([]byte, 32), nil
}

func (stubSuccessProvider) CurrentKID() string { return "stub-kid" }

type memOrgWriteTx struct {
	pgx.Tx
	db        *memOrgWriteDB
	lockedOrg bool
}

func (tx *memOrgWriteTx) unlock() {
	if tx.lockedOrg {
		tx.lockedOrg = false
		tx.db.orgLock.Unlock()
	}
}

func (tx *memOrgWriteTx) Commit(context.Context) error   { tx.unlock(); return nil }
func (tx *memOrgWriteTx) Rollback(context.Context) error { tx.unlock(); return nil }

func (tx *memOrgWriteTx) QueryRow(_ context.Context, sql string, args ...any) pgx.Row {
	if strings.Contains(sql, "SELECT status FROM organizations") && strings.Contains(sql, "FOR NO KEY UPDATE") && !tx.lockedOrg {
		if tx.db.onBeforeOrgLock != nil {
			tx.db.onBeforeOrgLock()
		}
		tx.db.orgLock.Lock()
		tx.lockedOrg = true
	}
	tx.db.mu.Lock()
	defer tx.db.mu.Unlock()
	return tx.db.queryRowLocked(sql, args...)
}

func (tx *memOrgWriteTx) Query(context.Context, string, ...any) (pgx.Rows, error) {
	return &sliceRows{}, nil
}

func (tx *memOrgWriteTx) Exec(context.Context, string, ...any) (pgconn.CommandTag, error) {
	return pgconn.NewCommandTag("UPDATE 0"), nil
}

func TestF02RevalidatesHumanActorAuthorizationInsideOrgLock(t *testing.T) {
	orgID := "019a0000-0000-7000-8000-000000000010"
	actorUID := "019a0000-0000-7000-8000-000000000020"
	targetMID := "019a0000-0000-7000-8000-000000000030"
	keyID := "019a0000-0000-7000-8000-000000000040"
	epID := "019a0000-0000-7000-8000-000000000050"

	newDB := func(actorRole string) *memOrgWriteDB {
		now := time.Now().UTC()
		return &memOrgWriteDB{
			orgStatus: "active",
			members: map[string]membership.Member{
				actorUID: {
					ID: "019a0000-0000-7000-8000-000000000021", OrganizationID: orgID, UserID: actorUID,
					Email: "actor@example.test", Name: "Actor", UserStatus: user.StatusActive, Role: actorRole,
					JoinedAt: now, CreatedAt: now, UpdatedAt: now,
				},
				"target-user": {
					ID: targetMID, OrganizationID: orgID, UserID: "target-user",
					Email: "target@example.test", Name: "Target", UserStatus: user.StatusActive, Role: membership.RoleOwner,
					JoinedAt: now, CreatedAt: now, UpdatedAt: now,
				},
			},
			keys: map[string]apikey.Metadata{
				keyID: {ID: keyID, OrganizationID: orgID, Name: "k", KeyPrefix: "hf_live_1234", HashAlgorithm: "argon2id", Scopes: []string{apikey.ScopeEventsWrite}, CreatedAt: now},
			},
			endpoints: map[string]endpoint.Record{
				epID: {ID: epID, OrganizationID: orgID, Name: "ep", URL: "https://example.invalid/hook", SecretEncrypted: "enc", SigningScheme: endpoint.SigningScheme, Status: endpoint.StatusActive},
			},
		}
	}

	actorIdent := func(role string) Identity {
		return Identity{
			ActorType:      audit.ActorUser,
			UserID:         actorUID,
			OrganizationID: orgID,
			Role:           role,
		}
	}

	logger := slog.New(slog.NewTextHandler(io.Discard, nil))

	// 1. Actor removed while waiting for org lock during CreateAPIKey -> 404 not_found, no key created.
	t.Run("actor_removed_before_create_api_key_lock", func(t *testing.T) {
		db := newDB(membership.RoleAdmin)
		db.onBeforeOrgLock = func() {
			db.mu.Lock()
			delete(db.members, actorUID)
			db.mu.Unlock()
		}
		svc, _ := NewService(db, stubManagementProvider{}, 100, logger, rand.Reader)
		adminScopes, _, _ := RolePolicy(membership.RoleAdmin)
		_, _, err := svc.CreateAPIKey(context.Background(), actorIdent(membership.RoleAdmin), adminScopes, RequestMeta{}, CreateAPIKeyInput{
			Name: "k1", Scopes: []string{apikey.ScopeEventsWrite},
		})
		var httpErr *HTTPError
		if !errors.As(err, &httpErr) || httpErr.Code != "not_found" || db.keyCount != 0 {
			t.Fatalf("CreateAPIKey after actor removal = (%v, keys=%d), want not_found and 0 keys", err, db.keyCount)
		}
	})

	// 2. Actor demoted Admin -> Member while waiting for org lock during RevokeAPIKey -> 403 insufficient_scope, key remains unrevoked.
	t.Run("actor_demoted_before_revoke_api_key_lock", func(t *testing.T) {
		db := newDB(membership.RoleAdmin)
		db.onBeforeOrgLock = func() {
			db.mu.Lock()
			m := db.members[actorUID]
			m.Role = membership.RoleMember
			db.members[actorUID] = m
			db.mu.Unlock()
		}
		svc, _ := NewService(db, stubManagementProvider{}, 100, logger, rand.Reader)
		_, err := svc.RevokeAPIKey(context.Background(), actorIdent(membership.RoleAdmin), RequestMeta{}, keyID)
		var httpErr *HTTPError
		if !errors.As(err, &httpErr) || httpErr.Code != "insufficient_scope" || db.keys[keyID].RevokedAt != nil {
			t.Fatalf("RevokeAPIKey after actor demotion = (%v, revoked=%v), want insufficient_scope and nil", err, db.keys[keyID].RevokedAt)
		}
	})

	// 3. Actor demoted Admin -> Viewer while waiting for org lock during CreateInvitation -> 403 insufficient_role, 0 invites.
	t.Run("actor_demoted_before_create_invitation_lock", func(t *testing.T) {
		db := newDB(membership.RoleAdmin)
		db.onBeforeOrgLock = func() {
			db.mu.Lock()
			m := db.members[actorUID]
			m.Role = membership.RoleViewer
			db.members[actorUID] = m
			db.mu.Unlock()
		}
		svc, _ := NewService(db, stubManagementProvider{}, 100, logger, rand.Reader)
		_, _, adminPerms := RolePolicy(membership.RoleAdmin)
		_, err := svc.CreateInvitation(context.Background(), actorIdent(membership.RoleAdmin), adminPerms, RequestMeta{}, "new@example.test", membership.RoleMember)
		var httpErr *HTTPError
		if !errors.As(err, &httpErr) || httpErr.Code != "insufficient_role" || db.invCount != 0 {
			t.Fatalf("CreateInvitation after demotion = (%v, invs=%d), want insufficient_role and 0", err, db.invCount)
		}
	})

	// 4. Owner demoted to Admin while waiting for org lock during UpdateMemberRole on another owner -> 403 insufficient_role.
	t.Run("owner_demoted_to_admin_before_update_owner_role", func(t *testing.T) {
		db := newDB(membership.RoleOwner)
		db.onBeforeOrgLock = func() {
			db.mu.Lock()
			m := db.members[actorUID]
			m.Role = membership.RoleAdmin
			db.members[actorUID] = m
			db.mu.Unlock()
		}
		svc, _ := NewService(db, stubManagementProvider{}, 100, logger, rand.Reader)
		_, _, ownerPerms := RolePolicy(membership.RoleOwner)
		_, err := svc.UpdateMemberRole(context.Background(), actorIdent(membership.RoleOwner), ownerPerms, RequestMeta{}, targetMID, membership.RoleAdmin)
		var httpErr *HTTPError
		if !errors.As(err, &httpErr) || httpErr.Code != "insufficient_role" {
			t.Fatalf("UpdateMemberRole after owner->admin demotion = %v, want insufficient_role", err)
		}
	})

	// 5. Owner demoted to Admin while waiting for org lock during RemoveMember of another owner -> 403 insufficient_role.
	t.Run("owner_demoted_to_admin_before_remove_owner", func(t *testing.T) {
		db := newDB(membership.RoleOwner)
		db.onBeforeOrgLock = func() {
			db.mu.Lock()
			m := db.members[actorUID]
			m.Role = membership.RoleAdmin
			db.members[actorUID] = m
			db.mu.Unlock()
		}
		svc, _ := NewService(db, stubManagementProvider{}, 100, logger, rand.Reader)
		_, _, ownerPerms := RolePolicy(membership.RoleOwner)
		err := svc.RemoveMember(context.Background(), actorIdent(membership.RoleOwner), ownerPerms, RequestMeta{}, targetMID)
		var httpErr *HTTPError
		if !errors.As(err, &httpErr) || httpErr.Code != "insufficient_role" {
			t.Fatalf("RemoveMember after owner->admin demotion = %v, want insufficient_role", err)
		}
	})

	// 6. Actor demoted Owner -> Member before RotateSecret org lock -> 403 insufficient_scope.
	t.Run("actor_demoted_before_rotate_secret_lock", func(t *testing.T) {
		db := newDB(membership.RoleOwner)
		db.onBeforeOrgLock = func() {
			db.mu.Lock()
			m := db.members[actorUID]
			m.Role = membership.RoleMember
			db.members[actorUID] = m
			db.mu.Unlock()
		}
		svc, _ := NewService(db, stubSuccessProvider{}, 100, logger, rand.Reader)
		_, _, err := svc.RotateSecret(context.Background(), actorIdent(membership.RoleOwner), RequestMeta{}, epID, "*")
		var httpErr *HTTPError
		if !errors.As(err, &httpErr) || httpErr.Code != "insufficient_scope" {
			t.Fatalf("RotateSecret after owner->member demotion = %v, want insufficient_scope", err)
		}
	})

	// 7. Service / API-key actor is NOT subject to organization_members membership lookup.
	t.Run("api_key_actor_unaffected_without_membership_row", func(t *testing.T) {
		db := newDB(membership.RoleOwner)
		delete(db.members, actorUID)
		svc, _ := NewService(db, stubManagementProvider{}, 100, logger, rand.Reader)
		apiIdent := Identity{ActorType: audit.ActorAPIKey, APIKeyID: "019a0000-0000-7000-8000-000000000099", OrganizationID: orgID}
		fullScopes, _ := apikey.ParseStrict([]string{apikey.ScopeEventsWrite})
		_, _, err := svc.CreateAPIKey(context.Background(), apiIdent, fullScopes, RequestMeta{}, CreateAPIKeyInput{
			Name: "machine-k", Scopes: []string{apikey.ScopeEventsWrite},
		})
		if err != nil {
			t.Fatalf("API-key CreateAPIKey unexpectedly failed: %v", err)
		}
	})
}

type memInviteDB struct {
	mu      sync.Mutex
	orgLock sync.Mutex

	orgStatus string
	users     map[string]user.Record
	members   map[string]membership.Member     // userID -> Member
	invites   map[string]membership.Invitation // tokenHashHex -> Invitation
	audits    []string
}

func (db *memInviteDB) BeginTx(_ context.Context, _ pgx.TxOptions) (pgx.Tx, error) {
	return &memInviteTx{db: db}, nil
}

func (db *memInviteDB) QueryRow(_ context.Context, sql string, args ...any) pgx.Row {
	db.mu.Lock()
	defer db.mu.Unlock()
	return db.queryRowLocked(sql, args...)
}

func (db *memInviteDB) Query(context.Context, string, ...any) (pgx.Rows, error) {
	return &sliceRows{}, nil
}

func (db *memInviteDB) Exec(_ context.Context, sql string, args ...any) (pgconn.CommandTag, error) {
	db.mu.Lock()
	defer db.mu.Unlock()
	db.execLocked(sql, args...)
	return pgconn.NewCommandTag("UPDATE 1"), nil
}

func (db *memInviteDB) queryRowLocked(sql string, args ...any) pgx.Row {
	now := time.Now().UTC()
	switch {
	case strings.Contains(sql, "SELECT clock_timestamp()"):
		return fnPgRow{scan: func(dest ...any) error {
			*dest[0].(*time.Time) = now
			return nil
		}}
	case strings.Contains(sql, "SELECT status FROM organizations"):
		return fnPgRow{scan: func(dest ...any) error {
			*dest[0].(*string) = db.orgStatus
			return nil
		}}
	case strings.Contains(sql, "SELECT organization_id::text FROM organization_invitations WHERE token_hash ="):
		inv, ok := db.invites[string(args[0].([]byte))]
		if !ok {
			return errPgRow{err: pgx.ErrNoRows}
		}
		return fnPgRow{scan: func(dest ...any) error {
			*dest[0].(*string) = inv.OrganizationID
			return nil
		}}
	case strings.Contains(sql, "FROM organization_invitations") && strings.Contains(sql, "FOR UPDATE"):
		inv, ok := db.invites[string(args[0].([]byte))]
		if !ok {
			return errPgRow{err: pgx.ErrNoRows}
		}
		return scanInviteRow(inv)
	case strings.Contains(sql, "FROM users WHERE id =") && strings.Contains(sql, "FOR NO KEY UPDATE"):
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
	case strings.Contains(sql, "FROM organization_members m") && strings.Contains(sql, "AND m.user_id ="):
		uid := args[1].(string)
		m, ok := db.members[uid]
		if !ok {
			return errPgRow{err: pgx.ErrNoRows}
		}
		return memberScanRow(m)
	case strings.Contains(sql, "INSERT INTO organization_invitations"):
		orgID := args[1].(string)
		email := strings.ToLower(strings.TrimSpace(args[2].(string)))
		for _, existing := range db.invites {
			if existing.OrganizationID == orgID && strings.ToLower(existing.Email) == email &&
				existing.AcceptedAt == nil && existing.RevokedAt == nil {
				return errPgRow{err: &pgconn.PgError{Code: "23505", ConstraintName: "uq_org_invitations_live_email"}}
			}
		}
		inv := membership.Invitation{
			ID:              args[0].(string),
			OrganizationID:  orgID,
			Email:           email,
			Role:            args[3].(string),
			InvitedByUserID: args[5].(*string),
			ExpiresAt:       args[6].(time.Time),
			CreatedAt:       now,
		}
		db.invites[string(args[4].([]byte))] = inv
		return scanInviteRow(inv)
	case strings.Contains(sql, "INSERT INTO organization_members"):
		uid := args[2].(string)
		if _, dup := db.members[uid]; dup {
			return errPgRow{err: &pgconn.PgError{Code: "23505"}}
		}
		u := db.users[uid]
		m := membership.Member{
			ID: args[0].(string), OrganizationID: args[1].(string), UserID: uid,
			Email: u.Email, Name: u.Name, UserStatus: u.Status,
			Role: args[3].(string), InvitedBy: args[4].(*string),
			JoinedAt: now, CreatedAt: now, UpdatedAt: now,
		}
		db.members[uid] = m
		return memberScanRow(m)
	case strings.Contains(sql, "UPDATE organization_invitations") && strings.Contains(sql, "SET accepted_at = now()"):
		id := args[0].(string)
		uid := args[1].(string)
		for k, inv := range db.invites {
			if inv.ID == id && inv.AcceptedAt == nil && inv.RevokedAt == nil {
				inv.AcceptedAt = &now
				inv.AcceptedByUserID = &uid
				db.invites[k] = inv
				return scanInviteRow(inv)
			}
		}
		return errPgRow{err: pgx.ErrNoRows}
	case strings.Contains(sql, "INSERT INTO audit_logs"):
		db.audits = append(db.audits, args[4].(string))
		return fnPgRow{scan: func(dest ...any) error {
			*dest[0].(*string) = args[0].(string)
			return nil
		}}
	}
	return errPgRow{err: pgx.ErrNoRows}
}

func (db *memInviteDB) execLocked(sql string, args ...any) {
	now := time.Now().UTC()
	if strings.Contains(sql, "UPDATE organization_invitations") && strings.Contains(sql, "expires_at <= now()") {
		orgID := args[0].(string)
		email := args[1].(string)
		for k, inv := range db.invites {
			if inv.OrganizationID == orgID && strings.ToLower(inv.Email) == email &&
				inv.AcceptedAt == nil && inv.RevokedAt == nil && !inv.ExpiresAt.After(now) {
				rev := now
				inv.RevokedAt = &rev
				db.invites[k] = inv
			}
		}
	}
}

func scanInviteRow(inv membership.Invitation) pgx.Row {
	return fnPgRow{scan: func(dest ...any) error {
		*dest[0].(*string) = inv.ID
		*dest[1].(*string) = inv.OrganizationID
		*dest[2].(*string) = inv.Email
		*dest[3].(*string) = inv.Role
		*dest[4].(**string) = inv.InvitedByUserID
		*dest[5].(**string) = inv.AcceptedByUserID
		*dest[6].(*time.Time) = inv.ExpiresAt
		*dest[7].(**time.Time) = inv.AcceptedAt
		*dest[8].(**time.Time) = inv.RevokedAt
		*dest[9].(*time.Time) = inv.CreatedAt
		return nil
	}}
}

type memInviteTx struct {
	pgx.Tx
	db        *memInviteDB
	lockedOrg bool
}

func (tx *memInviteTx) unlock() {
	if tx.lockedOrg {
		tx.lockedOrg = false
		tx.db.orgLock.Unlock()
	}
}

func (tx *memInviteTx) Commit(context.Context) error   { tx.unlock(); return nil }
func (tx *memInviteTx) Rollback(context.Context) error { tx.unlock(); return nil }

func (tx *memInviteTx) QueryRow(_ context.Context, sql string, args ...any) pgx.Row {
	if strings.Contains(sql, "SELECT status FROM organizations") && strings.Contains(sql, "FOR NO KEY UPDATE") && !tx.lockedOrg {
		tx.db.orgLock.Lock()
		tx.lockedOrg = true
	}
	tx.db.mu.Lock()
	defer tx.db.mu.Unlock()
	return tx.db.queryRowLocked(sql, args...)
}

func (tx *memInviteTx) Query(context.Context, string, ...any) (pgx.Rows, error) {
	return &sliceRows{}, nil
}

func (tx *memInviteTx) Exec(_ context.Context, sql string, args ...any) (pgconn.CommandTag, error) {
	tx.db.mu.Lock()
	defer tx.db.mu.Unlock()
	tx.db.execLocked(sql, args...)
	return pgconn.NewCommandTag("UPDATE 1"), nil
}

func TestF05ReinviteAfterExpiredInvitationAndLiveUniqueness(t *testing.T) {
	orgID := "019a0000-0000-7000-8000-000000000010"
	ownerUID := "019a0000-0000-7000-8000-000000000020"
	now := time.Now().UTC()
	db := &memInviteDB{
		orgStatus: "active",
		users: map[string]user.Record{
			ownerUID: {ID: ownerUID, Email: "owner@example.test", Name: "Owner", Status: user.StatusActive},
		},
		members: map[string]membership.Member{
			ownerUID: {ID: "m1", OrganizationID: orgID, UserID: ownerUID, Email: "owner@example.test", UserStatus: user.StatusActive, Role: membership.RoleOwner},
		},
		invites: map[string]membership.Invitation{},
	}
	logger := slog.New(slog.NewTextHandler(io.Discard, nil))
	svc, err := NewService(db, stubManagementProvider{}, 100, logger, rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	ident := Identity{ActorType: audit.ActorUser, UserID: ownerUID, OrganizationID: orgID, Role: membership.RoleOwner}
	_, _, perms := RolePolicy(membership.RoleOwner)

	// 1. Create initial invitation.
	inv1, err := svc.CreateInvitation(context.Background(), ident, perms, RequestMeta{}, "Invitee@Example.Test", membership.RoleMember)
	if err != nil {
		t.Fatalf("first CreateInvitation failed: %v", err)
	}
	hash1, _ := membership.ValidateInvitationToken(inv1.InvitationToken)

	// 2. Live invitation still blocks duplicate invite for same normalized email (409).
	if _, err := svc.CreateInvitation(context.Background(), ident, perms, RequestMeta{}, "  invitee@example.test ", membership.RoleViewer); err == nil || !strings.Contains(err.Error(), "invitation_already_exists") {
		t.Fatalf("duplicate live invitation = %v, want invitation_already_exists", err)
	}

	// 3. Expire first invitation without retention cleanup -> re-inviting retires expired row and succeeds!
	db.mu.Lock()
	row := db.invites[string(hash1)]
	row.ExpiresAt = now.Add(-time.Minute)
	db.invites[string(hash1)] = row
	db.mu.Unlock()

	inv2, err := svc.CreateInvitation(context.Background(), ident, perms, RequestMeta{}, "  INVITEE@example.test", membership.RoleAdmin)
	if err != nil {
		t.Fatalf("re-invite after expiry failed: %v", err)
	}
	if inv2.ID == inv1.ID || db.invites[string(hash1)].RevokedAt == nil {
		t.Fatalf("expected new invite ID and retired expired invite (revoked_at=%v)", db.invites[string(hash1)].RevokedAt)
	}
}

func TestF08AcceptInvitationNonDisclosingMismatchAndActiveOnly(t *testing.T) {
	orgID := "019a0000-0000-7000-8000-000000000010"
	targetEmail := "target@example.test"
	targetUID := "019a0000-0000-7000-8000-000000000021"
	wrongUID := "019a0000-0000-7000-8000-000000000022"
	invitedUID := "019a0000-0000-7000-8000-000000000023"
	now := time.Now().UTC()

	newSetup := func(orgStatus string, mut func(*membership.Invitation)) (*Service, string) {
		rawTok, tokHash, err := membership.GenerateInvitationToken(rand.Reader)
		if err != nil {
			t.Fatal(err)
		}
		inv := membership.Invitation{
			ID: "019a0000-0000-7000-8000-000000000090", OrganizationID: orgID,
			Email: targetEmail, Role: membership.RoleMember, ExpiresAt: now.Add(time.Hour), CreatedAt: now,
		}
		if mut != nil {
			mut(&inv)
		}
		db := &memInviteDB{
			orgStatus: orgStatus,
			users: map[string]user.Record{
				targetUID:  {ID: targetUID, Email: targetEmail, Name: "Target", Status: user.StatusActive},
				wrongUID:   {ID: wrongUID, Email: "attacker@example.test", Name: "Wrong", Status: user.StatusActive},
				invitedUID: {ID: invitedUID, Email: targetEmail, Name: "Invited", Status: user.StatusInvited},
			},
			members: map[string]membership.Member{},
			invites: map[string]membership.Invitation{string(tokHash): inv},
		}
		svc, err := NewService(db, stubManagementProvider{}, 100, slog.New(slog.NewTextHandler(io.Discard, nil)), rand.Reader)
		if err != nil {
			t.Fatal(err)
		}
		return svc, rawTok
	}

	// Wrong-email caller must get uniform 403 invitation_email_mismatch regardless of org or invite state.
	for _, tc := range []struct {
		name      string
		orgStatus string
		mut       func(*membership.Invitation)
	}{
		{name: "active_live", orgStatus: "active"},
		{name: "expired", orgStatus: "active", mut: func(i *membership.Invitation) { i.ExpiresAt = now.Add(-time.Minute) }},
		{name: "revoked", orgStatus: "active", mut: func(i *membership.Invitation) { r := now.Add(-time.Minute); i.RevokedAt = &r }},
		{name: "accepted", orgStatus: "active", mut: func(i *membership.Invitation) { a := now.Add(-time.Minute); i.AcceptedAt = &a }},
		{name: "org_suspended", orgStatus: "suspended"},
		{name: "org_archived", orgStatus: "archived"},
	} {
		svc, tok := newSetup(tc.orgStatus, tc.mut)
		_, err := svc.AcceptInvitation(context.Background(), Identity{ActorType: audit.ActorUser, UserID: wrongUID}, RequestMeta{}, tok)
		var httpErr *HTTPError
		if !errors.As(err, &httpErr) || httpErr.Status != http.StatusForbidden || httpErr.Code != "invitation_email_mismatch" {
			t.Fatalf("%s wrong-email accept = %v, want 403 invitation_email_mismatch", tc.name, err)
		}
	}

	// StatusInvited user is rejected explicitly (active-account requirement).
	svcInv, tokInv := newSetup("active", nil)
	_, err := svcInv.AcceptInvitation(context.Background(), Identity{ActorType: audit.ActorUser, UserID: invitedUID}, RequestMeta{}, tokInv)
	var httpErr *HTTPError
	if !errors.As(err, &httpErr) || httpErr.Status != http.StatusUnauthorized || httpErr.Code != "invalid_session" {
		t.Fatalf("StatusInvited accept = %v, want 401 invalid_session", err)
	}

	// Matching active user accepts cleanly.
	member, err := svcInv.AcceptInvitation(context.Background(), Identity{ActorType: audit.ActorUser, UserID: targetUID}, RequestMeta{}, tokInv)
	if err != nil || member.UserID != targetUID || member.Role != membership.RoleMember {
		t.Fatalf("matching active user accept = (%+v, %v)", member, err)
	}
}

func TestF10CreateInvitationOmitsDanglingLocationHeader(t *testing.T) {
	orgID := "019a0000-0000-7000-8000-000000000010"
	ownerUID := "019a0000-0000-7000-8000-000000000030"
	now := time.Now().UTC()
	rawTok, tokHash, err := session.Generate(rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	sess := session.Record{
		ID: "019a0000-0000-7000-8000-000000000020", UserID: ownerUID, ActiveOrganizationID: &orgID,
		TokenHash: tokHash, CreatedAt: now, LastSeenAt: now, IdleExpiresAt: now.Add(time.Hour), AbsoluteExpiresAt: now.Add(2 * time.Hour),
	}
	db := &memOrgWriteDB{
		orgStatus: "active",
		members: map[string]membership.Member{
			ownerUID: {
				ID: "019a0000-0000-7000-8000-000000000040", OrganizationID: orgID, UserID: ownerUID,
				Email: "owner@example.test", Name: "Owner", UserStatus: user.StatusActive, Role: membership.RoleOwner,
			},
		},
	}
	authStub := &stubSessionDB{
		authRow: &session.AuthRecord{
			Record:     sess,
			UserStatus: user.StatusActive,
		},
		memRow: &membership.AuthMembership{
			MemberID:           "019a0000-0000-7000-8000-000000000040",
			OrganizationID:     orgID,
			OrganizationStatus: "active",
			Role:               membership.RoleOwner,
		},
	}
	logger := slog.New(slog.NewTextHandler(io.Discard, nil))
	svc, _ := NewService(db, stubManagementProvider{}, 100, logger, rand.Reader)
	auth, _ := NewAuthenticator(stubManagementKeyQuerier{}, apikey.NewVerifier())
	h, _ := NewHandler(svc, auth, &stubManagementEvents{}, logger)
	sa, _ := NewSessionAuthenticator(authStub, SessionConfig{
		CookieInsecureDev: true,
		IdleTTL:           time.Hour,
		AbsoluteTTL:       2 * time.Hour,
		MaxActive:         5,
	}, nil)
	h.SetSessionAuthenticator(sa)

	req := httptest.NewRequest(http.MethodPost, "http://api.example.test/v1/organizations/"+orgID+"/invitations",
		strings.NewReader(`{"email":"invitee@example.test","role":"member"}`))
	req.Header.Set("Origin", "http://api.example.test")
	req.Header.Set("Content-Type", "application/json")
	req.AddCookie(&http.Cookie{Name: devSessionCookieName, Value: rawTok})
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, req)
	if rec.Code != http.StatusCreated {
		t.Fatalf("POST invitations = (%d, %s), want 201", rec.Code, rec.Body.String())
	}
	if rec.Header().Get("Cache-Control") != "no-store" {
		t.Fatalf("Cache-Control = %q, want no-store", rec.Header().Get("Cache-Control"))
	}
	if loc := rec.Header().Get("Location"); loc != "" {
		t.Fatalf("unexpected dangling Location header %q on POST invitations", loc)
	}
}
