# HookFlow

HookFlow is a transactional-outbox webhook delivery system. Bundle 1 implements the PostgreSQL/RabbitMQ dispatch path: an application-managed AMQP connection, bounded Publisher, exact-pointer Worker, fixed-lease HTTP execution, and worker-hosted Recovery. Phase 6 adds the authenticated endpoint-management API, API-key authentication, secret rotation and subscription management on top of the existing schema. Phase 7 adds the authenticated `POST /v1/events` ingestion path (claim-first idempotency, fan-out and outbox in one transaction), a fixed 1 MiB request-body cap, and the OD-4 destination policy that blocks SSRF targets at create/PATCH and again on every delivery attempt. Phase 8A adds the organization-level subscription lifecycle (`GET`/`PUT`/`DELETE /v1/organizations/{organization_id}/subscription` and `…/subscriptions`) and CI security hardening. Phase 9 adds the authenticated, read-only delivery-history API (`GET /v1/events`, `GET /v1/events/{event_id}`, `GET /v1/deliveries`, `GET /v1/deliveries/{delivery_id}`, `GET /v1/deliveries/{delivery_id}/attempts`) behind an independent `deliveries:read` scope, with opaque keyset pagination and bounded sanitized diagnostics. Phase 10 adds `POST /v1/deliveries/{delivery_id}/retry`, which creates a new parent-linked Delivery generation from a terminal failed source without mutating the source Event, Delivery or Attempts, using a fresh snapshot of the current eligible Endpoint and the independent `deliveries:retry` scope. Phase 11 adds the read-only operational-observability API (`GET /v1/organizations/{organization_id}/operations/overview` and `…/operations/endpoints`) behind an independent `operations:read` scope; it derives exact aggregate delivery, latency, retry and per-endpoint indicators from persisted state over closed 1 h, 24 h, 7 d or 30 d windows without adding a migration or write path. Phase 12 adds the official standalone zero-dependency Go SDK (`sdk/go`), OpenAPI 3.1.0 specification (`api/openapi.yaml`), webhook signature verification guide, runnable Go webhook receiver example (`examples/webhook-receiver`), and end-to-end developer Quickstart.

**Current scope:** dispatch, ingestion, management, organization subscription lifecycle, delivery history/visibility, manual delivery retry, operational observability, developer experience (Go SDK, OpenAPI 3.1.0 spec, verification guide, receiver example, Quickstart), and development security. Production activation is not implemented. The API serves health, `POST /v1/events`, the `/v1` management routes, the five Phase 9 read routes, the Phase 10 `POST /v1/deliveries/{delivery_id}/retry` route and the two Phase 11 operations read routes; endpoint-secret readback and organization CRUD are not exposed. Phase 8A exposes an organization-level subscription/billing lifecycle (plan, status, period, trial and cancellation) without prices, invoices, quotas, entitlements or a payment provider. Development builds implement envelope encryption/decryption under a local file KEK and Standard Webhooks v1 signing for the Worker; `HOOKFLOW_DEPLOYMENT_MODE=production` fails closed because no production KEK provider exists. Empty-secret snapshots send unsigned HTTP only with the development-only `HOOKFLOW_ALLOW_UNSIGNED_DELIVERY=true` opt-in; otherwise they are dispositioned without HTTP. Network-level egress restriction, rate limiting, production KMS/Vault custody and production readiness remain outstanding; CI security automation is defined in `.github/workflows`, and nightly execution is not yet verified on GitHub. See `docs/operations/runbook.md`.

## Developer Experience (SDK, OpenAPI, Guides & Examples)

- **End-to-End Developer Quickstart:** [docs/guides/quickstart.md](docs/guides/quickstart.md)
- **Official Go SDK (`v0.2.0`):** [sdk/go/README.md](sdk/go/README.md)
- **OpenAPI 3.1.0 Specification:** [api/openapi.yaml](api/openapi.yaml)
- **Webhook Signature Verification Guide:** [docs/guides/webhook-signature-verification.md](docs/guides/webhook-signature-verification.md)
- **Runnable Go Webhook Receiver Example:** [examples/webhook-receiver](examples/webhook-receiver)

### Go SDK (`v0.2.0`)

The official HookFlow Go SDK (`github.com/metamin44/hookflow/sdk/go`) is a standalone, zero-dependency Go module (Go **1.26+**, module tag `sdk/go/v0.2.0`) providing a typed client for all HookFlow HTTP API routes and a Standard Webhooks v1 signature verifier (`github.com/metamin44/hookflow/sdk/go/webhook`).

```bash
go get github.com/metamin44/hookflow/sdk/go@v0.2.0
```

See [sdk/go/README.md](sdk/go/README.md) for client initialization and webhook verification examples, [docs/guides/quickstart.md](docs/guides/quickstart.md) for the end-to-end local walkthrough, and [docs/guides/webhook-signature-verification.md](docs/guides/webhook-signature-verification.md) for signing and rotation details.

## Prerequisites

- Go **1.27.4**
- Docker with Compose v2
- A local PostgreSQL 18 and RabbitMQ 4.4.1 environment (RabbitMQ 4.3.8 is the compatibility floor)

## Quickstart

### 1. Configure local secrets

```bash
test -f .env || cp .env.example .env
```

Edit `.env` and replace every placeholder. Confirm the RabbitMQ service/process settings, URL-encoding the password inside the AMQP URI:

```dotenv
HOOKFLOW_RABBITMQ_USER=hookflow
HOOKFLOW_RABBITMQ_PASSWORD=replace-with-a-different-random-local-password
HOOKFLOW_RABBITMQ_AMQP_PORT=5673
HOOKFLOW_RABBITMQ_MANAGEMENT_PORT=15673
HOOKFLOW_RABBITMQ_URI=amqp://hookflow:replace-with-a-different-random-local-password@127.0.0.1:5673/
HOOKFLOW_RABBITMQ_MANAGEMENT_URL=http://127.0.0.1:15673
```

The user/password variables configure the local `rabbitmq` service; the URI/URL configure HookFlow processes and must contain the same credentials and ports. A trailing `/` (or `/%2F`) denotes the default `/` vhost. `.env.example` includes every approved runtime default. Never commit `.env`, print credential-bearing URIs or publish `docker compose config` output.

The API and Worker also require the delivery-security block. Generate the development file KEK keyring once; it is created outside the repository with restricted permissions and is never overwritten:

```bash
./scripts/dev-keyring.sh ensure
```

Paste the absolute path it prints into `HOOKFLOW_SECRET_KEYRING_PATH` in `.env`. The keyring contains key material: do not commit it, print it or copy it into the repository.

Export the file into each terminal that runs a HookFlow process:

```bash
set -a
. ./.env
set +a
```

### 2. Start dependencies and migrate explicitly

```bash
./scripts/dev.sh
# Equivalent: docker compose up -d --wait postgres rabbitmq
go run ./cmd/migrate up
go run ./cmd/migrate version
```

`up` applies all pending migrations; the current schema has 14 units. The API does not migrate on startup. Compose pins PostgreSQL 18 and RabbitMQ 4.4.1 by digest, uses persistent named volumes, binds ports to loopback and waits for real health checks. Migration execution remains explicit.

### 3. Run the processes

Use separate terminals, with the exported environment in each:

```bash
go run ./cmd/api
go run ./cmd/outbox-publisher
go run ./cmd/worker
```

- API: `HOOKFLOW_API_ADDR`, default `:8080`; serves `GET /health/live`, `GET /health/ready`, `POST /v1/events`, endpoint/subscription management, organization subscriptions, read-only history, manual delivery retry, and operational observability routes.
- Publisher: validates topology/policy, claims pending outbox rows, publishes identifiers-only messages with mandatory confirms, and applies T1/T2/T3 fencing.
- Worker: consumes exact dispatch pointers, runs Recovery and the idempotency sweep, decrypts allowlisted endpoint secrets and signs the HTTP request; only empty-secret snapshots with the development unsigned gate enabled skip signing.

Check API readiness (database ping) and liveness:

```bash
curl -fsS http://127.0.0.1:8080/health/ready
curl -fsS http://127.0.0.1:8080/health/live
```

Publisher and Worker startup fails closed when required database, broker, topology, policy or delivery-security checks fail. They reconnect after startup using bounded exponential backoff; old channel generations are never reused.

### 4. Create an API key and manage endpoints

Management routes are authenticated by database-backed API keys; there is no HTTP route to create organizations or keys. Seed an `organizations` row for the tenant, then use the operator CLI:

```bash
go run ./cmd/apikey create -organization <org-uuid> -name local-admin \
  -scopes endpoints:write,endpoints:secrets:rotate
```

The command prints the raw token once on the `api_key:` line (43-character unpadded base64url). Store it in a secret manager or a mode-restricted file, never in Git or logs; only an Argon2id verifier is stored in PostgreSQL. Use it as `Authorization: Bearer <token>`:

```bash
export HOOKFLOW_TOKEN='<token>'
curl -fsS -X POST "http://127.0.0.1:8080/v1/organizations/<org-uuid>/endpoints" \
  -H "Authorization: Bearer $HOOKFLOW_TOKEN" \
  -H 'Content-Type: application/json' \
  -d '{"name":"orders","url":"https://example.test/webhooks","http_headers":{"x-tenant":"demo"}}'
```

The `201` response contains the `whsec_` secret exactly once and an `ETag`. PATCH and secret rotation need `If-Match` with the current strong tag (`428` when missing, `412` when stale, `400` when malformed; `*` is unconditional), and successful writes return the new tag. DELETE takes no validator and returns `204`. Rotate the secret with `POST …/endpoints/{endpoint-id}/secret/rotate` and the same `If-Match` rule. Subscriptions use `GET|POST …/endpoints/{endpoint-id}/subscriptions` and `DELETE …/subscriptions/{subscription-id}` with exact-match event types. List and revoke keys with `go run ./cmd/apikey list|revoke …`; see the [configuration reference](docs/operations/configuration.md) for scopes and limits.

### 5. Optional process metrics

`HOOKFLOW_METRICS_ADDR` enables a separate process-local Prometheus text endpoint on the API, Publisher or Worker. Empty/unset disables it; no metrics route is added to the public API mux. Use a different port per process:

```bash
HOOKFLOW_METRICS_ADDR=127.0.0.1:9090 go run ./cmd/api
HOOKFLOW_METRICS_ADDR=127.0.0.1:9091 go run ./cmd/outbox-publisher
HOOKFLOW_METRICS_ADDR=127.0.0.1:9092 go run ./cmd/worker
curl -fsS http://127.0.0.1:9090/metrics
curl -fsS http://127.0.0.1:9091/metrics
curl -fsS http://127.0.0.1:9092/metrics
```

An explicit host is required; wildcard binding is rejected. Bind to loopback or protect the listener with an approved network ACL/firewall policy. Metrics use fixed, low-cardinality names and must never contain entity IDs, payloads, credentials or secrets.

## Tests

With PostgreSQL and RabbitMQ running and the environment exported:

```bash
gofmt -l .
go vet ./...
go build ./...
go test ./... -count=1
go mod verify
go mod tidy -diff
go test -count=1 ./test/contract/...
(cd sdk/go && go vet ./... && go test -count=1 ./... && go mod verify)
(cd examples/webhook-receiver && go vet ./... && go test -count=1 ./... && go build .)
go test -tags=v8conf -count=1 ./internal/platform/jcs/...
vacuum lint --fail-severity warn api/openapi.yaml
golangci-lint run --config .golangci-security.yml ./...
(cd sdk/go && golangci-lint run --config ../../.golangci-security.yml ./...)
(cd examples/webhook-receiver && golangci-lint run --config ../../.golangci-security.yml ./...)
govulncheck -show=verbose ./...
gitleaks git --config .gitleaks.toml --redact=100 .
zizmor --offline --persona=pedantic --strict-collection .github/workflows
trivy config --config trivy.yaml --severity HIGH,CRITICAL --exit-code 1 .
shellcheck scripts/*.sh
bash scripts/dev-db_test.sh
go run ./cmd/migrate up
go test -tags=integration ./... -count=1 -p 1
```

`go mod tidy -diff` is verified for Go 1.27.4 and does not modify `go.mod` or `go.sum`. Integration packages must run serially because they require an isolated database. On Linux with CGO and GCC available:

```bash
CGO_ENABLED=1 go test -race ./... -count=1
CGO_ENABLED=1 go test -race -tags=integration ./... -count=1 -p 1
go test -run='^$' -fuzz='^FuzzDecode$' -fuzztime=45s ./internal/platform/secrets
```

CI defines the same integration suite against pinned PostgreSQL 18 and RabbitMQ 4.4.1 (with `-race`) and 4.3.8 service containers, fails if any required test is skipped, includes a down-14/up migration proof, runs `openapi` (`vacuum` + `./test/contract/...`), validates the standalone `sdk/go` and `examples/webhook-receiver` modules, runs bounded fuzzing for both `FuzzCanonicalize` (60s) and `FuzzDecode` (45s), and enforces blocking security gates (`security-lint` including per-module `depguard` isolation, `gitleaks`, `zizmor`, `trivy`, `shellcheck`, and pinned `govulncheck` v1.10.0) separately from advisory complexity/style lint. See [SECURITY.md](SECURITY.md) and [docs/operations/runbook.md](docs/operations/runbook.md) §9 for security policy, tool pins, false-positive handling, and Renovate update governance. `.github/workflows/nightly.yml` reuses the CI matrix daily at 02:17 UTC and by manual dispatch via `$/` self-repository syntax.

Local execution evidence (2026-11-24, Phase 6 and Phase 6.1): Go 1.27.4 build/vet and unit tests passed (25/25 test-bearing packages, 29 total); PostgreSQL 18.7 plus RabbitMQ 4.4.1 and 4.3.8 integration passed (28/28 test-bearing packages, 0 failures, 2 Windows-only POSIX-permission skips); Linux CGO race tests passed for the whole module (27/27 test-bearing packages, no data races). The management suite has 23 top-level tests (12 Phase 6 + 11 Phase 6.1). `go mod verify` passed and `go mod tidy -diff` was empty. golangci-lint v2.15.0 ran in Phase 6 as a tool and reported 17 advisory findings (13 pre-existing cyclomatic/cognitive-complexity findings, one `PatchEndpoint` cognitive-complexity finding, and 3 pre-existing `gosec` integer-conversion findings); lint cleanliness is not claimed and lint was not rerun in Phase 6.1. No new migration, local schema rollback or container recreation was needed or performed. See the dated architecture evidence and operations runbook for the remaining nightly-CI and production gates.

Phase 7 verification (2026-11-25) repeated the full suite after the Stage 5 documentation edits: 31 unit packages passed, 31 integration packages passed with 0 failures and the same 2 Windows-only skips, Linux container race passed with no data race, and `go mod verify`/`go mod tidy -diff` were clean. golangci-lint v2.15.0 reported 17 advisory findings, all in pre-existing code (none in Phase 7 code); lint cleanliness is still not claimed. No migration, schema change or infrastructure mutation was performed. The later hosted PR CI run `45681759235` passed on SHA `00a5a82cbc638411278b49f3bf57c55cde5bf2d8`; that is historical evidence for that exact pre-remediation SHA. Stage 8B subsequently passed hosted runs `45826121102` and `45826131425` for merged SHA `1128f1042e3d951265aa7a8479b2d42c19a7975d`.

Phase 9 verification (2026-11-26) in an LF checkout: `gofmt` clean, `go mod tidy -diff` empty, `go vet`/`go build` clean, 33 test-bearing unit packages passed, the full PostgreSQL 18/RabbitMQ 4.4.1 integration suite passed, and Linux CGO `go test -race` passed for all unit packages and the four Phase 9 history integration tests. golangci-lint v2.15.0 reported only the same 12 pre-existing advisory complexity findings, none in Phase 9 code; lint cleanliness is not claimed. No migration, schema change, dependency upgrade or infrastructure mutation was performed.

## Runtime contract and limits

- Dispatch exchange: durable topic `hookflow.dispatch`, routing key `delivery`.
- Work queue: durable shared quorum `hookflow.dispatch.q`.
- DLX/DLQ: durable direct `hookflow.dispatch.dlx` -> durable quorum `hookflow.dispatch.dlq`, routing key `delivery.failed`.
- Policy `hookflow-dispatch-dlq`: at-most-once dead-lettering, delivery limit 20; no delayed retry or replay.
- Broker bodies contain only schema version, organization/delivery/outbox UUIDs and dispatch sequence. Payloads and secrets remain in PostgreSQL.
- Retries are database-scheduled. Recovery may repair a missing outbox row, re-arm a failed current row, or create generation N+1 for eligible stale work. It never replays the DLQ.
- Management API: `/v1/organizations/{org}/endpoints` with create/list/get/PATCH/DELETE, `POST …/secret/rotate`, and endpoint subscriptions. Phase 8A adds `GET`/`PUT`/`DELETE /v1/organizations/{org}/subscription` and `GET /v1/organizations/{org}/subscriptions` for the current period and its append-only history. Phase 9 adds read-only `GET /v1/events`, `GET /v1/events/{event_id}`, `GET /v1/deliveries`, `GET /v1/deliveries/{delivery_id}` and `GET /v1/deliveries/{delivery_id}/attempts`. Phase 10 adds `POST /v1/deliveries/{delivery_id}/retry`. Phase 11 adds read-only `GET /v1/organizations/{org}/operations/overview` and `GET /v1/organizations/{org}/operations/endpoints`. All `/v1` routes require a bearer API key; no route starts with `/v1/` without authentication.
- Organization subscription writes require `billing:write`; reads require `billing:read` (implied by write). A plan change appends a new period and cancels its predecessor, while a same-plan status or period change rewrites the open row. There is no pricing, invoice, quota or entitlement enforcement in V1.
- Delivery-history reads require the independent `deliveries:read` scope (no wildcard, no reuse of endpoint scopes) and never write audit rows. Manual delivery retries require the independent `deliveries:retry` scope; retrying does not grant history visibility and a `deliveries:read` key cannot retry. Operational aggregates require the independent `operations:read` scope, which grants no event, delivery, endpoint or retry access; every operations route is scoped to the key's own organization and returns only derived counts, rates, latency percentiles and endpoint identifiers — never payloads, receiver URLs, headers or secrets. A retry accepts only a terminal failed source, preserves the original Event, Delivery and Attempts, creates one new pending Delivery generation linked to its immediate source, copies a fresh snapshot from the current eligible Endpoint, writes its own Outbox row and audit record, and replays the original new Delivery for a valid 72-hour idempotency key. Lists are keyset-paginated newest-first (events by `received_at`, deliveries by `created_at`, ties by `id`; attempts oldest-first by `attempt_number`), default 50 and maximum 100 rows. `next_cursor` is an opaque HMAC token bound to organization, route, filters and the caller's credential; it is never a database offset, and a tampered, reused-on-another-route or filter-mismatched cursor is `400 invalid_cursor`. Event lists never contain payloads; only `GET /v1/events/{event_id}` returns the stored payload. Diagnostics are redacted and bounded to 500 characters; receiver URLs, headers, body snippets, envelopes and key material are never returned.
- Endpoint writes use Contract A strong ETags and `If-Match`; a no-op PATCH is side-effect free. The active-endpoint ceiling defaults to 100 and is enforced under the organization row lock for create and `paused -> active`.
- Secrets are stored as `hfse1.` envelopes under the development file KEK and returned as `whsec_` tokens only at create/rotate time. The Worker decrypts and signs with Standard Webhooks v1 headers; it never returns secret material.
- D6/U25 architecture (D6-A…D6-G, U25-A…U25-D) is Owner-approved (2026-11-24) and the development implementation is in place. Production KMS/Vault custody and production readiness are **not implemented / not ready**: no production key custody, no KMS/Vault provider, no signing-key rotation beyond the keyring allowlist. Production mode fails closed at startup.

See [configuration reference](docs/operations/configuration.md) and [operations runbook](docs/operations/runbook.md). Production blockers, outage handling and safe DLQ inspection/drain procedures are documented in the runbook.
