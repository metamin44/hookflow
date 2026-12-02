# Changelog — HookFlow Go SDK (`github.com/metamin44/hookflow/sdk/go`)

This module uses Go submodule semantic versioning tags with the `sdk/go/vX.Y.Z` prefix.

## Unreleased (Planned `sdk/go/v0.2.0` — Not Yet Tagged)

### Added
- **Phase 16A management pagination & filtering:**
  - `ListDeliveriesOptions.EventID` filter (`GET /v1/deliveries?event_id=...`).
  - `ListEndpointsOptions`, `EndpointList.NextCursor`, `Client.ListEndpointsPage`, and `Client.EndpointsIter`.
  - `ListEndpointSubscriptionsOptions`, `EndpointSubscriptionList.NextCursor`, `Client.ListEndpointSubscriptionsPage`, and `Client.EndpointSubscriptionsIter`.
  - `ListOrganizationSubscriptionsOptions`, `OrganizationSubscriptionList.NextCursor`, `Client.ListOrganizationSubscriptionsPage`, and `Client.OrganizationSubscriptionsIter`.
- **Phase 16B audit log read API (`audit:read`):**
  - `AuditLog`, `AuditLogList`, `ListAuditLogsOptions`, actor/target constants (`AuditActor*`, `AuditTarget*`).
  - `Client.ListAuditLogs` and `Client.AuditLogsIter` for `GET /v1/organizations/{organization_id}/audit-logs` (independent, non-inherited `audit:read` scope; IP and User-Agent fields exposed only on this endpoint).
- **Phase 16C hardening & operational helpers:**
  - `ErrPaginationStalled` sentinel error for non-advancing cursor or empty-page stall detection across all seven `iter.Seq2` iterators.
  - `(*APIError).IsBadRequest`, `IsBadRequest`, `(*APIError).IsTooManyRequests`, and `IsTooManyRequests` status helpers.
  - `MaxUserAgentBytes` (`512`) constant and expanded GoDoc examples (`sdk/go/example_test.go`, `sdk/go/webhook/example_test.go`).

### Changed & Hardened
- Updated `DefaultUserAgent` from `"hookflow-sdk-go/1.0"` to `"hookflow-sdk-go/0.2.0"`.
- Centralized all seven `iter.Seq2` pagination loops (`EventsIter`, `DeliveriesIter`, `DeliveryAttemptsIter`, `EndpointsIter`, `EndpointSubscriptionsIter`, `OrganizationSubscriptionsIter`, `AuditLogsIter`) with pre-fetch context cancellation checks, repeated-cursor detection, and empty-page stall termination.
- Added nil `*Client` receiver protection returning `ErrInvalidRequest` instead of panicking.
- Strengthened client-side input validation (non-breaking for valid inputs; malformed inputs now fail closed before sending HTTP):
  - `PageSize < 0` (all list options) and `Limit < 0` (`OperationalEndpointHealthOptions`) fail closed with `ErrInvalidRequest`; `0` omits the query parameter to use server defaults.
  - `validatePathID` rejects `"."`, `".."`, whitespace-only IDs, invalid UTF-8, and ASCII control characters with `ErrInvalidID`.
  - `WithUserAgent` rejects blank/whitespace-only strings, control characters, invalid UTF-8, and values longer than 512 bytes with `ErrInvalidOption`.
  - `PatchEndpoint`, `RotateEndpointSecret`, and `PutOrganizationSubscription` reject CR/LF and control characters in `If-Match` with `ErrInvalidRequest`.

## `sdk/go/v0.1.1` — 2026-11-29

### Fixed & Hardened (`sdk/go/webhook` & Docs)
- Hardened webhook timestamp replay tolerance arithmetic against signed `time.Duration` negation overflow and `time.Unix` wraparound on extreme timestamps.
- Improved package documentation and standalone receiver examples (`examples/webhook-receiver` / `sdk/go/README.md`).

## `sdk/go/v0.1.0` — 2026-11-28

### Added
- Initial standalone, zero-dependency Go SDK (`github.com/metamin44/hookflow/sdk/go`, Go 1.26+).
- Full `/v1/` API client coverage (event ingestion with explicit `Idempotency-Key`, endpoints, secret rotation, endpoint subscriptions, organization subscriptions, delivery history, manual delivery retry, operational overview/health) and `/health/live` & `/health/ready` probes.
- Default HTTP redirect refusal, opt-in GET-only retry policy, Contract A `ETag`/`If-Match`, tri-state `Optional[T]` PATCH fields, bounded response reads (`8 MiB`), and secret-redacted `APIError`.
- Standard Webhooks v1 verification package (`sdk/go/webhook`) with `whsec_` key validation, constant-time HMAC-SHA256 verification, symmetric 5-minute replay tolerance, `1 MiB` default body cap, and previous-secret rotation support.
