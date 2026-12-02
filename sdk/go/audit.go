package hookflow

import (
	"context"
	"encoding/json"
	"iter"
	"net/http"
	"net/url"
	"strconv"
	"time"
)

// Audit log actor type constants.
const (
	AuditActorUser    = "user"
	AuditActorAPIKey  = "api_key"
	AuditActorSystem  = "system"
	AuditActorService = "service"
)

// Audit log target type constants.
const (
	AuditTargetEndpoint                 = "endpoint"
	AuditTargetEndpointSubscription     = "endpoint_subscription"
	AuditTargetOrganizationSubscription = "organization_subscription"
	AuditTargetAPIKey                   = "api_key"
	AuditTargetDelivery                 = "delivery"
)

// AuditLog is one immutable, organization-scoped administrative audit trail
// entry returned by GET /v1/organizations/{organization_id}/audit-logs.
type AuditLog struct {
	ID         string          `json:"id"`
	ActorType  string          `json:"actor_type"`
	ActorID    *string         `json:"actor_id"`
	Action     string          `json:"action"`
	TargetType *string         `json:"target_type"`
	TargetID   *string         `json:"target_id"`
	IP         *string         `json:"ip"`
	UserAgent  *string         `json:"user_agent"`
	Metadata   json.RawMessage `json:"metadata"`
	OccurredAt time.Time       `json:"occurred_at"`
}

// AuditLogList is one page returned by
// GET /v1/organizations/{organization_id}/audit-logs.
type AuditLogList struct {
	AuditLogs  []AuditLog `json:"audit_logs"`
	NextCursor string     `json:"next_cursor,omitempty"`
}

// ListAuditLogsOptions filters and paginates
// GET /v1/organizations/{organization_id}/audit-logs.
type ListAuditLogsOptions struct {
	Action       string
	ActorType    string
	ActorID      string
	TargetType   string
	TargetID     string
	OccurredFrom *time.Time
	OccurredTo   *time.Time
	Cursor       string
	PageSize     int
}

// ListAuditLogs calls GET /v1/organizations/{organization_id}/audit-logs
// (requires independent scope audit:read).
func (c *Client) ListAuditLogs(ctx context.Context, organizationID string, opts *ListAuditLogsOptions) (*AuditLogList, error) {
	orgID, err := validatePathID("organization_id", organizationID)
	if err != nil {
		return nil, err
	}
	meta, err := c.do(ctx, requestSpec{
		method:        http.MethodGet,
		path:          "/v1/organizations/" + orgID + "/audit-logs",
		query:         buildAuditLogListQuery(opts),
		authenticated: true,
	})
	if err != nil {
		return nil, err
	}
	var out AuditLogList
	if err := decodeJSON(meta.body, &out); err != nil {
		return nil, err
	}
	return &out, nil
}

// AuditLogsIter iterates newest-first through all audit log pages matching opts.
func (c *Client) AuditLogsIter(ctx context.Context, organizationID string, opts *ListAuditLogsOptions) iter.Seq2[AuditLog, error] {
	return func(yield func(AuditLog, error) bool) {
		var pageOpts ListAuditLogsOptions
		if opts != nil {
			pageOpts = *opts
		}
		for {
			page, err := c.ListAuditLogs(ctx, organizationID, &pageOpts)
			if err != nil {
				yield(AuditLog{}, err)
				return
			}
			for _, item := range page.AuditLogs {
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

func buildAuditLogListQuery(opts *ListAuditLogsOptions) url.Values {
	query := url.Values{}
	if opts == nil {
		return query
	}
	if opts.Action != "" {
		query.Set("action", opts.Action)
	}
	if opts.ActorType != "" {
		query.Set("actor_type", opts.ActorType)
	}
	if opts.ActorID != "" {
		query.Set("actor_id", opts.ActorID)
	}
	if opts.TargetType != "" {
		query.Set("target_type", opts.TargetType)
	}
	if opts.TargetID != "" {
		query.Set("target_id", opts.TargetID)
	}
	if opts.OccurredFrom != nil {
		query.Set("occurred_from", opts.OccurredFrom.UTC().Format(time.RFC3339Nano))
	}
	if opts.OccurredTo != nil {
		query.Set("occurred_to", opts.OccurredTo.UTC().Format(time.RFC3339Nano))
	}
	if opts.Cursor != "" {
		query.Set("cursor", opts.Cursor)
	}
	if opts.PageSize > 0 {
		query.Set("page_size", strconv.Itoa(opts.PageSize))
	}
	return query
}
