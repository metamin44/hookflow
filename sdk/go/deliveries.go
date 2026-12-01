package hookflow

import (
	"context"
	"iter"
	"net/http"
	"net/url"
	"strconv"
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
	meta, err := c.do(ctx, requestSpec{
		method:        http.MethodGet,
		path:          "/v1/deliveries",
		query:         buildDeliveryListQuery(opts),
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

func buildDeliveryListQuery(opts *ListDeliveriesOptions) url.Values {
	query := url.Values{}
	if opts == nil {
		return query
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
	if opts.Cursor != "" {
		query.Set("cursor", opts.Cursor)
	}
	if opts.PageSize > 0 {
		query.Set("page_size", strconv.Itoa(opts.PageSize))
	}
	return query
}

// DeliveriesIter iterates through all delivery pages matching opts.
func (c *Client) DeliveriesIter(ctx context.Context, opts *ListDeliveriesOptions) iter.Seq2[DeliverySummary, error] {
	return func(yield func(DeliverySummary, error) bool) {
		var pageOpts ListDeliveriesOptions
		if opts != nil {
			pageOpts = *opts
		}
		for {
			page, err := c.ListDeliveries(ctx, &pageOpts)
			if err != nil {
				yield(DeliverySummary{}, err)
				return
			}
			for _, item := range page.Deliveries {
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
	query := url.Values{}
	if opts != nil {
		if opts.Cursor != "" {
			query.Set("cursor", opts.Cursor)
		}
		if opts.PageSize > 0 {
			query.Set("page_size", strconv.Itoa(opts.PageSize))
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
	return func(yield func(Attempt, error) bool) {
		var pageOpts ListDeliveryAttemptsOptions
		if opts != nil {
			pageOpts = *opts
		}
		for {
			page, err := c.ListDeliveryAttempts(ctx, deliveryID, &pageOpts)
			if err != nil {
				yield(Attempt{}, err)
				return
			}
			for _, item := range page.Attempts {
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
