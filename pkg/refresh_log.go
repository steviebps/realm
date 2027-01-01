package realm

import (
	"errors"
	"io"
	"net"
	"sync"
	"time"

	"github.com/steviebps/realm/internal/retry"
)

// refreshLog decides which failures of a client's loads and streams to log.
// The two reach the same server, so a failure that both meet is logged once,
// by the first to meet it. One that lasts is logged again every
// [retry.RepeatLogInterval].
type refreshLog struct {
	mu             sync.Mutex
	loads, streams attempts
	// loadsWork says that a load has worked since streams began to fail, so
	// that a load that fails now has met something else, whatever its cause.
	loadsWork bool
	// streamOpen says that a stream is open, and silent is when one that
	// delivered nothing was last logged.
	streamOpen bool
	silent     time.Time
}

// attempts is the loads, or the streams, of a refreshLog.
type attempts struct {
	// failures is how many there have been in a row, and reported whether one
	// of them was logged, here or for the other attempts.
	failures int
	reported bool
	// logged is when a failure was last logged, and cause its failureCause.
	logged time.Time
	cause  string
}

// loadFailed counts a load that failed with err, reporting whether to log it
// and how many have failed in a row.
func (l *refreshLog) loadFailed(now time.Time, err error) (bool, int) {
	l.mu.Lock()
	defer l.mu.Unlock()
	cause := failureCause(err)
	return l.loads.fail(now, cause, !l.loadsWork && l.streams.holds(now, cause))
}

// streamFailed counts a stream that ended with err, as loadFailed does a load.
func (l *refreshLog) streamFailed(now time.Time, err error) (bool, int) {
	l.mu.Lock()
	defer l.mu.Unlock()
	if l.streams.failures == 0 {
		l.loadsWork = false
	}
	cause := failureCause(err)
	return l.streams.fail(now, cause, l.loads.holds(now, cause))
}

func (l *refreshLog) setStreamOpen(open bool) {
	l.mu.Lock()
	defer l.mu.Unlock()
	l.streamOpen = open
}

// streamSilent is called when streams have delivered nothing for a while, and
// reports whether to log that: a stream is open, so no failure says so. That
// stream's failure, if it ends with one, is then not logged, but a load's is.
func (l *refreshLog) streamSilent(now time.Time) bool {
	l.mu.Lock()
	defer l.mu.Unlock()
	if !l.streamOpen || now.Sub(l.silent) < retry.RepeatLogInterval {
		return false
	}
	l.silent = now
	l.streams.logged, l.streams.cause, l.streams.reported = now, "", true
	return true
}

// loaded records that a load worked, returning how many had failed in a row
// and whether to log that they no longer do.
func (l *refreshLog) loaded() (int, bool) {
	l.mu.Lock()
	defer l.mu.Unlock()
	l.loadsWork = true
	return l.loads.ok()
}

// delivered records that a stream delivered, which ends the failures of both,
// returning how many there were and whether to log that they ended.
func (l *refreshLog) delivered() (int, bool) {
	l.mu.Lock()
	defer l.mu.Unlock()
	loads, loadsReported := l.loads.ok()
	streams, streamsReported := l.streams.ok()
	return loads + streams, loadsReported || streamsReported
}

// fail counts a failure. known says that it was logged for the other attempts.
func (a *attempts) fail(now time.Time, cause string, known bool) (bool, int) {
	a.failures++
	if known {
		a.reported = true
		return false, a.failures
	}
	if a.recent(now) {
		return false, a.failures
	}
	a.logged, a.cause, a.reported = now, cause, true
	return true, a.failures
}

// holds reports whether the attempts are failing, and that they fail with
// cause was logged lately.
func (a *attempts) holds(now time.Time, cause string) bool {
	return a.failures > 0 && a.cause == cause && a.reported && a.recent(now)
}

func (a *attempts) recent(now time.Time) bool {
	return now.Sub(a.logged) < retry.RepeatLogInterval
}

func (a *attempts) ok() (int, bool) {
	n, reported := a.failures, a.reported
	a.failures, a.reported = 0, false
	return n, reported
}

// failureCause names what err, a load's or a stream's, is about, so that a
// failure both meet can be told from two. err's own text will not do: it says
// which of them failed, and a network error's can name the request that met
// it or the port it came from. A lost server looks different to each attempt
// (an open stream is cut or goes quiet, and the next is refused or times out),
// so all of that is one cause.
func failureCause(err error) string {
	if e, ok := errors.AsType[*statusError](err); ok {
		return e.Error()
	}
	if _, ok := errors.AsType[net.Error](err); ok || errors.Is(err, io.ErrUnexpectedEOF) || errors.Is(err, errStreamIdle) {
		return "unreachable"
	}
	for inner := errors.Unwrap(err); inner != nil; inner = errors.Unwrap(err) {
		err = inner
	}
	return err.Error()
}
