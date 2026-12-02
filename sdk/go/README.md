# HookFlow Go SDK

Official zero-dependency Go SDK for the [HookFlow](../../README.md) transactional-outbox webhook delivery API and Standard Webhooks v1 signature verification.

## Features

- **Pure Go standard library:** Zero third-party runtime dependencies (`go.mod` has no external `require` entries).
- **Complete API coverage:** Covers all HookFlow `/v1/` routes (event ingestion, delivery history, manual & bulk delivery retry, endpoint management & test/ping, endpoint subscriptions, organization API key management, organization subscriptions, operational observability, and organization audit logs under `audit:read`) plus unauthenticated `/health/live` and `/health/ready` probes.
- **Keyset pagination & Go 1.23+ iterators:**
  - `ListDeliveriesOptions.EventID` filtering alongside `EndpointID`, `State`, and time windows (`[From, To)`).
  - Paginated `List*Page` / `List*` methods and `iter.Seq2` iterators (`EventsIter`, `DeliveriesIter`, `DeliveryAttemptsIter`, `EndpointsIter`, `EndpointSubscriptionsIter`, `OrganizationSubscriptionsIter`, `AuditLogsIter`, `IterAPIKeys`) with fail-closed `ErrPaginationStalled` and context cancellation guards.
- **Explicit safety invariants:**
  - Caller-owned `Idempotency-Key` values are never silently generated or replaced.
  - Client-side fail-closed validation rejects nil `*Client` receivers, negative `PageSize`/`Limit` values, traversal/blank path IDs (`"."`, `".."`), and control characters in `User-Agent` (max 512 bytes) or `If-Match`.
  - Automatic retries are disabled by default; optional `WithGETRetryPolicy` retries `GET` requests only and never retries mutations.
  - HTTP redirects are blocked by default to protect bearer tokens.
  - Contract A strong `ETag` / `If-Match` support and tri-state `Optional[T]` fields for `PATCH` requests.
  - Typed RFC 9457 `APIError` handling (`IsBadRequest`, `IsTooManyRequests`, `IsConflict`, `IsPreconditionFailed`, `IsPreconditionRequired`, etc.) without leaking API keys or signing secrets.
- **Webhook verification (`sdk/go/webhook`):** Constant-time HMAC-SHA256 verification of HookFlow's Standard Webhooks v1 signatures with `whsec_` 32-byte key decoding, 5-minute default replay tolerance, bounded body reading, and dual-secret rotation support.

## Requirements

- **Go 1.26+**

## Installation & Versioning

The Go SDK is versioned as a Go submodule under the `sdk/go/vX.Y.Z` tag convention (latest published tag: `sdk/go/v0.2.0`; see [CHANGELOG.md](CHANGELOG.md)):

```bash
go get github.com/metamin44/hookflow/sdk/go@v0.2.0
```

Import paths:
- API client: `hookflow "github.com/metamin44/hookflow/sdk/go"`
- Webhook verifier: `"github.com/metamin44/hookflow/sdk/go/webhook"`

## Quick Client Usage

Load credentials from environment variables or a secret manager — never hardcode API keys in source code:

```go
package main

import (
	"context"
	"fmt"
	"log"
	"os"

	hookflow "github.com/metamin44/hookflow/sdk/go"
)

func main() {
	ctx := context.Background()

	baseURL := os.Getenv("HOOKFLOW_BASE_URL") // e.g. http://127.0.0.1:8080 in local dev
	apiKey := os.Getenv("HOOKFLOW_API_KEY")   // scoped API key from cmd/apikey create

	client, err := hookflow.NewClient(baseURL, apiKey)
	if err != nil {
		log.Fatalf("initialize HookFlow client: %v", err)
	}

	// Verify API readiness (unauthenticated probe).
	if _, err := client.HealthReady(ctx); err != nil {
		log.Fatalf("HookFlow API unavailable: %v", err)
	}

	// Ingest an event with a caller-owned Idempotency-Key (requires events:write).
	accepted, err := client.IngestEvent(ctx, hookflow.IngestEventRequest{
		IdempotencyKey: "order-created-ord_1001",
		EventType:      "order.created",
		Payload: map[string]any{
			"app_event_id": "evt_ord_1001",
			"order_id":     "ord_1001",
			"amount_cents": 4200,
		},
	})
	if err != nil {
		if apiErr, ok := hookflow.AsAPIError(err); ok {
			log.Fatalf("HookFlow API error (%d %s): %s", apiErr.StatusCode, apiErr.Code, apiErr.Detail)
		}
		log.Fatalf("ingest event: %v", err)
	}

	fmt.Printf("accepted event_id=%s destinations=%d replayed=%v\n",
		accepted.EventID, accepted.DestinationCount, accepted.Replayed)
}
```

## Webhook Signature Verification & Secret Rotation

> **Important — Raw Request Body Required:** Webhook signature verification **must** be performed on the **original, unmodified raw HTTP request body bytes** before decoding or re-encoding JSON. `verifier.VerifyRequest(r)` reads the raw body within a bounded size limit (default `1 MiB`) and verifies the HMAC-SHA256 signature and 5-minute replay window before returning `delivery.Body`.

When rotating an endpoint secret via `POST .../secret/rotate`, already-queued deliveries retain their pre-rotation snapshotted secret. Pass both the current secret and the optional previous secret via `webhook.WithPreviousSecrets` for zero-downtime rotation:

```go
package main

import (
	"encoding/json"
	"errors"
	"net/http"
	"os"

	"github.com/metamin44/hookflow/sdk/go/webhook"
)

func newWebhookHandler() (http.HandlerFunc, error) {
	opts := []webhook.Option{
		webhook.WithMaxBodyBytes(webhook.DefaultMaxBodyBytes), // 1 MiB
	}
	if previous := os.Getenv("HOOKFLOW_WEBHOOK_PREVIOUS_SECRET"); previous != "" {
		opts = append(opts, webhook.WithPreviousSecrets(previous))
	}

	verifier, err := webhook.NewVerifier(os.Getenv("HOOKFLOW_WEBHOOK_SECRET"), opts...)
	if err != nil {
		return nil, err
	}

	return func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodPost {
			w.Header().Set("Allow", http.MethodPost)
			w.WriteHeader(http.StatusMethodNotAllowed)
			return
		}

		// Verifies HMAC-SHA256 and 5-minute timestamp tolerance over exact raw body bytes.
		delivery, err := verifier.VerifyRequest(r)
		if err != nil {
			if errors.Is(err, webhook.ErrBodyTooLarge) {
				http.Error(w, "payload too large", http.StatusRequestEntityTooLarge)
				return
			}
			http.Error(w, "invalid webhook signature", http.StatusUnauthorized)
			return
		}

		// Use delivery.ID (the signed webhook-id header) for delivery-level deduplication.
		// Treat delivery.UntrustedEventID as an untrusted correlation header only; for
		// business-level deduplication across manual retries, use an ID inside delivery.Body.
		var payload map[string]any
		if err := json.Unmarshal(delivery.Body, &payload); err != nil {
			http.Error(w, "invalid JSON payload", http.StatusBadRequest)
			return
		}

		w.WriteHeader(http.StatusOK)
	}, nil
}
```

## Documentation & Links

- **SDK Changelog:** [CHANGELOG.md](CHANGELOG.md)
- **End-to-End Developer Quickstart:** [docs/guides/quickstart.md](../../docs/guides/quickstart.md)
- **Webhook Signature Verification Guide:** [docs/guides/webhook-signature-verification.md](../../docs/guides/webhook-signature-verification.md)
- **Runnable Go Webhook Receiver Example:** [examples/webhook-receiver/README.md](../../examples/webhook-receiver/README.md)
- **Package Documentation:** [doc.go](doc.go), [webhook/doc.go](webhook/doc.go), and Go Reference at [pkg.go.dev/github.com/metamin44/hookflow/sdk/go@v0.2.0](https://pkg.go.dev/github.com/metamin44/hookflow/sdk/go@v0.2.0) / [pkg.go.dev/github.com/metamin44/hookflow/sdk/go@v0.2.0/webhook](https://pkg.go.dev/github.com/metamin44/hookflow/sdk/go@v0.2.0/webhook)
