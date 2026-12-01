# Operations runbook

## Scope and safety

This runbook covers the Bundle 1 PostgreSQL/RabbitMQ dispatch runtime, the Phase 6 management API, the Phase 7 ingestion API, the Phase 8A organization subscription lifecycle, the Phase 9 read-only delivery-history API, the Phase 10 manual delivery retry API, the Phase 11 read-only operational-observability API, the Phase 12 Go SDK / OpenAPI / receiver example / developer experience deliverables, and Phase 13 pre-production hardening. The API serves health endpoints, `POST /v1/events`, authenticated `/v1` endpoint/subscription/organization-subscription management, the Phase 9 event/delivery/attempt read routes, `POST /v1/deliveries/{delivery_id}/retry`, and the Phase 11 operational overview/endpoint-health routes; organization CRUD is absent. Local execution on 2026-11-24 passed PostgreSQL 18.7/RabbitMQ 4.4.1 and 4.3.8 integration, Linux unit race detection, and real blocked-AMQP-RPC race tests; subsequent Phases 7–12 passed hosted CI including a fresh disposable down-14/up migration proof, while production HA/outage drills remain pending. Advisory complexity/style lint (`golangci-lint run ./...`) remains separate from the blocking security lint gate (`.golangci-security.yml`).

The database is authoritative. RabbitMQ carries durable, identifiers-only pointers; the DLQ is telemetry, not a work queue or replay source. Delivery is at-least-once, so destinations must deduplicate.

## 1. Topology and policy

`cmd/broker-bootstrap apply` creates and configures this topology and dead-letter policy using privileged broker credentials (`configure` + RabbitMQ Management API). `cmd/broker-bootstrap verify` audits topology and policy read-only without mutating broker state. The Publisher and Worker run passive-only AMQP topology verification at startup and after reconnect in both development and production; they never declare exchanges, queues, bindings, or Management policies. Declaration/policy mismatches fail closed; an existing same-name policy is never overwritten.

| Object | Required declaration |
| --- | --- |
| Exchange `hookflow.dispatch` | Durable, topic, non-auto-delete, non-internal, no arguments |
| Work queue `hookflow.dispatch.q` | Durable quorum, non-auto-delete, non-exclusive, exactly `x-queue-type=quorum` |
| Work binding | `hookflow.dispatch` -> `hookflow.dispatch.q`, routing key `delivery` |
| Exchange `hookflow.dispatch.dlx` | Durable, direct, non-auto-delete, non-internal, no arguments |
| DLQ `hookflow.dispatch.dlq` | Durable quorum, non-auto-delete, non-exclusive, exactly `x-queue-type=quorum` |
| DLQ binding | `hookflow.dispatch.dlx` -> `hookflow.dispatch.dlq`, routing key `delivery.failed` |
| Policy `hookflow-dispatch-dlq` | Pattern `^hookflow\.dispatch\.q$`, apply-to `queues`, priority `0` |

The policy definition must contain exactly:

```text
dead-letter-exchange     = hookflow.dispatch.dlx
dead-letter-routing-key  = delivery.failed
dead-letter-strategy     = at-most-once
delivery-limit           = 20
```

There is no delayed-retry exchange, TTL retry scheduler, automatic DLQ consumer or replay tool. At-most-once dead-lettering can lose the DLQ copy; the PostgreSQL Delivery/Outbox state remains authoritative.

The AMQP body has exactly `schema_version`, `organization_id`, `delivery_id`, `dispatch_seq` and `outbox_id`, plus the fixed publishing properties and four application headers. It never contains the event payload or secret. RabbitMQ may append `x-acquired-count` and `x-delivery-count` on quorum redelivery; the Worker accepts those broker-owned counters but still rejects additional application headers. Management queue counters are sampled; use passive declarations or `rabbitmqctl` for immediate ready/consumer counts.

### Verify topology

Run from the repository root with the local environment exported:

```bash
docker compose ps
docker compose exec -T rabbitmq rabbitmq-diagnostics -q ping
docker compose exec -T rabbitmq rabbitmqctl version
docker compose exec -T rabbitmq rabbitmqctl list_exchanges -p / name type durable
docker compose exec -T rabbitmq rabbitmqctl list_queues -p / name type durable arguments messages_ready messages_unacknowledged
docker compose exec -T rabbitmq rabbitmqctl list_bindings -p / source_name destination_name routing_key
docker compose exec -T rabbitmq rabbitmqctl list_policies -p / name pattern apply-to definition priority
```

Confirm both queues are `quorum`, both exchanges are durable with the required types, and no competing policy controls any dead-letter key for `hookflow.dispatch.q`. Use the vhost from `HOOKFLOW_RABBITMQ_URI` if it is not `/`. Do not print the URI while checking it.

## 2. Management API operations

### API keys

Keys are created, listed and revoked only through the operator CLI; there is no HTTP key management and no organization CRUD route.

```bash
go run ./cmd/apikey create -organization <org-uuid> -name <label> \
  -scopes endpoints:write,endpoints:secrets:rotate [-expires 720h]
go run ./cmd/apikey list -organization <org-uuid>
go run ./cmd/apikey revoke -organization <org-uuid> -id <key-uuid>
```

`create` prints the raw token once; treat it as a secret and never paste command output into tickets or logs. The database stores an Argon2id PHC verifier, an 8-character prefix and scopes; there is no recovery path, so revoke and reissue a lost key. The CLI needs the PostgreSQL variables only.

Authentication behaviour: missing or malformed `Authorization` returns `401`; a valid key without the required scope returns `403 insufficient_scope`; unknown prefixes still perform a dummy verification (no prefix oracle); revoked and expired keys fail verification. Suspended organizations may list/get, patch name/description, pause, soft-delete endpoints, deactivate subscriptions, rotate secrets, cancel the organization subscription and revoke API keys, but are denied `POST /v1/events` ingestion, `POST /v1/deliveries/{delivery_id}/retry`, endpoint creation, activation, URL/header changes, subscription create/reactivate, organization-subscription create/replace and API-key creation. Archived organizations may read under the existing policy but are denied every tenant write, including `POST /v1/events`, `POST /v1/deliveries/{delivery_id}/retry`, endpoint changes/soft-delete, subscription create/reactivate/deactivate, organization-subscription changes/cancellation, rotation and API-key creation/revocation.

Scopes: `endpoints:read` (list/get endpoints and subscriptions), `endpoints:write` (endpoint and subscription writes; implies read; does not grant rotation), `endpoints:secrets:rotate` (rotation only), `billing:read` (read the organization subscription and its history), `billing:write` (create, replace and cancel the organization subscription; implies billing read), `deliveries:read` (the Phase 9 event/delivery/attempt read routes only; independent of every other scope), `deliveries:retry` (`POST /v1/deliveries/{delivery_id}/retry` only; independent of `deliveries:read` and every other scope), `operations:read` (the two Phase 11 operational-observability routes only; independent of `deliveries:read` and every other scope), and `events:write` (`POST /v1/events`; default when `-scopes` is omitted at creation or a persisted scope array is empty). Explicit blank, unknown, or wildcard scope strings are rejected fail-closed at key creation, and a persisted row containing only unrecognized scopes grants zero privileges (`403 insufficient_scope`).

### Organization subscription lifecycle

```text
GET    /v1/organizations/{org}/subscription     current open period
PUT    /v1/organizations/{org}/subscription     create or replace the current period
DELETE /v1/organizations/{org}/subscription     cancel the current period
GET    /v1/organizations/{org}/subscriptions    append-only history, newest first
```

`PUT` is a full replacement with `plan` (`free`, `pro`, `enterprise`), `status` (`trialing`, `active`,
`past_due`, `incomplete`), and optional RFC 3339 `current_period_start`, `current_period_end` and `trial_ends_at`.
`current_period_end` requires a start and must be later than it. `canceled` is not accepted in `PUT`; use `DELETE`.
When an open period exists, `PUT` requires `If-Match` with the strong ETag from `GET`/`PUT` (`428` when absent,
`412` with the current ETag when stale); an `If-Match` on a missing subscription is `412`. A plan change appends a
new open row and cancels the previous row, preserving history. A same-plan change rewrites the open row. A
completely unchanged `PUT` writes no audit row and returns the current ETag. `DELETE` returns the canceled period,
and a repeated `DELETE` or `GET` after cancellation is `404`. There is no pricing, invoice, quota, entitlement or
payment-provider integration.

### Ingestion API (`POST /v1/events`)

The organization is derived from the API key; there is no organization path. Required inputs: one
`Idempotency-Key` header (1–200 UTF-8 bytes, no control characters) and a JSON object body whose `payload`
member is also an object. Document-level `{"event_type": "...", "payload": {...}}` members follow the approved
schema in overview §5.1/§5.5.

| Observation | Meaning | Action |
| --- | --- | --- |
| `202` with `destination_count` | Committed; deliveries created for every active matching subscription. `0` is normal for a non-matching event. | None. |
| Replay `202` + `HookFlow-Idempotent-Replay: true` | Same key and same fingerprint within 72 h; no new rows. | None. |
| `409 idempotency_key_conflict` | Same key, different fingerprint. | Use a new key for the new body. Do not retry blindly. |
| `400 payload_too_large` | Body exceeded the fixed 1 MiB cap; `Connection: close` is set. | Reduce the body; the cap is not configurable. |
| `400 invalid_json_document` / `duplicate_json_key` / `integer_out_of_safe_range` / `non_finite_number` | Rejected before the idempotency claim. | Fix the document; no state was written. |
| `403 organization_suspended` / `organization_archived` | Tenant cannot accept events. | Resolve tenant state. |

The `202` body is byte-identical across replay and is returned only after commit. JSONB normalizes
whitespace/formatting, so the delivered body is the parsed value, not the original bytes. API keys are tenant
scoped: a key for another organization cannot address this one.

### Delivery history and visibility (`deliveries:read`)

```text
GET /v1/events                                  event list; never includes payloads
GET /v1/events/{event_id}                       event metadata + stored payload + delivery summaries
GET /v1/deliveries                              delivery list with bounded diagnostics
GET /v1/deliveries/{delivery_id}                delivery detail
GET /v1/deliveries/{delivery_id}/attempts       attempt history for one delivery
```

All five routes are read-only, require the independent `deliveries:read` scope and are scoped to the key's own
organization (there is no organization path). They never write audit rows or any other state. Every response carries
`Cache-Control: no-store`; unknown, malformed and cross-tenant identifiers all return the same `404 not_found`.
Read requests cannot reach ingestion, delivery execution, retry scheduling, the Publisher or the Worker.

Filters (all optional; an unrecognized or duplicated query parameter is `400 unknown_filter` / `invalid_filter`):

- `/v1/events`: `type` (exact event type), `endpoint_id` (events with at least one delivery to that endpoint),
  `received_from` / `received_to` (RFC 3339; `from` inclusive, `to` exclusive), `cursor`, `page_size`.
- `/v1/deliveries`: `endpoint_id`, `state` (`pending`, `retrying`, `succeeded`, `failed`, `expired`),
  `created_from` / `created_to` (same half-open window), `cursor`, `page_size`.
- `…/attempts`: `cursor`, `page_size` only.

Invalid values return `400` with `invalid_event_type`, `invalid_endpoint_id`, `invalid_state`,
`invalid_time_window` (unparsable timestamp or `from >= to`), `invalid_filter`, `invalid_cursor` or
`invalid_page_size`.

Pagination is opaque keyset pagination. Omitting `page_size` returns 50 rows; the maximum is 100; anything else is
`400 invalid_page_size`. When more rows exist the response includes `next_cursor`; pass it back unchanged in
`cursor`. The cursor is an HMAC-signed token derived from the caller's bearer token and bound to the organization,
route, resource and filter set. It contains no database offsets or mutable row details and has no expiry. Tampering,
using another key's cursor, changing filters between pages, or replaying an events cursor on the deliveries route is
`400 invalid_cursor`; restart without `cursor`. Ordering is stable and deterministic: events by
`received_at DESC, id DESC`, deliveries by `created_at DESC, id DESC`, and attempts by `attempt_number ASC`
(oldest first). New rows inserted ahead of an open listing are not seen by later pages of that listing; rows that
were visible when a listing started are neither duplicated nor skipped.

Event list rows contain `id`, `type`, `received_at`, `created_at` and a per-state `delivery_summary` count. Event payloads are returned only in the single-event response (`payload`, `destination_count`, up to 100 delivery summaries with `deliveries_truncated` when clamped); ingestion HTTP headers are never persisted or returned. Delivery summary rows expose `state`, `attempt_count`, retry timing (`next_attempt_at`, `last_attempt_at`, `completed_at`), `last_response_status`, `in_progress` (derived from an unexpired dispatch lease), `lease_expires_at` (when leased), and at most 500 characters of sanitized `diagnostic`; the delivery detail response adds `event_type` and `updated_at`. Attempts expose only `attempt_number`,
`outcome`, `response_status`, `error_class`, bounded `error_message`, `duration_ms` and timestamps. Receiver URLs,
request/response headers, response-body snippets, secret envelopes, API-key material and credential-bearing
diagnostics are never returned; stored diagnostics pass the shared redactor (`[REDACTED]`) before truncation.

Troubleshooting: a cursor created with different filters or another API key is rejected by design — restart the
listing. A `404` on an ID that exists elsewhere means the key belongs to a different organization. If a delivery
shows `in_progress: true` but no attempt progress, inspect the dispatch lease and Worker logs (see §3 onwards); the
read API itself has no repair action.

### Manual delivery retry (`deliveries:retry`)

```text
POST /v1/deliveries/{delivery_id}/retry
Authorization: Bearer <key with deliveries:retry>
Idempotency-Key: <1–200 characters>
```

The route has no request body. It creates one **new** `deliveries` row in the same
`(event_id, endpoint_id)` lineage with `generation = MAX(generation) + 1` and `parent_delivery_id` pointing at
the delivered source, plus its own initial `outbox_messages` row and exactly one `delivery.retried` audit row.
The source Delivery, its Attempts, the Event and `events.destination_count` are never updated. The new row takes a
fresh immutable snapshot (URL, sanitized custom headers, encrypted secret) from the Endpoint's **current** state and
records the currently active matching subscription, or NULL if none matches.

The source must be terminal `failed`, and the endpoint must still exist, not be soft-deleted and be active. An
expired event, a live dispatch lease, or a paused/deleted endpoint is rejected; every rule is rechecked after the
organization → endpoint → source-delivery locks. Responses: `201` with the new Delivery view and a `Location`
header; `200` with `HookFlow-Idempotent-Replay: true` for a valid replay within the 72-hour key window; `404` for
an unknown, malformed or cross-tenant source; `403 insufficient_scope` without the scope; `409` for
`idempotency_key_conflict` (same key used for a different source), `delivery_not_retryable`, `delivery_leased`,
`event_expired` or `endpoint_ineligible`; `403 organization_suspended` / `organization_archived`. Every retry
response carries `Cache-Control: no-store` and never includes the URL, headers, secret envelope or payload.

A failed retry generation is itself a terminal failed Delivery and can be retried, producing the next generation
in the chain. Retries do not reopen or re-send the original delivery, do not create a second Event, and do not
change the ingestion idempotency key space. The 72-hour retry-key window is independent of the 90-day event
retention; an expired key is discarded on next use and no longer replays.

### Operational observability (`operations:read`)

```text
GET /v1/organizations/{org}/operations/overview?window=24h
GET /v1/organizations/{org}/operations/endpoints?window=24h&limit=50
```

Both routes are read-only, require the independent `operations:read` scope, are scoped to the key's own
organization and carry `Cache-Control: no-store`. They never write audit rows or any other state and never return
payloads, receiver URLs, headers, secrets, envelopes or response-body snippets. Unknown or duplicated query
parameters are `400 unknown_filter` / `invalid_filter`.

`window` is closed: `1h`, `24h`, `7d` or `30d`, default `24h`. Every read is anchored to the current UTC second,
and the window is half-open `[from, to)`. `overview` also reports an equally sized `previous_window` for comparison.
`limit` on the endpoint route is 1–100, default 50.

**Overview** (`overview` from persisted rows, no sampling):

| Field | Source of truth and denominator |
| --- | --- |
| `events_accepted` | `count(*)` of `events` rows whose `received_at` falls in the window. Each ingested Event is counted once; a retry generation never adds an Event, and `events.destination_count` remains the generation-1 fan-out count. |
| `deliveries.total` / `initial` / `retry` | Deliveries whose `created_at` falls in the window. `initial` is `generation = 1`; `retry` is `generation > 1` (Phase 10 generations). Status counts are the states observed at read time for that same cohort. |
| `deliveries.terminal` / `success_rate` | `terminal = succeeded + failed + expired`; `success_rate = succeeded / terminal`, `null` when nothing is terminal. An expired delivery could not complete before event retention and counts as not successful. |
| `previous_deliveries` | The same cohort fields for the immediately preceding window. |
| `latency.attempts` / `avg_ms` / `p95_ms` | `delivery_attempts` rows with a recorded `duration_ms` whose `started_at` falls in the window. Percentiles are exact (`percentile_cont`) over at most the most recent 10,000 attempts; `sampled` is `true` when the window held more and `attempts` then reports 10,000. |
| `retries` | Phase 10 generations (`generation > 1`) created in the window, with `succeeded`, `failed`, `expired`, `in_progress` and the same terminal-denominator `success_rate`. |

**Endpoint health** lists only non-deleted endpoints with at least one delivery created in the window, ordered by
failed count, then expired, then volume. Each row reports the window cohort, `success_rate`, `last_succeeded_at` /
`last_failed_at` and the corresponding delivery IDs inside the window, plus `consecutive_failures`: the number of
trailing `failed`/`expired` terminal deliveries before the most recent success, inspected over at most the 50 most
recent terminal deliveries per endpoint. `last_succeeded_at` and `last_succeeded_delivery_id` are the most recent
`succeeded` delivery; `last_failed_at` and `last_failed_delivery_id` are the most recent delivery in state `failed`
specifically. An `expired` delivery moves `consecutive_failures` and the endpoint's `expired` count but does not
set `last_failed_*`, because it never reached the receiver. `streak_capped` is `true` when all 50 inspected
deliveries failed, so the real streak may be longer. `truncated` is `true` when more endpoints had activity than
`limit` allowed.

These are **observed delivery outcomes**, not endpoint availability: a quiet endpoint (no deliveries in the window)
is omitted rather than reported healthy, and no probe, SLA or uptime percentage is implied. Aggregates cover only
data still present in `deliveries` / `delivery_attempts`. The documented 90-day retention is a policy horizon; this
repository still wires only the 72-hour idempotency sweep, so Events, Deliveries and Attempts are not purged
automatically. If an operator purges or archives rows out of band, older windows make the aggregates incomplete or
empty, and nothing reconstructs discarded rows. Only read-only indexes are used (`idx_events_org_received`,
`idx_deliveries_org_created`, `idx_attempts_org_started`, `idx_deliveries_endpoint_state`); the read does not
inspect payloads or secrets, and its scans are bounded by the requested window and the organization's endpoints.

### Destination policy (OD-4) and private endpoints

Endpoint create/PATCH validates the URL syntax and rejects literal private, loopback, link-local, multicast,
unspecified, documentation and otherwise reserved addresses with `400 invalid_url`; HTTPS on port 443 only, and
no userinfo, fragment or IPv6 zone. A hostname also gets a bounded 2 s DNS preflight: a prohibited answer is
`400 invalid_url`; a DNS failure is allowed because the delivery attempt enforces the policy again.

At delivery time, the Worker resolves every A/AAAA answer with the request context, rejects any prohibited
answer (including a mixed public/private set) and any zone, pins an allowed literal address for the dial,
verifies the connected remote address, keeps the hostname for TLS SNI/verification, ignores proxy environment
variables, does not follow redirects and revalidates on every retry. A disallowed destination is a permanent
pre-HTTP failure: terminal `failed`, no attempt row, no `attempt_count` increment, no retry outbox row, and the
`hookflow_worker_destination_disallowed_total` metric. DNS failures stay transient (`dns` classification) and
are retried. Endpoints that already pointed at private addresses fail closed without snapshot rewriting; there
is no backfill. This application policy is not a substitute for network-level egress restriction.

### Endpoint writes and ETags

Reads return a strong `ETag` (`"hf1-…"`). PATCH and secret rotation require `If-Match`; `DELETE` is unconditional:

- absent header → `428 precondition_required`;
- malformed tag → `400 invalid_if_match`;
- stale tag or weak tag → `412 precondition_failed` with the current `ETag` header;
- `*` → unconditional write.

A PATCH whose fields equal the stored state performs no `UPDATE`, writes no audit row, ignores the ceiling and returns the current `ETag`. Concurrent writers surface as `412`, not as lost updates; re-read and retry. Malformed bodies, duplicate JSON object keys (`duplicate_json_key`), unknown fields, and reserved fields (`id`, `organization_id`, `secret`, `secret_encrypted`, `signing_scheme`, `timeout_ms`, `max_attempts`, timestamps) are rejected with `400`; request bodies above 1 MiB are rejected with `413 payload_too_large`.

### Organization subscription writes and ETags

The current organization subscription is a single-resource `GET`/`PUT`/`DELETE` under
`/v1/organizations/{org}/subscription`, with append-only history at `…/subscriptions`. When an open period exists,
`PUT` uses the same `If-Match` discipline as PATCH: absent → `428`, stale or weak → `412` with the current `ETag`,
`*` → unconditional. An `If-Match` sent while no subscription exists → `412`. A no-op `PUT` writes no audit row and
returns the current `ETag`. A plan change appends a new period and cancels the previous row; a same-plan change
rewrites the open row. `DELETE` cancels without requiring `If-Match`; a second `DELETE` is `404`.

### Active-endpoint ceiling

`HOOKFLOW_MAX_ACTIVE_ENDPOINTS_PER_ORG` (default `100`) is enforced inside one transaction: lock the `organizations` row `FOR NO KEY UPDATE`, count live `active` endpoints, then write. Only create and `paused -> active` can hit the cap and return `409 active_endpoint_cap`. That lock mode does not block delivery fan-out foreign-key checks (`FOR KEY SHARE`). Lowering the limit never pauses or deletes existing endpoints.

### Secret rotation

Creation and rotation return a `whsec_` token exactly once; the stored value is an `hfse1.` envelope wrapped by the current file KEK. Rotation reads the endpoint and validates `If-Match`, wraps the new secret **without holding database locks**, then re-opens the transaction, re-checks organization status and `If-Match`, and only then updates `secret_encrypted` and writes `endpoint.secret_rotated`. A concurrent change discards the wrapped envelope and returns `412`; never bypass that check. Rotating does not alter delivery snapshots: in-flight deliveries keep the secret captured at fan-out.

The API and Worker must use the same keyring and an allowlist that contains every kid still referenced by stored envelopes. Back up the keyring or stored secrets become unrecoverable; keep old kids allowlisted until their envelopes are actually replaced or purged.

### Audit and troubleshooting

Every successful management write appends an `audit_logs` row with `actor_type='api_key'`, the key id, a target, the request host and a bounded user agent; `metadata` contains only changed field names, `event_type`, `name`, or plan/status labels. Header values and secrets are never recorded.

```sql
SELECT occurred_at, action, actor_id, target_type, target_id, metadata
FROM audit_logs
WHERE organization_id = '<org-uuid>'
ORDER BY occurred_at DESC
LIMIT 50;
```

Tenant isolation is path-based: a key may only address its own organization, and cross-organization or non-UUID identifiers return `404` (never `403`, to avoid existence disclosure). There is no admin endpoint to repair state; use the CLI and SQL under change control.

## 3. Readiness and reconnect

### Readiness signals

```bash
curl -fsS http://127.0.0.1:8080/health/live
curl -fsS http://127.0.0.1:8080/health/ready
curl -fsS http://127.0.0.1:9090/metrics
curl -fsS http://127.0.0.1:9091/metrics
curl -fsS http://127.0.0.1:9092/metrics
```

- `/health/live` means the process operational listener is serving. On API (`:8080`), `/health/ready` verifies PostgreSQL reachability (it says nothing about RabbitMQ).
- On Worker and Publisher operational listeners (`HOOKFLOW_METRICS_ADDR`), `/health/live` returns `200` while the process is up, and `/health/ready` returns `200` only when both PostgreSQL (`Ping`) and the broker session (`hookflow_worker_ready=1` / `hookflow_publisher_ready=1`) are ready (`503` otherwise).
- `hookflow_publisher_ready=1` means a Publisher channel generation is established.
- `hookflow_worker_ready=1` means a Worker channel generation/consumer path is established.
- Publisher `hookflow_publisher_reconnect_total`, `hookflow_publisher_unknown_total`, `hookflow_publisher_returned_total` and Worker `hookflow_worker_reconnect_total`, `hookflow_worker_rejected_total`, `hookflow_worker_stale_handle_total`, `hookflow_kek_unwrap_total`, `hookflow_kek_unwrap_errors_total` help identify broker churn and secret-provider issues.
- Portable Prometheus alert rules and a Grafana dashboard template live in `deployments/monitoring/prometheus-alerts.yaml` and `deployments/monitoring/grafana-dashboard.json`. Worker logs Recovery pass reports (`selected`, `applied`, `deferred`, `ineligible`, `oldest_candidate_age`, `duration`) and invocation summaries.

The Publisher and Worker use application-managed reconnect; amqp091-go automatic recovery is disabled. After loss they discard the connection/channel generation, wait full-jitter exponential backoff between the configured minimum and maximum, dial again, and re-verify topology/policy. Publisher confirm/return mappings and Worker delivery handles are generation-owned and are never moved to a new channel.

Worker QoS is per-consumer with `global=false`. RabbitMQ 4.3.8 and 4.4.1 accepted `global=true` but behaved per-consumer/ignored the global setting; the implementation deliberately uses `false`.

### Broker outage

1. Check broker health, queue/policy declarations and process logs without exposing credentials.
2. Initial startup fails closed if the broker/topology/policy cannot be verified. After startup, processes remain alive and reconnect with bounded backoff.
3. Publisher treats timeout, nack, return, close, cancellation or ambiguous confirmation as failure/unknown. It never commits T2 `published` without a positive confirm and post-confirm return drain. A broker may have accepted an ambiguous publish, so duplicates remain possible.
4. Worker waits within its work budget for in-flight database dispositions before reconnecting. If a live pointer arrives while its matching Outbox row is still `publishing` (before Publisher T2), it is held without ACK/reject/HTTP and requeued by channel close, not misclassified as a stale generation. Closing a channel requeues unacknowledged deliveries; stale generation handles cannot acknowledge a replacement channel. Independent connection deadline watchers interrupt blocked AMQP RPCs/socket writes without waiting for application ownership mutexes.
5. Transient database/infrastructure failures use `reject(requeue=true)`, not normal `basic.nack`. Rejections increment quorum delivery count; repeated rejects can reach the delivery limit and dead-letter the pointer.
6. After recovery, confirm ready metrics return to `1`, queue depth stops growing, and Recovery continues from database state. Do not replay the DLQ.

### PostgreSQL outage

- API readiness returns `503`; liveness can remain `200`.
- Publisher claim/finalisation failures leave fenced state for retry/T3 cleanup. If failure accounting cannot commit, the expired-lease reaper remains the cleanup path.
- Worker cannot establish a durable disposition and rejects/requeues. Restore the database before forcing broker changes.
- Recovery logs database-class errors and tries again on the next fixed-delay cadence; errors do not permanently stop the scheduler.

### HTTP/network uncertainty

A timeout or lost completion response is not proof that the destination did not receive the request or that the database did not commit. The Worker records an uncertain/stale outcome as appropriate and may requeue. Expect duplicate delivery and deduplicate using the cryptographically signed `webhook-id` header for automatic retries of the same delivery, plus an application-owned event ID embedded inside the signed JSON payload for business-level deduplication across manual retry generations (never rely on unsigned `X-HookFlow-Event-Id` or `X-HookFlow-Dispatch-Sequence` headers for security-sensitive deduplication — see [webhook-signature-verification.md](../guides/webhook-signature-verification.md)).

## 4. Recovery and generation N+1

Every Worker runs Recovery immediately, then waits a full cadence after each completed invocation. Invocations do not overlap within one process; multiple replicas are safe through `FOR UPDATE SKIP LOCKED`, deterministic ordering, short transactions and fences.

Pass order is fixed:

1. **Expire:** unexpired-work filter is inverted: an expired Event terminalises a pending/retrying Delivery even when its Worker lease is still valid. No attempt, count, retry or new generation is created; the late Worker is fenced.
2. **Repair:** for due, unexpired, unleased work whose current generation has no outbox row, insert a same-generation dispatch intent with conflict protection.
3. **Re-arm:** for due, unexpired, unleased work whose current-generation outbox row is `failed`, reset that row to `pending` with zero attempts and gated `available_at`.
4. **Stale:** for eligible expired-lease work, or due unleased work with a sufficiently old current-generation `published` outbox row, clear the lease, advance `dispatch_seq` to N+1 and insert a new N+1 outbox row. The old N row is preserved.

Default budgets: cadence `60s`, total `45s`, pass windows `12/10/10/8s`, candidate caps `500/250/250/100`, stale-published threshold `5m`. Repeated `oldest_candidate_age` growth, exhausted budgets, or persistent zero progress requires investigation; no automated paging exists yet.

A DLQ arrival alone does **not** create N+1. Recovery evaluates persisted Delivery/Outbox predicates. Never copy a DLQ body into the work queue to simulate recovery.

## 5. DLQ inspection and manual drain

### Inspect without removing messages

```bash
docker compose exec -T rabbitmq rabbitmqctl list_queues -p / name messages_ready messages_unacknowledged
```

The management image exposes container port `15672`; local Compose publishes it on `127.0.0.1:${HOOKFLOW_RABBITMQ_MANAGEMENT_PORT:-15673}`. The following read requeues inspected messages (`ack_requeue_true`) and truncates bodies; it does not replay them. `RABBITMQ_ADMIN_USER` and `RABBITMQ_ADMIN_PASSWORD` below are operator-provided management credentials, not HookFlow process variables. Do not enable shell tracing or paste the response into public logs.

```bash
curl --fail --silent --show-error --config - \
  "http://127.0.0.1:${HOOKFLOW_RABBITMQ_MANAGEMENT_PORT:-15673}/api/queues/%2F/hookflow.dispatch.dlq/get" \
  --header 'Content-Type: application/json' \
  --data '{"count":10,"ackmode":"ack_requeue_true","encoding":"auto","truncate":1024}' <<EOF
user = "${RABBITMQ_ADMIN_USER}:${RABBITMQ_ADMIN_PASSWORD}"
EOF
```

For each sampled message record only the identifiers needed for investigation: `outbox_id`, `delivery_id`, `dispatch_seq`, routing key, and dead-letter reason/count in `x-death`. Compare them with the corresponding PostgreSQL `deliveries` and `outbox_messages` rows. The body should contain no payload or secret; stop and investigate if it does.

### Manual drain (destructive, no replay)

1. Obtain operator approval and pause the affected Publisher/Worker as appropriate so new arrivals do not race the drain.
2. Export the identifier/death-reason inventory to an access-controlled incident record. Do not export payloads, secrets or credentials.
3. Reconcile each Delivery in PostgreSQL. Recovery, not the DLQ, decides whether a new generation is eligible.
4. Drain only the selected DLQ messages through the management API with `ack_requeue_false`:

```bash
curl --fail --silent --show-error --config - \
  "http://127.0.0.1:${HOOKFLOW_RABBITMQ_MANAGEMENT_PORT:-15673}/api/queues/%2F/hookflow.dispatch.dlq/get" \
  --header 'Content-Type: application/json' \
  --data '{"count":1000,"ackmode":"ack_requeue_false","encoding":"auto","truncate":1024}' <<EOF
user = "${RABBITMQ_ADMIN_USER}:${RABBITMQ_ADMIN_PASSWORD}"
EOF
```

5. Confirm `messages_ready=0`, resume processes, and verify Publisher/Worker readiness and database Recovery progress.

Draining permanently removes the broker copy but changes no Delivery or Outbox state. **Never republish a DLQ message to `hookflow.dispatch`.** There is no approved replay operation.

## 6. Shutdown and restart

Send `SIGTERM` (or `SIGINT` locally) to the process; do not use `kill -9` during normal operation.

- API uses bounded HTTP server timeouts (`ReadHeaderTimeout=5s`, `ReadTimeout=15s`, `WriteTimeout=30s`, `IdleTimeout=60s`) and a 15-second default graceful HTTP shutdown, closes its metrics listener under a fresh bounded context, and closes PostgreSQL under a bounded deadline only after all active handlers have returned (if a stuck handler remains active at the deadline, the pool is left open and shutdown reports failure).
- Publisher uses a 10-second shutdown wait, releases untouched claimed outbox rows back to `pending` under a fresh bounded cleanup context without consuming `attempts`, stops publishing a batch before lease expiry, and closes its broker session and PostgreSQL pool only after `Relay.Run` returns (otherwise leaving the pool open and reporting failure). Any uncommitted leases remain fenced and are handled by T3.
- Worker dynamically derives its shutdown timeout from `(LEASE_DURATION - SHUTDOWN_RESERVE) + min(workBudget, 10s) + HOOKFLOW_RABBITMQ_CONNECT_TIMEOUT + 5s` with a 35-second floor (40 seconds at default 30-second lease); in-flight work has a budget of `LEASE_DURATION - SHUTDOWN_RESERVE` (20 seconds at defaults). Every processor goroutine is tracked. Settlement admission and force-stop share one mutex-protected state transition: once force-stop wins, no new database (`Complete`, pre-HTTP, lease release) or broker settlement can start. Admitted operations remain tracked until they actually return, and broker settlement is admitted atomically with connection deadline watching scoped strictly to AMQP settlement I/O (not per-delivery HTTP execution). The Worker never issues a normal nack. If the budget is exhausted, it force-cancels work and allows one further bounded cancellation drain (at most 10 seconds). Closing the channel requeues still-unacknowledged work. Cancellation also interrupts prefetch-semaphore admission so a full window cannot bypass the drain deadline. Broker settlement I/O runs outside the generation state lock so bounded channel/connection cleanup cannot be blocked by a stuck ACK/reject. PostgreSQL is closed only after `Consumer.Run` and every database-using component (Recovery and the idempotency sweep) have returned and the consumer is quiescent, including on timeout paths. If tracked work is still active at the deadline, shutdown reports failure and the process must terminate without explicitly closing PostgreSQL underneath that work; do not treat this as a clean shutdown.
- Orchestration termination grace must exceed the Worker's worst-case drain and cleanup needs. A forced kill can cause redelivery and duplicate HTTP; receivers must deduplicate.

After restart, verify migrations (`go run ./cmd/migrate version`), PostgreSQL readiness, RabbitMQ topology/policy, Publisher/Worker ready metrics and Recovery logs. A dirty migration state is preserved for inspection; do not force it.

## 7. Secret and diagnostic redaction

- Supply secrets through a secret manager or a mode-restricted local `.env`; never commit or echo them. Keep AMQP URIs, DSNs, authorization headers and curl config out of logs.
- Structured process logs go to stdout as JSON. Do not raise HTTP execution to debug in production without reviewing identifier exposure.
- Broker messages and metrics contain no payloads/secrets and no entity-ID labels. API, Publisher and Worker metrics use separate optional listeners; no public API metrics route exists. Keep metric listeners on loopback or behind an approved network ACL/firewall policy.
- Endpoint API responses redact historical credential-bearing and unsupported custom headers while ETags continue to cover full stored state. New Delivery snapshots omit those headers, and the Worker filters recognized legacy credential headers before transmission without rewriting snapshots. Historical rows are not cleaned up by this remediation; real historical credentials require a separately authorized inventory and rotation exercise.
- Stored HTTP diagnostics retain only `Content-Type`, `Retry-After` and `Date` response headers plus a bounded, heuristically redacted response snippet. Arbitrary binary/unstructured content is not guaranteed to be fully scrubbed; restrict database access accordingly.
- A nonempty `secret_encrypted` value that fails decryption returns secret-unavailable before HTTP. The Worker performs fenced, fresh-time decrypt-failure handling with deterministic pacing and no attempt/count increment. Empty-secret snapshots are sent unsigned only when `HOOKFLOW_DEPLOYMENT_MODE=development` and `HOOKFLOW_ALLOW_UNSIGNED_DELIVERY=true`; production mode is rejected at startup by this build, so do not rely on a mode flag alone as a security boundary.
- API keys and `whsec_` endpoint secrets are credentials. Never log `Authorization` headers, key material, keyring contents or the `api_key:` CLI output. `cmd/api` logs request method, path and error type only.

## 8. Production blockers

Production activation is **not approved**. Phase 14 Batches 1, 2, 3A, 4, 5, and 6A hardened database indexing/locking, explicit deployment modes, TLS/pool boundaries, passive broker verification, provider-neutral KEK lifecycle tooling (`cmd/kek-audit`, `cmd/kek-rewrap`), bounded retention purging, SSRF IPv4-translated IPv6 blocking + network egress templates, in-process rate limiting + opt-in auth caching, Distroless packaging, probes/monitoring/K8s manifests, and local chaos/logical backup verification. Resolve and verify all remaining production blockers before approving production activation:

- **Production KMS / Vault KEK custody (Batch 3B):** `kek.NewProvider` fails closed in `production` because no production KMS/Vault adapter is implemented yet; only the development `file` provider exists. Production activation requires implementing and verifying the approved KMS/Vault provider. See `docs/architecture/d6-u25-decision-proposal.md` Rev 3.
- **Staging, HA, DR & Load Validation (Batch 6B):** Portable Distroless images, Kubernetes manifests (including daily `retention-purge` CronJob), Prometheus alert rules, Grafana dashboard, local chaos tests, and local logical `pg_dump`/`pg_restore` verification exist, but real multi-node PostgreSQL/RabbitMQ HA deployment, physical backup/WAL archiving/PITR drills, staging failover/soak tests, and production capacity benchmarks remain unexecuted.
- **Edge/WAF & Network Egress Enforcement:** In-process per-replica rate limiting protects Argon2id auth and per-org traffic within a single replica, and `deployments/network/` provides portable Kubernetes `NetworkPolicy` and Security Group templates; upstream edge WAF/distributed rate limits and live cluster/VPC egress enforcement must still be applied in the target environment.

## 9. CI and security automation

### Blocking CI gates and advisory checks

Pushes, pull requests, manual dispatches, and the daily `02:17 UTC` [nightly workflow](../../.github/workflows/nightly.yml) (via self-repository `$/` `workflow_call`) execute `.github/workflows/ci.yml`. Go setup steps read the canonical toolchain version directly from `go.mod` (`go-version-file: go.mod`).

| Job | Behavior | Tool / Pin | Purpose |
| --- | --- | --- | --- |
| `quality` | Blocking | Go from `go.mod` | `gofmt -l .`, `go vet ./...`, `go build ./...`, unit tests, `go mod verify`, `go mod tidy -diff` across the root module, `sdk/go`, and `examples/webhook-receiver`. |
| `openapi` | Blocking | `vacuum` + Go contract tests | Lints `api/openapi.yaml` (`vacuum lint --fail-severity warn`) and executes `./test/contract/...` verifying OpenAPI route/schema/SDK parity. |
| `security-lint` | Blocking | `golangci-lint v2.15.0` (`.golangci-security.yml`) | Enforces `gosec`, `bidichk`, `bodyclose`, `sqlclosecheck`, `errcheck`, `errorlint`, `govet`, `nilerr`, `noctx`, `nolintlint`, `staticcheck`, `ineffassign`, `durationcheck`, and `depguard` (including per-module isolation across all 11 `internal/modules/*` packages) across root, `sdk/go`, and `examples/webhook-receiver` without `continue-on-error`. |
| `secrets` | Blocking | `gitleaks v8.30.1` (`.gitleaks.toml`) | Scans checked-out files and Git history with `--redact=100`, including custom rules for `whsec_`, `hfse1.`, API keys, Argon2id PHC hashes, File KEK keyrings, AMQP/PostgreSQL credential URIs, and password assignments. |
| `workflow-security` | Blocking | `zizmor v1.33.1` | Audits `.github/workflows` with `--persona=pedantic --strict-collection` for permissions, SHA pinning, template injection, and self-repository safety. |
| `container-config-security` | Blocking | `trivy v0.76.2` (`trivy.yaml`, `.trivy/policies/`) | Blocks HIGH/CRITICAL Compose/IaC misconfigurations (`HF-COMPOSE-001`..`006` plus future Dockerfiles/manifests) and fixed CRITICAL OS CVEs across all `@sha256` pinned service images; publishes full OS+library HIGH/CRITICAL findings to `$GITHUB_STEP_SUMMARY`. |
| `shell-checks` | Blocking | `shellcheck v0.11.0` | Runs `shellcheck scripts/*.sh` and static safety checks in `scripts/dev-db_test.sh`. |
| `vulnerability` | Blocking | `govulncheck v1.10.0` | Fails on reachable (symbol) Go vulnerabilities across root, `sdk/go`, and `examples/webhook-receiver`; publishes unreachable package/module findings to `$GITHUB_STEP_SUMMARY` without editing `go.mod`/`go.sum`. |
| `jcs-conformance` | Blocking | Go + Node.js | RFC 8785 fixtures, V8 conformance (`-tags=v8conf`), and 60s bounded `FuzzCanonicalize` with a zero-execution guard. |
| `secrets-fuzz` | Blocking | Go | 45s bounded `FuzzDecode` against the `hfse1.` secret envelope parser with a zero-execution guard. |
| `integration` | Blocking | Pinned Postgres 18 + RabbitMQ 4.4.1 / 4.3.8 | Runs `-tags=integration` with zero-skip enforcement and down-14/up migration proof; the RabbitMQ `4.4.1` leg runs with `CGO_ENABLED=1` and `-race`. |
| `race` | Blocking | Go (`CGO_ENABLED=1`) | Fast unit-suite race detector (`go test -race ./... -count=1`) across root, `sdk/go`, and `examples/webhook-receiver`. |
| `lint` | Advisory | `golangci-lint v2.15.0` (`.golangci.yml`) | Runs complexity and style checks (`cyclop`, `funlen`, `gocognit`, `nestif`, `revive`, etc.) separately with `continue-on-error: true` so analyzers are not duplicated and complexity debt never weakens security gates. |

Workflows use top-level `permissions: contents: read`, `persist-credentials: false` on every checkout, full 40-char commit-SHA-pinned third-party actions, SHA-256 checksum verification for downloaded CLI binaries, and no repository secrets. Service-container credentials are disposable CI-only values and are never echoed.

### Local security verification commands

Install official release binaries pinned to the versions above and verify their SHA-256 checksums before use. Run checks from the repository root:

```bash
# Blocking Go security & correctness linters (root, SDK, example)
golangci-lint run --config .golangci-security.yml ./...
(cd sdk/go && golangci-lint run --config ../../.golangci-security.yml ./...)
(cd examples/webhook-receiver && golangci-lint run --config ../../.golangci-security.yml ./...)

# OpenAPI contract tests & spec lint
go test -count=1 ./test/contract/...
vacuum lint --fail-severity warn api/openapi.yaml

# Standalone Go SDK & example receiver unit tests
(cd sdk/go && go test -count=1 ./...)
(cd examples/webhook-receiver && go test -count=1 ./...)

# Advisory complexity/style linters
golangci-lint run ./...

# Go vulnerability analysis
govulncheck -show=verbose ./...
(cd sdk/go && govulncheck -show=verbose ./...)
(cd examples/webhook-receiver && govulncheck -show=verbose ./...)

# Secret scanning (scans Git commits or staged changes; never point `gitleaks dir` at an untracked local .env)
gitleaks git --config .gitleaks.toml --redact=100 .
gitleaks git --staged --config .gitleaks.toml --redact=100 .

# GitHub Actions workflow security audit
zizmor --offline --persona=pedantic --strict-collection .github/workflows

# Compose/IaC misconfiguration scan
trivy config --config trivy.yaml --severity HIGH,CRITICAL --exit-code 1 .

# Pinned container image scan (uses local Docker cache without pulling when images are present)
trivy image --config trivy.yaml --image-src docker --scanners vuln --pkg-types os --severity CRITICAL --ignore-unfixed --exit-code 1 \
  postgres:18-alpine@sha256:0115267ab5a509022df9319c77be365cef335adb71556c75f60f5360ee247e71

# Shell script linting and static check
shellcheck scripts/*.sh
bash scripts/dev-db_test.sh

# Bounded secret-envelope fuzzing (45s)
go test -run='^$' -fuzz='^FuzzDecode$' -fuzztime=45s ./internal/platform/secrets

# Linux integration race run (requires CGO/GCC and isolated PostgreSQL + RabbitMQ)
CGO_ENABLED=1 go test -race -tags=integration ./... -count=1 -p 1
```

Optional pre-commit guard: to scan staged diffs automatically before local commits without installing an external hook framework or altering source files, add `gitleaks git --staged --config .gitleaks.toml --redact=100 .` to your local `.git/hooks/pre-commit`.

### Interpreting findings and handling false positives

- **Gitleaks:** Never add blanket allowlists for `*_test.go`, `compose.yaml`, or `.github/workflows/`. Any exception in `.gitleaks.toml` must use `condition = "AND"` pairing an exact file path regex with an exact synthetic placeholder regex so genuine secrets in those same files still fail.
- **Security lint (`gosec` / `nolintlint`):** Never silence findings with broad `//nolint:gosec`. Use rule-specific `// #nosec Gxxx -- <concrete safety proof>` directives (matching `cmd/dev-keyring/main.go` and `internal/platform/secrets/envelope.go`) only after verifying the underlying invariant. Never suppress genuine vulnerabilities.
- **Zizmor:** Fix workflow security findings directly rather than suppressing them. If an audit ever requires a suppression, document the narrow scope and rationale inline.
- **Trivy:** Misconfiguration failures (`HF-COMPOSE-*`, Dockerfile/IaC rules) must be fixed in configuration. Container OS/library CVEs should be remediated by refreshing the pinned `@sha256` digest via a reviewed update PR; do not add permanent `.trivyignore` entries to hide real fixed CVEs. As of 2026-11-28, `postgres:18-alpine@sha256:0115267a...` is already the latest official `postgres:18-alpine` (18.7 / Alpine 3.24, published 2026-11-21) digest; Alpine `libxml2` security backports landed 2026-11-26/27 and await an upstream `docker-library/postgres` rebuild (which Renovate will propose automatically), and `gosu 1.20` (`Go 1.24.6`) stdlib scanner findings affect all official PostgreSQL 18 variants without reaching TLS/HTTP packages. Do not switch from Alpine (`musl`) to Debian (`glibc`) on an existing local `hookflow-postgres-data` volume without an explicit re-initialization plan due to collation compatibility.
- **govulncheck:** Reachable symbol findings block merges. `golang.org/x/crypto` was upgraded to `v0.59.0` (eliminating module-only `GO-2026-5932` in the removed `openpgp` package), leaving 0 symbol, 0 package, and 0 module findings. Any future unreachable module-only findings stay visible in the CI summary until resolved via a reviewed dependency upgrade.

### Dependency updates, reporting, and remaining manual GitHub steps

- **Automated updates (`renovate.json`):** Renovate is configured for `gomod`, `github-actions` (preserving commit-SHA pins), `docker-compose`, and CI service-container `@sha256` digests on a weekly Monday schedule with grouped PRs, `pinDigests: true`, and `automerge: false`. Maintainers must review and test every update PR (including verifying compatibility floors such as RabbitMQ 4.3.x and PostgreSQL 18).
- **Manual activation required on GitHub:** Install and grant the Mend Renovate GitHub App access to `metamin44/hookflow` so `renovate.json` runs automatically.
- **SARIF / GitHub Code Scanning:** Security scanners currently publish readable CI logs and `$GITHUB_STEP_SUMMARY` reports rather than SARIF uploads, avoiding unverified `security-events: write` failures before Code Scanning is confirmed enabled in GitHub repository settings. Once Code Scanning is verified active, SARIF upload can be added per-job with job-scoped `security-events: write` guarded for non-fork events.
- **Vulnerability disclosure:** See [SECURITY.md](../../SECURITY.md) for private reporting via GitHub Security Advisories.
- **Production readiness distinction:** Passing these repository security gates hardens development and CI hygiene only; it does **not** clear the production blockers listed in §8 (Batch 3B KMS/Vault custody, Batch 6B real HA/WAL/PITR/load drills, and live edge/egress enforcement).

## 10. Phase 14 operational tooling

### Privileged broker bootstrap (`cmd/broker-bootstrap`)

Run `broker-bootstrap apply` before starting Publisher or Worker in any fresh environment, and run `broker-bootstrap verify` as a read-only drift check:

```bash
HOOKFLOW_DEPLOYMENT_MODE=development go run ./cmd/broker-bootstrap apply
HOOKFLOW_DEPLOYMENT_MODE=development go run ./cmd/broker-bootstrap verify
```

Runtime credentials for `cmd/outbox-publisher` and `cmd/worker` must never hold RabbitMQ `configure` or Management HTTP permissions; only `broker-bootstrap` holds privileged setup credentials.

### KEK reference audit & envelope rewrap (`cmd/kek-audit`, `cmd/kek-rewrap`)

1. Run `cmd/kek-audit` to inspect actual database references across `endpoints` (including soft-deleted rows) and `deliveries` (live and terminal snapshots) plus any malformed rows:
   ```bash
   HOOKFLOW_DEPLOYMENT_MODE=development go run ./cmd/kek-audit -check-retire-kid <old-kid>
   ```
   Exit code `0` means zero references and zero malformed rows (safe to retire from allowlist); exit code `1` blocks retirement.
2. Run `cmd/kek-rewrap` to rewrap non-current `endpoints.secret_encrypted` rows onto `HOOKFLOW_KEK_CURRENT_KID` using optimistic compare-and-swap fencing (immutable `deliveries.secret_encrypted` snapshots are never rewritten; they age out under the 90-day retention horizon):
   ```bash
   HOOKFLOW_DEPLOYMENT_MODE=development go run ./cmd/kek-rewrap -dry-run -batch-size 200
   HOOKFLOW_DEPLOYMENT_MODE=development go run ./cmd/kek-rewrap -batch-size 200
   ```
   Rewrap never holds DB locks across KEK I/O, never logs plaintext or envelopes, and never caches DEKs.

### Retention purging & 30-day endpoint secret scrubbing (`cmd/retention-purge`)

Bounded leaf-first batch purging (`FOR UPDATE SKIP LOCKED`, preserving `ON DELETE RESTRICT` foreign keys) enforces the owner-approved retention horizons:
- `events`, `deliveries`, `delivery_attempts`: **90 days** (delivery secret snapshots preserved for the full 90 days)
- `outbox_messages`: **7 days** (published rows only)
- `delivery_retry_requests`: **72 hours**
- `audit_logs`: **preserved** (minimum 365-day horizon; never purged by `retention-purge`)
- Soft-deleted endpoint secret scrubbing (`endpoints.secret_encrypted = ''`): **30-day grace period** (`720h`, owner-approved), strictly requiring `deleted_at <= now - 30d` and zero live/leased deliveries or active (`pending`/`publishing`) outbox rows. Delivery secret snapshots remain untouched for their 90-day retention and continue counting in `cmd/kek-audit`.

Invoke manually or via the portable daily Kubernetes CronJob (`deployments/k8s/retention-cronjob.yaml`):

```bash
HOOKFLOW_DEPLOYMENT_MODE=development go run ./cmd/retention-purge -batch-size 500 -max-batches 20 -scrub-grace 720h
```

**Failure & backlog troubleshooting:** If `cmd/retention-purge` exits non-zero or `HookFlowRetentionBatchErrors` fires, inspect the structured JSON stderr logs (`error_class=database`, table name) and PostgreSQL lock/bloat metrics. Because every batch is bounded and idempotent (`SKIP LOCKED`), re-running with a higher `-max-batches` safely drains backlog after transient database issues without long table locks.

### API rate limiting & opt-in auth cache

- `cmd/api` applies bounded in-process per-replica pre-auth IP/prefix throttling **before** Argon2id (`DummyVerify`) and post-auth per-org ingest/management throttling, returning RFC 9457 `429 rate_limit_exceeded` with `Retry-After`.
- Client IP extraction trusts `RemoteAddr` only by default; `X-Forwarded-For` is parsed strictly when `RemoteAddr` matches `HOOKFLOW_TRUSTED_PROXY_CIDRS`.
- Positive auth caching (`HOOKFLOW_API_AUTH_CACHE_TTL`) is **disabled by default (`0`)**; when opted in (`<= 30s`), keys are stored via per-process random-keyed HMAC-SHA256 digests and bounded by LRU size and token `ExpiresAt`.

### Actionable Alert Conditions & Provisional Thresholds (Batch 2)

> **Note:** Numeric thresholds below are **provisional engineering defaults** based on configured HookFlow defaults (30s leases, 1m recovery cadence, 1m idempotency sweep interval, default pool sizing) because no measured production load baseline exists yet. Tune thresholds after staging/load benchmarking. (`deployments/monitoring/prometheus-alerts.yaml` was intentionally not modified in Batch 2.)

| Signal / Condition | Metric & Expression Guidance | Provisional Threshold & Window | Triage / Remediation |
| --- | --- | --- | --- |
| **Recovery sweeper failures / stalled recovery** | `increase(hookflow_recovery_errors_total[15m])` or `time() - hookflow_recovery_last_success_timestamp_seconds` | Warning: `errors > 0` in 15m or no success for `> 5m` (5x default 1m cadence); Critical: `errors >= 3` in 15m or stalled `> 10m` | Inspect worker JSON logs (`error_class=database`), PostgreSQL health/locks, and Recovery pass durations. |
| **Recovery backlog growth** | `max by (pass) (hookflow_recovery_oldest_candidate_age_seconds)` or `rate(hookflow_recovery_pass_items_total{result="deferred"}[15m])` | Provisional Warning: `oldest_candidate_age > 300s` (5m) across two windows or sustained `deferred > 0` | Check PostgreSQL query latency, Recovery pass budgets (`HOOKFLOW_RECOVERY_*`), and Worker lease saturation. |
| **Idempotency sweeper failures / backlog** | `increase(hookflow_idempotency_sweep_errors_total[15m])` and `hookflow_idempotency_sweep_full_batch_streak` | Provisional Warning: `errors > 0` in 15m or `full_batch_streak >= 10` consecutive full ticks (10m at 1m interval) | Inspect PostgreSQL lock contention; consider tuning `HOOKFLOW_IDEMPOTENCY_SWEEP_BATCH_SIZE` / `MAX_BATCHES_PER_TICK`. Key expiry correctness is unaffected. |
| **PostgreSQL pool saturation / wait contention** | `(hookflow_db_pool_acquired_conns / clamp_min(hookflow_db_pool_max_conns, 1))`, `rate(hookflow_db_pool_empty_acquire_total[5m])`, `rate(hookflow_db_pool_canceled_acquire_total[5m])`, `rate(hookflow_db_pool_empty_acquire_wait_seconds_total[5m])` | Provisional Warning: acquired ratio `> 0.85` for `5m` OR `empty_acquire > 0/s` sustained for `5m`; Critical: `canceled_acquire > 0` or ratio `> 0.95` for `2m` | Inspect slow queries, idle-in-transaction timeouts, Worker/API concurrency vs. `HOOKFLOW_DB_MAX_CONNS` / `HOOKFLOW_WORKER_POOL_SIZE`. |
| **API HTTP 5xx rate / latency** | `sum(rate(hookflow_api_http_requests_total{status_class="5xx"}[5m])) / clamp_min(sum(rate(hookflow_api_http_requests_total[5m])), 0.001)` and `histogram_quantile(0.99, sum by (le, route) (rate(hookflow_api_http_request_duration_seconds_bucket[5m])))` | Provisional Warning: 5xx ratio `> 1%` (with minimum traffic floor) for `5m`; Critical: `> 5%` for `2m` (tune p99 latency once baseline established) | Correlate `X-Request-Id` with API JSON logs (`management request failed`, `error_type`), DB pool saturation, and KEK provider health. |
| **Pre-authentication failure / credential flood** | `rate(hookflow_api_auth_failures_total[5m])` and `rate(hookflow_api_rate_limited_preauth_total[5m])` | Provisional Warning: sustained `auth_failures > 5/s` OR `rate_limited_preauth > 2/s` for `5m` | Inspect `security.auth_failed` logs (`client_ip`, `code`), verify `HOOKFLOW_TRUSTED_PROXY_CIDRS` if behind LB, and apply WAF/edge blocks if abusive. |

### Portable packaging & deployment templates

- Multi-stage Distroless non-root (`65532:65532`) OCI images: `Dockerfile` targets `api`, `worker`, `outbox-publisher`, and `cli` (including `hookflow-retention-purge`).
- Portable Kubernetes manifests: `deployments/k8s/` (`api-deployment.yaml`, `worker-deployment.yaml`, `outbox-publisher-deployment.yaml`, `bootstrap-jobs.yaml`, `retention-cronjob.yaml`, `pdb.yaml`).
- L3/L4 egress defense-in-depth templates: `deployments/network/worker-egress-networkpolicy.yaml` and `deployments/network/egress-security-group-reference.md`.
- Logical backup/restore verification script (development/local logical proof only — **not** physical WAL/PITR/HA): `scripts/verify-backup-restore.sh`.
