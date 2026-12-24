//go:build integration

package integration_test

import (
	"context"
	"crypto/rand"
	"crypto/sha256"
	"encoding/json"
	"io"
	"net/http"
	"strings"
	"sync"
	"testing"

	"github.com/metamin44/hookflow/internal/modules/membership"
	"github.com/metamin44/hookflow/internal/modules/session"
	"github.com/metamin44/hookflow/internal/modules/user"
	"github.com/metamin44/hookflow/internal/platform/phc"
)

func seedHumanUser(t *testing.T, f *mgmtFixture, email, name, status, password string) string {
	t.Helper()
	uid := mustID(t)
	var hashPtr *string
	if password != "" {
		h, err := phc.Hash(password)
		if err != nil {
			t.Fatal(err)
		}
		hashPtr = &h
	}
	if _, err := f.pool.Exec(context.Background(),
		`INSERT INTO users (id, email, name, password_hash, password_updated_at, status)
		 VALUES ($1::uuid, $2, $3, $4::text, CASE WHEN $4::text IS NULL THEN NULL ELSE now() END, $5)`,
		uid, strings.ToLower(strings.TrimSpace(email)), name, hashPtr, status,
	); err != nil {
		t.Fatalf("seed user: %v", err)
	}
	t.Cleanup(func() {
		_, _ = f.pool.Exec(context.Background(), `DELETE FROM users WHERE id = $1::uuid`, uid)
	})
	return uid
}

func seedMembership(t *testing.T, f *mgmtFixture, orgID, userID, role string) string {
	t.Helper()
	mid := mustID(t)
	if _, err := f.pool.Exec(context.Background(),
		`INSERT INTO organization_members (id, organization_id, user_id, role)
		 VALUES ($1::uuid, $2::uuid, $3::uuid, $4)`,
		mid, orgID, userID, role,
	); err != nil {
		t.Fatalf("seed membership: %v", err)
	}
	return mid
}

func doCookieReq(t *testing.T, f *mgmtFixture, method, path string, cookie *http.Cookie, body string, extraHeaders ...string) (*http.Response, []byte) {
	t.Helper()
	var rdr io.Reader
	if body != "" {
		rdr = strings.NewReader(body)
	}
	req, err := http.NewRequest(method, f.server.URL+path, rdr)
	if err != nil {
		t.Fatal(err)
	}
	if body != "" {
		req.Header.Set("Content-Type", "application/json")
	}
	switch method {
	case http.MethodPost, http.MethodPut, http.MethodPatch, http.MethodDelete:
		req.Header.Set("Origin", f.server.URL)
	}
	if cookie != nil {
		req.AddCookie(cookie)
	}
	for i := 0; i+1 < len(extraHeaders); i += 2 {
		req.Header.Set(extraHeaders[i], extraHeaders[i+1])
	}
	resp, err := f.client.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = resp.Body.Close() }()
	raw, err := io.ReadAll(resp.Body)
	if err != nil {
		t.Fatal(err)
	}
	return resp, raw
}

func findSessionCookie(resp *http.Response, name string) *http.Cookie {
	for _, c := range resp.Cookies() {
		if c.Name == name && c.Value != "" {
			return c
		}
	}
	return nil
}

func loginHuman(t *testing.T, f *mgmtFixture, email, password string) (*http.Response, []byte, *http.Cookie) {
	t.Helper()
	payload, _ := json.Marshal(map[string]string{"email": email, "password": password})
	resp, body := doCookieReq(t, f, http.MethodPost, "/v1/auth/login", nil, string(payload))
	return resp, body, findSessionCookie(resp, "hookflow_session_dev")
}

func TestPhase16EHumanAuthSessionsRotationCSRFAndSecurityEventsIntegration(t *testing.T) {
	f := newMgmtFixture(t, mgmtOptions{})
	pw := "Strong-Phase16E-Passphrase!"
	uid := seedHumanUser(t, f, "owner16e@example.test", "Owner One", user.StatusActive, pw)
	seedMembership(t, f, f.orgID, uid, membership.RoleOwner)

	// Also seed second organization so active_organization_id starts nil on login.
	org2 := mustID(t)
	if _, err := f.pool.Exec(context.Background(), `INSERT INTO organizations (id, name, status) VALUES ($1::uuid, $2, 'active')`, org2, "org2-"+org2); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		_, _ = f.pool.Exec(context.Background(), `DELETE FROM organizations WHERE id = $1::uuid`, org2)
	})
	seedMembership(t, f, org2, uid, membership.RoleViewer)

	// Disabled and unknown accounts must return identical 401 invalid_credentials.
	_ = seedHumanUser(t, f, "disabled16e@example.test", "Disabled", user.StatusDisabled, pw)
	_ = seedHumanUser(t, f, "invited16e@example.test", "Invited", user.StatusInvited, "")
	for _, badEmail := range []string{"unknown@example.test", "disabled16e@example.test", "invited16e@example.test"} {
		resp, body, cookie := loginHuman(t, f, badEmail, pw)
		if resp.StatusCode != http.StatusUnauthorized || !strings.Contains(string(body), "invalid_credentials") || cookie != nil {
			t.Fatalf("bad login %s = (%d, %s, cookie=%v), want 401 invalid_credentials", badEmail, resp.StatusCode, body, cookie)
		}
	}

	// Successful login sets HttpOnly cookie, Cache-Control: no-store, and hashes SHA-256 token in DB.
	respLogin, bodyLogin, cookie1 := loginHuman(t, f, "Owner16E@Example.test", pw)
	if respLogin.StatusCode != http.StatusOK || cookie1 == nil || !cookie1.HttpOnly ||
		respLogin.Header.Get("Cache-Control") != "no-store" || !strings.HasPrefix(cookie1.Value, "hfsess_") {
		t.Fatalf("unexpected login response status=%d cc=%q cookie=%+v body=%s",
			respLogin.StatusCode, respLogin.Header.Get("Cache-Control"), cookie1, bodyLogin)
	}
	sum := sha256.Sum256([]byte(cookie1.Value))
	var sessCount int
	if err := f.pool.QueryRow(context.Background(),
		`SELECT count(*) FROM user_sessions WHERE user_id = $1::uuid AND token_hash = $2`,
		uid, sum[:]).Scan(&sessCount); err != nil || sessCount != 1 {
		t.Fatalf("expected hashed session row in DB, count=%d err=%v", sessCount, err)
	}

	// Multi-org users start with active_organization_id = null on /v1/auth/me.
	respMeInitial, bodyMeInitial := doCookieReq(t, f, http.MethodGet, "/v1/auth/me", cookie1, "")
	if respMeInitial.StatusCode != http.StatusOK {
		t.Fatalf("initial /v1/auth/me failed: (%d, %s)", respMeInitial.StatusCode, bodyMeInitial)
	}
	var meInitial struct {
		ActiveOrganizationID *string `json:"active_organization_id"`
	}
	if err := json.Unmarshal(bodyMeInitial, &meInitial); err != nil {
		t.Fatalf("decode initial /v1/auth/me: %v", err)
	}
	if meInitial.ActiveOrganizationID != nil {
		t.Fatalf("expected nil active_organization_id on multi-org login, got %q", *meInitial.ActiveOrganizationID)
	}

	// Legacy top-level /v1/deliveries is Bearer API-key-only; cookie sessions receive 403 api_key_required.
	respLegacyBefore, bodyLegacyBefore := doCookieReq(t, f, http.MethodGet, "/v1/deliveries", cookie1, "")
	if respLegacyBefore.StatusCode != http.StatusForbidden || !strings.Contains(string(bodyLegacyBefore), "api_key_required") {
		t.Fatalf("expected api_key_required on legacy /v1/deliveries, got (%d, %s)", respLegacyBefore.StatusCode, bodyLegacyBefore)
	}

	// CSRF test: unsafe cookie request without Origin must fail 403 csrf_origin_required.
	reqNoOrigin, _ := http.NewRequest(http.MethodPost, f.server.URL+"/v1/auth/sessions/current/organization",
		strings.NewReader(`{"organization_id":"`+f.orgID+`"}`))
	reqNoOrigin.AddCookie(cookie1)
	reqNoOrigin.Header.Set("Sec-Fetch-Site", "same-origin")
	respCSRF, err := f.client.Do(reqNoOrigin)
	if err != nil {
		t.Fatal(err)
	}
	_ = respCSRF.Body.Close()
	if respCSRF.StatusCode != http.StatusForbidden {
		t.Fatalf("missing Origin on unsafe cookie POST returned %d, want 403", respCSRF.StatusCode)
	}

	// Switch active org -> rotates session cookie and updates active_organization_id.
	respSwitch, bodySwitch := doCookieReq(t, f, http.MethodPost, "/v1/auth/sessions/current/organization",
		cookie1, `{"organization_id":"`+f.orgID+`"}`)
	if respSwitch.StatusCode != http.StatusOK {
		t.Fatalf("switch org failed: (%d, %s)", respSwitch.StatusCode, bodySwitch)
	}
	cookie2 := findSessionCookie(respSwitch, "hookflow_session_dev")
	if cookie2 == nil || cookie2.Value == cookie1.Value {
		t.Fatalf("expected rotated session cookie after org switch")
	}
	// Old cookie1 must be immediately invalidated.
	respOld, _ := doCookieReq(t, f, http.MethodGet, "/v1/auth/me", cookie1, "")
	if respOld.StatusCode != http.StatusUnauthorized {
		t.Fatalf("old rotated cookie still accepted: status=%d", respOld.StatusCode)
	}
	// New cookie2 reports the selected active_organization_id on /v1/auth/me.
	respMeActive, bodyMeActive := doCookieReq(t, f, http.MethodGet, "/v1/auth/me", cookie2, "")
	if respMeActive.StatusCode != http.StatusOK {
		t.Fatalf("/v1/auth/me after org switch failed: (%d, %s)", respMeActive.StatusCode, bodyMeActive)
	}
	var meActive struct {
		ActiveOrganizationID *string `json:"active_organization_id"`
	}
	if err := json.Unmarshal(bodyMeActive, &meActive); err != nil {
		t.Fatalf("decode active /v1/auth/me: %v", err)
	}
	if meActive.ActiveOrganizationID == nil || *meActive.ActiveOrganizationID != f.orgID {
		t.Fatalf("active_organization_id after switch = %v, want %s", meActive.ActiveOrganizationID, f.orgID)
	}
	// Legacy top-level /v1/deliveries remains Bearer-only even after active org selection.
	respLegacyAfter, bodyLegacyAfter := doCookieReq(t, f, http.MethodGet, "/v1/deliveries", cookie2, "")
	if respLegacyAfter.StatusCode != http.StatusForbidden || !strings.Contains(string(bodyLegacyAfter), "api_key_required") {
		t.Fatalf("legacy /v1/deliveries after org switch = (%d, %s), want 403 api_key_required", respLegacyAfter.StatusCode, bodyLegacyAfter)
	}
	// Organization-scoped cookie-authenticated deliveries and events routes succeed for member org.
	respDeliv, bodyDeliv := doCookieReq(t, f, http.MethodGet, f.orgPath()+"/deliveries", cookie2, "")
	if respDeliv.StatusCode != http.StatusOK {
		t.Fatalf("GET %s/deliveries with rotated cookie failed: (%d, %s)", f.orgPath(), respDeliv.StatusCode, bodyDeliv)
	}
	respEvents, bodyEvents := doCookieReq(t, f, http.MethodGet, f.orgPath()+"/events", cookie2, "")
	if respEvents.StatusCode != http.StatusOK {
		t.Fatalf("GET %s/events with rotated cookie failed: (%d, %s)", f.orgPath(), respEvents.StatusCode, bodyEvents)
	}

	// Switching to or reading a non-member organization returns 404.
	unownedOrg := mustID(t)
	respForeign, _ := doCookieReq(t, f, http.MethodPost, "/v1/auth/sessions/current/organization",
		cookie2, `{"organization_id":"`+unownedOrg+`"}`)
	if respForeign.StatusCode != http.StatusNotFound {
		t.Fatalf("foreign org switch status = %d, want 404", respForeign.StatusCode)
	}
	respForeignDeliv, _ := doCookieReq(t, f, http.MethodGet, "/v1/organizations/"+unownedOrg+"/deliveries", cookie2, "")
	if respForeignDeliv.StatusCode != http.StatusNotFound {
		t.Fatalf("foreign org-scoped deliveries status = %d, want 404", respForeignDeliv.StatusCode)
	}

	// Password change revokes other sessions and rotates current session.
	_, _, otherCookie := loginHuman(t, f, "owner16e@example.test", pw)
	if otherCookie == nil {
		t.Fatal("expected second login cookie")
	}
	newPW := "Updated-Phase16E-Passphrase!"
	pwBody, _ := json.Marshal(map[string]string{"current_password": pw, "new_password": newPW})
	respPW, _ := doCookieReq(t, f, http.MethodPost, "/v1/auth/password", cookie2, string(pwBody))
	if respPW.StatusCode != http.StatusNoContent {
		t.Fatalf("password change status = %d, want 204", respPW.StatusCode)
	}
	cookie3 := findSessionCookie(respPW, "hookflow_session_dev")
	if cookie3 == nil || cookie3.Value == cookie2.Value {
		t.Fatal("expected rotated session cookie on password change")
	}
	respOtherAfter, _ := doCookieReq(t, f, http.MethodGet, "/v1/auth/me", otherCookie, "")
	if respOtherAfter.StatusCode != http.StatusUnauthorized {
		t.Fatalf("other session survived password change: status=%d", respOtherAfter.StatusCode)
	}

	// Verify user_security_events recorded login/switch/password events and NEVER leaked passwords/tokens.
	var secRows int
	var leaked int
	if err := f.pool.QueryRow(context.Background(),
		`SELECT count(*), count(*) FILTER (WHERE metadata::text LIKE '%'||$2||'%' OR metadata::text LIKE '%hfsess_%')
		 FROM user_security_events WHERE user_id = $1::uuid`, uid, pw).Scan(&secRows, &leaked); err != nil {
		t.Fatal(err)
	}
	if secRows < 3 || leaked != 0 {
		t.Fatalf("user_security_events count=%d leaked=%d", secRows, leaked)
	}

	// Logout-all revokes current session immediately.
	respLogoutAll, _ := doCookieReq(t, f, http.MethodPost, "/v1/auth/logout-all", cookie3, "")
	if respLogoutAll.StatusCode != http.StatusNoContent {
		t.Fatalf("logout-all status = %d, want 204", respLogoutAll.StatusCode)
	}
	respMeAfter, _ := doCookieReq(t, f, http.MethodGet, "/v1/auth/me", cookie3, "")
	if respMeAfter.StatusCode != http.StatusUnauthorized {
		t.Fatalf("session survived logout-all: status=%d", respMeAfter.StatusCode)
	}

	// Verify login rate limiting returns 429 on 6th burst attempt for the same email.
	victim := "ratelimit-victim@example.test"
	for i := 0; i < 5; i++ {
		r, _, _ := loginHuman(t, f, victim, "Wrong-Password-123")
		if r.StatusCode != http.StatusUnauthorized {
			t.Fatalf("burst login %d status = %d, want 401", i, r.StatusCode)
		}
	}
	r6, _, _ := loginHuman(t, f, victim, "Wrong-Password-123")
	if r6.StatusCode != http.StatusTooManyRequests || r6.Header.Get("Retry-After") == "" {
		t.Fatalf("6th burst login status = %d Retry-After=%q, want 429", r6.StatusCode, r6.Header.Get("Retry-After"))
	}
}

func TestPhase16ESessionSwitchPasswordChangeAndExpiryConcurrencyIntegration(t *testing.T) {
	f := newMgmtFixture(t, mgmtOptions{})
	pw := "Batch1-Concurrency-Passphrase!"
	uid := seedHumanUser(t, f, "conc16e@example.test", "Concurrent User", user.StatusActive, pw)
	seedMembership(t, f, f.orgID, uid, membership.RoleOwner)

	// 1. Concurrent organization switches on the same original session: exactly 1 succeeds (200), 1 fails (401).
	_, _, cSwitch := loginHuman(t, f, "conc16e@example.test", pw)
	var wg sync.WaitGroup
	switchStatuses := make([]int, 2)
	for i := 0; i < 2; i++ {
		wg.Add(1)
		go func(idx int) {
			defer wg.Done()
			r, _ := doCookieReq(t, f, http.MethodPost, "/v1/auth/sessions/current/organization",
				cSwitch, `{"organization_id":"`+f.orgID+`"}`)
			switchStatuses[idx] = r.StatusCode
		}(i)
	}
	wg.Wait()
	if !((switchStatuses[0] == http.StatusOK && switchStatuses[1] == http.StatusUnauthorized) ||
		(switchStatuses[1] == http.StatusOK && switchStatuses[0] == http.StatusUnauthorized)) {
		t.Fatalf("concurrent switches on same session = %v, want {200, 401}", switchStatuses)
	}

	// 2. Concurrent switch vs logout: post-revocation switch cannot mint a replacement session.
	_, _, cRaceLogout := loginHuman(t, f, "conc16e@example.test", pw)
	var lwg sync.WaitGroup
	lwg.Add(2)
	var swCode, loCode int
	go func() {
		defer lwg.Done()
		r, _ := doCookieReq(t, f, http.MethodPost, "/v1/auth/sessions/current/organization",
			cRaceLogout, `{"organization_id":"`+f.orgID+`"}`)
		swCode = r.StatusCode
	}()
	go func() {
		defer lwg.Done()
		r, _ := doCookieReq(t, f, http.MethodPost, "/v1/auth/logout", cRaceLogout, "")
		loCode = r.StatusCode
	}()
	lwg.Wait()
	if loCode != http.StatusNoContent {
		t.Fatalf("logout status = %d, want 204", loCode)
	}
	if swCode == http.StatusOK {
		// If switch won the race before logout arrived, switching against the revoked original cookie afterwards must fail 401.
		if rAfter, _ := doCookieReq(t, f, http.MethodPost, "/v1/auth/sessions/current/organization",
			cRaceLogout, `{"organization_id":"`+f.orgID+`"}`); rAfter.StatusCode != http.StatusUnauthorized {
			t.Fatalf("post-logout switch status = %d, want 401", rAfter.StatusCode)
		}
	}

	// 3. Concurrent password changes using two active sessions with the same old password: exactly 1 succeeds (204), 1 fails (401).
	_, _, cPW1 := loginHuman(t, f, "conc16e@example.test", pw)
	_, _, cPW2 := loginHuman(t, f, "conc16e@example.test", pw)
	pwBodies := []string{
		`{"current_password":"` + pw + `","new_password":"Rotated-One-Passphrase-1!"}`,
		`{"current_password":"` + pw + `","new_password":"Rotated-Two-Passphrase-2!"}`,
	}
	pwStatuses := make([]int, 2)
	var pwg sync.WaitGroup
	for i := 0; i < 2; i++ {
		pwg.Add(1)
		c := cPW1
		if i == 1 {
			c = cPW2
		}
		go func(idx int, ck *http.Cookie) {
			defer pwg.Done()
			r, _ := doCookieReq(t, f, http.MethodPost, "/v1/auth/password", ck, pwBodies[idx])
			pwStatuses[idx] = r.StatusCode
		}(i, c)
	}
	pwg.Wait()
	if !((pwStatuses[0] == http.StatusNoContent && pwStatuses[1] == http.StatusUnauthorized) ||
		(pwStatuses[1] == http.StatusNoContent && pwStatuses[0] == http.StatusUnauthorized)) {
		t.Fatalf("concurrent password changes = %v, want {204, 401}", pwStatuses)
	}

	// 4. Session near absolute expiry rotates cleanly via DB time (idle clamped to absExp, not 500 CHECK failure).
	newPW := "Rotated-One-Passphrase-1!"
	if pwStatuses[1] == http.StatusNoContent {
		newPW = "Rotated-Two-Passphrase-2!"
	}
	_, _, cNearExp := loginHuman(t, f, "conc16e@example.test", newPW)
	sumNear := sha256.Sum256([]byte(cNearExp.Value))
	if _, err := f.pool.Exec(context.Background(),
		`UPDATE user_sessions SET idle_expires_at = now() + interval '15 seconds', absolute_expires_at = now() + interval '15 seconds' WHERE token_hash = $1`,
		sumNear[:]); err != nil {
		t.Fatal(err)
	}
	if rNear, bNear := doCookieReq(t, f, http.MethodPost, "/v1/auth/sessions/current/organization",
		cNearExp, `{"organization_id":"`+f.orgID+`"}`); rNear.StatusCode != http.StatusOK {
		t.Fatalf("near-expiry org switch = (%d, %s), want 200", rNear.StatusCode, bNear)
	}
}

func TestPhase16EConcurrentLoginMaxActiveAndPreAuthLimitIntegration(t *testing.T) {
	f := newMgmtFixture(t, mgmtOptions{})
	pw := "Concurrent-Login-MaxActive-123!"
	uid := seedHumanUser(t, f, "maxactive-login@example.test", "MaxActive", user.StatusActive, pw)

	// Derive counts directly from the configured DefaultMaxActivePerUser (10):
	// pre-seed (maxActive - 2) older live sessions, then execute 5 synchronized
	// concurrent HTTP logins (within the default 5-attempt email burst budget)
	// so total created sessions = maxActive + 3, forcing RevokeExcessOldest to
	// evict exactly 3 oldest sessions while keeping exactly maxActive active.
	maxActive := session.DefaultMaxActivePerUser
	preSeeded := maxActive - 2
	const concurrent = 5
	expectedEvicted := preSeeded + concurrent - maxActive

	for i := 0; i < preSeeded; i++ {
		_, hash, err := session.Generate(rand.Reader)
		if err != nil {
			t.Fatal(err)
		}
		sid := mustID(t)
		ageMinutes := (preSeeded - i) + 5
		if _, err := f.pool.Exec(context.Background(),
			`INSERT INTO user_sessions
			 (id, user_id, token_hash, created_at, last_seen_at, idle_expires_at, absolute_expires_at)
			 VALUES ($1::uuid, $2::uuid, $3, now() - ($4::int * interval '1 minute'), now() - ($4::int * interval '1 minute'),
			         now() + interval '23 hours', now() + interval '6 days')`,
			sid, uid, hash, ageMinutes,
		); err != nil {
			t.Fatalf("seed prior session %d: %v", i, err)
		}
	}

	start := make(chan struct{})
	var wg sync.WaitGroup
	codes := make([]int, concurrent)
	cookies := make([]*http.Cookie, concurrent)
	for i := 0; i < concurrent; i++ {
		wg.Add(1)
		go func(idx int) {
			defer wg.Done()
			<-start
			r, _, ck := loginHuman(t, f, "maxactive-login@example.test", pw)
			codes[idx] = r.StatusCode
			cookies[idx] = ck
		}(i)
	}
	close(start)
	wg.Wait()

	for i, c := range codes {
		if c != http.StatusOK || cookies[i] == nil {
			t.Fatalf("concurrent login %d = (status=%d, cookie=%v), want 200 with session cookie", i, c, cookies[i])
		}
	}

	var liveCount, revokedCount int
	if err := f.pool.QueryRow(context.Background(),
		`SELECT count(*) FILTER (WHERE revoked_at IS NULL),
		        count(*) FILTER (WHERE revoked_at IS NOT NULL)
		 FROM user_sessions
		 WHERE user_id = $1::uuid`,
		uid).Scan(&liveCount, &revokedCount); err != nil {
		t.Fatal(err)
	}
	if liveCount != maxActive {
		t.Fatalf("live session count after concurrent logins = %d, want exactly %d", liveCount, maxActive)
	}
	if revokedCount != expectedEvicted {
		t.Fatalf("evicted session count after concurrent logins = %d, want exactly %d", revokedCount, expectedEvicted)
	}

	// All freshly minted login sessions must remain valid while the oldest seeded rows were evicted.
	for i, ck := range cookies {
		if rMe, bMe := doCookieReq(t, f, http.MethodGet, "/v1/auth/me", ck, ""); rMe.StatusCode != http.StatusOK {
			t.Fatalf("fresh concurrent login session %d rejected on /v1/auth/me: (%d, %s)", i, rMe.StatusCode, bMe)
		}
	}

	// Preserve rate-limit assertion: the 6th burst login for the same email hits 429 with Retry-After.
	r6, _, _ := loginHuman(t, f, "maxactive-login@example.test", pw)
	if r6.StatusCode != http.StatusTooManyRequests || r6.Header.Get("Retry-After") == "" {
		t.Fatalf("6th burst login = (status=%d, Retry-After=%q), want 429 with Retry-After",
			r6.StatusCode, r6.Header.Get("Retry-After"))
	}
}

func TestPhase16EUserInsertNullAndNonNullPasswordRegressionIntegration(t *testing.T) {
	f := newMgmtFixture(t, mgmtOptions{})
	ctx := context.Background()

	hash, err := phc.Hash("Strong-Phase16E-InsertPass!")
	if err != nil {
		t.Fatal(err)
	}
	activeID := mustID(t)
	t.Cleanup(func() {
		_, _ = f.pool.Exec(ctx, `DELETE FROM users WHERE id = $1::uuid`, activeID)
	})
	recActive, err := user.Insert(ctx, f.pool, user.Record{
		ID:           activeID,
		Email:        "insert-active-" + activeID + "@example.test",
		Name:         "Inserted Active",
		PasswordHash: &hash,
		Status:       user.StatusActive,
	})
	if err != nil {
		t.Fatalf("user.Insert(non-nil password) error = %v", err)
	}
	if recActive.PasswordUpdatedAt == nil {
		t.Fatal("expected password_updated_at to be populated for non-nil password hash")
	}

	invitedID := mustID(t)
	t.Cleanup(func() {
		_, _ = f.pool.Exec(ctx, `DELETE FROM users WHERE id = $1::uuid`, invitedID)
	})
	recInvited, err := user.Insert(ctx, f.pool, user.Record{
		ID:           invitedID,
		Email:        "insert-invited-" + invitedID + "@example.test",
		Name:         "Inserted Invited",
		PasswordHash: nil,
		Status:       user.StatusInvited,
	})
	if err != nil {
		t.Fatalf("user.Insert(nil password) error = %v", err)
	}
	if recInvited.PasswordUpdatedAt != nil {
		t.Fatalf("expected password_updated_at to be nil for nil password hash, got %v", recInvited.PasswordUpdatedAt)
	}
}
