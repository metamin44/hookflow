// Package hookflow provides the official zero-dependency Go SDK for the
// HookFlow HTTP API.
//
// The SDK covers all HookFlow /v1 routes (event ingestion, delivery history,
// manual delivery retry, endpoint management, endpoint subscriptions,
// organization subscriptions, and operational observability) as well as the
// unauthenticated /health/live and /health/ready probes.
//
// # Safety and Contract Guarantees
//
//   - Zero third-party dependencies: uses only the Go standard library.
//   - Explicit idempotency: IngestEvent and RetryDelivery require a caller-supplied
//     Idempotency-Key and never silently generate or replace it.
//   - Safe retries: automatic retries are disabled by default; when explicitly
//     enabled via WithGETRetryPolicy, retries apply strictly to GET requests and
//     never to mutations (POST, PATCH, PUT, DELETE).
//   - Redirect refusal: HTTP redirects are rejected by default so bearer API keys
//     are never forwarded to unexpected hosts.
//   - Optimistic concurrency: endpoint and organization-subscription methods
//     expose Contract A strong ETags and accept explicit If-Match validators.
//   - Secret redaction: Client formatting and APIError messages never disclose
//     API keys or signing secrets.
//
// For verifying inbound signed webhooks sent by the HookFlow Worker, see
// package github.com/metamin44/hookflow/sdk/go/webhook.
package hookflow
