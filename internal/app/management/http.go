package management

import (
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"maps"
	"net/http"
	"net/netip"
	"slices"
	"strings"
	"time"

	"github.com/metamin44/hookflow/internal/modules/apikey"
	"github.com/metamin44/hookflow/internal/modules/endpoint"
	"github.com/metamin44/hookflow/internal/modules/orgsubscription"
	"github.com/metamin44/hookflow/internal/modules/subscription"
	"github.com/metamin44/hookflow/internal/platform/observability"
)

const (
	organizationsPath             = "/v1/organizations/{organization_id}"
	endpointsPath                 = organizationsPath + "/endpoints"
	endpointPath                  = endpointsPath + "/{endpoint_id}"
	rotatePath                    = endpointPath + "/secret/rotate"
	subscriptionsPath             = endpointPath + "/subscriptions"
	subscriptionPath              = subscriptionsPath + "/{subscription_id}"
	organizationSubscriptionPath  = organizationsPath + "/subscription"
	organizationSubscriptionsPath = organizationsPath + "/subscriptions"
)

// Handler mounts the management routes on an http.ServeMux.
type Handler struct {
	service             *Service
	auth                *Authenticator
	sessionAuth         *SessionAuthenticator
	events              EventAcceptor
	limiter             *RateLimiter
	endpointTestLimiter *EndpointTestRateLimiter
	trustedProxies      []netip.Prefix
	metrics             *observability.Metrics
	logger              *slog.Logger
	mux                 *http.ServeMux
}

// SetSessionAuthenticator attaches human cookie/session authentication,
// CORS/CSRF origin checking, and RBAC authorization.
func (h *Handler) SetSessionAuthenticator(sa *SessionAuthenticator) {
	if h != nil {
		h.sessionAuth = sa
	}
}

// SetTrustedProxyCIDRs configures trusted reverse-proxy CIDRs used for
// resolving client IP addresses consistently across rate limiting, event
// provenance, audit metadata, and security logs.
func (h *Handler) SetTrustedProxyCIDRs(cidrs []netip.Prefix) {
	h.trustedProxies = slices.Clone(cidrs)
}

// SetRateLimiter attaches an optional bounded per-replica rate limiter.
func (h *Handler) SetRateLimiter(limiter *RateLimiter) {
	h.limiter = limiter
	if limiter != nil && len(h.trustedProxies) == 0 && len(limiter.cfg.TrustedProxyCIDRs) > 0 {
		h.trustedProxies = slices.Clone(limiter.cfg.TrustedProxyCIDRs)
	}
}

func (h *Handler) clientIP(r *http.Request) (string, bool) {
	addr := resolveClientIPAddr(r, h.trustedProxies)
	if !addr.IsValid() || addr.Zone() != "" {
		return "", false
	}
	return addr.String(), true
}

// NewHandler builds the management HTTP handler.
func NewHandler(service *Service, auth *Authenticator, events EventAcceptor, logger *slog.Logger) (*Handler, error) {
	if service == nil {
		return nil, errors.New("management: service is required")
	}
	if auth == nil {
		return nil, errors.New("management: authenticator is required")
	}
	if events == nil {
		return nil, errors.New("management: event acceptor is required")
	}
	if logger == nil {
		logger = slog.Default()
	}
	h := &Handler{
		service:             service,
		auth:                auth,
		events:              events,
		endpointTestLimiter: NewEndpointTestRateLimiter(nil),
		logger:              logger,
		mux:                 http.NewServeMux(),
	}
	h.routes()
	return h, nil
}

// SetEndpointTestRateLimitClock overrides the clock used by the dedicated
// endpoint test/ping rate limiter (intended for tests).
func (h *Handler) SetEndpointTestRateLimitClock(now func() time.Time) {
	if h != nil && h.endpointTestLimiter != nil {
		h.endpointTestLimiter.SetClock(now)
	}
}

// Register mounts the management routes on an existing mux.
func (h *Handler) Register(mux *http.ServeMux) {
	mux.Handle("/v1/", h)
}

func (h *Handler) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	reqID := ResolveRequestID(r)
	w.Header().Set("X-Content-Type-Options", "nosniff")
	w.Header().Set("Cache-Control", "no-store")
	w.Header().Set(RequestIDHeader, reqID)
	ctx := withRequestAuthState(WithRequestID(r.Context(), reqID))
	req := r.WithContext(ctx)
	if h.sessionAuth != nil && h.sessionAuth.applyCORS(w, req) {
		return
	}
	if h.metrics == nil {
		h.mux.ServeHTTP(w, req)
		return
	}
	started := time.Now()
	sw := &statusResponseWriter{ResponseWriter: w}
	h.metrics.Add(metricAPIHTTPRequestsInFlight, 1)
	completed := false
	defer func() {
		h.metrics.Add(metricAPIHTTPRequestsInFlight, -1)
		status := sw.statusCode()
		if !completed && !sw.wroteHeader {
			status = http.StatusInternalServerError
		}
		h.recordHTTPMetrics(req, status, time.Since(started))
	}()
	h.mux.ServeHTTP(sw, req)
	completed = true
}

func (h *Handler) routes() {
	h.mux.HandleFunc("POST "+authLoginPath, h.authLogin)
	h.mux.HandleFunc("POST "+authLogoutPath, h.authLogout)
	h.mux.HandleFunc("POST "+authLogoutAllPath, h.authLogoutAll)
	h.mux.HandleFunc("GET "+authMePath, h.authMe)
	h.mux.HandleFunc("POST "+authCurrentOrgSwitchPath, h.authSwitchOrganization)
	h.mux.HandleFunc("GET "+authSessionsPath, h.authListSessions)
	h.mux.HandleFunc("DELETE "+authSessionPath, h.authRevokeSession)
	h.mux.HandleFunc("POST "+authPasswordPath, h.authChangePassword)

	h.mux.HandleFunc("POST "+eventsPath, h.ingestEvent)
	h.mux.HandleFunc("GET "+eventsPath, h.listEvents)
	h.mux.HandleFunc("GET "+eventPath, h.getEvent)
	h.mux.HandleFunc("GET "+deliveriesPath, h.listDeliveries)
	h.mux.HandleFunc("GET "+deliveryPath, h.getDelivery)
	h.mux.HandleFunc("GET "+attemptsPath, h.listDeliveryAttempts)
	h.mux.HandleFunc("POST "+retryPath, h.retryDelivery)
	h.mux.HandleFunc("POST "+bulkRetryPath, h.bulkRetryDeliveries)

	h.mux.HandleFunc("GET "+orgEventsPath, h.listEvents)
	h.mux.HandleFunc("GET "+orgEventPath, h.getEvent)
	h.mux.HandleFunc("GET "+orgDeliveriesPath, h.listDeliveries)
	h.mux.HandleFunc("GET "+orgDeliveryPath, h.getDelivery)
	h.mux.HandleFunc("GET "+orgAttemptsPath, h.listDeliveryAttempts)
	h.mux.HandleFunc("POST "+orgRetryPath, h.retryDelivery)
	h.mux.HandleFunc("POST "+orgBulkRetryPath, h.bulkRetryDeliveries)

	h.mux.HandleFunc("POST "+endpointsPath, h.createEndpoint)
	h.mux.HandleFunc("GET "+endpointsPath, h.listEndpoints)
	h.mux.HandleFunc("GET "+endpointPath, h.getEndpoint)
	h.mux.HandleFunc("PATCH "+endpointPath, h.patchEndpoint)
	h.mux.HandleFunc("DELETE "+endpointPath, h.deleteEndpoint)
	h.mux.HandleFunc("POST "+endpointTestPath, h.testEndpoint)
	h.mux.HandleFunc("POST "+rotatePath, h.rotateSecret)
	h.mux.HandleFunc("GET "+subscriptionsPath, h.listSubscriptions)
	h.mux.HandleFunc("POST "+subscriptionsPath, h.createSubscription)
	h.mux.HandleFunc("DELETE "+subscriptionPath, h.deleteSubscription)

	h.mux.HandleFunc("GET "+apiKeysPath, h.listAPIKeys)
	h.mux.HandleFunc("POST "+apiKeysPath, h.createAPIKey)
	h.mux.HandleFunc("GET "+apiKeyPath, h.getAPIKey)
	h.mux.HandleFunc("DELETE "+apiKeyPath, h.revokeAPIKey)

	h.mux.HandleFunc("GET "+organizationSubscriptionPath, h.getOrganizationSubscription)
	h.mux.HandleFunc("PUT "+organizationSubscriptionPath, h.putOrganizationSubscription)
	h.mux.HandleFunc("DELETE "+organizationSubscriptionPath, h.cancelOrganizationSubscription)
	h.mux.HandleFunc("GET "+organizationSubscriptionsPath, h.listOrganizationSubscriptions)

	h.mux.HandleFunc("GET "+operationsOverviewPath, h.getOperationalOverview)
	h.mux.HandleFunc("GET "+operationsEndpointsPath, h.getOperationalEndpointHealth)
	h.mux.HandleFunc("GET "+auditLogsPath, h.listAuditLogs)

	h.mux.HandleFunc("GET "+membersPath, h.listMembers)
	h.mux.HandleFunc("PATCH "+memberPath, h.updateMemberRole)
	h.mux.HandleFunc("DELETE "+memberPath, h.removeMember)
	h.mux.HandleFunc("POST "+invitationsPath, h.createInvitation)
	h.mux.HandleFunc("POST "+acceptInvitationURL, h.acceptInvitation)

	h.mux.HandleFunc(authLoginPath, h.methodNotAllowed("POST"))
	h.mux.HandleFunc(authLogoutPath, h.methodNotAllowed("POST"))
	h.mux.HandleFunc(authLogoutAllPath, h.methodNotAllowed("POST"))
	h.mux.HandleFunc(authMePath, h.methodNotAllowed("GET"))
	h.mux.HandleFunc(authCurrentOrgSwitchPath, h.methodNotAllowed("POST"))
	h.mux.HandleFunc(authSessionsPath, h.methodNotAllowed("GET"))
	h.mux.HandleFunc(authSessionPath, h.methodNotAllowed("DELETE"))
	h.mux.HandleFunc(authPasswordPath, h.methodNotAllowed("POST"))

	h.mux.HandleFunc(endpointsPath, h.methodNotAllowed("GET, POST"))
	h.mux.HandleFunc(endpointPath, h.methodNotAllowed("GET, PATCH, DELETE"))
	h.mux.HandleFunc(endpointTestPath, h.methodNotAllowed("POST"))
	h.mux.HandleFunc(rotatePath, h.methodNotAllowed("POST"))
	h.mux.HandleFunc(subscriptionsPath, h.methodNotAllowed("GET, POST"))
	h.mux.HandleFunc(subscriptionPath, h.methodNotAllowed("DELETE"))
	h.mux.HandleFunc(apiKeysPath, h.methodNotAllowed("GET, POST"))
	h.mux.HandleFunc(apiKeyPath, h.methodNotAllowed("GET, DELETE"))
	h.mux.HandleFunc(organizationSubscriptionPath, h.methodNotAllowed("GET, PUT, DELETE"))
	h.mux.HandleFunc(organizationSubscriptionsPath, h.methodNotAllowed("GET"))
	h.mux.HandleFunc(operationsOverviewPath, h.methodNotAllowed("GET"))
	h.mux.HandleFunc(operationsEndpointsPath, h.methodNotAllowed("GET"))
	h.mux.HandleFunc(auditLogsPath, h.methodNotAllowed("GET"))
	h.mux.HandleFunc(membersPath, h.methodNotAllowed("GET"))
	h.mux.HandleFunc(memberPath, h.methodNotAllowed("PATCH, DELETE"))
	h.mux.HandleFunc(invitationsPath, h.methodNotAllowed("POST"))
	h.mux.HandleFunc(acceptInvitationURL, h.methodNotAllowed("POST"))
	h.mux.HandleFunc(eventsPath, h.methodNotAllowed("GET, POST"))
	h.mux.HandleFunc(eventPath, h.methodNotAllowed("GET"))
	h.mux.HandleFunc(deliveriesPath, h.methodNotAllowed("GET"))
	h.mux.HandleFunc(deliveryPath, h.methodNotAllowed("GET"))
	h.mux.HandleFunc(attemptsPath, h.methodNotAllowed("GET"))
	h.mux.HandleFunc(retryPath, h.methodNotAllowed("POST"))
	for _, method := range []string{
		http.MethodGet, http.MethodHead, http.MethodPut,
		http.MethodPatch, http.MethodDelete, http.MethodOptions,
	} {
		h.mux.HandleFunc(method+" "+bulkRetryPath, h.methodNotAllowed("POST"))
	}
	h.mux.HandleFunc(orgEventsPath, h.methodNotAllowed("GET"))
	h.mux.HandleFunc(orgEventPath, h.methodNotAllowed("GET"))
	h.mux.HandleFunc(orgDeliveriesPath, h.methodNotAllowed("GET"))
	h.mux.HandleFunc(orgDeliveryPath, h.methodNotAllowed("GET"))
	h.mux.HandleFunc(orgAttemptsPath, h.methodNotAllowed("GET"))
	h.mux.HandleFunc(orgRetryPath, h.methodNotAllowed("POST"))
	for _, method := range []string{
		http.MethodGet, http.MethodHead, http.MethodPut,
		http.MethodPatch, http.MethodDelete, http.MethodOptions,
	} {
		h.mux.HandleFunc(method+" "+orgBulkRetryPath, h.methodNotAllowed("POST"))
	}
	h.mux.HandleFunc("/", h.unknownRoute)
}

func (h *Handler) createEndpoint(w http.ResponseWriter, r *http.Request) {
	identity, scopes, ok := h.authenticate(w, r)
	if !ok || !h.sameTenant(w, r, identity) {
		return
	}
	if !scopes.AllowsEndpointWrite() {
		h.writeError(w, r, insufficientScope())
		return
	}
	document, appErr := decodeObject(w, r)
	if appErr != nil {
		h.writeError(w, r, appErr)
		return
	}
	decoded, appErr := decodeCreate(document)
	if appErr != nil {
		h.writeError(w, r, appErr)
		return
	}
	record, secret, err := h.service.CreateEndpoint(r.Context(), identity, h.requestMeta(r), CreateInput{
		Name:        decoded.Name,
		Description: decoded.Description,
		URL:         decoded.URL,
		Headers:     decoded.Headers,
	})
	if err != nil {
		h.writeError(w, r, err)
		return
	}
	fullRepresentation := record.Represent()
	setETag(w, fullRepresentation, record.SecretEncrypted)
	w.Header().Set("Location", endpointLocation(record.OrganizationID, record.ID))
	writeJSON(w, http.StatusCreated, createEndpointResponse{Representation: record.RedactedRepresent(), Secret: secret})
}

func (h *Handler) listEndpoints(w http.ResponseWriter, r *http.Request) {
	identity, scopes, ok := h.authenticate(w, r)
	if !ok || !h.sameTenant(w, r, identity) {
		return
	}
	if !scopes.AllowsEndpointRead() {
		h.writeError(w, r, insufficientScope())
		return
	}
	cursor, pageSize, appErr := decodeManagementListQuery(r.URL.Query())
	if appErr != nil {
		h.writeError(w, r, appErr)
		return
	}
	result, err := h.service.ListEndpointsPage(r.Context(), identity.OrganizationID, cursor, pageSize, h.cursorKey(r))
	if err != nil {
		h.writeError(w, r, err)
		return
	}
	documents := make([]endpoint.Representation, 0, len(result.Endpoints))
	for _, record := range result.Endpoints {
		documents = append(documents, record.RedactedRepresent())
	}
	writeJSON(w, http.StatusOK, endpointsResponse{Endpoints: documents, NextCursor: result.NextCursor})
}

func (h *Handler) getEndpoint(w http.ResponseWriter, r *http.Request) {
	identity, scopes, ok := h.authenticate(w, r)
	if !ok || !h.sameTenant(w, r, identity) {
		return
	}
	if !scopes.AllowsEndpointRead() {
		h.writeError(w, r, insufficientScope())
		return
	}
	record, err := h.service.GetEndpoint(r.Context(), identity.OrganizationID, r.PathValue("endpoint_id"))
	if err != nil {
		h.writeError(w, r, err)
		return
	}
	fullRepresentation := record.Represent()
	setETag(w, fullRepresentation, record.SecretEncrypted)
	writeJSON(w, http.StatusOK, record.RedactedRepresent())
}

func (h *Handler) patchEndpoint(w http.ResponseWriter, r *http.Request) {
	identity, scopes, ok := h.authenticate(w, r)
	if !ok || !h.sameTenant(w, r, identity) {
		return
	}
	if !scopes.AllowsEndpointWrite() {
		h.writeError(w, r, insufficientScope())
		return
	}
	document, appErr := decodeObject(w, r)
	if appErr != nil {
		h.writeError(w, r, appErr)
		return
	}
	decoded, appErr := decodePatch(document)
	if appErr != nil {
		h.writeError(w, r, appErr)
		return
	}
	result, err := h.service.PatchEndpoint(r.Context(), identity, h.requestMeta(r), r.PathValue("endpoint_id"),
		PatchInput(decoded), ifMatchHeader(r))
	if err != nil {
		h.writeError(w, r, err)
		return
	}
	fullRepresentation := result.Record.Represent()
	setETag(w, fullRepresentation, result.Record.SecretEncrypted)
	writeJSON(w, http.StatusOK, result.Record.RedactedRepresent())
}

func (h *Handler) deleteEndpoint(w http.ResponseWriter, r *http.Request) {
	identity, scopes, ok := h.authenticate(w, r)
	if !ok || !h.sameTenant(w, r, identity) {
		return
	}
	if !scopes.AllowsEndpointWrite() {
		h.writeError(w, r, insufficientScope())
		return
	}
	if err := h.service.DeleteEndpoint(r.Context(), identity, h.requestMeta(r), r.PathValue("endpoint_id")); err != nil {
		h.writeError(w, r, err)
		return
	}
	w.WriteHeader(http.StatusNoContent)
}

func (h *Handler) rotateSecret(w http.ResponseWriter, r *http.Request) {
	identity, scopes, ok := h.authenticate(w, r)
	if !ok || !h.sameTenant(w, r, identity) {
		return
	}
	if !scopes.AllowsSecretRotate() {
		h.writeError(w, r, insufficientScope())
		return
	}
	record, secret, err := h.service.RotateSecret(r.Context(), identity, h.requestMeta(r),
		r.PathValue("endpoint_id"), ifMatchHeader(r))
	if err != nil {
		h.writeError(w, r, err)
		return
	}
	setETag(w, record.Represent(), record.SecretEncrypted)
	writeJSON(w, http.StatusOK, secretResponse{Secret: secret})
}

func (h *Handler) listSubscriptions(w http.ResponseWriter, r *http.Request) {
	identity, scopes, ok := h.authenticate(w, r)
	if !ok || !h.sameTenant(w, r, identity) {
		return
	}
	if !scopes.AllowsEndpointRead() {
		h.writeError(w, r, insufficientScope())
		return
	}
	cursor, pageSize, appErr := decodeManagementListQuery(r.URL.Query())
	if appErr != nil {
		h.writeError(w, r, appErr)
		return
	}
	result, err := h.service.ListSubscriptionsPage(r.Context(), identity.OrganizationID, r.PathValue("endpoint_id"), cursor, pageSize, h.cursorKey(r))
	if err != nil {
		h.writeError(w, r, err)
		return
	}
	documents := make([]subscription.Representation, 0, len(result.Subscriptions))
	for _, record := range result.Subscriptions {
		documents = append(documents, record.Represent())
	}
	writeJSON(w, http.StatusOK, subscriptionsResponse{Subscriptions: documents, NextCursor: result.NextCursor})
}

func (h *Handler) createSubscription(w http.ResponseWriter, r *http.Request) {
	identity, scopes, ok := h.authenticate(w, r)
	if !ok || !h.sameTenant(w, r, identity) {
		return
	}
	if !scopes.AllowsEndpointWrite() {
		h.writeError(w, r, insufficientScope())
		return
	}
	document, appErr := decodeObject(w, r)
	if appErr != nil {
		h.writeError(w, r, appErr)
		return
	}
	eventType, appErr := decodeEventType(document)
	if appErr != nil {
		h.writeError(w, r, appErr)
		return
	}
	record, created, err := h.service.CreateSubscription(r.Context(), identity, h.requestMeta(r),
		r.PathValue("endpoint_id"), eventType)
	if err != nil {
		h.writeError(w, r, err)
		return
	}
	status := http.StatusOK
	if created {
		status = http.StatusCreated
		w.Header().Set("Location", subscriptionLocation(identity.OrganizationID, record.EndpointID, record.ID))
	}
	writeJSON(w, status, record.Represent())
}

func (h *Handler) deleteSubscription(w http.ResponseWriter, r *http.Request) {
	identity, scopes, ok := h.authenticate(w, r)
	if !ok || !h.sameTenant(w, r, identity) {
		return
	}
	if !scopes.AllowsEndpointWrite() {
		h.writeError(w, r, insufficientScope())
		return
	}
	record, _, err := h.service.DeactivateSubscription(r.Context(), identity, h.requestMeta(r),
		r.PathValue("endpoint_id"), r.PathValue("subscription_id"))
	if err != nil {
		h.writeError(w, r, err)
		return
	}
	writeJSON(w, http.StatusOK, record.Represent())
}

func (h *Handler) getOrganizationSubscription(w http.ResponseWriter, r *http.Request) {
	identity, scopes, ok := h.authenticate(w, r)
	if !ok || !h.sameTenant(w, r, identity) {
		return
	}
	if !scopes.AllowsBillingRead() {
		h.writeError(w, r, insufficientScope())
		return
	}
	record, err := h.service.GetOrganizationSubscription(r.Context(), identity.OrganizationID)
	if err != nil {
		h.writeError(w, r, err)
		return
	}
	setOrganizationSubscriptionETag(w, record)
	writeJSON(w, http.StatusOK, record.Represent())
}

func (h *Handler) listOrganizationSubscriptions(w http.ResponseWriter, r *http.Request) {
	identity, scopes, ok := h.authenticate(w, r)
	if !ok || !h.sameTenant(w, r, identity) {
		return
	}
	if !scopes.AllowsBillingRead() {
		h.writeError(w, r, insufficientScope())
		return
	}
	cursor, pageSize, appErr := decodeManagementListQuery(r.URL.Query())
	if appErr != nil {
		h.writeError(w, r, appErr)
		return
	}
	result, err := h.service.ListOrganizationSubscriptionsPage(r.Context(), identity.OrganizationID, cursor, pageSize, h.cursorKey(r))
	if err != nil {
		h.writeError(w, r, err)
		return
	}
	documents := make([]orgsubscription.Representation, 0, len(result.Subscriptions))
	for _, record := range result.Subscriptions {
		documents = append(documents, record.Represent())
	}
	writeJSON(w, http.StatusOK, organizationSubscriptionsResponse{Subscriptions: documents, NextCursor: result.NextCursor})
}

func (h *Handler) putOrganizationSubscription(w http.ResponseWriter, r *http.Request) {
	identity, scopes, ok := h.authenticate(w, r)
	if !ok || !h.sameTenant(w, r, identity) {
		return
	}
	if !scopes.AllowsBillingWrite() {
		h.writeError(w, r, insufficientScope())
		return
	}
	document, appErr := decodeObject(w, r)
	if appErr != nil {
		h.writeError(w, r, appErr)
		return
	}
	decoded, appErr := decodeOrganizationSubscription(document)
	if appErr != nil {
		h.writeError(w, r, appErr)
		return
	}
	result, err := h.service.PutOrganizationSubscription(r.Context(), identity, h.requestMeta(r),
		OrganizationSubscriptionInput(decoded), ifMatchHeader(r))
	if err != nil {
		h.writeError(w, r, err)
		return
	}
	setOrganizationSubscriptionETag(w, result.Record)
	status := http.StatusOK
	if result.Created {
		status = http.StatusCreated
		w.Header().Set("Location", "/v1/organizations/"+identity.OrganizationID+"/subscription")
	}
	writeJSON(w, status, result.Record.Represent())
}

func (h *Handler) cancelOrganizationSubscription(w http.ResponseWriter, r *http.Request) {
	identity, scopes, ok := h.authenticate(w, r)
	if !ok || !h.sameTenant(w, r, identity) {
		return
	}
	if !scopes.AllowsBillingWrite() {
		h.writeError(w, r, insufficientScope())
		return
	}
	record, err := h.service.CancelOrganizationSubscription(r.Context(), identity, h.requestMeta(r))
	if err != nil {
		h.writeError(w, r, err)
		return
	}
	setOrganizationSubscriptionETag(w, record)
	writeJSON(w, http.StatusOK, record.Represent())
}

func (h *Handler) methodNotAllowed(allow string) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		h.writeError(w, r, methodNotAllowed(allow))
	}
}

func (h *Handler) unknownRoute(w http.ResponseWriter, r *http.Request) {
	h.writeError(w, r, notFound())
}

func (h *Handler) hasAnySessionCookie(r *http.Request) bool {
	if h.sessionAuth != nil {
		_, present, _ := h.sessionAuth.extractSessionCookie(r)
		return present
	}
	for _, c := range r.Cookies() {
		if (c.Name == prodSessionCookieName || c.Name == devSessionCookieName) && c.Value != "" {
			return true
		}
	}
	return false
}

func (h *Handler) authenticateHumanOnly(w http.ResponseWriter, r *http.Request, requireOrg bool) (AuthenticatedHuman, bool) {
	if strings.TrimSpace(r.Header.Get("Authorization")) != "" {
		if h.hasAnySessionCookie(r) {
			h.writeError(w, r, unauthorized("ambiguous_credentials", "do not send both Authorization header and session cookie"))
			return AuthenticatedHuman{}, false
		}
		h.writeError(w, r, forbidden("session_required", "this endpoint requires an authenticated human session"))
		return AuthenticatedHuman{}, false
	}
	if h.limiter != nil {
		if allowed, retryAfter := h.limiter.AllowPreAuth(r); !allowed {
			h.writeError(w, r, tooManyRequests(retryAfter))
			return AuthenticatedHuman{}, false
		}
	}
	pathOrg := r.PathValue("organization_id")
	auth, httpErr := h.sessionAuth.AuthenticateSession(r.Context(), r, h.trustedProxies, pathOrg, requireOrg)
	if httpErr != nil {
		if httpErr.Status == http.StatusNotFound && pathOrg != "" && canonicalUUID(pathOrg) {
			h.logSecurityEvent(r, "security.cross_tenant_probe", http.StatusNotFound, "not_found", nil)
		}
		h.writeError(w, r, httpErr)
		return AuthenticatedHuman{}, false
	}
	if auth.Identity.OrganizationID != "" && h.limiter != nil {
		if allowed, retryAfter := h.limiter.AllowOrganization(auth.Identity.OrganizationID, false); !allowed {
			h.writeError(w, r, tooManyRequests(retryAfter))
			return AuthenticatedHuman{}, false
		}
	}
	setAuthIdentity(r.Context(), auth.Identity)
	w.Header().Set("Cache-Control", "no-store")
	return auth, true
}

func (h *Handler) authenticate(w http.ResponseWriter, r *http.Request) (Identity, apikey.Set, bool) {
	hasAuth := strings.TrimSpace(r.Header.Get("Authorization")) != ""
	hasCookie := h.hasAnySessionCookie(r)
	if hasAuth && hasCookie {
		h.writeError(w, r, unauthorized("ambiguous_credentials", "do not send both Authorization header and session cookie"))
		return Identity{}, apikey.Set{}, false
	}
	if hasCookie {
		if h.limiter != nil {
			if allowed, retryAfter := h.limiter.AllowPreAuth(r); !allowed {
				h.writeError(w, r, tooManyRequests(retryAfter))
				return Identity{}, apikey.Set{}, false
			}
		}
		pathOrg := r.PathValue("organization_id")
		auth, httpErr := h.sessionAuth.AuthenticateSession(r.Context(), r, h.trustedProxies, pathOrg, pathOrg == "")
		if httpErr != nil {
			if httpErr.Status == http.StatusNotFound && pathOrg != "" && canonicalUUID(pathOrg) {
				h.logSecurityEvent(r, "security.cross_tenant_probe", http.StatusNotFound, "not_found", nil)
			}
			h.writeError(w, r, httpErr)
			return Identity{}, apikey.Set{}, false
		}
		if h.limiter != nil {
			if allowed, retryAfter := h.limiter.AllowOrganization(auth.Identity.OrganizationID, false); !allowed {
				h.writeError(w, r, tooManyRequests(retryAfter))
				return Identity{}, apikey.Set{}, false
			}
		}
		setAuthIdentity(r.Context(), auth.Identity)
		w.Header().Set("Cache-Control", "no-store")
		return auth.Identity, auth.Scopes, true
	}

	if h.limiter != nil {
		if allowed, retryAfter := h.limiter.AllowPreAuth(r); !allowed {
			h.writeError(w, r, tooManyRequests(retryAfter))
			return Identity{}, apikey.Set{}, false
		}
	}
	identity, scopes, err := h.auth.Authenticate(r.Context(), r.Header.Get("Authorization"))
	if err != nil {
		h.writeError(w, r, err)
		return Identity{}, apikey.Set{}, false
	}
	if h.limiter != nil {
		isIngest := r.Method == http.MethodPost && r.URL.Path == eventsPath
		if allowed, retryAfter := h.limiter.AllowOrganization(identity.OrganizationID, isIngest); !allowed {
			h.writeError(w, r, tooManyRequests(retryAfter))
			return Identity{}, apikey.Set{}, false
		}
	}
	setAuthIdentity(r.Context(), identity)
	w.Header().Set("Cache-Control", "no-store")
	return identity, scopes, true
}

// sameTenant rejects any path organization that is not the authenticated
// tenant, and any non-canonical (including uppercase) or invalid resource
// identifier, with 404. It never reveals whether another organization owns the
// resource.
func (h *Handler) sameTenant(w http.ResponseWriter, r *http.Request, identity Identity) bool {
	pathOrg := r.PathValue("organization_id")
	if !canonicalUUID(pathOrg) || !canonicalUUID(identity.OrganizationID) || pathOrg != identity.OrganizationID {
		if canonicalUUID(pathOrg) && canonicalUUID(identity.OrganizationID) && pathOrg != identity.OrganizationID {
			h.logSecurityEvent(r, "security.cross_tenant_probe", http.StatusNotFound, "not_found", &identity)
		}
		h.writeError(w, r, notFound())
		return false
	}
	for _, name := range []string{"endpoint_id", "subscription_id"} {
		if value := r.PathValue(name); value != "" {
			if !canonicalUUID(value) {
				h.writeError(w, r, notFound())
				return false
			}
		}
	}
	return true
}

func insufficientScope() *HTTPError {
	return forbidden("insufficient_scope", "the API key does not grant the required scope")
}

func ifMatchHeader(r *http.Request) string {
	values := r.Header.Values("If-Match")
	if len(values) == 0 {
		return ""
	}
	return strings.Join(values, ",")
}

func setETag(w http.ResponseWriter, representation endpoint.Representation, secretEncrypted string) {
	w.Header().Set("ETag", endpoint.QuotedHeader(endpoint.StrongTag(representation, secretEncrypted)))
}

func setOrganizationSubscriptionETag(w http.ResponseWriter, record orgsubscription.Record) {
	w.Header().Set("ETag", endpoint.QuotedHeader(orgsubscription.StrongTag(record.Represent())))
}

func endpointLocation(organizationID, endpointID string) string {
	return "/v1/organizations/" + organizationID + "/endpoints/" + endpointID
}

func subscriptionLocation(organizationID, endpointID, subscriptionID string) string {
	return endpointLocation(organizationID, endpointID) + "/subscriptions/" + subscriptionID
}

type endpointsResponse struct {
	Endpoints  []endpoint.Representation `json:"endpoints"`
	NextCursor string                    `json:"next_cursor,omitempty"`
}

type subscriptionsResponse struct {
	Subscriptions []subscription.Representation `json:"subscriptions"`
	NextCursor    string                        `json:"next_cursor,omitempty"`
}

type organizationSubscriptionsResponse struct {
	Subscriptions []orgsubscription.Representation `json:"subscriptions"`
	NextCursor    string                           `json:"next_cursor,omitempty"`
}

type createEndpointResponse struct {
	endpoint.Representation
	Secret string `json:"secret"`
}

type secretResponse struct {
	Secret string `json:"secret"`
}

type problem struct {
	Type   string `json:"type"`
	Title  string `json:"title"`
	Status int    `json:"status"`
	Detail string `json:"detail"`
	Code   string `json:"code"`
	Field  string `json:"field,omitempty"`
}

func (h *Handler) writeError(w http.ResponseWriter, r *http.Request, err error) {
	var httpErr *HTTPError
	if !errors.As(err, &httpErr) {
		h.logger.ErrorContext(r.Context(), "management request failed",
			"request_id", RequestIDFromContext(r.Context()),
			"method", r.Method, "route", boundedRoutePattern(r), "error_type", fmt.Sprintf("%T", err))
		httpErr = internalError()
	}
	switch httpErr.Status {
	case http.StatusUnauthorized:
		if h.metrics != nil {
			h.metrics.Add(metricAPIAuthFailuresTotal, 1)
		}
		h.logSecurityEvent(r, "security.auth_failed", httpErr.Status, httpErr.Code, nil)
	case http.StatusForbidden:
		h.logSecurityEvent(r, "security.forbidden", httpErr.Status, httpErr.Code, authIdentityFromContext(r.Context()))
	}
	for name, value := range httpErr.Headers {
		w.Header().Set(name, value)
	}
	if httpErr.ETag != "" {
		w.Header().Set("ETag", endpoint.QuotedHeader(httpErr.ETag))
	}
	w.Header().Set("Content-Type", "application/problem+json")
	w.WriteHeader(httpErr.Status)
	_ = json.NewEncoder(w).Encode(problem{
		Type:   "about:blank",
		Title:  http.StatusText(httpErr.Status),
		Status: httpErr.Status,
		Detail: httpErr.Detail,
		Code:   httpErr.Code,
		Field:  httpErr.Field,
	})
}

func writeJSON(w http.ResponseWriter, status int, value any) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(status)
	_ = json.NewEncoder(w).Encode(value)
}

const maxUserAgentBytes = 512

func (h *Handler) requestMeta(r *http.Request) RequestMeta {
	var meta RequestMeta
	if ip, ok := h.clientIP(r); ok {
		meta.IP = &ip
	}
	if agent := truncateUTF8(r.UserAgent(), maxUserAgentBytes); agent != "" {
		meta.UserAgent = &agent
	}
	return meta
}

// truncateUTF8 bounds a string by bytes without splitting a rune.
func truncateUTF8(value string, limit int) string {
	if len(value) <= limit {
		return value
	}
	cut := limit
	for cut > 0 && (value[cut]&0xC0) == 0x80 {
		cut--
	}
	return value[:cut]
}

func decodeEventType(document map[string]json.RawMessage) (string, *HTTPError) {
	for _, key := range slices.Sorted(maps.Keys(document)) {
		if key != "event_type" {
			return "", unknownField(key)
		}
	}
	raw, present := document["event_type"]
	if !present {
		return "", fieldRejection("event_type", "invalid_event_type", "event_type is required")
	}
	var eventType string
	if err := json.Unmarshal(raw, &eventType); err != nil {
		return "", fieldRejection("event_type", "invalid_event_type", "event_type must be a string")
	}
	if !subscription.ValidateEventType(eventType) {
		return "", fieldRejection("event_type", "invalid_event_type",
			"event_type must be 1 to 160 lowercase characters from a-z, 0-9, '_', '.' and '-'")
	}
	return eventType, nil
}
