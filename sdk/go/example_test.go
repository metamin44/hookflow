package hookflow_test

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"

	hookflow "github.com/metamin44/hookflow/sdk/go"
)

func ExampleClient_IngestEvent() {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.WriteHeader(http.StatusAccepted)
		_, _ = w.Write([]byte(`{"event_id":"019372a0-4c6a-7000-8000-000000000004","destination_count":1,"received_at":"2026-11-28T10:00:00Z"}`))
	}))
	defer server.Close()

	client, err := hookflow.NewClient(server.URL, "example-api-key-placeholder")
	if err != nil {
		panic(err)
	}
	res, err := client.IngestEvent(context.Background(), hookflow.IngestEventRequest{
		IdempotencyKey: "order-created-ord_1001",
		EventType:      "order.created",
		Payload: map[string]any{
			"order_id": "ord_1001",
			"amount":   4200,
		},
	})
	if err != nil {
		panic(err)
	}
	fmt.Printf("accepted event=%s destinations=%d\n", res.EventID, res.DestinationCount)
	// Output: accepted event=019372a0-4c6a-7000-8000-000000000004 destinations=1
}

func ExampleClient_AuditLogsIter() {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Query().Get("cursor") == "" {
			_, _ = w.Write([]byte(`{"audit_logs":[{"id":"019372a0-4c6a-7000-8000-000000000501","actor_type":"api_key","actor_id":null,"action":"endpoint.created","target_type":"endpoint","target_id":null,"ip":null,"user_agent":null,"metadata":{},"occurred_at":"2026-12-01T12:00:00Z"}],"next_cursor":"page_2"}`))
			return
		}
		_, _ = w.Write([]byte(`{"audit_logs":[{"id":"019372a0-4c6a-7000-8000-000000000502","actor_type":"api_key","actor_id":null,"action":"endpoint.updated","target_type":"endpoint","target_id":null,"ip":null,"user_agent":null,"metadata":{},"occurred_at":"2026-12-01T11:00:00Z"}]}`))
	}))
	defer server.Close()

	client, err := hookflow.NewClient(server.URL, "example-api-key-placeholder")
	if err != nil {
		panic(err)
	}
	for entry, err := range client.AuditLogsIter(context.Background(), "019372a0-4c6a-7000-8000-000000000001", nil) {
		if err != nil {
			panic(err)
		}
		fmt.Println(entry.Action)
	}
	// Output:
	// endpoint.created
	// endpoint.updated
}

func ExampleClient_PatchEndpoint() {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("ETag", `"hf1-updated"`)
		_, _ = w.Write([]byte(`{"id":"019372a0-4c6a-7000-8000-000000000002","name":"Billing Hook","description":null,"url":"https://example.test/hook","status":"paused","signing_scheme":"hmac_sha256","http_headers":{}}`))
	}))
	defer server.Close()

	client, err := hookflow.NewClient(server.URL, "example-api-key-placeholder")
	if err != nil {
		panic(err)
	}
	res, err := client.PatchEndpoint(
		context.Background(),
		"019372a0-4c6a-7000-8000-000000000001",
		"019372a0-4c6a-7000-8000-000000000002",
		`"hf1-initial"`,
		hookflow.PatchEndpointRequest{
			Status:      hookflow.Value(hookflow.EndpointStatusPaused),
			Description: hookflow.Null[string](),
		},
	)
	if err != nil {
		panic(err)
	}
	fmt.Printf("status=%s etag=%s\n", res.Status, res.ETag)
	// Output: status=paused etag="hf1-updated"
}

func ExampleAsAPIError() {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "application/problem+json")
		w.WriteHeader(http.StatusBadRequest)
		_, _ = w.Write([]byte(`{"type":"about:blank","title":"Bad Request","status":400,"code":"invalid_cursor","field":"cursor","detail":"cursor signature mismatch"}`))
	}))
	defer server.Close()

	client, err := hookflow.NewClient(server.URL, "example-api-key-placeholder")
	if err != nil {
		panic(err)
	}
	_, err = client.ListEvents(context.Background(), &hookflow.ListEventsOptions{Cursor: "tampered"})
	if hookflow.IsBadRequest(err) {
		if apiErr, ok := hookflow.AsAPIError(err); ok && !errors.Is(err, hookflow.ErrInvalidRequest) {
			fmt.Printf("status=%d code=%s field=%s\n", apiErr.StatusCode, apiErr.Code, apiErr.Field)
		}
	}
	// Output: status=400 code=invalid_cursor field=cursor
}

func ExampleClient_TestEndpoint() {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Location", "/v1/deliveries/019372a0-4c6a-7000-8000-000000000099")
		w.WriteHeader(http.StatusAccepted)
		_, _ = w.Write([]byte(`{"event_id":"019372a0-4c6a-7000-8000-000000000088","delivery_id":"019372a0-4c6a-7000-8000-000000000099","endpoint_id":"019372a0-4c6a-7000-8000-000000000002","event_type":"hookflow.endpoint.test","status":"accepted","created_at":"2026-12-03T00:00:00Z"}`))
	}))
	defer server.Close()

	client, err := hookflow.NewClient(server.URL, "example-api-key-placeholder")
	if err != nil {
		panic(err)
	}
	res, err := client.TestEndpoint(
		context.Background(),
		"019372a0-4c6a-7000-8000-000000000001",
		"019372a0-4c6a-7000-8000-000000000002",
		"test-ping-1",
	)
	if err != nil {
		panic(err)
	}
	fmt.Printf("status=%s event_type=%s replayed=%v\n", res.Status, res.EventType, res.Replayed)
	// Output: status=accepted event_type=hookflow.endpoint.test replayed=false
}

func ExampleClient_BulkRetryDeliveries() {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.WriteHeader(http.StatusOK)
		_, _ = w.Write([]byte(`{"summary":{"requested":2,"retried":1,"failed":1},"results":[{"delivery_id":"019372a0-4c6a-7000-8000-000000000010","status":"retried","new_delivery_id":"019372a0-4c6a-7000-8000-000000000020","generation":2,"state":"pending"},{"delivery_id":"019372a0-4c6a-7000-8000-000000000011","status":"failed","error_code":"not_found"}]}`))
	}))
	defer server.Close()

	client, err := hookflow.NewClient(server.URL, "example-api-key-placeholder")
	if err != nil {
		panic(err)
	}
	res, err := client.BulkRetryDeliveries(
		context.Background(),
		[]string{
			"019372a0-4c6a-7000-8000-000000000010",
			"019372a0-4c6a-7000-8000-000000000011",
		},
		"bulk-retry-1",
	)
	if err != nil {
		panic(err)
	}
	fmt.Printf("retried=%d failed=%d\n", res.Summary.Retried, res.Summary.Failed)
	// Output: retried=1 failed=1
}

func ExampleClient_IterAPIKeys() {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		_, _ = w.Write([]byte(`{"api_keys":[{"id":"019372a0-4c6a-7000-8000-000000000031","organization_id":"019372a0-4c6a-7000-8000-000000000001","name":"ingest","key_prefix":"abcd1234","hash_algorithm":"argon2id","scopes":["events:write"],"last_used_at":null,"expires_at":null,"revoked_at":null,"created_at":"2026-12-03T00:00:00Z"}]}`))
	}))
	defer server.Close()

	client, err := hookflow.NewClient(server.URL, "example-api-key-placeholder")
	if err != nil {
		panic(err)
	}
	for key, err := range client.IterAPIKeys(context.Background(), "019372a0-4c6a-7000-8000-000000000001", &hookflow.ListAPIKeysOptions{Status: hookflow.APIKeyStatusActive}) {
		if err != nil {
			panic(err)
		}
		fmt.Printf("%s:%s\n", key.Name, key.KeyPrefix)
	}
	// Output: ingest:abcd1234
}
