package daemon

import (
	"context"
	"sync"
)

// changes tells surfaces that are watching what has changed (RFC 0007), so they ask again
// then and not on a timer. A line names what changed and carries none of it.
type changes struct {
	mu   sync.Mutex
	subs map[int]chan string
	next int
}

// say tells every watcher. One that is far behind misses a line; it is told again at the
// next change, and what it then fetches is current.
func (c *changes) say(what ...string) {
	c.mu.Lock()
	defer c.mu.Unlock()
	for _, ch := range c.subs {
		for _, w := range what {
			select {
			case ch <- w:
			default:
			}
		}
	}
}

// Watch implements control.Backend.
func (d *Daemon) Watch(context.Context) (<-chan string, func()) {
	c := &d.changed
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.subs == nil {
		c.subs = map[int]chan string{}
	}
	ch := make(chan string, 64)
	id := c.next
	c.next++
	c.subs[id] = ch
	return ch, func() {
		c.mu.Lock()
		defer c.mu.Unlock()
		delete(c.subs, id)
	}
}
