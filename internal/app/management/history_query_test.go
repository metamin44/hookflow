package management

import (
	"context"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	eventapp "github.com/metamin44/hookflow/internal/app/event"
	"github.com/metamin44/hookflow/internal/modules/apikey"
	"github.com/metamin44/hookflow/internal/modules/history"
)

func TestDecodeEventListQuery(t *testing.T) {
	query, appErr := decodeEventListQuery(url.Values{})
	if appErr != nil {
		t.Fatalf("default query = %v", appErr)
	}
	if query.PageSize != 50 || query.Type != "" || query.Cursor != "" {
		t.Fatalf("defaults = %+v", query)
	}

	valid := url.Values{
		"type":          {"order.created"},
		"endpoint_id":   {"0190f5b0-0000-7000-8000-000000000001"},
		"received_from": {"2026-01-01T00:00:00Z"},
		"received_to":   {"2026-01-02T00:00:00.123Z"},
		"page_size":     {"100"},
	}
	query, appErr = decodeEventListQuery(valid)
	if appErr != nil {
		t.Fatalf("valid query = %v", appErr)
	}
	if query.Type != "order.created" || query.PageSize != 100 ||
		query.ReceivedFrom == nil || query.ReceivedTo == nil {
		t.Fatalf("valid query = %+v", query)
	}

	cases := []struct {
		name  string
		key   string
		value string
		code  string
		field string
	}{
		{"unknown filter", "payload", "x", "unknown_filter", "payload"},
		{"invalid type", "type", "Order.Created", "invalid_event_type", "type"},
		{"invalid endpoint", "endpoint_id", "not-a-uuid", "invalid_endpoint_id", "endpoint_id"},
		{"uppercase endpoint", "endpoint_id", "0190F5B0-0000-7000-8000-000000000001", "invalid_endpoint_id", "endpoint_id"},
		{"invalid time", "received_from", "yesterday", "invalid_time_window", "received_from"},
		{"empty time", "received_to", "", "invalid_time_window", "received_to"},
		{"reversed window", "received_from", "2026-01-02T00:00:00Z", "invalid_time_window", "received_to"},
		{"zero page", "page_size", "0", "invalid_page_size", "page_size"},
		{"oversized page", "page_size", "101", "invalid_page_size", "page_size"},
		{"non numeric page", "page_size", "many", "invalid_page_size", "page_size"},
		{"empty cursor", "cursor", "", "invalid_cursor", "cursor"},
	}
	for _, testCase := range cases {
		t.Run(testCase.name, func(t *testing.T) {
			values := url.Values{testCase.key: {testCase.value}}
			if testCase.name == "reversed window" {
				values.Set("received_to", "2026-01-01T00:00:00Z")
			}
			_, appErr := decodeEventListQuery(values)
			if appErr == nil {
				t.Fatal("invalid query was accepted")
			}
			if appErr.Code != testCase.code || appErr.Field != testCase.field {
				t.Fatalf("rejection = %s/%s, want %s/%s", appErr.Code, appErr.Field, testCase.code, testCase.field)
			}
		})
	}

	if _, appErr := decodeEventListQuery(url.Values{"type": {"a", "b"}}); appErr == nil ||
		appErr.Code != "invalid_filter" {
		t.Fatalf("duplicate filter = %v", appErr)
	}
	if _, appErr := decodeEventListQuery(url.Values{"cursor": {string(make([]byte, 2049))}}); appErr == nil ||
		appErr.Code != "invalid_cursor" {
		t.Fatalf("oversized cursor = %v", appErr)
	}
}

func TestDecodeDeliveryListQuery(t *testing.T) {
	query, appErr := decodeDeliveryListQuery(url.Values{})
	if appErr != nil {
		t.Fatalf("default query = %v", appErr)
	}
	if query.PageSize != 50 {
		t.Fatalf("default page size = %d", query.PageSize)
	}
	query, appErr = decodeDeliveryListQuery(url.Values{
		"event_id":     {"0190f5b0-0000-7000-8000-000000000009"},
		"state":        {"retrying"},
		"created_from": {"2026-01-01T00:00:00Z"},
		"created_to":   {"2026-01-03T00:00:00Z"},
		"endpoint_id":  {"0190f5b0-0000-7000-8000-000000000001"},
		"page_size":    {"2"},
	})
	if appErr != nil || query.EventID != "0190f5b0-0000-7000-8000-000000000009" ||
		query.State != "retrying" || query.PageSize != 2 {
		t.Fatalf("query = %+v, err = %v", query, appErr)
	}
	for _, tc := range []struct {
		name string
		vals url.Values
		code string
	}{
		{"invalid event_id", url.Values{"event_id": {"not-a-uuid"}}, "invalid_event_id"},
		{"uppercase event_id", url.Values{"event_id": {"0190F5B0-0000-7000-8000-000000000009"}}, "invalid_event_id"},
		{"empty event_id", url.Values{"event_id": {""}}, "invalid_event_id"},
		{"duplicate event_id", url.Values{"event_id": {"0190f5b0-0000-7000-8000-000000000001", "0190f5b0-0000-7000-8000-000000000002"}}, "invalid_filter"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			if _, appErr := decodeDeliveryListQuery(tc.vals); appErr == nil || appErr.Code != tc.code {
				t.Fatalf("%s = %v, want code %s", tc.name, appErr, tc.code)
			}
		})
	}
	if _, appErr := decodeDeliveryListQuery(url.Values{"state": {"leased"}}); appErr == nil ||
		appErr.Code != "invalid_state" {
		t.Fatalf("leased state accepted: %v", appErr)
	}
	if _, appErr := decodeDeliveryListQuery(url.Values{"received_from": {"2026-01-01T00:00:00Z"}}); appErr == nil ||
		appErr.Code != "unknown_filter" {
		t.Fatalf("event-only filter accepted: %v", appErr)
	}
}

func TestDecodeAttemptListQuery(t *testing.T) {
	cursor, pageSize, appErr := decodeAttemptListQuery(url.Values{})
	if appErr != nil || cursor != "" || pageSize != 50 {
		t.Fatalf("defaults = %q/%d/%v", cursor, pageSize, appErr)
	}
	if _, _, appErr := decodeAttemptListQuery(url.Values{"state": {"failed"}}); appErr == nil ||
		appErr.Code != "unknown_filter" {
		t.Fatalf("attempt filter accepted: %v", appErr)
	}
}

func TestPageSizeOf(t *testing.T) {
	if size, appErr := pageSizeOf(0); appErr != nil || size != 50 {
		t.Fatalf("pageSizeOf(0) = %d/%v", size, appErr)
	}
	if size, appErr := pageSizeOf(100); appErr != nil || size != 100 {
		t.Fatalf("pageSizeOf(100) = %d/%v", size, appErr)
	}
	for _, value := range []int{-1, 101} {
		if _, appErr := pageSizeOf(value); appErr == nil || appErr.Code != "invalid_page_size" {
			t.Fatalf("pageSizeOf(%d) = %v", value, appErr)
		}
	}
}

func TestCanonicalUUID(t *testing.T) {
	if !canonicalUUID("0190f5b0-0000-7000-8000-00000000000a") {
		t.Fatal("canonical UUID rejected")
	}
	for _, value := range []string{
		"",
		"0190F5B0-0000-7000-8000-00000000000A",
		"0190f5b0-0000-7000-8000-00000000000",
		"{0190f5b0-0000-7000-8000-00000000000a}",
	} {
		if canonicalUUID(value) {
			t.Fatalf("non-canonical UUID %q accepted", value)
		}
	}
}

func TestValidateQueryKeysDeterministicOrdering(t *testing.T) {
	values := url.Values{
		"zeta":  {"1"},
		"alpha": {"2"},
	}
	for range 32 {
		appErr := validateQueryKeys(values, eventFilterKeys)
		if appErr == nil || appErr.Code != "unknown_filter" || appErr.Field != "alpha" {
			t.Fatalf("validateQueryKeys = %v, want deterministic field alpha", appErr)
		}
	}
}

func TestDecodeManagementListQuery(t *testing.T) {
	cursor, pageSize, appErr := decodeManagementListQuery(url.Values{})
	if appErr != nil || cursor != "" || pageSize != 100 {
		t.Fatalf("defaults = %q/%d/%v, want /100/nil", cursor, pageSize, appErr)
	}
	cursor, pageSize, appErr = decodeManagementListQuery(url.Values{"page_size": {"25"}, "cursor": {"abc"}})
	if appErr != nil || cursor != "abc" || pageSize != 25 {
		t.Fatalf("valid = %q/%d/%v", cursor, pageSize, appErr)
	}
	cursor, pageSize, appErr = decodeManagementListQuery(url.Values{"page_size": {"100"}})
	if appErr != nil || cursor != "" || pageSize != 100 {
		t.Fatalf("max = %q/%d/%v", cursor, pageSize, appErr)
	}
	for _, tc := range []struct {
		name  string
		vals  url.Values
		code  string
		field string
	}{
		{"zero page_size", url.Values{"page_size": {"0"}}, "invalid_page_size", "page_size"},
		{"negative page_size", url.Values{"page_size": {"-1"}}, "invalid_page_size", "page_size"},
		{"oversized page_size", url.Values{"page_size": {"101"}}, "invalid_page_size", "page_size"},
		{"non-numeric page_size", url.Values{"page_size": {"abc"}}, "invalid_page_size", "page_size"},
		{"duplicate page_size", url.Values{"page_size": {"10", "20"}}, "invalid_filter", "page_size"},
		{"duplicate cursor", url.Values{"cursor": {"a", "b"}}, "invalid_filter", "cursor"},
		{"unknown filter", url.Values{"status": {"active"}}, "unknown_filter", "status"},
		{"empty cursor", url.Values{"cursor": {""}}, "invalid_cursor", "cursor"},
		{"oversized cursor", url.Values{"cursor": {strings.Repeat("a", maxCursorBytes+1)}}, "invalid_cursor", "cursor"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			if _, _, err := decodeManagementListQuery(tc.vals); err == nil || err.Code != tc.code || err.Field != tc.field {
				t.Fatalf("%s = %v, want %s/%s", tc.name, err, tc.code, tc.field)
			}
		})
	}
}

func TestManagementPageSizeOfAndDecodeStringPosition(t *testing.T) {
	if size, appErr := managementPageSizeOf(0); appErr != nil || size != 100 {
		t.Fatalf("managementPageSizeOf(0) = %d/%v, want 100", size, appErr)
	}
	if size, appErr := managementPageSizeOf(100); appErr != nil || size != 100 {
		t.Fatalf("managementPageSizeOf(100) = %d/%v, want 100", size, appErr)
	}
	for _, bad := range []int{-1, 101} {
		if _, appErr := managementPageSizeOf(bad); appErr == nil || appErr.Code != "invalid_page_size" {
			t.Fatalf("managementPageSizeOf(%d) = %v, want invalid_page_size", bad, appErr)
		}
	}

	const (
		orgID      = "0190f5b0-0000-7000-8000-000000000001"
		endpointID = "0190f5b0-0000-7000-8000-000000000002"
		itemID     = "0190f5b0-0000-7000-8000-000000000003"
	)
	codec, err := history.NewCodec(history.KeyFromToken("test-token"))
	if err != nil {
		t.Fatalf("NewCodec: %v", err)
	}
	goodCursor, err := codec.Encode(history.Cursor{
		Kind:           history.CursorEndpointSubscriptions,
		OrganizationID: orgID,
		ResourceID:     endpointID,
		Value:          "order.created",
		ID:             itemID,
	})
	if err != nil {
		t.Fatalf("Encode: %v", err)
	}
	val, id, appErr := decodeStringPosition(codec, goodCursor, history.CursorEndpointSubscriptions, orgID, endpointID)
	if appErr != nil || val != "order.created" || id != itemID {
		t.Fatalf("decodeStringPosition valid = %q/%q/%v", val, id, appErr)
	}
	if _, _, appErr := decodeStringPosition(codec, goodCursor, history.CursorEndpoints, orgID, ""); appErr == nil || appErr.Code != "invalid_cursor" {
		t.Fatalf("wrong kind cursor accepted: %v", appErr)
	}
	if _, _, appErr := decodeStringPosition(codec, goodCursor, history.CursorEndpointSubscriptions, "0190f5b0-0000-7000-8000-000000000099", endpointID); appErr == nil || appErr.Code != "invalid_cursor" {
		t.Fatalf("wrong org cursor accepted: %v", appErr)
	}
	if _, _, appErr := decodeStringPosition(codec, goodCursor, history.CursorEndpointSubscriptions, orgID, "0190f5b0-0000-7000-8000-000000000088"); appErr == nil || appErr.Code != "invalid_cursor" {
		t.Fatalf("wrong endpoint cursor accepted: %v", appErr)
	}

	emptyValueCursor, _ := codec.Encode(history.Cursor{
		Kind:           history.CursorEndpoints,
		OrganizationID: orgID,
		ID:             itemID,
	})
	if _, _, appErr := decodeStringPosition(codec, emptyValueCursor, history.CursorEndpoints, orgID, ""); appErr == nil || appErr.Code != "invalid_cursor" {
		t.Fatalf("empty string keyset cursor accepted: %v", appErr)
	}
	timeCursor, _ := codec.Encode(history.Cursor{
		Kind:           history.CursorOrganizationSubscriptions,
		OrganizationID: orgID,
		Time:           time.Now().UTC(),
		ID:             itemID,
	})
	if _, _, appErr := decodeStringPosition(codec, timeCursor, history.CursorOrganizationSubscriptions, orgID, ""); appErr == nil || appErr.Code != "invalid_cursor" {
		t.Fatalf("time cursor accepted by string position decoder: %v", appErr)
	}
}

type noopEvents struct{}

func (noopEvents) AcceptEvent(context.Context, eventapp.AcceptInput) (eventapp.Result, error) {
	return eventapp.Result{}, pgx.ErrNoRows
}

func TestManagementListHTTPValidationAndHeaders(t *testing.T) {
	const (
		orgID      = "019a0000-0000-7000-8000-000000000101"
		endpointID = "019a0000-0000-7000-8000-000000000102"
	)
	token, rec := makeAuthRecord(t, "019a0000-0000-7000-8000-000000000111", orgID, "reader",
		[]string{apikey.ScopeEndpointsRead, apikey.ScopeBillingRead, apikey.ScopeDeliveriesRead})
	auth, err := NewAuthenticator(newSecKeyStore(rec), apikey.NewVerifier())
	if err != nil {
		t.Fatalf("NewAuthenticator: %v", err)
	}
	auth.SetLastUsedThrottle(0, 0)
	svc, err := NewService(stubDatabase{}, stubProvider{}, 10, discardLogger(), strings.NewReader("rand"))
	if err != nil {
		t.Fatalf("NewService: %v", err)
	}
	handler, err := NewHandler(svc, auth, noopEvents{}, discardLogger())
	if err != nil {
		t.Fatalf("NewHandler: %v", err)
	}

	paths := []string{
		"/v1/organizations/" + orgID + "/endpoints?page_size=101",
		"/v1/organizations/" + orgID + "/endpoints?unknown=1",
		"/v1/organizations/" + orgID + "/endpoints/" + endpointID + "/subscriptions?page_size=0",
		"/v1/organizations/" + orgID + "/subscriptions?page_size=abc",
		"/v1/deliveries?event_id=NOT-LOWERCASE",
	}
	for _, p := range paths {
		req := httptest.NewRequest(http.MethodGet, p, nil)
		req.RemoteAddr = "198.51.100.5:9000"
		req.Header.Set("Authorization", "Bearer "+token)
		req.Header.Set(RequestIDHeader, "req-list-val-1")
		resp := httptest.NewRecorder()
		handler.ServeHTTP(resp, req)
		if resp.Code != http.StatusBadRequest {
			t.Fatalf("GET %s = %d, want 400 (body=%s)", p, resp.Code, resp.Body.String())
		}
		if resp.Header().Get("X-Content-Type-Options") != "nosniff" {
			t.Fatalf("GET %s missing nosniff", p)
		}
		if resp.Header().Get("Cache-Control") != "no-store" {
			t.Fatalf("GET %s missing no-store", p)
		}
		if resp.Header().Get(RequestIDHeader) != "req-list-val-1" {
			t.Fatalf("GET %s request id = %q", p, resp.Header().Get(RequestIDHeader))
		}
	}
}
