package apikey

import (
	"errors"
	"reflect"
	"testing"
)

func TestParseScopes(t *testing.T) {
	cases := []struct {
		name         string
		input        []string
		read         bool
		write        bool
		rotate       bool
		events       bool
		billingRead  bool
		billingWrite bool
		deliveries   bool
		retry        bool
		operations   bool
		auditRead    bool
		canon        []string
	}{
		{
			name:   "empty persisted slice means events write only",
			input:  nil,
			events: true,
			canon:  []string{ScopeEventsWrite},
		},
		{
			name:   "empty non-nil persisted slice means events write only",
			input:  []string{},
			events: true,
			canon:  []string{ScopeEventsWrite},
		},
		{
			name:  "blank persisted entries grant zero privileges",
			input: []string{" ", ""},
			canon: []string{},
		},
		{
			name:  "read only",
			input: []string{ScopeEndpointsRead},
			read:  true,
			canon: []string{ScopeEndpointsRead},
		},
		{
			name:  "write implies read",
			input: []string{ScopeEndpointsWrite},
			read:  true,
			write: true,
			canon: []string{ScopeEndpointsRead, ScopeEndpointsWrite},
		},
		{
			name:   "rotate does not imply metadata",
			input:  []string{ScopeSecretsRotate},
			rotate: true,
			canon:  []string{ScopeSecretsRotate},
		},
		{
			name:   "rotate with read",
			input:  []string{ScopeSecretsRotate, ScopeEndpointsRead},
			read:   true,
			rotate: true,
			canon:  []string{ScopeEndpointsRead, ScopeSecretsRotate},
		},
		{
			name:  "mixed known and unknown persisted scopes keep only known",
			input: []string{"admin", "endpoints:*", ScopeEndpointsRead},
			read:  true,
			canon: []string{ScopeEndpointsRead},
		},
		{
			name:  "unknown only persisted scope grants zero privileges",
			input: []string{"unknown"},
			canon: []string{},
		},
		{
			name:   "comma separated values",
			input:  []string{"events:write, endpoints:read"},
			read:   true,
			events: true,
			canon:  []string{ScopeEndpointsRead, ScopeEventsWrite},
		},
		{
			name:  "wildcard persisted scope grants zero privileges",
			input: []string{"*"},
			canon: []string{},
		},
		{
			name:         "billing write implies billing read",
			input:        []string{ScopeBillingWrite},
			billingRead:  true,
			billingWrite: true,
			canon:        []string{ScopeBillingRead, ScopeBillingWrite},
		},
		{
			name:        "billing read only",
			input:       []string{ScopeBillingRead},
			billingRead: true,
			canon:       []string{ScopeBillingRead},
		},
		{
			name:       "deliveries read is independent",
			input:      []string{ScopeDeliveriesRead},
			deliveries: true,
			canon:      []string{ScopeDeliveriesRead},
		},
		{
			name:         "deliveries read does not imply billing or endpoint scopes",
			input:        []string{"deliveries:read,billing:write"},
			billingRead:  true,
			billingWrite: true,
			deliveries:   true,
			canon:        []string{ScopeBillingRead, ScopeBillingWrite, ScopeDeliveriesRead},
		},
		{
			name:  "delivery wildcard persisted scope grants zero privileges",
			input: []string{"deliveries:*"},
			canon: []string{},
		},
		{
			name:  "deliveries retry is independent",
			input: []string{ScopeDeliveriesRetry},
			retry: true,
			canon: []string{ScopeDeliveriesRetry},
		},
		{
			name:       "deliveries read and retry are distinct",
			input:      []string{ScopeDeliveriesRead, ScopeDeliveriesRetry},
			deliveries: true,
			retry:      true,
			canon:      []string{ScopeDeliveriesRead, ScopeDeliveriesRetry},
		},
		{
			name:       "operations read is independent",
			input:      []string{ScopeOperationsRead},
			operations: true,
			canon:      []string{ScopeOperationsRead},
		},
		{
			name:       "operations read and deliveries read are distinct",
			input:      []string{ScopeOperationsRead, ScopeDeliveriesRead},
			operations: true,
			deliveries: true,
			canon:      []string{ScopeDeliveriesRead, ScopeOperationsRead},
		},
		{
			name:  "operations wildcard persisted scope grants zero privileges",
			input: []string{"operations:*"},
			canon: []string{},
		},
		{
			name:      "audit read is independent",
			input:     []string{ScopeAuditRead},
			auditRead: true,
			canon:     []string{ScopeAuditRead},
		},
		{
			name:       "audit read and operations read are distinct",
			input:      []string{ScopeAuditRead, ScopeOperationsRead},
			operations: true,
			auditRead:  true,
			canon:      []string{ScopeAuditRead, ScopeOperationsRead},
		},
		{
			name:  "audit wildcard persisted scope grants zero privileges",
			input: []string{"audit:*"},
			canon: []string{},
		},
	}
	for _, testCase := range cases {
		t.Run(testCase.name, func(t *testing.T) {
			set := Parse(testCase.input)
			if set.AllowsEndpointRead() != testCase.read {
				t.Fatalf("AllowsEndpointRead() = %v, want %v", set.AllowsEndpointRead(), testCase.read)
			}
			if set.AllowsEndpointWrite() != testCase.write {
				t.Fatalf("AllowsEndpointWrite() = %v, want %v", set.AllowsEndpointWrite(), testCase.write)
			}
			if set.AllowsEventsWrite() != testCase.events {
				t.Fatalf("AllowsEventsWrite() = %v, want %v", set.AllowsEventsWrite(), testCase.events)
			}
			if set.AllowsSecretRotate() != testCase.rotate {
				t.Fatalf("AllowsSecretRotate() = %v, want %v", set.AllowsSecretRotate(), testCase.rotate)
			}
			if set.AllowsBillingRead() != testCase.billingRead {
				t.Fatalf("AllowsBillingRead() = %v, want %v", set.AllowsBillingRead(), testCase.billingRead)
			}
			if set.AllowsBillingWrite() != testCase.billingWrite {
				t.Fatalf("AllowsBillingWrite() = %v, want %v", set.AllowsBillingWrite(), testCase.billingWrite)
			}
			if set.AllowsDeliveriesRead() != testCase.deliveries {
				t.Fatalf("AllowsDeliveriesRead() = %v, want %v", set.AllowsDeliveriesRead(), testCase.deliveries)
			}
			if set.AllowsDeliveriesRetry() != testCase.retry {
				t.Fatalf("AllowsDeliveriesRetry() = %v, want %v", set.AllowsDeliveriesRetry(), testCase.retry)
			}
			if set.AllowsOperationsRead() != testCase.operations {
				t.Fatalf("AllowsOperationsRead() = %v, want %v", set.AllowsOperationsRead(), testCase.operations)
			}
			if set.AllowsAuditRead() != testCase.auditRead {
				t.Fatalf("AllowsAuditRead() = %v, want %v", set.AllowsAuditRead(), testCase.auditRead)
			}
			if got := set.CanonicalStrings(); !reflect.DeepEqual(got, testCase.canon) {
				t.Fatalf("CanonicalStrings() = %v, want %v", got, testCase.canon)
			}
		})
	}
}

func TestParseStrictScopes(t *testing.T) {
	valid := []struct {
		name  string
		input []string
		want  []string
	}{
		{"nil defaults to events:write", nil, []string{ScopeEventsWrite}},
		{"empty slice defaults to events:write", []string{}, []string{ScopeEventsWrite}},
		{"single scope", []string{ScopeEndpointsRead}, []string{ScopeEndpointsRead}},
		{"write implies read", []string{ScopeEndpointsWrite}, []string{ScopeEndpointsRead, ScopeEndpointsWrite}},
		{"csv with duplicates", []string{" events:write , deliveries:read , events:write "}, []string{ScopeDeliveriesRead, ScopeEventsWrite}},
		{"all ten scopes", []string{
			ScopeEventsWrite, ScopeEndpointsRead, ScopeEndpointsWrite, ScopeSecretsRotate,
			ScopeBillingRead, ScopeBillingWrite, ScopeDeliveriesRead, ScopeDeliveriesRetry, ScopeOperationsRead,
			ScopeAuditRead,
		}, []string{
			ScopeAuditRead, ScopeBillingRead, ScopeBillingWrite, ScopeDeliveriesRead, ScopeDeliveriesRetry,
			ScopeEndpointsRead, ScopeSecretsRotate, ScopeEndpointsWrite, ScopeEventsWrite, ScopeOperationsRead,
		}},
	}
	for _, tc := range valid {
		t.Run(tc.name, func(t *testing.T) {
			set, err := ParseStrict(tc.input)
			if err != nil {
				t.Fatalf("ParseStrict(%v) unexpected error: %v", tc.input, err)
			}
			if got := set.CanonicalStrings(); !reflect.DeepEqual(got, tc.want) {
				t.Fatalf("CanonicalStrings() = %v, want %v", got, tc.want)
			}
		})
	}

	invalid := []struct {
		name  string
		input []string
	}{
		{"explicit empty string", []string{""}},
		{"spaces only", []string{"   "}},
		{"comma only", []string{","}},
		{"trailing comma", []string{"events:write,"}},
		{"leading comma", []string{",events:write"}},
		{"consecutive commas", []string{"events:write,,endpoints:read"}},
		{"typo scope", []string{"endpoint:read"}},
		{"mixed valid and typo", []string{"events:write,endpoint:read"}},
		{"wildcard", []string{"*"}},
		{"resource wildcard", []string{"endpoints:*"}},
		{"api_keys wildcard", []string{"api_keys:*"}},
		{"unknown admin scope", []string{"admin"}},
	}
	for _, tc := range invalid {
		t.Run(tc.name, func(t *testing.T) {
			set, err := ParseStrict(tc.input)
			if !errors.Is(err, ErrInvalidScope) {
				t.Fatalf("ParseStrict(%v) err = %v, want ErrInvalidScope", tc.input, err)
			}
			if got := set.CanonicalStrings(); len(got) != 0 {
				t.Fatalf("ParseStrict(%v) returned scopes %v on error", tc.input, got)
			}
		})
	}
}

func TestAPIKeyScopesImplicationAndAttenuation(t *testing.T) {
	readOnly := Parse([]string{ScopeAPIKeysRead})
	if !readOnly.AllowsAPIKeysRead() || readOnly.AllowsAPIKeysWrite() {
		t.Fatalf("api_keys:read set grants wrong capabilities: %+v", readOnly)
	}
	if readOnly.AllowsEventsWrite() || readOnly.AllowsEndpointRead() || readOnly.AllowsAuditRead() {
		t.Fatalf("api_keys:read implied unrelated permissions: %+v", readOnly)
	}

	writeOnly := Parse([]string{ScopeAPIKeysWrite})
	if !writeOnly.AllowsAPIKeysRead() || !writeOnly.AllowsAPIKeysWrite() {
		t.Fatalf("api_keys:write must imply api_keys:read: %+v", writeOnly)
	}
	if want := []string{ScopeAPIKeysRead, ScopeAPIKeysWrite}; !reflect.DeepEqual(writeOnly.CanonicalStrings(), want) {
		t.Fatalf("CanonicalStrings() = %v, want %v", writeOnly.CanonicalStrings(), want)
	}

	caller := Parse([]string{ScopeAPIKeysWrite, ScopeEndpointsWrite, ScopeDeliveriesRead})
	for _, tc := range []struct {
		name      string
		requested []string
		wantOK    bool
	}{
		{"exact subset endpoints:read", []string{ScopeEndpointsRead}, true},
		{"write implies read", []string{ScopeEndpointsWrite, ScopeAPIKeysRead}, true},
		{"equal set", []string{ScopeAPIKeysWrite, ScopeEndpointsWrite, ScopeDeliveriesRead}, true},
		{"escalate to billing:write", []string{ScopeBillingWrite}, false},
		{"escalate to events:write", []string{ScopeEventsWrite}, false},
		{"escalate to endpoints:secrets:rotate", []string{ScopeSecretsRotate}, false},
		{"escalate to deliveries:retry", []string{ScopeDeliveriesRetry}, false},
		{"escalate to operations:read", []string{ScopeOperationsRead}, false},
		{"escalate to audit:read", []string{ScopeAuditRead}, false},
		{"unknown zero privileges is trivial subset", []string{"*"}, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			req := Parse(tc.requested)
			if got := req.IsSubsetOf(caller); got != tc.wantOK {
				t.Fatalf("IsSubsetOf(%v) = %v, want %v", tc.requested, got, tc.wantOK)
			}
		})
	}
}
