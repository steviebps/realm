package realm

import "sync"

// listeners holds the functions to call when the flags served change. Each is
// called from a goroutine of its own, so that a slow one delays neither a
// refresh nor the others. That goroutine lasts only while there are calls to
// make, so a subscription nobody ends does not keep its Realm in memory. The
// zero value has none. It is safe for concurrent use.
type listeners struct {
	mu  sync.Mutex
	all map[*listener]struct{}
}

type listener struct {
	fn func()
	// running reports that a goroutine is calling fn, and due that a change
	// came since its latest call began. The listeners' mu guards both.
	running, due bool
}

// add calls fn after each notify until remove is called.
func (l *listeners) add(fn func()) (remove func()) {
	li := &listener{fn: fn}
	l.mu.Lock()
	defer l.mu.Unlock()
	if l.all == nil {
		l.all = make(map[*listener]struct{})
	}
	l.all[li] = struct{}{}
	return func() {
		l.mu.Lock()
		defer l.mu.Unlock()
		delete(l.all, li)
		li.due = false
	}
}

// notify asks for a call of every listener, without waiting for any.
func (l *listeners) notify() {
	l.mu.Lock()
	defer l.mu.Unlock()
	for li := range l.all {
		li.due = true
		if !li.running {
			li.running = true
			go l.run(li)
		}
	}
}

func (l *listeners) run(li *listener) {
	for l.next(li) {
		li.fn()
	}
}

// next reports whether a call of li is due, and takes it.
func (l *listeners) next(li *listener) bool {
	l.mu.Lock()
	defer l.mu.Unlock()
	li.running, li.due = li.due, false
	return li.running
}
