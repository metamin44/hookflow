package management

import (
	"net/http"
	"strings"
	"time"

	"github.com/metamin44/hookflow/internal/platform/observability"
)

const (
	metricAPIHTTPRequestsTotal          = "hookflow_api_http_requests_total"
	metricAPIHTTPRequestsInFlight       = "hookflow_api_http_requests_in_flight"
	metricAPIHTTPRequestDurationSeconds = "hookflow_api_http_request_duration_seconds"
	metricAPIAuthFailuresTotal          = "hookflow_api_auth_failures_total"
)

var allowedRoutePatterns = map[string]struct{}{
	authLoginPath:                 {},
	authLogoutPath:                {},
	authLogoutAllPath:             {},
	authMePath:                    {},
	authCurrentOrgSwitchPath:      {},
	authSessionsPath:              {},
	authSessionPath:               {},
	authPasswordPath:              {},
	eventsPath:                    {},
	eventPath:                     {},
	orgEventsPath:                 {},
	orgEventPath:                  {},
	deliveriesPath:                {},
	deliveryPath:                  {},
	attemptsPath:                  {},
	retryPath:                     {},
	bulkRetryPath:                 {},
	orgDeliveriesPath:             {},
	orgDeliveryPath:               {},
	orgAttemptsPath:               {},
	orgRetryPath:                  {},
	orgBulkRetryPath:              {},
	endpointsPath:                 {},
	endpointPath:                  {},
	endpointTestPath:              {},
	rotatePath:                    {},
	subscriptionsPath:             {},
	subscriptionPath:              {},
	apiKeysPath:                   {},
	apiKeyPath:                    {},
	organizationSubscriptionPath:  {},
	organizationSubscriptionsPath: {},
	operationsOverviewPath:        {},
	operationsEndpointsPath:       {},
	auditLogsPath:                 {},
	membersPath:                   {},
	memberPath:                    {},
	invitationsPath:               {},
	acceptInvitationURL:           {},
}

type statusResponseWriter struct {
	http.ResponseWriter
	status      int
	wroteHeader bool
}

func (w *statusResponseWriter) WriteHeader(statusCode int) {
	if !w.wroteHeader {
		w.status = statusCode
		w.wroteHeader = true
	}
	w.ResponseWriter.WriteHeader(statusCode)
}

func (w *statusResponseWriter) Write(p []byte) (int, error) {
	if !w.wroteHeader {
		w.status = http.StatusOK
		w.wroteHeader = true
	}
	return w.ResponseWriter.Write(p)
}

func (w *statusResponseWriter) statusCode() int {
	if !w.wroteHeader || w.status == 0 {
		return http.StatusOK
	}
	return w.status
}

func (w *statusResponseWriter) Unwrap() http.ResponseWriter {
	return w.ResponseWriter
}

// SetMetrics attaches the process-local observability registry to the HTTP handler.
func (h *Handler) SetMetrics(metrics *observability.Metrics) {
	if h == nil {
		return
	}
	h.metrics = metrics
	if h.endpointTestLimiter != nil {
		h.endpointTestLimiter.metrics = metrics
	}
	if metrics == nil {
		return
	}
	metrics.Describe(metricAPIHTTPRequestsInFlight, observability.TypeGauge, "Current number of active /v1 HTTP requests.")
	metrics.Describe(metricAPIAuthFailuresTotal, observability.TypeCounter, "Total failed authentication attempts rejected with HTTP 401 on /v1 routes.")
	metrics.Set(metricAPIHTTPRequestsInFlight, 0)
	metrics.Add(metricAPIAuthFailuresTotal, 0)
}

func (h *Handler) recordHTTPMetrics(r *http.Request, status int, duration time.Duration) {
	if h == nil || h.metrics == nil {
		return
	}
	method := normalizeHTTPMethod(r.Method)
	route := normalizeRoutePattern(r)
	statusClass, statusCode := normalizeHTTPStatus(status)
	h.metrics.AddCounter(
		metricAPIHTTPRequestsTotal,
		"Total /v1 HTTP requests served by bounded method, route pattern, status class, and status code.",
		1,
		observability.Label{Name: "method", Value: method},
		observability.Label{Name: "route", Value: route},
		observability.Label{Name: "status_class", Value: statusClass},
		observability.Label{Name: "status_code", Value: statusCode},
	)
	h.metrics.ObserveHistogram(
		metricAPIHTTPRequestDurationSeconds,
		"Latency distribution of /v1 HTTP requests in seconds.",
		duration.Seconds(),
		observability.DefaultHTTPDurationBuckets,
		observability.Label{Name: "method", Value: method},
		observability.Label{Name: "route", Value: route},
	)
}

func normalizeHTTPMethod(method string) string {
	switch method {
	case http.MethodGet, http.MethodPost, http.MethodPut, http.MethodPatch, http.MethodDelete, http.MethodHead, http.MethodOptions:
		return method
	default:
		return "OTHER"
	}
}

func normalizeRoutePattern(r *http.Request) string {
	if r == nil || r.Pattern == "" {
		return "unmatched"
	}
	pattern := r.Pattern
	if idx := strings.IndexByte(pattern, ' '); idx >= 0 {
		pattern = pattern[idx+1:]
	}
	if _, ok := allowedRoutePatterns[pattern]; ok {
		return pattern
	}
	return "unmatched"
}

func normalizeHTTPStatus(status int) (class, code string) {
	switch {
	case status >= 200 && status <= 299:
		class = "2xx"
	case status >= 300 && status <= 399:
		class = "3xx"
	case status >= 400 && status <= 499:
		class = "4xx"
	case status >= 500 && status <= 599:
		class = "5xx"
	default:
		class = "other"
	}
	switch status {
	case http.StatusOK:
		code = "200"
	case http.StatusCreated:
		code = "201"
	case http.StatusAccepted:
		code = "202"
	case http.StatusNoContent:
		code = "204"
	case http.StatusMovedPermanently:
		code = "301"
	case http.StatusFound:
		code = "302"
	case http.StatusNotModified:
		code = "304"
	case http.StatusBadRequest:
		code = "400"
	case http.StatusUnauthorized:
		code = "401"
	case http.StatusForbidden:
		code = "403"
	case http.StatusNotFound:
		code = "404"
	case http.StatusMethodNotAllowed:
		code = "405"
	case http.StatusRequestTimeout:
		code = "408"
	case http.StatusConflict:
		code = "409"
	case http.StatusPreconditionFailed:
		code = "412"
	case http.StatusRequestEntityTooLarge:
		code = "413"
	case http.StatusUnsupportedMediaType:
		code = "415"
	case http.StatusUnprocessableEntity:
		code = "422"
	case http.StatusPreconditionRequired:
		code = "428"
	case http.StatusTooManyRequests:
		code = "429"
	case http.StatusInternalServerError:
		code = "500"
	case http.StatusBadGateway:
		code = "502"
	case http.StatusServiceUnavailable:
		code = "503"
	case http.StatusGatewayTimeout:
		code = "504"
	default:
		code = "other"
	}
	return class, code
}
