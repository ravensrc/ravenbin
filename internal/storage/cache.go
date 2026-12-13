package storage

import (
	"container/list"
	"hash/maphash"
	"sync"
)

const maxCacheShards = 16

// cache is a byte-bounded LRU of uncompressed payloads, split into segments to
// reduce lock contention. Every segment can hold at least one maximum-size
// paste (when the total budget allows it). Values are immutable.
type cache struct {
	seed   maphash.Seed
	shards []*lru
}

type lru struct {
	mu       sync.Mutex
	capacity int64
	used     int64
	order    *list.List // front = most recent
	items    map[string]*list.Element
}

type cacheItem struct {
	key  string
	data []byte
}

func newCache(capacity int64, maxItem int) *cache {
	n := int64(1)
	if maxItem > 0 {
		n = min(max(capacity/int64(maxItem), 1), maxCacheShards)
	}
	c := &cache{seed: maphash.MakeSeed(), shards: make([]*lru, n)}
	for i := range c.shards {
		c.shards[i] = &lru{capacity: capacity / n, order: list.New(), items: map[string]*list.Element{}}
	}
	return c
}

func (c *cache) shard(key string) *lru {
	return c.shards[maphash.String(c.seed, key)%uint64(len(c.shards))]
}

func (c *cache) fits(size int64) bool { return size <= c.shards[0].capacity }

func (c *cache) get(key string) ([]byte, bool) {
	l := c.shard(key)
	l.mu.Lock()
	defer l.mu.Unlock()
	el, ok := l.items[key]
	if !ok {
		return nil, false
	}
	l.order.MoveToFront(el)
	return el.Value.(*cacheItem).data, true
}

func (c *cache) put(key string, data []byte) {
	l := c.shard(key)
	size := int64(len(data))
	l.mu.Lock()
	defer l.mu.Unlock()
	if size > l.capacity {
		return
	}
	if _, ok := l.items[key]; ok {
		return // a key's content never changes
	}
	for l.used+size > l.capacity {
		l.drop(l.order.Back())
	}
	l.items[key] = l.order.PushFront(&cacheItem{key, data})
	l.used += size
}

func (c *cache) remove(key string) {
	l := c.shard(key)
	l.mu.Lock()
	defer l.mu.Unlock()
	if el, ok := l.items[key]; ok {
		l.drop(el)
	}
}

// drop must be called with l.mu held.
func (l *lru) drop(el *list.Element) {
	it := l.order.Remove(el).(*cacheItem)
	delete(l.items, it.key)
	l.used -= int64(len(it.data))
}

func (c *cache) usage() (bytes, entries int64) {
	for _, l := range c.shards {
		l.mu.Lock()
		bytes += l.used
		entries += int64(len(l.items))
		l.mu.Unlock()
	}
	return bytes, entries
}
