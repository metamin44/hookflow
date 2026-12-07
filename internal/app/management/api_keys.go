package management

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"maps"
	"net/http"
	"net/url"
	"slices"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/metamin44/hookflow/internal/app/accesskeys"
	"github.com/metamin44/hookflow/internal/modules/apikey"
	"github.com/metamin44/hookflow/internal/modules/audit"
	"github.com/metamin44/hookflow/internal/modules/history"
)

const (
	apiKeysPath = organizationsPath + "/api-keys"
	apiKeyPath  = apiKeysPath + "/{api_key_id}"
)

var apiKeyListFilterKeys = map[string]bool{
	"status":    true,
	"cursor":    true,
	"page_size": true,
}

var apiKeyCreateFields = map[string]struct{}{
	"name": {}, "scopes": {}, "expires_at": {},
}

var apiKeyForbiddenFields = map[string]struct{}{
	"id": {}, "organization_id": {}, "key_prefix": {}, "secret_hash": {},
	"hash_algorithm": {}, "last_used_at": {}, "revoked_at": {}, "created_at": {},
	"updated_at": {}, "api_key": {}, "created_by_user_id": {}, "revoked_by_user_id": {},
}

// APIKeyListQuery holds validated filters and pagination parameters.
type APIKeyListQuery struct {
	Status   string
	Cursor   string
	PageSize int
}

// APIKeyListResult is one keyset-paginated page of API key metadata.
type APIKeyListResult struct {
	APIKeys    []apikey.Metadata
	NextCursor string
}

// CreateAPIKeyInput is the validated HTTP request payload for key creation.
type CreateAPIKeyInput struct {
	Name      string
	Scopes    []string
	ExpiresAt *time.Time
}

type apiKeyResponse struct {
	ID              string     `json:"id"`
	OrganizationID  string     `json:"organization_id"`
	Name            string     `json:"name"`
	KeyPrefix       string     `json:"key_prefix"`
	HashAlgorithm   string     `json:"hash_algorithm"`
	Scopes          []string   `json:"scopes"`
	LastUsedAt      *time.Time `json:"last_used_at"`
	ExpiresAt       *time.Time `json:"expires_at"`
	RevokedAt       *time.Time `json:"revoked_at"`
	CreatedByUserID *string    `json:"created_by_user_id"`
	RevokedByUserID *string    `json:"revoked_by_user_id"`
	CreatedAt       time.Time  `json:"created_at"`
}

type createAPIKeyResponse struct {
	apiKeyResponse
	APIKey string `json:"api_key"`
}

type listAPIKeysResponse struct {
	APIKeys    []apiKeyResponse `json:"api_keys"`
	NextCursor string           `json:"next_cursor,omitempty"`
}

func apiKeyResponseOf(m apikey.Metadata) apiKeyResponse {
	scopes := m.Scopes
	if scopes == nil {
		scopes = []string{}
	}
	return apiKeyResponse{
		ID:              m.ID,
		OrganizationID:  m.OrganizationID,
		Name:            m.Name,
		KeyPrefix:       m.KeyPrefix,
		HashAlgorithm:   m.HashAlgorithm,
		Scopes:          scopes,
		LastUsedAt:      m.LastUsedAt,
		ExpiresAt:       m.ExpiresAt,
		RevokedAt:       m.RevokedAt,
		CreatedByUserID: m.CreatedByUserID,
		RevokedByUserID: m.RevokedByUserID,
		CreatedAt:       m.CreatedAt.UTC(),
	}
}

func (s *Service) apiKeysService() (*accesskeys.Service, error) {
	if s.accessKeys != nil {
		return s.accessKeys, nil
	}
	if s.pool == nil || s.random == nil {
		return nil, internalError()
	}
	return accesskeys.NewService(s.pool, s.random)
}

// ListAPIKeys returns one newest-first keyset-paginated page of metadata.
func (s *Service) ListAPIKeys(ctx context.Context, organizationID string, query APIKeyListQuery, cursorKey []byte) (APIKeyListResult, error) {
	pageSize, appErr := pageSizeOf(query.PageSize)
	if appErr != nil {
		return APIKeyListResult{}, appErr
	}
	codec, appErr := cursorCodec(cursorKey)
	if appErr != nil {
		return APIKeyListResult{}, appErr
	}
	statusFilter := query.Status
	if statusFilter == "" {
		statusFilter = "all"
	}
	fingerprint := history.Fingerprint(history.CursorAPIKeys, statusFilter)
	after, appErr := decodePosition(codec, query.Cursor, history.CursorAPIKeys, organizationID, "", fingerprint)
	if appErr != nil {
		return APIKeyListResult{}, appErr
	}
	var (
		afterTime *time.Time
		afterID   string
	)
	if after != nil {
		afterTime = &after.Time
		afterID = after.ID
	}
	svc, err := s.apiKeysService()
	if err != nil {
		return APIKeyListResult{}, err
	}
	records, hasMore, err := svc.ListPage(ctx, organizationID, statusFilter, afterTime, afterID, pageSize)
	if err != nil {
		return APIKeyListResult{}, mapAPIKeyError(err)
	}
	result := APIKeyListResult{APIKeys: records}
	if hasMore {
		last := records[len(records)-1]
		nextCursor, err := codec.Encode(history.Cursor{
			Kind:           history.CursorAPIKeys,
			OrganizationID: organizationID,
			Filters:        fingerprint,
			Time:           last.CreatedAt.UTC(),
			ID:             last.ID,
		})
		if err != nil {
			return APIKeyListResult{}, internalError()
		}
		result.NextCursor = nextCursor
	}
	return result, nil
}

// GetAPIKey returns non-secret metadata for a single organization API key.
func (s *Service) GetAPIKey(ctx context.Context, organizationID, keyID string) (apikey.Metadata, error) {
	if !canonicalUUID(keyID) {
		return apikey.Metadata{}, notFound()
	}
	svc, err := s.apiKeysService()
	if err != nil {
		return apikey.Metadata{}, err
	}
	record, err := svc.Get(ctx, organizationID, keyID)
	if err != nil {
		return apikey.Metadata{}, mapAPIKeyError(err)
	}
	return record, nil
}

// CreateAPIKey mints a tenant API key within callerScopes (or role key ceiling
// for human sessions), enforcing the active key ceiling and recording actor attribution.
func (s *Service) CreateAPIKey(ctx context.Context, identity Identity, callerScopes apikey.Set, meta RequestMeta, input CreateAPIKeyInput) (string, apikey.Metadata, error) {
	svc, err := s.apiKeysService()
	if err != nil {
		return "", apikey.Metadata{}, err
	}
	var (
		actor         accesskeys.AuditActor
		createdByUser *string
		maxScopes     = callerScopes
		authorizeInTx func(context.Context, pgx.Tx) error
	)
	if identity.EffectiveActorType() == audit.ActorUser {
		uid := identity.UserID
		actor = accesskeys.AuditActor{
			ActorType: audit.ActorUser,
			ActorID:   &uid,
			IP:        meta.IP,
			UserAgent: meta.UserAgent,
		}
		createdByUser = &uid
		_, roleKeyCeiling, _ := RolePolicy(identity.Role)
		maxScopes = roleKeyCeiling
		authorizeInTx = func(txCtx context.Context, tx pgx.Tx) error {
			requested, parseErr := apikey.ParseStrict(input.Scopes)
			if parseErr != nil {
				return mapAPIKeyError(parseErr)
			}
			_, err := s.authorizeHumanInTx(txCtx, tx, identity, func(liveRouteScopes, liveMaxKeyScopes apikey.Set, _ HumanPermissions) *HTTPError {
				if !liveRouteScopes.AllowsAPIKeysWrite() {
					return insufficientScope()
				}
				if !requested.IsSubsetOf(liveMaxKeyScopes) {
					return forbidden("insufficient_scope", "requested scopes exceed caller permissions")
				}
				return nil
			})
			return err
		}
	} else {
		kid := identity.APIKeyID
		actor = accesskeys.AuditActor{
			ActorType: audit.ActorAPIKey,
			ActorID:   &kid,
			IP:        meta.IP,
			UserAgent: meta.UserAgent,
		}
	}
	rawToken, record, err := svc.CreateWithOptions(ctx, identity.OrganizationID, input.Name, input.Scopes, input.ExpiresAt, accesskeys.CreateOptions{
		Actor:                 actor,
		CreatedByUserID:       createdByUser,
		CallerScopes:          &maxScopes,
		AuthorizeInTx:         authorizeInTx,
		EnforceActiveCap:      true,
		RequireExplicitScopes: true,
		ValidateFutureExpiry:  true,
	})
	if err != nil {
		return "", apikey.Metadata{}, mapAPIKeyError(err)
	}
	return rawToken, record, nil
}

// RevokeAPIKey idempotently revokes keyID, recording human revoker attribution
// only for human actors while preserving API-key self-revocation blocking.
func (s *Service) RevokeAPIKey(ctx context.Context, identity Identity, meta RequestMeta, keyID string) (apikey.Metadata, error) {
	if !canonicalUUID(keyID) {
		return apikey.Metadata{}, notFound()
	}
	svc, err := s.apiKeysService()
	if err != nil {
		return apikey.Metadata{}, err
	}
	var (
		actor         accesskeys.AuditActor
		authorizeInTx func(context.Context, pgx.Tx) error
	)
	if identity.EffectiveActorType() == audit.ActorUser {
		uid := identity.UserID
		actor = accesskeys.AuditActor{
			ActorType: audit.ActorUser,
			ActorID:   &uid,
			IP:        meta.IP,
			UserAgent: meta.UserAgent,
		}
		authorizeInTx = func(txCtx context.Context, tx pgx.Tx) error {
			_, err := s.authorizeHumanInTx(txCtx, tx, identity, func(liveRouteScopes, _ apikey.Set, _ HumanPermissions) *HTTPError {
				if !liveRouteScopes.AllowsAPIKeysWrite() {
					return insufficientScope()
				}
				return nil
			})
			return err
		}
	} else {
		kid := identity.APIKeyID
		actor = accesskeys.AuditActor{
			ActorType: audit.ActorAPIKey,
			ActorID:   &kid,
			IP:        meta.IP,
			UserAgent: meta.UserAgent,
		}
	}
	record, _, err := svc.RevokeWithOptions(ctx, identity.OrganizationID, keyID, accesskeys.RevokeOptions{
		Actor:         actor,
		AuthorizeInTx: authorizeInTx,
	})
	if err != nil {
		return apikey.Metadata{}, mapAPIKeyError(err)
	}
	return record, nil
}

func (h *Handler) listAPIKeys(w http.ResponseWriter, r *http.Request) {
	identity, scopes, ok := h.authenticate(w, r)
	if !ok || !h.sameTenant(w, r, identity) {
		return
	}
	if !scopes.AllowsAPIKeysRead() {
		h.writeError(w, r, insufficientScope())
		return
	}
	query, appErr := decodeAPIKeyListQuery(r.URL.Query())
	if appErr != nil {
		h.writeError(w, r, appErr)
		return
	}
	result, err := h.service.ListAPIKeys(r.Context(), identity.OrganizationID, query, h.cursorKey(r))
	if err != nil {
		h.writeError(w, r, err)
		return
	}
	items := make([]apiKeyResponse, 0, len(result.APIKeys))
	for _, record := range result.APIKeys {
		items = append(items, apiKeyResponseOf(record))
	}
	writeJSON(w, http.StatusOK, listAPIKeysResponse{
		APIKeys:    items,
		NextCursor: result.NextCursor,
	})
}

func (h *Handler) getAPIKey(w http.ResponseWriter, r *http.Request) {
	identity, scopes, ok := h.authenticate(w, r)
	if !ok || !h.sameTenant(w, r, identity) {
		return
	}
	if !scopes.AllowsAPIKeysRead() {
		h.writeError(w, r, insufficientScope())
		return
	}
	keyID := r.PathValue("api_key_id")
	if !pathUUID(keyID) {
		h.writeError(w, r, notFound())
		return
	}
	record, err := h.service.GetAPIKey(r.Context(), identity.OrganizationID, keyID)
	if err != nil {
		h.writeError(w, r, err)
		return
	}
	writeJSON(w, http.StatusOK, apiKeyResponseOf(record))
}

func (h *Handler) createAPIKey(w http.ResponseWriter, r *http.Request) {
	identity, scopes, ok := h.authenticate(w, r)
	if !ok || !h.sameTenant(w, r, identity) {
		return
	}
	if !scopes.AllowsAPIKeysWrite() {
		h.writeError(w, r, insufficientScope())
		return
	}
	document, appErr := decodeObject(w, r)
	if appErr != nil {
		h.writeError(w, r, appErr)
		return
	}
	input, appErr := decodeCreateAPIKey(document)
	if appErr != nil {
		h.writeError(w, r, appErr)
		return
	}
	rawToken, record, err := h.service.CreateAPIKey(r.Context(), identity, scopes, h.requestMeta(r), input)
	if err != nil {
		h.writeError(w, r, err)
		return
	}
	w.Header().Set("Cache-Control", "no-store")
	w.Header().Set("Location", "/v1/organizations/"+identity.OrganizationID+"/api-keys/"+record.ID)
	writeJSON(w, http.StatusCreated, createAPIKeyResponse{
		apiKeyResponse: apiKeyResponseOf(record),
		APIKey:         rawToken,
	})
}

func (h *Handler) revokeAPIKey(w http.ResponseWriter, r *http.Request) {
	identity, scopes, ok := h.authenticate(w, r)
	if !ok || !h.sameTenant(w, r, identity) {
		return
	}
	if !scopes.AllowsAPIKeysWrite() {
		h.writeError(w, r, insufficientScope())
		return
	}
	keyID := r.PathValue("api_key_id")
	if !pathUUID(keyID) {
		h.writeError(w, r, notFound())
		return
	}
	record, err := h.service.RevokeAPIKey(r.Context(), identity, h.requestMeta(r), keyID)
	if err != nil {
		h.writeError(w, r, err)
		return
	}
	h.auth.EvictKey(identity.OrganizationID, keyID)
	writeJSON(w, http.StatusOK, apiKeyResponseOf(record))
}

func decodeAPIKeyListQuery(values url.Values) (APIKeyListQuery, *HTTPError) {
	var query APIKeyListQuery
	if appErr := validateQueryKeys(values, apiKeyListFilterKeys); appErr != nil {
		return query, appErr
	}
	if values.Has("status") {
		query.Status = values.Get("status")
		switch query.Status {
		case "active", "revoked", "all":
		default:
			return query, fieldRejection("status", "invalid_status",
				"status must be one of active, revoked, all")
		}
	}
	var appErr *HTTPError
	if query.Cursor, appErr = decodeCursorFilter(values); appErr != nil {
		return query, appErr
	}
	if query.PageSize, appErr = decodePageSize(values); appErr != nil {
		return query, appErr
	}
	return query, nil
}

func decodeCreateAPIKey(document map[string]json.RawMessage) (CreateAPIKeyInput, *HTTPError) {
	var input CreateAPIKeyInput
	for _, key := range slices.Sorted(maps.Keys(document)) {
		raw := document[key]
		if _, forbidden := apiKeyForbiddenFields[key]; forbidden {
			return CreateAPIKeyInput{}, forbiddenField(key)
		}
		if _, allowed := apiKeyCreateFields[key]; !allowed {
			return CreateAPIKeyInput{}, unknownField(key)
		}
		switch key {
		case "name":
			value, appErr := decodeStringField(raw, "name", "invalid_name")
			if appErr != nil {
				return CreateAPIKeyInput{}, appErr
			}
			input.Name = value
		case "scopes":
			scopes, appErr := decodeScopesField(raw)
			if appErr != nil {
				return CreateAPIKeyInput{}, appErr
			}
			input.Scopes = scopes
		case "expires_at":
			value, appErr := decodeOptionalTime(raw, "expires_at")
			if appErr != nil {
				return CreateAPIKeyInput{}, appErr
			}
			input.ExpiresAt = value
		}
	}
	if _, present := document["name"]; !present || input.Name == "" {
		return CreateAPIKeyInput{}, fieldRejection("name", "invalid_name", "name is required")
	}
	if _, present := document["scopes"]; !present || len(input.Scopes) == 0 {
		return CreateAPIKeyInput{}, fieldRejection("scopes", "invalid_scopes",
			"scopes must contain at least one valid scope")
	}
	return input, nil
}

func decodeScopesField(raw json.RawMessage) ([]string, *HTTPError) {
	if bytes.Equal(bytes.TrimSpace(raw), []byte("null")) {
		return nil, fieldRejection("scopes", "invalid_scopes", "scopes must be a non-empty array of strings")
	}
	var items []json.RawMessage
	if err := json.Unmarshal(raw, &items); err != nil || len(items) == 0 {
		return nil, fieldRejection("scopes", "invalid_scopes", "scopes must be a non-empty array of strings")
	}
	scopes := make([]string, 0, len(items))
	for _, item := range items {
		if bytes.Equal(bytes.TrimSpace(item), []byte("null")) {
			return nil, fieldRejection("scopes", "invalid_scopes", "scopes entries must be strings")
		}
		var value string
		if err := json.Unmarshal(item, &value); err != nil {
			return nil, fieldRejection("scopes", "invalid_scopes", "scopes entries must be strings")
		}
		if strings.Contains(value, ",") || strings.TrimSpace(value) != value || value == "" {
			return nil, fieldRejection("scopes", "invalid_scopes", "scopes entries must be individual valid scope names")
		}
		scopes = append(scopes, value)
	}
	return scopes, nil
}

func mapAPIKeyError(err error) error {
	var httpErr *HTTPError
	if errors.As(err, &httpErr) {
		return httpErr
	}
	switch {
	case errors.Is(err, accesskeys.ErrOrganizationNotFound),
		errors.Is(err, accesskeys.ErrKeyNotFound):
		return notFound()
	case errors.Is(err, accesskeys.ErrOrganizationArchived):
		return forbidden("organization_archived", "archived organizations reject management writes")
	case errors.Is(err, accesskeys.ErrOrganizationSuspended):
		return forbidden("organization_suspended", "suspended organizations cannot create api keys")
	case errors.Is(err, accesskeys.ErrInvalidName):
		return fieldRejection("name", "invalid_name", "name must be 1 to 80 characters without control characters")
	case errors.Is(err, accesskeys.ErrMissingScopes),
		errors.Is(err, accesskeys.ErrInvalidScope):
		return fieldRejection("scopes", "invalid_scopes", "scopes must contain only supported API key scope names")
	case errors.Is(err, accesskeys.ErrScopeEscalation):
		return forbidden("insufficient_scope", "requested scopes exceed caller API key permissions")
	case errors.Is(err, accesskeys.ErrInvalidExpiry):
		return fieldRejection("expires_at", "invalid_expires_at", "expires_at must be a future RFC 3339 timestamp")
	case errors.Is(err, accesskeys.ErrNameConflict):
		return conflict("api_key_name_conflict", "an active api key with this name already exists")
	case errors.Is(err, accesskeys.ErrActiveKeyCap):
		return conflict("active_api_key_cap", "the organization has reached its active api key limit")
	case errors.Is(err, accesskeys.ErrPrefixCollision):
		return conflict("api_key_prefix_collision", "unable to allocate unique api key prefix; retry the request")
	case errors.Is(err, accesskeys.ErrSelfRevocationForbidden):
		return conflict("self_revocation_forbidden", "an api key cannot revoke itself")
	default:
		return err
	}
}
