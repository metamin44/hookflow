package apikey

import (
	"errors"
	"fmt"
	"slices"
	"strings"
)

// ErrInvalidScope reports an unrecognized, wildcard, or empty scope entry
// supplied when creating an API key.
var ErrInvalidScope = errors.New("invalid api key scope")

// Approved scope names.
const (
	ScopeEventsWrite    = "events:write"
	ScopeEndpointsRead  = "endpoints:read"
	ScopeEndpointsWrite = "endpoints:write"
	ScopeSecretsRotate  = "endpoints:secrets:rotate"
	ScopeBillingRead    = "billing:read"
	ScopeBillingWrite   = "billing:write"
	ScopeDeliveriesRead = "deliveries:read"
	// ScopeDeliveriesRetry grants manual creation of a new delivery generation.
	ScopeDeliveriesRetry = "deliveries:retry"
	// ScopeOperationsRead grants the derived operational overview and
	// endpoint-health routes. It is independent of delivery history.
	ScopeOperationsRead = "operations:read"
	// ScopeAuditRead grants read-only access to the organization audit log
	// list. It is independent: no other scope implies it and it implies no other
	// scope.
	ScopeAuditRead = "audit:read"
	// ScopeAPIKeysRead grants read-only metadata access to organization API keys.
	ScopeAPIKeysRead = "api_keys:read" //nolint:gosec // G101: scope identifier constant, not a credential.
	// ScopeAPIKeysWrite grants creating and revoking organization API keys
	// (within the caller's effective scope ceiling) and implies api_keys:read.
	ScopeAPIKeysWrite = "api_keys:write"
)

// Set is a parsed scope grant. On persisted rows, an empty slice represents
// the legacy/default events:write grant; non-empty persisted rows containing
// only unrecognized or wildcard values grant zero privileges.
type Set struct {
	eventsWrite     bool
	endpointsRead   bool
	endpointsWrite  bool
	secretsRotate   bool
	billingRead     bool
	billingWrite    bool
	deliveriesRead  bool
	deliveriesRetry bool
	operationsRead  bool
	auditRead       bool
	apiKeysRead     bool
	apiKeysWrite    bool
}

// Parse interprets persisted scope values for authentication. An empty slice
// represents the default events:write grant (matching the schema default '{}').
// Non-empty rows containing only unknown or wildcard entries fail closed with
// zero privileges rather than escalating to events:write.
func Parse(values []string) Set {
	if len(values) == 0 {
		return Set{eventsWrite: true}
	}
	var set Set
	for _, value := range values {
		for _, part := range strings.Split(value, ",") {
			applyScope(&set, strings.TrimSpace(part))
		}
	}
	return set
}

// ParseStrict interprets operator-supplied scopes at API key creation time.
// An omitted scope list (nil or empty slice) defaults to events:write; any
// explicitly supplied empty, blank, wildcard, or unrecognized scope entry is
// rejected with ErrInvalidScope.
func ParseStrict(values []string) (Set, error) {
	if len(values) == 0 {
		return Set{eventsWrite: true}, nil
	}
	var set Set
	for _, value := range values {
		for _, part := range strings.Split(value, ",") {
			trimmed := strings.TrimSpace(part)
			if trimmed == "" {
				return Set{}, fmt.Errorf("%w: empty scope entry", ErrInvalidScope)
			}
			if !applyScope(&set, trimmed) {
				return Set{}, fmt.Errorf("%w: unsupported scope", ErrInvalidScope)
			}
		}
	}
	return set, nil
}

func applyScope(set *Set, scope string) bool {
	switch scope {
	case ScopeEventsWrite:
		set.eventsWrite = true
	case ScopeEndpointsRead:
		set.endpointsRead = true
	case ScopeEndpointsWrite:
		set.endpointsWrite = true
	case ScopeSecretsRotate:
		set.secretsRotate = true
	case ScopeBillingRead:
		set.billingRead = true
	case ScopeBillingWrite:
		set.billingWrite = true
	case ScopeDeliveriesRead:
		set.deliveriesRead = true
	case ScopeDeliveriesRetry:
		set.deliveriesRetry = true
	case ScopeOperationsRead:
		set.operationsRead = true
	case ScopeAuditRead:
		set.auditRead = true
	case ScopeAPIKeysRead:
		set.apiKeysRead = true
	case ScopeAPIKeysWrite:
		set.apiKeysWrite = true
	default:
		return false
	}
	return true
}

// AllowsEventsWrite reports the events:write capability.
func (s Set) AllowsEventsWrite() bool { return s.eventsWrite }

// AllowsEndpointRead reports the effective endpoints:read capability.
func (s Set) AllowsEndpointRead() bool { return s.endpointsRead || s.endpointsWrite }

// AllowsEndpointWrite reports the endpoints:write capability.
func (s Set) AllowsEndpointWrite() bool { return s.endpointsWrite }

// AllowsSecretRotate reports the endpoints:secrets:rotate capability.
func (s Set) AllowsSecretRotate() bool { return s.secretsRotate }

// AllowsBillingRead reports the effective billing:read capability.
func (s Set) AllowsBillingRead() bool { return s.billingRead || s.billingWrite }

// AllowsBillingWrite reports the billing:write capability.
func (s Set) AllowsBillingWrite() bool { return s.billingWrite }

// AllowsDeliveriesRead reports the deliveries:read capability. It is an
// independent scope; no other scope implies it and it implies no other scope.
func (s Set) AllowsDeliveriesRead() bool { return s.deliveriesRead }

// AllowsDeliveriesRetry reports the deliveries:retry capability. It is
// independent of deliveries:read: retrying does not grant history visibility.
func (s Set) AllowsDeliveriesRetry() bool { return s.deliveriesRetry }

// AllowsOperationsRead reports the operations:read capability. It is
// independent: no other scope implies it and it implies no other scope.
func (s Set) AllowsOperationsRead() bool { return s.operationsRead }

// AllowsAuditRead reports the audit:read capability. It is independent: no
// other scope implies it and it implies no other scope.
func (s Set) AllowsAuditRead() bool { return s.auditRead }

// AllowsAPIKeysRead reports the effective api_keys:read capability.
func (s Set) AllowsAPIKeysRead() bool { return s.apiKeysRead || s.apiKeysWrite }

// AllowsAPIKeysWrite reports the api_keys:write capability.
func (s Set) AllowsAPIKeysWrite() bool { return s.apiKeysWrite }

var effectiveCapabilityChecks = []func(Set) bool{
	Set.AllowsEventsWrite,
	Set.AllowsEndpointRead,
	Set.AllowsEndpointWrite,
	Set.AllowsSecretRotate,
	Set.AllowsBillingRead,
	Set.AllowsBillingWrite,
	Set.AllowsDeliveriesRead,
	Set.AllowsDeliveriesRetry,
	Set.AllowsOperationsRead,
	Set.AllowsAuditRead,
	Set.AllowsAPIKeysRead,
	Set.AllowsAPIKeysWrite,
}

// IsSubsetOf reports whether every effective capability in s is also granted
// by superset. Used to enforce strict scope attenuation on HTTP key creation.
func (s Set) IsSubsetOf(superset Set) bool {
	for _, check := range effectiveCapabilityChecks {
		if check(s) && !check(superset) {
			return false
		}
	}
	return true
}

// CanonicalStrings renders the granted scopes in the approved storage form.
func (s Set) CanonicalStrings() []string {
	granted := make([]string, 0, 12)
	if s.eventsWrite {
		granted = append(granted, ScopeEventsWrite)
	}
	if s.endpointsRead || s.endpointsWrite {
		granted = append(granted, ScopeEndpointsRead)
	}
	if s.endpointsWrite {
		granted = append(granted, ScopeEndpointsWrite)
	}
	if s.secretsRotate {
		granted = append(granted, ScopeSecretsRotate)
	}
	if s.billingRead || s.billingWrite {
		granted = append(granted, ScopeBillingRead)
	}
	if s.billingWrite {
		granted = append(granted, ScopeBillingWrite)
	}
	if s.deliveriesRead {
		granted = append(granted, ScopeDeliveriesRead)
	}
	if s.deliveriesRetry {
		granted = append(granted, ScopeDeliveriesRetry)
	}
	if s.operationsRead {
		granted = append(granted, ScopeOperationsRead)
	}
	if s.auditRead {
		granted = append(granted, ScopeAuditRead)
	}
	if s.apiKeysRead || s.apiKeysWrite {
		granted = append(granted, ScopeAPIKeysRead)
	}
	if s.apiKeysWrite {
		granted = append(granted, ScopeAPIKeysWrite)
	}
	slices.Sort(granted)
	return granted
}
