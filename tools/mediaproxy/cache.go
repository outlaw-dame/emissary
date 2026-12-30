package mediaproxy

import (
	"container/list"
	"sync"
	"time"
)

// entry is one remembered answer: a finished picture, or a recent failure.
type entry struct {
	key     string
	result  *Result // nil for a failure
	failure error   // set for a failure
	etag    string
	expires time.Time
	size    int
}

// cache remembers finished pictures and recent failures in memory.  It is bounded by bytes and by
// count, drops the least recently used entry first, and forgets everything after its time to live.
//
// It is per process, like every in-memory cache here: another server in the pool keeps its own, and
// the worst case is one more fetch of the same picture.  Correctness never depends on it.
type cache struct {
	mutex      sync.Mutex
	items      map[string]*list.Element
	order      *list.List // front = most recently used
	bytes      int
	maxBytes   int
	maxEntries int
}

func newCache(maxBytes int, maxEntries int) *cache {
	return &cache{items: map[string]*list.Element{}, order: list.New(), maxBytes: maxBytes, maxEntries: maxEntries}
}

// get returns a live entry, or nil.  An expired entry is removed.
func (c *cache) get(key string, now time.Time) *entry {

	c.mutex.Lock()
	defer c.mutex.Unlock()

	element, ok := c.items[key]

	if !ok {
		return nil
	}

	found := element.Value.(*entry)

	if !now.Before(found.expires) {
		c.remove(element)
		return nil
	}

	c.order.MoveToFront(element)
	return found
}

// put stores an entry, then evicts until the cache is back inside its bounds.  An entry larger than the whole cache is not kept.
func (c *cache) put(item *entry) {

	if item.size > c.maxBytes {
		return
	}

	c.mutex.Lock()
	defer c.mutex.Unlock()

	if element, ok := c.items[item.key]; ok {
		c.remove(element)
	}

	c.items[item.key] = c.order.PushFront(item)
	c.bytes += item.size

	for (c.bytes > c.maxBytes || c.order.Len() > c.maxEntries) && c.order.Len() > 0 {
		c.remove(c.order.Back())
	}
}

func (c *cache) remove(element *list.Element) {
	removed := c.order.Remove(element).(*entry)
	delete(c.items, removed.key)
	c.bytes -= removed.size
}

// len returns the number of entries.
func (c *cache) len() int {
	c.mutex.Lock()
	defer c.mutex.Unlock()
	return c.order.Len()
}
