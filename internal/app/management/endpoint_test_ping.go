package management

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/metamin44/hookflow/internal/app/delivery"
	"github.com/metamin44/hookflow/internal/app/idempotency"
	"github.com/metamin44/hookflow/internal/app/outbox"
	"github.com/metamin44/hookflow/internal/modules/apikey"
	"github.com/metamin44/hookflow/internal/modules/audit"
	"github.com/metamin44/hookflow/internal/modules/endpoint"
	"github.com/metamin44/hookflow/internal/modules/event"
	"github.com/metamin44/hookflow/internal/modules/organization"
	"github.com/metamin44/hookflow/internal/platform/jcs"
	"github.com/metamin44/hookflow/internal/shared/eventtype"
)

const (
	endpointTestPath = endpointPath + "/test"

	endpointTestEventTTL = 24 * time.Hour
	endpointTestPayload  = `{"event":"hookflow.endpoint.test","ping":true}`
)

// EndpointTestResult is the accepted outcome of POST .../endpoints/{id}/test.
type EndpointTestResult struct {
	EventID    string
	DeliveryID string
	EndpointID string
	EventType  string
	Status     string
	CreatedAt  time.Time
	Replayed   bool
}

type endpointTestResponse struct {
	EventID    string `json:"event_id"`
	DeliveryID string `json:"delivery_id"`
	EndpointID string `json:"endpoint_id"`
	EventType  string `json:"event_type"`
	Status     string `json:"status"`
	CreatedAt  string `json:"created_at"`
}

// TestEndpoint enqueues one synthetic reserved-type delivery targeted strictly at
// endpointID without triggering subscription fan-out. Both the synthetic event
// and its idempotency record expire in 24 hours.
func (s *Service) TestEndpoint(ctx context.Context, identity Identity, meta RequestMeta, endpointID, idempotencyKey string) (EndpointTestResult, error) {
	if !canonicalUUID(endpointID) {
		return EndpointTestResult{}, notFound()
	}
	hash := endpointTestRequestHash(endpointID)
	recordID, err := s.newID()
	if err != nil {
		return EndpointTestResult{}, internalError()
	}
	eventID, err := s.newID()
	if err != nil {
		return EndpointTestResult{}, internalError()
	}
	deliveryID, err := s.newID()
	if err != nil {
		return EndpointTestResult{}, internalError()
	}
	outboxID, err := s.newID()
	if err != nil {
		return EndpointTestResult{}, internalError()
	}

	var result EndpointTestResult
	txErr := s.inTx(ctx, func(tx pgx.Tx) error {
		status, err := organization.Lock(ctx, tx, identity.OrganizationID)
		if err != nil {
			if errors.Is(err, organization.ErrNotFound) {
				return notFound()
			}
			return err
		}
		if err := s.authorizeHumanScopeInTx(ctx, tx, identity, apikey.Set.AllowsEndpointWrite); err != nil {
			return err
		}
		if status == organization.StatusArchived {
			return forbidden("organization_archived", "archived organizations reject management writes")
		}
		if status == organization.StatusSuspended {
			return forbidden("organization_suspended", "suspended organizations cannot test endpoints")
		}

		resolution, err := idempotency.Claim(ctx, tx, idempotency.ClaimInput{
			RecordID:       recordID,
			OrganizationID: identity.OrganizationID,
			Key:            idempotencyKey,
			Hash:           hash,
			TTL:            endpointTestEventTTL,
		})
		if err != nil {
			if errors.Is(err, idempotency.ErrConflict) {
				return conflict("idempotency_key_conflict",
					"the Idempotency-Key was already used for a different endpoint test request")
			}
			return err
		}
		if !resolution.Owner {
			return s.replayEndpointTest(ctx, tx, identity.OrganizationID, endpointID, resolution.ReplayEventID, &result)
		}

		created, err := s.createEndpointTestDelivery(ctx, tx, identity, meta, endpointID, eventID, deliveryID, outboxID, resolution.RecordID)
		if err != nil {
			return err
		}
		result = created
		return nil
	})
	if txErr != nil {
		return EndpointTestResult{}, txErr
	}
	return result, nil
}

func (s *Service) replayEndpointTest(ctx context.Context, tx pgx.Tx, organizationID, endpointID, eventID string, out *EndpointTestResult) error {
	ev, err := event.Load(ctx, tx, organizationID, eventID)
	if err != nil {
		return err
	}
	deliv, err := delivery.ReadTargetedDelivery(ctx, tx, organizationID, ev.ID, endpointID)
	if err != nil {
		return err
	}
	*out = EndpointTestResult{
		EventID:    ev.ID,
		DeliveryID: deliv.ID,
		EndpointID: endpointID,
		EventType:  ev.Type,
		Status:     "accepted",
		CreatedAt:  ev.ReceivedAt,
		Replayed:   true,
	}
	return nil
}

func (s *Service) createEndpointTestDelivery(
	ctx context.Context,
	tx pgx.Tx,
	identity Identity,
	meta RequestMeta,
	endpointID, eventID, deliveryID, outboxID, recordID string,
) (EndpointTestResult, error) {
	locked, err := endpoint.Lock(ctx, tx, identity.OrganizationID, endpointID)
	if err != nil {
		if errors.Is(err, endpoint.ErrNotFound) {
			return EndpointTestResult{}, notFound()
		}
		return EndpointTestResult{}, err
	}
	if locked.Deleted() {
		return EndpointTestResult{}, notFound()
	}
	if locked.Status != endpoint.StatusActive {
		return EndpointTestResult{}, conflict("endpoint_ineligible", "paused endpoints cannot be tested")
	}

	var apiKeyID *string
	if identity.APIKeyID != "" {
		keyID := identity.APIKeyID
		apiKeyID = &keyID
	}
	receivedAt, err := event.InsertWithExpiry(ctx, tx, event.Record{
		ID:               eventID,
		OrganizationID:   identity.OrganizationID,
		Type:             eventtype.EndpointTestEventType,
		Payload:          []byte(endpointTestPayload),
		DestinationCount: 1,
		APIKeyID:         apiKeyID,
		SourceIP:         meta.IP,
	}, endpointTestEventTTL)
	if err != nil {
		return EndpointTestResult{}, err
	}
	if err := idempotency.Link(ctx, tx, recordID, eventID); err != nil {
		return EndpointTestResult{}, err
	}

	headers, err := json.Marshal(endpoint.SafeHeaders(locked.HTTPHeaders))
	if err != nil {
		return EndpointTestResult{}, internalError()
	}
	if err := delivery.InsertTargeted(ctx, tx, delivery.Accepted{
		ID:              deliveryID,
		OrganizationID:  identity.OrganizationID,
		EventID:         eventID,
		EndpointID:      endpointID,
		SubscriptionID:  "",
		URL:             locked.URL,
		Headers:         string(headers),
		SecretEncrypted: locked.SecretEncrypted,
		NextAttemptAt:   receivedAt,
	}); err != nil {
		return EndpointTestResult{}, err
	}
	if err := outbox.InsertAccepted(ctx, tx, outbox.Accepted{
		ID:             outboxID,
		OrganizationID: identity.OrganizationID,
		DeliveryID:     deliveryID,
		AvailableAt:    receivedAt,
	}); err != nil {
		return EndpointTestResult{}, err
	}

	if err := s.writeAudit(ctx, tx, identity, meta, "endpoint.tested", audit.TargetEndpoint, &endpointID, map[string]any{
		"event_id":    eventID,
		"delivery_id": deliveryID,
		"event_type":  eventtype.EndpointTestEventType,
	}); err != nil {
		return EndpointTestResult{}, err
	}

	return EndpointTestResult{
		EventID:    eventID,
		DeliveryID: deliveryID,
		EndpointID: endpointID,
		EventType:  eventtype.EndpointTestEventType,
		Status:     "accepted",
		CreatedAt:  receivedAt,
	}, nil
}

func (h *Handler) testEndpoint(w http.ResponseWriter, r *http.Request) {
	identity, scopes, ok := h.authenticate(w, r)
	if !ok || !h.sameTenant(w, r, identity) {
		return
	}
	if !scopes.AllowsEndpointWrite() {
		h.writeError(w, r, insufficientScope())
		return
	}
	endpointID := r.PathValue("endpoint_id")
	if !pathUUID(endpointID) {
		h.writeError(w, r, notFound())
		return
	}
	key, appErr := idempotencyKeyHeader(r)
	if appErr != nil {
		h.writeError(w, r, appErr)
		return
	}
	if appErr := decodeEmptyOptionalObject(w, r); appErr != nil {
		h.writeError(w, r, appErr)
		return
	}
	if h.endpointTestLimiter != nil {
		if allowed, retryAfter := h.endpointTestLimiter.Allow(identity.OrganizationID); !allowed {
			h.writeError(w, r, tooManyRequests(retryAfter))
			return
		}
	}

	result, err := h.service.TestEndpoint(r.Context(), identity, h.requestMeta(r), endpointID, key)
	if err != nil {
		h.writeError(w, r, err)
		return
	}
	if result.Replayed {
		w.Header().Set("HookFlow-Idempotent-Replay", "true")
	}
	w.Header().Set("Location", deliveriesPath+"/"+result.DeliveryID)
	writeJSON(w, http.StatusAccepted, endpointTestResponse{
		EventID:    result.EventID,
		DeliveryID: result.DeliveryID,
		EndpointID: result.EndpointID,
		EventType:  result.EventType,
		Status:     result.Status,
		CreatedAt:  result.CreatedAt.UTC().Format(time.RFC3339),
	})
}

func endpointTestRequestHash(endpointID string) []byte {
	sum := sha256.Sum256([]byte("hookflow.endpoint.test.v1:" + endpointID))
	return sum[:]
}

// decodeEmptyOptionalObject permits either an empty body or `{}` (rejecting
// unknown fields, non-object JSON, duplicate keys, or oversized bodies).
func decodeEmptyOptionalObject(w http.ResponseWriter, r *http.Request) *HTTPError {
	if r.Body == nil || r.Body == http.NoBody {
		return nil
	}
	body, err := io.ReadAll(http.MaxBytesReader(w, r.Body, maxBodyBytes))
	if err != nil {
		var tooLarge *http.MaxBytesError
		if errors.As(err, &tooLarge) {
			return &HTTPError{
				Status: http.StatusRequestEntityTooLarge,
				Code:   "payload_too_large",
				Detail: "request body exceeds the size limit",
			}
		}
		return badRequest("invalid_body", "request body cannot be read")
	}
	trimmed := bytes.TrimSpace(body)
	if len(trimmed) == 0 {
		return nil
	}
	if trimmed[0] != '{' {
		return badRequest("invalid_body", "request body must be an empty JSON object")
	}
	if err := jcs.ValidateStructure(trimmed); err != nil {
		if errors.Is(err, jcs.ErrDuplicateName) {
			return badRequest("duplicate_json_key", "request body must not contain duplicate JSON object keys")
		}
		return badRequest("invalid_body", "request body must be an empty JSON object")
	}
	var obj map[string]json.RawMessage
	if err := json.Unmarshal(trimmed, &obj); err != nil {
		return badRequest("invalid_body", "request body must be an empty JSON object")
	}
	for field := range obj {
		return unknownField(field)
	}
	return nil
}
