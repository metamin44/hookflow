# HookFlow Webhook Signature Verification Guide

HookFlow signs every outbound webhook HTTP `POST` using the **Standard Webhooks v1** HMAC-SHA256 construction. This guide specifies the exact wire format, cryptographic verification rules, zero-downtime secret rotation procedure, and safe deduplication model.

---

## 1. Outbound Wire Format

When the HookFlow Worker delivers an event to an active subscribed endpoint, it sends an HTTPS `POST` request (port `443` only; `3xx` redirects are **not** followed and fail terminally) with:

### HTTP Headers

| Header | Covered by HMAC? | Description |
| :--- | :--- | :--- |
| `webhook-id` (`Webhook-Id`) | **Yes** | Canonical lowercase delivery UUID (`deliveries.id`). Constant across automatic retries of the same delivery; **changes** on manual retries (`POST /v1/deliveries/{id}/retry`). |
| `webhook-timestamp` (`Webhook-Timestamp`) | **Yes** | Integer Unix epoch seconds (unpadded ASCII decimal digits). Regenerated **fresh on every attempt**. |
| `webhook-signature` (`Webhook-Signature`) | Signature output | Single signature in exact format `v1,<standard-base64(HMAC-SHA256)>`. HookFlow V1 emits a single signature only. |
| `X-HookFlow-Delivery-Id` | No (duplicates `webhook-id`) | Delivery UUID matching `webhook-id`. |
| `X-HookFlow-Event-Id` | **No (Untrusted)** | Owning event UUID (`events.id`). **Not included in the HMAC canonical input — NOT cryptographically authenticated.** Treat as an untrusted correlation header only. |
| `X-HookFlow-Dispatch-Sequence` | **No (Untrusted)** | 1-based dispatch sequence counter for this delivery. |
| `Content-Type` | No | Always `application/json`. |
| Allowlisted custom headers | No | Up to six lowercase custom headers configured on the endpoint (`x-tenant`, `x-tenant-id`, `x-trace-id`, `x-event-version`, `x-token-count`, `x-tokenizer-version`). |

> **Note:** HookFlow does **not** transmit an `X-HookFlow-Event-Type` header. If your receiver needs an event type or business event identifier inside the authenticated message, include it inside the event `payload` JSON object when calling `POST /v1/events`.

### HTTP Request Body

The HTTP body is the exact `payload` JSON object stored in PostgreSQL (`events.payload::text`), **not** the `{event_type, payload}` ingestion envelope. Because PostgreSQL `jsonb` may normalize key order and whitespace, you **must** verify the signature over the **exact raw HTTP request body bytes** before unmarshaling or re-encoding JSON.

---

## 2. Exact Cryptographic Construction

### Step 1: Decode the Endpoint Signing Secret

HookFlow discloses the endpoint signing secret **once** at endpoint creation (`POST /v1/organizations/{org_id}/endpoints`) or secret rotation (`POST .../secret/rotate`) in the format:

```text
whsec_<standard-base64-of-32-raw-bytes>
```

Before computing HMAC-SHA256, you **must**:
1. Verify and strip the exact `"whsec_"` prefix.
2. Decode the remainder with standard Base64 (`RFC 4648`, with `=` padding).
3. Verify the decoded key is **exactly 32 bytes**.

> **Common Bug:** Computing HMAC with the literal UTF-8 bytes of `"whsec_..."` instead of the Base64-decoded 32 raw bytes will reject every legitimate HookFlow webhook.

### Step 2: Build the Canonical Signed Input

Concatenate the exact header values and raw request body bytes with ASCII `.` (`0x2E`) separators:

```text
canonical = webhook-id + "." + webhook-timestamp + "." + rawBodyBytes
```

### Step 3: Compute HMAC-SHA256 and Compare in Constant Time

1. Validate `webhook-id` is a canonical 36-character lowercase hyphenated UUID (`[0-9a-f]{8}-...`).
2. Validate `webhook-timestamp` is 1–19 ASCII digits with no leading zero (unless `"0"`).
3. Validate `webhook-signature` starts with `"v1,"`, contains exactly one comma, has no whitespace, and decodes via standard Base64 to exactly 32 bytes.
4. Compute `expectedMAC = HMAC-SHA256(rawSecret32Bytes, canonical)`.
5. Compare `decodedSignature` and `expectedMAC` using a **constant-time comparison** (`crypto/hmac.Equal`). Never use `==` or `bytes.Equal`.

### Step 4: Enforce Replay Tolerance

Parse `webhook-timestamp` as integer Unix seconds and verify:

```text
|nowUnixSeconds - webhookTimestampSeconds| <= 300 seconds (5 minutes)
```

Reject requests outside the tolerance window to limit replay attacks. Because HookFlow regenerates `webhook-timestamp` and `webhook-signature` fresh on every retry attempt, legitimate automatic retries still pass a 5-minute window even hours after the initial attempt.

---

## 3. Known-Answer Test Vector

Use this verified synthetic test vector to validate independent verifier implementations:

- **Endpoint Secret (32 zero bytes, synthetic):** `whsec_AAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAA=`
- **Decoded Raw Key (hex):** `0000000000000000000000000000000000000000000000000000000000000000`
- **`webhook-id`:** `22222222-2222-4222-8222-222222222222`
- **`webhook-timestamp`:** `1795521600` (`2026-11-24T12:00:00Z`)
- **Exact Raw Body Bytes:** `{"order_id":"ord_123","amount":4200}`
- **Canonical Input:** `22222222-2222-4222-8222-222222222222.1795521600.{"order_id":"ord_123","amount":4200}`
- **Expected `webhook-signature`:** `v1,fV7sFcY12iFSp/mYOlnLDgnsq9rVaT4oRXE6iGT5+qY=`

---

## 4. Verifying Webhooks in Go

### Option A (Recommended): Official Go SDK (`sdk/go/webhook`)

The official Go SDK (`github.com/metamin44/hookflow/sdk/go/webhook`) uses only the Go standard library, enforces a default 1 MiB body limit and 5-minute timestamp tolerance, validates HookFlow's exact 32-byte `whsec_` format and single-signature `v1,<base64>` header, and supports current + previous secrets for rotation:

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
		webhook.WithMaxBodyBytes(1 << 20), // 1 MiB
	}
	if prev := os.Getenv("HOOKFLOW_WEBHOOK_PREVIOUS_SECRET"); prev != "" {
		opts = append(opts, webhook.WithPreviousSecrets(prev))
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

		delivery, err := verifier.VerifyRequest(r)
		if err != nil {
			if errors.Is(err, webhook.ErrBodyTooLarge) {
				http.Error(w, "payload too large", http.StatusRequestEntityTooLarge)
				return
			}
			http.Error(w, "invalid webhook signature", http.StatusUnauthorized)
			return
		}

		// Use delivery.ID (the signed webhook-id) for delivery-level deduplication.
		// Never trust delivery.UntrustedEventID for security-sensitive deduplication.
		var payload map[string]any
		if err := json.Unmarshal(delivery.Body, &payload); err != nil {
			http.Error(w, "invalid JSON", http.StatusBadRequest)
			return
		}

		w.WriteHeader(http.StatusOK)
	}, nil
}
```

### Option B: Standalone Go Standard Library Implementation

If you cannot import `sdk/go/webhook`, implement the exact sequence below. Validate `webhook-id` (canonical lowercase UUID), `webhook-timestamp` (strict unpadded non-negative ASCII integer), and `webhook-signature` (single `v1,<base64>` signature) per Step 3, and compare timestamps with overflow-safe integer arithmetic (avoiding `time.Duration` overflow on extreme timestamps):

```go
func verifyHookFlowWebhook(secret string, headers http.Header, rawBody []byte, now time.Time) error {
	if !strings.HasPrefix(secret, "whsec_") {
		return errors.New("invalid secret prefix")
	}
	key, err := base64.StdEncoding.DecodeString(strings.TrimPrefix(secret, "whsec_"))
	if err != nil || len(key) != 32 {
		return errors.New("invalid secret length")
	}

	id := headers.Get("webhook-id")
	ts := headers.Get("webhook-timestamp")
	sigHeader := headers.Get("webhook-signature")
	if !isCanonicalLowercaseUUID(id) || !isStrictUnixDecimal(ts) ||
		!strings.HasPrefix(sigHeader, "v1,") || strings.Count(sigHeader, ",") != 1 {
		return errors.New("missing or malformed webhook headers")
	}

	decodedSig, err := base64.StdEncoding.DecodeString(strings.TrimPrefix(sigHeader, "v1,"))
	if err != nil || len(decodedSig) != sha256.Size {
		return errors.New("malformed signature")
	}

	seconds, err := strconv.ParseInt(ts, 10, 64)
	if err != nil || seconds < 0 {
		return errors.New("invalid timestamp")
	}
	if !withinTolerance(now, seconds, 5*time.Minute) {
		return errors.New("timestamp outside 5-minute tolerance")
	}

	mac := hmac.New(sha256.New, key)
	mac.Write([]byte(id))
	mac.Write([]byte{'.'})
	mac.Write([]byte(ts))
	mac.Write([]byte{'.'})
	mac.Write(rawBody)
	if !hmac.Equal(decodedSig, mac.Sum(nil)) {
		return errors.New("signature mismatch")
	}
	return nil
}

// withinTolerance checks |now - Unix(signedSec, 0)| <= tolerance without
// int64 time.Duration overflow (now.Sub overflows beyond ~292 years).
func withinTolerance(now time.Time, signedSec int64, tolerance time.Duration) bool {
	if tolerance <= 0 {
		return false
	}
	nowUTC := now.UTC()
	nowSec := nowUTC.Unix()
	nowNano := int64(nowUTC.Nanosecond())
	tolSec := int64(tolerance / time.Second)
	tolNano := int64(tolerance % time.Second)

	if signedSec >= nowSec {
		if nowNano > 0 {
			if signedSec == nowSec {
				return true
			}
			secDiff := signedSec - nowSec - 1
			nanoDiff := int64(time.Second) - nowNano
			return secDiff < tolSec || (secDiff == tolSec && nanoDiff <= tolNano)
		}
		return signedSec-nowSec <= tolSec
	}
	// signedSec < nowSec: exact difference is (nowSec - signedSec)s + nowNano ns.
	if nowSec > math.MaxInt64+signedSec {
		return false
	}
	secDiff := nowSec - signedSec
	return secDiff < tolSec || (secDiff == tolSec && nowNano <= tolNano)
}
```

---

## 5. Event Identity and Deduplication

Understanding which headers are signed is critical for safe idempotency:

1. **Delivery-level deduplication (automatic retries):**
   - `webhook-id` (`Delivery.ID`) is HookFlow's `deliveries.id` UUID and **is cryptographically covered by the HMAC**.
   - Across automatic retries of the same delivery, `webhook-id` stays identical while `webhook-timestamp` and `webhook-signature` are freshly regenerated.
   - Deduplicating on `webhook-id` safely suppresses duplicate processing of automatic retries.
2. **Business-level deduplication (manual retries / multiple generations):**
   - Calling `POST /v1/deliveries/{delivery_id}/retry` creates a **new** delivery generation (`generation >= 2`) with a **new `webhook-id`**.
   - **`X-HookFlow-Event-Id` is NOT part of HookFlow's HMAC canonical input.** Verifying the HMAC does **not** prove `X-HookFlow-Event-Id` was unmodified in transit. Treat `X-HookFlow-Event-Id` strictly as an untrusted correlation header (for example, debug logging).
   - For security-sensitive business deduplication across manual delivery generations, embed an **application-owned event identifier** (such as `"app_event_id"` or `"order_id"` + `"event_version"`) inside the **signed JSON payload** when ingesting the event.
3. **Durable Storage in Production (Transactional Deduplication):**
   - Never rely on an in-memory map in production — process restarts and horizontal scaling will drop deduplication state.
   - Never mark a delivery as processed **before** your business side effects commit; otherwise a transient handler failure (`500`) causes subsequent HookFlow retries to be falsely treated as duplicates and permanently dropped.
   - Store processed `webhook-id` (and signed payload business IDs) inside the **same PostgreSQL transaction** as your business writes:

```sql
CREATE TABLE processed_webhook_deliveries (
    delivery_id uuid PRIMARY KEY,
    processed_at timestamptz NOT NULL DEFAULT now()
);

-- Inside one database transaction per verified webhook:
INSERT INTO processed_webhook_deliveries (delivery_id)
VALUES ($1)
ON CONFLICT (delivery_id) DO NOTHING
RETURNING delivery_id;
-- If 0 rows returned: already processed -> commit and return 200 OK.
-- If 1 row returned: apply business state updates in the same transaction,
-- then commit and return 200 OK. Any failure rolls back both writes so
-- HookFlow's retry processes cleanly.
```

---

## 6. Zero-Downtime Secret Rotation

When you call `POST /v1/organizations/{org_id}/endpoints/{endpoint_id}/secret/rotate`:
- HookFlow immediately updates `endpoints.secret_encrypted` for all **future** events and manual retries.
- **In-flight deliveries** that were already created before rotation retain their immutable `deliveries.secret_encrypted` snapshot (signed with the **old** secret).

Follow this zero-downtime rotation procedure:

1. Rotate the endpoint secret with `If-Match` and capture the new one-time `whsec_...` token.
2. Deploy your receiver with **both** secrets configured:
   - `HOOKFLOW_WEBHOOK_SECRET=<new-secret>`
   - `HOOKFLOW_WEBHOOK_PREVIOUS_SECRET=<old-secret>`
   (`sdk/go/webhook.WithPreviousSecrets` checks all configured keys in constant time.)
3. Keep the previous secret active at least through HookFlow's 12-hour automatic retry horizon (or until Delivery History confirms all pre-rotation deliveries have reached a terminal state).
4. Remove `HOOKFLOW_WEBHOOK_PREVIOUS_SECRET` and redeploy.

---

## 7. Delivery Response Status Codes and Retry Behavior

| Receiver HTTP Response | HookFlow Worker Classification |
| :--- | :--- |
| `200`–`299` | **Succeeded** — delivery complete. Return `2xx` promptly (ideally after verifying and durably enqueueing work). |
| `408`, `429`, `500`–`599` | **Retryable failure** — scheduled on the deterministic jittered retry ladder (up to **8 total attempts** = 1 initial attempt + up to 7 automatic retries; ladder base delays `10s, 30s, 2m, 5m, 15m, 1h, 4h`, capped by the `12h` retry horizon). On `429`, HookFlow honors valid `Retry-After` headers capped at 1 hour. |
| `300`–`399` | **Terminal failure** — redirects are never followed. |
| Other `400`–`499` (e.g., `400`, `401`, `403`, `404`, `413`) | **Terminal failure** — will not be automatically retried (can be manually retried via `POST /v1/deliveries/{id}/retry` once fixed). |

---

## 8. Common Verification Anti-Patterns to Avoid

- **Do not** hash with the raw `"whsec_..."` string without Base64-decoding the 32-byte key.
- **Do not** unmarshal and re-marshal JSON before verifying the HMAC.
- **Do not** compare signatures with `==` or `bytes.Equal`; always use constant-time `hmac.Equal`.
- **Do not** disable timestamp tolerance checks in production.
- **Do not** read `r.Body` without a size limit (`io.LimitReader` / `http.MaxBytesReader`).
- **Do not** trust unsigned `X-HookFlow-Event-Id` for security-sensitive deduplication.
- **Do not** log `HOOKFLOW_WEBHOOK_SECRET`, `HOOKFLOW_WEBHOOK_PREVIOUS_SECRET`, or sensitive raw webhook payloads.
