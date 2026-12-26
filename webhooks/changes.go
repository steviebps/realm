package webhooks

import "sync"

// maxDirty bounds the paths a changes remembers one by one until they are
// taken; past it, the sender reads everything, in one scan. It also bounds
// what a server that is not the sender holds.
const maxDirty = 100

// changes are the paths changed since the sender last took them. A server
// that is not the sender collects them too, for when it becomes the sender.
type changes struct {
	// signal holds one pending signal that something changed.
	signal chan struct{}

	mu sync.Mutex
	// dirty holds the changed paths. all is set when any may have changed,
	// whatever dirty holds.
	dirty map[string]struct{}
	all   bool
}

func newChanges() *changes {
	return &changes{signal: make(chan struct{}, 1), dirty: map[string]struct{}{}}
}

func (c *changes) wake(paths ...string) {
	c.mu.Lock()
	for _, p := range paths {
		if len(c.dirty) < maxDirty {
			c.dirty[p] = struct{}{}
		} else {
			c.all = true
		}
	}
	c.mu.Unlock()
	c.notify()
}

func (c *changes) wakeAll() {
	c.mu.Lock()
	c.all = true
	c.mu.Unlock()
	c.notify()
}

func (c *changes) notify() {
	select {
	case c.signal <- struct{}{}:
	default: // a signal is pending already
	}
}

// take returns the paths that changed since it was last called, or all when
// any may have.
func (c *changes) take() (paths []string, all bool) {
	c.mu.Lock()
	defer c.mu.Unlock()
	for p := range c.dirty {
		paths = append(paths, p)
	}
	all = c.all
	c.all = false
	clear(c.dirty)
	return paths, all
}
