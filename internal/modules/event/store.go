package event

import (
	"context"
	"errors"
	"fmt"
	"time"

	"github.com/jackc/pgx/v5"
)

// ErrNotFound reports a missing Event row.
var ErrNotFound = errors.New("event not found")

// Querier is satisfied by pgx.Tx and pgxpool.Pool.
type Querier interface {
	QueryRow(ctx context.Context, sql string, args ...any) pgx.Row
	Query(ctx context.Context, sql string, args ...any) (pgx.Rows, error)
}

// insertEventSQL freezes received_at and the 90-day expiry from database time.
// The 202 body reads received_at from RETURNING, so a replay can reproduce the
// original bytes without consulting the clock.
const insertEventSQL = `
INSERT INTO events
    (id, organization_id, type, payload, destination_count, api_key_id, source_ip, received_at, expires_at)
VALUES ($1::uuid, $2::uuid, $3, $4::jsonb, $5, $6::uuid, $7::inet, now(), now() + interval '90 days')
RETURNING received_at`

// AppendInsert queues the Event row inside the acceptance batch. The caller
// reads received_at from the batch result.
func AppendInsert(batch *pgx.Batch, record Record) {
	batch.Queue(insertEventSQL,
		record.ID, record.OrganizationID, record.Type, record.Payload, record.DestinationCount,
		record.APIKeyID, record.SourceIP,
	)
}

// insertEventWithExpirySQL writes an Event with explicit database-sampled
// timestamps (used for synthetic endpoint-test events with a 24-hour TTL).
const insertEventWithExpirySQL = `
INSERT INTO events
    (id, organization_id, type, payload, destination_count, api_key_id, source_ip, received_at, expires_at)
VALUES ($1::uuid, $2::uuid, $3, $4::jsonb, $5, $6::uuid, $7::inet, $8::timestamptz, $9::timestamptz)
RETURNING received_at`

// InsertWithExpiry inserts one Event row immediately with explicit received and
// expiry timestamps derived from PostgreSQL clock_timestamp().
func InsertWithExpiry(ctx context.Context, q Querier, record Record, ttl time.Duration) (time.Time, error) {
	if ttl <= 0 {
		return time.Time{}, errors.New("event expiry ttl must be positive")
	}
	var now time.Time
	if err := q.QueryRow(ctx, `SELECT clock_timestamp()`).Scan(&now); err != nil {
		return time.Time{}, fmt.Errorf("sample event timestamp: %w", err)
	}
	var receivedAt time.Time
	if err := q.QueryRow(ctx, insertEventWithExpirySQL,
		record.ID, record.OrganizationID, record.Type, record.Payload, record.DestinationCount,
		record.APIKeyID, record.SourceIP, now, now.Add(ttl),
	).Scan(&receivedAt); err != nil {
		return time.Time{}, fmt.Errorf("insert event: %w", err)
	}
	return receivedAt, nil
}

const loadEventSQL = `
SELECT id::text, organization_id::text, type, destination_count, received_at
  FROM events
 WHERE organization_id = $1::uuid
   AND id = $2::uuid`

// Load reads the frozen replay columns of an accepted Event.
func Load(ctx context.Context, q Querier, organizationID, eventID string) (Record, error) {
	var record Record
	err := q.QueryRow(ctx, loadEventSQL, organizationID, eventID).Scan(
		&record.ID, &record.OrganizationID, &record.Type, &record.DestinationCount, &record.ReceivedAt,
	)
	if errors.Is(err, pgx.ErrNoRows) {
		return Record{}, ErrNotFound
	}
	if err != nil {
		return Record{}, fmt.Errorf("load event: %w", err)
	}
	return record, nil
}
