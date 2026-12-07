package management

import (
	"context"
	"crypto/rand"
	"errors"
	"io"
	"net/http"
	"net/netip"
	"net/url"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"

	"github.com/metamin44/hookflow/internal/modules/apikey"
	"github.com/metamin44/hookflow/internal/modules/audit"
	"github.com/metamin44/hookflow/internal/modules/membership"
	"github.com/metamin44/hookflow/internal/modules/session"
	"github.com/metamin44/hookflow/internal/modules/user"
	"github.com/metamin44/hookflow/internal/platform/config"
	"github.com/metamin44/hookflow/internal/platform/id"
	"github.com/metamin44/hookflow/internal/platform/observability"
	"github.com/metamin44/hookflow/internal/platform/phc"
)

const (
	prodSessionCookieName = "__Host-hookflow_session"
	devSessionCookieName  = "hookflow_session_dev"

	defaultLastSeenInterval = 60 * time.Second
)

// SessionStore is the DB capability needed by SessionAuthenticator.
type SessionStore interface {
	BeginTx(ctx context.Context, opts pgx.TxOptions) (pgx.Tx, error)
	QueryRow(ctx context.Context, sql string, args ...any) pgx.Row
	Query(ctx context.Context, sql string, args ...any) (pgx.Rows, error)
	Exec(ctx context.Context, sql string, args ...any) (pgconn.CommandTag, error)
}

// SessionConfig configures cookie flags, CORS/CSRF origins, and TTL bounds.
type SessionConfig struct {
	CookieInsecureDev bool
	AllowedOrigins    []string
	IdleTTL           time.Duration
	AbsoluteTTL       time.Duration
	MaxActive         int
}

// SessionConfigFromAPI converts config.APISession into SessionConfig.
func SessionConfigFromAPI(cfg config.APISession) SessionConfig {
	idle := cfg.IdleTTL
	if idle <= 0 {
		idle = session.DefaultIdleTTL
	}
	abs := cfg.AbsoluteTTL
	if abs < idle {
		abs = session.DefaultAbsoluteTTL
		if abs < idle {
			abs = idle
		}
	}
	maxAct := cfg.MaxActive
	if maxAct <= 0 {
		maxAct = session.DefaultMaxActivePerUser
	}
	return SessionConfig{
		CookieInsecureDev: cfg.CookieInsecureDev,
		AllowedOrigins:    cfg.AllowedOrigins,
		IdleTTL:           idle,
		AbsoluteTTL:       abs,
		MaxActive:         maxAct,
	}
}

// SessionAuthenticator handles human password verification, session cookies,
// CSRF/CORS origin checks, and live organization membership validation.
type SessionAuthenticator struct {
	db             SessionStore
	verifier       *phc.Verifier
	cfg            SessionConfig
	allowedOrigins map[string]struct{}
	lastSeen       *lastUsedThrottle
	loginLimiter   *LoginRateLimiter
	random         io.Reader
	newID          func() (string, error)
	now            func() time.Time
}

// NewSessionAuthenticator builds a fail-closed human session authenticator.
func NewSessionAuthenticator(db SessionStore, cfg SessionConfig, metrics *observability.Metrics) (*SessionAuthenticator, error) {
	if db == nil {
		return nil, errors.New("management: session database store is required")
	}
	if cfg.IdleTTL <= 0 {
		cfg.IdleTTL = session.DefaultIdleTTL
	}
	if cfg.AbsoluteTTL <= 0 {
		cfg.AbsoluteTTL = session.DefaultAbsoluteTTL
	}
	if cfg.AbsoluteTTL < cfg.IdleTTL {
		return nil, errors.New("management: session absolute TTL must be >= idle TTL")
	}
	if cfg.MaxActive <= 0 {
		cfg.MaxActive = session.DefaultMaxActivePerUser
	}
	allowed := make(map[string]struct{}, len(cfg.AllowedOrigins))
	for _, raw := range cfg.AllowedOrigins {
		if canon, ok := canonicalOrigin(raw); ok {
			allowed[canon] = struct{}{}
		}
	}
	return &SessionAuthenticator{
		db:             db,
		verifier:       phc.NewVerifier(),
		cfg:            cfg,
		allowedOrigins: allowed,
		lastSeen:       newLastUsedThrottle(defaultLastSeenInterval, defaultLastUsedMaxEntries),
		loginLimiter:   NewLoginRateLimiter(metrics),
		random:         rand.Reader,
		newID:          id.NewV7,
		now:            time.Now,
	}, nil
}

// SetClock overrides the internal clock (intended for tests).
func (sa *SessionAuthenticator) SetClock(now func() time.Time) {
	if sa == nil || now == nil {
		return
	}
	sa.now = now
	if sa.loginLimiter != nil {
		sa.loginLimiter.SetClock(now)
	}
}

// CookieName returns the active session cookie name (__Host-hookflow_session
// unless CookieInsecureDev is explicitly enabled).
func (sa *SessionAuthenticator) CookieName() string {
	if sa != nil && sa.cfg.CookieInsecureDev {
		return devSessionCookieName
	}
	return prodSessionCookieName
}

func (sa *SessionAuthenticator) sessionCookie(value string, expiresAt time.Time) *http.Cookie {
	c := &http.Cookie{ //nolint:gosec // G124: Secure is true by default and set false only when CookieInsecureDev is explicitly enabled.
		Name:     sa.CookieName(),
		Value:    value,
		Path:     "/",
		HttpOnly: true,
		Secure:   !sa.cfg.CookieInsecureDev,
		SameSite: http.SameSiteLaxMode,
	}
	if !expiresAt.IsZero() {
		c.Expires = expiresAt.UTC()
		maxAge := int(time.Until(expiresAt).Seconds())
		if sa.now != nil {
			maxAge = int(expiresAt.Sub(sa.now()).Seconds())
		}
		if maxAge < 1 {
			maxAge = 1
		}
		c.MaxAge = maxAge
	}
	return c
}

func (sa *SessionAuthenticator) clearSessionCookie() *http.Cookie {
	return &http.Cookie{ //nolint:gosec // G124: Secure is true by default and set false only when CookieInsecureDev is explicitly enabled.
		Name:     sa.CookieName(),
		Value:    "",
		Path:     "/",
		HttpOnly: true,
		Secure:   !sa.cfg.CookieInsecureDev,
		SameSite: http.SameSiteLaxMode,
		Expires:  time.Unix(0, 0).UTC(),
		MaxAge:   -1,
	}
}

// extractSessionCookie inspects request cookies strictly: rejects duplicate
// conflicting cookies or wrong-mode dev cookies.
func (sa *SessionAuthenticator) extractSessionCookie(r *http.Request) (token string, present bool, validSingle bool) {
	if sa == nil || r == nil {
		return "", false, false
	}
	wantName := sa.CookieName()
	var matched []string
	var hasOtherSessionCookie bool
	for _, c := range r.Cookies() {
		if c.Name == wantName && c.Value != "" {
			matched = append(matched, c.Value)
			continue
		}
		if (c.Name == prodSessionCookieName || c.Name == devSessionCookieName) && c.Value != "" {
			hasOtherSessionCookie = true
		}
	}
	if hasOtherSessionCookie {
		return "", true, false
	}
	if len(matched) == 0 {
		return "", false, false
	}
	if len(matched) > 1 {
		return "", true, false
	}
	return matched[0], true, true
}

func canonicalOrigin(raw string) (string, bool) {
	trimmed := strings.TrimSpace(raw)
	if trimmed == "" || trimmed == "*" || strings.EqualFold(trimmed, "null") {
		return "", false
	}
	u, err := url.Parse(trimmed)
	if err != nil || u.Host == "" || u.User != nil ||
		u.Path != "" || u.RawPath != "" || u.RawQuery != "" || u.Fragment != "" {
		return "", false
	}
	scheme := strings.ToLower(u.Scheme)
	if scheme != "http" && scheme != "https" {
		return "", false
	}
	return scheme + "://" + strings.ToLower(u.Host), true
}

// expectedSelfOrigin computes the trusted self-origin for CSRF comparison.
// Production mode unconditionally requires https:// and ignores untrusted
// X-Forwarded-Proto headers; operators must still sanitize Host at the reverse proxy.
func (sa *SessionAuthenticator) expectedSelfOrigin(r *http.Request, trustedProxies []netip.Prefix) string {
	if r == nil || r.Host == "" || strings.ContainsAny(r.Host, " \t\r\n/\\@") {
		return ""
	}
	scheme := "https"
	if r.TLS == nil && sa.cfg.CookieInsecureDev {
		scheme = "http"
		if len(trustedProxies) > 0 {
			remote := parsePeerAddr(r.RemoteAddr)
			if remote.IsValid() && isTrustedProxy(remote, trustedProxies) &&
				strings.EqualFold(strings.TrimSpace(r.Header.Get("X-Forwarded-Proto")), "https") {
				scheme = "https"
			}
		}
	}
	return scheme + "://" + strings.ToLower(r.Host)
}

func (sa *SessionAuthenticator) isOriginAllowed(origin string, r *http.Request, trustedProxies []netip.Prefix) bool {
	if _, ok := sa.allowedOrigins[origin]; ok {
		return true
	}
	self := sa.expectedSelfOrigin(r, trustedProxies)
	return self != "" && origin == self
}

// validateCSRF enforces Origin + Sec-Fetch-Site checks on unsafe cookie requests.
// Sec-Fetch-Site alone is never treated as sufficient.
func (sa *SessionAuthenticator) validateCSRF(r *http.Request, trustedProxies []netip.Prefix) *HTTPError {
	switch r.Method {
	case http.MethodGet, http.MethodHead, http.MethodOptions:
		return nil
	}
	origins := r.Header.Values("Origin")
	if len(origins) == 0 {
		return forbidden("csrf_origin_required", "Origin header is required for cookie-authenticated unsafe requests")
	}
	if len(origins) > 1 {
		return forbidden("csrf_origin_forbidden", "Origin header must not be duplicated")
	}
	origin, ok := canonicalOrigin(origins[0])
	if !ok {
		return forbidden("csrf_origin_forbidden", "Origin header is invalid or untrusted")
	}
	sfs := strings.ToLower(strings.TrimSpace(r.Header.Get("Sec-Fetch-Site")))
	if sfs == "cross-site" {
		if _, explicit := sa.allowedOrigins[origin]; !explicit {
			return forbidden("csrf_origin_forbidden", "cross-site request origin is not allowlisted")
		}
		return nil
	}
	if !sa.isOriginAllowed(origin, r, trustedProxies) {
		return forbidden("csrf_origin_forbidden", "Origin is not trusted")
	}
	return nil
}

// validateOptionalLoginOrigin rejects untrusted or cross-site browser origins
// on unauthenticated POST /v1/auth/login while allowing non-browser API calls
// that carry neither Origin nor Sec-Fetch-Site.
func (sa *SessionAuthenticator) validateOptionalLoginOrigin(r *http.Request, trustedProxies []netip.Prefix) *HTTPError {
	origins := r.Header.Values("Origin")
	sfs := strings.ToLower(strings.TrimSpace(r.Header.Get("Sec-Fetch-Site")))
	if len(origins) == 0 {
		if sfs == "cross-site" || sfs == "same-site" || sfs == "same-origin" {
			return forbidden("csrf_origin_required", "Origin header is required when Sec-Fetch-Site is present")
		}
		return nil
	}
	if len(origins) > 1 {
		return forbidden("csrf_origin_forbidden", "Origin header must not be duplicated")
	}
	origin, ok := canonicalOrigin(origins[0])
	if !ok {
		return forbidden("csrf_origin_forbidden", "Origin header is invalid or untrusted")
	}
	if sfs == "cross-site" {
		if _, explicit := sa.allowedOrigins[origin]; !explicit {
			return forbidden("csrf_origin_forbidden", "cross-site request origin is not allowlisted")
		}
		return nil
	}
	if !sa.isOriginAllowed(origin, r, trustedProxies) {
		return forbidden("csrf_origin_forbidden", "Origin is not trusted")
	}
	return nil
}

// applyCORS writes explicit allowlisted CORS headers without ever emitting '*'.
func (sa *SessionAuthenticator) applyCORS(w http.ResponseWriter, r *http.Request) (handledPreflight bool) {
	if sa == nil || len(sa.allowedOrigins) == 0 {
		return false
	}
	raw := r.Header.Get("Origin")
	if raw == "" {
		return false
	}
	origin, ok := canonicalOrigin(raw)
	if !ok {
		return false
	}
	if _, allowed := sa.allowedOrigins[origin]; !allowed {
		return false
	}
	w.Header().Add("Vary", "Origin")
	w.Header().Set("Access-Control-Allow-Origin", origin)
	w.Header().Set("Access-Control-Allow-Credentials", "true")
	if r.Method == http.MethodOptions && r.Header.Get("Access-Control-Request-Method") != "" {
		w.Header().Set("Access-Control-Allow-Methods", "GET, POST, PUT, PATCH, DELETE, OPTIONS")
		w.Header().Set("Access-Control-Allow-Headers", "Authorization, Content-Type, Idempotency-Key, If-Match, X-Request-Id")
		w.Header().Set("Access-Control-Max-Age", "600")
		w.WriteHeader(http.StatusNoContent)
		return true
	}
	return false
}

// AuthenticatedHuman carries the verified human identity and active session.
type AuthenticatedHuman struct {
	Session  session.AuthRecord
	Identity Identity
	Scopes   apikey.Set
	Perms    HumanPermissions
}

// AuthenticateSession validates the session cookie, expiry, revocation, user
// status, and optional organization membership cleanly (fail-closed).
func (sa *SessionAuthenticator) AuthenticateSession(
	ctx context.Context,
	r *http.Request,
	trustedProxies []netip.Prefix,
	pathOrgID string,
	requireOrg bool,
) (AuthenticatedHuman, *HTTPError) {
	if sa == nil {
		return AuthenticatedHuman{}, unauthorizedSession("session_auth_unavailable", "human session authentication is not configured")
	}
	rawToken, present, validSingle := sa.extractSessionCookie(r)
	if !present {
		return AuthenticatedHuman{}, unauthorizedSession("session_required", "a valid human session is required")
	}
	if !validSingle {
		return AuthenticatedHuman{}, unauthorizedSession("invalid_session", "a valid human session cookie is required")
	}
	if csrfErr := sa.validateCSRF(r, trustedProxies); csrfErr != nil {
		return AuthenticatedHuman{}, csrfErr
	}
	hash, err := session.ValidateToken(rawToken)
	if err != nil {
		return AuthenticatedHuman{}, unauthorizedSession("invalid_session", "session credential is invalid or expired")
	}
	rec, err := session.FindForAuthByHash(ctx, sa.db, hash)
	if errors.Is(err, session.ErrNotFound) {
		return AuthenticatedHuman{}, unauthorizedSession("invalid_session", "session credential is invalid or expired")
	}
	if err != nil {
		return AuthenticatedHuman{}, internalError()
	}
	now := sa.now().UTC()
	if rec.RevokedAt != nil || !rec.IdleExpiresAt.After(now) || !rec.AbsoluteExpiresAt.After(now) {
		return AuthenticatedHuman{}, unauthorizedSession("invalid_session", "session credential is invalid or expired")
	}
	if rec.UserStatus != user.StatusActive {
		return AuthenticatedHuman{}, unauthorizedSession("invalid_session", "session credential is invalid or expired")
	}

	ident := Identity{
		ActorType: audit.ActorUser,
		UserID:    rec.UserID,
		SessionID: rec.ID,
	}
	var scopes apikey.Set
	var perms HumanPermissions

	targetOrg := pathOrgID
	if targetOrg != "" {
		if !canonicalUUID(targetOrg) {
			return AuthenticatedHuman{}, notFound()
		}
		m, err := membership.FindAuthMembership(ctx, sa.db, targetOrg, rec.UserID)
		if errors.Is(err, membership.ErrNotFound) {
			return AuthenticatedHuman{}, notFound()
		}
		if err != nil {
			return AuthenticatedHuman{}, internalError()
		}
		ident.OrganizationID = m.OrganizationID
		ident.OrganizationStatus = m.OrganizationStatus
		ident.Role = m.Role
		scopes, _, perms = RolePolicy(m.Role)
	} else if requireOrg {
		if rec.ActiveOrganizationID == nil || *rec.ActiveOrganizationID == "" {
			return AuthenticatedHuman{}, forbidden("no_active_organization", "select an active organization before accessing this resource")
		}
		m, err := membership.FindAuthMembership(ctx, sa.db, *rec.ActiveOrganizationID, rec.UserID)
		if errors.Is(err, membership.ErrNotFound) {
			return AuthenticatedHuman{}, forbidden("no_active_organization", "active organization membership is no longer valid")
		}
		if err != nil {
			return AuthenticatedHuman{}, internalError()
		}
		ident.OrganizationID = m.OrganizationID
		ident.OrganizationStatus = m.OrganizationStatus
		ident.Role = m.Role
		scopes, _, perms = RolePolicy(m.Role)
	}

	sa.touchSessionLastSeen(ctx, rec.ID, now)
	return AuthenticatedHuman{
		Session:  rec,
		Identity: ident,
		Scopes:   scopes,
		Perms:    perms,
	}, nil
}

func (sa *SessionAuthenticator) touchSessionLastSeen(ctx context.Context, sessionID string, now time.Time) {
	if sa == nil || sa.lastSeen == nil || sessionID == "" {
		return
	}
	if !sa.lastSeen.allow(sessionID, now) {
		return
	}
	touchCtx, cancel := context.WithTimeout(ctx, lastUsedTouchTimeout)
	defer cancel()
	_ = session.TouchLastSeen(touchCtx, sa.db, sessionID, sa.lastSeen.interval, sa.cfg.IdleTTL)
}
