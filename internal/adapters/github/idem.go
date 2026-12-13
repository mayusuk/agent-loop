package github

import (
	"sync"
	"time"
)

// madeCache remembers what this process wrote under an idempotency key.
// GitHub's list endpoints are eventually consistent: an issue, comment or
// pull request created a moment ago can be missing from a list, so a retry
// that finds nothing by listing could write a second copy. Single reads by
// number are consistent, and the cache holds the number (work plan #323 D1).
type madeCache[V any] struct {
	mu sync.Mutex
	m  map[string]made[V]
}

const (
	madeMax  = 1024
	madeKeep = time.Hour
)

type made[V any] struct {
	v  V
	at time.Time // when GitHub says it was created
}

func (c *madeCache[V]) put(k string, v V, at time.Time) {
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.m == nil {
		c.m = map[string]made[V]{}
	}
	// Bound the cache in a long-running worker: GitHub's list lag is
	// seconds, so once it is large, drop what is an hour older than this.
	if len(c.m) >= madeMax {
		for k, e := range c.m {
			if at.Sub(e.at) > madeKeep {
				delete(c.m, k)
			}
		}
	}
	c.m[k] = made[V]{v: v, at: at}
}

// get returns what was written under k, unless it was created before since
// (a zero since matches everything).
func (c *madeCache[V]) get(k string, since time.Time) (V, bool) {
	c.mu.Lock()
	defer c.mu.Unlock()
	e, ok := c.m[k]
	if !ok || e.at.Before(since.Truncate(time.Second)) {
		var zero V
		return zero, false
	}
	return e.v, true
}
