package management

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"net/http"
	"net/netip"
	"strings"

	"github.com/metamin44/hookflow/internal/platform/id"
)

const (
	// RequestIDHeader is the canonical request correlation header accepted and
	// echoed on API responses.
	RequestIDHeader = "X-Request-Id"

	maxRequestIDLen = 128
)

type requestIDContextKey struct{}
type authIdentityContextKey struct{}

type requestAuthState struct {
	identity *Identity
}

// WithRequestID stores a validated request correlation identifier in ctx.
func WithRequestID(ctx context.Context, requestID string) context.Context {
	return context.WithValue(ctx, requestIDContextKey{}, requestID)
}

// RequestIDFromContext returns the request correlation identifier attached to
// ctx, or empty string if absent.
func RequestIDFromContext(ctx context.Context) string {
	if ctx == nil {
		return ""
	}
	v, _ := ctx.Value(requestIDContextKey{}).(string)
	return v
}

func withRequestAuthState(ctx context.Context) context.Context {
	return context.WithValue(ctx, authIdentityContextKey{}, &requestAuthState{})
}

func setAuthIdentity(ctx context.Context, identity Identity) {
	if ctx == nil {
		return
	}
	if state, ok := ctx.Value(authIdentityContextKey{}).(*requestAuthState); ok && state != nil {
		copied := identity
		state.identity = &copied
	}
}

func authIdentityFromContext(ctx context.Context) *Identity {
	if ctx == nil {
		return nil
	}
	if state, ok := ctx.Value(authIdentityContextKey{}).(*requestAuthState); ok && state != nil {
		return state.identity
	}
	return nil
}

// ValidRequestID reports whether raw is a safe 1..128 byte identifier using
// only [A-Za-z0-9._:-], preventing log injection and header smuggling.
func ValidRequestID(raw string) bool {
	if len(raw) == 0 || len(raw) > maxRequestIDLen {
		return false
	}
	for i := 0; i < len(raw); i++ {
		b := raw[i]
		if (b >= 'a' && b <= 'z') || (b >= 'A' && b <= 'Z') || (b >= '0' && b <= '9') ||
			b == '.' || b == '_' || b == ':' || b == '-' {
			continue
		}
		return false
	}
	return true
}

// ResolveRequestID reuses an already-bound context request ID, validates a
// single caller-supplied X-Request-Id header, or generates a fresh UUIDv7.
func ResolveRequestID(r *http.Request) string {
	if existing := RequestIDFromContext(r.Context()); existing != "" {
		return existing
	}
	if values := r.Header.Values(RequestIDHeader); len(values) == 1 && ValidRequestID(values[0]) {
		return values[0]
	}
	if generated, err := id.NewV7(); err == nil {
		return generated
	}
	var fallback [16]byte
	_, _ = rand.Read(fallback[:])
	return hex.EncodeToString(fallback[:])
}

// resolveClientIPAddr extracts the client IP using the configured trusted
// proxy CIDRs. It returns an invalid netip.Addr when RemoteAddr cannot be
// parsed rather than returning a synthetic string like "unknown".
func resolveClientIPAddr(r *http.Request, trustedProxies []netip.Prefix) netip.Addr {
	remote := parsePeerAddr(r.RemoteAddr)
	if !remote.IsValid() {
		return netip.Addr{}
	}
	if len(trustedProxies) == 0 || !isTrustedProxy(remote, trustedProxies) {
		return remote
	}
	xffValues := r.Header.Values("X-Forwarded-For")
	if len(xffValues) == 0 {
		return remote
	}
	xff := strings.Join(xffValues, ",")
	if strings.TrimSpace(xff) == "" {
		return remote
	}
	parts := strings.Split(xff, ",")
	for i := len(parts) - 1; i >= 0; i-- {
		candidate, err := netip.ParseAddr(strings.TrimSpace(parts[i]))
		if err != nil || candidate.Zone() != "" {
			break
		}
		candidate = candidate.Unmap()
		if !isTrustedProxy(candidate, trustedProxies) {
			return candidate
		}
	}
	return remote
}

// boundedRoutePattern returns the matched ServeMux route template rather than
// attacker-controlled raw request paths, preventing log-cardinality abuse.
func boundedRoutePattern(r *http.Request) string {
	if r == nil || r.Pattern == "" {
		return "unknown_route"
	}
	return r.Pattern
}

func (h *Handler) logSecurityEvent(r *http.Request, eventName string, status int, code string, identity *Identity, extra ...any) {
	if h == nil || h.logger == nil {
		return
	}
	args := make([]any, 0, 16+len(extra))
	args = append(args,
		"event", eventName,
		"request_id", RequestIDFromContext(r.Context()),
		"method", r.Method,
		"route", boundedRoutePattern(r),
		"status", status,
	)
	if code != "" {
		args = append(args, "code", code)
	}
	if ip, ok := h.clientIP(r); ok {
		args = append(args, "client_ip", ip)
	}
	if identity != nil {
		args = append(args, "actor_type", identity.EffectiveActorType())
		if identity.OrganizationID != "" {
			args = append(args, "organization_id", identity.OrganizationID)
		}
		if identity.APIKeyID != "" {
			args = append(args, "api_key_id", identity.APIKeyID)
		}
		if identity.UserID != "" {
			args = append(args, "user_id", identity.UserID)
		}
	}
	args = append(args, extra...)
	if status >= 400 {
		h.logger.WarnContext(r.Context(), "security event", args...)
		return
	}
	h.logger.InfoContext(r.Context(), "security event", args...)
}
