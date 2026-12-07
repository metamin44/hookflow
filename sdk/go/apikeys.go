package hookflow

import (
	"context"
	"encoding/json"
	"fmt"
	"iter"
	"net/http"
	"net/url"
	"strings"
	"time"
)

// API key lifecycle status filters for ListAPIKeys.
const (
	APIKeyStatusActive  = "active"
	APIKeyStatusRevoked = "revoked"
	APIKeyStatusAll     = "all"
)

// APIKey is the non-secret metadata representation of an organization API key.
type APIKey struct {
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

// CreateAPIKeyRequest configures POST /v1/organizations/{org_id}/api-keys.
type CreateAPIKeyRequest struct {
	Name      string     `json:"name"`
	Scopes    []string   `json:"scopes"`
	ExpiresAt *time.Time `json:"expires_at,omitempty"`
}

// CreateAPIKeyResult is returned by POST /v1/organizations/{org_id}/api-keys.
type CreateAPIKeyResult struct {
	APIKey
	// RawAPIKey is the one-time Bearer token disclosed only on creation.
	RawAPIKey string `json:"api_key"`
	// Location is the Location response header.
	Location string `json:"-"`
}

// ListAPIKeysOptions filters and paginates
// GET /v1/organizations/{organization_id}/api-keys.
type ListAPIKeysOptions struct {
	Status   string
	Cursor   string
	PageSize int
}

// APIKeyList is one keyset-paginated page returned by ListAPIKeys.
type APIKeyList struct {
	APIKeys    []APIKey `json:"api_keys"`
	NextCursor string   `json:"next_cursor,omitempty"`
}

// ListAPIKeys calls GET /v1/organizations/{organization_id}/api-keys
// (requires scope api_keys:read or api_keys:write).
func (c *Client) ListAPIKeys(ctx context.Context, organizationID string, opts *ListAPIKeysOptions) (*APIKeyList, error) {
	orgID, err := validatePathID("organization_id", organizationID)
	if err != nil {
		return nil, err
	}
	query, err := buildAPIKeyListQuery(opts)
	if err != nil {
		return nil, err
	}
	meta, err := c.do(ctx, requestSpec{
		method:        http.MethodGet,
		path:          "/v1/organizations/" + orgID + "/api-keys",
		query:         query,
		authenticated: true,
	})
	if err != nil {
		return nil, err
	}
	var out APIKeyList
	if err := decodeJSON(meta.body, &out); err != nil {
		return nil, err
	}
	return &out, nil
}

// IterAPIKeys iterates newest-first through all API key metadata pages matching opts.
func (c *Client) IterAPIKeys(ctx context.Context, organizationID string, opts *ListAPIKeysOptions) iter.Seq2[APIKey, error] {
	var pageOpts ListAPIKeysOptions
	if opts != nil {
		pageOpts = *opts
	}
	return paginate(ctx, pageOpts.Cursor, func(cursor string) ([]APIKey, string, error) {
		pageOpts.Cursor = cursor
		page, err := c.ListAPIKeys(ctx, organizationID, &pageOpts)
		if err != nil {
			return nil, "", err
		}
		return page.APIKeys, page.NextCursor, nil
	})
}

// GetAPIKey calls GET /v1/organizations/{organization_id}/api-keys/{api_key_id}
// (requires scope api_keys:read or api_keys:write).
func (c *Client) GetAPIKey(ctx context.Context, organizationID, apiKeyID string) (*APIKey, error) {
	orgID, err := validatePathID("organization_id", organizationID)
	if err != nil {
		return nil, err
	}
	keyID, err := validatePathID("api_key_id", apiKeyID)
	if err != nil {
		return nil, err
	}
	meta, err := c.do(ctx, requestSpec{
		method:        http.MethodGet,
		path:          "/v1/organizations/" + orgID + "/api-keys/" + keyID,
		authenticated: true,
	})
	if err != nil {
		return nil, err
	}
	var out APIKey
	if err := decodeJSON(meta.body, &out); err != nil {
		return nil, err
	}
	return &out, nil
}

// CreateAPIKey calls POST /v1/organizations/{organization_id}/api-keys
// (requires scope api_keys:write). Requested scopes must be non-empty and
// within the caller key's effective scopes.
func (c *Client) CreateAPIKey(ctx context.Context, organizationID string, req CreateAPIKeyRequest) (*CreateAPIKeyResult, error) {
	orgID, err := validatePathID("organization_id", organizationID)
	if err != nil {
		return nil, err
	}
	if strings.TrimSpace(req.Name) == "" {
		return nil, fmt.Errorf("%w: api key name is required", ErrInvalidRequest)
	}
	if len(req.Scopes) == 0 {
		return nil, fmt.Errorf("%w: scopes must contain at least one entry", ErrInvalidRequest)
	}
	for _, s := range req.Scopes {
		if strings.TrimSpace(s) == "" {
			return nil, fmt.Errorf("%w: scope entries must not be blank", ErrInvalidRequest)
		}
	}
	body, err := json.Marshal(req)
	if err != nil {
		return nil, fmt.Errorf("hookflow: marshal create api key request: %w", err)
	}
	meta, err := c.do(ctx, requestSpec{
		method:        http.MethodPost,
		path:          "/v1/organizations/" + orgID + "/api-keys",
		body:          body,
		authenticated: true,
	})
	if err != nil {
		return nil, err
	}
	var out CreateAPIKeyResult
	if err := decodeJSON(meta.body, &out); err != nil {
		return nil, err
	}
	out.Location = meta.headers.Get("Location")
	return &out, nil
}

// RevokeAPIKey calls DELETE /v1/organizations/{organization_id}/api-keys/{api_key_id}
// (requires scope api_keys:write). Revocation is idempotent; self-revocation is rejected.
func (c *Client) RevokeAPIKey(ctx context.Context, organizationID, apiKeyID string) (*APIKey, error) {
	orgID, err := validatePathID("organization_id", organizationID)
	if err != nil {
		return nil, err
	}
	keyID, err := validatePathID("api_key_id", apiKeyID)
	if err != nil {
		return nil, err
	}
	meta, err := c.do(ctx, requestSpec{
		method:        http.MethodDelete,
		path:          "/v1/organizations/" + orgID + "/api-keys/" + keyID,
		authenticated: true,
	})
	if err != nil {
		return nil, err
	}
	var out APIKey
	if err := decodeJSON(meta.body, &out); err != nil {
		return nil, err
	}
	return &out, nil
}

func buildAPIKeyListQuery(opts *ListAPIKeysOptions) (url.Values, error) {
	if opts == nil {
		return url.Values{}, nil
	}
	query, err := buildPaginationQuery(opts.Cursor, opts.PageSize)
	if err != nil {
		return nil, err
	}
	if opts.Status != "" {
		switch opts.Status {
		case APIKeyStatusActive, APIKeyStatusRevoked, APIKeyStatusAll:
			query.Set("status", opts.Status)
		default:
			return nil, fmt.Errorf("%w: status must be one of active, revoked, all", ErrInvalidRequest)
		}
	}
	return query, nil
}
