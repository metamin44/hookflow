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
