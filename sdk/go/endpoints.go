package hookflow

import (
	"context"
	"encoding/json"
	"fmt"
	"iter"
	"net/http"
	"net/url"
	"time"
)

// Endpoint status constants.
const (
	EndpointStatusActive = "active"
	EndpointStatusPaused = "paused"

	// EndpointSigningSchemeHMACSHA256 is HookFlow V1's immutable signing scheme.
	EndpointSigningSchemeHMACSHA256 = "hmac_sha256"
)

// Endpoint is the public endpoint representation returned by management routes.
type Endpoint struct {
	ID            string            `json:"id"`
	Name          string            `json:"name"`
	Description   *string           `json:"description"`
	URL           string            `json:"url"`
	Status        string            `json:"status"`
	SigningScheme string            `json:"signing_scheme"`
	HTTPHeaders   map[string]string `json:"http_headers"`
}

// CreateEndpointRequest creates a new active webhook endpoint.
type CreateEndpointRequest struct {
	Name        string            `json:"name"`
	Description *string           `json:"description,omitempty"`
	URL         string            `json:"url"`
	HTTPHeaders map[string]string `json:"http_headers,omitempty"`
}

// CreateEndpointResult is returned by POST /v1/organizations/{org_id}/endpoints.
type CreateEndpointResult struct {
	Endpoint
	// Secret is the one-time whsec_ signing secret. Never disclosed again.
	Secret string `json:"secret"`
	// ETag is the Contract A strong entity tag returned in the ETag header.
	ETag string `json:"-"`
	// Location is the Location response header.
	Location string `json:"-"`
}

// EndpointList is returned by GET /v1/organizations/{org_id}/endpoints.
type EndpointList struct {
	Endpoints  []Endpoint `json:"endpoints"`
	NextCursor string     `json:"next_cursor,omitempty"`
}

// ListEndpointsOptions configures pagination for
// GET /v1/organizations/{org_id}/endpoints.
type ListEndpointsOptions struct {
	Cursor   string
	PageSize int
}

// EndpointResult wraps an Endpoint with its Contract A strong ETag.
type EndpointResult struct {
	Endpoint
	ETag string `json:"-"`
}

// PatchEndpointRequest updates one or more writable fields on an endpoint.
//
// Each Optional field supports three states:
//   - zero value: field omitted (leave unchanged)
//   - Value(v):   set field to v
//   - Null():     set field to JSON null (valid for Description to clear it)
type PatchEndpointRequest struct {
	Name        Optional[string]
	Description Optional[string]
	URL         Optional[string]
	HTTPHeaders Optional[map[string]string]
	Status      Optional[string]
}

// MarshalJSON encodes only explicitly set fields, preserving JSON null for
// Null() fields and empty objects for Value(map[string]string{}).
func (r PatchEndpointRequest) MarshalJSON() ([]byte, error) {
	doc := make(map[string]any, 5)
	if r.Name.IsSet() {
		if r.Name.IsNull() {
			doc["name"] = nil
		} else if v, ok := r.Name.Get(); ok {
			doc["name"] = v
		}
	}
	if r.Description.IsSet() {
		if r.Description.IsNull() {
			doc["description"] = nil
		} else if v, ok := r.Description.Get(); ok {
			doc["description"] = v
		}
	}
	if r.URL.IsSet() {
		if r.URL.IsNull() {
			doc["url"] = nil
		} else if v, ok := r.URL.Get(); ok {
			doc["url"] = v
		}
	}
	if r.HTTPHeaders.IsSet() {
		if r.HTTPHeaders.IsNull() {
			doc["http_headers"] = nil
		} else if v, ok := r.HTTPHeaders.Get(); ok {
			if v == nil {
				doc["http_headers"] = map[string]string{}
			} else {
				doc["http_headers"] = v
			}
		}
	}
	if r.Status.IsSet() {
		if r.Status.IsNull() {
			doc["status"] = nil
		} else if v, ok := r.Status.Get(); ok {
			doc["status"] = v
		}
	}
	return json.Marshal(doc)
}

// RotateEndpointSecretResult is returned by
// POST /v1/organizations/{org_id}/endpoints/{endpoint_id}/secret/rotate.
type RotateEndpointSecretResult struct {
	// Secret is the newly generated one-time whsec_ signing secret.
	Secret string `json:"secret"`
	// ETag is the updated Contract A strong entity tag.
	ETag string `json:"-"`
}

// EndpointTestEventType is the reserved synthetic event type emitted by TestEndpoint.
const EndpointTestEventType = "hookflow.endpoint.test"

// TestEndpointResult is returned by
// POST /v1/organizations/{org_id}/endpoints/{endpoint_id}/test.
type TestEndpointResult struct {
	EventID    string    `json:"event_id"`
	DeliveryID string    `json:"delivery_id"`
	EndpointID string    `json:"endpoint_id"`
	EventType  string    `json:"event_type"`
	Status     string    `json:"status"`
	CreatedAt  time.Time `json:"created_at"`
	// Replayed is true when HookFlow returned HookFlow-Idempotent-Replay: true.
	Replayed bool `json:"-"`
	// Location is the Location response header (/v1/deliveries/{delivery_id}).
	Location string `json:"-"`
}

// CreateEndpoint calls POST /v1/organizations/{organization_id}/endpoints
// (requires scope endpoints:write).
func (c *Client) CreateEndpoint(ctx context.Context, organizationID string, req CreateEndpointRequest) (*CreateEndpointResult, error) {
	orgID, err := validatePathID("organization_id", organizationID)
	if err != nil {
		return nil, err
	}
	body, err := json.Marshal(req)
	if err != nil {
		return nil, fmt.Errorf("hookflow: marshal create endpoint request: %w", err)
	}
	meta, err := c.do(ctx, requestSpec{
		method:        http.MethodPost,
		path:          "/v1/organizations/" + orgID + "/endpoints",
		body:          body,
		authenticated: true,
	})
	if err != nil {
		return nil, err
	}
	var out CreateEndpointResult
	if err := decodeJSON(meta.body, &out); err != nil {
		return nil, err
	}
	out.ETag = meta.headers.Get("ETag")
	out.Location = meta.headers.Get("Location")
	return &out, nil
}

// ListEndpoints calls GET /v1/organizations/{organization_id}/endpoints
// (requires scope endpoints:read or endpoints:write).
func (c *Client) ListEndpoints(ctx context.Context, organizationID string) (*EndpointList, error) {
	return c.ListEndpointsPage(ctx, organizationID, nil)
}

// ListEndpointsPage calls GET /v1/organizations/{organization_id}/endpoints
// with optional keyset pagination parameters (requires scope endpoints:read or
// endpoints:write).
func (c *Client) ListEndpointsPage(ctx context.Context, organizationID string, opts *ListEndpointsOptions) (*EndpointList, error) {
	orgID, err := validatePathID("organization_id", organizationID)
	if err != nil {
		return nil, err
	}
	var query url.Values
	if opts != nil {
		query, err = buildPaginationQuery(opts.Cursor, opts.PageSize)
		if err != nil {
			return nil, err
		}
	}
	meta, err := c.do(ctx, requestSpec{
		method:        http.MethodGet,
		path:          "/v1/organizations/" + orgID + "/endpoints",
		query:         query,
		authenticated: true,
	})
	if err != nil {
		return nil, err
	}
	var out EndpointList
	if err := decodeJSON(meta.body, &out); err != nil {
		return nil, err
	}
	return &out, nil
}

// EndpointsIter iterates through all live endpoints for organizationID.
func (c *Client) EndpointsIter(ctx context.Context, organizationID string, opts *ListEndpointsOptions) iter.Seq2[Endpoint, error] {
	var pageOpts ListEndpointsOptions
	if opts != nil {
		pageOpts = *opts
	}
	return paginate(ctx, pageOpts.Cursor, func(cursor string) ([]Endpoint, string, error) {
		pageOpts.Cursor = cursor
		page, err := c.ListEndpointsPage(ctx, organizationID, &pageOpts)
		if err != nil {
			return nil, "", err
		}
		return page.Endpoints, page.NextCursor, nil
	})
}

// GetEndpoint calls GET /v1/organizations/{organization_id}/endpoints/{endpoint_id}
// (requires scope endpoints:read or endpoints:write).
func (c *Client) GetEndpoint(ctx context.Context, organizationID, endpointID string) (*EndpointResult, error) {
	orgID, err := validatePathID("organization_id", organizationID)
	if err != nil {
		return nil, err
	}
	epID, err := validatePathID("endpoint_id", endpointID)
	if err != nil {
		return nil, err
	}
	meta, err := c.do(ctx, requestSpec{
		method:        http.MethodGet,
		path:          "/v1/organizations/" + orgID + "/endpoints/" + epID,
		authenticated: true,
	})
	if err != nil {
		return nil, err
	}
	var out EndpointResult
	if err := decodeJSON(meta.body, &out.Endpoint); err != nil {
		return nil, err
	}
	out.ETag = meta.headers.Get("ETag")
	return &out, nil
}

// PatchEndpoint calls PATCH /v1/organizations/{organization_id}/endpoints/{endpoint_id}
// (requires scope endpoints:write). If ifMatch is empty, the server returns
// 428 precondition_required.
func (c *Client) PatchEndpoint(ctx context.Context, organizationID, endpointID, ifMatch string, req PatchEndpointRequest) (*EndpointResult, error) {
	orgID, err := validatePathID("organization_id", organizationID)
	if err != nil {
		return nil, err
	}
	epID, err := validatePathID("endpoint_id", endpointID)
	if err != nil {
		return nil, err
	}
	if err := validateIfMatch(ifMatch); err != nil {
		return nil, err
	}
	body, err := json.Marshal(req)
	if err != nil {
		return nil, fmt.Errorf("hookflow: marshal patch endpoint request: %w", err)
	}
	headers := make(http.Header, 1)
	if ifMatch != "" {
		headers.Set("If-Match", ifMatch)
	}
	meta, err := c.do(ctx, requestSpec{
		method:        http.MethodPatch,
		path:          "/v1/organizations/" + orgID + "/endpoints/" + epID,
		headers:       headers,
		body:          body,
		authenticated: true,
	})
	if err != nil {
		return nil, err
	}
	var out EndpointResult
	if err := decodeJSON(meta.body, &out.Endpoint); err != nil {
		return nil, err
	}
	out.ETag = meta.headers.Get("ETag")
	return &out, nil
}

// DeleteEndpoint calls DELETE /v1/organizations/{organization_id}/endpoints/{endpoint_id}
// (requires scope endpoints:write).
func (c *Client) DeleteEndpoint(ctx context.Context, organizationID, endpointID string) error {
	orgID, err := validatePathID("organization_id", organizationID)
	if err != nil {
		return err
	}
	epID, err := validatePathID("endpoint_id", endpointID)
	if err != nil {
		return err
	}
	_, err = c.do(ctx, requestSpec{
		method:        http.MethodDelete,
		path:          "/v1/organizations/" + orgID + "/endpoints/" + epID,
		authenticated: true,
	})
	return err
}

// RotateEndpointSecret calls
// POST /v1/organizations/{organization_id}/endpoints/{endpoint_id}/secret/rotate
// (requires independent scope endpoints:secrets:rotate).
func (c *Client) RotateEndpointSecret(ctx context.Context, organizationID, endpointID, ifMatch string) (*RotateEndpointSecretResult, error) {
	orgID, err := validatePathID("organization_id", organizationID)
	if err != nil {
		return nil, err
	}
	epID, err := validatePathID("endpoint_id", endpointID)
	if err != nil {
		return nil, err
	}
	if err := validateIfMatch(ifMatch); err != nil {
		return nil, err
	}
	headers := make(http.Header, 1)
	if ifMatch != "" {
		headers.Set("If-Match", ifMatch)
	}
	meta, err := c.do(ctx, requestSpec{
		method:        http.MethodPost,
		path:          "/v1/organizations/" + orgID + "/endpoints/" + epID + "/secret/rotate",
		headers:       headers,
		authenticated: true,
	})
	if err != nil {
		return nil, err
	}
	var out RotateEndpointSecretResult
	if err := decodeJSON(meta.body, &out); err != nil {
		return nil, err
	}
	out.ETag = meta.headers.Get("ETag")
	return &out, nil
}

// TestEndpoint calls POST /v1/organizations/{organization_id}/endpoints/{endpoint_id}/test
// (requires scope endpoints:write). The caller must supply idempotencyKey explicitly.
func (c *Client) TestEndpoint(ctx context.Context, organizationID, endpointID, idempotencyKey string) (*TestEndpointResult, error) {
	orgID, err := validatePathID("organization_id", organizationID)
	if err != nil {
		return nil, err
	}
	epID, err := validatePathID("endpoint_id", endpointID)
	if err != nil {
		return nil, err
	}
	if err := ValidateIdempotencyKey(idempotencyKey); err != nil {
		return nil, err
	}
	headers := make(http.Header, 1)
	headers.Set("Idempotency-Key", idempotencyKey)

	meta, err := c.do(ctx, requestSpec{
		method:        http.MethodPost,
		path:          "/v1/organizations/" + orgID + "/endpoints/" + epID + "/test",
		headers:       headers,
		body:          []byte("{}"),
		authenticated: true,
	})
	if err != nil {
		return nil, err
	}
	var out TestEndpointResult
	if err := decodeJSON(meta.body, &out); err != nil {
		return nil, err
	}
	out.Replayed = meta.headers.Get("HookFlow-Idempotent-Replay") == "true"
	out.Location = meta.headers.Get("Location")
	return &out, nil
}
