package webhooks

import "sync"

// changes are the paths changed since the sender last read them.
type changes struct {
	// signal holds one pending signal that something changed.
	signal chan struct{}
	// max bounds how many paths are remembered one by one, by a server that
	// is not the sender too; past it, the sender reads everything.
	max int

	mu sync.Mutex
	// dirty holds the changed paths. all is set when any may have changed,
	// whatever dirty holds.
	dirty map[string]struct{}
	all   bool
}

func newChanges(max int) *changes {
	return &changes{signal: make(chan struct{}, 1), max: max, dirty: map[string]struct{}{}}
}

func (c *changes) wake(paths ...string) {
	c.mu.Lock()
	for _, p := range paths {
		if len(c.dirty) < c.max {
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

// drain calls read for each path that changed since the last drain, or
// readAll when any may have. When a call fails, it returns the error, and
// what was not read counts as changed still.
func (c *changes) drain(read func(path string) error, readAll func() error) error {
	paths, all := c.take()
	if all {
		err := readAll()
		if err != nil {
			c.wakeAll()
		}
		return err
	}
	for i, p := range paths {
		if err := read(p); err != nil {
			c.wake(paths[i:]...)
			return err
		}
	}
	return nil
}
