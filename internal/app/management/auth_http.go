package management

import (
	"encoding/json"
	"errors"
	"maps"
	"net/http"
	"slices"
	"strings"

	"github.com/metamin44/hookflow/internal/modules/membership"
	"github.com/metamin44/hookflow/internal/modules/session"
	"github.com/metamin44/hookflow/internal/modules/user"
)

const (
	authLoginPath            = "/v1/auth/login"
	authLogoutPath           = "/v1/auth/logout"
	authLogoutAllPath        = "/v1/auth/logout-all"
	authMePath               = "/v1/auth/me"
	authCurrentOrgSwitchPath = "/v1/auth/sessions/current/organization"
	authSessionsPath         = "/v1/auth/sessions"
	authSessionPath          = "/v1/auth/sessions/{session_id}"
	authPasswordPath         = "/v1/auth/password" //nolint:gosec // G101: HTTP route path constant, not a credential.
)

type meResponse struct {
	User                 user.Profile                  `json:"user"`
	SessionID            string                        `json:"session_id"`
	ActiveOrganizationID *string                       `json:"active_organization_id,omitempty"`
	Organizations        []membership.UserOrganization `json:"organizations"`
}

type sessionsListResponse struct {
	Sessions []session.Metadata `json:"sessions"`
}

func (h *Handler) authLogin(w http.ResponseWriter, r *http.Request) {
	if h.limiter != nil {
		if allowed, retryAfter := h.limiter.AllowPreAuth(r); !allowed {
			h.writeError(w, r, tooManyRequests(retryAfter))
			return
		}
	}
	if strings.TrimSpace(r.Header.Get("Authorization")) != "" {
		h.writeError(w, r, unauthorized("ambiguous_credentials", "do not send Authorization credentials to /v1/auth/login"))
		return
	}
	if h.sessionAuth == nil {
		h.writeError(w, r, unauthorizedSession("session_auth_unavailable", "human session authentication is not configured"))
		return
	}
	if originErr := h.sessionAuth.validateOptionalLoginOrigin(r, h.trustedProxies); originErr != nil {
		h.writeError(w, r, originErr)
		return
	}
	doc, appErr := decodeObject(w, r)
	if appErr != nil {
		h.writeError(w, r, appErr)
		return
	}
	email, password, appErr := decodeLoginRequest(doc)
	if appErr != nil {
		h.writeError(w, r, appErr)
		return
	}
	res, err := h.sessionAuth.Login(r.Context(), email, password, h.requestMeta(r))
	if err != nil {
		h.writeError(w, r, err)
		return
	}
	w.Header().Set("Cache-Control", "no-store")
	http.SetCookie(w, h.sessionAuth.sessionCookie(res.RawToken, res.CookieExpiry))
	writeJSON(w, http.StatusOK, res)
}

func (h *Handler) authLogout(w http.ResponseWriter, r *http.Request) {
	auth, ok := h.authenticateHumanOnly(w, r, false)
	if !ok {
		return
	}
	if err := h.sessionAuth.Logout(r.Context(), auth.Identity, h.requestMeta(r)); err != nil {
		h.writeError(w, r, err)
		return
	}
	w.Header().Set("Cache-Control", "no-store")
	http.SetCookie(w, h.sessionAuth.clearSessionCookie())
	w.WriteHeader(http.StatusNoContent)
}

func (h *Handler) authLogoutAll(w http.ResponseWriter, r *http.Request) {
	auth, ok := h.authenticateHumanOnly(w, r, false)
	if !ok {
		return
	}
	if err := h.sessionAuth.LogoutAll(r.Context(), auth.Identity, h.requestMeta(r)); err != nil {
		h.writeError(w, r, err)
		return
	}
	w.Header().Set("Cache-Control", "no-store")
	http.SetCookie(w, h.sessionAuth.clearSessionCookie())
	w.WriteHeader(http.StatusNoContent)
}

func (h *Handler) authMe(w http.ResponseWriter, r *http.Request) {
	auth, ok := h.authenticateHumanOnly(w, r, false)
	if !ok {
		return
	}
	u, err := user.FindByID(r.Context(), h.sessionAuth.db, auth.Identity.UserID)
	if err != nil {
		h.writeError(w, r, internalError())
		return
	}
	orgs, err := membership.ListByUser(r.Context(), h.sessionAuth.db, auth.Identity.UserID)
	if err != nil {
		h.writeError(w, r, internalError())
		return
	}
	activeOrgID := auth.Session.ActiveOrganizationID
	if activeOrgID != nil {
		stillMember := false
		for _, o := range orgs {
			if o.OrganizationID == *activeOrgID {
				stillMember = true
				break
			}
		}
		if !stillMember {
			activeOrgID = nil
		}
	}
	w.Header().Set("Cache-Control", "no-store")
	writeJSON(w, http.StatusOK, meResponse{
		User:                 u.Profile(),
		SessionID:            auth.Identity.SessionID,
		ActiveOrganizationID: activeOrgID,
		Organizations:        orgs,
	})
}

func (h *Handler) authSwitchOrganization(w http.ResponseWriter, r *http.Request) {
	auth, ok := h.authenticateHumanOnly(w, r, false)
	if !ok {
		return
	}
	doc, appErr := decodeObject(w, r)
	if appErr != nil {
		h.writeError(w, r, appErr)
		return
	}
	orgID, appErr := decodeSingleUUIDField(doc, "organization_id", "invalid_organization_id")
	if appErr != nil {
		h.writeError(w, r, appErr)
		return
	}
	res, err := h.sessionAuth.SwitchActiveOrganization(r.Context(), auth, orgID, h.requestMeta(r))
	if err != nil {
		var httpErr *HTTPError
		if errors.As(err, &httpErr) && httpErr.Status == http.StatusNotFound {
			h.logSecurityEvent(r, "security.cross_tenant_probe", http.StatusNotFound, "not_found", &auth.Identity)
		}
		h.writeError(w, r, err)
		return
	}
	w.Header().Set("Cache-Control", "no-store")
	http.SetCookie(w, h.sessionAuth.sessionCookie(res.RawToken, res.CookieExpiry))
	writeJSON(w, http.StatusOK, res)
}

func (h *Handler) authListSessions(w http.ResponseWriter, r *http.Request) {
	auth, ok := h.authenticateHumanOnly(w, r, false)
	if !ok {
		return
	}
	list, err := session.ListActiveByUser(r.Context(), h.sessionAuth.db, auth.Identity.UserID, h.sessionAuth.now().UTC())
	if err != nil {
		h.writeError(w, r, internalError())
		return
	}
	items := make([]session.Metadata, 0, len(list))
	for _, rec := range list {
		items = append(items, rec.Metadata(auth.Identity.SessionID))
	}
	w.Header().Set("Cache-Control", "no-store")
	writeJSON(w, http.StatusOK, sessionsListResponse{Sessions: items})
}

func (h *Handler) authRevokeSession(w http.ResponseWriter, r *http.Request) {
	auth, ok := h.authenticateHumanOnly(w, r, false)
	if !ok {
		return
	}
	sessionID := r.PathValue("session_id")
	if !pathUUID(sessionID) {
		h.writeError(w, r, notFound())
		return
	}
	if err := h.sessionAuth.RevokeOwnedSession(r.Context(), auth.Identity, sessionID, h.requestMeta(r)); err != nil {
		h.writeError(w, r, err)
		return
	}
	w.Header().Set("Cache-Control", "no-store")
	if sessionID == auth.Identity.SessionID {
		http.SetCookie(w, h.sessionAuth.clearSessionCookie())
	}
	w.WriteHeader(http.StatusNoContent)
}

func (h *Handler) authChangePassword(w http.ResponseWriter, r *http.Request) {
	auth, ok := h.authenticateHumanOnly(w, r, false)
	if !ok {
		return
	}
	doc, appErr := decodeObject(w, r)
	if appErr != nil {
		h.writeError(w, r, appErr)
		return
	}
	curPW, newPW, appErr := decodePasswordChangeRequest(doc)
	if appErr != nil {
		h.writeError(w, r, appErr)
		return
	}
	rawToken, expiry, err := h.sessionAuth.ChangePassword(r.Context(), auth, curPW, newPW, h.requestMeta(r))
	if err != nil {
		h.writeError(w, r, err)
		return
	}
	w.Header().Set("Cache-Control", "no-store")
	http.SetCookie(w, h.sessionAuth.sessionCookie(rawToken, expiry))
	w.WriteHeader(http.StatusNoContent)
}

func decodeLoginRequest(doc map[string]json.RawMessage) (string, string, *HTTPError) {
	for _, key := range slices.Sorted(maps.Keys(doc)) {
		if key != "email" && key != "password" {
			return "", "", unknownField(key)
		}
	}
	rawEmail, ok := doc["email"]
	if !ok {
		return "", "", fieldRejection("email", "invalid_email", "email is required")
	}
	email, appErr := decodeStringField(rawEmail, "email", "invalid_email")
	if appErr != nil {
		return "", "", appErr
	}
	if len(email) > user.MaxEmailLength {
		return "", "", fieldRejection("email", "invalid_email", "email exceeds maximum length")
	}
	rawPW, ok := doc["password"]
	if !ok {
		return "", "", fieldRejection("password", "invalid_password", "password is required")
	}
	pw, appErr := decodeStringField(rawPW, "password", "invalid_password")
	if appErr != nil {
		return "", "", appErr
	}
	if len(pw) > user.MaxPasswordLength {
		return "", "", fieldRejection("password", "invalid_password", "password exceeds maximum length")
	}
	return email, pw, nil
}

func decodePasswordChangeRequest(doc map[string]json.RawMessage) (string, string, *HTTPError) {
	for _, key := range slices.Sorted(maps.Keys(doc)) {
		if key != "current_password" && key != "new_password" {
			return "", "", unknownField(key)
		}
	}
	rawCur, ok := doc["current_password"]
	if !ok {
		return "", "", fieldRejection("current_password", "invalid_password", "current_password is required")
	}
	curPW, appErr := decodeStringField(rawCur, "current_password", "invalid_password")
	if appErr != nil {
		return "", "", appErr
	}
	rawNew, ok := doc["new_password"]
	if !ok {
		return "", "", fieldRejection("new_password", "invalid_password", "new_password is required")
	}
	newPW, appErr := decodeStringField(rawNew, "new_password", "invalid_password")
	if appErr != nil {
		return "", "", appErr
	}
	return curPW, newPW, nil
}

func decodeSingleUUIDField(doc map[string]json.RawMessage, fieldName, errCode string) (string, *HTTPError) {
	for _, key := range slices.Sorted(maps.Keys(doc)) {
		if key != fieldName {
			return "", unknownField(key)
		}
	}
	raw, ok := doc[fieldName]
	if !ok {
		return "", fieldRejection(fieldName, errCode, fieldName+" is required")
	}
	val, appErr := decodeStringField(raw, fieldName, errCode)
	if appErr != nil {
		return "", appErr
	}
	if !canonicalUUID(val) {
		return "", fieldRejection(fieldName, errCode, fieldName+" must be a canonical UUID")
	}
	return val, nil
}
