package retention

import (
	"context"
	"errors"
	"fmt"
	"time"

	"github.com/jackc/pgx/v5/pgxpool"
)

// BatchResult records row counts removed/scrubbed in a single bounded pass.
type BatchResult struct {
	RetryRequestsDeleted int
	OutboxDeleted        int
	AttemptsDeleted      int
	DeliveriesDeleted    int
	EventsDeleted        int
	EndpointsScrubbed    int
	SessionsDeleted      int
	InvitationsDeleted   int
}

// Store executes bounded, transaction-isolated retention purge statements.
type Store struct {
	pool *pgxpool.Pool
}

// NewStore builds a PostgreSQL retention store.
func NewStore(pool *pgxpool.Pool) (*Store, error) {
	if pool == nil {
		return nil, errors.New("retention: database pool is required")
	}
	return &Store{pool: pool}, nil
}

const purgeRetryRequestsSQL = `
DELETE FROM delivery_retry_requests
 WHERE id IN (
     SELECT id
       FROM delivery_retry_requests
      WHERE expires_at <= $1::timestamptz
        AND created_at <= $2::timestamptz
      ORDER BY expires_at, id
      LIMIT $3
      FOR UPDATE SKIP LOCKED
 )`

const purgePublishedOutboxSQL = `
DELETE FROM outbox_messages
 WHERE id IN (
     SELECT id
       FROM outbox_messages
      WHERE status = 'published'
        AND created_at <= $1::timestamptz
      ORDER BY created_at, id
      LIMIT $2
      FOR UPDATE SKIP LOCKED
 )`

const purgeLeafDeliveryAttemptsSQL = `
DELETE FROM delivery_attempts
 WHERE id IN (
     SELECT a.id
       FROM delivery_attempts a
       JOIN deliveries d
         ON d.organization_id = a.organization_id
        AND d.id = a.delivery_id
      WHERE d.state IN ('succeeded', 'failed', 'expired')
        AND d.completed_at <= $1::timestamptz
        AND d.created_at <= $1::timestamptz
        AND NOT EXISTS (
            SELECT 1
              FROM deliveries child
             WHERE child.organization_id = d.organization_id
               AND child.parent_delivery_id = d.id
        )
      ORDER BY a.started_at, a.id
      LIMIT $2
      FOR UPDATE OF a SKIP LOCKED
 )`

const purgeLeafDeliveriesSQL = `
DELETE FROM deliveries
 WHERE id IN (
     SELECT d.id
       FROM deliveries d
      WHERE d.state IN ('succeeded', 'failed', 'expired')
        AND d.completed_at <= $1::timestamptz
        AND d.created_at <= $1::timestamptz
        AND NOT EXISTS (
            SELECT 1
              FROM deliveries child
             WHERE child.organization_id = d.organization_id
               AND child.parent_delivery_id = d.id
        )
        AND NOT EXISTS (
            SELECT 1
              FROM delivery_attempts a
             WHERE a.organization_id = d.organization_id
               AND a.delivery_id = d.id
        )
        AND NOT EXISTS (
            SELECT 1
              FROM delivery_retry_requests r
             WHERE r.organization_id = d.organization_id
               AND (r.source_delivery_id = d.id OR r.new_delivery_id = d.id)
               AND r.expires_at > $2::timestamptz
        )
      ORDER BY d.completed_at, d.id
      LIMIT $3
      FOR UPDATE OF d SKIP LOCKED
 )`

const purgeEventsSQL = `
DELETE FROM events
 WHERE id IN (
     SELECT e.id
       FROM events e
      WHERE e.received_at <= $1::timestamptz
        AND e.expires_at <= $2::timestamptz
        AND NOT EXISTS (
            SELECT 1
              FROM deliveries d
             WHERE d.organization_id = e.organization_id
               AND d.event_id = e.id
        )
        AND NOT EXISTS (
            SELECT 1
              FROM idempotency_records ir
             WHERE ir.organization_id = e.organization_id
               AND ir.event_id = e.id
               AND ir.expires_at > $2::timestamptz
        )
      ORDER BY e.received_at, e.id
      LIMIT $3
      FOR UPDATE OF e SKIP LOCKED
 )`

const scrubSoftDeletedEndpointSecretsSQL = `
UPDATE endpoints
   SET secret_encrypted = '',
       updated_at = clock_timestamp()
 WHERE deleted_at IS NOT NULL
   AND deleted_at <= $1::timestamptz
   AND secret_encrypted <> ''
   AND id IN (
       SELECT e.id
         FROM endpoints e
        WHERE e.deleted_at IS NOT NULL
          AND e.deleted_at <= $1::timestamptz
          AND e.secret_encrypted <> ''
          AND NOT EXISTS (
              SELECT 1
                FROM deliveries d
               WHERE d.organization_id = e.organization_id
                 AND d.endpoint_id = e.id
                 AND (d.state IN ('pending', 'retrying') OR d.dispatch_lease_token IS NOT NULL)
          )
          AND NOT EXISTS (
              SELECT 1
                FROM outbox_messages o
                JOIN deliveries d
                  ON d.organization_id = o.organization_id
                 AND d.id = o.delivery_id
               WHERE d.organization_id = e.organization_id
                 AND d.endpoint_id = e.id
                 AND o.status IN ('pending', 'publishing')
          )
        ORDER BY e.deleted_at, e.id
        LIMIT $2
        FOR UPDATE OF e SKIP LOCKED
   )`

func (s *Store) execBatch(ctx context.Context, op, query string, args ...any) (int, error) {
	tx, err := s.pool.Begin(ctx)
	if err != nil {
		return 0, fmt.Errorf("retention %s begin: %w", op, err)
	}
	defer func() { _ = tx.Rollback(ctx) }()

	tag, err := tx.Exec(ctx, query, args...)
	if err != nil {
		return 0, fmt.Errorf("retention %s exec: %w", op, err)
	}
	if err := tx.Commit(ctx); err != nil {
		return 0, fmt.Errorf("retention %s commit: %w", op, err)
	}
	return int(tag.RowsAffected()), nil
}

// PurgeRetryRequestsBatch deletes at most limit expired retry-request records.
func (s *Store) PurgeRetryRequestsBatch(ctx context.Context, now time.Time, retention time.Duration, limit int) (int, error) {
	if limit <= 0 {
		return 0, errors.New("retention: batch limit must be positive")
	}
	return s.execBatch(ctx, "retry_requests", purgeRetryRequestsSQL, now.UTC(), now.UTC().Add(-retention), limit)
}

// PurgePublishedOutboxBatch deletes at most limit published outbox rows older
// than cutoff using idx_outbox_published_created.
func (s *Store) PurgePublishedOutboxBatch(ctx context.Context, cutoff time.Time, limit int) (int, error) {
	if limit <= 0 {
		return 0, errors.New("retention: batch limit must be positive")
	}
	return s.execBatch(ctx, "outbox_messages", purgePublishedOutboxSQL, cutoff.UTC(), limit)
}

// PurgeLeafDeliveryAttemptsBatch deletes at most limit attempt rows belonging
// to terminal leaf deliveries past cutoff.
func (s *Store) PurgeLeafDeliveryAttemptsBatch(ctx context.Context, cutoff time.Time, limit int) (int, error) {
	if limit <= 0 {
		return 0, errors.New("retention: batch limit must be positive")
	}
	return s.execBatch(ctx, "delivery_attempts", purgeLeafDeliveryAttemptsSQL, cutoff.UTC(), limit)
}

// PurgeLeafDeliveriesBatch deletes at most limit terminal leaf deliveries past
// cutoff whose attempts have been purged and which have no child retries.
func (s *Store) PurgeLeafDeliveriesBatch(ctx context.Context, now time.Time, cutoff time.Time, limit int) (int, error) {
	if limit <= 0 {
		return 0, errors.New("retention: batch limit must be positive")
	}
	return s.execBatch(ctx, "deliveries", purgeLeafDeliveriesSQL, cutoff.UTC(), now.UTC(), limit)
}

// PurgeEventsBatch deletes at most limit expired events past cutoff that have
// zero remaining deliveries and zero unexpired idempotency records.
func (s *Store) PurgeEventsBatch(ctx context.Context, now time.Time, cutoff time.Time, limit int) (int, error) {
	if limit <= 0 {
		return 0, errors.New("retention: batch limit must be positive")
	}
	return s.execBatch(ctx, "events", purgeEventsSQL, cutoff.UTC(), now.UTC(), limit)
}

// ScrubSoftDeletedEndpointSecretsBatch scrubs secret_encrypted on at most limit
// soft-deleted endpoints whose grace period has elapsed and which have zero
// live deliveries. A non-positive grace duration disables scrubbing safely.
func (s *Store) ScrubSoftDeletedEndpointSecretsBatch(ctx context.Context, now time.Time, grace time.Duration, limit int) (int, error) {
	if grace <= 0 {
		return 0, nil
	}
	if limit <= 0 {
		return 0, errors.New("retention: batch limit must be positive")
	}
	return s.execBatch(ctx, "endpoint_secret_scrub", scrubSoftDeletedEndpointSecretsSQL, now.UTC().Add(-grace), limit)
}

const purgeExpiredSessionsSQL = `
DELETE FROM user_sessions
 WHERE id IN (
     SELECT id
       FROM user_sessions
      WHERE (revoked_at IS NOT NULL AND revoked_at <= $1::timestamptz)
         OR absolute_expires_at <= $1::timestamptz
         OR idle_expires_at <= $1::timestamptz
      ORDER BY absolute_expires_at, id
      LIMIT $2
      FOR UPDATE SKIP LOCKED
 )`

const purgeExpiredInvitationsSQL = `
DELETE FROM organization_invitations
 WHERE id IN (
     SELECT id
       FROM organization_invitations
      WHERE (revoked_at IS NOT NULL AND revoked_at <= $1::timestamptz)
         OR (accepted_at IS NOT NULL AND accepted_at <= $1::timestamptz)
         OR expires_at <= $1::timestamptz
      ORDER BY expires_at, id
      LIMIT $2
      FOR UPDATE SKIP LOCKED
 )`

// PurgeExpiredSessionsBatch deletes at most limit expired or revoked human
// session rows older than now - grace.
func (s *Store) PurgeExpiredSessionsBatch(ctx context.Context, now time.Time, grace time.Duration, limit int) (int, error) {
	if limit <= 0 {
		return 0, errors.New("retention: batch limit must be positive")
	}
	return s.execBatch(ctx, "user_sessions", purgeExpiredSessionsSQL, now.UTC().Add(-grace), limit)
}

// PurgeExpiredInvitationsBatch deletes at most limit expired, revoked, or
// accepted organization invitations older than now - grace.
func (s *Store) PurgeExpiredInvitationsBatch(ctx context.Context, now time.Time, grace time.Duration, limit int) (int, error) {
	if limit <= 0 {
		return 0, errors.New("retention: batch limit must be positive")
	}
	return s.execBatch(ctx, "organization_invitations", purgeExpiredInvitationsSQL, now.UTC().Add(-grace), limit)
}
