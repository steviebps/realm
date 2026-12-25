// Package retry holds how realm retries what fails: capped, jittered backoff,
// a server's Retry-After, and failures logged without flooding the log. The Go
// SDK (package realm) and the webhooks sender share it.
package retry

import (
	"context"
	"math/rand/v2"
	"net/http"
	"strconv"
	"strings"
	"sync"
	"time"
)

const (
	// MaxAfter caps how long a server's Retry-After holds realm off, as in
	// the TypeScript SDK.
	MaxAfter = 5 * time.Minute

	// RepeatLogInterval is how often a failure that persists is logged again.
	RepeatLogInterval = 5 * time.Minute
)

// Backoff produces capped exponential delays with jitter, so many clients
// reconnecting after the same outage spread out instead of arriving at once.
type Backoff struct {
	initial, next, max time.Duration
}

// NewBackoff returns a Backoff whose first step is initial, doubling up to max.
func NewBackoff(initial, max time.Duration) *Backoff {
	initial = min(initial, max)
	return &Backoff{initial: initial, next: initial, max: max}
}

// Wait returns the next delay: a random duration in [d/2, d) for the current
// step d, which then doubles up to the cap.
func (b *Backoff) Wait() time.Duration {
	d := b.next
	b.next = min(b.next*2, b.max)
	return d/2 + rand.N(max(d-d/2, 1))
}

// Reset starts over from the first step.
func (b *Backoff) Reset() { b.next = b.initial }

// Sleep waits d, reporting false if ctx is done first.
func Sleep(ctx context.Context, d time.Duration) bool {
	t := time.NewTimer(d)
	defer t.Stop()
	select {
	case <-ctx.Done():
		return false
	case <-t.C:
		return true
	}
}

// FailureLog keeps a failure that repeats, or comes and goes, from flooding
// the log: at most one failure is logged every RepeatLogInterval, and the
// recovery from a run of failures only if one of them was logged.
type FailureLog struct {
	mu       sync.Mutex
	failures int
	// logged is when a failure was last logged, and reported whether one of
	// the current run was.
	logged   time.Time
	reported bool
}

// Fail counts a failure at now, reporting whether to log it and how many
// failures in a row there have been.
func (l *FailureLog) Fail(now time.Time) (bool, int) {
	l.mu.Lock()
	defer l.mu.Unlock()
	l.failures++
	if !l.logged.IsZero() && now.Sub(l.logged) < RepeatLogInterval {
		return false, l.failures
	}
	l.logged, l.reported = now, true
	return true, l.failures
}

// OK ends the current run of failures, returning how many there were and
// whether to log the recovery: whether any of them was logged.
func (l *FailureLog) OK() (int, bool) {
	l.mu.Lock()
	defer l.mu.Unlock()
	n, reported := l.failures, l.reported
	l.failures, l.reported = 0, false
	return n, reported
}

// After returns how long a 429 or 503 response asks clients to wait
// (its Retry-After, in seconds or as a date), up to MaxAfter.
func After(res *http.Response) time.Duration {
	if res.StatusCode != http.StatusTooManyRequests && res.StatusCode != http.StatusServiceUnavailable {
		return 0
	}
	v := strings.TrimSpace(res.Header.Get("Retry-After"))
	if v == "" {
		return 0
	}
	if secs, err := strconv.Atoi(v); err == nil {
		return time.Duration(max(min(secs, int(MaxAfter/time.Second)), 0)) * time.Second
	}
	if t, err := http.ParseTime(v); err == nil {
		return max(min(time.Until(t), MaxAfter), 0)
	}
	return 0
}
