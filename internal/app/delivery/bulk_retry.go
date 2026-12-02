package delivery

import (
	"context"
	"errors"
	"fmt"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
)

// BulkRetryQuerier is satisfied by pgx.Tx and pgxpool.Pool.
type BulkRetryQuerier interface {
	QueryRow(ctx context.Context, sql string, args ...any) pgx.Row
	Query(ctx context.Context, sql string, args ...any) (pgx.Rows, error)
}

// BulkRetryRequest is one caller-facing idempotency claim and stored outcome
// snapshot for POST /v1/deliveries/retry.
type BulkRetryRequest struct {
	ID             string
	OrganizationID string
	IdempotencyKey string
	RequestHash    []byte
	ResponseStatus int
	ResponseBody   []byte
	CreatedAt      time.Time
	ExpiresAt      time.Time
}

const findBulkRetryRequestSQL = `
SELECT id::text, organization_id::text, idempotency_key, request_hash,
       response_status, response_body::text, created_at, expires_at
  FROM delivery_bulk_retry_requests
 WHERE organization_id = $1::uuid AND idempotency_key = $2
 FOR UPDATE`

// FindBulkRetryRequest locks one key-scoped bulk retry claim under the
// caller's organization transaction.
func FindBulkRetryRequest(ctx context.Context, q BulkRetryQuerier, organizationID, key string) (BulkRetryRequest, error) {
	var request BulkRetryRequest
	var bodyText string
	err := q.QueryRow(ctx, findBulkRetryRequestSQL, organizationID, key).Scan(
		&request.ID, &request.OrganizationID, &request.IdempotencyKey, &request.RequestHash,
		&request.ResponseStatus, &bodyText, &request.CreatedAt, &request.ExpiresAt,
	)
	if errors.Is(err, pgx.ErrNoRows) {
		return BulkRetryRequest{}, ErrRetryRequestNotFound
	}
	if err != nil {
		return BulkRetryRequest{}, fmt.Errorf("find bulk delivery retry request: %w", err)
	}
	request.ResponseBody = []byte(bodyText)
	return request, nil
}

const insertBulkRetryRequestSQL = `
INSERT INTO delivery_bulk_retry_requests
    (id, organization_id, idempotency_key, request_hash,
     response_status, response_body, created_at, expires_at)
VALUES ($1::uuid, $2::uuid, $3, $4, $5, $6::jsonb, $7::timestamptz, $8::timestamptz)
RETURNING id::text`

// InsertBulkRetryRequest persists the bulk retry idempotency claim and response snapshot.
func InsertBulkRetryRequest(ctx context.Context, q BulkRetryQuerier, request BulkRetryRequest) error {
	var inserted string
	err := q.QueryRow(ctx, insertBulkRetryRequestSQL,
		request.ID, request.OrganizationID, request.IdempotencyKey, request.RequestHash,
		request.ResponseStatus, string(request.ResponseBody), request.CreatedAt, request.ExpiresAt,
	).Scan(&inserted)
	var pgErr *pgconn.PgError
	if errors.As(err, &pgErr) && pgErr.Code == "23505" &&
		pgErr.ConstraintName == "uq_bulk_retry_org_key" {
		return ErrRetryRequestConflict
	}
	if err != nil {
		return fmt.Errorf("insert bulk delivery retry request: %w", err)
	}
	if inserted != request.ID {
		return errors.New("insert bulk delivery retry request returned an unexpected id")
	}
	return nil
}

const deleteBulkRetryRequestSQL = `
DELETE FROM delivery_bulk_retry_requests
 WHERE organization_id = $1::uuid AND id = $2::uuid
RETURNING id::text`

// DeleteBulkRetryRequest discards an expired bulk retry claim before reusing the key.
func DeleteBulkRetryRequest(ctx context.Context, q BulkRetryQuerier, organizationID, requestID string) error {
	var deleted string
	err := q.QueryRow(ctx, deleteBulkRetryRequestSQL, organizationID, requestID).Scan(&deleted)
	if errors.Is(err, pgx.ErrNoRows) {
		return ErrRetryRequestNotFound
	}
	if err != nil {
		return fmt.Errorf("delete bulk delivery retry request: %w", err)
	}
	return nil
}

const readRetrySourceIdentitiesSQL = `
SELECT d.id::text, d.event_id::text, d.endpoint_id::text
  FROM deliveries d
 WHERE d.organization_id = $1::uuid
   AND d.id = ANY($2::uuid[])`

// ReadRetrySourceIdentities locates the requested source deliveries owned by
// organizationID without acquiring delivery locks so the caller can lock
// endpoints and deliveries in canonical ascending ID order.
func ReadRetrySourceIdentities(ctx context.Context, q BulkRetryQuerier, organizationID string, deliveryIDs []string) (map[string]RetrySourceIdentity, error) {
	result := make(map[string]RetrySourceIdentity, len(deliveryIDs))
	if len(deliveryIDs) == 0 {
		return result, nil
	}
	rows, err := q.Query(ctx, readRetrySourceIdentitiesSQL, organizationID, deliveryIDs)
	if err != nil {
		return nil, fmt.Errorf("read bulk retry source identities: %w", err)
	}
	defer rows.Close()
	for rows.Next() {
		var item RetrySourceIdentity
		if err := rows.Scan(&item.DeliveryID, &item.EventID, &item.EndpointID); err != nil {
			return nil, fmt.Errorf("scan bulk retry source identity: %w", err)
		}
		result[item.DeliveryID] = item
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("read bulk retry source identities: %w", err)
	}
	return result, nil
}
