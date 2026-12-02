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

// Stored delivery state constants.
const (
	DeliveryStatePending   = "pending"
	DeliveryStateRetrying  = "retrying"
	DeliveryStateSucceeded = "succeeded"
	DeliveryStateFailed    = "failed"
	DeliveryStateExpired   = "expired"
)

// DeliverySummary is one delivery row returned by GET /v1/deliveries and
// embedded in EventDetail.
type DeliverySummary struct {
	ID                 string     `json:"id"`
	EventID            string     `json:"event_id"`
	EndpointID         string     `json:"endpoint_id"`
	State              string     `json:"state"`
	AttemptCount       int        `json:"attempt_count"`
	InProgress         bool       `json:"in_progress"`
	Generation         int        `json:"generation"`
	ParentDeliveryID   *string    `json:"parent_delivery_id"`
	CreatedAt          time.Time  `json:"created_at"`
	NextAttemptAt      *time.Time `json:"next_attempt_at"`
	LastAttemptAt      *time.Time `json:"last_attempt_at"`
	CompletedAt        *time.Time `json:"completed_at"`
	LastResponseStatus *int       `json:"last_response_status"`
	LeaseExpiresAt     *time.Time `json:"lease_expires_at,omitempty"`
	Diagnostic         string     `json:"diagnostic,omitempty"`
}

// DeliveryList is one page returned by GET /v1/deliveries.
type DeliveryList struct {
	Deliveries []DeliverySummary `json:"deliveries"`
	NextCursor string            `json:"next_cursor,omitempty"`
}

// DeliveryDetail is returned by GET /v1/deliveries/{delivery_id}.
type DeliveryDetail struct {
	DeliverySummary
	EventType string    `json:"event_type"`
	UpdatedAt time.Time `json:"updated_at"`
}

// Attempt is one completed HTTP delivery attempt returned by
// GET /v1/deliveries/{delivery_id}/attempts.
type Attempt struct {
	AttemptNumber  int       `json:"attempt_number"`
	Outcome        string    `json:"outcome"`
	ResponseStatus *int      `json:"response_status"`
	ErrorClass     *string   `json:"error_class"`
	ErrorMessage   string    `json:"error_message,omitempty"`
	DurationMS     *int      `json:"duration_ms"`
	StartedAt      time.Time `json:"started_at"`
	FinishedAt     time.Time `json:"finished_at"`
}

// AttemptList is one page returned by GET /v1/deliveries/{delivery_id}/attempts.
type AttemptList struct {
	Attempts   []Attempt `json:"attempts"`
	NextCursor string    `json:"next_cursor,omitempty"`
}

// RetryDeliveryResult is returned by POST /v1/deliveries/{delivery_id}/retry.
type RetryDeliveryResult struct {
	ID               string    `json:"id"`
	EventID          string    `json:"event_id"`
	EndpointID       string    `json:"endpoint_id"`
	Generation       int       `json:"generation"`
	ParentDeliveryID *string   `json:"parent_delivery_id"`
	State            string    `json:"state"`
	AttemptCount     int       `json:"attempt_count"`
	CreatedAt        time.Time `json:"created_at"`
	// Replayed is true when HookFlow returned 200 OK with HookFlow-Idempotent-Replay: true.
	Replayed bool `json:"-"`
	// Location is the Location response header (/v1/deliveries/{new_id}).
	Location string `json:"-"`
}

// ListDeliveriesOptions filters GET /v1/deliveries.
type ListDeliveriesOptions struct {
	EventID     string
	EndpointID  string
	State       string
	CreatedFrom *time.Time
	CreatedTo   *time.Time
	Cursor      string
	PageSize    int
}

// ListDeliveryAttemptsOptions configures pagination for
// GET /v1/deliveries/{delivery_id}/attempts.
type ListDeliveryAttemptsOptions struct {
	Cursor   string
	PageSize int
}

// ListDeliveries calls GET /v1/deliveries (requires scope deliveries:read).
func (c *Client) ListDeliveries(ctx context.Context, opts *ListDeliveriesOptions) (*DeliveryList, error) {
	query, err := buildDeliveryListQuery(opts)
	if err != nil {
		return nil, err
	}
	meta, err := c.do(ctx, requestSpec{
		method:        http.MethodGet,
		path:          "/v1/deliveries",
		query:         query,
		authenticated: true,
	})
	if err != nil {
		return nil, err
	}
	var out DeliveryList
	if err := decodeJSON(meta.body, &out); err != nil {
		return nil, err
	}
	return &out, nil
}

func buildDeliveryListQuery(opts *ListDeliveriesOptions) (url.Values, error) {
	if opts == nil {
		return url.Values{}, nil
	}
	query, err := buildPaginationQuery(opts.Cursor, opts.PageSize)
	if err != nil {
		return nil, err
	}
	if opts.EventID != "" {
		query.Set("event_id", opts.EventID)
	}
	if opts.EndpointID != "" {
		query.Set("endpoint_id", opts.EndpointID)
	}
	if opts.State != "" {
		query.Set("state", opts.State)
	}
	if opts.CreatedFrom != nil {
		query.Set("created_from", opts.CreatedFrom.UTC().Format(time.RFC3339Nano))
	}
	if opts.CreatedTo != nil {
		query.Set("created_to", opts.CreatedTo.UTC().Format(time.RFC3339Nano))
	}
	return query, nil
}

// DeliveriesIter iterates through all delivery pages matching opts.
func (c *Client) DeliveriesIter(ctx context.Context, opts *ListDeliveriesOptions) iter.Seq2[DeliverySummary, error] {
	var pageOpts ListDeliveriesOptions
	if opts != nil {
		pageOpts = *opts
	}
	return paginate(ctx, pageOpts.Cursor, func(cursor string) ([]DeliverySummary, string, error) {
		pageOpts.Cursor = cursor
		page, err := c.ListDeliveries(ctx, &pageOpts)
		if err != nil {
			return nil, "", err
		}
		return page.Deliveries, page.NextCursor, nil
	})
}

// GetDelivery calls GET /v1/deliveries/{delivery_id} (requires scope deliveries:read).
func (c *Client) GetDelivery(ctx context.Context, deliveryID string) (*DeliveryDetail, error) {
	escapedID, err := validatePathID("delivery_id", deliveryID)
	if err != nil {
		return nil, err
	}
	meta, err := c.do(ctx, requestSpec{
		method:        http.MethodGet,
		path:          "/v1/deliveries/" + escapedID,
		authenticated: true,
	})
	if err != nil {
		return nil, err
	}
	var out DeliveryDetail
	if err := decodeJSON(meta.body, &out); err != nil {
		return nil, err
	}
	return &out, nil
}

// ListDeliveryAttempts calls GET /v1/deliveries/{delivery_id}/attempts
// (requires scope deliveries:read).
func (c *Client) ListDeliveryAttempts(ctx context.Context, deliveryID string, opts *ListDeliveryAttemptsOptions) (*AttemptList, error) {
	escapedID, err := validatePathID("delivery_id", deliveryID)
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
		path:          "/v1/deliveries/" + escapedID + "/attempts",
		query:         query,
		authenticated: true,
	})
	if err != nil {
		return nil, err
	}
	var out AttemptList
	if err := decodeJSON(meta.body, &out); err != nil {
		return nil, err
	}
	return &out, nil
}

// DeliveryAttemptsIter iterates oldest-first through all attempt pages for a
// delivery.
func (c *Client) DeliveryAttemptsIter(ctx context.Context, deliveryID string, opts *ListDeliveryAttemptsOptions) iter.Seq2[Attempt, error] {
	var pageOpts ListDeliveryAttemptsOptions
	if opts != nil {
		pageOpts = *opts
	}
	return paginate(ctx, pageOpts.Cursor, func(cursor string) ([]Attempt, string, error) {
		pageOpts.Cursor = cursor
		page, err := c.ListDeliveryAttempts(ctx, deliveryID, &pageOpts)
		if err != nil {
			return nil, "", err
		}
		return page.Attempts, page.NextCursor, nil
	})
}

// RetryDelivery calls POST /v1/deliveries/{delivery_id}/retry (requires scope
// deliveries:retry). The caller must supply idempotencyKey explicitly; the SDK
// never generates or replaces it.
func (c *Client) RetryDelivery(ctx context.Context, deliveryID, idempotencyKey string) (*RetryDeliveryResult, error) {
	escapedID, err := validatePathID("delivery_id", deliveryID)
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
		path:          "/v1/deliveries/" + escapedID + "/retry",
		headers:       headers,
		authenticated: true,
	})
	if err != nil {
		return nil, err
	}
	var out RetryDeliveryResult
	if err := decodeJSON(meta.body, &out); err != nil {
		return nil, err
	}
	out.Replayed = meta.statusCode == http.StatusOK || meta.headers.Get("HookFlow-Idempotent-Replay") == "true"
	out.Location = meta.headers.Get("Location")
	return &out, nil
}

// BulkRetryDeliveriesRequest is the payload sent to POST /v1/deliveries/retry.
type BulkRetryDeliveriesRequest struct {
	DeliveryIDs []string `json:"delivery_ids"`
}

// BulkRetrySummary reports aggregate counts across one bulk retry call.
type BulkRetrySummary struct {
	Requested int `json:"requested"`
	Retried   int `json:"retried"`
	Failed    int `json:"failed"`
}

// BulkRetryDeliveryResult reports one delivery's outcome in request order.
type BulkRetryDeliveryResult struct {
	DeliveryID    string     `json:"delivery_id"`
	Status        string     `json:"status"`
	NewDeliveryID string     `json:"new_delivery_id,omitempty"`
	EventID       string     `json:"event_id,omitempty"`
	EndpointID    string     `json:"endpoint_id,omitempty"`
	Generation    int        `json:"generation,omitempty"`
	State         string     `json:"state,omitempty"`
	CreatedAt     *time.Time `json:"created_at,omitempty"`
	ErrorCode     string     `json:"error_code,omitempty"`
}

// BulkRetryDeliveriesResult is returned by POST /v1/deliveries/retry.
type BulkRetryDeliveriesResult struct {
	Summary BulkRetrySummary          `json:"summary"`
	Results []BulkRetryDeliveryResult `json:"results"`
	// Replayed is true when HookFlow returned HookFlow-Idempotent-Replay: true.
	Replayed bool `json:"-"`
}

// BulkRetryDeliveries calls POST /v1/deliveries/retry (requires scope
// deliveries:retry). Accepts 1 to 100 non-empty delivery IDs and requires an
// explicit idempotencyKey.
func (c *Client) BulkRetryDeliveries(ctx context.Context, deliveryIDs []string, idempotencyKey string) (*BulkRetryDeliveriesResult, error) {
	if len(deliveryIDs) == 0 || len(deliveryIDs) > 100 {
		return nil, fmt.Errorf("%w: delivery_ids must contain 1 to 100 entries", ErrInvalidRequest)
	}
	seen := make(map[string]struct{}, len(deliveryIDs))
	for _, id := range deliveryIDs {
		trimmed := strings.TrimSpace(id)
		if trimmed == "" || trimmed != id {
			return nil, fmt.Errorf("%w: delivery_ids entries must be non-empty without surrounding whitespace", ErrInvalidRequest)
		}
		if _, dup := seen[id]; dup {
			return nil, fmt.Errorf("%w: delivery_ids must not contain duplicates", ErrInvalidRequest)
		}
		seen[id] = struct{}{}
	}
	if err := ValidateIdempotencyKey(idempotencyKey); err != nil {
		return nil, err
	}
	body, err := json.Marshal(BulkRetryDeliveriesRequest{DeliveryIDs: deliveryIDs})
	if err != nil {
		return nil, fmt.Errorf("hookflow: marshal bulk retry request: %w", err)
	}
	headers := make(http.Header, 1)
	headers.Set("Idempotency-Key", idempotencyKey)

	meta, err := c.do(ctx, requestSpec{
		method:        http.MethodPost,
		path:          "/v1/deliveries/retry",
		headers:       headers,
		body:          body,
		authenticated: true,
	})
	if err != nil {
		return nil, err
	}
	var out BulkRetryDeliveriesResult
	if err := decodeJSON(meta.body, &out); err != nil {
		return nil, err
	}
	out.Replayed = meta.headers.Get("HookFlow-Idempotent-Replay") == "true"
	return &out, nil
}
