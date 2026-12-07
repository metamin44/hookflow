package audit

import (
	"context"
	"encoding/json"
	"fmt"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"
)

// MaxActionLength is the approved byte/character limit for audit_logs.action.
const MaxActionLength = 120

// IsActorType reports whether value is an approved audit_logs.actor_type.
func IsActorType(value string) bool {
	switch value {
	case ActorUser, ActorAPIKey, ActorSystem, ActorService:
		return true
	default:
		return false
	}
}

// IsTargetType reports whether value is an approved target type.
func IsTargetType(value string) bool {
	switch value {
	case TargetEndpoint, TargetSubscription, TargetOrganizationSubscription,
		TargetAPIKey, TargetDelivery,
		TargetUser, TargetOrganizationMember, TargetSession, TargetInvitation:
		return true
	default:
		return false
	}
}

// ValidAction reports whether value is a non-empty bounded audit action name.
func ValidAction(value string) bool {
	if len(value) == 0 || len(value) > MaxActionLength {
		return false
	}
	for i := 0; i < len(value); i++ {
		b := value[i]
		if (b >= 'a' && b <= 'z') || (b >= '0' && b <= '9') || b == '_' || b == '.' || b == '-' {
			continue
		}
		return false
	}
	return true
}

// Entry is the organization-scoped public projection of one audit_logs row.
// It intentionally omits organization_id and exposes IP as a host address.
type Entry struct {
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

// Filter scopes a read-only audit log page query.
type Filter struct {
	Action       string
	ActorType    string
	ActorID      string
	TargetType   string
	TargetID     string
	OccurredFrom *time.Time
	OccurredTo   *time.Time
}

// ReadQuerier executes read-only audit log queries. It is satisfied by
// *pgxpool.Pool without opening transactions.
type ReadQuerier interface {
	Query(ctx context.Context, sql string, args ...any) (pgx.Rows, error)
}

const listSelectSQL = `SELECT a.id::text, a.actor_type, a.actor_id::text, a.action,
	a.target_type, a.target_id::text, host(a.ip), a.user_agent, a.metadata, a.occurred_at
	FROM audit_logs a
	WHERE a.organization_id = $1::uuid`

func buildListQuery(organizationID string, filter Filter, afterTime *time.Time, afterID string, limit int) (string, []any) {
	var b strings.Builder
	b.Grow(len(listSelectSQL) + 256)
	b.WriteString(listSelectSQL)
	args := make([]any, 1, 10)
	args[0] = organizationID

	appendClause := func(prefix, suffix string, value any) {
		args = append(args, value)
		b.WriteString(prefix)
		b.WriteString(strconv.Itoa(len(args)))
		b.WriteString(suffix)
	}

	if filter.Action != "" {
		appendClause(" AND a.action = $", "::text", filter.Action)
	}
	if filter.ActorType != "" {
		appendClause(" AND a.actor_type = $", "::text", filter.ActorType)
	}
	if filter.ActorID != "" {
		appendClause(" AND a.actor_id = $", "::uuid", filter.ActorID)
	}
	if filter.TargetType != "" {
		appendClause(" AND a.target_type = $", "::text", filter.TargetType)
	}
	if filter.TargetID != "" {
		appendClause(" AND a.target_id = $", "::uuid", filter.TargetID)
	}
	if filter.OccurredFrom != nil {
		appendClause(" AND a.occurred_at >= $", "::timestamptz", filter.OccurredFrom.UTC())
	}
	if filter.OccurredTo != nil {
		appendClause(" AND a.occurred_at < $", "::timestamptz", filter.OccurredTo.UTC())
	}
	if afterTime != nil && afterID != "" {
		args = append(args, afterTime.UTC(), afterID)
		b.WriteString(" AND (a.occurred_at, a.id) < ($")
		b.WriteString(strconv.Itoa(len(args) - 1))
		b.WriteString("::timestamptz, $")
		b.WriteString(strconv.Itoa(len(args)))
		b.WriteString("::uuid)")
	}

	args = append(args, limit+1)
	b.WriteString(" ORDER BY a.occurred_at DESC, a.id DESC LIMIT $")
	b.WriteString(strconv.Itoa(len(args)))
	return b.String(), args
}

// ListPage returns one (occurred_at DESC, id DESC)-ordered page of audit log
// entries belonging to organizationID and whether more rows remain.
func ListPage(ctx context.Context, q ReadQuerier, organizationID string, filter Filter, afterTime *time.Time, afterID string, limit int) ([]Entry, bool, error) {
	query, args := buildListQuery(organizationID, filter, afterTime, afterID, limit)
	rows, err := q.Query(ctx, query, args...)
	if err != nil {
		return nil, false, fmt.Errorf("list audit logs: %w", err)
	}
	defer rows.Close()

	entries := make([]Entry, 0, limit+1)
	for rows.Next() {
		var (
			entry       Entry
			rawMetadata []byte
		)
		if err := rows.Scan(
			&entry.ID,
			&entry.ActorType,
			&entry.ActorID,
			&entry.Action,
			&entry.TargetType,
			&entry.TargetID,
			&entry.IP,
			&entry.UserAgent,
			&rawMetadata,
			&entry.OccurredAt,
		); err != nil {
			return nil, false, fmt.Errorf("scan audit log: %w", err)
		}
		entry.OccurredAt = entry.OccurredAt.UTC()
		if len(rawMetadata) == 0 {
			entry.Metadata = json.RawMessage(`{}`)
		} else {
			entry.Metadata = json.RawMessage(slices.Clone(rawMetadata))
		}
		entries = append(entries, entry)
	}
	if err := rows.Err(); err != nil {
		return nil, false, fmt.Errorf("iterate audit logs: %w", err)
	}
	if len(entries) > limit {
		return entries[:limit], true, nil
	}
	return entries, false, nil
}
