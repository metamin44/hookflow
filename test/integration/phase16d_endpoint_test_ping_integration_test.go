//go:build integration

package integration_test

import (
	"context"
	"crypto/hmac"
	"crypto/sha256"
	"encoding/base64"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/metamin44/hookflow/internal/app/accesskeys"
	eventapp "github.com/metamin44/hookflow/internal/app/event"
	"github.com/metamin44/hookflow/internal/app/management"
	"github.com/metamin44/hookflow/internal/app/outbox"
	"github.com/metamin44/hookflow/internal/modules/apikey"
	"github.com/metamin44/hookflow/internal/platform/secrets"
	"github.com/metamin44/hookflow/internal/shared/eventtype"
)

type endpointTestDoc struct {
	EventID    string    `json:"event_id"`
	DeliveryID string    `json:"delivery_id"`
	EndpointID string    `json:"endpoint_id"`
	EventType  string    `json:"event_type"`
	Status     string    `json:"status"`
	CreatedAt  time.Time `json:"created_at"`
}

func TestEndpointTestPingAsyncWorkerE2EAndInvariantsIntegration(t *testing.T) {
	f := newFixture(t)

	var deliveredCount atomic.Int64
	type capture struct {
		headers http.Header
		body    []byte
	}
	received := make(chan capture, 4)

	receiver := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		deliveredCount.Add(1)
		body, _ := io.ReadAll(r.Body)
		received <- capture{headers: r.Header.Clone(), body: body}
		w.WriteHeader(http.StatusOK)
	}))
	t.Cleanup(receiver.Close)

	mgmtSvc, err := management.NewService(f.pool, f.provider, 10, f.logger, secrets.DefaultReader())
	if err != nil {
		t.Fatalf("NewService: %v", err)
	}
	auth, err := management.NewAuthenticator(f.pool, apikey.NewVerifier())
	if err != nil {
		t.Fatalf("NewAuthenticator: %v", err)
	}
	ingester, err := eventapp.NewService(f.pool, eventapp.Options{})
	if err != nil {
		t.Fatalf("NewEventService: %v", err)
	}
	handler, err := management.NewHandler(mgmtSvc, auth, ingester, f.logger)
	if err != nil {
		t.Fatalf("NewHandler: %v", err)
	}
	mux := http.NewServeMux()
	handler.Register(mux)
	apiSrv := httptest.NewServer(mux)
	t.Cleanup(apiSrv.Close)

	akSvc, err := accesskeys.NewService(f.pool, secrets.DefaultReader())
	if err != nil {
		t.Fatalf("accesskeys.NewService: %v", err)
	}
	token, _, err := akSvc.Create(context.Background(), f.orgID, "test-ping-key", []string{
		apikey.ScopeEndpointsWrite, apikey.ScopeDeliveriesRead,
	}, nil)
	if err != nil {
		t.Fatalf("create api key: %v", err)
	}

	httpDo := func(method, path, idempotencyKey, body string) (*http.Response, []byte) {
		t.Helper()
		var reader io.Reader
		if body != "" {
			reader = strings.NewReader(body)
		}
		req, err := http.NewRequest(method, apiSrv.URL+path, reader)
		if err != nil {
			t.Fatalf("build request: %v", err)
		}
		req.Header.Set("Authorization", "Bearer "+token)
		if body != "" {
			req.Header.Set("Content-Type", "application/json")
		}
		if idempotencyKey != "" {
			req.Header.Set("Idempotency-Key", idempotencyKey)
		}
		resp, err := (&http.Client{Timeout: 10 * time.Second}).Do(req)
		if err != nil {
			t.Fatalf("%s %s: %v", method, path, err)
		}
		defer func() { _ = resp.Body.Close() }()
		data, err := io.ReadAll(resp.Body)
		if err != nil {
			t.Fatalf("read response: %v", err)
		}
		return resp, data
	}

	// Create primary endpoint with custom X-* header + a second bystander endpoint
	// subscribed directly to hookflow.endpoint.test to prove ZERO fan-out.
	resp1, rawEp1 := httpDo(http.MethodPost, "/v1/organizations/"+f.orgID+"/endpoints", "",
		`{"name":"target-ep","url":"`+deliveryTestURL+`","http_headers":{"X-Environment":"staging"}}`)
	if resp1.StatusCode != http.StatusCreated {
		t.Fatalf("create ep1 status=%d body=%s", resp1.StatusCode, rawEp1)
	}
	var ep1 struct {
		ID     string `json:"id"`
		Secret string `json:"secret"`
	}
	_ = json.Unmarshal(rawEp1, &ep1)

	resp2, rawEp2 := httpDo(http.MethodPost, "/v1/organizations/"+f.orgID+"/endpoints", "",
		`{"name":"bystander-ep","url":"https://bystander.invalid/hooks"}`)
	if resp2.StatusCode != http.StatusCreated {
		t.Fatalf("create ep2 status=%d body=%s", resp2.StatusCode, rawEp2)
	}
	var ep2 struct {
		ID string `json:"id"`
	}
	_ = json.Unmarshal(rawEp2, &ep2)
	subResp, _ := httpDo(http.MethodPost, "/v1/organizations/"+f.orgID+"/endpoints/"+ep2.ID+"/subscriptions", "",
		`{"event_type":"`+eventtype.EndpointTestEventType+`"}`)
	if subResp.StatusCode != http.StatusCreated {
		t.Fatalf("subscribe bystander status=%d", subResp.StatusCode)
	}

	// Trigger TestEndpoint.
	testPath := "/v1/organizations/" + f.orgID + "/endpoints/" + ep1.ID + "/test"
	respTest, bodyTest := httpDo(http.MethodPost, testPath, "ping-e2e-1", `{}`)
	if respTest.StatusCode != http.StatusAccepted {
		t.Fatalf("test endpoint status=%d body=%s", respTest.StatusCode, bodyTest)
	}
	var doc endpointTestDoc
	if err := json.Unmarshal(bodyTest, &doc); err != nil {
		t.Fatalf("decode test response: %v", err)
	}
	if doc.EventType != eventtype.EndpointTestEventType || doc.EndpointID != ep1.ID || doc.Status != "accepted" {
		t.Fatalf("unexpected test doc: %+v", doc)
	}
	if respTest.Header.Get("Location") != "/v1/deliveries/"+doc.DeliveryID {
		t.Fatalf("Location = %q", respTest.Header.Get("Location"))
	}
	if eventtype.IsBillable(doc.EventType) {
		t.Fatal("hookflow.endpoint.test must not be billable")
	}

	// Verify 24h expiry, destination_count=1, no subscription fan-out, and outbox row.
	var receivedAt, expiresAt time.Time
	var destCount int
	if err := f.pool.QueryRow(context.Background(),
		`SELECT received_at, expires_at, destination_count FROM events WHERE organization_id = $1::uuid AND id = $2::uuid`,
		f.orgID, doc.EventID,
	).Scan(&receivedAt, &expiresAt, &destCount); err != nil {
		t.Fatalf("read test event: %v", err)
	}
	diff := expiresAt.Sub(receivedAt)
	if destCount != 1 || diff < 23*time.Hour+59*time.Minute || diff > 24*time.Hour+time.Minute {
		t.Fatalf("unexpected event fields: destCount=%d ttl=%v", destCount, diff)
	}
	var deliveryCount int
	var subID *string
	if err := f.pool.QueryRow(context.Background(),
		`SELECT count(*), max(endpoint_subscription_id::text) FROM deliveries WHERE organization_id = $1::uuid AND event_id = $2::uuid`,
		f.orgID, doc.EventID,
	).Scan(&deliveryCount, &subID); err != nil || deliveryCount != 1 || subID != nil {
		t.Fatalf("targeted delivery mismatch: count=%d subID=%v err=%v", deliveryCount, subID, err)
	}

	// Idempotent replay with same key & same endpoint.
	respReplay, bodyReplay := httpDo(http.MethodPost, testPath, "ping-e2e-1", ``)
	if respReplay.StatusCode != http.StatusAccepted || respReplay.Header.Get("HookFlow-Idempotent-Replay") != "true" {
		t.Fatalf("replay status=%d replay_hdr=%q", respReplay.StatusCode, respReplay.Header.Get("HookFlow-Idempotent-Replay"))
	}
	var replayDoc endpointTestDoc
	_ = json.Unmarshal(bodyReplay, &replayDoc)
	if replayDoc.EventID != doc.EventID || replayDoc.DeliveryID != doc.DeliveryID {
		t.Fatalf("replay returned different IDs: got %+v want %+v", replayDoc, doc)
	}

	// Idempotency key conflict on different endpoint.
	respConflict, _ := httpDo(http.MethodPost, "/v1/organizations/"+f.orgID+"/endpoints/"+ep2.ID+"/test", "ping-e2e-1", `{}`)
	if respConflict.StatusCode != http.StatusConflict {
		t.Fatalf("idempotency conflict status = %d, want 409", respConflict.StatusCode)
	}

	// Relay outbox -> RabbitMQ -> Worker -> TLS Receiver and verify HMAC signature + X-* header.
	claim := f.claimOne(t)
	if claim.DeliveryID != doc.DeliveryID {
		t.Fatalf("outbox claimed %s, want %s", claim.DeliveryID, doc.DeliveryID)
	}
	pub := newPublisherSession(t, f)
	if res, err := pub.Publish(context.Background(), claim); err != nil || string(res) != "confirmed" {
		t.Fatalf("publish test delivery = %q, %v", res, err)
	}
	if ok, err := outbox.NewStore(f.pool, f.logger).MarkPublished(context.Background(), claim); err != nil || !ok {
		t.Fatalf("MarkPublished = %t, %v", ok, err)
	}

	cfg := testWorkerConfig(1)
	runtime, _, _ := f.newWorker(t, cfg, pinnedClient(t, receiver))
	run := startConsumer(t, f.newConsumer(t, cfg, runtime))
	eventually(t, 8*time.Second, "endpoint test delivery to succeed", func() error {
		row := f.readDelivery(t, doc.DeliveryID)
		if row.state != "succeeded" || row.attemptCount != 1 {
			return &stateError{got: row.state, attempts: row.attemptCount, want: "succeeded"}
		}
		return nil
	})
	run.stop(t)
	requireDispatchQueueEmpty(t, f)

	if deliveredCount.Load() != 1 {
		t.Fatalf("receiver got %d HTTP deliveries, want 1", deliveredCount.Load())
	}
	got := <-received
	if got.headers.Get("X-Environment") != "staging" {
		t.Fatalf("missing custom X-Environment header: %v", got.headers)
	}
	// Verify HMAC-SHA256 webhook signature independently using one-time secret.
	rawKey, err := base64.StdEncoding.DecodeString(strings.TrimPrefix(ep1.Secret, "whsec_"))
	if err != nil {
		t.Fatalf("decode whsec secret: %v", err)
	}
	mac := hmac.New(sha256.New, rawKey)
	mac.Write([]byte(got.headers.Get("Webhook-Id") + "." + got.headers.Get("Webhook-Timestamp") + "." + string(got.body)))
	wantSig := "v1," + base64.StdEncoding.EncodeToString(mac.Sum(nil))
	if got.headers.Get("Webhook-Signature") != wantSig {
		t.Fatalf("Webhook-Signature mismatch: got %q want %q", got.headers.Get("Webhook-Signature"), wantSig)
	}

	// Verify audit row recorded without leaking endpoint secret or headers.
	var auditMeta string
	if err := f.pool.QueryRow(context.Background(),
		`SELECT metadata::text FROM audit_logs WHERE organization_id = $1::uuid AND action = 'endpoint.tested' AND target_id = $2::uuid`,
		f.orgID, ep1.ID,
	).Scan(&auditMeta); err != nil {
		t.Fatalf("read endpoint.tested audit row: %v", err)
	}
	if strings.Contains(auditMeta, ep1.Secret) || strings.Contains(auditMeta, "staging") {
		t.Fatalf("audit row leaked secret or header value: %s", auditMeta)
	}
}

func TestEndpointTestPingStatePolicyAndRateLimitIntegration(t *testing.T) {
	f := newMgmtFixture(t, mgmtOptions{})
	token, _ := f.createKey("ping-policy", apikey.ScopeEndpointsWrite)
	ep := f.createEndpoint(token, `{"name":"ep","url":"https://example.test/ping"}`)

	// Pause endpoint -> 409 endpoint_ineligible.
	wantStatus(t, f.do(http.MethodPatch, f.endpoint(ep.ID), token, `{"status":"paused"}`, "If-Match", "*"),
		http.StatusOK, "pause endpoint")
	wantProblem(t, f.do(http.MethodPost, f.endpoint(ep.ID)+"/test", token, `{}`, "Idempotency-Key", "paused-k"),
		http.StatusConflict, "endpoint_ineligible", "")

	// Re-activate.
	wantStatus(t, f.do(http.MethodPatch, f.endpoint(ep.ID), token, `{"status":"active"}`, "If-Match", "*"),
		http.StatusOK, "activate endpoint")

	// Foreign tenant -> 404.
	foreignOrg := mustID(t)
	if _, err := f.pool.Exec(context.Background(),
		`INSERT INTO organizations (id, name, status) VALUES ($1::uuid, $2, 'active')`,
		foreignOrg, "foreign-"+foreignOrg); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		_, _ = f.pool.Exec(context.Background(), `DELETE FROM organizations WHERE id = $1::uuid`, foreignOrg)
	})
	foreignToken := f.createKeyFor(foreignOrg, "foreign-k", apikey.ScopeEndpointsWrite)
	wantProblem(t, f.do(http.MethodPost, f.endpoint(ep.ID)+"/test", foreignToken, `{}`, "Idempotency-Key", "f-k"),
		http.StatusNotFound, "not_found", "")

	// Concurrent burst against 10/min burst-5 limit -> exactly 5 accepted, remaining 429.
	// Use a dedicated fresh active organization so earlier tests do not pre-consume a burst token.
	burstOrg := mustID(t)
	if _, err := f.pool.Exec(context.Background(),
		`INSERT INTO organizations (id, name, status) VALUES ($1::uuid, $2, 'active')`,
		burstOrg, "burst-"+burstOrg); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		_, _ = f.pool.Exec(context.Background(), `DELETE FROM organizations WHERE id = $1::uuid`, burstOrg)
	})
	burstToken := f.createKeyFor(burstOrg, "burst-k", apikey.ScopeEndpointsWrite)
	burstEpReply := f.do(http.MethodPost, "/v1/organizations/"+burstOrg+"/endpoints", burstToken,
		`{"name":"ep-burst","url":"https://example.test/burst"}`)
	wantStatus(t, burstEpReply, http.StatusCreated, "create burst endpoint")
	burstEp := decodeMgmt[endpointDoc](t, burstEpReply)

	var (
		wg          sync.WaitGroup
		accepted    atomic.Int32
		rateLimited atomic.Int32
	)
	for i := 0; i < 9; i++ {
		wg.Add(1)
		go func(idx int) {
			defer wg.Done()
			st := f.status(http.MethodPost, "/v1/organizations/"+burstOrg+"/endpoints/"+burstEp.ID+"/test", burstToken, `{}`,
				"Idempotency-Key", "burst-key-"+string(rune('a'+idx)))
			switch st {
			case http.StatusAccepted:
				accepted.Add(1)
			case http.StatusTooManyRequests:
				rateLimited.Add(1)
			default:
				t.Errorf("unexpected concurrent test status %d", st)
			}
		}(i)
	}
	wg.Wait()
	if accepted.Load() != 5 || rateLimited.Load() != 4 {
		t.Fatalf("concurrent burst outcomes: accepted=%d rateLimited=%d, want 5 and 4", accepted.Load(), rateLimited.Load())
	}

	// Deleted endpoint -> 404 (on separate foreignOrg to avoid waiting on primary bucket refill).
	createForeignEp := func(name, url string) endpointDoc {
		reply := f.do(http.MethodPost, "/v1/organizations/"+foreignOrg+"/endpoints", foreignToken,
			`{"name":"`+name+`","url":"`+url+`"}`)
		wantStatus(t, reply, http.StatusCreated, "create foreign endpoint")
		return decodeMgmt[endpointDoc](t, reply)
	}
	epDel := createForeignEp("ep-del", "https://example.test/del")
	wantStatus(t, f.do(http.MethodDelete, "/v1/organizations/"+foreignOrg+"/endpoints/"+epDel.ID, foreignToken, ""), http.StatusNoContent, "delete foreign ep")
	wantProblem(t, f.do(http.MethodPost, "/v1/organizations/"+foreignOrg+"/endpoints/"+epDel.ID+"/test", foreignToken, `{}`, "Idempotency-Key", "del-k"),
		http.StatusNotFound, "not_found", "")

	epOrgState := createForeignEp("ep-state", "https://example.test/state")
	if _, err := f.pool.Exec(context.Background(), `UPDATE organizations SET status = 'suspended' WHERE id = $1::uuid`, foreignOrg); err != nil {
		t.Fatal(err)
	}
	wantProblem(t, f.do(http.MethodPost, "/v1/organizations/"+foreignOrg+"/endpoints/"+epOrgState.ID+"/test", foreignToken, `{}`, "Idempotency-Key", "susp-k"),
		http.StatusForbidden, "organization_suspended", "")
	if _, err := f.pool.Exec(context.Background(), `UPDATE organizations SET status = 'archived' WHERE id = $1::uuid`, foreignOrg); err != nil {
		t.Fatal(err)
	}
	wantProblem(t, f.do(http.MethodPost, "/v1/organizations/"+foreignOrg+"/endpoints/"+epOrgState.ID+"/test", foreignToken, `{}`, "Idempotency-Key", "arch-k"),
		http.StatusForbidden, "organization_archived", "")
}
