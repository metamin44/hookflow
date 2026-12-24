package management

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/json"
	"errors"
	"maps"
	"net/http"
	"slices"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/metamin44/hookflow/internal/app/delivery"
	"github.com/metamin44/hookflow/internal/app/outbox"
	"github.com/metamin44/hookflow/internal/modules/apikey"
	"github.com/metamin44/hookflow/internal/modules/audit"
	"github.com/metamin44/hookflow/internal/modules/endpoint"
	"github.com/metamin44/hookflow/internal/modules/organization"
	"github.com/metamin44/hookflow/internal/modules/subscription"
)

const (
	bulkRetryPath    = deliveriesPath + "/retry"
	orgBulkRetryPath = orgDeliveriesPath + "/retry"
	maxBulkRetryIDs  = 100
)

// BulkRetrySummary reports aggregate counts across one bulk retry call.
type BulkRetrySummary struct {
	Requested int `json:"requested"`
	Retried   int `json:"retried"`
	Failed    int `json:"failed"`
}

// BulkRetryItemResult reports the per-delivery outcome preserving request order.
type BulkRetryItemResult struct {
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

// BulkRetryResponse is the canonical response payload for POST /v1/deliveries/retry.
type BulkRetryResponse struct {
	Summary BulkRetrySummary      `json:"summary"`
	Results []BulkRetryItemResult `json:"results"`
}

// BulkRetryResult wraps the HTTP status code, payload, and replay indicator.
type BulkRetryResult struct {
	StatusCode int
	Response   BulkRetryResponse
	Replayed   bool
}

// BulkRetryDeliveries retries a bounded list of explicit delivery IDs inside a
// single transaction using deterministic lock order:
// organization -> sorted distinct endpoints -> sorted source deliveries.
func (s *Service) BulkRetryDeliveries(ctx context.Context, identity Identity, meta RequestMeta, deliveryIDs []string, key string) (BulkRetryResult, error) {
	if len(deliveryIDs) == 0 || len(deliveryIDs) > maxBulkRetryIDs {
		return BulkRetryResult{}, fieldRejection("delivery_ids", "invalid_delivery_ids",
			"delivery_ids must contain 1 to 100 unique canonical UUIDs")
	}
	seen := make(map[string]struct{}, len(deliveryIDs))
	for _, id := range deliveryIDs {
		if !canonicalUUID(id) {
			return BulkRetryResult{}, fieldRejection("delivery_ids", "invalid_delivery_ids",
				"delivery_ids must contain 1 to 100 unique canonical UUIDs")
		}
		if _, dup := seen[id]; dup {
			return BulkRetryResult{}, fieldRejection("delivery_ids", "duplicate_delivery_id",
				"delivery_ids must not contain duplicate delivery IDs")
		}
		seen[id] = struct{}{}
	}
	hash := bulkRetryRequestHash(deliveryIDs)

	var result BulkRetryResult
	txErr := s.inTx(ctx, func(tx pgx.Tx) error {
		status, err := organization.Lock(ctx, tx, identity.OrganizationID)
		if err != nil {
			if errors.Is(err, organization.ErrNotFound) {
				return notFound()
			}
			return err
		}
		if err := s.authorizeHumanScopeInTx(ctx, tx, identity, apikey.Set.AllowsDeliveriesRetry); err != nil {
			return err
		}
		if status == organization.StatusArchived {
			return forbidden("organization_archived", "archived organizations reject management writes")
		}
		if status == organization.StatusSuspended {
			return forbidden("organization_suspended", "suspended organizations cannot retry deliveries")
		}

		now, err := retryNow(ctx, tx)
		if err != nil {
			return err
		}
		replayed, found, err := bulkRetryReplay(ctx, tx, identity.OrganizationID, key, hash, now)
		if err != nil {
			return err
		}
		if found {
			result = replayed
			return nil
		}

		created, err := s.executeBulkRetry(ctx, tx, identity, meta, deliveryIDs, key, hash, now)
		if err != nil {
			return err
		}
		result = created
		return nil
	})
	if txErr != nil {
		return BulkRetryResult{}, txErr
	}
	return result, nil
}

func bulkRetryReplay(ctx context.Context, tx pgx.Tx, organizationID, key string, hash []byte, now time.Time) (BulkRetryResult, bool, error) {
	request, err := delivery.FindBulkRetryRequest(ctx, tx, organizationID, key)
	if errors.Is(err, delivery.ErrRetryRequestNotFound) {
		return BulkRetryResult{}, false, nil
	}
	if err != nil {
		return BulkRetryResult{}, false, err
	}
	if !request.ExpiresAt.After(now) {
		if err := delivery.DeleteBulkRetryRequest(ctx, tx, organizationID, request.ID); err != nil {
			return BulkRetryResult{}, false, err
		}
		return BulkRetryResult{}, false, nil
	}
	if !bytes.Equal(request.RequestHash, hash) {
		return BulkRetryResult{}, false, conflict("idempotency_key_conflict",
			"the Idempotency-Key was already used for a different bulk retry request")
	}
	var resp BulkRetryResponse
	if err := json.Unmarshal(request.ResponseBody, &resp); err != nil {
		return BulkRetryResult{}, false, internalError()
	}
	return BulkRetryResult{
		StatusCode: request.ResponseStatus,
		Response:   resp,
		Replayed:   true,
	}, true, nil
}

func (s *Service) executeBulkRetry(
	ctx context.Context,
	tx pgx.Tx,
	identity Identity,
	meta RequestMeta,
	deliveryIDs []string,
	key string,
	hash []byte,
	now time.Time,
) (BulkRetryResult, error) {
	lockedEndpoints, lockedSources, err := lockBulkRetryBatch(ctx, tx, identity.OrganizationID, deliveryIDs)
	if err != nil {
		return BulkRetryResult{}, err
	}

	results := make([]BulkRetryItemResult, 0, len(deliveryIDs))
	retriedCount := 0
	failedCount := 0

	for _, dID := range deliveryIDs {
		item, err := s.processBulkRetryItem(ctx, tx, identity.OrganizationID, dID, lockedEndpoints, lockedSources, now)
		if err != nil {
			return BulkRetryResult{}, err
		}
		if item.Status == "retried" {
			retriedCount++
		} else {
			failedCount++
		}
		results = append(results, item)
	}

	response := BulkRetryResponse{
		Summary: BulkRetrySummary{
			Requested: len(deliveryIDs),
			Retried:   retriedCount,
			Failed:    failedCount,
		},
		Results: results,
	}
	encoded, err := json.Marshal(response)
	if err != nil {
		return BulkRetryResult{}, internalError()
	}
	requestID, err := s.newID()
	if err != nil {
		return BulkRetryResult{}, internalError()
	}
	if err := delivery.InsertBulkRetryRequest(ctx, tx, delivery.BulkRetryRequest{
		ID:             requestID,
		OrganizationID: identity.OrganizationID,
		IdempotencyKey: key,
		RequestHash:    hash,
		ResponseStatus: http.StatusOK,
		ResponseBody:   encoded,
		CreatedAt:      now,
		ExpiresAt:      now.Add(retryRequestWindow),
	}); err != nil {
		if errors.Is(err, delivery.ErrRetryRequestConflict) {
			return BulkRetryResult{}, conflict("idempotency_key_conflict",
				"the Idempotency-Key was already used for a different bulk retry request")
		}
		return BulkRetryResult{}, err
	}

	if err := s.writeAudit(ctx, tx, identity, meta, "delivery.bulk_retried", audit.TargetDelivery, nil,
		map[string]any{
			"requested": len(deliveryIDs),
			"retried":   retriedCount,
			"failed":    failedCount,
		}); err != nil {
		return BulkRetryResult{}, err
	}

	return BulkRetryResult{
		StatusCode: http.StatusOK,
		Response:   response,
	}, nil
}

func lockBulkRetryBatch(ctx context.Context, tx pgx.Tx, organizationID string, deliveryIDs []string) (map[string]endpoint.Record, map[string]delivery.RetrySource, error) {
	identities, err := delivery.ReadRetrySourceIdentities(ctx, tx, organizationID, deliveryIDs)
	if err != nil {
		return nil, nil, err
	}
	endpointSet := make(map[string]struct{}, len(identities))
	foundDeliveryIDs := make([]string, 0, len(identities))
	for dID, item := range identities {
		endpointSet[item.EndpointID] = struct{}{}
		foundDeliveryIDs = append(foundDeliveryIDs, dID)
	}
	sortedEndpointIDs := slices.Sorted(maps.Keys(endpointSet))
	slices.Sort(foundDeliveryIDs)

	// Lock order invariant: endpoints ascending, then source deliveries ascending.
	lockedEndpoints := make(map[string]endpoint.Record, len(sortedEndpointIDs))
	for _, epID := range sortedEndpointIDs {
		ep, err := endpoint.Lock(ctx, tx, organizationID, epID)
		if errors.Is(err, endpoint.ErrNotFound) {
			continue
		}
		if err != nil {
			return nil, nil, err
		}
		lockedEndpoints[epID] = ep
	}
	lockedSources := make(map[string]delivery.RetrySource, len(foundDeliveryIDs))
	for _, dID := range foundDeliveryIDs {
		src, err := delivery.LockRetrySource(ctx, tx, organizationID, dID)
		if errors.Is(err, delivery.ErrRetrySourceNotFound) {
			continue
		}
		if err != nil {
			return nil, nil, err
		}
		lockedSources[dID] = src
	}
	return lockedEndpoints, lockedSources, nil
}

func (s *Service) processBulkRetryItem(
	ctx context.Context,
	tx pgx.Tx,
	organizationID, dID string,
	lockedEndpoints map[string]endpoint.Record,
	lockedSources map[string]delivery.RetrySource,
	now time.Time,
) (BulkRetryItemResult, error) {
	src, ok := lockedSources[dID]
	if !ok {
		return BulkRetryItemResult{DeliveryID: dID, Status: "failed", ErrorCode: "not_found"}, nil
	}
	ep, epOK := lockedEndpoints[src.EndpointID]
	if reason := bulkRetryIneligibility(ep, epOK, src, now); reason != "" {
		return BulkRetryItemResult{DeliveryID: dID, Status: "failed", ErrorCode: reason}, nil
	}
	headers, err := retryHeaders(ep)
	if err != nil {
		return BulkRetryItemResult{}, err
	}
	subscriptionID, err := subscription.ActiveMatchingID(ctx, tx, organizationID, src.EndpointID, src.EventType)
	if err != nil {
		return BulkRetryItemResult{}, err
	}
	generation, err := delivery.AllocateGeneration(ctx, tx, organizationID, src.EventID, src.EndpointID)
	if err != nil {
		return BulkRetryItemResult{}, err
	}
	snapshot, err := s.newRetrySnapshot(organizationID, src, ep, headers, subscriptionID, generation, now)
	if err != nil {
		return BulkRetryItemResult{}, err
	}
	if _, err := delivery.InsertRetry(ctx, tx, snapshot); err != nil {
		return BulkRetryItemResult{}, err
	}
	outboxID, err := s.newID()
	if err != nil {
		return BulkRetryItemResult{}, internalError()
	}
	if err := outbox.InsertAccepted(ctx, tx, outbox.Accepted{
		ID:             outboxID,
		OrganizationID: organizationID,
		DeliveryID:     snapshot.ID,
		AvailableAt:    now,
	}); err != nil {
		return BulkRetryItemResult{}, err
	}
	createdAt := now.UTC()
	return BulkRetryItemResult{
		DeliveryID:    dID,
		Status:        "retried",
		NewDeliveryID: snapshot.ID,
		EventID:       snapshot.EventID,
		EndpointID:    snapshot.EndpointID,
		Generation:    snapshot.Generation,
		State:         "pending",
		CreatedAt:     &createdAt,
	}, nil
}

func bulkRetryIneligibility(ep endpoint.Record, epOK bool, src delivery.RetrySource, now time.Time) string {
	if !epOK || ep.Deleted() || ep.Status != endpoint.StatusActive {
		return "endpoint_ineligible"
	}
	if src.State != "failed" {
		return "delivery_not_retryable"
	}
	if src.LeaseToken != "" && src.LeaseExpiresAt.Valid && src.LeaseExpiresAt.Time.After(now) {
		return "delivery_leased"
	}
	if !src.EventExpiresAt.After(now) {
		return "event_expired"
	}
	return ""
}

func bulkRetryRequestHash(deliveryIDs []string) []byte {
	sum := sha256.Sum256([]byte("hookflow.delivery.bulk_retry.v1:" + strings.Join(deliveryIDs, ",")))
	return sum[:]
}

func (h *Handler) bulkRetryDeliveries(w http.ResponseWriter, r *http.Request) {
	identity, scopes, ok := h.authenticateDelivery(w, r)
	if !ok {
		return
	}
	if !scopes.AllowsDeliveriesRetry() {
		h.writeError(w, r, insufficientScope())
		return
	}
	key, appErr := idempotencyKeyHeader(r)
	if appErr != nil {
		h.writeError(w, r, appErr)
		return
	}
	document, appErr := decodeObject(w, r)
	if appErr != nil {
		h.writeError(w, r, appErr)
		return
	}
	deliveryIDs, appErr := decodeBulkRetryDocument(document)
	if appErr != nil {
		h.writeError(w, r, appErr)
		return
	}

	result, err := h.service.BulkRetryDeliveries(r.Context(), identity, h.requestMeta(r), deliveryIDs, key)
	if err != nil {
		h.writeError(w, r, err)
		return
	}
	if result.Replayed {
		w.Header().Set("HookFlow-Idempotent-Replay", "true")
	}
	writeJSON(w, result.StatusCode, result.Response)
}

func decodeBulkRetryDocument(document map[string]json.RawMessage) ([]string, *HTTPError) {
	for _, key := range slices.Sorted(maps.Keys(document)) {
		if _, forbidden := forbiddenFields[key]; forbidden {
			return nil, forbiddenField(key)
		}
		if key != "delivery_ids" {
			return nil, unknownField(key)
		}
	}
	raw, present := document["delivery_ids"]
	if !present || bytes.Equal(bytes.TrimSpace(raw), []byte("null")) {
		return nil, fieldRejection("delivery_ids", "invalid_delivery_ids",
			"delivery_ids must contain 1 to 100 unique canonical UUIDs")
	}
	var items []json.RawMessage
	if err := json.Unmarshal(raw, &items); err != nil {
		return nil, fieldRejection("delivery_ids", "invalid_delivery_ids",
			"delivery_ids must contain 1 to 100 unique canonical UUIDs")
	}
	if len(items) == 0 || len(items) > maxBulkRetryIDs {
		return nil, fieldRejection("delivery_ids", "invalid_delivery_ids",
			"delivery_ids must contain 1 to 100 unique canonical UUIDs")
	}
	ids := make([]string, 0, len(items))
	seen := make(map[string]struct{}, len(items))
	for _, item := range items {
		if bytes.Equal(bytes.TrimSpace(item), []byte("null")) {
			return nil, fieldRejection("delivery_ids", "invalid_delivery_ids",
				"delivery_ids must contain 1 to 100 unique canonical UUIDs")
		}
		var id string
		if err := json.Unmarshal(item, &id); err != nil || !canonicalUUID(id) {
			return nil, fieldRejection("delivery_ids", "invalid_delivery_ids",
				"delivery_ids must contain 1 to 100 unique canonical UUIDs")
		}
		if _, dup := seen[id]; dup {
			return nil, fieldRejection("delivery_ids", "duplicate_delivery_id",
				"delivery_ids must not contain duplicate delivery IDs")
		}
		seen[id] = struct{}{}
		ids = append(ids, id)
	}
	return ids, nil
}
