package management

import (
	"container/list"
	"crypto/hmac"
	"crypto/rand"
	"crypto/sha256"
	"errors"
	"fmt"
	"io"
	"sync"
	"time"

	"github.com/metamin44/hookflow/internal/modules/apikey"
	"github.com/metamin44/hookflow/internal/platform/config"
)

const defaultAuthCacheMaxEntries = 4096

type authCacheEntry struct {
	key       [sha256.Size]byte
	identity  Identity
	scopes    apikey.Set
	expiresAt time.Time
}

// positiveAuthCache is an explicitly opt-in, bounded, HMAC-SHA256-keyed cache
// for positively verified API-key identities (OD-P14-08).
//
// Zero cache is the default (TTL == 0). When enabled with 0 < TTL <= 30s,
// revoking or suspending an API key may take up to TTL (never exceeding 30s)
// to take effect on cached positive tokens. Raw tokens and PHC verifiers are
// never stored; keys are keyed with a per-process ephemeral 32-byte random key.
type positiveAuthCache struct {
	mu         sync.Mutex
	key        [32]byte
	ttl        time.Duration
	maxEntries int
	entries    map[[sha256.Size]byte]*list.Element
	lru        *list.List
}

func newPositiveAuthCache(ttl time.Duration, maxEntries int, random io.Reader) (*positiveAuthCache, error) {
	if ttl <= 0 {
		return nil, nil
	}
	if ttl > config.MaxAPIAuthCacheTTL {
		return nil, fmt.Errorf("management: auth cache TTL must not exceed %s", config.MaxAPIAuthCacheTTL)
	}
	if maxEntries <= 0 {
		maxEntries = defaultAuthCacheMaxEntries
	}
	if random == nil {
		random = rand.Reader
	}
	c := &positiveAuthCache{
		ttl:        ttl,
		maxEntries: maxEntries,
		entries:    make(map[[sha256.Size]byte]*list.Element),
		lru:        list.New(),
	}
	if _, err := io.ReadFull(random, c.key[:]); err != nil {
		return nil, errors.New("management: failed to initialize auth cache HMAC key")
	}
	return c, nil
}

func (c *positiveAuthCache) hashToken(token string) [sha256.Size]byte {
	mac := hmac.New(sha256.New, c.key[:])
	_, _ = mac.Write([]byte(token))
	var out [sha256.Size]byte
	copy(out[:], mac.Sum(nil))
	return out
}

func (c *positiveAuthCache) get(token string, now time.Time) (Identity, apikey.Set, bool) {
	if c == nil {
		return Identity{}, apikey.Set{}, false
	}
	digest := c.hashToken(token)
	c.mu.Lock()
	defer c.mu.Unlock()

	elem, ok := c.entries[digest]
	if !ok {
		return Identity{}, apikey.Set{}, false
	}
	entry := elem.Value.(*authCacheEntry)
	if !entry.expiresAt.After(now) {
		c.lru.Remove(elem)
		delete(c.entries, digest)
		return Identity{}, apikey.Set{}, false
	}
	c.lru.MoveToFront(elem)
	return entry.identity, entry.scopes, true
}

func (c *positiveAuthCache) set(token string, identity Identity, scopes apikey.Set, now time.Time, keyExpiresAt *time.Time) {
	if c == nil {
		return
	}
	exp := now.Add(c.ttl)
	if keyExpiresAt != nil && keyExpiresAt.Before(exp) {
		exp = *keyExpiresAt
	}
	if !exp.After(now) {
		return
	}
	digest := c.hashToken(token)
	c.mu.Lock()
	defer c.mu.Unlock()

	if elem, ok := c.entries[digest]; ok {
		entry := elem.Value.(*authCacheEntry)
		entry.identity = identity
		entry.scopes = scopes
		entry.expiresAt = exp
		c.lru.MoveToFront(elem)
		return
	}
	for len(c.entries) >= c.maxEntries {
		oldest := c.lru.Back()
		if oldest == nil {
			break
		}
		c.lru.Remove(oldest)
		delete(c.entries, oldest.Value.(*authCacheEntry).key)
	}
	entry := &authCacheEntry{
		key:       digest,
		identity:  identity,
		scopes:    scopes,
		expiresAt: exp,
	}
	c.entries[digest] = c.lru.PushFront(entry)
}

// evictKey immediately removes all local positive-cache entries belonging to
// (organizationID, keyID).
func (c *positiveAuthCache) evictKey(organizationID, keyID string) {
	if c == nil || organizationID == "" || keyID == "" {
		return
	}
	c.mu.Lock()
	defer c.mu.Unlock()

	for elem := c.lru.Front(); elem != nil; {
		next := elem.Next()
		entry := elem.Value.(*authCacheEntry)
		if entry.identity.OrganizationID == organizationID && entry.identity.APIKeyID == keyID {
			c.lru.Remove(elem)
			delete(c.entries, entry.key)
		}
		elem = next
	}
}
