package hookflow

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"
)

const (
	testOrgID      = "019372a0-4c6a-7000-8000-000000000001"
	testEndpointID = "019372a0-4c6a-7000-8000-000000000002"
	testSubID      = "019372a0-4c6a-7000-8000-000000000003"
	testEventID    = "019372a0-4c6a-7000-8000-000000000004"
	testDeliveryID = "019372a0-4c6a-7000-8000-000000000005"
	testAPIKey     = "aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa"
)

func newTestClient(t *testing.T, handler http.HandlerFunc, opts ...ClientOption) *Client {
	t.Helper()
	srv := httptest.NewServer(handler)
	t.Cleanup(srv.Close)
	client, err := NewClient(srv.URL, testAPIKey, opts...)
	if err != nil {
		t.Fatalf("NewClient: %v", err)
	}
	return client
}

func writeProblem(w http.ResponseWriter, status int, code, detail, field string) {
	w.Header().Set("Content-Type", "application/problem+json")
	w.WriteHeader(status)
	_ = json.NewEncoder(w).Encode(map[string]any{
		"type":   "about:blank",
		"title":  http.StatusText(status),
		"status": status,
		"detail": detail,
		"code":   code,
		"field":  field,
	})
}

func TestClientConstructorValidationAndRedaction(t *testing.T) {
	badURLs := []string{"", "ftp://example.com", "https://user:pass@example.com", "https://example.com#frag", "https://example.com?x=1", "/relative"}
	for _, u := range badURLs {
		if _, err := NewClient(u, testAPIKey); !errors.Is(err, ErrInvalidBaseURL) {
			t.Fatalf("NewClient(%q) err = %v, want %v", u, err, ErrInvalidBaseURL)
		}
	}
	for _, key := range []string{"", "bad key", "bad\nkey"} {
		if _, err := NewClient("http://127.0.0.1:8080", key); !errors.Is(err, ErrMissingAPIKey) {
			t.Fatalf("NewClient(key=%q) err = %v, want %v", key, err, ErrMissingAPIKey)
		}
	}
	if _, err := NewClient("http://127.0.0.1:8080", testAPIKey, WithMaxResponseBytes(0)); !errors.Is(err, ErrInvalidOption) {
		t.Fatalf("zero max response bytes err = %v", err)
	}
	if _, err := NewClient("http://127.0.0.1:8080", testAPIKey, WithGETRetryPolicy(RetryPolicy{MaxRetries: -1})); !errors.Is(err, ErrInvalidOption) {
		t.Fatalf("negative MaxRetries err = %v", err)
	}

	client, err := NewClient("http://127.0.0.1:8080/", testAPIKey)
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(fmt.Sprint(client), testAPIKey) || strings.Contains(fmt.Sprintf("%#v", client), testAPIKey) {
		t.Fatal("Client formatting exposed API key")
	}
}

func TestHealthOperationsOmitAuthorization(t *testing.T) {
	client := newTestClient(t, func(w http.ResponseWriter, r *http.Request) {
		if auth := r.Header.Get("Authorization"); auth != "" {
			t.Errorf("health probe %s sent Authorization header", r.URL.Path)
		}
		switch r.URL.Path {
		case "/health/live":
			w.Header().Set("Content-Type", "application/json; charset=utf-8")
			_, _ = w.Write([]byte(`{"status":"ok"}`))
		case "/health/ready":
			w.Header().Set("Content-Type", "application/json; charset=utf-8")
			w.WriteHeader(http.StatusServiceUnavailable)
			_, _ = w.Write([]byte(`{"status":"unavailable"}`))
		default:
			t.Fatalf("unexpected path %s", r.URL.Path)
		}
	})

	live, err := client.HealthLive(context.Background())
	if err != nil {
		t.Fatalf("HealthLive: %v", err)
	}
	if live.Status != "ok" {
		t.Fatalf("live.Status = %q, want ok", live.Status)
	}

	_, err = client.HealthReady(context.Background())
	apiErr, ok := AsAPIError(err)
	if !ok || apiErr.StatusCode != http.StatusServiceUnavailable || apiErr.Code != "unavailable" {
		t.Fatalf("HealthReady 503 err = %#v", err)
	}
}

func TestIngestEventIdempotencyAndReplay(t *testing.T) {
	var seenKeys []string
	var calls int
	client := newTestClient(t, func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodPost || r.URL.Path != "/v1/events" {
			t.Fatalf("unexpected %s %s", r.Method, r.URL.Path)
		}
		if r.Header.Get("Authorization") != "Bearer "+testAPIKey {
			t.Fatalf("missing bearer token")
		}
		seenKeys = append(seenKeys, r.Header.Get("Idempotency-Key"))
		var doc map[string]any
		if err := json.NewDecoder(r.Body).Decode(&doc); err != nil {
			t.Fatalf("decode body: %v", err)
		}
		if doc["event_type"] != "order.created" {
			t.Fatalf("event_type = %v", doc["event_type"])
		}
		calls++
		if calls == 2 {
			w.Header().Set("HookFlow-Idempotent-Replay", "true")
		}
		w.WriteHeader(http.StatusAccepted)
		_, _ = w.Write([]byte(`{"event_id":"` + testEventID + `","destination_count":2,"received_at":"2026-11-28T10:00:00Z"}`))
	})

	// Missing or invalid idempotency key fails client-side without calling server.
	if _, err := client.IngestEvent(context.Background(), IngestEventRequest{
		IdempotencyKey: "",
		EventType:      "order.created",
		Payload:        map[string]any{"order_id": "ord_1"},
	}); !errors.Is(err, ErrInvalidIdempotencyKey) {
		t.Fatalf("empty key err = %v, want %v", err, ErrInvalidIdempotencyKey)
	}
	if _, err := client.IngestEvent(context.Background(), IngestEventRequest{
		IdempotencyKey: "bad\nkey",
		EventType:      "order.created",
		Payload:        map[string]any{"order_id": "ord_1"},
	}); !errors.Is(err, ErrInvalidIdempotencyKey) {
		t.Fatalf("control-char key err = %v, want %v", err, ErrInvalidIdempotencyKey)
	}
	if _, err := client.IngestEvent(context.Background(), IngestEventRequest{
		IdempotencyKey: "idem-non-obj",
		EventType:      "order.created",
		Payload:        []string{"not-an-object"},
	}); !errors.Is(err, ErrInvalidRequest) {
		t.Fatalf("non-object payload err = %v, want %v", err, ErrInvalidRequest)
	}
	if calls != 0 {
		t.Fatalf("validation failure still hit server (%d calls)", calls)
	}

	req := IngestEventRequest{
		IdempotencyKey: "order-created-ord_1",
		EventType:      "order.created",
		Payload:        map[string]any{"order_id": "ord_1"},
	}
	first, err := client.IngestEvent(context.Background(), req)
	if err != nil {
		t.Fatalf("first IngestEvent: %v", err)
	}
	if first.EventID != testEventID || first.DestinationCount != 2 || first.Replayed {
		t.Fatalf("unexpected first result: %+v", first)
	}

	second, err := client.IngestEvent(context.Background(), req)
	if err != nil {
		t.Fatalf("replay IngestEvent: %v", err)
	}
	if !second.Replayed || second.EventID != testEventID {
		t.Fatalf("unexpected replay result: %+v", second)
	}
	if len(seenKeys) != 2 || seenKeys[0] != "order-created-ord_1" || seenKeys[1] != "order-created-ord_1" {
		t.Fatalf("idempotency keys mutated: %v", seenKeys)
	}
}

func TestEndpointsLifecycleETagAndTriStatePatch(t *testing.T) {
	var patchBodies []string
	var lastIfMatch string

	client := newTestClient(t, func(w http.ResponseWriter, r *http.Request) {
		switch {
		case r.Method == http.MethodPost && r.URL.Path == "/v1/organizations/"+testOrgID+"/endpoints":
			w.Header().Set("ETag", `"hf1-tag1"`)
			w.Header().Set("Location", "/v1/organizations/"+testOrgID+"/endpoints/"+testEndpointID)
			w.WriteHeader(http.StatusCreated)
			_, _ = w.Write([]byte(`{"id":"` + testEndpointID + `","name":"orders","description":"main","url":"https://hooks.example.com/in","status":"active","signing_scheme":"hmac_sha256","http_headers":{"x-tenant":"acme"},"secret":"whsec_AAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAA="}`))
		case r.Method == http.MethodGet && r.URL.Path == "/v1/organizations/"+testOrgID+"/endpoints":
			_, _ = w.Write([]byte(`{"endpoints":[{"id":"` + testEndpointID + `","name":"orders","description":"main","url":"https://hooks.example.com/in","status":"active","signing_scheme":"hmac_sha256","http_headers":{}}]}`))
		case r.Method == http.MethodGet && r.URL.Path == "/v1/organizations/"+testOrgID+"/endpoints/"+testEndpointID:
			w.Header().Set("ETag", `"hf1-tag1"`)
			_, _ = w.Write([]byte(`{"id":"` + testEndpointID + `","name":"orders","description":"main","url":"https://hooks.example.com/in","status":"active","signing_scheme":"hmac_sha256","http_headers":{}}`))
		case r.Method == http.MethodPatch && r.URL.Path == "/v1/organizations/"+testOrgID+"/endpoints/"+testEndpointID:
			lastIfMatch = r.Header.Get("If-Match")
			raw, _ := io.ReadAll(r.Body)
			patchBodies = append(patchBodies, string(raw))
			if lastIfMatch == `"hf1-stale"` {
				w.Header().Set("ETag", `"hf1-current"`)
				writeProblem(w, http.StatusPreconditionFailed, "precondition_failed", "stale etag", "")
				return
			}
			w.Header().Set("ETag", `"hf1-tag2"`)
			_, _ = w.Write([]byte(`{"id":"` + testEndpointID + `","name":"orders-v2","description":null,"url":"https://hooks.example.com/in","status":"paused","signing_scheme":"hmac_sha256","http_headers":{}}`))
		case r.Method == http.MethodPost && r.URL.Path == "/v1/organizations/"+testOrgID+"/endpoints/"+testEndpointID+"/secret/rotate":
			if r.Header.Get("If-Match") != `"hf1-tag2"` {
				writeProblem(w, http.StatusPreconditionRequired, "precondition_required", "missing if-match", "")
				return
			}
			w.Header().Set("ETag", `"hf1-tag3"`)
			_, _ = w.Write([]byte(`{"secret":"whsec_BBBBBBBBBBBBBBBBBBBBBBBBBBBBBBBBBBBBBBBBBBB="}`))
		case r.Method == http.MethodDelete && r.URL.Path == "/v1/organizations/"+testOrgID+"/endpoints/"+testEndpointID:
			w.WriteHeader(http.StatusNoContent)
		default:
			t.Fatalf("unexpected %s %s", r.Method, r.URL.Path)
		}
	})

	ctx := context.Background()
	desc := "main"
	created, err := client.CreateEndpoint(ctx, testOrgID, CreateEndpointRequest{
		Name:        "orders",
		Description: &desc,
		URL:         "https://hooks.example.com/in",
		HTTPHeaders: map[string]string{"x-tenant": "acme"},
	})
	if err != nil {
		t.Fatalf("CreateEndpoint: %v", err)
	}
	if created.ETag != `"hf1-tag1"` || created.Secret == "" || created.Location == "" {
		t.Fatalf("CreateEndpoint meta mismatch: %+v", created)
	}

	listed, err := client.ListEndpoints(ctx, testOrgID)
	if err != nil || len(listed.Endpoints) != 1 {
		t.Fatalf("ListEndpoints: %v %+v", err, listed)
	}

	fetched, err := client.GetEndpoint(ctx, testOrgID, testEndpointID)
	if err != nil || fetched.ETag != `"hf1-tag1"` {
		t.Fatalf("GetEndpoint: %v %+v", err, fetched)
	}

	// Verify tri-state PATCH: Name set, Description explicitly null, HTTPHeaders cleared to {}, URL omitted.
	patched, err := client.PatchEndpoint(ctx, testOrgID, testEndpointID, fetched.ETag, PatchEndpointRequest{
		Name:        Value("orders-v2"),
		Description: Null[string](),
		HTTPHeaders: Value(map[string]string{}),
		Status:      Value(EndpointStatusPaused),
	})
	if err != nil {
		t.Fatalf("PatchEndpoint: %v", err)
	}
	if patched.ETag != `"hf1-tag2"` || patched.Description != nil {
		t.Fatalf("PatchEndpoint result mismatch: %+v", patched)
	}
	var sent map[string]any
	if err := json.Unmarshal([]byte(patchBodies[0]), &sent); err != nil {
		t.Fatalf("decode patch body: %v", err)
	}
	if _, hasURL := sent["url"]; hasURL {
		t.Fatalf("omitted url was serialized: %s", patchBodies[0])
	}
	val, hasDesc := sent["description"]
	if !hasDesc || val != nil {
		t.Fatalf("description should be explicit JSON null, got %s", patchBodies[0])
	}
	if hdrs, ok := sent["http_headers"].(map[string]any); !ok || len(hdrs) != 0 {
		t.Fatalf("http_headers should be empty object {}, got %s", patchBodies[0])
	}

	// Verify 412 captures current ETag on APIError.
	_, err = client.PatchEndpoint(ctx, testOrgID, testEndpointID, `"hf1-stale"`, PatchEndpointRequest{Name: Value("x")})
	if !IsPreconditionFailed(err) {
		t.Fatalf("expected 412, got %v", err)
	}
	apiErr, _ := AsAPIError(err)
	if apiErr.ETag != `"hf1-current"` {
		t.Fatalf("412 ETag = %q, want %q", apiErr.ETag, `"hf1-current"`)
	}

	rotated, err := client.RotateEndpointSecret(ctx, testOrgID, testEndpointID, patched.ETag)
	if err != nil || rotated.ETag != `"hf1-tag3"` || !strings.HasPrefix(rotated.Secret, "whsec_") {
		t.Fatalf("RotateEndpointSecret: %v %+v", err, rotated)
	}

	if err := client.DeleteEndpoint(ctx, testOrgID, testEndpointID); err != nil {
		t.Fatalf("DeleteEndpoint: %v", err)
	}
}

func TestEndpointSubscriptionsBillingAndOperations(t *testing.T) {
	var subCalls int
	var billingPutCalls int

	client := newTestClient(t, func(w http.ResponseWriter, r *http.Request) {
		switch {
		case r.Method == http.MethodGet && r.URL.Path == "/v1/organizations/"+testOrgID+"/endpoints/"+testEndpointID+"/subscriptions":
			_, _ = w.Write([]byte(`{"subscriptions":[{"id":"` + testSubID + `","endpoint_id":"` + testEndpointID + `","event_type":"order.created","is_active":true}]}`))
		case r.Method == http.MethodPost && r.URL.Path == "/v1/organizations/"+testOrgID+"/endpoints/"+testEndpointID+"/subscriptions":
			subCalls++
			if subCalls == 1 {
				w.Header().Set("Location", "/v1/organizations/"+testOrgID+"/endpoints/"+testEndpointID+"/subscriptions/"+testSubID)
				w.WriteHeader(http.StatusCreated)
			} else {
				w.WriteHeader(http.StatusOK)
			}
			_, _ = w.Write([]byte(`{"id":"` + testSubID + `","endpoint_id":"` + testEndpointID + `","event_type":"order.created","is_active":true}`))
		case r.Method == http.MethodDelete && r.URL.Path == "/v1/organizations/"+testOrgID+"/endpoints/"+testEndpointID+"/subscriptions/"+testSubID:
			w.WriteHeader(http.StatusOK)
			_, _ = w.Write([]byte(`{"id":"` + testSubID + `","endpoint_id":"` + testEndpointID + `","event_type":"order.created","is_active":false}`))
		case r.Method == http.MethodPut && r.URL.Path == "/v1/organizations/"+testOrgID+"/subscription":
			billingPutCalls++
			if billingPutCalls == 1 {
				if r.Header.Get("If-Match") != "" {
					t.Errorf("first PUT unexpectedly sent If-Match")
				}
				w.Header().Set("ETag", `"hf1-sub1"`)
				w.Header().Set("Location", "/v1/organizations/"+testOrgID+"/subscription")
				w.WriteHeader(http.StatusCreated)
			} else {
				if r.Header.Get("If-Match") != `"hf1-sub1"` {
					t.Errorf("second PUT If-Match = %q", r.Header.Get("If-Match"))
				}
				w.Header().Set("ETag", `"hf1-sub2"`)
				w.WriteHeader(http.StatusOK)
			}
			_, _ = w.Write([]byte(`{"id":"` + testSubID + `","plan":"pro","status":"active","current_period_start":null,"current_period_end":null,"trial_ends_at":null,"canceled_at":null,"created_at":"2026-11-28T10:00:00Z","updated_at":"2026-11-28T10:00:00Z"}`))
		case r.Method == http.MethodGet && r.URL.Path == "/v1/organizations/"+testOrgID+"/subscription":
			w.Header().Set("ETag", `"hf1-sub2"`)
			_, _ = w.Write([]byte(`{"id":"` + testSubID + `","plan":"pro","status":"active","current_period_start":null,"current_period_end":null,"trial_ends_at":null,"canceled_at":null,"created_at":"2026-11-28T10:00:00Z","updated_at":"2026-11-28T10:00:00Z"}`))
		case r.Method == http.MethodDelete && r.URL.Path == "/v1/organizations/"+testOrgID+"/subscription":
			w.Header().Set("ETag", `"hf1-sub3"`)
			_, _ = w.Write([]byte(`{"id":"` + testSubID + `","plan":"pro","status":"canceled","current_period_start":null,"current_period_end":null,"trial_ends_at":null,"canceled_at":"2026-11-28T11:00:00Z","created_at":"2026-11-28T10:00:00Z","updated_at":"2026-11-28T11:00:00Z"}`))
		case r.Method == http.MethodGet && r.URL.Path == "/v1/organizations/"+testOrgID+"/subscriptions":
			_, _ = w.Write([]byte(`{"subscriptions":[{"id":"` + testSubID + `","plan":"pro","status":"canceled","current_period_start":null,"current_period_end":null,"trial_ends_at":null,"canceled_at":"2026-11-28T11:00:00Z","created_at":"2026-11-28T10:00:00Z","updated_at":"2026-11-28T11:00:00Z"}]}`))
		case r.Method == http.MethodGet && r.URL.Path == "/v1/organizations/"+testOrgID+"/operations/overview":
			if r.URL.Query().Get("window") != "7d" {
				t.Errorf("window = %q, want 7d", r.URL.Query().Get("window"))
			}
			_, _ = w.Write([]byte(`{"window":{"from":"2026-11-21T10:00:00Z","to":"2026-11-28T10:00:00Z","seconds":604800},"previous_window":{"from":"2026-11-14T10:00:00Z","to":"2026-11-21T10:00:00Z","seconds":604800},"events_accepted":10,"deliveries":{"total":10,"initial":9,"retry":1,"pending":0,"retrying":0,"succeeded":9,"failed":1,"expired":0,"terminal":10,"success_rate":0.9},"previous_deliveries":{"total":0,"initial":0,"retry":0,"pending":0,"retrying":0,"succeeded":0,"failed":0,"expired":0,"terminal":0,"success_rate":null},"latency":{"attempts":10,"avg_ms":42.5,"p95_ms":95.0,"sampled":false},"previous_latency":{"attempts":0,"avg_ms":0,"p95_ms":0,"sampled":false},"retries":{"generations":1,"succeeded":1,"failed":0,"expired":0,"in_progress":0,"terminal":1,"success_rate":1},"observed_at":"2026-11-28T10:00:00Z"}`))
		case r.Method == http.MethodGet && r.URL.Path == "/v1/organizations/"+testOrgID+"/operations/endpoints":
			if r.URL.Query().Get("window") != "24h" || r.URL.Query().Get("limit") != "10" {
				t.Errorf("unexpected query %s", r.URL.RawQuery)
			}
			_, _ = w.Write([]byte(`{"window":{"from":"2026-11-27T10:00:00Z","to":"2026-11-28T10:00:00Z","seconds":86400},"endpoints":[{"endpoint_id":"` + testEndpointID + `","name":"orders","status":"active","deliveries":10,"succeeded":9,"failed":1,"expired":0,"in_progress":0,"terminal":10,"success_rate":0.9,"consecutive_failures":0,"streak_capped":false}],"limit":10,"truncated":false,"observed_at":"2026-11-28T10:00:00Z"}`))
		default:
			t.Fatalf("unexpected %s %s", r.Method, r.URL.Path)
		}
	})

	ctx := context.Background()
	sub1, err := client.CreateEndpointSubscription(ctx, testOrgID, testEndpointID, "order.created")
	if err != nil || !sub1.Created || sub1.Location == "" {
		t.Fatalf("CreateEndpointSubscription create: %v %+v", err, sub1)
	}
	sub2, err := client.CreateEndpointSubscription(ctx, testOrgID, testEndpointID, "order.created")
	if err != nil || sub2.Created {
		t.Fatalf("CreateEndpointSubscription reactivate: %v %+v", err, sub2)
	}
	subs, err := client.ListEndpointSubscriptions(ctx, testOrgID, testEndpointID)
	if err != nil || len(subs.Subscriptions) != 1 {
		t.Fatalf("ListEndpointSubscriptions: %v %+v", err, subs)
	}
	deact, err := client.DeactivateEndpointSubscription(ctx, testOrgID, testEndpointID, testSubID)
	if err != nil || deact.IsActive {
		t.Fatalf("DeactivateEndpointSubscription: %v %+v", err, deact)
	}

	bCreate, err := client.PutOrganizationSubscription(ctx, testOrgID, PutOrganizationSubscriptionRequest{
		Plan: PlanPro, Status: OrgSubscriptionStatusActive,
	}, "")
	if err != nil || !bCreate.Created || bCreate.ETag != `"hf1-sub1"` {
		t.Fatalf("PutOrganizationSubscription create: %v %+v", err, bCreate)
	}
	bUpdate, err := client.PutOrganizationSubscription(ctx, testOrgID, PutOrganizationSubscriptionRequest{
		Plan: PlanPro, Status: OrgSubscriptionStatusPastDue,
	}, bCreate.ETag)
	if err != nil || bUpdate.Created || bUpdate.ETag != `"hf1-sub2"` {
		t.Fatalf("PutOrganizationSubscription update: %v %+v", err, bUpdate)
	}
	bGet, err := client.GetOrganizationSubscription(ctx, testOrgID)
	if err != nil || bGet.ETag != `"hf1-sub2"` {
		t.Fatalf("GetOrganizationSubscription: %v %+v", err, bGet)
	}
	bCancel, err := client.CancelOrganizationSubscription(ctx, testOrgID)
	if err != nil || bCancel.Status != OrgSubscriptionStatusCanceled {
		t.Fatalf("CancelOrganizationSubscription: %v %+v", err, bCancel)
	}
	bList, err := client.ListOrganizationSubscriptions(ctx, testOrgID)
	if err != nil || len(bList.Subscriptions) != 1 {
		t.Fatalf("ListOrganizationSubscriptions: %v %+v", err, bList)
	}

	overview, err := client.GetOperationalOverview(ctx, testOrgID, &OperationalOverviewOptions{Window: OperationWindow7D})
	if err != nil || overview.EventsAccepted != 10 || overview.Deliveries.SuccessRate == nil || *overview.Deliveries.SuccessRate != 0.9 {
		t.Fatalf("GetOperationalOverview: %v %+v", err, overview)
	}
	epHealth, err := client.GetOperationalEndpointHealth(ctx, testOrgID, &OperationalEndpointHealthOptions{Window: OperationWindow24H, Limit: 10})
	if err != nil || len(epHealth.Endpoints) != 1 || epHealth.Limit != 10 {
		t.Fatalf("GetOperationalEndpointHealth: %v %+v", err, epHealth)
	}
}

func TestHistoryPaginationIteratorsAndManualRetry(t *testing.T) {
	var retryCalls int
	client := newTestClient(t, func(w http.ResponseWriter, r *http.Request) {
		switch {
		case r.Method == http.MethodGet && r.URL.Path == "/v1/events":
			if r.URL.Query().Get("cursor") == "" {
				_, _ = w.Write([]byte(`{"events":[{"id":"` + testEventID + `","type":"order.created","received_at":"2026-11-28T10:00:00Z","created_at":"2026-11-28T10:00:00Z","delivery_summary":{"total":1,"initial_total":1,"retry_total":0,"pending":0,"retrying":0,"succeeded":1,"failed":0,"expired":0}}],"next_cursor":"cur_ev_2"}`))
			} else {
				_, _ = w.Write([]byte(`{"events":[{"id":"019372a0-4c6a-7000-8000-000000000099","type":"order.created","received_at":"2026-11-28T09:00:00Z","created_at":"2026-11-28T09:00:00Z","delivery_summary":{"total":0,"initial_total":0,"retry_total":0,"pending":0,"retrying":0,"succeeded":0,"failed":0,"expired":0}}]}`))
			}
		case r.Method == http.MethodGet && r.URL.Path == "/v1/events/"+testEventID:
			_, _ = w.Write([]byte(`{"id":"` + testEventID + `","type":"order.created","received_at":"2026-11-28T10:00:00Z","created_at":"2026-11-28T10:00:00Z","delivery_summary":{"total":1,"initial_total":1,"retry_total":0,"pending":0,"retrying":0,"succeeded":0,"failed":1,"expired":0},"payload":{"order_id":"ord_1"},"destination_count":1,"deliveries":[]}`))
		case r.Method == http.MethodGet && r.URL.Path == "/v1/deliveries":
			if r.URL.Query().Get("cursor") == "" {
				_, _ = w.Write([]byte(`{"deliveries":[{"id":"` + testDeliveryID + `","event_id":"` + testEventID + `","endpoint_id":"` + testEndpointID + `","state":"failed","attempt_count":1,"in_progress":false,"generation":1,"parent_delivery_id":null,"created_at":"2026-11-28T10:00:00Z","next_attempt_at":null,"last_attempt_at":"2026-11-28T10:00:01Z","completed_at":"2026-11-28T10:00:01Z","last_response_status":500}],"next_cursor":"cur_del_2"}`))
			} else {
				_, _ = w.Write([]byte(`{"deliveries":[{"id":"019372a0-4c6a-7000-8000-000000000098","event_id":"` + testEventID + `","endpoint_id":"` + testEndpointID + `","state":"succeeded","attempt_count":1,"in_progress":false,"generation":2,"parent_delivery_id":"` + testDeliveryID + `","created_at":"2026-11-28T10:05:00Z","next_attempt_at":null,"last_attempt_at":"2026-11-28T10:05:01Z","completed_at":"2026-11-28T10:05:01Z","last_response_status":200}]}`))
			}
		case r.Method == http.MethodGet && r.URL.Path == "/v1/deliveries/"+testDeliveryID:
			_, _ = w.Write([]byte(`{"id":"` + testDeliveryID + `","event_id":"` + testEventID + `","endpoint_id":"` + testEndpointID + `","state":"failed","attempt_count":1,"in_progress":false,"generation":1,"parent_delivery_id":null,"created_at":"2026-11-28T10:00:00Z","next_attempt_at":null,"last_attempt_at":"2026-11-28T10:00:01Z","completed_at":"2026-11-28T10:00:01Z","last_response_status":500,"event_type":"order.created","updated_at":"2026-11-28T10:00:01Z"}`))
		case r.Method == http.MethodGet && r.URL.Path == "/v1/deliveries/"+testDeliveryID+"/attempts":
			if r.URL.Query().Get("cursor") == "" {
				_, _ = w.Write([]byte(`{"attempts":[{"attempt_number":1,"outcome":"retryable_failure","response_status":500,"error_class":"http_status","error_message":"HTTP endpoint returned a retryable status","duration_ms":120,"started_at":"2026-11-28T10:00:00Z","finished_at":"2026-11-28T10:00:01Z"}],"next_cursor":"cur_att_2"}`))
			} else {
				_, _ = w.Write([]byte(`{"attempts":[{"attempt_number":2,"outcome":"terminal_failure","response_status":400,"error_class":"http_status","duration_ms":80,"started_at":"2026-11-28T10:00:10Z","finished_at":"2026-11-28T10:00:11Z"}]}`))
			}
		case r.Method == http.MethodPost && r.URL.Path == "/v1/deliveries/"+testDeliveryID+"/retry":
			if r.Header.Get("Idempotency-Key") != "retry-del-1" {
				t.Errorf("unexpected Idempotency-Key %q", r.Header.Get("Idempotency-Key"))
			}
			retryCalls++
			w.Header().Set("Location", "/v1/deliveries/019372a0-4c6a-7000-8000-000000000098")
			if retryCalls == 1 {
				w.WriteHeader(http.StatusCreated)
			} else {
				w.Header().Set("HookFlow-Idempotent-Replay", "true")
				w.WriteHeader(http.StatusOK)
			}
			_, _ = w.Write([]byte(`{"id":"019372a0-4c6a-7000-8000-000000000098","event_id":"` + testEventID + `","endpoint_id":"` + testEndpointID + `","generation":2,"parent_delivery_id":"` + testDeliveryID + `","state":"pending","attempt_count":0,"created_at":"2026-11-28T10:05:00Z"}`))
		default:
			t.Fatalf("unexpected %s %s", r.Method, r.URL.Path)
		}
	})

	ctx := context.Background()
	var events []EventSummary
	for ev, err := range client.EventsIter(ctx, &ListEventsOptions{Type: "order.created", PageSize: 1}) {
		if err != nil {
			t.Fatalf("EventsIter: %v", err)
		}
		events = append(events, ev)
	}
	if len(events) != 2 {
		t.Fatalf("EventsIter count = %d, want 2", len(events))
	}

	evDetail, err := client.GetEvent(ctx, testEventID)
	if err != nil || evDetail.DestinationCount != 1 {
		t.Fatalf("GetEvent: %v %+v", err, evDetail)
	}

	var deliveries []DeliverySummary
	for d, err := range client.DeliveriesIter(ctx, &ListDeliveriesOptions{PageSize: 1}) {
		if err != nil {
			t.Fatalf("DeliveriesIter: %v", err)
		}
		deliveries = append(deliveries, d)
	}
	if len(deliveries) != 2 {
		t.Fatalf("DeliveriesIter count = %d, want 2", len(deliveries))
	}

	delDetail, err := client.GetDelivery(ctx, testDeliveryID)
	if err != nil || delDetail.EventType != "order.created" {
		t.Fatalf("GetDelivery: %v %+v", err, delDetail)
	}

	var attempts []Attempt
	for a, err := range client.DeliveryAttemptsIter(ctx, testDeliveryID, &ListDeliveryAttemptsOptions{PageSize: 1}) {
		if err != nil {
			t.Fatalf("DeliveryAttemptsIter: %v", err)
		}
		attempts = append(attempts, a)
	}
	if len(attempts) != 2 || attempts[0].AttemptNumber != 1 || attempts[1].AttemptNumber != 2 {
		t.Fatalf("DeliveryAttemptsIter = %+v", attempts)
	}

	retried, err := client.RetryDelivery(ctx, testDeliveryID, "retry-del-1")
	if err != nil || retried.Replayed || retried.Generation != 2 || retried.Location == "" {
		t.Fatalf("RetryDelivery fresh: %v %+v", err, retried)
	}
	replayed, err := client.RetryDelivery(ctx, testDeliveryID, "retry-del-1")
	if err != nil || !replayed.Replayed || replayed.ID != retried.ID {
		t.Fatalf("RetryDelivery replay: %v %+v", err, replayed)
	}
}

func TestRetryPolicyAppliesStrictlyToGETNeverMutations(t *testing.T) {
	var getAttempts atomic.Int32
	var postAttempts atomic.Int32
	var patchAttempts atomic.Int32
	var putAttempts atomic.Int32
	var deleteAttempts atomic.Int32

	client := newTestClient(t, func(w http.ResponseWriter, r *http.Request) {
		switch r.Method {
		case http.MethodGet:
			if getAttempts.Add(1) < 3 {
				w.Header().Set("Retry-After", "0")
				writeProblem(w, http.StatusServiceUnavailable, "unavailable", "retry later", "")
				return
			}
			_, _ = w.Write([]byte(`{"endpoints":[]}`))
		case http.MethodPost:
			postAttempts.Add(1)
			writeProblem(w, http.StatusServiceUnavailable, "unavailable", "down", "")
		case http.MethodPatch:
			patchAttempts.Add(1)
			writeProblem(w, http.StatusServiceUnavailable, "unavailable", "down", "")
		case http.MethodPut:
			putAttempts.Add(1)
			writeProblem(w, http.StatusServiceUnavailable, "unavailable", "down", "")
		case http.MethodDelete:
			deleteAttempts.Add(1)
			writeProblem(w, http.StatusServiceUnavailable, "unavailable", "down", "")
		}
	}, WithGETRetryPolicy(RetryPolicy{
		MaxRetries:     3,
		InitialBackoff: time.Millisecond,
		MaxBackoff:     5 * time.Millisecond,
	}))

	ctx := context.Background()
	if _, err := client.ListEndpoints(ctx, testOrgID); err != nil {
		t.Fatalf("GET retry should succeed on 3rd attempt: %v", err)
	}
	if getAttempts.Load() != 3 {
		t.Fatalf("getAttempts = %d, want 3", getAttempts.Load())
	}

	// Mutations MUST NOT be retried even with RetryPolicy enabled.
	_, _ = client.IngestEvent(ctx, IngestEventRequest{IdempotencyKey: "k1", EventType: "a.b", Payload: map[string]any{}})
	_, _ = client.PatchEndpoint(ctx, testOrgID, testEndpointID, `"hf1-1"`, PatchEndpointRequest{Name: Value("n")})
	_, _ = client.PutOrganizationSubscription(ctx, testOrgID, PutOrganizationSubscriptionRequest{Plan: PlanFree, Status: OrgSubscriptionStatusActive}, `"hf1-1"`)
	_ = client.DeleteEndpoint(ctx, testOrgID, testEndpointID)

	if postAttempts.Load() != 1 || patchAttempts.Load() != 1 || putAttempts.Load() != 1 || deleteAttempts.Load() != 1 {
		t.Fatalf("mutation was retried! post=%d patch=%d put=%d delete=%d",
			postAttempts.Load(), patchAttempts.Load(), putAttempts.Load(), deleteAttempts.Load())
	}
}

func TestDefaultRetriesDisabled(t *testing.T) {
	var attempts atomic.Int32
	client := newTestClient(t, func(w http.ResponseWriter, _ *http.Request) {
		attempts.Add(1)
		writeProblem(w, http.StatusServiceUnavailable, "unavailable", "down", "")
	})
	if _, err := client.ListEndpoints(context.Background(), testOrgID); err == nil {
		t.Fatal("expected error on 503")
	}
	if attempts.Load() != 1 {
		t.Fatalf("default client retried GET (%d attempts), want 1", attempts.Load())
	}
}

func TestRedirectRefusalAndResponseLimitAndErrors(t *testing.T) {
	redirectTarget := httptest.NewServer(http.HandlerFunc(func(_ http.ResponseWriter, _ *http.Request) {
		t.Error("SDK followed HTTP redirect")
	}))
	t.Cleanup(redirectTarget.Close)

	client := newTestClient(t, func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/v1/events":
			http.Redirect(w, r, redirectTarget.URL, http.StatusFound)
		case "/v1/deliveries":
			_, _ = w.Write(bytes.Repeat([]byte("a"), 512))
		case "/v1/organizations/" + testOrgID + "/endpoints":
			writeProblem(w, http.StatusForbidden, "insufficient_scope", "the API key does not grant the required scope", "")
		case "/v1/deliveries/" + testDeliveryID:
			w.Header().Set("WWW-Authenticate", "Bearer")
			writeProblem(w, http.StatusUnauthorized, "invalid_api_key", "authentication failed", "")
		case "/v1/events/" + testEventID:
			writeProblem(w, http.StatusNotFound, "not_found", "resource not found", "")
		default:
			writeProblem(w, http.StatusConflict, "idempotency_key_conflict", "conflict", "")
		}
	}, WithMaxResponseBytes(256))

	ctx := context.Background()
	if _, err := client.ListEvents(ctx, nil); !errors.Is(err, ErrRedirectBlocked) {
		t.Fatalf("redirect err = %v, want %v", err, ErrRedirectBlocked)
	}
	if _, err := client.ListDeliveries(ctx, nil); !errors.Is(err, ErrResponseTooLarge) {
		t.Fatalf("oversize response err = %v, want %v", err, ErrResponseTooLarge)
	}
	if _, err := client.ListEndpoints(ctx, testOrgID); !IsForbidden(err) || !HasErrorCode(err, "insufficient_scope") {
		t.Fatalf("403 scope err = %v", err)
	}
	if _, err := client.GetDelivery(ctx, testDeliveryID); !IsUnauthorized(err) || strings.Contains(err.Error(), testAPIKey) {
		t.Fatalf("401 err = %v", err)
	}
	if _, err := client.GetEvent(ctx, testEventID); !IsNotFound(err) {
		t.Fatalf("404 err = %v", err)
	}
	if _, err := client.RetryDelivery(ctx, testDeliveryID, "idem-conflict"); !IsConflict(err) {
		t.Fatalf("409 err = %v", err)
	}
	if _, err := client.GetEvent(ctx, "../escape"); !errors.Is(err, ErrInvalidID) {
		t.Fatalf("path traversal err = %v, want %v", err, ErrInvalidID)
	}
}

func TestPhase16APaginationOptionsAndIterators(t *testing.T) {
	client := newTestClient(t, func(w http.ResponseWriter, r *http.Request) {
		switch {
		case r.Method == http.MethodGet && r.URL.Path == "/v1/deliveries":
			if r.URL.Query().Get("event_id") != testEventID || r.URL.Query().Get("page_size") != "25" {
				t.Errorf("unexpected deliveries query %q", r.URL.RawQuery)
			}
			_, _ = w.Write([]byte(`{"deliveries":[{"id":"` + testDeliveryID + `","event_id":"` + testEventID + `","endpoint_id":"` + testEndpointID + `","state":"succeeded","attempt_count":1,"in_progress":false,"generation":1,"parent_delivery_id":null,"created_at":"2026-11-28T10:00:00Z","next_attempt_at":null,"last_attempt_at":"2026-11-28T10:00:01Z","completed_at":"2026-11-28T10:00:01Z","last_response_status":200}]}`))
		case r.Method == http.MethodGet && r.URL.Path == "/v1/organizations/"+testOrgID+"/endpoints":
			switch r.URL.Query().Get("cursor") {
			case "":
				_, _ = w.Write([]byte(`{"endpoints":[{"id":"` + testEndpointID + `","name":"alpha","description":null,"url":"https://example.test/a","status":"active","signing_scheme":"hmac_sha256","http_headers":{}}],"next_cursor":"ep_cur_2"}`))
			case "ep_cur_2":
				if r.URL.Query().Get("page_size") != "1" {
					t.Errorf("endpoint page_size = %q, want 1", r.URL.Query().Get("page_size"))
				}
				_, _ = w.Write([]byte(`{"endpoints":[{"id":"019372a0-4c6a-7000-8000-000000000012","name":"beta","description":null,"url":"https://example.test/b","status":"paused","signing_scheme":"hmac_sha256","http_headers":{}}]}`))
			default:
				t.Fatalf("unexpected endpoint cursor %q", r.URL.Query().Get("cursor"))
			}
		case r.Method == http.MethodGet && r.URL.Path == "/v1/organizations/"+testOrgID+"/endpoints/"+testEndpointID+"/subscriptions":
			if r.URL.Query().Get("cursor") == "" {
				_, _ = w.Write([]byte(`{"subscriptions":[{"id":"` + testSubID + `","endpoint_id":"` + testEndpointID + `","event_type":"a.event","is_active":true}],"next_cursor":"sub_cur_2"}`))
			} else {
				_, _ = w.Write([]byte(`{"subscriptions":[{"id":"019372a0-4c6a-7000-8000-000000000014","endpoint_id":"` + testEndpointID + `","event_type":"b.event","is_active":false}]}`))
			}
		case r.Method == http.MethodGet && r.URL.Path == "/v1/organizations/"+testOrgID+"/subscriptions":
			if r.URL.Query().Get("cursor") == "" {
				_, _ = w.Write([]byte(`{"subscriptions":[{"id":"` + testSubID + `","plan":"pro","status":"active","current_period_start":null,"current_period_end":null,"trial_ends_at":null,"canceled_at":null,"created_at":"2026-11-28T11:00:00Z","updated_at":"2026-11-28T11:00:00Z"}],"next_cursor":"orgsub_cur_2"}`))
			} else {
				_, _ = w.Write([]byte(`{"subscriptions":[{"id":"019372a0-4c6a-7000-8000-000000000015","plan":"free","status":"canceled","current_period_start":null,"current_period_end":null,"trial_ends_at":null,"canceled_at":"2026-11-28T10:00:00Z","created_at":"2026-11-28T10:00:00Z","updated_at":"2026-11-28T10:00:00Z"}]}`))
			}
		default:
			t.Fatalf("unexpected %s %s", r.Method, r.URL.Path)
		}
	})

	ctx := context.Background()
	delPage, err := client.ListDeliveries(ctx, &ListDeliveriesOptions{EventID: testEventID, PageSize: 25})
	if err != nil || len(delPage.Deliveries) != 1 || delPage.Deliveries[0].EventID != testEventID {
		t.Fatalf("ListDeliveries(EventID): %v %+v", err, delPage)
	}

	var endpoints []Endpoint
	for ep, err := range client.EndpointsIter(ctx, testOrgID, &ListEndpointsOptions{PageSize: 1}) {
		if err != nil {
			t.Fatalf("EndpointsIter: %v", err)
		}
		endpoints = append(endpoints, ep)
	}
	if len(endpoints) != 2 || endpoints[0].Name != "alpha" || endpoints[1].Name != "beta" {
		t.Fatalf("EndpointsIter = %+v", endpoints)
	}

	var subs []EndpointSubscription
	for sub, err := range client.EndpointSubscriptionsIter(ctx, testOrgID, testEndpointID, &ListEndpointSubscriptionsOptions{PageSize: 1}) {
		if err != nil {
			t.Fatalf("EndpointSubscriptionsIter: %v", err)
		}
		subs = append(subs, sub)
	}
	if len(subs) != 2 || subs[0].EventType != "a.event" || subs[1].EventType != "b.event" {
		t.Fatalf("EndpointSubscriptionsIter = %+v", subs)
	}

	var orgSubs []OrganizationSubscription
	for item, err := range client.OrganizationSubscriptionsIter(ctx, testOrgID, &ListOrganizationSubscriptionsOptions{PageSize: 1}) {
		if err != nil {
			t.Fatalf("OrganizationSubscriptionsIter: %v", err)
		}
		orgSubs = append(orgSubs, item)
	}
	if len(orgSubs) != 2 || orgSubs[0].Plan != PlanPro || orgSubs[1].Plan != PlanFree {
		t.Fatalf("OrganizationSubscriptionsIter = %+v", orgSubs)
	}
}

func TestPhase16BAuditLogsAndIterator(t *testing.T) {
	from := time.Date(2026, 12, 1, 0, 0, 0, 0, time.UTC)
	to := from.Add(24 * time.Hour)
	client := newTestClient(t, func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodGet || r.URL.Path != "/v1/organizations/"+testOrgID+"/audit-logs" {
			t.Fatalf("unexpected %s %s", r.Method, r.URL.Path)
		}
		q := r.URL.Query()
		if q.Get("action") != "endpoint.updated" ||
			q.Get("actor_type") != AuditActorAPIKey ||
			q.Get("actor_id") != testEventID ||
			q.Get("target_type") != AuditTargetEndpoint ||
			q.Get("target_id") != testEndpointID ||
			q.Get("occurred_from") != from.Format(time.RFC3339Nano) ||
			q.Get("occurred_to") != to.Format(time.RFC3339Nano) ||
			q.Get("page_size") != "1" {
			t.Errorf("unexpected audit logs query %q", r.URL.RawQuery)
		}
		switch q.Get("cursor") {
		case "":
			_, _ = w.Write([]byte(`{"audit_logs":[{"id":"019372a0-4c6a-7000-8000-000000000501","actor_type":"api_key","actor_id":"` + testEventID + `","action":"endpoint.updated","target_type":"endpoint","target_id":"` + testEndpointID + `","ip":"203.0.113.10","user_agent":"sdk/1.0","metadata":{"fields":["url"]},"occurred_at":"2026-12-01T12:00:00Z"}],"next_cursor":"audit_cur_2"}`))
		case "audit_cur_2":
			_, _ = w.Write([]byte(`{"audit_logs":[{"id":"019372a0-4c6a-7000-8000-000000000502","actor_type":"service","actor_id":null,"action":"apikey.revoked","target_type":"api_key","target_id":"` + testEventID + `","ip":null,"user_agent":null,"metadata":{},"occurred_at":"2026-12-01T11:00:00Z"}]}`))
		default:
			t.Fatalf("unexpected audit cursor %q", q.Get("cursor"))
		}
	})

	ctx := context.Background()
	opts := &ListAuditLogsOptions{
		Action:       "endpoint.updated",
		ActorType:    AuditActorAPIKey,
		ActorID:      testEventID,
		TargetType:   AuditTargetEndpoint,
		TargetID:     testEndpointID,
		OccurredFrom: &from,
		OccurredTo:   &to,
		PageSize:     1,
	}
	var entries []AuditLog
	for item, err := range client.AuditLogsIter(ctx, testOrgID, opts) {
		if err != nil {
			t.Fatalf("AuditLogsIter: %v", err)
		}
		entries = append(entries, item)
	}
	if len(entries) != 2 {
		t.Fatalf("AuditLogsIter count = %d, want 2", len(entries))
	}
	if entries[0].IP == nil || *entries[0].IP != "203.0.113.10" || string(entries[0].Metadata) != `{"fields":["url"]}` {
		t.Fatalf("unexpected entry[0] = %+v", entries[0])
	}
	if entries[1].ActorID != nil || entries[1].IP != nil || string(entries[1].Metadata) != `{}` {
		t.Fatalf("unexpected entry[1] = %+v", entries[1])
	}
	if _, err := client.ListAuditLogs(ctx, "../bad", nil); !errors.Is(err, ErrInvalidID) {
		t.Fatalf("invalid org id err = %v, want %v", err, ErrInvalidID)
	}
}

func TestPhase16CIteratorTerminationAndSafety(t *testing.T) {
	ctx := context.Background()

	t.Run("repeated cursor stops with ErrPaginationStalled", func(t *testing.T) {
		var calls atomic.Int32
		client := newTestClient(t, func(w http.ResponseWriter, r *http.Request) {
			n := calls.Add(1)
			switch n {
			case 1:
				_, _ = w.Write([]byte(`{"events":[{"id":"` + testEventID + `","type":"a.b","received_at":"2026-12-01T00:00:00Z","created_at":"2026-12-01T00:00:00Z","delivery_summary":{}}],"next_cursor":"cur_same"}`))
			case 2:
				_, _ = w.Write([]byte(`{"events":[{"id":"` + testEventID + `","type":"a.b","received_at":"2026-12-01T00:00:00Z","created_at":"2026-12-01T00:00:00Z","delivery_summary":{}}],"next_cursor":"cur_same"}`))
			default:
				t.Fatalf("unexpected extra page fetch #%d after repeated cursor", n)
			}
		})

		var got int
		var gotErr error
		for _, err := range client.EventsIter(ctx, nil) {
			if err != nil {
				gotErr = err
				break
			}
			got++
		}
		if !errors.Is(gotErr, ErrPaginationStalled) {
			t.Fatalf("err = %v, want %v", gotErr, ErrPaginationStalled)
		}
		if got != 2 || calls.Load() != 2 {
			t.Fatalf("got=%d calls=%d, want 2/2", got, calls.Load())
		}
	})

	t.Run("empty page with non-empty cursor stops with ErrPaginationStalled", func(t *testing.T) {
		var calls atomic.Int32
		client := newTestClient(t, func(w http.ResponseWriter, r *http.Request) {
			calls.Add(1)
			_, _ = w.Write([]byte(`{"deliveries":[],"next_cursor":"cur_ghost"}`))
		})

		var gotErr error
		for _, err := range client.DeliveriesIter(ctx, nil) {
			if err != nil {
				gotErr = err
				break
			}
			t.Fatal("did not expect delivery items from empty page")
		}
		if !errors.Is(gotErr, ErrPaginationStalled) {
			t.Fatalf("err = %v, want %v", gotErr, ErrPaginationStalled)
		}
		if calls.Load() != 1 {
			t.Fatalf("calls = %d, want 1", calls.Load())
		}
	})

	t.Run("early break prevents fetching subsequent pages", func(t *testing.T) {
		var calls atomic.Int32
		client := newTestClient(t, func(w http.ResponseWriter, r *http.Request) {
			if calls.Add(1) > 1 {
				t.Fatalf("unexpected second page fetch after caller broke early")
			}
			_, _ = w.Write([]byte(`{"endpoints":[{"id":"` + testEndpointID + `","name":"ep1","description":null,"url":"https://example.test/a","status":"active","signing_scheme":"hmac_sha256","http_headers":{}},{"id":"` + testSubID + `","name":"ep2","description":null,"url":"https://example.test/b","status":"active","signing_scheme":"hmac_sha256","http_headers":{}}],"next_cursor":"cur_2"}`))
		})

		var seen []string
		for ep, err := range client.EndpointsIter(ctx, testOrgID, nil) {
			if err != nil {
				t.Fatalf("EndpointsIter: %v", err)
			}
			seen = append(seen, ep.ID)
			break
		}
		if len(seen) != 1 || calls.Load() != 1 {
			t.Fatalf("seen=%v calls=%d, want 1/1", seen, calls.Load())
		}
	})

	t.Run("context canceled between pages stops before next HTTP call", func(t *testing.T) {
		iterCtx, cancel := context.WithCancel(context.Background())
		defer cancel()
		var calls atomic.Int32
		client := newTestClient(t, func(w http.ResponseWriter, r *http.Request) {
			if calls.Add(1) > 1 {
				t.Fatal("unexpected HTTP call after context cancellation")
			}
			_, _ = w.Write([]byte(`{"audit_logs":[{"id":"019372a0-4c6a-7000-8000-000000000501","actor_type":"api_key","actor_id":null,"action":"endpoint.updated","target_type":"endpoint","target_id":null,"ip":null,"user_agent":null,"metadata":{},"occurred_at":"2026-12-01T12:00:00Z"}],"next_cursor":"cur_next"}`))
		})

		var count int
		var gotErr error
		for _, err := range client.AuditLogsIter(iterCtx, testOrgID, nil) {
			if err != nil {
				gotErr = err
				break
			}
			count++
			cancel()
		}
		if !errors.Is(gotErr, context.Canceled) {
			t.Fatalf("err = %v, want %v", gotErr, context.Canceled)
		}
		if count != 1 || calls.Load() != 1 {
			t.Fatalf("count=%d calls=%d, want 1/1", count, calls.Load())
		}
	})

	t.Run("all remaining iterators propagate stall errors cleanly", func(t *testing.T) {
		client := newTestClient(t, func(w http.ResponseWriter, r *http.Request) {
			switch {
			case strings.Contains(r.URL.Path, "/attempts"):
				_, _ = w.Write([]byte(`{"attempts":[],"next_cursor":"cur_a"}`))
			case strings.Contains(r.URL.Path, "/endpoints/") && strings.HasSuffix(r.URL.Path, "/subscriptions"):
				_, _ = w.Write([]byte(`{"subscriptions":[],"next_cursor":"cur_s"}`))
			case strings.HasSuffix(r.URL.Path, "/subscriptions"):
				_, _ = w.Write([]byte(`{"subscriptions":[],"next_cursor":"cur_o"}`))
			default:
				t.Fatalf("unexpected path %s", r.URL.Path)
			}
		})
		for _, seq := range []func() error{
			func() error {
				for _, err := range client.DeliveryAttemptsIter(ctx, testDeliveryID, nil) {
					return err
				}
				return nil
			},
			func() error {
				for _, err := range client.EndpointSubscriptionsIter(ctx, testOrgID, testEndpointID, nil) {
					return err
				}
				return nil
			},
			func() error {
				for _, err := range client.OrganizationSubscriptionsIter(ctx, testOrgID, nil) {
					return err
				}
				return nil
			},
		} {
			if err := seq(); !errors.Is(err, ErrPaginationStalled) {
				t.Fatalf("iterator err = %v, want %v", err, ErrPaginationStalled)
			}
		}
	})
}

func TestPhase16CValidationAndNilClient(t *testing.T) {
	if DefaultUserAgent != "hookflow-sdk-go/0.2.0" {
		t.Fatalf("DefaultUserAgent = %q, want hookflow-sdk-go/0.2.0", DefaultUserAgent)
	}

	ctx := context.Background()

	// Nil *Client fails safely without panicking.
	var nilClient *Client
	if _, err := nilClient.HealthLive(ctx); !errors.Is(err, ErrInvalidRequest) {
		t.Fatalf("nil client HealthLive err = %v, want %v", err, ErrInvalidRequest)
	}
	if _, err := nilClient.ListEndpoints(ctx, testOrgID); !errors.Is(err, ErrInvalidRequest) {
		t.Fatalf("nil client ListEndpoints err = %v, want %v", err, ErrInvalidRequest)
	}

	// User-Agent validation.
	for _, badUA := range []string{"", "   ", "agent\tbad", "agent\x7f", strings.Repeat("a", MaxUserAgentBytes+1)} {
		if _, err := NewClient("https://api.example.test", testAPIKey, WithUserAgent(badUA)); !errors.Is(err, ErrInvalidOption) {
			t.Fatalf("WithUserAgent(%q) err = %v, want %v", badUA, err, ErrInvalidOption)
		}
	}
	validMaxUA := strings.Repeat("a", MaxUserAgentBytes)
	if c, err := NewClient("https://api.example.test", testAPIKey, WithUserAgent(validMaxUA)); err != nil || c.userAgent != validMaxUA {
		t.Fatalf("WithUserAgent(512) = (%v, %v)", c, err)
	}

	var calls atomic.Int32
	client := newTestClient(t, func(w http.ResponseWriter, r *http.Request) {
		calls.Add(1)
		switch r.URL.Path {
		case "/v1/events":
			if r.URL.Query().Has("page_size") {
				t.Errorf("zero page_size should be omitted, got %q", r.URL.RawQuery)
			}
			_, _ = w.Write([]byte(`{"events":[]}`))
		case "/v1/organizations/" + testOrgID + "/operations/endpoints":
			if got := r.URL.Query().Get("limit"); got != "25" && got != "" {
				t.Errorf("unexpected limit %q", got)
			}
			_, _ = w.Write([]byte(`{"window":{"from":"2026-12-01T00:00:00Z","to":"2026-12-02T00:00:00Z","seconds":86400},"endpoints":[],"limit":25,"truncated":false,"observed_at":"2026-12-02T00:00:00Z"}`))
		default:
			t.Fatalf("unexpected HTTP request %s %s", r.Method, r.URL.Path)
		}
	})

	// Path traversal and control character IDs must fail before HTTP.
	for _, badID := range []string{"", " ", "\t", ".", "..", "a/b", `a\b`, "a?b", "a#b", "a\x1fb"} {
		if _, err := client.GetEndpoint(ctx, badID, testEndpointID); !errors.Is(err, ErrInvalidID) {
			t.Fatalf("bad org id %q err = %v, want %v", badID, err, ErrInvalidID)
		}
	}

	// If-Match control character rejection before HTTP.
	for _, badIfMatch := range []string{"\"hf1-abc\"\r\nX-Injected: 1", "\"hf1-\tabc\"", "\"hf1-\x00\""} {
		if _, err := client.PatchEndpoint(ctx, testOrgID, testEndpointID, badIfMatch, PatchEndpointRequest{}); !errors.Is(err, ErrInvalidRequest) {
			t.Fatalf("PatchEndpoint bad If-Match err = %v, want %v", err, ErrInvalidRequest)
		}
		if _, err := client.RotateEndpointSecret(ctx, testOrgID, testEndpointID, badIfMatch); !errors.Is(err, ErrInvalidRequest) {
			t.Fatalf("RotateEndpointSecret bad If-Match err = %v, want %v", err, ErrInvalidRequest)
		}
		if _, err := client.PutOrganizationSubscription(ctx, testOrgID, PutOrganizationSubscriptionRequest{Plan: PlanFree, Status: OrgSubscriptionStatusActive}, badIfMatch); !errors.Is(err, ErrInvalidRequest) {
			t.Fatalf("PutOrganizationSubscription bad If-Match err = %v, want %v", err, ErrInvalidRequest)
		}
	}

	// Negative PageSize / Limit rejected before HTTP across all list endpoints.
	if _, err := client.ListEvents(ctx, &ListEventsOptions{PageSize: -1}); !errors.Is(err, ErrInvalidRequest) {
		t.Fatalf("ListEvents negative PageSize err = %v, want %v", err, ErrInvalidRequest)
	}
	if _, err := client.ListDeliveries(ctx, &ListDeliveriesOptions{PageSize: -1}); !errors.Is(err, ErrInvalidRequest) {
		t.Fatalf("ListDeliveries negative PageSize err = %v, want %v", err, ErrInvalidRequest)
	}
	if _, err := client.ListDeliveryAttempts(ctx, testDeliveryID, &ListDeliveryAttemptsOptions{PageSize: -1}); !errors.Is(err, ErrInvalidRequest) {
		t.Fatalf("ListDeliveryAttempts negative PageSize err = %v, want %v", err, ErrInvalidRequest)
	}
	if _, err := client.ListEndpointsPage(ctx, testOrgID, &ListEndpointsOptions{PageSize: -1}); !errors.Is(err, ErrInvalidRequest) {
		t.Fatalf("ListEndpointsPage negative PageSize err = %v, want %v", err, ErrInvalidRequest)
	}
	if _, err := client.ListEndpointSubscriptionsPage(ctx, testOrgID, testEndpointID, &ListEndpointSubscriptionsOptions{PageSize: -1}); !errors.Is(err, ErrInvalidRequest) {
		t.Fatalf("ListEndpointSubscriptionsPage negative PageSize err = %v, want %v", err, ErrInvalidRequest)
	}
	if _, err := client.ListOrganizationSubscriptionsPage(ctx, testOrgID, &ListOrganizationSubscriptionsOptions{PageSize: -1}); !errors.Is(err, ErrInvalidRequest) {
		t.Fatalf("ListOrganizationSubscriptionsPage negative PageSize err = %v, want %v", err, ErrInvalidRequest)
	}
	if _, err := client.ListAuditLogs(ctx, testOrgID, &ListAuditLogsOptions{PageSize: -1}); !errors.Is(err, ErrInvalidRequest) {
		t.Fatalf("ListAuditLogs negative PageSize err = %v, want %v", err, ErrInvalidRequest)
	}
	if _, err := client.GetOperationalEndpointHealth(ctx, testOrgID, &OperationalEndpointHealthOptions{Limit: -1}); !errors.Is(err, ErrInvalidRequest) {
		t.Fatalf("GetOperationalEndpointHealth negative Limit err = %v, want %v", err, ErrInvalidRequest)
	}
	if calls.Load() != 0 {
		t.Fatalf("validation failures triggered %d unexpected HTTP calls", calls.Load())
	}

	// Zero PageSize omits param; positive Limit is sent.
	if _, err := client.ListEvents(ctx, &ListEventsOptions{PageSize: 0}); err != nil {
		t.Fatalf("ListEvents zero PageSize: %v", err)
	}
	if _, err := client.GetOperationalEndpointHealth(ctx, testOrgID, &OperationalEndpointHealthOptions{Limit: 0}); err != nil {
		t.Fatalf("GetOperationalEndpointHealth zero Limit: %v", err)
	}
	if _, err := client.GetOperationalEndpointHealth(ctx, testOrgID, &OperationalEndpointHealthOptions{Limit: 25}); err != nil {
		t.Fatalf("GetOperationalEndpointHealth positive Limit: %v", err)
	}
}

func TestPhase16CRetryBackoffAndAPIErrorHelpers(t *testing.T) {
	// HTTP-date Retry-After capped by MaxBackoff.
	var delays []time.Duration
	var attempts atomic.Int32
	client := newTestClient(t, func(w http.ResponseWriter, r *http.Request) {
		if attempts.Add(1) == 1 {
			w.Header().Set("Retry-After", time.Now().Add(30*time.Second).UTC().Format(http.TimeFormat))
			w.WriteHeader(http.StatusTooManyRequests)
			_, _ = w.Write([]byte(`{"status":429,"code":"rate_limited","detail":"slow down"}`))
			return
		}
		_, _ = w.Write([]byte(`{"status":"ok"}`))
	}, WithGETRetryPolicy(RetryPolicy{
		MaxRetries:     1,
		InitialBackoff: 50 * time.Millisecond,
		MaxBackoff:     120 * time.Millisecond,
	}))
	client.sleep = func(_ context.Context, d time.Duration) error {
		delays = append(delays, d)
		return nil
	}
	if _, err := client.HealthReady(context.Background()); err != nil {
		t.Fatalf("HealthReady retry failed: %v", err)
	}
	if len(delays) != 1 || delays[0] != 120*time.Millisecond {
		t.Fatalf("retry delays = %v, want [120ms]", delays)
	}

	// Cancellation during retry sleep stops retrying immediately.
	retryCtx, cancel := context.WithCancel(context.Background())
	clientCancel := newTestClient(t, func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusServiceUnavailable)
		_, _ = w.Write([]byte(`{"status":"unavailable"}`))
	}, WithGETRetryPolicy(RetryPolicy{
		MaxRetries:     2,
		InitialBackoff: 200 * time.Millisecond,
		MaxBackoff:     500 * time.Millisecond,
	}))
	cancel()
	if _, err := clientCancel.HealthReady(retryCtx); !errors.Is(err, context.Canceled) {
		t.Fatalf("canceled retry err = %v, want %v", err, context.Canceled)
	}

	// APIError nil receiver and status helpers.
	var nilErr *APIError
	if nilErr.Error() != "<nil>" || nilErr.IsBadRequest() || nilErr.IsTooManyRequests() {
		t.Fatalf("nil APIError helper behaved unexpectedly: %q bad=%t 429=%t", nilErr.Error(), nilErr.IsBadRequest(), nilErr.IsTooManyRequests())
	}
	badReq := &APIError{StatusCode: http.StatusBadRequest, Code: "invalid_cursor", Detail: "bad"}
	rateErr := &APIError{StatusCode: http.StatusTooManyRequests, Code: "rate_limited"}
	if !badReq.IsBadRequest() || !IsBadRequest(badReq) || IsTooManyRequests(badReq) {
		t.Fatal("400 helpers failed")
	}
	if !rateErr.IsTooManyRequests() || !IsTooManyRequests(rateErr) || IsBadRequest(rateErr) {
		t.Fatal("429 helpers failed")
	}

	// Non-JSON 5xx fallback body still populates StatusCode and preserves secret safety.
	fallbackClient := newTestClient(t, func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusBadGateway)
		_, _ = w.Write([]byte("upstream plain-text gateway error"))
	})
	_, err := fallbackClient.HealthLive(context.Background())
	apiErr, ok := AsAPIError(err)
	if !ok || apiErr.StatusCode != http.StatusBadGateway || apiErr.Code != "" {
		t.Fatalf("non-JSON fallback = (%+v, %t)", apiErr, ok)
	}
}

func TestPhase16CConcurrentClientSafety(t *testing.T) {
	client := newTestClient(t, func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("User-Agent") != DefaultUserAgent {
			t.Errorf("User-Agent = %q, want %q", r.Header.Get("User-Agent"), DefaultUserAgent)
		}
		_, _ = w.Write([]byte(`{"endpoints":[]}`))
	})

	const workers = 16
	var wg sync.WaitGroup
	errs := make(chan error, workers)
	for i := 0; i < workers; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			_, err := client.ListEndpoints(context.Background(), testOrgID)
			errs <- err
		}()
	}
	wg.Wait()
	close(errs)
	for err := range errs {
		if err != nil {
			t.Fatalf("concurrent ListEndpoints failed: %v", err)
		}
	}
}
