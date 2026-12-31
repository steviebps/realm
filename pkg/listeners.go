package realm

import "sync"

// listeners holds the functions to call when the flags served change, each
// of which a goroutine of its own calls, so that a slow one delays neither a
// refresh nor the others. The zero value has none. It is safe for concurrent
// use.
type listeners struct {
	mu sync.Mutex
	// calls holds a channel for each listener. It has room for one call to
	// come, which stands for every change since the call under way began.
	calls map[chan struct{}]struct{}
}

// add calls fn after each notify until remove is called, which ends its
// goroutine.
func (l *listeners) add(fn func()) (remove func()) {
	calls := make(chan struct{}, 1)
	l.mu.Lock()
	defer l.mu.Unlock()
	if l.calls == nil {
		l.calls = make(map[chan struct{}]struct{})
	}
	l.calls[calls] = struct{}{}
	go func() {
		for range calls {
			fn()
		}
	}()
	return func() { l.remove(calls) }
}

func (l *listeners) remove(calls chan struct{}) {
	l.mu.Lock()
	defer l.mu.Unlock()
	if _, ok := l.calls[calls]; !ok {
		return
	}
	delete(l.calls, calls)
	select {
	case <-calls: // a closed channel would still deliver the call to come
	default:
	}
	close(calls)
}

// notify asks for a call of every listener, without waiting for any.
func (l *listeners) notify() {
	l.mu.Lock()
	defer l.mu.Unlock()
	for calls := range l.calls {
		select {
		case calls <- struct{}{}:
		default: // the call to come will see this change too
		}
	}
}
