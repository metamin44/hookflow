package hookflow

import (
	"context"
	"net/http"
)

// HealthStatus is returned by GET /health/live and GET /health/ready.
type HealthStatus struct {
	Status string `json:"status"`
}

// HealthLive calls GET /health/live without sending Authorization credentials.
func (c *Client) HealthLive(ctx context.Context) (*HealthStatus, error) {
	meta, err := c.do(ctx, requestSpec{
		method:        http.MethodGet,
		path:          "/health/live",
		authenticated: false,
	})
	if err != nil {
		return nil, err
	}
	var out HealthStatus
	if err := decodeJSON(meta.body, &out); err != nil {
		return nil, err
	}
	return &out, nil
}

// HealthReady calls GET /health/ready without sending Authorization credentials.
// A 503 response is returned as an *APIError with StatusCode 503.
func (c *Client) HealthReady(ctx context.Context) (*HealthStatus, error) {
	meta, err := c.do(ctx, requestSpec{
		method:        http.MethodGet,
		path:          "/health/ready",
		authenticated: false,
	})
	if err != nil {
		return nil, err
	}
	var out HealthStatus
	if err := decodeJSON(meta.body, &out); err != nil {
		return nil, err
	}
	return &out, nil
}
