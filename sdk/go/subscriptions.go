package hookflow

import (
	"context"
	"encoding/json"
	"fmt"
	"iter"
	"net/http"
	"net/url"
)

// EndpointSubscription is one exact-match event-type routing rule attached to
// an endpoint.
type EndpointSubscription struct {
	ID         string `json:"id"`
	EndpointID string `json:"endpoint_id"`
	EventType  string `json:"event_type"`
	IsActive   bool   `json:"is_active"`
}

// EndpointSubscriptionList is returned by
// GET /v1/organizations/{org_id}/endpoints/{endpoint_id}/subscriptions.
type EndpointSubscriptionList struct {
	Subscriptions []EndpointSubscription `json:"subscriptions"`
	NextCursor    string                 `json:"next_cursor,omitempty"`
}

// ListEndpointSubscriptionsOptions configures pagination for
// GET /v1/organizations/{org_id}/endpoints/{endpoint_id}/subscriptions.
type ListEndpointSubscriptionsOptions struct {
	Cursor   string
	PageSize int
}

// CreateEndpointSubscriptionResult is returned by
// POST /v1/organizations/{org_id}/endpoints/{endpoint_id}/subscriptions.
type CreateEndpointSubscriptionResult struct {
	EndpointSubscription
	// Created is true on 201 Created and false on 200 OK reactivation.
	Created bool `json:"-"`
	// Location is populated on 201 Created.
	Location string `json:"-"`
}

// ListEndpointSubscriptions calls
// GET /v1/organizations/{organization_id}/endpoints/{endpoint_id}/subscriptions
// (requires scope endpoints:read or endpoints:write).
func (c *Client) ListEndpointSubscriptions(ctx context.Context, organizationID, endpointID string) (*EndpointSubscriptionList, error) {
	return c.ListEndpointSubscriptionsPage(ctx, organizationID, endpointID, nil)
}

// ListEndpointSubscriptionsPage calls
// GET /v1/organizations/{organization_id}/endpoints/{endpoint_id}/subscriptions
// with optional keyset pagination parameters (requires scope endpoints:read or
// endpoints:write).
func (c *Client) ListEndpointSubscriptionsPage(ctx context.Context, organizationID, endpointID string, opts *ListEndpointSubscriptionsOptions) (*EndpointSubscriptionList, error) {
	orgID, err := validatePathID("organization_id", organizationID)
	if err != nil {
		return nil, err
	}
	epID, err := validatePathID("endpoint_id", endpointID)
	if err != nil {
		return nil, err
	}
	var query url.Values
	if opts != nil {
		query = buildPaginationQuery(opts.Cursor, opts.PageSize)
	}
	meta, err := c.do(ctx, requestSpec{
		method:        http.MethodGet,
		path:          "/v1/organizations/" + orgID + "/endpoints/" + epID + "/subscriptions",
		query:         query,
		authenticated: true,
	})
	if err != nil {
		return nil, err
	}
	var out EndpointSubscriptionList
	if err := decodeJSON(meta.body, &out); err != nil {
		return nil, err
	}
	return &out, nil
}

// EndpointSubscriptionsIter iterates through all routing rules for endpointID.
func (c *Client) EndpointSubscriptionsIter(ctx context.Context, organizationID, endpointID string, opts *ListEndpointSubscriptionsOptions) iter.Seq2[EndpointSubscription, error] {
	return func(yield func(EndpointSubscription, error) bool) {
		var pageOpts ListEndpointSubscriptionsOptions
		if opts != nil {
			pageOpts = *opts
		}
		for {
			page, err := c.ListEndpointSubscriptionsPage(ctx, organizationID, endpointID, &pageOpts)
			if err != nil {
				yield(EndpointSubscription{}, err)
				return
			}
			for _, item := range page.Subscriptions {
				if !yield(item, nil) {
					return
				}
			}
			if page.NextCursor == "" {
				return
			}
			pageOpts.Cursor = page.NextCursor
		}
	}
}

// CreateEndpointSubscription calls
// POST /v1/organizations/{organization_id}/endpoints/{endpoint_id}/subscriptions
// (requires scope endpoints:write).
func (c *Client) CreateEndpointSubscription(ctx context.Context, organizationID, endpointID, eventType string) (*CreateEndpointSubscriptionResult, error) {
	orgID, err := validatePathID("organization_id", organizationID)
	if err != nil {
		return nil, err
	}
	epID, err := validatePathID("endpoint_id", endpointID)
	if err != nil {
		return nil, err
	}
	body, err := json.Marshal(struct {
		EventType string `json:"event_type"`
	}{EventType: eventType})
	if err != nil {
		return nil, fmt.Errorf("hookflow: marshal subscription request: %w", err)
	}
	meta, err := c.do(ctx, requestSpec{
		method:        http.MethodPost,
		path:          "/v1/organizations/" + orgID + "/endpoints/" + epID + "/subscriptions",
		body:          body,
		authenticated: true,
	})
	if err != nil {
		return nil, err
	}
	var out CreateEndpointSubscriptionResult
	if err := decodeJSON(meta.body, &out.EndpointSubscription); err != nil {
		return nil, err
	}
	out.Created = meta.statusCode == http.StatusCreated
	out.Location = meta.headers.Get("Location")
	return &out, nil
}

// DeactivateEndpointSubscription calls
// DELETE /v1/organizations/{organization_id}/endpoints/{endpoint_id}/subscriptions/{subscription_id}
// (requires scope endpoints:write). HookFlow returns 200 OK with the
// deactivated subscription representation.
func (c *Client) DeactivateEndpointSubscription(ctx context.Context, organizationID, endpointID, subscriptionID string) (*EndpointSubscription, error) {
	orgID, err := validatePathID("organization_id", organizationID)
	if err != nil {
		return nil, err
	}
	epID, err := validatePathID("endpoint_id", endpointID)
	if err != nil {
		return nil, err
	}
	subID, err := validatePathID("subscription_id", subscriptionID)
	if err != nil {
		return nil, err
	}
	meta, err := c.do(ctx, requestSpec{
		method:        http.MethodDelete,
		path:          "/v1/organizations/" + orgID + "/endpoints/" + epID + "/subscriptions/" + subID,
		authenticated: true,
	})
	if err != nil {
		return nil, err
	}
	var out EndpointSubscription
	if err := decodeJSON(meta.body, &out); err != nil {
		return nil, err
	}
	return &out, nil
}
