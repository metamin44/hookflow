package delivery

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
)

// Accepted is the immutable snapshot written for one matched destination at
// ingestion. URL, headers and ciphertext are copied from the endpoint row; the
// secret is never decrypted, re-encrypted or rewrapped here.
type Accepted struct {
	ID              string
	OrganizationID  string
	EventID         string
	EndpointID      string
	SubscriptionID  string
	URL             string
	Headers         string
	SecretEncrypted string
	NextAttemptAt   time.Time
}

func (a Accepted) validate() error {
	for _, identifier := range []struct {
		name  string
		value string
	}{
		{name: "id", value: a.ID},
		{name: "organization id", value: a.OrganizationID},
		{name: "event id", value: a.EventID},
		{name: "endpoint id", value: a.EndpointID},
		{name: "subscription id", value: a.SubscriptionID},
	} {
		if !validUUID(identifier.value) {
			return errors.New("accepted delivery " + identifier.name + " is not a UUID")
		}
	}
	if strings.TrimSpace(a.URL) == "" {
		return errors.New("accepted delivery url is required")
	}
	if !json.Valid([]byte(a.Headers)) || !strings.HasPrefix(strings.TrimSpace(a.Headers), "{") {
		return errors.New("accepted delivery headers are not a JSON object")
	}
	if a.NextAttemptAt.IsZero() {
		return errors.New("accepted delivery next attempt time is required")
	}
	return nil
}

// insertAcceptedSQL writes the initial pending generation. The unique
// (event_id, endpoint_id, generation) constraint plus DO NOTHING makes an
// unexpected duplicate visible as a missing row, which the caller treats as
// partial fan-out and rolls back. Retry generations are written separately.
const insertAcceptedSQL = `
INSERT INTO deliveries
    (id, organization_id, event_id, endpoint_id, endpoint_subscription_id,
     url, http_headers, secret_encrypted, state, dispatch_seq, next_attempt_at,
     generation, created_at, updated_at)
VALUES ($1::uuid, $2::uuid, $3::uuid, $4::uuid, $5::uuid,
        $6, $7::jsonb, $8, 'pending', 1, $9::timestamptz, 1, now(), now())
ON CONFLICT (event_id, endpoint_id, generation) DO NOTHING`

// AppendAccepted queues one pending Delivery snapshot with dispatch sequence 1.
// No attempt row, attempt counter or lease is written at ingestion.
func AppendAccepted(batch *pgx.Batch, accepted Accepted) error {
	if err := accepted.validate(); err != nil {
		return err
	}
	batch.Queue(insertAcceptedSQL,
		accepted.ID, accepted.OrganizationID, accepted.EventID, accepted.EndpointID,
		accepted.SubscriptionID, accepted.URL, accepted.Headers, accepted.SecretEncrypted,
		accepted.NextAttemptAt,
	)
	return nil
}

// TargetedQuerier executes statements and single-row queries inside a
// transaction or pool.
type TargetedQuerier interface {
	Exec(ctx context.Context, sql string, args ...any) (pgconn.CommandTag, error)
	QueryRow(ctx context.Context, sql string, args ...any) pgx.Row
}

// InsertTargeted writes one generation-1 Delivery targeting an explicit endpoint
// without requiring a subscription row (SubscriptionID may be empty -> NULL).
func InsertTargeted(ctx context.Context, q TargetedQuerier, accepted Accepted) error {
	for _, identifier := range []struct {
		name  string
		value string
	}{
		{name: "id", value: accepted.ID},
		{name: "organization id", value: accepted.OrganizationID},
		{name: "event id", value: accepted.EventID},
		{name: "endpoint id", value: accepted.EndpointID},
	} {
		if !validUUID(identifier.value) {
			return errors.New("targeted delivery " + identifier.name + " is not a UUID")
		}
	}
	var sub any
	if accepted.SubscriptionID != "" {
		if !validUUID(accepted.SubscriptionID) {
			return errors.New("targeted delivery subscription id is not a UUID")
		}
		sub = accepted.SubscriptionID
	}
	if strings.TrimSpace(accepted.URL) == "" {
		return errors.New("targeted delivery url is required")
	}
	if !json.Valid([]byte(accepted.Headers)) || !strings.HasPrefix(strings.TrimSpace(accepted.Headers), "{") {
		return errors.New("targeted delivery headers are not a JSON object")
	}
	if accepted.NextAttemptAt.IsZero() {
		return errors.New("targeted delivery next attempt time is required")
	}
	tag, err := q.Exec(ctx, insertAcceptedSQL,
		accepted.ID, accepted.OrganizationID, accepted.EventID, accepted.EndpointID,
		sub, accepted.URL, accepted.Headers, accepted.SecretEncrypted,
		accepted.NextAttemptAt,
	)
	if err != nil {
		return fmt.Errorf("insert targeted delivery: %w", err)
	}
	if tag.RowsAffected() != 1 {
		return fmt.Errorf("targeted delivery inserted %d rows, want 1", tag.RowsAffected())
	}
	return nil
}

// TargetedDeliveryView is the minimal identity/status projection returned when
// replaying an idempotent endpoint-test request.
type TargetedDeliveryView struct {
	ID        string
	State     string
	CreatedAt time.Time
}

const readTargetedDeliverySQL = `
SELECT id::text, state, created_at
  FROM deliveries
 WHERE organization_id = $1::uuid
   AND event_id = $2::uuid
   AND endpoint_id = $3::uuid
   AND generation = 1`

// ReadTargetedDelivery loads the generation-1 delivery associated with a
// synthetic endpoint-test event during idempotent replay.
func ReadTargetedDelivery(ctx context.Context, q TargetedQuerier, organizationID, eventID, endpointID string) (TargetedDeliveryView, error) {
	var view TargetedDeliveryView
	err := q.QueryRow(ctx, readTargetedDeliverySQL, organizationID, eventID, endpointID).Scan(
		&view.ID, &view.State, &view.CreatedAt,
	)
	if err != nil {
		return TargetedDeliveryView{}, fmt.Errorf("read targeted delivery: %w", err)
	}
	return view, nil
}
