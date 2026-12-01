package management

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"time"

	eventapp "github.com/metamin44/hookflow/internal/app/event"
	"github.com/metamin44/hookflow/internal/modules/apikey"
	"github.com/metamin44/hookflow/internal/platform/observability"
)

type blockingAcceptor struct {
	entered chan struct{}
	release chan struct{}
	once    sync.Once
}

func (a *blockingAcceptor) AcceptEvent(context.Context, eventapp.AcceptInput) (eventapp.Result, error) {
	a.once.Do(func() { close(a.entered) })
	<-a.release
	return eventapp.Result{
		EventID:          "019a0000-0000-7000-8000-000000000801",
		DestinationCount: 1,
		ReceivedAt:       time.Date(2026, 12, 1, 15, 0, 0, 0, time.UTC),
	}, nil
}

func TestAPIHTTPMetricsBoundedLabelsInFlightAuthFailuresAndConcurrency(t *testing.T) {
	const (
		orgID      = "019a0000-0000-7000-8000-000000000701"
		foreignOrg = "019a0000-0000-7000-8000-000000000799"
		writeKeyID = "019a0000-0000-7000-8000-000000000711"
		eventID    = "019a0000-0000-7000-8000-000000000721"
		badSecret  = "hf_live_secret_token_never_metric_label"
	)
	writeToken, writeRec := makeAuthRecord(t, writeKeyID, orgID, "writer", []string{apikey.ScopeEventsWrite})
	store := newSecKeyStore(writeRec)
	auth, err := NewAuthenticator(store, apikey.NewVerifier())
	if err != nil {
		t.Fatalf("NewAuthenticator: %v", err)
	}
	auth.SetLastUsedThrottle(0, 0)

	svc, err := NewService(stubDatabase{}, stubProvider{}, 10, discardLogger(), strings.NewReader("rand"))
	if err != nil {
		t.Fatalf("NewService: %v", err)
	}

	// 1. Verify in-flight gauge increments while blocked and decrements to 0 on exit.
	blocker := &blockingAcceptor{
		entered: make(chan struct{}),
		release: make(chan struct{}),
	}
	handler, err := NewHandler(svc, auth, blocker, discardLogger())
	if err != nil {
		t.Fatalf("NewHandler: %v", err)
	}
	metrics := observability.New()
	handler.SetMetrics(metrics)

	inFlightDone := make(chan int, 1)
	go func() {
		req := httptest.NewRequest(http.MethodPost, eventsPath, strings.NewReader(`{"event_type":"order.created","payload":{"n":1}}`))
		req.RemoteAddr = "198.51.100.10:1234"
		req.Header.Set("Authorization", "Bearer "+writeToken)
		req.Header.Set("Idempotency-Key", "m-inflight-1")
		req.Header.Set(RequestIDHeader, "req-inflight-1")
		rec := httptest.NewRecorder()
		handler.ServeHTTP(rec, req)
		inFlightDone <- rec.Code
	}()

	<-blocker.entered
	if got := metrics.Get(metricAPIHTTPRequestsInFlight); got != 1 {
		close(blocker.release)
		t.Fatalf("in-flight gauge during active request = %d, want 1", got)
	}
	close(blocker.release)
	if code := <-inFlightDone; code != http.StatusAccepted {
		t.Fatalf("in-flight request status = %d, want 202", code)
	}
	if got := metrics.Get(metricAPIHTTPRequestsInFlight); got != 0 {
		t.Fatalf("in-flight gauge after request completion = %d, want 0", got)
	}

	// 2. Drive 401, 404 unknown raw path, cross-tenant 404, 405, and non-standard method.
	errAcceptor := &stubAcceptor{err: errors.New("raw-internal-secret-err-string")}
	h2, err := NewHandler(svc, auth, errAcceptor, discardLogger())
	if err != nil {
		t.Fatalf("NewHandler 2: %v", err)
	}
	h2.SetMetrics(metrics)

	doReq := func(method, target, token, idemKey string) *httptest.ResponseRecorder {
		var body strings.Reader
		if method == http.MethodPost {
			body = *strings.NewReader(`{"event_type":"order.created","payload":{"n":2}}`)
		}
		req := httptest.NewRequest(method, target, &body)
		req.RemoteAddr = "198.51.100.11:2222"
		if token != "" {
			req.Header.Set("Authorization", "Bearer "+token)
		}
		if idemKey != "" {
			req.Header.Set("Idempotency-Key", idemKey)
		}
		rec := httptest.NewRecorder()
		h2.ServeHTTP(rec, req)
		return rec
	}

	if code := doReq(http.MethodGet, "/v1/events/"+eventID, badSecret, "").Code; code != http.StatusUnauthorized {
		t.Fatalf("401 status = %d", code)
	}
	if code := doReq(http.MethodGet, "/v1/untrusted/raw/attacker-path-999", "", "").Code; code != http.StatusNotFound {
		t.Fatalf("404 status = %d", code)
	}
	if code := doReq(http.MethodGet, "/v1/organizations/"+foreignOrg+"/endpoints", "", "").Code; code != http.StatusUnauthorized {
		t.Fatalf("unauthed org endpoints status = %d", code)
	}
	if code := doReq("CUSTOM_METHOD", "/v1/events", "", "").Code; code != http.StatusMethodNotAllowed {
		t.Fatalf("custom method status = %d, want 405", code)
	}
	if code := doReq(http.MethodDelete, "/v1/events", "", "").Code; code != http.StatusMethodNotAllowed {
		t.Fatalf("405 status = %d", code)
	}
	if code := doReq(http.MethodPost, "/v1/events", writeToken, "m-500").Code; code != http.StatusInternalServerError {
		t.Fatalf("500 status = %d", code)
	}

	// Verify Batch 1 X-Request-Id header remains active alongside HTTP metrics.
	recHeaders := doReq(http.MethodGet, "/v1/events", "", "")
	if gotReqID := recHeaders.Header().Get(RequestIDHeader); !ValidRequestID(gotReqID) {
		t.Fatalf("missing/invalid %s with metrics enabled: %q", RequestIDHeader, gotReqID)
	}

	scrape := func() string {
		rec := httptest.NewRecorder()
		metrics.Handler().ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/metrics", nil))
		if rec.Code != http.StatusOK {
			t.Fatalf("/metrics status = %d", rec.Code)
		}
		return rec.Body.String()
	}
	body := scrape()

	for _, want := range []string{
		`hookflow_api_auth_failures_total 3`,
		`hookflow_api_http_requests_total{method="POST",route="/v1/events",status_class="2xx",status_code="202"} 1`,
		`hookflow_api_http_requests_total{method="POST",route="/v1/events",status_class="5xx",status_code="500"} 1`,
		`hookflow_api_http_requests_total{method="GET",route="/v1/events/{event_id}",status_class="4xx",status_code="401"} 1`,
		`hookflow_api_http_requests_total{method="GET",route="unmatched",status_class="4xx",status_code="404"} 1`,
		`hookflow_api_http_requests_total{method="OTHER",route="/v1/events",status_class="4xx",status_code="405"} 1`,
		`hookflow_api_http_requests_total{method="DELETE",route="/v1/events",status_class="4xx",status_code="405"} 1`,
		`hookflow_api_http_request_duration_seconds_bucket{method="POST",route="/v1/events",le="+Inf"} 2`,
	} {
		if !strings.Contains(body, want) {
			t.Fatalf("API metrics missing %q:\n%s", want, body)
		}
	}

	// Verify unbounded raw paths, UUIDs, custom methods, credentials, and raw error strings NEVER become labels.
	for _, forbidden := range []string{
		eventID, foreignOrg, writeKeyID, writeToken, badSecret,
		"attacker-path-999", "CUSTOM_METHOD", "raw-internal-secret-err-string", "req-inflight-1",
	} {
		if strings.Contains(body, forbidden) {
			t.Fatalf("unbounded/sensitive string %q leaked into /metrics:\n%s", forbidden, body)
		}
	}

	// 3. Concurrent HTTP requests + concurrent /metrics scrapes under -race.
	var wg sync.WaitGroup
	for g := 0; g < 6; g++ {
		wg.Add(1)
		go func(worker int) {
			defer wg.Done()
			for i := 0; i < 20; i++ {
				_ = doReq(http.MethodGet, fmt.Sprintf("/v1/unmatched-%d-%d", worker, i), "", "")
				_ = scrape()
			}
		}(g)
	}
	wg.Wait()
	if got := metrics.Get(metricAPIHTTPRequestsInFlight); got != 0 {
		t.Fatalf("in-flight gauge after concurrent run = %d, want 0", got)
	}
}

type panickingAcceptor struct{}

func (panickingAcceptor) AcceptEvent(context.Context, eventapp.AcceptInput) (eventapp.Result, error) {
	panic("boom-in-acceptor")
}

func TestAPIHTTPMetricsRecords500OnPanicAndPropagatesPanic(t *testing.T) {
	const (
		orgID      = "019a0000-0000-7000-8000-000000000811"
		writeKeyID = "019a0000-0000-7000-8000-000000000812"
	)
	writeToken, writeRec := makeAuthRecord(t, writeKeyID, orgID, "panic-writer", []string{apikey.ScopeEventsWrite})
	auth, err := NewAuthenticator(newSecKeyStore(writeRec), apikey.NewVerifier())
	if err != nil {
		t.Fatalf("NewAuthenticator: %v", err)
	}
	auth.SetLastUsedThrottle(0, 0)

	svc, err := NewService(stubDatabase{}, stubProvider{}, 10, discardLogger(), strings.NewReader("rand"))
	if err != nil {
		t.Fatalf("NewService: %v", err)
	}
	handler, err := NewHandler(svc, auth, panickingAcceptor{}, discardLogger())
	if err != nil {
		t.Fatalf("NewHandler: %v", err)
	}
	metrics := observability.New()
	handler.SetMetrics(metrics)

	req := httptest.NewRequest(http.MethodPost, eventsPath, strings.NewReader(`{"event_type":"order.created","payload":{"panic":true}}`))
	req.RemoteAddr = "198.51.100.88:4444"
	req.Header.Set("Authorization", "Bearer "+writeToken)
	req.Header.Set("Idempotency-Key", "panic-idem-1")
	rec := httptest.NewRecorder()

	var caught any
	func() {
		defer func() { caught = recover() }()
		handler.ServeHTTP(rec, req)
	}()

	if caught != "boom-in-acceptor" {
		t.Fatalf("recovered panic = %v, want %q", caught, "boom-in-acceptor")
	}
	if got := metrics.Get(metricAPIHTTPRequestsInFlight); got != 0 {
		t.Fatalf("in-flight gauge after panic = %d, want 0", got)
	}

	scrapeRec := httptest.NewRecorder()
	metrics.Handler().ServeHTTP(scrapeRec, httptest.NewRequest(http.MethodGet, "/metrics", nil))
	body := scrapeRec.Body.String()
	for _, want := range []string{
		`hookflow_api_http_requests_total{method="POST",route="/v1/events",status_class="5xx",status_code="500"} 1`,
		`hookflow_api_http_request_duration_seconds_count{method="POST",route="/v1/events"} 1`,
	} {
		if !strings.Contains(body, want) {
			t.Fatalf("panic metrics missing %q:\n%s", want, body)
		}
	}
	if strings.Contains(body, `status_code="200"`) {
		t.Fatalf("panic was misclassified as 200:\n%s", body)
	}
}
