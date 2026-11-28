package hookflow_test

import (
	"context"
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
