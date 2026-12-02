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

// Organization subscription plan and status constants.
const (
	PlanFree       = "free"
	PlanPro        = "pro"
	PlanEnterprise = "enterprise"

	OrgSubscriptionStatusTrialing   = "trialing"
	OrgSubscriptionStatusActive     = "active"
	OrgSubscriptionStatusPastDue    = "past_due"
	OrgSubscriptionStatusCanceled   = "canceled"
	OrgSubscriptionStatusIncomplete = "incomplete"
)

// OrganizationSubscription represents one organization subscription period.
type OrganizationSubscription struct {
	ID                 string     `json:"id"`
	Plan               string     `json:"plan"`
	Status             string     `json:"status"`
	CurrentPeriodStart *time.Time `json:"current_period_start"`
	CurrentPeriodEnd   *time.Time `json:"current_period_end"`
	TrialEndsAt        *time.Time `json:"trial_ends_at"`
	CanceledAt         *time.Time `json:"canceled_at"`
	CreatedAt          time.Time  `json:"created_at"`
	UpdatedAt          time.Time  `json:"updated_at"`
}

// OrganizationSubscriptionResult wraps an OrganizationSubscription with its
// Contract A strong ETag.
type OrganizationSubscriptionResult struct {
	OrganizationSubscription
	ETag string `json:"-"`
}

// PutOrganizationSubscriptionRequest creates or replaces an organization's
// open subscription period.
type PutOrganizationSubscriptionRequest struct {
	Plan               string     `json:"plan"`
	Status             string     `json:"status"`
	CurrentPeriodStart *time.Time `json:"current_period_start,omitempty"`
	CurrentPeriodEnd   *time.Time `json:"current_period_end,omitempty"`
	TrialEndsAt        *time.Time `json:"trial_ends_at,omitempty"`
}

// PutOrganizationSubscriptionResult is returned by
// PUT /v1/organizations/{org_id}/subscription.
type PutOrganizationSubscriptionResult struct {
	OrganizationSubscription
	ETag string `json:"-"`
	// Created is true on 201 Created and false on 200 OK update/replacement.
	Created  bool   `json:"-"`
	Location string `json:"-"`
}

// OrganizationSubscriptionList is returned by
// GET /v1/organizations/{org_id}/subscriptions.
type OrganizationSubscriptionList struct {
	Subscriptions []OrganizationSubscription `json:"subscriptions"`
	NextCursor    string                     `json:"next_cursor,omitempty"`
}

// ListOrganizationSubscriptionsOptions configures pagination for
// GET /v1/organizations/{org_id}/subscriptions.
type ListOrganizationSubscriptionsOptions struct {
	Cursor   string
	PageSize int
}

// GetOrganizationSubscription calls GET /v1/organizations/{organization_id}/subscription
// (requires scope billing:read or billing:write).
func (c *Client) GetOrganizationSubscription(ctx context.Context, organizationID string) (*OrganizationSubscriptionResult, error) {
	orgID, err := validatePathID("organization_id", organizationID)
	if err != nil {
		return nil, err
	}
	meta, err := c.do(ctx, requestSpec{
		method:        http.MethodGet,
		path:          "/v1/organizations/" + orgID + "/subscription",
		authenticated: true,
	})
	if err != nil {
		return nil, err
	}
	var out OrganizationSubscriptionResult
	if err := decodeJSON(meta.body, &out.OrganizationSubscription); err != nil {
		return nil, err
	}
	out.ETag = meta.headers.Get("ETag")
	return &out, nil
}

// PutOrganizationSubscription calls PUT /v1/organizations/{organization_id}/subscription
// (requires scope billing:write).
//
// Pass an empty ifMatch when creating the first open period (sending If-Match
// when no open period exists yields 412 precondition_failed). Pass the current
// strong ETag when replacing an existing open period.
func (c *Client) PutOrganizationSubscription(ctx context.Context, organizationID string, req PutOrganizationSubscriptionRequest, ifMatch string) (*PutOrganizationSubscriptionResult, error) {
	orgID, err := validatePathID("organization_id", organizationID)
	if err != nil {
		return nil, err
	}
	if err := validateIfMatch(ifMatch); err != nil {
		return nil, err
	}
	body, err := json.Marshal(req)
	if err != nil {
		return nil, fmt.Errorf("hookflow: marshal organization subscription request: %w", err)
	}
	headers := make(http.Header, 1)
	if ifMatch != "" {
		headers.Set("If-Match", ifMatch)
	}
	meta, err := c.do(ctx, requestSpec{
		method:        http.MethodPut,
		path:          "/v1/organizations/" + orgID + "/subscription",
		headers:       headers,
		body:          body,
		authenticated: true,
	})
	if err != nil {
		return nil, err
	}
	var out PutOrganizationSubscriptionResult
	if err := decodeJSON(meta.body, &out.OrganizationSubscription); err != nil {
		return nil, err
	}
	out.ETag = meta.headers.Get("ETag")
	out.Created = meta.statusCode == http.StatusCreated
	out.Location = meta.headers.Get("Location")
	return &out, nil
}

// CancelOrganizationSubscription calls DELETE /v1/organizations/{organization_id}/subscription
// (requires scope billing:write).
func (c *Client) CancelOrganizationSubscription(ctx context.Context, organizationID string) (*OrganizationSubscriptionResult, error) {
	orgID, err := validatePathID("organization_id", organizationID)
	if err != nil {
		return nil, err
	}
	meta, err := c.do(ctx, requestSpec{
		method:        http.MethodDelete,
		path:          "/v1/organizations/" + orgID + "/subscription",
		authenticated: true,
	})
	if err != nil {
		return nil, err
	}
	var out OrganizationSubscriptionResult
	if err := decodeJSON(meta.body, &out.OrganizationSubscription); err != nil {
		return nil, err
	}
	out.ETag = meta.headers.Get("ETag")
	return &out, nil
}

// ListOrganizationSubscriptions calls GET /v1/organizations/{organization_id}/subscriptions
// (requires scope billing:read or billing:write).
func (c *Client) ListOrganizationSubscriptions(ctx context.Context, organizationID string) (*OrganizationSubscriptionList, error) {
	return c.ListOrganizationSubscriptionsPage(ctx, organizationID, nil)
}

// ListOrganizationSubscriptionsPage calls
// GET /v1/organizations/{organization_id}/subscriptions with optional keyset
// pagination parameters (requires scope billing:read or billing:write).
func (c *Client) ListOrganizationSubscriptionsPage(ctx context.Context, organizationID string, opts *ListOrganizationSubscriptionsOptions) (*OrganizationSubscriptionList, error) {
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
		path:          "/v1/organizations/" + orgID + "/subscriptions",
		query:         query,
		authenticated: true,
	})
	if err != nil {
		return nil, err
	}
	var out OrganizationSubscriptionList
	if err := decodeJSON(meta.body, &out); err != nil {
		return nil, err
	}
	return &out, nil
}

// OrganizationSubscriptionsIter iterates newest-first through all subscription
// periods for organizationID.
func (c *Client) OrganizationSubscriptionsIter(ctx context.Context, organizationID string, opts *ListOrganizationSubscriptionsOptions) iter.Seq2[OrganizationSubscription, error] {
	var pageOpts ListOrganizationSubscriptionsOptions
	if opts != nil {
		pageOpts = *opts
	}
	return paginate(ctx, pageOpts.Cursor, func(cursor string) ([]OrganizationSubscription, string, error) {
		pageOpts.Cursor = cursor
		page, err := c.ListOrganizationSubscriptionsPage(ctx, organizationID, &pageOpts)
		if err != nil {
			return nil, "", err
		}
		return page.Subscriptions, page.NextCursor, nil
	})
}
