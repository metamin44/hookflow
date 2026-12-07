package management

import (
	"context"
	"net/http"
	"net/url"
	"time"

	"github.com/metamin44/hookflow/internal/modules/audit"
	"github.com/metamin44/hookflow/internal/modules/history"
)

const auditLogsPath = organizationsPath + "/audit-logs"

var auditLogFilterKeys = map[string]bool{
	"action":        true,
	"actor_type":    true,
	"actor_id":      true,
	"target_type":   true,
	"target_id":     true,
	"occurred_from": true,
	"occurred_to":   true,
	"cursor":        true,
	"page_size":     true,
}

// AuditLogListQuery is the validated organization audit-log query.
type AuditLogListQuery struct {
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

// AuditLogListResult is one audit-log page and its continuation cursor.
type AuditLogListResult struct {
	AuditLogs  []audit.Entry
	NextCursor string
}

type auditLogsListResponse struct {
	AuditLogs  []audit.Entry `json:"audit_logs"`
	NextCursor string        `json:"next_cursor,omitempty"`
}

func decodeAuditLogListQuery(values url.Values) (AuditLogListQuery, *HTTPError) {
	var query AuditLogListQuery
	if appErr := validateQueryKeys(values, auditLogFilterKeys); appErr != nil {
		return query, appErr
	}
	if values.Has("action") {
		query.Action = values.Get("action")
		if !audit.ValidAction(query.Action) {
			return query, fieldRejection("action", "invalid_action",
				"action must be 1 to 120 characters from a-z, 0-9, '_', '.' and '-'")
		}
	}
	if values.Has("actor_type") {
		query.ActorType = values.Get("actor_type")
		if !audit.IsActorType(query.ActorType) {
			return query, fieldRejection("actor_type", "invalid_actor_type",
				"actor_type must be one of user, api_key, system, service")
		}
	}
	var appErr *HTTPError
	if query.ActorID, appErr = decodeUUIDFilter(values, "actor_id"); appErr != nil {
		return query, appErr
	}
	if values.Has("target_type") {
		query.TargetType = values.Get("target_type")
		if !audit.IsTargetType(query.TargetType) {
			return query, fieldRejection("target_type", "invalid_target_type",
				"target_type must be one of endpoint, endpoint_subscription, organization_subscription, api_key, delivery, user, organization_member, session, invitation")
		}
	}
	if query.TargetID, appErr = decodeUUIDFilter(values, "target_id"); appErr != nil {
		return query, appErr
	}
	if query.TargetID != "" && query.TargetType == "" {
		return query, fieldRejection("target_type", "missing_target_type",
			"target_type is required when target_id is specified")
	}
	if query.OccurredFrom, appErr = decodeTimeFilter(values, "occurred_from"); appErr != nil {
		return query, appErr
	}
	if query.OccurredTo, appErr = decodeTimeFilter(values, "occurred_to"); appErr != nil {
		return query, appErr
	}
	if appErr = validateWindow(query.OccurredFrom, query.OccurredTo, "occurred_from", "occurred_to"); appErr != nil {
		return query, appErr
	}
	if query.Cursor, appErr = decodeCursorFilter(values); appErr != nil {
		return query, appErr
	}
	query.PageSize, appErr = decodePageSize(values)
	if appErr != nil {
		return query, appErr
	}
	return query, nil
}

func auditFilterFingerprint(filter audit.Filter) string {
	return history.Fingerprint(
		history.CursorAuditLogs,
		filter.Action,
		filter.ActorType,
		filter.ActorID,
		filter.TargetType,
		filter.TargetID,
		formatOptionalFilterTime(filter.OccurredFrom),
		formatOptionalFilterTime(filter.OccurredTo),
	)
}

func formatOptionalFilterTime(value *time.Time) string {
	if value == nil {
		return ""
	}
	return value.UTC().Format(time.RFC3339Nano)
}

// ListAuditLogs returns one newest-first audit-log page scoped to the organization.
func (s *Service) ListAuditLogs(ctx context.Context, organizationID string, query AuditLogListQuery, cursorKey []byte) (AuditLogListResult, error) {
	pageSize, appErr := pageSizeOf(query.PageSize)
	if appErr != nil {
		return AuditLogListResult{}, appErr
	}
	codec, appErr := cursorCodec(cursorKey)
	if appErr != nil {
		return AuditLogListResult{}, appErr
	}
	filter := audit.Filter{
		Action:       query.Action,
		ActorType:    query.ActorType,
		ActorID:      query.ActorID,
		TargetType:   query.TargetType,
		TargetID:     query.TargetID,
		OccurredFrom: query.OccurredFrom,
		OccurredTo:   query.OccurredTo,
	}
	fingerprint := auditFilterFingerprint(filter)
	after, appErr := decodePosition(codec, query.Cursor, history.CursorAuditLogs, organizationID, "", fingerprint)
	if appErr != nil {
		return AuditLogListResult{}, appErr
	}
	var (
		afterTime *time.Time
		afterID   string
	)
	if after != nil {
		afterTime = &after.Time
		afterID = after.ID
	}
	records, hasMore, err := audit.ListPage(ctx, s.pool, organizationID, filter, afterTime, afterID, pageSize)
	if err != nil {
		return AuditLogListResult{}, err
	}
	result := AuditLogListResult{AuditLogs: records}
	if hasMore {
		last := records[len(records)-1]
		nextCursor, err := codec.Encode(history.Cursor{
			Kind:           history.CursorAuditLogs,
			OrganizationID: organizationID,
			Filters:        fingerprint,
			Time:           last.OccurredAt.UTC(),
			ID:             last.ID,
		})
		if err != nil {
			return AuditLogListResult{}, internalError()
		}
		result.NextCursor = nextCursor
	}
	return result, nil
}

func (h *Handler) listAuditLogs(w http.ResponseWriter, r *http.Request) {
	identity, scopes, ok := h.authenticate(w, r)
	if !ok || !h.sameTenant(w, r, identity) {
		return
	}
	if !scopes.AllowsAuditRead() {
		h.writeError(w, r, insufficientScope())
		return
	}
	query, appErr := decodeAuditLogListQuery(r.URL.Query())
	if appErr != nil {
		h.writeError(w, r, appErr)
		return
	}
	result, err := h.service.ListAuditLogs(r.Context(), identity.OrganizationID, query, h.cursorKey(r))
	if err != nil {
		h.writeError(w, r, err)
		return
	}
	writeJSON(w, http.StatusOK, auditLogsListResponse(result))
}
