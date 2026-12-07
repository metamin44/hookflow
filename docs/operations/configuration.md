# Configuration reference

HookFlow reads process configuration from the environment. `.env.example` contains development PostgreSQL/RabbitMQ examples and all approved API, Publisher, Worker, Recovery, idempotency-sweep and delivery-security defaults; required connection settings still have no application default. Export `.env` before running a binary; the binaries do not load that file themselves.

## Loading rules

- All six `HOOKFLOW_DB_*` values and both RabbitMQ connection values are required. Missing or empty values fail startup.
- `cmd/api` and `cmd/worker` also require the delivery-security block (`HOOKFLOW_DEPLOYMENT_MODE`, `HOOKFLOW_SECRET_*`); it fails closed when unset or contradictory.
- Publisher, Recovery, delivery-Worker and RabbitMQ timing/count values use the defaults below when **unset**. A present empty or whitespace-only value is invalid.
- API and metrics addresses treat unset, empty or whitespace-only values as their documented default/disabled state.
- The endpoint ceiling uses its default only when unset; a present empty or whitespace-only value is invalid. The idempotency sweep values use their defaults when unset, empty or whitespace-only.
- Durations use Go duration syntax (`500ms`, `30s`, `5m`, `12h`). Counts are positive base-10 integers.
- Validation errors name variables but must not include credential values. Keep URIs and passwords out of command traces, logs and tickets.

## PostgreSQL — all processes and `cmd/migrate`

| Variable | Default | Required | Validation / invariant |
| --- | --- | --- | --- |
| `HOOKFLOW_DB_NAME` | None | Yes | Nonempty database name. |
| `HOOKFLOW_DB_USER` | None | Yes | Nonempty login role. |
| `HOOKFLOW_DB_PASSWORD` | None | Yes | Nonempty secret; supplied separately to pgx, never embedded in the constructed connection URL. |
| `HOOKFLOW_DB_HOST` | None | Yes | Nonempty host; Compose development example is `127.0.0.1`. |
| `HOOKFLOW_DB_PORT` | None | Yes | Decimal integer `1..65535`; Compose development example is `5433`. |
| `HOOKFLOW_DB_SSLMODE` | None | Yes | One of `disable`, `allow`, `prefer`, `require`, `verify-ca`, `verify-full`. Use TLS verification in production. |

`cmd/migrate` and `cmd/apikey` use only these PostgreSQL settings. API, Publisher and Worker also require them before opening a pool.

## API

| Variable | Applies to | Default | Validation / invariant |
| --- | --- | --- | --- |
| `HOOKFLOW_API_ADDR` | `cmd/api` | `:8080` | Listen `host:port`; port `1..65535`; host must not contain whitespace or `/`. An empty host binds all interfaces. |
| `HOOKFLOW_MAX_ACTIVE_ENDPOINTS_PER_ORG` | `cmd/api` | `100` when unset | Present value must be a positive integer; empty or whitespace-only is invalid. Per-organization ceiling for live `active` endpoints (U37), enforced under the organization row lock (U38). Lowering it later does not pause or delete existing endpoints. |
| `HOOKFLOW_SESSION_COOKIE_INSECURE_DEV` | `cmd/api` | `false` | Boolean. Production uses `__Host-hookflow_session` (`Secure`, `HttpOnly`, `SameSite=Lax`, `Path=/`). Setting `true` uses `hookflow_session_dev` without `Secure` for local non-production development only and is rejected at startup when `HOOKFLOW_DEPLOYMENT_MODE=production`. |
| `HOOKFLOW_ALLOWED_ORIGINS` | `cmd/api` | Unset | Comma-separated exact `http://` or `https://` origin allowlist for browser CORS/CSRF (`*`, paths, queries, and fragments rejected fail-closed). Session cookies use `SameSite=Lax`, supporting same-origin and same-site sibling subdomains (not cross-site domains). |
| `HOOKFLOW_SESSION_IDLE_TTL` | `cmd/api` | `24h` | Positive Go duration for throttled sliding session idle expiry. |
| `HOOKFLOW_SESSION_ABSOLUTE_TTL` | `cmd/api` | `168h` (`7d`) | Positive Go duration (`>= HOOKFLOW_SESSION_IDLE_TTL`) bounding total lifetime per session. |
| `HOOKFLOW_SESSION_MAX_ACTIVE` | `cmd/api` | `10` | Positive base-10 integer capping concurrent active human sessions per user (oldest active evicted on new login). |

Routes: `GET /health/live`, `GET /health/ready`, the Phase 7 ingestion route `POST /v1/events`, the
Phase 6 management API under `/v1/organizations/{organization_id}/endpoints` (create/list, get/PATCH/DELETE,
secret rotation, subscriptions), the Phase 8A organization subscription at
`/v1/organizations/{organization_id}/subscription` with append-only history at `…/subscriptions`, the Phase 9
read-only history API at `/v1/events`, `/v1/events/{event_id}`, `/v1/deliveries`,
`/v1/deliveries/{delivery_id}` and `/v1/deliveries/{delivery_id}/attempts`, the Phase 10
`POST /v1/deliveries/{delivery_id}/retry` route, and the Phase 11 read-only operational observability routes at
`/v1/organizations/{organization_id}/operations/overview` and
`/v1/organizations/{organization_id}/operations/endpoints`. Every `/v1/` route requires an API key:
`POST /v1/events` requires `events:write`, endpoint/subscription routes require `endpoints:read`,
`endpoints:write`, or `endpoints:secrets:rotate`, organization subscription routes require
`billing:read` or `billing:write`, the five Phase 9 read routes require `deliveries:read`, the retry route
requires `deliveries:retry`, and the two Phase 11 operational routes require `operations:read`. Unknown routes
return RFC 9457 `404`, wrong methods `405` with `Allow`. All `/v1/` `GET` routes also answer `HEAD` requests via
Go's `http.ServeMux` (returning headers without a response body), whereas `/health/live`, `/health/ready`, and
`/metrics` accept `GET` only and return `405` (`Allow: GET`) for `HEAD`.
Readiness pings PostgreSQL; it does not imply RabbitMQ or delivery readiness.

API server transport and shutdown defaults (compiled constants): `ReadHeaderTimeout=5s`, `ReadTimeout=15s`,
`WriteTimeout=30s`, `IdleTimeout=60s`, `MaxHeaderBytes=1 MiB`, and graceful shutdown timeout `15s`.

`cmd/api` also loads the delivery-security block below because secret rotation wraps envelopes with the same KEK
provider, and it fails startup when that block is missing or contradictory.

### Custom endpoint-header policy

Endpoint create and PATCH accept only the following explicit, case-insensitive allowlist:

- `X-Tenant`
- `X-Tenant-Id`
- `X-Trace-Id`
- `X-Event-Version`
- `X-Token-Count`
- `X-Tokenizer-Version`

Names must still be RFC 7230 tokens with valid bounded values. Unsupported names, application-managed
`webhook-*`, `X-HookFlow-*`, content, transport, routing and signature headers are rejected with
`400 invalid_headers`; rejected values are never echoed or logged. The same policy is revalidated at the
persistence boundary.

A defense-in-depth credential classifier normalizes case and hyphen/underscore/dot segment boundaries. It
recognizes authorization, proxy-authorization, cookie/set-cookie, `X-Auth`, `X-Authentication`, `X-Bearer`,
`X-JWT`, API/access/auth/private/secret/signing/encryption/HMAC keys, auth/access/refresh/ID/session/security
tokens, client secrets, password/passwd/pwd variants and credentials while allowing benign metadata such as `X-Cookie-Count`, `X-Password-Expiry`,
`X-Credential-Type` and `X-Token-Count`. The allowlist remains authoritative.

Historical endpoint rows are not rewritten. GET/LIST/create/PATCH responses expose only safe allowlisted
values; recognized credential-bearing and unsupported historical values are omitted. Contract A ETags still
cover the full unredacted stored state. Historical case-insensitive duplicate names use deterministic raw-name
ordering for ETag canonicalization; normal canonical tags are unchanged. New Delivery snapshots copy only safe allowlisted endpoint headers.
Existing immutable Delivery snapshots are also not rewritten, but the Worker filters recognized
credential-bearing custom headers before every transmission and preserves application-generated identity and
signature headers. Filtering emits only the fixed-cardinality
`hookflow_worker_legacy_credential_headers_filtered_total` counter.

Name validation is not a content scanner: a secret deliberately placed in the value of an allowed benign
header cannot be detected reliably. If real credentials may have been stored historically, a separately
authorized inventory and external credential-rotation exercise is still required. This remediation does not
prove that historical credentials were never exposed.

## Ingestion boundary (OD-5, fixed — not configuration)

`POST /v1/events` accepts a JSON object document with exactly one `Idempotency-Key` header (1–200 UTF-8 bytes,
no control characters) and a `payload` object member. The request body cap is exactly **1 MiB (1,048,576 bytes)**,
compiled into the API. There is no environment variable, startup flag or production bypass for it.

- A `Content-Length` above the cap is refused early; otherwise the handler reads at most cap+1 bytes with
  `io.LimitReader`. The presence of the extra byte returns `400 payload_too_large` and sets `Connection: close`.
  A truncated document is never parsed, hashed or stored.
- Requests are not decompressed, so `Content-Encoding` offers no larger allowance.
- Accepted payloads are stored only as canonical PostgreSQL `jsonb` in `events.payload`; there is no raw-body
  column or table and no response-body storage. JSONB formatting is normalized, so the delivered body is the
  parsed value, not the original byte spelling.
- `202` is returned only after the transaction commits. The body is `event_id`, `destination_count`,
  `received_at`; replay is byte-identical and adds `HookFlow-Idempotent-Replay: true`. A same-key different-body
  request returns `409 idempotency_key_conflict` with a static RFC 9457 detail.
- Idempotency retention is exactly 72 hours; after expiry the key may be reused in place. Event retention
  remains 90 days. The sweeper only deletes expired `idempotency_records` rows.

The residual risk is upstream ingress: a deployment must enforce its own request-size and connection limits and
must not rely on this cap as a denial-of-service defense. This 400 behavior is specific to ingestion; management
request bodies keep their separate `413 payload_too_large` limit.

## RabbitMQ — Publisher and Worker

| Variable | Default | Required | Validation / invariant |
| --- | --- | --- | --- |
| `HOOKFLOW_RABBITMQ_URI` | None | Yes | Absolute `amqp` or `amqps` URI with host and nonempty username/password. No fragment and no `heartbeat` or `connection_timeout` query parameters. The vhost is derived from the once-decoded URI path after removing its URI separator, matching amqp091-go; `/production` means `production`, `/%2F` means `/`, and `/%25` means `%`. An absent or root-only path means `/`. |
| `HOOKFLOW_RABBITMQ_MANAGEMENT_URL` | None | Yes | Absolute HTTP(S) management base URL with host; no user information, query or fragment. Used to create/verify the DLQ policy and management-visible topology. |
| `HOOKFLOW_RABBITMQ_HEARTBEAT` | `10s` | No | Positive duration. |
| `HOOKFLOW_RABBITMQ_CONNECT_TIMEOUT` | `5s` | No | Positive duration; bounds TCP dial and AMQP handshake. |
| `HOOKFLOW_RABBITMQ_RECONNECT_MIN_BACKOFF` | `500ms` | No | Positive duration; lower bound for full-jitter reconnect delay. |
| `HOOKFLOW_RABBITMQ_RECONNECT_MAX_BACKOFF` | `10s` | No | Positive duration; must be greater than or equal to the minimum. |

There is no independent vhost variable. URL-encode credentials in the URI; for the default vhost use `%2F`. The management URL must not contain credentials. The AMQP credentials are reused for management API basic authentication.

### RabbitMQ local Compose service

These variables are consumed by `compose.yaml`, not by the Go configuration loaders. They must agree with the process URI/URL above.

| Variable | Default | Required | Validation / invariant |
| --- | --- | --- | --- |
| `HOOKFLOW_RABBITMQ_USER` | None | Yes for local Compose | Nonempty `RABBITMQ_DEFAULT_USER`; use the same URL-decoded username in `HOOKFLOW_RABBITMQ_URI`. |
| `HOOKFLOW_RABBITMQ_PASSWORD` | None | Yes for local Compose | Nonempty `RABBITMQ_DEFAULT_PASS`; use the same URL-encoded password in `HOOKFLOW_RABBITMQ_URI`. |
| `HOOKFLOW_RABBITMQ_AMQP_PORT` | `5673` | No | Host port published on `127.0.0.1`; use a free port `1..65535` and the same port in the AMQP URI. |
| `HOOKFLOW_RABBITMQ_MANAGEMENT_PORT` | `15673` | No | Host port published on `127.0.0.1`; use a free port `1..65535` and the same port in the management URL. |

Library recovery is disabled. Each process owns reconnect, topology/policy re-verification and channel-generation disposal.

## Publisher

| Variable | Default | Validation / invariant |
| --- | --- | --- |
| `HOOKFLOW_PUBLISHER_BATCH_SIZE` | `200` | Positive integer; T1 claim batch size. |
| `HOOKFLOW_PUBLISHER_MAX_CLAIMS` | `5` | Positive integer; maximum claim/attempt count for an outbox row, independent of batch size. |
| `HOOKFLOW_PUBLISHER_LEASE_DURATION` | `30s` | Positive duration; T1 lease/fence window. |
| `HOOKFLOW_PUBLISHER_POLL_INTERVAL` | `500ms` | Positive duration; fixed delay after an idle/non-full tick. Full batches may trigger another bounded round immediately. |
| `HOOKFLOW_PUBLISHER_REAP_INTERVAL` | `10s` | Positive duration; T3 ticker; must be shorter than the Publisher lease. |
| `HOOKFLOW_PUBLISHER_BACKOFF_BASE` | `2s` | Positive duration; base for capped exponential backoff with full jitter. |
| `HOOKFLOW_PUBLISHER_BACKOFF_CAP` | `60s` | Positive duration; backoff upper bound. |
| `HOOKFLOW_PUBLISHER_BACKOFF_MIN` | `100ms` | Positive duration; minimum backoff/full-jitter lower bound. |
| `HOOKFLOW_PUBLISHER_CONFIRM_TIMEOUT` | `5s` | Positive duration; must be at most one sixth of the lease duration. |

Cross-field invariants:

- `BACKOFF_MIN <= BACKOFF_BASE <= BACKOFF_CAP`.
- `CONFIRM_TIMEOUT <= LEASE_DURATION / 6`.
- `REAP_INTERVAL < LEASE_DURATION`.
- The V1 Publisher is serialized with one in-flight publish (`N=1`). A positive confirm plus the bounded post-confirm return drain is required before T2 `published`; return, nack, timeout, close, cancellation and unknown outcomes fail closed and invalidate the generation.
- At most four full claim rounds run in one poll tick (800 rows at defaults).

## Delivery Worker

| Variable | Default | Validation / invariant |
| --- | --- | --- |
| `HOOKFLOW_WORKER_LEASE_DURATION` | `30s` | Positive duration; fixed dispatch lease. |
| `HOOKFLOW_WORKER_HTTP_DEADLINE` | `10s` | Positive duration; end-to-end HTTP request deadline. |
| `HOOKFLOW_WORKER_HANDSHAKE_BUDGET` | `2s` | Positive duration; reserved for connection/TLS/header setup. |
| `HOOKFLOW_WORKER_POST_PROCESS_BUDGET` | `3s` | Positive duration; reserved for durable completion. |
| `HOOKFLOW_WORKER_SHUTDOWN_RESERVE` | `10s` | Positive duration; reserved during graceful shutdown. |
| `HOOKFLOW_WORKER_SECRET_RESOLUTION_BUDGET` | `2s` | Positive duration; bounds KEK resolution before HTTP and is included in the pre-resolution lease requirement. |
| `HOOKFLOW_WORKER_CONCURRENCY` | `24` | Positive integer no greater than `65535`; maximum in-flight pointer processing. |
| `HOOKFLOW_WORKER_PREFETCH` | `24` | Positive integer no greater than `65535`; per-consumer AMQP prefetch. |
| `HOOKFLOW_WORKER_POOL_SIZE` | `30` | Positive integer no greater than `math.MaxInt32`; pgx pool maximum for the Worker. |
| `HOOKFLOW_WORKER_MAX_ATTEMPTS` | `8` | Integer `1..8`; selects the prefix of the fixed retry ladder. |
| `HOOKFLOW_WORKER_RETRY_HORIZON` | `12h` | Positive duration no greater than `12h`; caps scheduled retry delay. |
| `HOOKFLOW_WORKER_DECRYPT_FAILURE_PACING` | `30s` | Positive duration; base pacing for durable secret-unavailable handling, with deterministic `0..20%` added jitter. |
| `HOOKFLOW_WORKER_RESPONSE_BODY_LIMIT` | `65536` | Positive integer bytes; at most this many response-body bytes are retained for the diagnostic snippet. |

Cross-field invariants:

- `PREFETCH == CONCURRENCY`.
- `POOL_SIZE >= CONCURRENCY`.
- `LEASE_DURATION > HTTP_DEADLINE + HANDSHAKE_BUDGET + POST_PROCESS_BUDGET + SHUTDOWN_RESERVE + SECRET_RESOLUTION_BUDGET` (default `30s > 10s + 2s + 3s + 10s + 2s = 27s`). This five-component sum is the minimum remaining lease required before secret resolution and HTTP; the post-resolution executor check remains the four-component `25s` sum, preserving the approved 3-second slack and no-HTTP-if-insufficient-lease behavior. The Worker dynamically derives its shutdown timeout from `(LEASE_DURATION - SHUTDOWN_RESERVE) + min(workBudget, 10s) + HOOKFLOW_RABBITMQ_CONNECT_TIMEOUT + 5s` (minimum `35s`; `40s` at defaults).
- QoS uses `global=false`. RabbitMQ 4.3.8/4.4.1 accepted `global=true` but behaved per-consumer/ignored the global setting; HookFlow does not rely on global QoS.
- Retry ladder bases are `10s`, `30s`, `2m`, `5m`, `15m`, `1h`, `4h`, `12h`, with deterministic jitter from half the base through the base. A valid `429 Retry-After` overrides the ladder, capped at one hour and then by the configured horizon.
- A nonempty `secret_encrypted` value never reaches HTTP unless it decrypts under an allowlisted KEK and kid. A decrypt failure is persisted with fresh database time, fence/expiry checks and pacing; it creates no delivery-attempt row, does not increment `attempt_count` and never falls back to unsigned. Empty-secret snapshots execute unsigned HTTP only when `HOOKFLOW_DEPLOYMENT_MODE=development` **and** `HOOKFLOW_ALLOW_UNSIGNED_DELIVERY=true`; otherwise they are dispositioned without HTTP. Signed requests carry `webhook-id`, `webhook-timestamp` and `webhook-signature` (`v1`, HMAC-SHA256 over `id.timestamp.body`).

## Counter-budget changes across restarts

**Do not decrease `HOOKFLOW_PUBLISHER_MAX_CLAIMS` or `HOOKFLOW_WORKER_MAX_ATTEMPTS` across restarts without first assessing persisted live records and performing an explicitly planned reconciliation.**

This is an operational invariant, not a change to the approved retry architecture. Both budgets are compared against counters already persisted in live records, not against a per-process allowance:

- Publisher T1 selects only `pending` rows that are due **and** whose persisted `outbox_messages.attempts` is below the configured `HOOKFLOW_PUBLISHER_MAX_CLAIMS`. A decrease does not rewrite those counters, so a live row already at or above the reduced limit is never claimed again by the normal loop. Publisher lease expiry (T3) and Recovery repair/re-arm are bounded and conditional: T3 rewrites only expired `publishing` rows, repair skips a delivery whose current-generation outbox row exists, and re-arm selects only a `failed` current-generation row. A pending row that merely exceeds the reduced limit is not made claimable by those passes, and lease reaping/re-arm does not necessarily restore claimability.
- Worker pointer acquisition requires `deliveries.attempt_count` to be below `HOOKFLOW_WORKER_MAX_ATTEMPTS`. If a due, published pointer arrives for a delivery whose persisted count already equals or exceeds a reduced limit, acquisition classifies it as obsolete and ACKs it from durable state without HTTP and without a terminal delivery transition. The retry policy also uses the configured maximum, so a lower value can stop scheduling retries for existing work earlier than its recorded history would otherwise allow.
- A stable configuration across restarts does not create this condition. It arises only when the configured budget is lower than counters already persisted in live records. Terminal records (`succeeded`, `failed`, `expired`) that happen to carry counters equal to a limit are not live stranded work and must not be treated as such merely because the numbers match.

No automated reconciliation tool is provided. Decreasing either budget is an operational change that requires an explicit assessment of the live `outbox_messages.attempts` and `deliveries.attempt_count` values and a planned reconciliation.

## Delivery security — `cmd/api` and `cmd/worker`

These values are non-secret selectors and paths; the keyring file itself holds KEK material and must stay outside the repository with mode-restricted access. This build implements only the development local-file provider, so production activation fails closed at startup.

| Variable | Default | Required | Validation / invariant |
| --- | --- | --- | --- |
| `HOOKFLOW_DEPLOYMENT_MODE` | None | Yes | `development` or `production`. `production` is rejected by this build because no production KEK provider exists. |
| `HOOKFLOW_ALLOW_UNSIGNED_DELIVERY` | `false` | No | Boolean. `true` is accepted only in `development`; it permits unsigned HTTP solely for snapshots whose stored secret is empty. |
| `HOOKFLOW_SECRET_PROVIDER` | None | Yes | Implemented provider selector; `file` is the only value in this build and must appear in the provider allowlist. |
| `HOOKFLOW_SECRET_KEYRING_PATH` | None | Yes | Absolute native path to the local keyring, created by `scripts/dev-keyring.sh ensure`. Missing, unreadable or malformed keyrings fail startup. |
| `HOOKFLOW_SECRET_CURRENT_KID` | None | Yes | Kid used for new wraps; must be in `HOOKFLOW_SECRET_ALLOWED_KIDS`. |
| `HOOKFLOW_SECRET_ALLOWED_KIDS` | None | Yes | Comma-separated kid allowlist; empty or blank segments are invalid. Enforced both when loading the local keyring (non-allowlisted KEKs are zeroized and excluded) and at runtime unwrap before provider I/O (disallowed kids terminalize with `secret_invalid` without HTTP). Old kids must stay allowlisted while their envelopes exist. |
| `HOOKFLOW_SECRET_ALLOWED_PROVIDERS` | None | Yes | Comma-separated provider allowlist; every entry must be implemented, and it must contain the selected provider. |

Startup fails closed when the mode is absent or unknown, when unsigned delivery is requested outside development, when the provider is unimplemented or not allowlisted, or when the keyring path, current kid or allowlists are empty or contradictory. No KEK material is read from environment variables.

## Recovery — Worker-hosted

| Variable | Default | Validation / invariant |
| --- | --- | --- |
| `HOOKFLOW_RECOVERY_CADENCE` | `60s` | Positive duration; fixed delay after each completed invocation; must exceed total duration. |
| `HOOKFLOW_RECOVERY_TOTAL_DURATION` | `45s` | Positive duration; total invocation deadline. |
| `HOOKFLOW_RECOVERY_EXPIRE_MAX_CANDIDATES` | `500` | Positive integer; expire-pass candidate cap. |
| `HOOKFLOW_RECOVERY_EXPIRE_MAX_DURATION` | `12s` | Positive duration; expire-pass reserved window. |
| `HOOKFLOW_RECOVERY_REPAIR_MAX_CANDIDATES` | `250` | Positive integer; repair-pass candidate cap. |
| `HOOKFLOW_RECOVERY_REPAIR_MAX_DURATION` | `10s` | Positive duration; repair-pass reserved window. |
| `HOOKFLOW_RECOVERY_REARM_MAX_CANDIDATES` | `250` | Positive integer; re-arm-pass candidate cap. |
| `HOOKFLOW_RECOVERY_REARM_MAX_DURATION` | `10s` | Positive duration; re-arm-pass reserved window. |
| `HOOKFLOW_RECOVERY_STALE_MAX_CANDIDATES` | `100` | Positive integer; stale-pass candidate cap. |
| `HOOKFLOW_RECOVERY_STALE_MAX_DURATION` | `8s` | Positive duration; stale-pass reserved window. |
| `HOOKFLOW_RECOVERY_STALE_PUBLISHED_AFTER` | `5m` | Positive duration; minimum age for the unleased, current-generation published-outbox stale branch. |

Cross-field invariants:

- All four pass durations must sum to at most `TOTAL_DURATION` (default `40s <= 45s`), with overflow-safe validation.
- `CADENCE > TOTAL_DURATION`, preventing overlap within one Worker process. Every Worker replica may run the scheduler; `SKIP LOCKED` and fences make concurrent candidates safe.
- Pass order is expire -> repair -> re-arm -> stale. Expiry wins over an active Worker lease.
- For the unleased stale-published branch, operationally keep `STALE_PUBLISHED_AFTER` greater than the Worker lease plus one Recovery cadence. This is a safety recommendation, not an additional loader check.

## Idempotency cleanup — Worker-hosted

| Variable | Default | Validation / invariant |
| --- | --- | --- |
| `HOOKFLOW_IDEMPOTENCY_SWEEP_BATCH_SIZE` | `500` | Positive integer; maximum rows deleted per batch transaction. |
| `HOOKFLOW_IDEMPOTENCY_SWEEP_INTERVAL` | `1m` | Positive duration; ticker interval. |
| `HOOKFLOW_IDEMPOTENCY_SWEEP_MAX_BATCHES_PER_TICK` | `5` | Positive integer; maximum independently committed batches per tick. |

Cleanup affects expired `idempotency_records` only; it does not delete event/delivery history and is not required for key-expiry correctness.

## Metrics — API, Publisher and Worker

| Variable | Default | Validation / invariant |
| --- | --- | --- |
| `HOOKFLOW_METRICS_ADDR` | Empty (disabled) | Optional explicit `host:port`; port `1..65535`; empty/wildcard hosts, unspecified IPv4/IPv6 (including mapped forms), whitespace and `/` are rejected. Each process needs its own port. |
| `HOOKFLOW_LOG_LEVEL` | `info` (when unset/blank) | Minimum JSON log level accepted by `cmd/api`, `cmd/worker`, `cmd/outbox-publisher`, and `cmd/retention-purge`: `debug`, `info`, `warn`/`warning`, `error` (case-insensitive). Unrecognized values fail startup. |

The metrics endpoint serves Prometheus text strictly on exact `GET /metrics` (`X-Content-Type-Options: nosniff`, `Cache-Control: no-store`). Unregistered paths (including `/` and `/metrics/*`) return `404`; non-GET methods return `405` (`Allow: GET`). On `cmd/outbox-publisher` and `cmd/worker`, the operational listener also mounts exact `GET /health/live` and `GET /health/ready`. No metrics route is mounted on the public API mux. Loopback binding is recommended; any non-loopback bind requires an approved scrape topology plus network ACL/firewall restrictions. The shared metrics server verifies the bound TCP address and refuses unspecified/wildcard addresses.

### Zero-dependency runtime metric catalog

All metrics include `# HELP` and `# TYPE` metadata, keep labels strictly bounded (capped at 512 series per metric), and never include entity IDs, URLs, credentials, or raw error strings:

- **PostgreSQL pool (`cmd/api`, `cmd/worker`, `cmd/outbox-publisher`, read via pull collector on `/metrics` scrape):**
  - Gauges: `hookflow_db_pool_max_conns`, `hookflow_db_pool_total_conns`, `hookflow_db_pool_acquired_conns`, `hookflow_db_pool_idle_conns`, `hookflow_db_pool_constructing_conns`.
  - Counters: `hookflow_db_pool_acquire_total`, `hookflow_db_pool_acquire_duration_seconds_total`, `hookflow_db_pool_empty_acquire_total`, `hookflow_db_pool_empty_acquire_wait_seconds_total`, `hookflow_db_pool_canceled_acquire_total`, `hookflow_db_pool_new_conns_total`, `hookflow_db_pool_max_lifetime_destroy_total`, `hookflow_db_pool_max_idle_destroy_total`.
- **API `/v1` HTTP (`cmd/api`):**
  - `hookflow_api_http_requests_total` (`counter`, labels: `method`, `route`, `status_class`, `status_code` — strict allowlist of HTTP methods, ServeMux templates or `unmatched`, and standard status codes).
  - `hookflow_api_http_requests_in_flight` (`gauge`).
  - `hookflow_api_http_request_duration_seconds` (`histogram`, labels: `method`, `route`).
  - `hookflow_api_auth_failures_total` (`counter`, incremented on HTTP `401` rejections).
  - `hookflow_api_rate_limited_preauth_total`, `hookflow_api_rate_limited_org_total` (`counter`), `hookflow_ingest_number_inexact_total` (`counter`).
- **Worker sweepers (`cmd/worker`):**
  - Recovery: `hookflow_recovery_runs_total` (`counter`, label: `outcome`=`success|error`), `hookflow_recovery_errors_total` (`counter`), `hookflow_recovery_run_duration_seconds` (`histogram`), `hookflow_recovery_last_success_timestamp_seconds` (`gauge`), `hookflow_recovery_pass_items_total` (`counter`, labels: `pass`=`expire|repair|rearm|stale`, `result`=`selected|applied|deferred|ineligible`), `hookflow_recovery_oldest_candidate_age_seconds` (`gauge`, label: `pass`).
  - Idempotency cleanup: `hookflow_idempotency_sweep_ticks_total` (`counter`, label: `outcome`=`success|error`), `hookflow_idempotency_sweep_errors_total` (`counter`), `hookflow_idempotency_sweep_deleted_total` (`counter`), `hookflow_idempotency_sweep_batches_total` (`counter`), `hookflow_idempotency_sweep_full_batch_streak` (`gauge`), `hookflow_idempotency_sweep_duration_seconds` (`histogram`).

## Management API authentication

API keys are created, listed and revoked with the operator CLI, not over HTTP:

```bash
go run ./cmd/apikey create -organization <uuid> -name <name> \
  -scopes endpoints:write,endpoints:secrets:rotate [-expires 720h]
go run ./cmd/apikey list -organization <uuid>
go run ./cmd/apikey revoke -organization <uuid> -id <uuid>
```

`create` prints the raw token exactly once (`api_key: …`, 43-character unpadded base64url); it is stored only as an
Argon2id PHC verifier, so a lost token must be revoked and replaced. Send it as `Authorization: Bearer <token>`.

| Scope | Grants |
| --- | --- |
| `events:write` | `POST /v1/events` ingestion for the key's own organization. Granted by default when `-scopes` is omitted at creation (or when a persisted scope array is empty); a key created without `-scopes` is ingestion-only. |
| `endpoints:read` | List/get endpoints and subscriptions. |
| `endpoints:write` | Endpoint create/list/get/patch/delete and subscription create/reactivate/deactivate; implies `endpoints:read`. It does **not** grant secret rotation. |
| `endpoints:secrets:rotate` | `POST …/secret/rotate` only; it does not imply metadata read/write or any other write. |
| `billing:read` | `GET …/subscription` and `GET …/subscriptions` for the key's own organization. |
| `billing:write` | `PUT`/`DELETE …/subscription`; implies `billing:read`. |
| `deliveries:read` | The five Phase 9 read routes (`GET /v1/events`, `GET /v1/events/{event_id}`, `GET /v1/deliveries`, `GET /v1/deliveries/{delivery_id}`, `GET /v1/deliveries/{delivery_id}/attempts`) for the key's own organization. Independent of endpoint, ingestion and billing scopes; it grants no write. |
| `deliveries:retry` | `POST /v1/deliveries/{delivery_id}/retry` only, for the key's own organization. Independent of `deliveries:read`; it grants no history visibility, no endpoint write and no ingestion. |
| `operations:read` | `GET /v1/organizations/{organization_id}/operations/overview` and `GET /v1/organizations/{organization_id}/operations/endpoints` only, for the key's own organization. Independent of `deliveries:read` and every other scope; it grants no history, endpoint, billing, retry or ingestion access and returns only derived aggregates. |

Explicit empty (`-scopes ""`), blank, unknown, or wildcard scope strings are rejected fail-closed at key creation. When reading a persisted key row whose scope array is non-empty and contains only unrecognized entries, authentication grants zero privileges (`403 insufficient_scope`). A key is valid until revoked or `expires_at`.

Organization policy (all tenant writes are denied for archived organizations):

- **Suspended:** allowed — reads, secret rotation, `name`/`description` updates, pausing, endpoint soft-delete,
  subscription deactivation, organization-subscription cancellation, and API-key revocation. Denied
  (`403 organization_suspended`) — `POST /v1/events` ingestion, `POST /v1/deliveries/{delivery_id}/retry`,
  endpoint creation, `url`/`http_headers` changes, activation, subscription create/reactivate,
  organization-subscription create/replace, and API-key creation.
- **Archived:** allowed — reads under the existing policy. Denied (`403 organization_archived`) — every tenant
  write, including `POST /v1/events` ingestion, `POST /v1/deliveries/{delivery_id}/retry`, endpoint changes and
  soft-delete, subscription create/reactivate/deactivate, organization-subscription create/replace/cancellation,
  secret rotation, and API-key creation/revocation.

Cross-organization paths return `404`.

### Management contract summary

- PATCH and secret rotation require `If-Match` with the strong ETag returned by create and GET (`428` when absent, `412`
  with the current ETag for a stale or weak tag, `400` for a malformed tag). `*` is accepted as an unconditional request.
  DELETE is unconditional after tenant/archive checks.
- A PATCH that changes nothing performs no update, no audit row and no ceiling check, and returns the current ETag.
- Secret create/rotate returns the `whsec_` token once. The stored value is an `hfse1.` envelope; the API never returns
  ciphertext. Rotation re-checks `If-Match` after provider I/O and discards the wrapped secret on conflict.
- The ceiling applies to create and to `paused -> active` only; it returns `409 active_endpoint_cap`.
- Endpoint `url` values are HTTPS only, port 443 only, with no userinfo, fragment or IPv6 zone. Literal
  private, loopback, link-local, multicast, unspecified, documentation or otherwise reserved addresses are
  rejected as `400 invalid_url` on create and PATCH. A hostname is also checked with a bounded 2 s DNS
  preflight: a prohibited answer is `400 invalid_url`; a DNS failure is allowed, because delivery-time
  enforcement (not this advisory preflight) is authoritative and re-runs on every attempt.
- The organization subscription is replaced as a whole with `PUT`; when an open period exists it requires `If-Match`
  (`428`/`412` semantics are identical to PATCH). A plan change appends a period and cancels its predecessor, while a
  same-plan status or period change rewrites the open row. `DELETE` cancels the current period and retains history.
- All management writes append `audit_logs` rows with the acting API-key id and the changed field names only.

## Human identity, sessions, and `cmd/identity`

Management and Control Plane endpoints also accept PostgreSQL-backed human sessions (`__Host-hookflow_session`, opaque `hfsess_...` tokens hashed with SHA-256). Event ingestion (`POST /v1/events`) remains strictly API-key-only (`403 api_key_required`), while `/v1/auth/*`, `/v1/organizations/{organization_id}/members*`, `/v1/organizations/{organization_id}/invitations`, and `/v1/invitations/accept` require a human session (`403 session_required` for API keys). Presenting both an `Authorization` header and a session cookie returns `401 ambiguous_credentials`.

Bootstrap initial organization owners and perform out-of-band recovery with `cmd/identity`:

```bash
go run ./cmd/identity bootstrap-owner -organization <uuid> -email <email> -name <name> [-password-stdin]
go run ./cmd/identity reset-password -email <email> [-password-stdin] [-unlock]
go run ./cmd/identity set-status -email <email> -status <active|disabled>
```

Unsafe cookie-authenticated requests require a matching `Origin` header (and reject untrusted `Sec-Fetch-Site: cross-site`). Production deployments expect HTTPS; reverse proxies in front of `cmd/api` must validate and sanitize the `Host` header before forwarding. Because session cookies are issued with `SameSite=Lax`, `HOOKFLOW_ALLOWED_ORIGINS` supports same-origin and same-site sibling-subdomain callers (e.g., `console.example.com` calling `api.example.com`), whereas cross-site frontend domains will not cause browsers to send session cookies even if listed in `HOOKFLOW_ALLOWED_ORIGINS`. Human API-key creation and revocation populate `api_keys.created_by_user_id` and `api_keys.revoked_by_user_id`; API-key and CLI `cmd/apikey` actions leave them `NULL`.

Human login (`POST /v1/auth/login`) and management/pre-auth rate limiters are bounded per-replica in-process token buckets (not globally synchronized across replicas; front multi-replica deployments with edge or WAF rate limiting).

Accepting an organization invitation (`POST /v1/invitations/accept`) requires an already-`active` authenticated human user whose normalized email matches the invitation address (self-registration and invited-account password setup remain deferred beyond Phase 16E). Expired, unaccepted invitations are automatically retired when re-inviting the same email address.
