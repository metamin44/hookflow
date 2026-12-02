package management

import (
	"container/list"
	"context"
	"errors"
	"strings"
	"sync"
	"time"

	"github.com/metamin44/hookflow/internal/modules/apikey"
)

const (
	defaultLastUsedInterval   = 60 * time.Second
	defaultLastUsedMaxEntries = 4096
	lastUsedTouchTimeout      = time.Second
)

type lastUsedEntry struct {
	keyID  string
	seenAt time.Time
}

type lastUsedThrottle struct {
	mu         sync.Mutex
	interval   time.Duration
	maxEntries int
	entries    map[string]*list.Element
	lru        *list.List
}

func newLastUsedThrottle(interval time.Duration, maxEntries int) *lastUsedThrottle {
	if interval <= 0 {
		return nil
	}
	if maxEntries <= 0 {
		maxEntries = defaultLastUsedMaxEntries
	}
	return &lastUsedThrottle{
		interval:   interval,
		maxEntries: maxEntries,
		entries:    make(map[string]*list.Element),
		lru:        list.New(),
	}
}

func (t *lastUsedThrottle) allow(keyID string, now time.Time) bool {
	if t == nil || keyID == "" {
		return false
	}
	t.mu.Lock()
	defer t.mu.Unlock()

	if elem, ok := t.entries[keyID]; ok {
		entry := elem.Value.(*lastUsedEntry)
		if now.Sub(entry.seenAt) < t.interval {
			t.lru.MoveToFront(elem)
			return false
		}
		entry.seenAt = now
		t.lru.MoveToFront(elem)
		return true
	}
	for len(t.entries) >= t.maxEntries {
		oldest := t.lru.Back()
		if oldest == nil {
			break
		}
		t.lru.Remove(oldest)
		delete(t.entries, oldest.Value.(*lastUsedEntry).keyID)
	}
	entry := &lastUsedEntry{keyID: keyID, seenAt: now}
	t.entries[keyID] = t.lru.PushFront(entry)
	return true
}

// Authenticator resolves a Bearer API key to a verified tenant identity.
// It deliberately performs one Argon2id derivation for unknown prefixes and
// for rejected keys so response timing does not reveal key existence.
// Positive caching is disabled by default (zero cache) and must be explicitly
// opted into via EnablePositiveCache with a TTL <= 30s.
type Authenticator struct {
	keys     apikey.Querier
	verifier *apikey.Verifier
	cache    *positiveAuthCache
	lastUsed *lastUsedThrottle
	now      func() time.Time
}

// NewAuthenticator builds the authentication boundary with zero caching by default
// and a bounded 60-second per-key last_used_at write throttle.
func NewAuthenticator(keys apikey.Querier, verifier *apikey.Verifier) (*Authenticator, error) {
	if keys == nil {
		return nil, errors.New("management: api key store is required")
	}
	if verifier == nil {
		return nil, errors.New("management: api key verifier is required")
	}
	return &Authenticator{
		keys:     keys,
		verifier: verifier,
		lastUsed: newLastUsedThrottle(defaultLastUsedInterval, defaultLastUsedMaxEntries),
		now:      time.Now,
	}, nil
}

// SetLastUsedThrottle overrides the in-memory last_used_at throttle bounds.
// Passing interval <= 0 disables in-process last_used_at updates.
func (a *Authenticator) SetLastUsedThrottle(interval time.Duration, maxEntries int) {
	a.lastUsed = newLastUsedThrottle(interval, maxEntries)
}

func (a *Authenticator) recordLastUsed(ctx context.Context, organizationID, keyID string, now time.Time) {
	if a == nil || a.lastUsed == nil || organizationID == "" || keyID == "" {
		return
	}
	exec, ok := a.keys.(apikey.Execer)
	if !ok {
		return
	}
	if !a.lastUsed.allow(keyID, now) {
		return
	}
	touchCtx, cancel := context.WithTimeout(ctx, lastUsedTouchTimeout)
	defer cancel()
	_ = apikey.TouchLastUsed(touchCtx, exec, organizationID, keyID, a.lastUsed.interval)
}

// EnablePositiveCache enables the explicitly opt-in, bounded, HMAC-keyed
// positive auth cache for ttl (0 disables; > 30s is rejected fail-closed).
func (a *Authenticator) EnablePositiveCache(ttl time.Duration) error {
	if ttl <= 0 {
		a.cache = nil
		return nil
	}
	cache, err := newPositiveAuthCache(ttl, defaultAuthCacheMaxEntries, nil)
	if err != nil {
		return err
	}
	a.cache = cache
	return nil
}

// EvictKey immediately removes any locally cached positive authentication
// entries for (organizationID, keyID). Cross-replica caching still adheres
// to the bounded <= 30s positive-cache TTL.
func (a *Authenticator) EvictKey(organizationID, keyID string) {
	if a == nil || a.cache == nil {
		return
	}
	a.cache.evictKey(organizationID, keyID)
}

// Authenticate verifies the Authorization header and returns the tenant
// identity plus its effective scopes. Organization state is reported to the
// caller; suspended and archived organizations authenticate so that their
// read-only operations keep working, and writes are enforced per operation.
func (a *Authenticator) Authenticate(ctx context.Context, authorization string) (Identity, apikey.Set, error) {
	token, ok := bearerToken(authorization)
	if !ok {
		return Identity{}, apikey.Set{}, unauthorized("invalid_api_key", "a valid Bearer API key is required")
	}
	now := a.now()
	if identity, scopes, hit := a.cache.get(token, now); hit {
		a.recordLastUsed(ctx, identity.OrganizationID, identity.APIKeyID, now)
		return identity, scopes, nil
	}
	prefix, err := apikey.ParseToken(token)
	if err != nil {
		_ = a.verifier.DummyVerify(ctx, probeToken(token))
		return Identity{}, apikey.Set{}, unauthorized("invalid_api_key", "a valid Bearer API key is required")
	}
	record, err := apikey.FindForAuth(ctx, a.keys, prefix)
	if errors.Is(err, apikey.ErrNotFound) {
		_ = a.verifier.DummyVerify(ctx, probeToken(token))
		return Identity{}, apikey.Set{}, unauthorized("invalid_api_key", "a valid Bearer API key is required")
	}
	if err != nil {
		return Identity{}, apikey.Set{}, err
	}
	// Revoked and expired rows still pay one full derivation before rejection.
	if err := a.verifier.Verify(ctx, token, record.SecretHash); err != nil {
		if errors.Is(err, apikey.ErrMismatch) || errors.Is(err, apikey.ErrInvalidVerifier) {
			return Identity{}, apikey.Set{}, unauthorized("invalid_api_key", "a valid Bearer API key is required")
		}
		return Identity{}, apikey.Set{}, err
	}
	if record.RevokedAt != nil {
		return Identity{}, apikey.Set{}, unauthorized("invalid_api_key", "a valid Bearer API key is required")
	}
	if record.ExpiresAt != nil && !record.ExpiresAt.After(now) {
		return Identity{}, apikey.Set{}, unauthorized("invalid_api_key", "a valid Bearer API key is required")
	}
	identity := Identity{
		APIKeyID:           record.ID,
		OrganizationID:     record.OrganizationID,
		OrganizationStatus: record.OrganizationStatus,
	}
	// Parse persisted scopes fail-closed: unknown-only persisted rows never
	// escalate to events:write and resolve to zero privileges.
	scopes := apikey.Parse(record.Scopes)
	a.cache.set(token, identity, scopes, now, record.ExpiresAt)
	a.recordLastUsed(ctx, identity.OrganizationID, identity.APIKeyID, now)
	return identity, scopes, nil
}

func bearerToken(authorization string) (string, bool) {
	const scheme = "bearer "
	if len(authorization) <= len(scheme) || !strings.EqualFold(authorization[:len(scheme)], scheme) {
		return "", false
	}
	token := authorization[len(scheme):]
	if strings.ContainsAny(token, " \t") {
		return "", false
	}
	return token, true
}

// probeToken bounds the dummy-derivation input so an oversized header cannot
// amplify work; it stays deterministic for a given oversized token.
func probeToken(token string) string {
	if len(token) > apikey.MaxPHCLength {
		return token[:apikey.MaxPHCLength]
	}
	return token
}
