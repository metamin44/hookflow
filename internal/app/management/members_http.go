package management

import (
	"encoding/json"
	"maps"
	"net/http"
	"slices"

	"github.com/metamin44/hookflow/internal/modules/user"
)

const (
	membersPath         = organizationsPath + "/members"
	memberPath          = membersPath + "/{member_id}"
	invitationsPath     = organizationsPath + "/invitations"
	acceptInvitationURL = "/v1/invitations/accept"
)

func (h *Handler) listMembers(w http.ResponseWriter, r *http.Request) {
	auth, ok := h.authenticateHumanOnly(w, r, true)
	if !ok {
		return
	}
	if !auth.Perms.MembersRead {
		h.writeError(w, r, forbidden("insufficient_role", "your organization role cannot view members"))
		return
	}
	cursor, pageSize, appErr := decodeManagementListQuery(r.URL.Query())
	if appErr != nil {
		h.writeError(w, r, appErr)
		return
	}
	result, err := h.service.ListMembers(r.Context(), auth.Identity.OrganizationID, cursor, pageSize, h.cursorKey(r))
	if err != nil {
		h.writeError(w, r, err)
		return
	}
	writeJSON(w, http.StatusOK, result)
}

func (h *Handler) createInvitation(w http.ResponseWriter, r *http.Request) {
	auth, ok := h.authenticateHumanOnly(w, r, true)
	if !ok {
		return
	}
	doc, appErr := decodeObject(w, r)
	if appErr != nil {
		h.writeError(w, r, appErr)
		return
	}
	email, role, appErr := decodeInvitationRequest(doc)
	if appErr != nil {
		h.writeError(w, r, appErr)
		return
	}
	res, err := h.service.CreateInvitation(r.Context(), auth.Identity, auth.Perms, h.requestMeta(r), email, role)
	if err != nil {
		h.writeError(w, r, err)
		return
	}
	w.Header().Set("Cache-Control", "no-store")
	writeJSON(w, http.StatusCreated, res)
}

func (h *Handler) acceptInvitation(w http.ResponseWriter, r *http.Request) {
	auth, ok := h.authenticateHumanOnly(w, r, false)
	if !ok {
		return
	}
	doc, appErr := decodeObject(w, r)
	if appErr != nil {
		h.writeError(w, r, appErr)
		return
	}
	rawToken, appErr := decodeInvitationTokenField(doc)
	if appErr != nil {
		h.writeError(w, r, appErr)
		return
	}
	member, err := h.service.AcceptInvitation(r.Context(), auth.Identity, h.requestMeta(r), rawToken)
	if err != nil {
		h.writeError(w, r, err)
		return
	}
	writeJSON(w, http.StatusOK, member)
}

func (h *Handler) updateMemberRole(w http.ResponseWriter, r *http.Request) {
	auth, ok := h.authenticateHumanOnly(w, r, true)
	if !ok {
		return
	}
	memberID := r.PathValue("member_id")
	if !pathUUID(memberID) {
		h.writeError(w, r, notFound())
		return
	}
	doc, appErr := decodeObject(w, r)
	if appErr != nil {
		h.writeError(w, r, appErr)
		return
	}
	role, appErr := decodeMemberRoleRequest(doc)
	if appErr != nil {
		h.writeError(w, r, appErr)
		return
	}
	updated, err := h.service.UpdateMemberRole(r.Context(), auth.Identity, auth.Perms, h.requestMeta(r), memberID, role)
	if err != nil {
		h.writeError(w, r, err)
		return
	}
	writeJSON(w, http.StatusOK, updated)
}

func (h *Handler) removeMember(w http.ResponseWriter, r *http.Request) {
	auth, ok := h.authenticateHumanOnly(w, r, true)
	if !ok {
		return
	}
	memberID := r.PathValue("member_id")
	if !pathUUID(memberID) {
		h.writeError(w, r, notFound())
		return
	}
	if err := h.service.RemoveMember(r.Context(), auth.Identity, auth.Perms, h.requestMeta(r), memberID); err != nil {
		h.writeError(w, r, err)
		return
	}
	w.WriteHeader(http.StatusNoContent)
}

func decodeInvitationRequest(doc map[string]json.RawMessage) (string, string, *HTTPError) {
	for _, key := range slices.Sorted(maps.Keys(doc)) {
		if key != "email" && key != "role" {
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
	rawRole, ok := doc["role"]
	if !ok {
		return "", "", fieldRejection("role", "invalid_role", "role is required")
	}
	role, appErr := decodeStringField(rawRole, "role", "invalid_role")
	if appErr != nil {
		return "", "", appErr
	}
	return email, role, nil
}

func decodeInvitationTokenField(doc map[string]json.RawMessage) (string, *HTTPError) {
	for _, key := range slices.Sorted(maps.Keys(doc)) {
		if key != "token" {
			return "", unknownField(key)
		}
	}
	rawTok, ok := doc["token"]
	if !ok {
		return "", fieldRejection("token", "invalid_invitation_token", "token is required")
	}
	tok, appErr := decodeStringField(rawTok, "token", "invalid_invitation_token")
	if appErr != nil {
		return "", appErr
	}
	if tok == "" || len(tok) > 128 {
		return "", fieldRejection("token", "invalid_invitation_token", "invitation token format is invalid")
	}
	return tok, nil
}

func decodeMemberRoleRequest(doc map[string]json.RawMessage) (string, *HTTPError) {
	for _, key := range slices.Sorted(maps.Keys(doc)) {
		if key != "role" {
			return "", unknownField(key)
		}
	}
	rawRole, ok := doc["role"]
	if !ok {
		return "", fieldRejection("role", "invalid_role", "role is required")
	}
	role, appErr := decodeStringField(rawRole, "role", "invalid_role")
	if appErr != nil {
		return "", appErr
	}
	return role, nil
}
