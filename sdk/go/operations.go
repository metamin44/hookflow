package hookflow

import (
	"context"
	"net/http"
	"net/url"
	"strconv"
	"time"
)

// Approved operational observation windows.
const (
	OperationWindow1H  = "1h"
	OperationWindow24H = "24h"
	OperationWindow7D  = "7d"
	OperationWindow30D = "30d"
)

// OperationWindowRange describes one half-open UTC observation window [From, To).
type OperationWindowRange struct {
	From    time.Time `json:"from"`
	To      time.Time `json:"to"`
	Seconds int64     `json:"seconds"`
}

// OperationalDeliveryCounts summarizes deliveries created in a window.
type OperationalDeliveryCounts struct {
	Total       int64    `json:"total"`
	Initial     int64    `json:"initial"`
	Retry       int64    `json:"retry"`
	Pending     int64    `json:"pending"`
	Retrying    int64    `json:"retrying"`
	Succeeded   int64    `json:"succeeded"`
	Failed      int64    `json:"failed"`
	Expired     int64    `json:"expired"`
	Terminal    int64    `json:"terminal"`
	SuccessRate *float64 `json:"success_rate"`
}

// OperationalRetryEffectiveness summarizes manual retry generations created in
// a window.
type OperationalRetryEffectiveness struct {
	Generations int64    `json:"generations"`
	Succeeded   int64    `json:"succeeded"`
	Failed      int64    `json:"failed"`
	Expired     int64    `json:"expired"`
	InProgress  int64    `json:"in_progress"`
	Terminal    int64    `json:"terminal"`
	SuccessRate *float64 `json:"success_rate"`
}

// OperationalLatency summarizes completed attempt durations in a window.
type OperationalLatency struct {
	Attempts int64   `json:"attempts"`
	AvgMS    float64 `json:"avg_ms"`
	P95MS    float64 `json:"p95_ms"`
	Sampled  bool    `json:"sampled"`
}

// OperationalOverview is returned by
// GET /v1/organizations/{org_id}/operations/overview.
type OperationalOverview struct {
	Window             OperationWindowRange          `json:"window"`
	PreviousWindow     OperationWindowRange          `json:"previous_window"`
	EventsAccepted     int64                         `json:"events_accepted"`
	Deliveries         OperationalDeliveryCounts     `json:"deliveries"`
	PreviousDeliveries OperationalDeliveryCounts     `json:"previous_deliveries"`
	Latency            OperationalLatency            `json:"latency"`
	PreviousLatency    OperationalLatency            `json:"previous_latency"`
	Retries            OperationalRetryEffectiveness `json:"retries"`
	ObservedAt         time.Time                     `json:"observed_at"`
}

// OperationalEndpointHealth summarizes observed delivery activity for one
// endpoint inside a window.
type OperationalEndpointHealth struct {
	EndpointID              string     `json:"endpoint_id"`
	Name                    string     `json:"name"`
	Status                  string     `json:"status"`
	Deliveries              int64      `json:"deliveries"`
	Succeeded               int64      `json:"succeeded"`
	Failed                  int64      `json:"failed"`
	Expired                 int64      `json:"expired"`
	InProgress              int64      `json:"in_progress"`
	Terminal                int64      `json:"terminal"`
	SuccessRate             *float64   `json:"success_rate"`
	ConsecutiveFailures     int64      `json:"consecutive_failures"`
	StreakCapped            bool       `json:"streak_capped"`
	LastSucceededAt         *time.Time `json:"last_succeeded_at,omitempty"`
	LastFailedAt            *time.Time `json:"last_failed_at,omitempty"`
	LastSucceededDeliveryID *string    `json:"last_succeeded_delivery_id,omitempty"`
	LastFailedDeliveryID    *string    `json:"last_failed_delivery_id,omitempty"`
}

// OperationalEndpointHealthResponse is returned by
// GET /v1/organizations/{org_id}/operations/endpoints.
type OperationalEndpointHealthResponse struct {
	Window     OperationWindowRange        `json:"window"`
	Endpoints  []OperationalEndpointHealth `json:"endpoints"`
	Limit      int                         `json:"limit"`
	Truncated  bool                        `json:"truncated"`
	ObservedAt time.Time                   `json:"observed_at"`
}

// OperationalOverviewOptions configures GET .../operations/overview.
type OperationalOverviewOptions struct {
	Window string
}

// OperationalEndpointHealthOptions configures GET .../operations/endpoints.
type OperationalEndpointHealthOptions struct {
	Window string
	Limit  int
}

// GetOperationalOverview calls
// GET /v1/organizations/{organization_id}/operations/overview
// (requires independent scope operations:read).
func (c *Client) GetOperationalOverview(ctx context.Context, organizationID string, opts *OperationalOverviewOptions) (*OperationalOverview, error) {
	orgID, err := validatePathID("organization_id", organizationID)
	if err != nil {
		return nil, err
	}
	query := url.Values{}
	if opts != nil && opts.Window != "" {
		query.Set("window", opts.Window)
	}
	meta, err := c.do(ctx, requestSpec{
		method:        http.MethodGet,
		path:          "/v1/organizations/" + orgID + "/operations/overview",
		query:         query,
		authenticated: true,
	})
	if err != nil {
		return nil, err
	}
	var out OperationalOverview
	if err := decodeJSON(meta.body, &out); err != nil {
		return nil, err
	}
	return &out, nil
}

// GetOperationalEndpointHealth calls
// GET /v1/organizations/{organization_id}/operations/endpoints
// (requires independent scope operations:read).
func (c *Client) GetOperationalEndpointHealth(ctx context.Context, organizationID string, opts *OperationalEndpointHealthOptions) (*OperationalEndpointHealthResponse, error) {
	orgID, err := validatePathID("organization_id", organizationID)
	if err != nil {
		return nil, err
	}
	query := url.Values{}
	if opts != nil {
		if err := validateLimit(opts.Limit); err != nil {
			return nil, err
		}
		if opts.Window != "" {
			query.Set("window", opts.Window)
		}
		if opts.Limit > 0 {
			query.Set("limit", strconv.Itoa(opts.Limit))
		}
	}
	meta, err := c.do(ctx, requestSpec{
		method:        http.MethodGet,
		path:          "/v1/organizations/" + orgID + "/operations/endpoints",
		query:         query,
		authenticated: true,
	})
	if err != nil {
		return nil, err
	}
	var out OperationalEndpointHealthResponse
	if err := decodeJSON(meta.body, &out); err != nil {
		return nil, err
	}
	return &out, nil
}
