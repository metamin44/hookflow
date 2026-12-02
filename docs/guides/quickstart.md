# HookFlow Developer Quickstart

This guide walks an external Go developer through running HookFlow locally, bootstrapping a tenant organization and scoped API keys, managing endpoints and subscriptions with the official Go SDK, ingesting events, verifying signed webhook deliveries, inspecting history, and manually retrying failed deliveries.

> **Scope & Production-Readiness Notice:** This Quickstart targets **local development only**. It uses HookFlow's local file-backed development KEK keyring, an unencrypted localhost HTTP API listener, and an example receiver with demo-only in-memory deduplication. HookFlow is **not** production-ready in this configuration: production deployments require a KMS/Vault KEK provider (not yet implemented; `HOOKFLOW_DEPLOYMENT_MODE=production` fails closed), TLS termination, network egress controls, rate limiting, and durable shared deduplication storage in receivers. See [docs/operations/runbook.md](../operations/runbook.md).

---

## 1. Prerequisites

- **Go 1.27.4** for building and running the HookFlow server binaries (`go.mod` requires `1.27.4`; the standalone Go SDK at `sdk/go` requires Go **1.26+**).
- **Docker** with Compose v2 (starts pinned PostgreSQL 18 and RabbitMQ 4.4.1 containers).
- `curl` (for quick HTTP checks).

---

## 2. Configure Local Environment and Development Keyring

Copy `.env.example` to `.env` and replace every placeholder password:

```bash
test -f .env || cp .env.example .env
```

Edit `.env` to set strong random local passwords for PostgreSQL and RabbitMQ (make sure `HOOKFLOW_RABBITMQ_URI` contains the URL-encoded RabbitMQ password matching `HOOKFLOW_RABBITMQ_PASSWORD`). Never commit `.env`.

Generate the local development file KEK keyring once (stored outside the repository with mode `0600`):

```bash
./scripts/dev-keyring.sh ensure
```

Set `HOOKFLOW_SECRET_KEYRING_PATH` in `.env` to the absolute path printed by the script.

Export `.env` in each terminal session that runs HookFlow commands:

```bash
set -a
. ./.env
set +a
```

---

## 3. Start Dependencies and Run Migrations

Start PostgreSQL 18 and RabbitMQ 4.4.1, then apply schema migrations explicitly (HookFlow never migrates automatically on startup):

```bash
./scripts/dev.sh
go run ./cmd/migrate up
go run ./cmd/migrate version
```

---

## 4. Bootstrap a Local Organization (SQL)

HookFlow intentionally does not expose an HTTP endpoint or CLI command to create organizations in V1, and entity IDs are application-generated UUIDv7 values. For local development, insert one active organization row directly in PostgreSQL:

```bash
export HOOKFLOW_ORG_ID="019372a0-4c6a-7000-8000-000000000001"

docker compose exec -T postgres psql \
  -U "${HOOKFLOW_DB_USER:-hookflow}" \
  -d "${HOOKFLOW_DB_NAME:-hookflow_dev}" \
  -c "INSERT INTO organizations (id, name, status) VALUES ('${HOOKFLOW_ORG_ID}', 'Local Dev Org', 'active') ON CONFLICT (id) DO NOTHING;"
```

---

## 5. Create Scoped API Keys

Use `cmd/apikey create` to mint an organization-scoped API key. HookFlow enforces nine explicit scopes (`events:write`, `endpoints:read`, `endpoints:write`, `endpoints:secrets:rotate`, `billing:read`, `billing:write`, `deliveries:read`, `deliveries:retry`, `operations:read`). Note that `deliveries:read`, `deliveries:retry`, `endpoints:secrets:rotate`, and `operations:read` are **independent** scopes. Omitting `-scopes` defaults to `events:write`; explicit empty, blank, unknown, or wildcard `-scopes` values are rejected.

For local testing, create a key with the scopes exercised in this walkthrough (in real environments, issue separate least-privilege keys per service):

```bash
go run ./cmd/apikey create \
  -organization "$HOOKFLOW_ORG_ID" \
  -name quickstart-dev \
  -scopes "endpoints:write,endpoints:secrets:rotate,events:write,deliveries:read,deliveries:retry,operations:read"
```

The CLI prints the raw 43-character token **once** on the `api_key:` line. Export it into your shell (never commit or log it):

```bash
export HOOKFLOW_API_KEY='<paste-api-key-here>'
```

---

## 6. Start the HookFlow Processes

In three separate terminals (each with `.env` exported):

```bash
# Terminal 1: HTTP API (default :8080)
go run ./cmd/api

# Terminal 2: Transactional Outbox Publisher
go run ./cmd/outbox-publisher

# Terminal 3: Signed Webhook Delivery Worker
go run ./cmd/worker
```

Verify unauthenticated liveness and database readiness:

```bash
curl -fsS http://127.0.0.1:8080/health/live
curl -fsS http://127.0.0.1:8080/health/ready
```

---

## 7. Destination Security Policy (OD-4) and Two Verification Paths

HookFlow enforces a **non-configurable SSRF destination policy (OD-4)**:
- Endpoint URLs must use **`https://` on port `443`**.
- Loopback (`127.0.0.0/8`, `::1`), RFC 1918 private networks (`10.0.0.0/8`, `172.16.0.0/12`, `192.168.0.0/16`), link-local (`169.254.0.0/16`, `fe80::/10`), documentation ranges, and other prohibited networks are rejected at endpoint create/PATCH **and** authoritatively at delivery time.
- There is intentionally **no** environment flag to allow `http://localhost` or private IP targets.

Choose one of the two supported local learning paths:

### Path 1: Live Worker Delivery Through an HTTPS:443 Tunnel or Reverse Proxy

1. Expose your local receiver port (`127.0.0.1:9000`) through a public HTTPS:443 tunnel (such as `cloudflared tunnel --url http://127.0.0.1:9000`, `ngrok http 9000`, or a staging HTTPS reverse proxy) to obtain a public URL `https://<your-public-host>/webhooks`.
2. Create the endpoint in HookFlow (Step 8 below) using `https://<your-public-host>/webhooks` and capture the one-time `secret` (`whsec_...`).
3. Start the runnable receiver example with that secret:

```bash
cd examples/webhook-receiver
export HOOKFLOW_WEBHOOK_SECRET='<whsec-secret-from-create-endpoint>'
go run .
```

4. Subscribe the endpoint to `order.created` and ingest an event (Steps 8–9). The Worker delivers a real signed `POST /webhooks` through the tunnel and the receiver verifies the signature and logs the accepted `delivery_id`.

### Path 2: Offline Local Verification (No External Tunnel Required)

If you do not want to expose a local port through a tunnel:

1. Exercise HookFlow's API (`POST /v1/events`, `GET /v1/events`, `GET /v1/deliveries`, etc.) directly against `http://127.0.0.1:8080` (`POST /v1/events` with `destination_count: 0` is a valid `202 Accepted` outcome when no active subscribed endpoint matches).
2. Run the receiver example's test suite or send a locally signed request to `http://127.0.0.1:9000/webhooks` using `github.com/metamin44/hookflow/sdk/go/webhook.Sign(...)`:

```bash
cd examples/webhook-receiver
go test -v -race -count=1 ./...
```

Or run `examples/webhook-receiver` with a synthetic 32-byte base64 secret (`whsec_AAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAA=`) and send a locally signed `POST /webhooks` request constructed with `webhook.Sign` in a small Go helper — preserving OD-4 SSRF protection intact.

---

## 8. Create an Endpoint, Capture Its Secret, and Subscribe (Go SDK)

Install the published standalone zero-dependency Go SDK (`v0.2.0`, module tag `sdk/go/v0.2.0`, requires Go 1.26+):

```bash
go get github.com/metamin44/hookflow/sdk/go@v0.2.0
```

Example Go flow (create endpoint, capture one-time `whsec_` secret, subscribe to `order.created`, ingest an event with an explicit `Idempotency-Key`, and inspect history):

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
	orgID := os.Getenv("HOOKFLOW_ORG_ID")
	apiKey := os.Getenv("HOOKFLOW_API_KEY")
	webhookURL := os.Getenv("HOOKFLOW_ENDPOINT_URL") // e.g. https://<your-tunnel-host>/webhooks

	client, err := hookflow.NewClient("http://127.0.0.1:8080", apiKey)
	if err != nil {
		log.Fatal(err)
	}

	// 1. Check API readiness (unauthenticated probe).
	if _, err := client.HealthReady(ctx); err != nil {
		log.Fatalf("API not ready: %v", err)
	}

	// 2. Create endpoint and capture its one-time whsec_ signing secret.
	ep, err := client.CreateEndpoint(ctx, orgID, hookflow.CreateEndpointRequest{
		Name:        "orders-receiver",
		URL:         webhookURL,
		HTTPHeaders: map[string]string{"x-tenant": "local-dev"},
	})
	if err != nil {
		log.Fatalf("create endpoint: %v", err)
	}
	// Store ep.Secret securely (e.g. HOOKFLOW_WEBHOOK_SECRET in your receiver).
	// Never log ep.Secret in production.
	fmt.Printf("created endpoint id=%s etag=%s (capture secret once)\n", ep.ID, ep.ETag)

	// 3. Subscribe the endpoint to exact event type "order.created".
	sub, err := client.CreateEndpointSubscription(ctx, orgID, ep.ID, "order.created")
	if err != nil {
		log.Fatalf("create subscription: %v", err)
	}
	fmt.Printf("subscribed id=%s event_type=%s\n", sub.ID, sub.EventType)

	// 4. Ingest an event with a caller-owned Idempotency-Key.
	// Embed an application-owned event ID inside the signed payload for
	// business-level deduplication across manual delivery retries.
	accepted, err := client.IngestEvent(ctx, hookflow.IngestEventRequest{
		IdempotencyKey: "order-created-ord_1001",
		EventType:      "order.created",
		Payload: map[string]any{
			"app_event_id": "evt_ord_1001",
			"order_id":     "ord_1001",
			"amount_cents": 4200,
			"currency":     "USD",
		},
	})
	if err != nil {
		log.Fatalf("ingest event: %v", err)
	}
	fmt.Printf("accepted event_id=%s destinations=%d replayed=%v\n",
		accepted.EventID, accepted.DestinationCount, accepted.Replayed)

	// 5. Inspect event detail and deliveries.
	detail, err := client.GetEvent(ctx, accepted.EventID)
	if err != nil {
		log.Fatalf("get event: %v", err)
	}
	fmt.Printf("event %s has %d deliveries\n", detail.ID, len(detail.Deliveries))
}
```

> **Custom Header Allowlist:** `http_headers` accepts only six lowercase custom headers (`x-tenant`, `x-tenant-id`, `x-trace-id`, `x-event-version`, `x-token-count`, `x-tokenizer-version`). Unsupported or credential-bearing header names are rejected with `400 invalid_headers`.

---

## 9. Equivalent `curl` Commands for Ingestion, History, and Manual Retry

### Ingest an Event (`POST /v1/events`)

```bash
curl -i -sS -X POST http://127.0.0.1:8080/v1/events \
  -H "Authorization: Bearer $HOOKFLOW_API_KEY" \
  -H "Content-Type: application/json" \
  -H "Idempotency-Key: order-created-ord_1001" \
  -d '{"event_type":"order.created","payload":{"app_event_id":"evt_ord_1001","order_id":"ord_1001","amount_cents":4200}}'
```

Re-sending the exact same request (even with different JSON key ordering/whitespace, thanks to RFC 8785 JCS canonicalization) within 72 hours returns `202 Accepted` with `HookFlow-Idempotent-Replay: true` and the identical response body. Reusing the key with a different canonical body returns `409 idempotency_key_conflict`.

### Inspect Events, Deliveries, and Attempts (`deliveries:read`)

```bash
# List recent events (never includes payload)
curl -fsS "http://127.0.0.1:8080/v1/events?type=order.created&page_size=20" \
  -H "Authorization: Bearer $HOOKFLOW_API_KEY"

# Inspect one event including stored payload and up to 100 delivery summaries
curl -fsS "http://127.0.0.1:8080/v1/events/<event-uuid>" \
  -H "Authorization: Bearer $HOOKFLOW_API_KEY"

# List deliveries filtered by state (pending|retrying|succeeded|failed|expired)
curl -fsS "http://127.0.0.1:8080/v1/deliveries?state=failed" \
  -H "Authorization: Bearer $HOOKFLOW_API_KEY"

# Inspect attempt history for a delivery (oldest first)
curl -fsS "http://127.0.0.1:8080/v1/deliveries/<delivery-uuid>/attempts" \
  -H "Authorization: Bearer $HOOKFLOW_API_KEY"
```

### Manually Retry a Terminal Failed Delivery (`deliveries:retry`)

Only deliveries in terminal `failed` state (unleased, unexpired event, active undeleted endpoint, active organization) are eligible. Supply a fresh caller-owned `Idempotency-Key`:

```bash
curl -i -sS -X POST "http://127.0.0.1:8080/v1/deliveries/<failed-delivery-uuid>/retry" \
  -H "Authorization: Bearer $HOOKFLOW_API_KEY" \
  -H "Idempotency-Key: manual-retry-001"
```

Using the Go SDK:

```go
retried, err := client.RetryDelivery(ctx, failedDeliveryID, "manual-retry-001")
```

HookFlow returns `201 Created` (or `200 OK` with `HookFlow-Idempotent-Replay: true` on replay) with `Location: /v1/deliveries/<new-delivery-id>` and a new `generation` (`>= 2`) linked via `parent_delivery_id`. The new generation snapshots the endpoint's **current** URL, safe headers, and signing secret.

---

## 10. Updating Endpoints (`If-Match`) and Rotating Secrets

`PATCH .../endpoints/{endpoint_id}` and `POST .../endpoints/{endpoint_id}/secret/rotate` require `If-Match` with the current Contract A strong `ETag` (`428` if missing, `412` with the current `ETag` if stale):

```go
// Pause endpoint and clear description (tri-state Null vs omitted).
updated, err := client.PatchEndpoint(ctx, orgID, ep.ID, ep.ETag, hookflow.PatchEndpointRequest{
	Description: hookflow.Null[string](),
	Status:      hookflow.Value(hookflow.EndpointStatusPaused),
})

// Rotate signing secret (requires independent endpoints:secrets:rotate scope).
rotated, err := client.RotateEndpointSecret(ctx, orgID, ep.ID, updated.ETag)
```

During secret rotation, configure your receiver with both the new secret (`HOOKFLOW_WEBHOOK_SECRET`) and the previous secret (`HOOKFLOW_WEBHOOK_PREVIOUS_SECRET`) until in-flight deliveries complete. See [docs/guides/webhook-signature-verification.md](webhook-signature-verification.md).

---

## 11. Local Development vs. Production Summary

| Area | Local Quickstart | Production Requirement |
| :--- | :--- | :--- |
| **KEK / Secret Custody** | Local file keyring (`HOOKFLOW_SECRET_KEYRING_PATH`) | KMS / Vault provider (not yet implemented; production mode fails closed) |
| **API Transport** | Plain HTTP on `127.0.0.1:8080` | TLS termination, strict ingress auth/rate limiting |
| **Receiver Deduplication** | Demo-only in-memory TTL map in `examples/webhook-receiver` | Durable shared storage (PostgreSQL `UNIQUE` constraint or Redis) keyed on signed `webhook-id` + signed payload business ID |
| **API Key Scoping** | Single multi-scope dev key | Separate least-privilege keys per workload (ingestion vs management vs history vs retry vs operations) |
| **Observability** | Loopback-bound `HOOKFLOW_METRICS_ADDR` | Protected internal scraping network and alerting |

---

## Next Steps

- [Webhook Signature Verification Guide](webhook-signature-verification.md)
- [OpenAPI 3.1.0 Specification](../../api/openapi.yaml)
- [Runnable Go Webhook Receiver Example](../../examples/webhook-receiver/README.md)
- [Configuration Reference](../operations/configuration.md) and [Operations Runbook](../operations/runbook.md)
