package updatefeed

import (
	"net/http"
	"strconv"
	"sync"
	"time"
)

type cachedResponse struct {
	etag string
	body []byte
}
type responseCache struct {
	mu     sync.Mutex
	values map[string]cachedResponse
	rates  map[string]time.Time
	bytes  int64
}

func newResponseCache() *responseCache {
	return &responseCache{values: map[string]cachedResponse{}, rates: map[string]time.Time{}}
}
func (c *responseCache) get(key string) (cachedResponse, bool) {
	c.mu.Lock()
	defer c.mu.Unlock()
	v, ok := c.values[key]
	return v, ok
}
func (c *responseCache) put(key, etag string, b []byte) {
	if etag == "" || len(b) > 4<<20 {
		return
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.bytes+int64(len(b)) > 32<<20 {
		c.values = map[string]cachedResponse{}
		c.bytes = 0
	}
	if old, ok := c.values[key]; ok {
		c.bytes -= int64(len(old.body))
	}
	c.values[key] = cachedResponse{etag, append([]byte{}, b...)}
	c.bytes += int64(len(b))
}
func (c *responseCache) limited(origin string) bool {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.rates[origin].After(time.Now())
}
func (c *responseCache) limit(origin string, until time.Time) {
	c.mu.Lock()
	defer c.mu.Unlock()
	if until.After(c.rates[origin]) {
		c.rates[origin] = until
	}
}
func retryDelay(h http.Header) time.Duration {
	if seconds, err := strconv.Atoi(h.Get("Retry-After")); err == nil && seconds > 0 {
		return time.Duration(seconds) * time.Second
	}
	if t, err := http.ParseTime(h.Get("Retry-After")); err == nil && t.After(time.Now()) {
		return time.Until(t)
	}
	if seconds, err := strconv.ParseInt(h.Get("X-RateLimit-Reset"), 10, 64); err == nil {
		t := time.Unix(seconds, 0)
		if t.After(time.Now()) {
			return time.Until(t)
		}
	}
	return time.Second
}
