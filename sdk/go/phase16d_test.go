package hookflow

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"
	"time"
)

func TestSDKPhase16DTestEndpointAndValidation(t *testing.T) {
	t.Parallel()
	const (
		orgID = "019372a0-4c6a-7000-8000-000000000001"
		epID  = "019372a0-4c6a-7000-8000-000000000002"
	)

	var nilClient *Client
	if _, err := nilClient.TestEndpoint(context.Background(), orgID, epID, "k1"); !errors.Is(err, ErrInvalidRequest) {
		t.Fatalf("nilClient.TestEndpoint err = %v, want ErrInvalidRequest", err)
	}

	var calls atomic.Int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		calls.Add(1)
		if r.Method != http.MethodPost || r.URL.Path != "/v1/organizations/"+orgID+"/endpoints/"+epID+"/test" {
			t.Fatalf("unexpected request: %s %s", r.Method, r.URL.Path)
		}
		if r.Header.Get("Idempotency-Key") != "ping-key-1" {
			t.Fatalf("Idempotency-Key = %q", r.Header.Get("Idempotency-Key"))
		}
		w.Header().Set("Location", "/v1/deliveries/019372a0-4c6a-7000-8000-000000000009")
		if calls.Load() == 2 {
			w.Header().Set("HookFlow-Idempotent-Replay", "true")
		}
		w.WriteHeader(http.StatusAccepted)
		_, _ = w.Write([]byte(`{"event_id":"019372a0-4c6a-7000-8000-000000000008","delivery_id":"019372a0-4c6a-7000-8000-000000000009","endpoint_id":"` + epID + `","event_type":"hookflow.endpoint.test","status":"accepted","created_at":"2026-12-03T00:00:00Z"}`))
	}))
	defer srv.Close()

	client, err := NewClient(srv.URL, "secret-token")
	if err != nil {
		t.Fatal(err)
	}

	for _, bad := range []struct {
		org, ep, key string
		wantErr      error
	}{
		{"", epID, "k", ErrInvalidID},
		{"..", epID, "k", ErrInvalidID},
		{orgID, "", "k", ErrInvalidID},
		{orgID, epID, "", ErrInvalidIdempotencyKey},
		{orgID, epID, strings.Repeat("k", 201), ErrInvalidIdempotencyKey},
	} {
		if _, err := client.TestEndpoint(context.Background(), bad.org, bad.ep, bad.key); !errors.Is(err, bad.wantErr) {
			t.Fatalf("TestEndpoint(%+v) err = %v, want %v", bad, err, bad.wantErr)
		}
	}
	if calls.Load() != 0 {
		t.Fatalf("invalid inputs triggered %d HTTP calls", calls.Load())
	}

	res, err := client.TestEndpoint(context.Background(), orgID, epID, "ping-key-1")
	if err != nil {
		t.Fatalf("TestEndpoint: %v", err)
	}
	if res.Replayed || res.EventType != EndpointTestEventType || res.Location != "/v1/deliveries/019372a0-4c6a-7000-8000-000000000009" {
		t.Fatalf("unexpected TestEndpointResult: %+v", res)
	}
	replay, err := client.TestEndpoint(context.Background(), orgID, epID, "ping-key-1")
	if err != nil || !replay.Replayed {
		t.Fatalf("expected replayed=true, got %+v err=%v", replay, err)
	}
}

func TestSDKPhase16DBulkRetryValidationAndReplay(t *testing.T) {
	t.Parallel()
	var nilClient *Client
	if _, err := nilClient.BulkRetryDeliveries(context.Background(), []string{"d1"}, "k1"); !errors.Is(err, ErrInvalidRequest) {
		t.Fatalf("nilClient.BulkRetryDeliveries err = %v, want ErrInvalidRequest", err)
	}

	var calls atomic.Int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		calls.Add(1)
		if r.Method != http.MethodPost || r.URL.Path != "/v1/deliveries/retry" {
			t.Fatalf("unexpected request: %s %s", r.Method, r.URL.Path)
		}
		var body BulkRetryDeliveriesRequest
		if err := json.NewDecoder(r.Body).Decode(&body); err != nil {
			t.Fatal(err)
		}
		if len(body.DeliveryIDs) != 2 {
			t.Fatalf("got %d ids, want 2", len(body.DeliveryIDs))
		}
		w.Header().Set("HookFlow-Idempotent-Replay", "true")
		w.WriteHeader(http.StatusOK)
		_, _ = w.Write([]byte(`{"summary":{"requested":2,"retried":1,"failed":1},"results":[{"delivery_id":"d1","status":"retried","new_delivery_id":"d3","generation":2,"state":"pending"},{"delivery_id":"d2","status":"failed","error_code":"not_found"}]}`))
	}))
	defer srv.Close()

	client, err := NewClient(srv.URL, "secret-token")
	if err != nil {
		t.Fatal(err)
	}

	tooMany := make([]string, 101)
	for i := range tooMany {
		tooMany[i] = "id-" + string(rune('a'+i%26))
	}
	for _, bad := range [][]string{
		nil,
		{},
		{"", "d2"},
		{" d1 "},
		{"d1", "d1"},
		tooMany,
	} {
		if _, err := client.BulkRetryDeliveries(context.Background(), bad, "k1"); !errors.Is(err, ErrInvalidRequest) {
			t.Fatalf("BulkRetryDeliveries(%v) err = %v, want ErrInvalidRequest", len(bad), err)
		}
	}
	if _, err := client.BulkRetryDeliveries(context.Background(), []string{"d1"}, ""); !errors.Is(err, ErrInvalidIdempotencyKey) {
		t.Fatalf("empty idempotency key err = %v, want ErrInvalidIdempotencyKey", err)
	}
	if calls.Load() != 0 {
		t.Fatalf("client-side validation made %d calls", calls.Load())
	}

	out, err := client.BulkRetryDeliveries(context.Background(), []string{"d1", "d2"}, "bulk-key-1")
	if err != nil {
		t.Fatalf("BulkRetryDeliveries: %v", err)
	}
	if !out.Replayed || out.Summary.Requested != 2 || out.Summary.Retried != 1 || out.Summary.Failed != 1 || len(out.Results) != 2 {
		t.Fatalf("unexpected BulkRetryDeliveriesResult: %+v", out)
	}
}

func TestSDKPhase16DAPIKeysLifecyclePaginationAndValidation(t *testing.T) {
	t.Parallel()
	const (
		orgID  = "019372a0-4c6a-7000-8000-000000000001"
		key1ID = "019372a0-4c6a-7000-8000-000000000011"
		key2ID = "019372a0-4c6a-7000-8000-000000000012"
	)

	var nilClient *Client
	if _, err := nilClient.ListAPIKeys(context.Background(), orgID, nil); !errors.Is(err, ErrInvalidRequest) {
		t.Fatalf("nil ListAPIKeys = %v", err)
	}
	if _, err := nilClient.GetAPIKey(context.Background(), orgID, key1ID); !errors.Is(err, ErrInvalidRequest) {
		t.Fatalf("nil GetAPIKey = %v", err)
	}
	if _, err := nilClient.CreateAPIKey(context.Background(), orgID, CreateAPIKeyRequest{Name: "a", Scopes: []string{"events:write"}}); !errors.Is(err, ErrInvalidRequest) {
		t.Fatalf("nil CreateAPIKey = %v", err)
	}
	if _, err := nilClient.RevokeAPIKey(context.Background(), orgID, key1ID); !errors.Is(err, ErrInvalidRequest) {
		t.Fatalf("nil RevokeAPIKey = %v", err)
	}

	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch {
		case r.Method == http.MethodPost && r.URL.Path == "/v1/organizations/"+orgID+"/api-keys":
			w.Header().Set("Location", "/v1/organizations/"+orgID+"/api-keys/"+key1ID)
			w.WriteHeader(http.StatusCreated)
			_, _ = w.Write([]byte(`{"id":"` + key1ID + `","organization_id":"` + orgID + `","name":"ci","key_prefix":"abcd1234","hash_algorithm":"argon2id","scopes":["events:write"],"last_used_at":null,"expires_at":null,"revoked_at":null,"created_at":"2026-12-03T00:00:00Z","api_key":"raw-once-secret"}`))
		case r.Method == http.MethodGet && r.URL.Path == "/v1/organizations/"+orgID+"/api-keys":
			if got := r.URL.Query().Get("status"); got != "active" {
				t.Fatalf("status = %q, want active", got)
			}
			if r.URL.Query().Get("cursor") == "" {
				_, _ = w.Write([]byte(`{"api_keys":[{"id":"` + key1ID + `","organization_id":"` + orgID + `","name":"k1","key_prefix":"p1","hash_algorithm":"argon2id","scopes":["events:write"],"last_used_at":null,"expires_at":null,"revoked_at":null,"created_at":"2026-12-03T00:00:02Z"}],"next_cursor":"c2"}`))
				return
			}
			if r.URL.Query().Get("cursor") != "c2" {
				t.Fatalf("unexpected cursor %q", r.URL.Query().Get("cursor"))
			}
			_, _ = w.Write([]byte(`{"api_keys":[{"id":"` + key2ID + `","organization_id":"` + orgID + `","name":"k2","key_prefix":"p2","hash_algorithm":"argon2id","scopes":["deliveries:read"],"last_used_at":null,"expires_at":null,"revoked_at":null,"created_at":"2026-12-03T00:00:01Z"}]}`))
		case r.Method == http.MethodGet && r.URL.Path == "/v1/organizations/"+orgID+"/api-keys/"+key1ID:
			_, _ = w.Write([]byte(`{"id":"` + key1ID + `","organization_id":"` + orgID + `","name":"k1","key_prefix":"p1","hash_algorithm":"argon2id","scopes":["events:write"],"last_used_at":null,"expires_at":null,"revoked_at":null,"created_at":"2026-12-03T00:00:02Z"}`))
		case r.Method == http.MethodDelete && r.URL.Path == "/v1/organizations/"+orgID+"/api-keys/"+key1ID:
			_, _ = w.Write([]byte(`{"id":"` + key1ID + `","organization_id":"` + orgID + `","name":"k1","key_prefix":"p1","hash_algorithm":"argon2id","scopes":["events:write"],"last_used_at":null,"expires_at":null,"revoked_at":"2026-12-03T00:01:00Z","created_at":"2026-12-03T00:00:02Z"}`))
		default:
			t.Fatalf("unexpected request: %s %s", r.Method, r.URL.String())
		}
	}))
	defer srv.Close()

	client, err := NewClient(srv.URL, "secret-token")
	if err != nil {
		t.Fatal(err)
	}

	// Client-side validation checks.
	if _, err := client.ListAPIKeys(context.Background(), orgID, &ListAPIKeysOptions{PageSize: -1}); !errors.Is(err, ErrInvalidRequest) {
		t.Fatalf("negative PageSize err = %v", err)
	}
	if _, err := client.ListAPIKeys(context.Background(), orgID, &ListAPIKeysOptions{Status: "bogus"}); !errors.Is(err, ErrInvalidRequest) {
		t.Fatalf("invalid Status err = %v", err)
	}
	if _, err := client.CreateAPIKey(context.Background(), orgID, CreateAPIKeyRequest{Name: " ", Scopes: []string{"events:write"}}); !errors.Is(err, ErrInvalidRequest) {
		t.Fatalf("blank Name err = %v", err)
	}
	if _, err := client.CreateAPIKey(context.Background(), orgID, CreateAPIKeyRequest{Name: "k", Scopes: nil}); !errors.Is(err, ErrInvalidRequest) {
		t.Fatalf("empty Scopes err = %v", err)
	}
	if _, err := client.GetAPIKey(context.Background(), orgID, ".."); !errors.Is(err, ErrInvalidID) {
		t.Fatalf("bad GetAPIKey path id err = %v", err)
	}
	if _, err := client.RevokeAPIKey(context.Background(), orgID, ".."); !errors.Is(err, ErrInvalidID) {
		t.Fatalf("bad RevokeAPIKey path id err = %v", err)
	}

	exp := time.Date(2030, 1, 1, 0, 0, 0, 0, time.UTC)
	created, err := client.CreateAPIKey(context.Background(), orgID, CreateAPIKeyRequest{
		Name:      "ci",
		Scopes:    []string{"events:write"},
		ExpiresAt: &exp,
	})
	if err != nil || created.RawAPIKey != "raw-once-secret" || created.Location == "" {
		t.Fatalf("CreateAPIKey = %+v err=%v", created, err)
	}

	var got []APIKey
	for item, err := range client.IterAPIKeys(context.Background(), orgID, &ListAPIKeysOptions{Status: APIKeyStatusActive, PageSize: 1}) {
		if err != nil {
			t.Fatalf("IterAPIKeys err = %v", err)
		}
		got = append(got, item)
	}
	if len(got) != 2 || got[0].ID != key1ID || got[1].ID != key2ID {
		t.Fatalf("IterAPIKeys = %+v", got)
	}

	one, err := client.GetAPIKey(context.Background(), orgID, key1ID)
	if err != nil || one.ID != key1ID {
		t.Fatalf("GetAPIKey = %+v err=%v", one, err)
	}

	revoked, err := client.RevokeAPIKey(context.Background(), orgID, key1ID)
	if err != nil || revoked.RevokedAt == nil {
		t.Fatalf("RevokeAPIKey = %+v err=%v", revoked, err)
	}
}
