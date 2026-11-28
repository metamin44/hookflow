package hookflow

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"iter"
	"net/http"
	"net/url"
	"strconv"
	"time"
)

// IngestEventRequest carries the explicit Idempotency-Key and event envelope
// for POST /v1/events.
type IngestEventRequest struct {
	// IdempotencyKey is required (1 to 200 UTF-8 bytes, no control characters).
	// The SDK never generates or modifies this key.
	IdempotencyKey string

	// EventType is the exact lowercase routing key (1 to 160 chars from
	// [a-z0-9_.-]).
	EventType string

	// Payload must marshal to a JSON object (e.g., map[string]any, struct, or
	// json.RawMessage containing a JSON object).
	Payload any
}

// IngestEventResult is returned by POST /v1/events.
type IngestEventResult struct {
	EventID          string    `json:"event_id"`
	DestinationCount int       `json:"destination_count"`
	ReceivedAt       time.Time `json:"received_at"`
	// Replayed is true when HookFlow returned HookFlow-Idempotent-Replay: true.
	Replayed bool `json:"-"`
}

// EventDeliveryCounts summarizes deliveries belonging to one event.
type EventDeliveryCounts struct {
	Total        int `json:"total"`
	InitialTotal int `json:"initial_total"`
	RetryTotal   int `json:"retry_total"`
	Pending      int `json:"pending"`
	Retrying     int `json:"retrying"`
	Succeeded    int `json:"succeeded"`
	Failed       int `json:"failed"`
	Expired      int `json:"expired"`
}

// EventSummary is one row returned by GET /v1/events.
type EventSummary struct {
	ID              string              `json:"id"`
	Type            string              `json:"type"`
	ReceivedAt      time.Time           `json:"received_at"`
	CreatedAt       time.Time           `json:"created_at"`
	DeliverySummary EventDeliveryCounts `json:"delivery_summary"`
}

// EventList is one page returned by GET /v1/events.
type EventList struct {
	Events     []EventSummary `json:"events"`
	NextCursor string         `json:"next_cursor,omitempty"`
}

// EventDetail is returned by GET /v1/events/{event_id}.
type EventDetail struct {
	EventSummary
	Payload             json.RawMessage   `json:"payload"`
	DestinationCount    int               `json:"destination_count"`
	Deliveries          []DeliverySummary `json:"deliveries"`
	DeliveriesTruncated bool              `json:"deliveries_truncated,omitempty"`
}

// ListEventsOptions filters GET /v1/events.
type ListEventsOptions struct {
	Type         string
	EndpointID   string
	ReceivedFrom *time.Time
	ReceivedTo   *time.Time
	Cursor       string
	PageSize     int
}

// IngestEvent submits an event to POST /v1/events (requires scope events:write).
//
// The caller must provide IdempotencyKey explicitly; the SDK validates it
// client-side and never generates or alters it.
func (c *Client) IngestEvent(ctx context.Context, req IngestEventRequest) (*IngestEventResult, error) {
	if err := ValidateIdempotencyKey(req.IdempotencyKey); err != nil {
		return nil, err
	}
	if req.EventType == "" {
		return nil, fmt.Errorf("%w: event_type is required", ErrInvalidRequest)
	}
	if req.Payload == nil {
		return nil, fmt.Errorf("%w: payload must be a JSON object", ErrInvalidRequest)
	}
	payloadBytes, err := json.Marshal(req.Payload)
	if err != nil {
		return nil, fmt.Errorf("%w: marshal payload: %w", ErrInvalidRequest, err)
	}
	trimmed := bytes.TrimSpace(payloadBytes)
	if len(trimmed) == 0 || trimmed[0] != '{' {
		return nil, fmt.Errorf("%w: payload must serialize to a JSON object", ErrInvalidRequest)
	}

	wireBody, err := json.Marshal(struct {
		EventType string          `json:"event_type"`
		Payload   json.RawMessage `json:"payload"`
	}{
		EventType: req.EventType,
		Payload:   json.RawMessage(trimmed),
	})
	if err != nil {
		return nil, fmt.Errorf("hookflow: marshal ingest event request: %w", err)
	}

	headers := make(http.Header, 1)
	headers.Set("Idempotency-Key", req.IdempotencyKey)

	meta, err := c.do(ctx, requestSpec{
		method:        http.MethodPost,
		path:          "/v1/events",
		headers:       headers,
		body:          wireBody,
		authenticated: true,
	})
	if err != nil {
		return nil, err
	}
	var out IngestEventResult
	if err := decodeJSON(meta.body, &out); err != nil {
		return nil, err
	}
	out.Replayed = meta.headers.Get("HookFlow-Idempotent-Replay") == "true"
	return &out, nil
}

// ListEvents calls GET /v1/events (requires scope deliveries:read).
func (c *Client) ListEvents(ctx context.Context, opts *ListEventsOptions) (*EventList, error) {
	meta, err := c.do(ctx, requestSpec{
		method:        http.MethodGet,
		path:          "/v1/events",
		query:         buildEventListQuery(opts),
		authenticated: true,
	})
	if err != nil {
		return nil, err
	}
	var out EventList
	if err := decodeJSON(meta.body, &out); err != nil {
		return nil, err
	}
	return &out, nil
}

func buildEventListQuery(opts *ListEventsOptions) url.Values {
	query := url.Values{}
	if opts == nil {
		return query
	}
	if opts.Type != "" {
		query.Set("type", opts.Type)
	}
	if opts.EndpointID != "" {
		query.Set("endpoint_id", opts.EndpointID)
	}
	if opts.ReceivedFrom != nil {
		query.Set("received_from", opts.ReceivedFrom.UTC().Format(time.RFC3339Nano))
	}
	if opts.ReceivedTo != nil {
		query.Set("received_to", opts.ReceivedTo.UTC().Format(time.RFC3339Nano))
	}
	if opts.Cursor != "" {
		query.Set("cursor", opts.Cursor)
	}
	if opts.PageSize > 0 {
		query.Set("page_size", strconv.Itoa(opts.PageSize))
	}
	return query
}

// EventsIter returns an iterator over all event pages matching opts.
// Continuation cursors are passed automatically with the same filter set and
// bearer credential.
func (c *Client) EventsIter(ctx context.Context, opts *ListEventsOptions) iter.Seq2[EventSummary, error] {
	return func(yield func(EventSummary, error) bool) {
		var pageOpts ListEventsOptions
		if opts != nil {
			pageOpts = *opts
		}
		for {
			page, err := c.ListEvents(ctx, &pageOpts)
			if err != nil {
				yield(EventSummary{}, err)
				return
			}
			for _, item := range page.Events {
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

// GetEvent calls GET /v1/events/{event_id} (requires scope deliveries:read).
func (c *Client) GetEvent(ctx context.Context, eventID string) (*EventDetail, error) {
	escapedID, err := validatePathID("event_id", eventID)
	if err != nil {
		return nil, err
	}
	meta, err := c.do(ctx, requestSpec{
		method:        http.MethodGet,
		path:          "/v1/events/" + escapedID,
		authenticated: true,
	})
	if err != nil {
		return nil, err
	}
	var out EventDetail
	if err := decodeJSON(meta.body, &out); err != nil {
		return nil, err
	}
	return &out, nil
}
