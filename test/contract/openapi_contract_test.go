package contract_test

import (
	"bytes"
	"context"
	"crypto/hmac"
	"crypto/rand"
	"crypto/sha256"
	"encoding/base64"
	"encoding/json"
	"errors"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"reflect"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
	"go.yaml.in/yaml/v3"

	eventapp "github.com/metamin44/hookflow/internal/app/event"
	"github.com/metamin44/hookflow/internal/app/management"
	"github.com/metamin44/hookflow/internal/modules/apikey"
	"github.com/metamin44/hookflow/internal/modules/audit"
	"github.com/metamin44/hookflow/internal/modules/endpoint"
	"github.com/metamin44/hookflow/internal/modules/history"
	"github.com/metamin44/hookflow/internal/modules/orgsubscription"
	"github.com/metamin44/hookflow/internal/modules/subscription"
	platformhttp "github.com/metamin44/hookflow/internal/platform/http"
	"github.com/metamin44/hookflow/internal/platform/kek"
	"github.com/metamin44/hookflow/internal/platform/signing"
	hookflow "github.com/metamin44/hookflow/sdk/go"
	"github.com/metamin44/hookflow/sdk/go/webhook"
)

const sampleUUID = "019372a0-4c6a-7000-8000-000000000001"

type stubDB struct{}

func (stubDB) BeginTx(context.Context, pgx.TxOptions) (pgx.Tx, error) {
	return nil, errors.New("stub db")
}

func (stubDB) QueryRow(context.Context, string, ...any) pgx.Row {
	return stubRow{}
}

func (stubDB) Query(context.Context, string, ...any) (pgx.Rows, error) {
	return nil, errors.New("stub db")
}

func (stubDB) Exec(context.Context, string, ...any) (pgconn.CommandTag, error) {
	return pgconn.CommandTag{}, errors.New("stub db")
}

type stubRow struct{}

func (stubRow) Scan(...any) error { return pgx.ErrNoRows }

type stubProvider struct{}

func (stubProvider) Wrap(context.Context, []byte, kek.Context) (kek.Wrapped, error) {
	return kek.Wrapped{}, errors.New("stub provider")
}

func (stubProvider) Unwrap(context.Context, kek.Wrapped, kek.Context) ([]byte, error) {
	return nil, errors.New("stub provider")
}

func (stubProvider) CurrentKID() string { return "stub-kid" }

type stubEvents struct{}

func (stubEvents) AcceptEvent(context.Context, eventapp.AcceptInput) (eventapp.Result, error) {
	return eventapp.Result{}, errors.New("stub events")
}

type stubPinger struct{ err error }

func (p stubPinger) Ping(context.Context) error { return p.err }

func buildLiveRouter(t *testing.T, pingErr error) *http.ServeMux {
	t.Helper()
	logger := slog.New(slog.NewTextHandler(io.Discard, nil))
	service, err := management.NewService(stubDB{}, stubProvider{}, 100, logger, rand.Reader)
	if err != nil {
		t.Fatalf("management.NewService: %v", err)
	}
	auth, err := management.NewAuthenticator(stubDB{}, apikey.NewVerifier())
	if err != nil {
		t.Fatalf("management.NewAuthenticator: %v", err)
	}
	mgmt, err := management.NewHandler(service, auth, stubEvents{}, logger)
	if err != nil {
		t.Fatalf("management.NewHandler: %v", err)
	}
	sa, err := management.NewSessionAuthenticator(stubDB{}, management.SessionConfig{}, nil)
	if err != nil {
		t.Fatalf("management.NewSessionAuthenticator: %v", err)
	}
	mgmt.SetSessionAuthenticator(sa)
	mux := http.NewServeMux()
	mux.Handle("/", platformhttp.NewHandler(stubPinger{err: pingErr}, logger))
	mgmt.Register(mux)
	return mux
}

type openAPIDoc struct {
	OpenAPI    string                    `yaml:"openapi"`
	Info       map[string]any            `yaml:"info"`
	Paths      map[string]map[string]any `yaml:"paths"`
	Webhooks   map[string]map[string]any `yaml:"webhooks"`
	Components map[string]map[string]any `yaml:"components"`
}

func loadOpenAPI(t *testing.T) (openAPIDoc, map[string]any) {
	t.Helper()
	path := filepath.Join("..", "..", "api", "openapi.yaml")
	raw, err := os.ReadFile(path)
	if err != nil {
		t.Fatalf("read %s: %v", path, err)
	}
	var doc openAPIDoc
	if err := yaml.Unmarshal(raw, &doc); err != nil {
		t.Fatalf("parse OpenAPI YAML: %v", err)
	}
	var generic map[string]any
	if err := yaml.Unmarshal(raw, &generic); err != nil {
		t.Fatalf("parse OpenAPI generic YAML: %v", err)
	}
	return doc, generic
}

func TestOpenAPIStructureRefsAndLiveRouterParity(t *testing.T) {
	doc, generic := loadOpenAPI(t)

	if doc.OpenAPI != "3.1.0" {
		t.Fatalf("openapi = %q, want 3.1.0", doc.OpenAPI)
	}
	if doc.Info["title"] != "HookFlow API" {
		t.Fatalf("unexpected info.title = %v", doc.Info["title"])
	}

	// Verify BearerAuth and CookieAuth security schemes exist.
	secSchemes, ok := doc.Components["securitySchemes"]
	if !ok {
		t.Fatal("missing components.securitySchemes")
	}
	bearer, ok := secSchemes["BearerAuth"].(map[string]any)
	if !ok || bearer["type"] != "http" || bearer["scheme"] != "bearer" {
		t.Fatalf("invalid BearerAuth security scheme: %#v", secSchemes["BearerAuth"])
	}
	cookieSec, ok := secSchemes["CookieAuth"].(map[string]any)
	if !ok || cookieSec["type"] != "apiKey" || cookieSec["in"] != "cookie" || cookieSec["name"] != "__Host-hookflow_session" {
		t.Fatalf("invalid CookieAuth security scheme: %#v", secSchemes["CookieAuth"])
	}

	// Verify every $ref in the entire OpenAPI document resolves cleanly.
	assertAllRefsResolve(t, generic, generic)

	// Verify exact path and HTTP operation counts against live router.
	router := buildLiveRouter(t, nil)
	httpMethods := []string{"get", "post", "put", "patch", "delete"}
	totalOps := 0

	expectedPaths := map[string]bool{
		"/health/live":                               true,
		"/health/ready":                              true,
		"/v1/auth/login":                             true,
		"/v1/auth/logout":                            true,
		"/v1/auth/logout-all":                        true,
		"/v1/auth/me":                                true,
		"/v1/auth/sessions/current/organization":     true,
		"/v1/auth/sessions":                          true,
		"/v1/auth/sessions/{session_id}":             true,
		"/v1/auth/password":                          true,
		"/v1/events":                                 true,
		"/v1/events/{event_id}":                      true,
		"/v1/organizations/{organization_id}/events": true,
		"/v1/organizations/{organization_id}/events/{event_id}": true,
		"/v1/deliveries":                                                                              true,
		"/v1/deliveries/{delivery_id}":                                                                true,
		"/v1/deliveries/{delivery_id}/attempts":                                                       true,
		"/v1/deliveries/{delivery_id}/retry":                                                          true,
		"/v1/deliveries/retry":                                                                        true,
		"/v1/organizations/{organization_id}/deliveries":                                              true,
		"/v1/organizations/{organization_id}/deliveries/{delivery_id}":                                true,
		"/v1/organizations/{organization_id}/deliveries/{delivery_id}/attempts":                       true,
		"/v1/organizations/{organization_id}/deliveries/{delivery_id}/retry":                          true,
		"/v1/organizations/{organization_id}/deliveries/retry":                                        true,
		"/v1/invitations/accept":                                                                      true,
		"/v1/organizations/{organization_id}/endpoints":                                               true,
		"/v1/organizations/{organization_id}/endpoints/{endpoint_id}":                                 true,
		"/v1/organizations/{organization_id}/endpoints/{endpoint_id}/test":                            true,
		"/v1/organizations/{organization_id}/endpoints/{endpoint_id}/secret/rotate":                   true,
		"/v1/organizations/{organization_id}/endpoints/{endpoint_id}/subscriptions":                   true,
		"/v1/organizations/{organization_id}/endpoints/{endpoint_id}/subscriptions/{subscription_id}": true,
		"/v1/organizations/{organization_id}/api-keys":                                                true,
		"/v1/organizations/{organization_id}/api-keys/{api_key_id}":                                   true,
		"/v1/organizations/{organization_id}/subscription":                                            true,
		"/v1/organizations/{organization_id}/subscriptions":                                           true,
		"/v1/organizations/{organization_id}/operations/overview":                                     true,
		"/v1/organizations/{organization_id}/operations/endpoints":                                    true,
		"/v1/organizations/{organization_id}/audit-logs":                                              true,
		"/v1/organizations/{organization_id}/members":                                                 true,
		"/v1/organizations/{organization_id}/members/{member_id}":                                     true,
		"/v1/organizations/{organization_id}/invitations":                                             true,
	}

	if len(doc.Paths) != len(expectedPaths) {
		t.Fatalf("OpenAPI path count = %d, want %d", len(doc.Paths), len(expectedPaths))
	}
	for p := range expectedPaths {
		if _, exists := doc.Paths[p]; !exists {
			t.Fatalf("OpenAPI missing path %s", p)
		}
	}

	for pathTemplate, pathItem := range doc.Paths {
		if !expectedPaths[pathTemplate] {
			t.Fatalf("OpenAPI contains phantom path %s", pathTemplate)
		}
		var specMethods []string
		for _, m := range httpMethods {
			rawOp, present := pathItem[m]
			if !present {
				continue
			}
			totalOps++
			upper := strings.ToUpper(m)
			specMethods = append(specMethods, upper)

			opMap, ok := rawOp.(map[string]any)
			if !ok {
				t.Fatalf("%s %s operation is not a mapping", upper, pathTemplate)
			}
			verifyOperationMetadata(t, upper, pathTemplate, opMap)

			// Probe live router for every declared /v1/ operation without credentials.
			concretePath := concretizePath(pathTemplate)
			if strings.HasPrefix(pathTemplate, "/v1/") {
				req := httptest.NewRequest(upper, concretePath, nil)
				rec := httptest.NewRecorder()
				router.ServeHTTP(rec, req)
				switch {
				case pathTemplate == "/v1/auth/login":
					if rec.Code != http.StatusBadRequest {
						t.Fatalf("live router %s %s returned %d on empty login body, want 400", upper, concretePath, rec.Code)
					}
				case hasSecurityScheme(opMap, "BearerAuth"):
					if rec.Code != http.StatusUnauthorized {
						t.Fatalf("live router %s %s returned %d without auth, want 401 (body=%s)",
							upper, concretePath, rec.Code, rec.Body.String())
					}
					if rec.Header().Get("WWW-Authenticate") != "Bearer" {
						t.Fatalf("live router %s %s missing WWW-Authenticate: Bearer", upper, concretePath)
					}
				default:
					if rec.Code != http.StatusUnauthorized {
						t.Fatalf("live router %s %s returned %d without session cookie, want 401 (body=%s)",
							upper, concretePath, rec.Code, rec.Body.String())
					}
					if wwwAuth := rec.Header().Get("WWW-Authenticate"); wwwAuth != "" {
						t.Fatalf("live router session-only %s %s emitted unexpected WWW-Authenticate=%q", upper, concretePath, wwwAuth)
					}
				}
				if !strings.HasPrefix(rec.Header().Get("Content-Type"), "application/problem+json") {
					t.Fatalf("live router %s %s content-type = %q, want application/problem+json",
						upper, concretePath, rec.Header().Get("Content-Type"))
				}
			}
		}

		// Send an unsupported HTTP method (OPTIONS) to the live router and assert
		// that the server's Allow header equals the EXACT set of methods in OpenAPI.
		concretePath := concretizePath(pathTemplate)
		req := httptest.NewRequest(http.MethodOptions, concretePath, nil)
		rec := httptest.NewRecorder()
		router.ServeHTTP(rec, req)
		if rec.Code != http.StatusMethodNotAllowed {
			t.Fatalf("live router OPTIONS %s returned %d, want 405", concretePath, rec.Code)
		}
		serverAllow := parseAllowHeader(rec.Header().Get("Allow"))
		slices.Sort(specMethods)
		slices.Sort(serverAllow)
		if !slices.Equal(specMethods, serverAllow) {
			t.Fatalf("path %s methods mismatch: OpenAPI=%v, server Allow=%v",
				pathTemplate, specMethods, serverAllow)
		}
	}

	if totalOps != 51 {
		t.Fatalf("total OpenAPI HTTP operations = %d, want 51", totalOps)
	}

	// Verify outbound webhook documentation headers match server constants.
	verifyOutboundWebhookSpec(t, doc)

	// Verify Phase 16A pagination, filtering, and total endpoint cap parity.
	verifyPhase16APaginationAndCapSpec(t, doc)

	// Verify Phase 16B audit log read API specification parity.
	verifyPhase16BAuditLogSpec(t, doc)

	// Verify Phase 16D product APIs specification parity.
	verifyPhase16DProductAPIsSpec(t, doc)

	// Verify Phase 16E human identity, RBAC, and API-key attribution parity.
	verifyPhase16EHumanIdentitySpec(t, doc)

	// Verify Go domain struct JSON tags match OpenAPI schema properties (zero drift).
	verifySchemaFieldParity(t, doc.Components["schemas"])
}

func verifyPhase16EHumanIdentitySpec(t *testing.T, doc openAPIDoc) {
	t.Helper()
	ingestOp := doc.Paths["/v1/events"]["post"].(map[string]any)
	if !hasSecurityScheme(ingestOp, "BearerAuth") || hasSecurityScheme(ingestOp, "CookieAuth") {
		t.Fatalf("POST /v1/events security = %v, must be BearerAuth only", ingestOp["security"])
	}
	for _, legacyEvent := range []struct {
		path   string
		method string
	}{
		{"/v1/events", "get"},
		{"/v1/events/{event_id}", "get"},
	} {
		op := doc.Paths[legacyEvent.path][legacyEvent.method].(map[string]any)
		if !hasSecurityScheme(op, "BearerAuth") || hasSecurityScheme(op, "CookieAuth") {
			t.Fatalf("%s %s security = %v, must be BearerAuth only", strings.ToUpper(legacyEvent.method), legacyEvent.path, op["security"])
		}
	}
	for _, orgEvent := range []struct {
		path   string
		method string
	}{
		{"/v1/organizations/{organization_id}/events", "get"},
		{"/v1/organizations/{organization_id}/events/{event_id}", "get"},
	} {
		op := doc.Paths[orgEvent.path][orgEvent.method].(map[string]any)
		if !hasSecurityScheme(op, "BearerAuth") || !hasSecurityScheme(op, "CookieAuth") {
			t.Fatalf("%s %s security = %v, must allow BearerAuth and CookieAuth", strings.ToUpper(orgEvent.method), orgEvent.path, op["security"])
		}
	}
	for _, legacyDelivery := range []struct {
		path   string
		method string
	}{
		{"/v1/deliveries", "get"},
		{"/v1/deliveries/{delivery_id}", "get"},
		{"/v1/deliveries/{delivery_id}/attempts", "get"},
		{"/v1/deliveries/{delivery_id}/retry", "post"},
		{"/v1/deliveries/retry", "post"},
	} {
		op := doc.Paths[legacyDelivery.path][legacyDelivery.method].(map[string]any)
		if !hasSecurityScheme(op, "BearerAuth") || hasSecurityScheme(op, "CookieAuth") {
			t.Fatalf("%s %s security = %v, must be BearerAuth only", strings.ToUpper(legacyDelivery.method), legacyDelivery.path, op["security"])
		}
	}
	for _, orgDelivery := range []struct {
		path   string
		method string
	}{
		{"/v1/organizations/{organization_id}/deliveries", "get"},
		{"/v1/organizations/{organization_id}/deliveries/{delivery_id}", "get"},
		{"/v1/organizations/{organization_id}/deliveries/{delivery_id}/attempts", "get"},
		{"/v1/organizations/{organization_id}/deliveries/{delivery_id}/retry", "post"},
		{"/v1/organizations/{organization_id}/deliveries/retry", "post"},
	} {
		op := doc.Paths[orgDelivery.path][orgDelivery.method].(map[string]any)
		if !hasSecurityScheme(op, "BearerAuth") || !hasSecurityScheme(op, "CookieAuth") {
			t.Fatalf("%s %s security = %v, must allow BearerAuth and CookieAuth", strings.ToUpper(orgDelivery.method), orgDelivery.path, op["security"])
		}
	}
	for _, humanOnly := range []string{
		"/v1/auth/me",
		"/v1/organizations/{organization_id}/members",
		"/v1/organizations/{organization_id}/invitations",
		"/v1/invitations/accept",
	} {
		for _, op := range doc.Paths[humanOnly] {
			opMap, ok := op.(map[string]any)
			if !ok {
				continue
			}
			if !hasSecurityScheme(opMap, "CookieAuth") || hasSecurityScheme(opMap, "BearerAuth") {
				t.Fatalf("%s security = %v, must be CookieAuth only", humanOnly, opMap["security"])
			}
		}
	}

	// Verify F-10 parity across all CookieAuth-only (session-only) operations:
	// - No API-key Unauthorized (WWW-Authenticate: Bearer) or ForbiddenScope reuse.
	// - Resolved 401 declares no WWW-Authenticate header.
	// - Rate-limited session routes document 429 TooManyRequests.
	sessionOnlyCount := 0
	for pathTemplate, pathItem := range doc.Paths {
		for _, method := range []string{"get", "post", "put", "patch", "delete"} {
			rawOp, ok := pathItem[method]
			if !ok {
				continue
			}
			opMap, ok := rawOp.(map[string]any)
			if !ok || !hasSecurityScheme(opMap, "CookieAuth") || hasSecurityScheme(opMap, "BearerAuth") {
				continue
			}
			sessionOnlyCount++
			responses := opMap["responses"].(map[string]any)
			r401, ok := responses["401"].(map[string]any)
			if !ok {
				t.Fatalf("session-only %s %s missing 401 response", strings.ToUpper(method), pathTemplate)
			}
			if ref, _ := r401["$ref"].(string); ref == "#/components/responses/Unauthorized" {
				t.Fatalf("session-only %s %s must not reuse Bearer Unauthorized response", strings.ToUpper(method), pathTemplate)
			} else if ref != "" {
				respName := strings.TrimPrefix(ref, "#/components/responses/")
				resolved := doc.Components["responses"][respName].(map[string]any)
				if headers, _ := resolved["headers"].(map[string]any); headers["WWW-Authenticate"] != nil {
					t.Fatalf("session-only %s %s 401 response must not declare WWW-Authenticate", strings.ToUpper(method), pathTemplate)
				}
			}
			if r403, ok := responses["403"].(map[string]any); ok {
				if ref, _ := r403["$ref"].(string); ref == "#/components/responses/ForbiddenScope" {
					t.Fatalf("session-only %s %s must not reuse API-key ForbiddenScope response", strings.ToUpper(method), pathTemplate)
				}
			} else {
				t.Fatalf("session-only %s %s missing 403 response", strings.ToUpper(method), pathTemplate)
			}
			if _, has429 := responses["429"]; !has429 {
				t.Fatalf("session-only %s %s missing 429 TooManyRequests response", strings.ToUpper(method), pathTemplate)
			}
		}
	}
	if sessionOnlyCount != 12 {
		t.Fatalf("session-only OpenAPI operation count = %d, want 12", sessionOnlyCount)
	}

	// POST /v1/organizations/{organization_id}/invitations must not advertise a dangling Location header.
	createInvOp := doc.Paths["/v1/organizations/{organization_id}/invitations"]["post"].(map[string]any)
	resp201 := createInvOp["responses"].(map[string]any)["201"].(map[string]any)
	if headers, _ := resp201["headers"].(map[string]any); headers["Location"] != nil {
		t.Fatalf("createOrganizationInvitation 201 response must not declare dangling Location header: %+v", headers)
	}

	apiKeySchema := doc.Components["schemas"]["APIKey"].(map[string]any)
	props := apiKeySchema["properties"].(map[string]any)
	if props["created_by_user_id"] == nil || props["revoked_by_user_id"] == nil {
		t.Fatal("APIKey schema missing human attribution fields")
	}
	targetEnum := doc.Components["schemas"]["AuditTargetType"].(map[string]any)["enum"].([]any)
	for _, want := range []string{"user", "organization_member", "session", "invitation"} {
		if !slices.Contains(targetEnum, any(want)) {
			t.Fatalf("AuditTargetType enum missing %q", want)
		}
	}
}

func hasSecurityScheme(op map[string]any, scheme string) bool {
	sec, _ := op["security"].([]any)
	for _, item := range sec {
		if m, ok := item.(map[string]any); ok {
			if _, exists := m[scheme]; exists {
				return true
			}
		}
	}
	return false
}

func verifyPhase16DProductAPIsSpec(t *testing.T, doc openAPIDoc) {
	t.Helper()
	testOp := doc.Paths["/v1/organizations/{organization_id}/endpoints/{endpoint_id}/test"]["post"].(map[string]any)
	if !slices.Equal(testOp["x-required-scopes"].([]any), []any{apikey.ScopeEndpointsWrite}) {
		t.Fatalf("testEndpoint scopes = %v, want [%s]", testOp["x-required-scopes"], apikey.ScopeEndpointsWrite)
	}
	if _, has429 := testOp["responses"].(map[string]any)["429"]; !has429 {
		t.Fatal("testEndpoint missing 429 TooManyRequests response")
	}
	bulkOp := doc.Paths["/v1/deliveries/retry"]["post"].(map[string]any)
	if !slices.Equal(bulkOp["x-required-scopes"].([]any), []any{apikey.ScopeDeliveriesRetry}) {
		t.Fatalf("bulkRetryDeliveries scopes = %v, want [%s]", bulkOp["x-required-scopes"], apikey.ScopeDeliveriesRetry)
	}
	apiKeySchema := doc.Components["schemas"]["APIKey"].(map[string]any)
	if props, _ := apiKeySchema["properties"].(map[string]any); props["secret_hash"] != nil || props["api_key"] != nil {
		t.Fatal("APIKey schema must never expose secret_hash or api_key")
	}
}

func verifyPhase16BAuditLogSpec(t *testing.T, doc openAPIDoc) {
	t.Helper()
	const auditPath = "/v1/organizations/{organization_id}/audit-logs"
	pathItem, ok := doc.Paths[auditPath]
	if !ok {
		t.Fatalf("OpenAPI missing %s", auditPath)
	}
	if _, hasSingle := doc.Paths[auditPath+"/{audit_log_id}"]; hasSingle {
		t.Fatal("Phase 16B must not expose a single-record audit log GET endpoint")
	}
	op, ok := pathItem["get"].(map[string]any)
	if !ok {
		t.Fatalf("OpenAPI %s missing GET operation", auditPath)
	}
	if len(pathItem) != 1 {
		t.Fatalf("OpenAPI %s must be GET-only, got methods %v", auditPath, pathItem)
	}
	rawScopes, _ := op["x-required-scopes"].([]any)
	if !slices.Equal(rawScopes, []any{apikey.ScopeAuditRead}) {
		t.Fatalf("%s x-required-scopes = %v, want [%s]", auditPath, rawScopes, apikey.ScopeAuditRead)
	}
	var refs []string
	var names []string
	for _, rawParam := range op["parameters"].([]any) {
		m, ok := rawParam.(map[string]any)
		if !ok {
			continue
		}
		if ref, ok := m["$ref"].(string); ok {
			refs = append(refs, ref)
		}
		if name, ok := m["name"].(string); ok {
			names = append(names, name)
		}
	}
	for _, wantRef := range []string{
		"#/components/parameters/OrganizationIDPath",
		"#/components/parameters/CursorQuery",
		"#/components/parameters/PageSizeQuery",
	} {
		if !slices.Contains(refs, wantRef) {
			t.Fatalf("%s missing parameter ref %s (have %v)", auditPath, wantRef, refs)
		}
	}
	for _, wantName := range []string{
		"action", "actor_type", "actor_id", "target_type", "target_id", "occurred_from", "occurred_to",
	} {
		if !slices.Contains(names, wantName) {
			t.Fatalf("%s missing filter parameter %s (have %v)", auditPath, wantName, names)
		}
	}
	if _, has400 := op["responses"].(map[string]any)["400"]; !has400 {
		t.Fatalf("%s missing 400 response", auditPath)
	}
	auditSchema := doc.Components["schemas"]["AuditLog"].(map[string]any)
	if props, _ := auditSchema["properties"].(map[string]any); props["organization_id"] != nil {
		t.Fatal("AuditLog OpenAPI schema must not expose organization_id")
	}
}

func verifyPhase16APaginationAndCapSpec(t *testing.T, doc openAPIDoc) {
	t.Helper()
	params := doc.Components["parameters"]
	pageSize, ok := params["PageSizeQuery"].(map[string]any)
	if !ok {
		t.Fatal("OpenAPI missing PageSizeQuery parameter")
	}
	if schema, _ := pageSize["schema"].(map[string]any); schema["default"] != 50 || schema["maximum"] != 100 {
		t.Fatalf("PageSizeQuery schema = %#v, want default=50 maximum=100", pageSize["schema"])
	}
	mgmtPageSize, ok := params["ManagementPageSizeQuery"].(map[string]any)
	if !ok {
		t.Fatal("OpenAPI missing ManagementPageSizeQuery parameter")
	}
	if schema, _ := mgmtPageSize["schema"].(map[string]any); schema["default"] != 100 || schema["maximum"] != 100 {
		t.Fatalf("ManagementPageSizeQuery schema = %#v, want default=100 maximum=100", mgmtPageSize["schema"])
	}

	listDeliveries := doc.Paths["/v1/deliveries"]["get"].(map[string]any)
	hasEventID := false
	for _, rawParam := range listDeliveries["parameters"].([]any) {
		if m, ok := rawParam.(map[string]any); ok && m["name"] == "event_id" {
			hasEventID = true
		}
	}
	if !hasEventID {
		t.Fatal("OpenAPI GET /v1/deliveries missing event_id query parameter")
	}

	for _, path := range []string{
		"/v1/organizations/{organization_id}/endpoints",
		"/v1/organizations/{organization_id}/endpoints/{endpoint_id}/subscriptions",
		"/v1/organizations/{organization_id}/subscriptions",
	} {
		op := doc.Paths[path]["get"].(map[string]any)
		var refs []string
		for _, rawParam := range op["parameters"].([]any) {
			if m, ok := rawParam.(map[string]any); ok {
				if ref, ok := m["$ref"].(string); ok {
					refs = append(refs, ref)
				}
			}
		}
		if !slices.Contains(refs, "#/components/parameters/CursorQuery") ||
			!slices.Contains(refs, "#/components/parameters/ManagementPageSizeQuery") {
			t.Fatalf("%s missing pagination parameter refs: %v", path, refs)
		}
		if _, has400 := op["responses"].(map[string]any)["400"]; !has400 {
			t.Fatalf("%s missing 400 response", path)
		}
	}

	createEp := doc.Paths["/v1/organizations/{organization_id}/endpoints"]["post"].(map[string]any)
	resp409 := createEp["responses"].(map[string]any)["409"].(map[string]any)
	if desc, _ := resp409["description"].(string); !strings.Contains(desc, "total_endpoint_cap") {
		t.Fatalf("createEndpoint 409 description = %q, want mention of total_endpoint_cap", desc)
	}
}

func verifyOperationMetadata(t *testing.T, method, pathTemplate string, op map[string]any) {
	t.Helper()
	if id, _ := op["operationId"].(string); id == "" {
		t.Fatalf("%s %s missing operationId", method, pathTemplate)
	}
	responses, ok := op["responses"].(map[string]any)
	if !ok || len(responses) == 0 {
		t.Fatalf("%s %s missing responses", method, pathTemplate)
	}
	if strings.HasPrefix(pathTemplate, "/health/") || pathTemplate == "/v1/auth/login" {
		sec, ok := op["security"].([]any)
		if !ok || len(sec) != 0 {
			t.Fatalf("unauthenticated route %s %s must declare security: []", method, pathTemplate)
		}
		return
	}
	sec, ok := op["security"].([]any)
	if !ok || len(sec) == 0 {
		t.Fatalf("authenticated route %s %s must declare security scheme", method, pathTemplate)
	}
	if hasSecurityScheme(op, "BearerAuth") {
		rawScopes, ok := op["x-required-scopes"].([]any)
		if !ok || len(rawScopes) == 0 {
			t.Fatalf("BearerAuth route %s %s missing x-required-scopes", method, pathTemplate)
		}
		knownScopes := map[string]bool{
			apikey.ScopeEventsWrite:     true,
			apikey.ScopeEndpointsRead:   true,
			apikey.ScopeEndpointsWrite:  true,
			apikey.ScopeSecretsRotate:   true,
			apikey.ScopeBillingRead:     true,
			apikey.ScopeBillingWrite:    true,
			apikey.ScopeDeliveriesRead:  true,
			apikey.ScopeDeliveriesRetry: true,
			apikey.ScopeOperationsRead:  true,
			apikey.ScopeAuditRead:       true,
			apikey.ScopeAPIKeysRead:     true,
			apikey.ScopeAPIKeysWrite:    true,
		}
		for _, s := range rawScopes {
			name, _ := s.(string)
			if !knownScopes[name] {
				t.Fatalf("%s %s lists unrecognized scope %q", method, pathTemplate, name)
			}
		}
	}
	if rawRoles, hasRoles := op["x-required-roles"].([]any); hasRoles {
		knownRoles := map[string]bool{"owner": true, "admin": true, "member": true, "viewer": true}
		for _, r := range rawRoles {
			name, _ := r.(string)
			if !knownRoles[name] {
				t.Fatalf("%s %s lists unrecognized role %q", method, pathTemplate, name)
			}
		}
	}
}

func verifyOutboundWebhookSpec(t *testing.T, doc openAPIDoc) {
	t.Helper()
	wh, ok := doc.Webhooks["webhookDelivery"]
	if !ok {
		t.Fatal("OpenAPI missing webhooks.webhookDelivery")
	}
	post, ok := wh["post"].(map[string]any)
	if !ok {
		t.Fatal("webhooks.webhookDelivery missing post operation")
	}
	rawParams, _ := post["parameters"].([]any)
	seen := make(map[string]bool)
	for _, item := range rawParams {
		if m, ok := item.(map[string]any); ok {
			if name, ok := m["name"].(string); ok {
				seen[name] = true
			}
		}
	}
	for _, required := range []string{
		signing.HeaderID,
		signing.HeaderTimestamp,
		signing.HeaderSignature,
		webhook.HeaderDeliveryID,
		webhook.HeaderEventID,
		webhook.HeaderDispatchSequence,
	} {
		if !seen[required] {
			t.Fatalf("webhooks.webhookDelivery missing required header parameter %q", required)
		}
	}
}

func verifySchemaFieldParity(t *testing.T, schemas map[string]any) {
	t.Helper()
	pairs := []struct {
		schemaName string
		goType     reflect.Type
	}{
		{"Endpoint", reflect.TypeOf(endpoint.Representation{})},
		{"EndpointListResponse", reflect.TypeOf(hookflow.EndpointList{})},
		{"EndpointSubscription", reflect.TypeOf(subscription.Representation{})},
		{"EndpointSubscriptionListResponse", reflect.TypeOf(hookflow.EndpointSubscriptionList{})},
		{"OrganizationSubscription", reflect.TypeOf(orgsubscription.Representation{})},
		{"OrganizationSubscriptionListResponse", reflect.TypeOf(hookflow.OrganizationSubscriptionList{})},
		{"DeliveryListResponse", reflect.TypeOf(hookflow.DeliveryList{})},
		{"EventSummary", reflect.TypeOf(history.EventSummary{})},
		{"EventDetail", reflect.TypeOf(history.EventDetail{})},
		{"DeliverySummary", reflect.TypeOf(history.DeliverySummary{})},
		{"DeliveryDetail", reflect.TypeOf(history.DeliveryDetail{})},
		{"Attempt", reflect.TypeOf(history.Attempt{})},
		{"EventDeliveryCounts", reflect.TypeOf(history.Counts{})},
		{"IngestEventResponse", reflect.TypeOf(hookflow.IngestEventResult{})},
		{"RetryDeliveryResponse", reflect.TypeOf(hookflow.RetryDeliveryResult{})},
		{"OperationalOverview", reflect.TypeOf(hookflow.OperationalOverview{})},
		{"OperationalEndpointHealth", reflect.TypeOf(hookflow.OperationalEndpointHealth{})},
		{"OperationalEndpointHealthResponse", reflect.TypeOf(hookflow.OperationalEndpointHealthResponse{})},
		{"AuditLog", reflect.TypeOf(audit.Entry{})},
		{"AuditLog", reflect.TypeOf(hookflow.AuditLog{})},
		{"AuditLogListResponse", reflect.TypeOf(hookflow.AuditLogList{})},
		{"EndpointTestResponse", reflect.TypeOf(hookflow.TestEndpointResult{})},
		{"BulkRetryDeliveriesRequest", reflect.TypeOf(hookflow.BulkRetryDeliveriesRequest{})},
		{"BulkRetrySummary", reflect.TypeOf(hookflow.BulkRetrySummary{})},
		{"BulkRetryDeliveryResult", reflect.TypeOf(hookflow.BulkRetryDeliveryResult{})},
		{"BulkRetryDeliveriesResponse", reflect.TypeOf(hookflow.BulkRetryDeliveriesResult{})},
		{"APIKey", reflect.TypeOf(hookflow.APIKey{})},
		{"CreateAPIKeyRequest", reflect.TypeOf(hookflow.CreateAPIKeyRequest{})},
		{"CreateAPIKeyResponse", reflect.TypeOf(hookflow.CreateAPIKeyResult{})},
		{"APIKeyListResponse", reflect.TypeOf(hookflow.APIKeyList{})},
	}

	for _, pair := range pairs {
		schemaMap, ok := schemas[pair.schemaName].(map[string]any)
		if !ok {
			t.Fatalf("OpenAPI missing schema %q", pair.schemaName)
		}
		props, ok := schemaMap["properties"].(map[string]any)
		if !ok {
			t.Fatalf("OpenAPI schema %q missing properties", pair.schemaName)
		}
		wantFields := collectJSONTags(pair.goType)
		gotFields := make([]string, 0, len(props))
		for k := range props {
			gotFields = append(gotFields, k)
		}
		slices.Sort(wantFields)
		slices.Sort(gotFields)
		if !slices.Equal(wantFields, gotFields) {
			t.Fatalf("schema %q field mismatch:\n  Go tags: %v\n  OpenAPI: %v",
				pair.schemaName, wantFields, gotFields)
		}
	}
}

func collectJSONTags(t reflect.Type) []string {
	var fields []string
	for i := 0; i < t.NumField(); i++ {
		f := t.Field(i)
		if !f.IsExported() {
			continue
		}
		tag := f.Tag.Get("json")
		if tag == "-" {
			continue
		}
		if f.Anonymous && tag == "" {
			fields = append(fields, collectJSONTags(f.Type)...)
			continue
		}
		name, _, _ := strings.Cut(tag, ",")
		if name == "" {
			name = f.Name
		}
		fields = append(fields, name)
	}
	return fields
}

func assertAllRefsResolve(t *testing.T, root map[string]any, node any) {
	t.Helper()
	switch v := node.(type) {
	case map[string]any:
		if ref, ok := v["$ref"].(string); ok {
			if !strings.HasPrefix(ref, "#/") {
				t.Fatalf("non-local $ref %q not allowed", ref)
			}
			parts := strings.Split(strings.TrimPrefix(ref, "#/"), "/")
			var cur any = root
			for _, part := range parts {
				m, ok := cur.(map[string]any)
				if !ok {
					t.Fatalf("unresolved $ref %q at segment %q", ref, part)
				}
				next, exists := m[part]
				if !exists {
					t.Fatalf("unresolved $ref %q (missing %q)", ref, part)
				}
				cur = next
			}
		}
		for _, child := range v {
			assertAllRefsResolve(t, root, child)
		}
	case []any:
		for _, child := range v {
			assertAllRefsResolve(t, root, child)
		}
	}
}

func concretizePath(template string) string {
	replacer := strings.NewReplacer(
		"{organization_id}", sampleUUID,
		"{endpoint_id}", sampleUUID,
		"{subscription_id}", sampleUUID,
		"{event_id}", sampleUUID,
		"{delivery_id}", sampleUUID,
		"{api_key_id}", sampleUUID,
		"{session_id}", sampleUUID,
		"{member_id}", sampleUUID,
	)
	return replacer.Replace(template)
}

func parseAllowHeader(value string) []string {
	var methods []string
	for _, part := range strings.Split(value, ",") {
		if trimmed := strings.TrimSpace(part); trimmed != "" {
			methods = append(methods, trimmed)
		}
	}
	return methods
}

func TestServerSigningMatchesPublicWebhookSDK(t *testing.T) {
	// Generate a 32-byte raw secret and encode in HookFlow's exact whsec_ format
	// (matching internal/app/management/secrets.go).
	rawCurrent := bytes.Repeat([]byte{0x42}, 32)
	rawPrevious := bytes.Repeat([]byte{0x24}, 32)
	whsecCurrent := webhook.SecretPrefix + base64.StdEncoding.EncodeToString(rawCurrent)
	whsecPrevious := webhook.SecretPrefix + base64.StdEncoding.EncodeToString(rawPrevious)

	deliveryID := "22222222-2222-4222-8222-222222222222"
	eventID := "11111111-1111-4111-8111-111111111111"
	body := []byte(`{"amount": 4200, "order_id": "ord_123"}`)
	now := time.Date(2026, 11, 28, 12, 0, 0, 0, time.UTC)

	// 1. Server signing -> Public SDK verification (current secret).
	serverHeaders, err := signing.SignAt(deliveryID, rawCurrent, body, now)
	if err != nil {
		t.Fatalf("signing.SignAt: %v", err)
	}
	req := httptest.NewRequest(http.MethodPost, "/webhooks", bytes.NewReader(body))
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set(signing.HeaderID, serverHeaders.ID)
	req.Header.Set(signing.HeaderTimestamp, serverHeaders.Timestamp)
	req.Header.Set(signing.HeaderSignature, serverHeaders.Signature)
	req.Header.Set(webhook.HeaderDeliveryID, deliveryID)
	req.Header.Set(webhook.HeaderEventID, eventID)
	req.Header.Set(webhook.HeaderDispatchSequence, "1")

	verifier, err := webhook.NewVerifier(
		whsecCurrent,
		webhook.WithPreviousSecrets(whsecPrevious),
		webhook.WithClock(func() time.Time { return now }),
	)
	if err != nil {
		t.Fatalf("webhook.NewVerifier: %v", err)
	}
	verified, err := verifier.VerifyRequest(req)
	if err != nil {
		t.Fatalf("SDK VerifyRequest rejected server-signed request: %v", err)
	}
	if verified.ID != deliveryID || !bytes.Equal(verified.Body, body) || verified.UntrustedEventID != eventID {
		t.Fatalf("verified delivery mismatch: %+v", verified)
	}

	// 2. Server signing with previous secret -> Public SDK rotation verification.
	prevSigned, err := signing.SignAt(deliveryID, rawPrevious, body, now)
	if err != nil {
		t.Fatalf("signing.SignAt previous: %v", err)
	}
	prevHeaders := make(http.Header)
	prevHeaders.Set(signing.HeaderID, prevSigned.ID)
	prevHeaders.Set(signing.HeaderTimestamp, prevSigned.Timestamp)
	prevHeaders.Set(signing.HeaderSignature, prevSigned.Signature)
	if _, err := verifier.Verify(prevHeaders, body); err != nil {
		t.Fatalf("SDK rejected server-signed previous secret during rotation: %v", err)
	}

	// 3. Prove critical event identity rule: X-HookFlow-Event-Id is NOT covered
	// by the server's HMAC canonical input (modifying it does not break HMAC).
	spoofedHeaders := prevHeaders.Clone()
	spoofedHeaders.Set(webhook.HeaderEventID, "99999999-9999-4999-8999-999999999999")
	gotSpoofed, err := verifier.Verify(spoofedHeaders, body)
	if err != nil {
		t.Fatalf("unexpected error when unsigned correlation header changed: %v", err)
	}
	if gotSpoofed.UntrustedEventID != "99999999-9999-4999-8999-999999999999" {
		t.Fatalf("UntrustedEventID = %q", gotSpoofed.UntrustedEventID)
	}

	// 4. Reverse direction: SDK Sign -> Server signing.VerifyWithTolerance.
	sdkHeaders, err := webhook.Sign(deliveryID, whsecCurrent, body, now)
	if err != nil {
		t.Fatalf("webhook.Sign: %v", err)
	}
	if err := signing.VerifyWithTolerance(
		rawCurrent,
		sdkHeaders.Get(signing.HeaderID),
		sdkHeaders.Get(signing.HeaderTimestamp),
		body,
		sdkHeaders.Get(signing.HeaderSignature),
		now,
		5*time.Minute,
	); err != nil {
		t.Fatalf("server rejected SDK-signed request: %v", err)
	}

	// 5. Parity on extreme timestamps: both server and SDK reject overflow-prone
	// future and epoch-zero timestamps.
	for _, extremeTS := range []string{"0", "12000000000", "9223372036854775807"} {
		sig := signing.SignatureScheme + "," + func() string {
			mac := hmac.New(sha256.New, rawCurrent)
			mac.Write(signing.CanonicalInput(deliveryID, extremeTS, body))
			return base64.StdEncoding.EncodeToString(mac.Sum(nil))
		}()
		h := make(http.Header, 3)
		h.Set(webhook.HeaderID, deliveryID)
		h.Set(webhook.HeaderTimestamp, extremeTS)
		h.Set(webhook.HeaderSignature, sig)
		if _, err := verifier.Verify(h, body); !errors.Is(err, webhook.ErrTimestampOutsideTolerance) {
			t.Fatalf("SDK Verify(%s) err = %v, want ErrTimestampOutsideTolerance", extremeTS, err)
		}
		if err := signing.VerifyWithTolerance(rawCurrent, deliveryID, extremeTS, body, sig, now, 5*time.Minute); !errors.Is(err, signing.ErrInvalidTimestamp) {
			t.Fatalf("server VerifyWithTolerance(%s) err = %v, want ErrInvalidTimestamp", extremeTS, err)
		}
	}
}

func TestPublicSDKAgainstRealServerHandlers(t *testing.T) {
	healthySrv := httptest.NewServer(buildLiveRouter(t, nil))
	t.Cleanup(healthySrv.Close)

	fakeKey := strings.Repeat("a", 43)
	client, err := hookflow.NewClient(healthySrv.URL, fakeKey)
	if err != nil {
		t.Fatalf("hookflow.NewClient: %v", err)
	}

	ctx := context.Background()
	live, err := client.HealthLive(ctx)
	if err != nil || live.Status != "ok" {
		t.Fatalf("HealthLive against real handler: %v %+v", err, live)
	}
	ready, err := client.HealthReady(ctx)
	if err != nil || ready.Status != "ready" {
		t.Fatalf("HealthReady against real handler: %v %+v", err, ready)
	}

	// Unauthenticated / unknown key against real management.Handler -> RFC 9457 401.
	_, err = client.IngestEvent(ctx, hookflow.IngestEventRequest{
		IdempotencyKey: "contract-test-1",
		EventType:      "order.created",
		Payload:        map[string]any{"order_id": "ord_1"},
	})
	if !hookflow.IsUnauthorized(err) || !hookflow.HasErrorCode(err, "invalid_api_key") {
		t.Fatalf("IngestEvent against real handler err = %v, want 401 invalid_api_key", err)
	}
	if strings.Contains(err.Error(), fakeKey) {
		t.Fatal("SDK error leaked API key")
	}

	// Unhealthy DB -> HealthReady returns 503 APIError with code "unavailable".
	unhealthySrv := httptest.NewServer(buildLiveRouter(t, errors.New("db down")))
	t.Cleanup(unhealthySrv.Close)
	unhealthyClient, err := hookflow.NewClient(unhealthySrv.URL, fakeKey)
	if err != nil {
		t.Fatal(err)
	}
	_, err = unhealthyClient.HealthReady(ctx)
	apiErr, ok := hookflow.AsAPIError(err)
	if !ok || apiErr.StatusCode != http.StatusServiceUnavailable || apiErr.Code != "unavailable" {
		t.Fatalf("unhealthy HealthReady err = %#v", err)
	}

	// Double-check RFC 9457 JSON structure directly on an unknown /v1/ path.
	rawReq, err := http.NewRequestWithContext(ctx, http.MethodGet, healthySrv.URL+"/v1/nonexistent", nil)
	if err != nil {
		t.Fatal(err)
	}
	resp, err := http.DefaultClient.Do(rawReq)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = resp.Body.Close() }()
	var prob map[string]any
	if err := json.NewDecoder(resp.Body).Decode(&prob); err != nil {
		t.Fatal(err)
	}
	if resp.StatusCode != http.StatusNotFound || prob["code"] != "not_found" {
		t.Fatalf("unknown /v1/ route = %d %v, want 404 not_found", resp.StatusCode, prob)
	}
}
