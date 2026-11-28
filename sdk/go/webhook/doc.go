// Package webhook verifies Standard Webhooks v1 signatures produced by the
// HookFlow Worker.
//
// HookFlow signs every outbound webhook HTTP POST using HMAC-SHA256 over the
// exact canonical byte sequence:
//
//	webhook-id + "." + webhook-timestamp + "." + rawBody
//
// The HMAC key is the raw 32-byte secret obtained by stripping the "whsec_"
// prefix from HookFlow's one-time endpoint secret and decoding standard Base64.
//
// # Event Identity and Deduplication
//
// The webhook-id header carries HookFlow's delivery UUID (deliveries.id) and
// is covered by the HMAC signature. Across automatic retries of the same
// delivery, webhook-id remains constant while webhook-timestamp and
// webhook-signature are regenerated fresh on every attempt. Use Delivery.ID
// (webhook-id) for delivery-level deduplication across automatic retries.
//
// The X-HookFlow-Event-Id header is NOT part of the current HMAC canonical
// input and is therefore NOT cryptographically authenticated. Treat
// Delivery.UntrustedEventID as an untrusted correlation header only. For
// business-level deduplication across manual delivery generations, embed an
// application-owned event identifier inside the signed JSON payload.
package webhook
