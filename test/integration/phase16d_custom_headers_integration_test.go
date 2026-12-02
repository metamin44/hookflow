//go:build integration

package integration_test

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"strings"
	"testing"
	"time"

	"github.com/metamin44/hookflow/internal/modules/apikey"
)

func TestCustomEndpointHeadersPolicyRoundTripAndRedactionIntegration(t *testing.T) {
	f := newMgmtFixture(t, mgmtOptions{})
	token, _ := f.createKey("custom-headers",
		apikey.ScopeEndpointsWrite, apikey.ScopeEventsWrite,
		apikey.ScopeDeliveriesRetry, apikey.ScopeDeliveriesRead, apikey.ScopeAuditRead)

	// 1. Create with arbitrary safe X-* headers (OD-16D-2) + verify canonicalization.
	created := f.createEndpoint(token, `{
		"name": "headers-ep",
		"url": "https://receiver.invalid/hooks",
		"http_headers": {
			"X-Environment": "production",
			"X-Routing-Key": "orders-eu",
			"X-Token-Count": "42"
		}
	}`)
	if created.HTTPHeaders["x-environment"] != "production" ||
		created.HTTPHeaders["x-routing-key"] != "orders-eu" ||
		created.HTTPHeaders["x-token-count"] != "42" {
		t.Fatalf("created headers not canonicalized: %v", created.HTTPHeaders)
	}

	// 2. Reject credential, transport, proxy, forwarding, HookFlow, webhook, non-X-, and control headers.
	const canary = "SUPER-SECRET-HEADER-VALUE-DO-NOT-LOG"
	for _, rejected := range []string{
		"Accept", "Host", "Content-Type", "Content-Length", "Transfer-Encoding",
		"Connection", "Proxy-Authorization", "X-Forwarded-For", "X-Forwarded-Host",
		"X-Real-IP", "X-HookFlow-Delivery-Id", "HookFlow-Idempotent-Replay",
		"Webhook-Signature", "X-Webhook-Signature", "Authorization", "X-API-Key", "X-",
	} {
		body := fmt.Sprintf(`{"name":"bad","url":"https://receiver.invalid/bad","http_headers":{%q:%q}}`, rejected, canary)
		reply := f.do(http.MethodPost, f.endpoints(), token, body)
		wantProblem(t, reply, http.StatusBadRequest, "invalid_headers", "http_headers")
		if bytes.Contains(reply.body, []byte(canary)) {
			t.Fatalf("rejection response echoed value for %s", rejected)
		}
	}

	// 3. Reject case-insensitive duplicates and CRLF control characters on PATCH.
	epReply := f.do(http.MethodGet, f.endpoint(created.ID), token, "")
	wantStatus(t, epReply, http.StatusOK, "get endpoint")
	etag := epReply.etag()

	wantProblem(t, f.do(http.MethodPatch, f.endpoint(created.ID), token,
		`{"http_headers":{"X-Env":"a","x-env":"b"}}`, "If-Match", etag),
		http.StatusBadRequest, "invalid_headers", "http_headers")
	wantProblem(t, f.do(http.MethodPatch, f.endpoint(created.ID), token,
		`{"http_headers":{"X-Env":"bad\r\nInjected: 1"}}`, "If-Match", etag),
		http.StatusBadRequest, "invalid_headers", "http_headers")

	// 4. Valid PATCH updating custom headers changes ETag and preserves safe headers.
	patchReply := f.do(http.MethodPatch, f.endpoint(created.ID), token,
		`{"http_headers":{"X-Environment":"canary","X-Cluster":"eu-west-1"}}`, "If-Match", etag)
	wantStatus(t, patchReply, http.StatusOK, "patch headers")
	if patchReply.etag() == etag {
		t.Fatal("ETag did not change after http_headers update")
	}
	patched := decodeMgmt[endpointDoc](t, patchReply)
	if len(patched.HTTPHeaders) != 2 || patched.HTTPHeaders["x-environment"] != "canary" || patched.HTTPHeaders["x-cluster"] != "eu-west-1" {
		t.Fatalf("unexpected patched headers: %v", patched.HTTPHeaders)
	}

	// 5. Audit log metadata must never record custom header values.
	var metas []string
	rows, err := f.pool.Query(context.Background(),
		`SELECT metadata::text FROM audit_logs WHERE organization_id = $1::uuid`, f.orgID)
	if err != nil {
		t.Fatal(err)
	}
	defer rows.Close()
	for rows.Next() {
		var m string
		if err := rows.Scan(&m); err != nil {
			t.Fatal(err)
		}
		metas = append(metas, m)
	}
	joined := strings.Join(metas, "\n")
	for _, secretOrVal := range []string{"production", "canary", "orders-eu", "eu-west-1", canary} {
		if strings.Contains(joined, secretOrVal) {
			t.Fatalf("audit log leaked header value %q: %s", secretOrVal, joined)
		}
	}

	// 6. Delivery ingestion snapshot + manual retry snapshot preserve safe custom headers
	// while stripping any historical legacy unsafe headers in storage.
	wantStatus(t, f.do(http.MethodPost, f.endpoint(created.ID)+"/subscriptions", token, `{"event_type":"order.updated"}`),
		http.StatusCreated, "subscribe order.updated")
	ingestReply := f.do(http.MethodPost, "/v1/events", token,
		`{"event_type":"order.updated","payload":{"id":1}}`, "Idempotency-Key", "custom-hdr-ingest-1")
	wantStatus(t, ingestReply, http.StatusAccepted, "ingest event")
	var accepted struct {
		EventID string `json:"event_id"`
	}
	_ = json.Unmarshal(ingestReply.body, &accepted)

	var deliveryID, snapHeaders string
	if err := f.pool.QueryRow(context.Background(),
		`SELECT id::text, http_headers::text FROM deliveries WHERE organization_id = $1::uuid AND event_id = $2::uuid`,
		f.orgID, accepted.EventID,
	).Scan(&deliveryID, &snapHeaders); err != nil {
		t.Fatal(err)
	}
	var snapMap map[string]string
	_ = json.Unmarshal([]byte(snapHeaders), &snapMap)
	if snapMap["x-environment"] != "canary" || snapMap["x-cluster"] != "eu-west-1" {
		t.Fatalf("ingested delivery snapshot lost custom headers: %v", snapMap)
	}

	// Mark delivery failed and update endpoint headers again (simulating historical legacy row too), then retry.
	if _, err := f.pool.Exec(context.Background(),
		`UPDATE deliveries SET state = 'failed', completed_at = now(), next_attempt_at = NULL WHERE id = $1::uuid`, deliveryID); err != nil {
		t.Fatal(err)
	}
	if _, err := f.pool.Exec(context.Background(),
		`UPDATE endpoints SET http_headers = '{"X-Release":"v2","X-Forwarded-For":"evil","X-Api-Key":"leak"}'::jsonb WHERE id = $1::uuid`,
		created.ID); err != nil {
		t.Fatal(err)
	}

	// GET endpoint must redact unsafe historical rows via SafeHeaders while preserving valid x-release.
	afterHistorical := decodeMgmt[endpointDoc](t, f.do(http.MethodGet, f.endpoint(created.ID), token, ""))
	if len(afterHistorical.HTTPHeaders) != 1 || afterHistorical.HTTPHeaders["x-release"] != "v2" {
		t.Fatalf("GET endpoint failed SafeHeaders filtering: %v", afterHistorical.HTTPHeaders)
	}

	retryReply := f.retryDelivery(token, deliveryID, "custom-hdr-retry-1")
	wantStatus(t, retryReply, http.StatusCreated, "retry with updated headers")
	retried := decodeMgmt[retryDeliveryDoc](t, retryReply)
	row := f.readRetryGridRow(retried.ID)
	if len(row.Headers) != 1 || row.Headers["x-release"] != "v2" {
		t.Fatalf("retry delivery snapshot = %v, want only x-release=v2", row.Headers)
	}
	_ = time.Second
}
