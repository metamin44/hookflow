//go:build integration

package integration_test

import (
	"context"
	"crypto/sha256"
	"encoding/json"
	"net/http"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/metamin44/hookflow/internal/modules/apikey"
	"github.com/metamin44/hookflow/internal/modules/membership"
	"github.com/metamin44/hookflow/internal/modules/user"
)

func TestPhase16ERBACMatrixAPIKeyAttributionAndAuditIntegration(t *testing.T) {
	f := newMgmtFixture(t, mgmtOptions{})
	pw := "Rbac-Matrix-Passphrase-123!"

	ownerID := seedHumanUser(t, f, "rbac-owner@example.test", "Owner", user.StatusActive, pw)
	adminID := seedHumanUser(t, f, "rbac-admin@example.test", "Admin", user.StatusActive, pw)
	memberID := seedHumanUser(t, f, "rbac-member@example.test", "Developer", user.StatusActive, pw)
	viewerID := seedHumanUser(t, f, "rbac-viewer@example.test", "Viewer", user.StatusActive, pw)

	seedMembership(t, f, f.orgID, ownerID, membership.RoleOwner)
	adminMemberID := seedMembership(t, f, f.orgID, adminID, membership.RoleAdmin)
	seedMembership(t, f, f.orgID, memberID, membership.RoleMember)
	seedMembership(t, f, f.orgID, viewerID, membership.RoleViewer)

	_, _, ownerCookie := loginHuman(t, f, "rbac-owner@example.test", pw)
	_, _, adminCookie := loginHuman(t, f, "rbac-admin@example.test", pw)
	_, _, memberCookie := loginHuman(t, f, "rbac-member@example.test", pw)
	_, _, viewerCookie := loginHuman(t, f, "rbac-viewer@example.test", pw)

	// Viewer: read endpoints OK, write endpoints 403, audit-logs 403, create api-key 403.
	if r, _ := doCookieReq(t, f, http.MethodGet, f.endpoints(), viewerCookie, ""); r.StatusCode != http.StatusOK {
		t.Fatalf("viewer GET endpoints = %d, want 200", r.StatusCode)
	}
	if r, _ := doCookieReq(t, f, http.MethodPost, f.endpoints(), viewerCookie, `{"name":"v","url":"https://receiver.invalid/v"}`); r.StatusCode != http.StatusForbidden {
		t.Fatalf("viewer POST endpoints = %d, want 403", r.StatusCode)
	}
	if r, _ := doCookieReq(t, f, http.MethodGet, f.orgPath()+"/audit-logs", viewerCookie, ""); r.StatusCode != http.StatusForbidden {
		t.Fatalf("viewer GET audit-logs = %d, want 403", r.StatusCode)
	}

	// Member (Developer): create endpoint 201, rotate secret 403, audit-logs 403, create api-key 403, POST /v1/events 403 api_key_required.
	rCreateEp, epBody := doCookieReq(t, f, http.MethodPost, f.endpoints(), memberCookie,
		`{"name":"dev-ep","url":"https://receiver.invalid/dev"}`, "User-Agent", "Console-Dev/1.0")
	if rCreateEp.StatusCode != http.StatusCreated {
		t.Fatalf("member POST endpoints = (%d, %s), want 201", rCreateEp.StatusCode, epBody)
	}
	var ep struct {
		ID string `json:"id"`
	}
	_ = json.Unmarshal(epBody, &ep)
	if r, _ := doCookieReq(t, f, http.MethodPost, f.endpoint(ep.ID)+"/secret/rotate", memberCookie, "", "If-Match", "*"); r.StatusCode != http.StatusForbidden {
		t.Fatalf("member secret rotate = %d, want 403", r.StatusCode)
	}
	if r, _ := doCookieReq(t, f, http.MethodGet, f.orgPath()+"/audit-logs", memberCookie, ""); r.StatusCode != http.StatusForbidden {
		t.Fatalf("member audit-logs = %d, want 403", r.StatusCode)
	}
	if r, _ := doCookieReq(t, f, http.MethodPost, f.orgPath()+"/api-keys", memberCookie, `{"name":"bad","scopes":["endpoints:read"]}`); r.StatusCode != http.StatusForbidden {
		t.Fatalf("member create api-key = %d, want 403", r.StatusCode)
	}
	if r, b := doCookieReq(t, f, http.MethodPost, "/v1/events", ownerCookie, `{"event_type":"a.b","payload":{}}`, "Idempotency-Key", "k-human"); r.StatusCode != http.StatusForbidden || !strings.Contains(string(b), "api_key_required") {
		t.Fatalf("human POST /v1/events = (%d, %s), want 403 api_key_required", r.StatusCode, b)
	}

	// Verify endpoint audit row recorded actor_type='user', actor_id=memberID, and User-Agent.
	var actorType, actorID string
	var ua *string
	if err := f.pool.QueryRow(context.Background(),
		`SELECT actor_type, actor_id::text, user_agent FROM audit_logs
		 WHERE organization_id = $1::uuid AND action = 'endpoint.created' AND target_id = $2::uuid`,
		f.orgID, ep.ID).Scan(&actorType, &actorID, &ua); err != nil {
		t.Fatal(err)
	}
	if actorType != "user" || actorID != memberID || ua == nil || *ua != "Console-Dev/1.0" {
		t.Fatalf("unexpected human audit attribution: type=%q actor=%q ua=%v", actorType, actorID, ua)
	}

	// Admin can create an ingestion API key (created_by_user_id = adminID) and Owner can revoke it (revoked_by_user_id = ownerID).
	rKey, keyBody := doCookieReq(t, f, http.MethodPost, f.orgPath()+"/api-keys", adminCookie,
		`{"name":"ingest-by-admin","scopes":["events:write"]}`)
	if rKey.StatusCode != http.StatusCreated {
		t.Fatalf("admin create api key = (%d, %s), want 201", rKey.StatusCode, keyBody)
	}
	var keyDoc struct {
		ID              string  `json:"id"`
		CreatedByUserID *string `json:"created_by_user_id"`
		RevokedByUserID *string `json:"revoked_by_user_id"`
	}
	_ = json.Unmarshal(keyBody, &keyDoc)
	if keyDoc.CreatedByUserID == nil || *keyDoc.CreatedByUserID != adminID || keyDoc.RevokedByUserID != nil {
		t.Fatalf("unexpected created attribution: %+v", keyDoc)
	}

	rRevoke, revBody := doCookieReq(t, f, http.MethodDelete, f.orgPath()+"/api-keys/"+keyDoc.ID, ownerCookie, "")
	if rRevoke.StatusCode != http.StatusOK {
		t.Fatalf("owner revoke api key = (%d, %s), want 200", rRevoke.StatusCode, revBody)
	}
	_ = json.Unmarshal(revBody, &keyDoc)
	if keyDoc.RevokedByUserID == nil || *keyDoc.RevokedByUserID != ownerID {
		t.Fatalf("unexpected revoked attribution: %+v", keyDoc)
	}

	// Admin cannot modify an Owner or promote an Admin/Member to Owner.
	if r, b := doCookieReq(t, f, http.MethodPatch, f.orgPath()+"/members/"+adminMemberID, adminCookie, `{"role":"owner"}`); r.StatusCode != http.StatusForbidden || !strings.Contains(string(b), "insufficient_role") {
		t.Fatalf("admin self-promote to owner = (%d, %s), want 403 insufficient_role", r.StatusCode, b)
	}

	// Cross-tenant human access returns 404 not_found.
	otherOrg := mustID(t)
	if _, err := f.pool.Exec(context.Background(), `INSERT INTO organizations (id, name, status) VALUES ($1::uuid, $2, 'active')`, otherOrg, "other-"+otherOrg); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		_, _ = f.pool.Exec(context.Background(), `DELETE FROM organizations WHERE id = $1::uuid`, otherOrg)
	})
	if r, _ := doCookieReq(t, f, http.MethodGet, "/v1/organizations/"+otherOrg+"/members", ownerCookie, ""); r.StatusCode != http.StatusNotFound {
		t.Fatalf("cross-tenant GET members status = %d, want 404", r.StatusCode)
	}
	_ = apikey.ScopeEventsWrite
}

func TestPhase16EInvitationsAndConcurrentLastOwnerProtectionIntegration(t *testing.T) {
	f := newMgmtFixture(t, mgmtOptions{})
	pw := "Invite-LastOwner-Passphrase!"
	owner1ID := seedHumanUser(t, f, "o1@example.test", "Owner 1", user.StatusActive, pw)
	owner2ID := seedHumanUser(t, f, "o2@example.test", "Owner 2", user.StatusActive, pw)
	inviteeID := seedHumanUser(t, f, "joiner@example.test", "Joiner", user.StatusInvited, pw)
	wrongUserID := seedHumanUser(t, f, "wronguser@example.test", "Wrong", user.StatusActive, pw)
	_ = wrongUserID

	m1 := seedMembership(t, f, f.orgID, owner1ID, membership.RoleOwner)
	m2 := seedMembership(t, f, f.orgID, owner2ID, membership.RoleOwner)

	_, _, o1Cookie := loginHuman(t, f, "o1@example.test", pw)
	_, _, o2Cookie := loginHuman(t, f, "o2@example.test", pw)
	_, _, wrongCookie := loginHuman(t, f, "wronguser@example.test", pw)

	// Activate invitee manually just for session login or simulate active invited account accepting org invite:
	if _, err := f.pool.Exec(context.Background(), `UPDATE users SET status = 'active' WHERE id = $1::uuid`, inviteeID); err != nil {
		t.Fatal(err)
	}
	_, _, joinerCookie := loginHuman(t, f, "joiner@example.test", pw)

	// 1. Create invitation -> returns one-time hfinv_ token & Cache-Control: no-store.
	rInv, invBody := doCookieReq(t, f, http.MethodPost, f.orgPath()+"/invitations", o1Cookie,
		`{"email":"Joiner@Example.test","role":"member"}`)
	if rInv.StatusCode != http.StatusCreated || rInv.Header.Get("Cache-Control") != "no-store" {
		t.Fatalf("create invitation = (%d, %s)", rInv.StatusCode, invBody)
	}
	var invDoc struct {
		ID              string `json:"id"`
		InvitationToken string `json:"invitation_token"`
	}
	_ = json.Unmarshal(invBody, &invDoc)
	if !strings.HasPrefix(invDoc.InvitationToken, "hfinv_") {
		t.Fatalf("expected hfinv_ token, got %q", invDoc.InvitationToken)
	}
	invHash := sha256.Sum256([]byte(invDoc.InvitationToken))
	var hashFound int
	if err := f.pool.QueryRow(context.Background(), `SELECT count(*) FROM organization_invitations WHERE id = $1::uuid AND token_hash = $2`,
		invDoc.ID, invHash[:]).Scan(&hashFound); err != nil || hashFound != 1 {
		t.Fatalf("expected SHA-256 invitation hash in DB, got %d err=%v", hashFound, err)
	}

	// Duplicate live invitation for same email -> 409 invitation_already_exists.
	if rDup, _ := doCookieReq(t, f, http.MethodPost, f.orgPath()+"/invitations", o1Cookie,
		`{"email":"joiner@example.test","role":"viewer"}`); rDup.StatusCode != http.StatusConflict {
		t.Fatalf("duplicate invitation status = %d, want 409", rDup.StatusCode)
	}

	// Wrong email accepting invitation -> 403 invitation_email_mismatch.
	acceptPayload, _ := json.Marshal(map[string]string{"token": invDoc.InvitationToken})
	if rMismatch, _ := doCookieReq(t, f, http.MethodPost, "/v1/invitations/accept", wrongCookie, string(acceptPayload)); rMismatch.StatusCode != http.StatusForbidden {
		t.Fatalf("email mismatch accept status = %d, want 403", rMismatch.StatusCode)
	}

	// Concurrent double-accept by joiner -> exactly 1 succeeds (200), 1 rejected (409).
	var wg sync.WaitGroup
	statuses := make([]int, 2)
	for i := 0; i < 2; i++ {
		wg.Add(1)
		go func(idx int) {
			defer wg.Done()
			r, _ := doCookieReq(t, f, http.MethodPost, "/v1/invitations/accept", joinerCookie, string(acceptPayload))
			statuses[idx] = r.StatusCode
		}(i)
	}
	wg.Wait()
	if !((statuses[0] == http.StatusOK && statuses[1] == http.StatusConflict) ||
		(statuses[1] == http.StatusOK && statuses[0] == http.StatusConflict)) {
		t.Fatalf("concurrent invitation accept outcomes = %v, want {200, 409}", statuses)
	}

	// 2. Concurrent last-owner protection: Owner1 & Owner2 simultaneously self-demote;
	// organization.Lock serializes them so exactly 1 succeeds (200) and the remaining
	// sole owner fails closed with 409 last_owner_protected.
	demoteStatuses := make([]int, 2)
	var dwg sync.WaitGroup
	dwg.Add(2)
	go func() {
		defer dwg.Done()
		r, _ := doCookieReq(t, f, http.MethodPatch, f.orgPath()+"/members/"+m1, o1Cookie, `{"role":"admin"}`)
		demoteStatuses[0] = r.StatusCode
	}()
	go func() {
		defer dwg.Done()
		r, _ := doCookieReq(t, f, http.MethodPatch, f.orgPath()+"/members/"+m2, o2Cookie, `{"role":"admin"}`)
		demoteStatuses[1] = r.StatusCode
	}()
	dwg.Wait()
	if !((demoteStatuses[0] == http.StatusOK && demoteStatuses[1] == http.StatusConflict) ||
		(demoteStatuses[1] == http.StatusOK && demoteStatuses[0] == http.StatusConflict)) {
		t.Fatalf("concurrent owner demote outcomes = %v, want {200, 409}", demoteStatuses)
	}
	var remainingOwners int
	if err := f.pool.QueryRow(context.Background(),
		`SELECT count(*) FROM organization_members WHERE organization_id = $1::uuid AND role = 'owner'`, f.orgID).Scan(&remainingOwners); err != nil {
		t.Fatal(err)
	}
	if remainingOwners != 1 {
		t.Fatalf("remaining owners after concurrent demotion = %d, want 1", remainingOwners)
	}

	// Deleting joiner clears joiner's active_organization_id immediately and removes access.
	joinerMember, _ := doCookieReq(t, f, http.MethodPost, "/v1/auth/sessions/current/organization", joinerCookie, `{"organization_id":"`+f.orgID+`"}`)
	joinerCookieRotated := findSessionCookie(joinerMember, "hookflow_session_dev")
	if joinerCookieRotated == nil {
		t.Fatal("expected rotated joiner cookie")
	}
	var joinerMemID string
	if err := f.pool.QueryRow(context.Background(),
		`SELECT id::text FROM organization_members WHERE organization_id = $1::uuid AND user_id = $2::uuid`, f.orgID, inviteeID).Scan(&joinerMemID); err != nil {
		t.Fatal(err)
	}
	actingCookie := o2Cookie
	if demoteStatuses[1] == http.StatusOK {
		actingCookie = o1Cookie
	}
	if rDel, _ := doCookieReq(t, f, http.MethodDelete, f.orgPath()+"/members/"+joinerMemID, actingCookie, ""); rDel.StatusCode != http.StatusNoContent {
		t.Fatalf("delete member status = %d, want 204", rDel.StatusCode)
	}
	if rMeAfter, bMeAfter := doCookieReq(t, f, http.MethodGet, "/v1/auth/me", joinerCookieRotated, ""); rMeAfter.StatusCode != http.StatusOK {
		t.Fatalf("removed member GET /v1/auth/me = (%d, %s), want 200", rMeAfter.StatusCode, bMeAfter)
	} else {
		var meAfter struct {
			ActiveOrganizationID *string `json:"active_organization_id"`
		}
		if err := json.Unmarshal(bMeAfter, &meAfter); err != nil {
			t.Fatalf("decode removed member /v1/auth/me: %v", err)
		}
		if meAfter.ActiveOrganizationID != nil {
			t.Fatalf("removed member active_organization_id = %q, want nil", *meAfter.ActiveOrganizationID)
		}
	}
	if rAfter, _ := doCookieReq(t, f, http.MethodGet, f.orgPath()+"/deliveries", joinerCookieRotated, ""); rAfter.StatusCode != http.StatusNotFound {
		t.Fatalf("removed member GET %s/deliveries status = %d, want 404", f.orgPath(), rAfter.StatusCode)
	}

	// Expired invitation returns 410 invitation_expired.
	rExpInv, expBody := doCookieReq(t, f, http.MethodPost, f.orgPath()+"/invitations", actingCookie,
		`{"email":"expired-invitee@example.test","role":"viewer"}`)
	if rExpInv.StatusCode != http.StatusCreated {
		t.Fatal(rExpInv.StatusCode)
	}
	var expDoc struct {
		ID              string `json:"id"`
		InvitationToken string `json:"invitation_token"`
	}
	_ = json.Unmarshal(expBody, &expDoc)
	if _, err := f.pool.Exec(context.Background(),
		`UPDATE organization_invitations SET created_at = now() - interval '80 hours', expires_at = now() - interval '1 hour' WHERE id = $1::uuid`,
		expDoc.ID); err != nil {
		t.Fatal(err)
	}
	_ = seedHumanUser(t, f, "expired-invitee@example.test", "Expired", user.StatusActive, pw)
	_, _, expCookie := loginHuman(t, f, "expired-invitee@example.test", pw)
	expPayload, _ := json.Marshal(map[string]string{"token": expDoc.InvitationToken})
	if rGone, bGone := doCookieReq(t, f, http.MethodPost, "/v1/invitations/accept", expCookie, string(expPayload)); rGone.StatusCode != http.StatusGone {
		t.Fatalf("expired invite accept = (%d, %s), want 410", rGone.StatusCode, bGone)
	}
	_ = time.Second
}

func TestPhase16EActorDemotionAndRemovalConcurrencyIntegration(t *testing.T) {
	f := newMgmtFixture(t, mgmtOptions{})
	pw := "Actor-Race-Passphrase-123!"
	ownerID := seedHumanUser(t, f, "race-owner@example.test", "Race Owner", user.StatusActive, pw)
	adminID := seedHumanUser(t, f, "race-admin@example.test", "Race Admin", user.StatusActive, pw)
	seedMembership(t, f, f.orgID, ownerID, membership.RoleOwner)
	adminMID := seedMembership(t, f, f.orgID, adminID, membership.RoleAdmin)

	_, _, ownerCookie := loginHuman(t, f, "race-owner@example.test", pw)
	_, _, adminCookie := loginHuman(t, f, "race-admin@example.test", pw)

	// Concurrent owner demoting admin to viewer vs admin creating an API key:
	// organization.Lock serializes them; if demotion runs first, API key creation must fail 403 insufficient_scope.
	var wg sync.WaitGroup
	var demoteCode, keyCode int
	wg.Add(2)
	go func() {
		defer wg.Done()
		r, _ := doCookieReq(t, f, http.MethodPatch, f.orgPath()+"/members/"+adminMID, ownerCookie, `{"role":"viewer"}`)
		demoteCode = r.StatusCode
	}()
	go func() {
		defer wg.Done()
		r, _ := doCookieReq(t, f, http.MethodPost, f.orgPath()+"/api-keys", adminCookie, `{"name":"race-key","scopes":["events:write"]}`)
		keyCode = r.StatusCode
	}()
	wg.Wait()
	if demoteCode != http.StatusOK {
		t.Fatalf("owner demote admin status = %d, want 200", demoteCode)
	}
	if keyCode != http.StatusCreated && keyCode != http.StatusForbidden {
		t.Fatalf("raced admin create api key status = %d, want 201 or 403", keyCode)
	}
	// Once demoted, subsequent API key creation by the now-viewer fails closed 403.
	if rAfter, _ := doCookieReq(t, f, http.MethodPost, f.orgPath()+"/api-keys", adminCookie, `{"name":"after-demote","scopes":["events:write"]}`); rAfter.StatusCode != http.StatusForbidden {
		t.Fatalf("post-demotion create api key status = %d, want 403", rAfter.StatusCode)
	}
}

func TestPhase16EReinviteAfterExpiryAndNonDisclosingAcceptIntegration(t *testing.T) {
	f := newMgmtFixture(t, mgmtOptions{})
	pw := "Reinvite-NonDisclose-123!"
	ownerID := seedHumanUser(t, f, "reinvite-owner@example.test", "Owner", user.StatusActive, pw)
	targetID := seedHumanUser(t, f, "reinvite-target@example.test", "Target", user.StatusActive, pw)
	wrongID := seedHumanUser(t, f, "reinvite-wrong@example.test", "Wrong", user.StatusActive, pw)
	seedMembership(t, f, f.orgID, ownerID, membership.RoleOwner)
	_ = targetID
	_ = wrongID

	_, _, ownerCookie := loginHuman(t, f, "reinvite-owner@example.test", pw)
	_, _, targetCookie := loginHuman(t, f, "reinvite-target@example.test", pw)
	_, _, wrongCookie := loginHuman(t, f, "reinvite-wrong@example.test", pw)

	// Create invitation and expire it in PostgreSQL without waiting 30d for retention cleanup.
	rInv1, bInv1 := doCookieReq(t, f, http.MethodPost, f.orgPath()+"/invitations", ownerCookie,
		`{"email":"reinvite-target@example.test","role":"viewer"}`)
	if rInv1.StatusCode != http.StatusCreated {
		t.Fatalf("initial invite status = %d body=%s", rInv1.StatusCode, bInv1)
	}
	var doc1 struct {
		ID              string `json:"id"`
		InvitationToken string `json:"invitation_token"`
	}
	_ = json.Unmarshal(bInv1, &doc1)
	if _, err := f.pool.Exec(context.Background(),
		`UPDATE organization_invitations SET created_at = now() - interval '80 hours', expires_at = now() - interval '1 hour' WHERE id = $1::uuid`,
		doc1.ID); err != nil {
		t.Fatal(err)
	}

	// Wrong-email caller presenting expired token must get 403 invitation_email_mismatch (not 410 invitation_expired).
	wrongPayload, _ := json.Marshal(map[string]string{"token": doc1.InvitationToken})
	if rWrong, bWrong := doCookieReq(t, f, http.MethodPost, "/v1/invitations/accept", wrongCookie, string(wrongPayload)); rWrong.StatusCode != http.StatusForbidden || !strings.Contains(string(bWrong), "invitation_email_mismatch") {
		t.Fatalf("wrong user with expired token = (%d, %s), want 403 invitation_email_mismatch", rWrong.StatusCode, bWrong)
	}

	// Owner re-invites the same normalized email -> expired row is retired and fresh invite succeeds!
	rInv2, bInv2 := doCookieReq(t, f, http.MethodPost, f.orgPath()+"/invitations", ownerCookie,
		`{"email":"  Reinvite-Target@Example.test ","role":"member"}`)
	if rInv2.StatusCode != http.StatusCreated {
		t.Fatalf("re-invite after expiry = (%d, %s), want 201", rInv2.StatusCode, bInv2)
	}
	var doc2 struct {
		ID              string `json:"id"`
		InvitationToken string `json:"invitation_token"`
	}
	_ = json.Unmarshal(bInv2, &doc2)

	// Matching active target user accepts the replacement invitation cleanly.
	okPayload, _ := json.Marshal(map[string]string{"token": doc2.InvitationToken})
	if rAcc, bAcc := doCookieReq(t, f, http.MethodPost, "/v1/invitations/accept", targetCookie, string(okPayload)); rAcc.StatusCode != http.StatusOK {
		t.Fatalf("accept replacement invitation = (%d, %s), want 200", rAcc.StatusCode, bAcc)
	}
}
