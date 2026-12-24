package management

import (
	"net/http"
	"strings"

	"github.com/metamin44/hookflow/internal/modules/apikey"
	"github.com/metamin44/hookflow/internal/modules/history"
)

const (
	eventPath         = eventsPath + "/{event_id}"
	orgEventsPath     = organizationsPath + "/events"
	orgEventPath      = orgEventsPath + "/{event_id}"
	deliveriesPath    = "/v1/deliveries"
	deliveryPath      = deliveriesPath + "/{delivery_id}"
	attemptsPath      = deliveryPath + "/attempts"
	orgDeliveriesPath = organizationsPath + "/deliveries"
	orgDeliveryPath   = orgDeliveriesPath + "/{delivery_id}"
	orgAttemptsPath   = orgDeliveryPath + "/attempts"
)

type eventsListResponse struct {
	Events     []history.EventSummary `json:"events"`
	NextCursor string                 `json:"next_cursor,omitempty"`
}

type deliveriesListResponse struct {
	Deliveries []history.DeliverySummary `json:"deliveries"`
	NextCursor string                    `json:"next_cursor,omitempty"`
}

type attemptsListResponse struct {
	Attempts   []history.Attempt `json:"attempts"`
	NextCursor string            `json:"next_cursor,omitempty"`
}

func (h *Handler) listEvents(w http.ResponseWriter, r *http.Request) {
	identity, scopes, ok := h.authenticateEvent(w, r)
	if !ok {
		return
	}
	if !scopes.AllowsDeliveriesRead() {
		h.writeError(w, r, insufficientScope())
		return
	}
	query, appErr := decodeEventListQuery(r.URL.Query())
	if appErr != nil {
		h.writeError(w, r, appErr)
		return
	}
	if r.PathValue("organization_id") != "" {
		query.CursorKind = history.CursorOrgEvents
	}
	result, err := h.service.ListEvents(r.Context(), identity.OrganizationID, query, h.cursorKey(r))
	if err != nil {
		h.writeError(w, r, err)
		return
	}
	writeJSON(w, http.StatusOK, eventsListResponse(result))
}

func (h *Handler) getEvent(w http.ResponseWriter, r *http.Request) {
	identity, scopes, ok := h.authenticateEvent(w, r)
	if !ok {
		return
	}
	if !scopes.AllowsDeliveriesRead() {
		h.writeError(w, r, insufficientScope())
		return
	}
	eventID := r.PathValue("event_id")
	if !pathUUID(eventID) {
		h.writeError(w, r, notFound())
		return
	}
	detail, err := h.service.GetEvent(r.Context(), identity.OrganizationID, eventID)
	if err != nil {
		h.writeError(w, r, err)
		return
	}
	h.logSecurityEvent(r, "security.payload_read", http.StatusOK, "", &identity, "event_id", eventID)
	writeJSON(w, http.StatusOK, detail)
}

// authenticateOrgScopedOrLegacyBearer enforces per-request organization binding
// for history routes that exist in both organization-scoped and legacy top-level
// forms:
//   - Organization-scoped routes (/v1/organizations/{organization_id}/...)
//     accept human cookie sessions (bound strictly to the URL organization via
//     AuthenticateSession) and Bearer API keys (checked against the URL
//     organization via sameTenant).
//   - Legacy top-level routes accept Bearer API keys only; human cookie/session
//     authentication is rejected with 403 api_key_required after pre-auth rate
//     limiting and session authentication checks preserve 429/401 precedence.
func (h *Handler) authenticateOrgScopedOrLegacyBearer(w http.ResponseWriter, r *http.Request, legacyCookieDetail string) (Identity, apikey.Set, bool) {
	if r.PathValue("organization_id") != "" {
		identity, scopes, ok := h.authenticate(w, r)
		if !ok || !h.sameTenant(w, r, identity) {
			return Identity{}, apikey.Set{}, false
		}
		return identity, scopes, true
	}

	hasAuth := strings.TrimSpace(r.Header.Get("Authorization")) != ""
	hasCookie := h.hasAnySessionCookie(r)
	if hasCookie && !hasAuth {
		if h.limiter != nil {
			if allowed, retryAfter := h.limiter.AllowPreAuth(r); !allowed {
				h.writeError(w, r, tooManyRequests(retryAfter))
				return Identity{}, apikey.Set{}, false
			}
		}
		auth, httpErr := h.sessionAuth.AuthenticateSession(r.Context(), r, h.trustedProxies, "", false)
		if httpErr != nil {
			h.writeError(w, r, httpErr)
			return Identity{}, apikey.Set{}, false
		}
		setAuthIdentity(r.Context(), auth.Identity)
		h.writeError(w, r, forbidden("api_key_required", legacyCookieDetail))
		return Identity{}, apikey.Set{}, false
	}

	return h.authenticate(w, r)
}

func (h *Handler) authenticateEvent(w http.ResponseWriter, r *http.Request) (Identity, apikey.Set, bool) {
	return h.authenticateOrgScopedOrLegacyBearer(w, r,
		"top-level event routes require an API key; use organization-scoped event routes for session authentication")
}

func (h *Handler) authenticateDelivery(w http.ResponseWriter, r *http.Request) (Identity, apikey.Set, bool) {
	return h.authenticateOrgScopedOrLegacyBearer(w, r,
		"top-level delivery routes require an API key; use organization-scoped delivery routes for session authentication")
}

func (h *Handler) listDeliveries(w http.ResponseWriter, r *http.Request) {
	identity, scopes, ok := h.authenticateDelivery(w, r)
	if !ok {
		return
	}
	if !scopes.AllowsDeliveriesRead() {
		h.writeError(w, r, insufficientScope())
		return
	}
	query, appErr := decodeDeliveryListQuery(r.URL.Query())
	if appErr != nil {
		h.writeError(w, r, appErr)
		return
	}
	result, err := h.service.ListDeliveries(r.Context(), identity.OrganizationID, query, h.cursorKey(r))
	if err != nil {
		h.writeError(w, r, err)
		return
	}
	writeJSON(w, http.StatusOK, deliveriesListResponse(result))
}

func (h *Handler) getDelivery(w http.ResponseWriter, r *http.Request) {
	identity, scopes, ok := h.authenticateDelivery(w, r)
	if !ok {
		return
	}
	if !scopes.AllowsDeliveriesRead() {
		h.writeError(w, r, insufficientScope())
		return
	}
	deliveryID := r.PathValue("delivery_id")
	if !pathUUID(deliveryID) {
		h.writeError(w, r, notFound())
		return
	}
	detail, err := h.service.GetDelivery(r.Context(), identity.OrganizationID, deliveryID)
	if err != nil {
		h.writeError(w, r, err)
		return
	}
	writeJSON(w, http.StatusOK, detail)
}

func (h *Handler) listDeliveryAttempts(w http.ResponseWriter, r *http.Request) {
	identity, scopes, ok := h.authenticateDelivery(w, r)
	if !ok {
		return
	}
	if !scopes.AllowsDeliveriesRead() {
		h.writeError(w, r, insufficientScope())
		return
	}
	deliveryID := r.PathValue("delivery_id")
	if !pathUUID(deliveryID) {
		h.writeError(w, r, notFound())
		return
	}
	cursor, pageSize, appErr := decodeAttemptListQuery(r.URL.Query())
	if appErr != nil {
		h.writeError(w, r, appErr)
		return
	}
	result, err := h.service.ListDeliveryAttempts(r.Context(), identity.OrganizationID, deliveryID,
		cursor, pageSize, h.cursorKey(r))
	if err != nil {
		h.writeError(w, r, err)
		return
	}
	writeJSON(w, http.StatusOK, attemptsListResponse(result))
}

func (h *Handler) cursorKey(r *http.Request) []byte {
	if token, ok := bearerToken(r.Header.Get("Authorization")); ok {
		return history.KeyFromToken(token)
	}
	if h != nil && h.sessionAuth != nil {
		if sessToken, present, valid := h.sessionAuth.extractSessionCookie(r); present && valid {
			return history.KeyFromToken(sessToken)
		}
	}
	return nil
}

func pathUUID(value string) bool {
	return value != "" && canonicalUUID(value)
}
