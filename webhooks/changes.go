package webhooks

import "sync"

// maxChanges bounds how many changed paths are remembered one by one until
// the sender reads their notes, by a server that is not the sender too; past
// it, the sender lists every note, in one scan.
const maxChanges = 100

// changes are the paths whose notes changed since the sender last read them.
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

func (c *changes) wake(path string) {
	c.mu.Lock()
	if len(c.dirty) < maxChanges {
		c.dirty[path] = struct{}{}
	} else {
		c.all = true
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
