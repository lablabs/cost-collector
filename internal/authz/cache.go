package authz

import (
	"container/list"
	"crypto/sha256"
	"slices"
	"strconv"
	"sync"
	"time"

	authzv1 "github.com/lablabs/cost-collector/gen/go/cost/authz/v1"
	"github.com/lablabs/cost-collector/internal/identity"
)

const defaultCacheSize = 10000

type cacheKey [sha256.Size]byte

// cacheEntry is one kept decision: a principal or a deny.
type cacheEntry struct {
	key       cacheKey
	principal identity.Principal
	denied    bool
	end       time.Time
}

// cache is a bounded LRU of authorizer decisions. It never calls out while it holds its lock.
type cache struct {
	size int

	mu    sync.Mutex
	ll    *list.List
	items map[cacheKey]*list.Element
}

func newCache(size int) *cache {
	if size <= 0 {
		size = defaultCacheSize
	}
	return &cache{size: size, ll: list.New(), items: make(map[cacheKey]*list.Element)}
}

// keyOf returns sha256(token || 0x00 || api || 0x00 || transport).
func keyOf(token string, api authzv1.Api, tr authzv1.Transport) cacheKey {
	h := sha256.New()
	h.Write([]byte(token))
	h.Write([]byte{0})
	h.Write([]byte(strconv.Itoa(int(api))))
	h.Write([]byte{0})
	h.Write([]byte(strconv.Itoa(int(tr))))
	var k cacheKey
	copy(k[:], h.Sum(nil))
	return k
}

// get returns the entry for k when it is still valid at now.
func (c *cache) get(k cacheKey, now time.Time) (cacheEntry, bool) {
	c.mu.Lock()
	defer c.mu.Unlock()
	el, ok := c.items[k]
	if !ok {
		return cacheEntry{}, false
	}
	e := el.Value.(*cacheEntry)
	if !now.Before(e.end) {
		c.ll.Remove(el)
		delete(c.items, k)
		return cacheEntry{}, false
	}
	c.ll.MoveToFront(el)
	out := *e
	out.principal.TenantIDs = slices.Clone(e.principal.TenantIDs)
	return out, true
}

// put stores e and removes the least recently used entry when the cache is full.
func (c *cache) put(e cacheEntry) {
	e.principal.TenantIDs = slices.Clone(e.principal.TenantIDs)
	c.mu.Lock()
	defer c.mu.Unlock()
	if el, ok := c.items[e.key]; ok {
		*el.Value.(*cacheEntry) = e
		c.ll.MoveToFront(el)
		return
	}
	c.items[e.key] = c.ll.PushFront(&e)
	for c.ll.Len() > c.size {
		old := c.ll.Back()
		c.ll.Remove(old)
		delete(c.items, old.Value.(*cacheEntry).key)
	}
}

// cacheLife returns min(ttl, maxTTL, expiresAt − now); a zero expiresAt means no end.
func cacheLife(ttl, maxTTL time.Duration, expiresAt, now time.Time) time.Duration {
	life := min(ttl, maxTTL)
	if !expiresAt.IsZero() {
		life = min(life, expiresAt.Sub(now))
	}
	return life
}
