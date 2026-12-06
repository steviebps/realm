package realm

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"math/rand/v2"
	"net/http"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/steviebps/realm/api"
	"go.opentelemetry.io/otel"
	"go.opentelemetry.io/otel/attribute"
	"go.opentelemetry.io/otel/codes"
	"go.opentelemetry.io/otel/metric"
	"go.opentelemetry.io/otel/trace"
)

var refreshes, _ = otel.Meter("github.com/steviebps/realm").Int64Counter(
	"realm.sdk.refreshes",
	metric.WithDescription("Chamber loads by the SDK (Start and polling), by result."),
	metric.WithUnit("{refresh}"))

const (
	// maxRetryBackoff caps the backoff after transient failures.
	maxRetryBackoff = 30 * time.Second

	// slowRetryBackoff is the first wait, doubling up to maxSlowRetryBackoff,
	// after the server refuses realm's key (401, 403) or has no chamber at
	// its path (404), which retrying soon will not fix.
	slowRetryBackoff    = time.Minute
	maxSlowRetryBackoff = 5 * time.Minute

	// maxRetryAfter caps how long a server's Retry-After holds realm off, as
	// in the TypeScript SDK.
	maxRetryAfter = 5 * time.Minute

	// maxChamberBytes bounds a chamber read from the server, polled or
	// streamed, and each view a subtree stream sends (maxSubtreeBytes bounds
	// a subtree read). Like maxSubtreeBytes, it bounds decoded bytes, after
	// the HTTP client decompresses a gzipped response.
	maxChamberBytes = 16 << 20

	// maxErrorBytes bounds the error response realm reads.
	maxErrorBytes = 64 << 10

	// streamFailuresBeforePolling is how many stream attempts in a row may
	// deliver nothing before realm also polls (see streamDownAfter).
	streamFailuresBeforePolling = 3

	// repeatLogInterval is how often a failure that persists is logged again.
	repeatLogInterval = 5 * time.Minute
)

var (
	// retryBackoff is the first wait before retrying after a transient
	// failure; it doubles up to maxRetryBackoff.
	retryBackoff = time.Second

	// streamIdleTimeout is how long a stream may go without receiving
	// anything (the server sends a heartbeat every 30 seconds) before it is
	// considered dead and reopened. It catches connections silently dropped
	// by a proxy or NAT, which would otherwise leave the snapshot stale
	// indefinitely.
	streamIdleTimeout = 75 * time.Second

	// streamDownAfter is how long the stream may deliver nothing (no stream
	// open with the chamber) before realm also polls.
	streamDownAfter = time.Minute

	// streamRetryAfterFallback is how often realm tries the stream again
	// after the server answered a watch with a chamber (it does not stream).
	streamRetryAfterFallback = 5 * time.Minute
)

var (
	// errStreamClosed reports a stream the server ended, as it does
	// routinely (streams have a maximum lifetime) and on shutdown.
	errStreamClosed = errors.New("stream closed by the server")

	// errStreamIdle reports a stream closed for receiving nothing for
	// streamIdleTimeout.
	errStreamIdle = errors.New("no data or heartbeat received; the connection is presumed dead")

	// errNotStreaming reports a server that answered a watch with the
	// chamber itself: it predates streaming.
	errNotStreaming = errors.New("the server does not stream")

	// errNotChamber reports a payload that is not a chamber.
	errNotChamber = errors.New(`not a chamber: expected a JSON object with "rules"`)
)

// backoff produces capped exponential delays with jitter, so many clients
// reconnecting after the same outage spread out instead of arriving at once.
type backoff struct {
	initial, next, max time.Duration
}

func newBackoff(initial, max time.Duration) *backoff {
	initial = min(initial, max)
	return &backoff{initial: initial, next: initial, max: max}
}

// wait returns the next delay: a random duration in [d/2, d) for the current
// step d, which then doubles up to the cap.
func (b *backoff) wait() time.Duration {
	d := b.next
	b.next = min(b.next*2, b.max)
	return d/2 + rand.N(max(d-d/2, 1))
}

func (b *backoff) reset() { b.next = b.initial }

// retryPolicy chooses how long to wait before retrying after a failure.
type retryPolicy struct {
	// fast backs off from transient failures: a second, doubling to its cap.
	fast *backoff
	// slow backs off from a refused key or a missing chamber: minutes.
	slow *backoff
}

func newRetryPolicy(max time.Duration) *retryPolicy {
	return &retryPolicy{
		fast: newBackoff(retryBackoff, max),
		slow: newBackoff(slowRetryBackoff, maxSlowRetryBackoff),
	}
}

// delay returns how long to wait before retrying after err: the slow
// backoff after a failure retryClass calls slow, else the fast backoff, and
// never less than its Retry-After.
func (p *retryPolicy) delay(err error) time.Duration {
	slow, retryAfter := retryClass(err)
	if slow {
		return p.slow.wait()
	}
	return max(p.fast.wait(), retryAfter)
}

// retryClass says how a failure is retried: slowly (minutes) after a 401,
// 403, or 404, or a server that does not serve subtrees, which waiting
// seconds would not fix; and no sooner than what a 429's or 503's
// Retry-After asks for.
func retryClass(err error) (slow bool, retryAfter time.Duration) {
	if errors.Is(err, errNotSubtree) {
		return true, 0
	}
	var se *statusError
	if !errors.As(err, &se) {
		return false, 0
	}
	return se.permanent(), se.retryAfter
}

func (p *retryPolicy) reset() {
	p.fast.reset()
	p.slow.reset()
}

// holdOff is the least a poll that failed with err waits before polling
// again (see retryClass).
func holdOff(err error) time.Duration {
	if slow, retryAfter := retryClass(err); !slow {
		return retryAfter
	}
	return slowRetryBackoff
}

// jitter spreads a fixed interval by up to ±10%.
func jitter(d time.Duration) time.Duration {
	spread := d / 5
	if spread <= 0 {
		return d
	}
	return d - spread/2 + rand.N(spread)
}

// sleep waits for d or until ctx is done, reporting whether d elapsed.
func sleep(ctx context.Context, d time.Duration) bool {
	t := time.NewTimer(d)
	defer t.Stop()
	select {
	case <-ctx.Done():
		return false
	case <-t.C:
		return true
	}
}

// failureLog keeps a failure that repeats, or comes and goes, from flooding
// the log: at most one failure is logged every repeatLogInterval, and the
// recovery from a run of failures only if one of them was logged.
type failureLog struct {
	mu sync.Mutex
	// failures counts the current run of failures.
	failures int
	// logged is when a failure was last logged, and reported whether one of
	// the current run was.
	logged   time.Time
	reported bool
}

// fail counts a failure at now, reporting whether to log it and how many
// failures in a row there have been.
func (l *failureLog) fail(now time.Time) (bool, int) {
	l.mu.Lock()
	defer l.mu.Unlock()
	l.failures++
	if !l.logged.IsZero() && now.Sub(l.logged) < repeatLogInterval {
		return false, l.failures
	}
	l.logged, l.reported = now, true
	return true, l.failures
}

// ok ends a run of failures, returning how many there were and whether to
// log the recovery (one of them was logged).
func (l *failureLog) ok() (int, bool) {
	l.mu.Lock()
	defer l.mu.Unlock()
	n, reported := l.failures, l.reported
	l.failures, l.reported = 0, false
	return n, reported
}

// load fetches the chamber (or, with a template, the subtree) and applies
// it, unless a newer one arrived while it was being fetched. Failures are
// logged, rate-limited.
func (rlm *Realm) load(ctx context.Context) error {
	err := rlm.snap.fetch(ctx, rlm.snapshotVersion())
	if err != nil {
		if !errors.Is(ctx.Err(), context.Canceled) {
			rlm.noteFailure(err)
			if log, n := rlm.loadFailures.fail(time.Now()); log {
				ev := rlm.logger.WarnCtx(ctx).Err(err).Str("path", rlm.readPath()).Int("failures", n)
				if !rlm.hasSnapshot() {
					ev.Msg("could not load flags; serving defaults until a load succeeds")
				} else {
					ev.Msg("could not refresh flags; serving the last ones loaded")
				}
			}
		}
		return err
	}
	rlm.noteFailure(nil)
	if n, reported := rlm.loadFailures.ok(); reported {
		rlm.logger.InfoCtx(ctx).Str("path", rlm.readPath()).Int("failures", n).Msg("flags loaded after earlier failures")
	}
	return nil
}

// readPath returns the path realm reads: its chamber's, or its template's
// root.
func (rlm *Realm) readPath() string {
	return rlm.snap.readPath()
}

// poll refreshes the chamber on the polling interval until realm stops. err
// is the first load's. After a failure it retries sooner, with backoff, so an
// outage does not leave the snapshot stale (or never loaded) for a whole
// interval; a refused key or a missing chamber is retried after minutes.
func (rlm *Realm) poll(ctx context.Context, err error) {
	retry := newRetryPolicy(min(maxRetryBackoff, rlm.pollingInterval))
	for {
		wait := jitter(rlm.pollingInterval)
		if err != nil {
			wait = retry.delay(err)
		} else {
			retry.reset()
		}
		if !sleep(ctx, wait) {
			return
		}
		err = rlm.load(ctx)
	}
}

// stream keeps the snapshot current from a server-sent-events stream until
// realm stops, reconnecting with capped, jittered backoff (after minutes for a
// refused key or a missing chamber, and no sooner than a Retry-After asks).
// After first, why the first load failed, it backs off before the first
// attempt too.
//
// While the stream is down (it has delivered nothing for
// streamFailuresBeforePolling attempts in a row, or for streamDownAfter,
// whether a stream is open or not, or the server does not stream at all), it
// also polls (see fallbackPoll), until the stream delivers again. A server
// that does not stream is asked again every streamRetryAfterFallback.
func (rlm *Realm) stream(ctx context.Context, first error) {
	retry := newRetryPolicy(maxRetryBackoff)
	f := &fallback{rlm: rlm, ctx: ctx}
	defer f.stop()
	// The stream is down a minute after streaming begins, this backoff
	// included, unless it delivers.
	f.downAt(time.Now().Add(streamDownAfter))
	if first != nil && !sleep(ctx, retry.delay(first)) {
		return
	}
	failures := 0
	for {
		received, err := rlm.consumeStream(ctx, func() {
			rlm.streamDelivered(ctx)
			failures = 0
			f.stop()
		})
		if ctx.Err() != nil {
			return
		}
		if !received && !errors.Is(err, errNotStreaming) {
			rlm.noteFailure(err)
		}
		var wait time.Duration
		switch {
		case errors.Is(err, errNotStreaming):
			f.start(true)
			wait = jitter(streamRetryAfterFallback)
		case received:
			retry.reset()
			wait = retry.delay(err)
			f.downAt(time.Now().Add(streamDownAfter))
		default:
			failures++
			if failures >= streamFailuresBeforePolling {
				f.start(false)
			}
			wait = retry.delay(err)
		}
		rlm.logStreamEnd(ctx, received, err)
		if !sleep(ctx, wait) {
			return
		}
	}
}

// streamDelivered records that a stream delivered the chamber, the first
// time it does.
func (rlm *Realm) streamDelivered(ctx context.Context) {
	rlm.noteFailure(nil)
	n, failed := rlm.streamFailures.ok()
	_, wasDown := rlm.streamDown.ok()
	if failed || wasDown {
		rlm.logger.InfoCtx(ctx).Int("failures", n).Msg("the chamber stream is connected again")
	}
}

// fallback polls the chamber, in a goroutine of its own, while realm's
// stream is down (see stream).
type fallback struct {
	rlm *Realm
	ctx context.Context

	mu sync.Mutex
	// down starts polling when the stream counts as down, unless it
	// delivers first.
	down *time.Timer
	// cancel stops the polling, and done closes when it has, while it runs.
	cancel context.CancelFunc
	done   chan struct{}
}

// downAt starts polling at t, unless the stream delivers (stop) first.
func (f *fallback) downAt(t time.Time) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.cancel != nil {
		return
	}
	if f.down != nil {
		f.down.Stop()
	}
	var timer *time.Timer
	timer = time.AfterFunc(time.Until(t), func() {
		f.mu.Lock()
		defer f.mu.Unlock()
		// stopped, or replaced, as it fired
		if f.down == timer {
			f.startLocked(false)
		}
	})
	f.down = timer
}

// start polls until the stream delivers or realm stops; unsupported says
// the server does not stream.
func (f *fallback) start(unsupported bool) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.startLocked(unsupported)
}

func (f *fallback) startLocked(unsupported bool) {
	if f.down != nil {
		f.down.Stop()
		f.down = nil
	}
	if f.cancel != nil {
		return
	}
	rlm := f.rlm
	if log, _ := rlm.streamDown.fail(time.Now()); log && unsupported {
		rlm.logger.InfoCtx(f.ctx).Str("interval", rlm.pollingInterval.String()).Msg("the realm server does not stream; polling instead, and trying the stream again every few minutes")
	} else if log {
		rlm.logger.WarnCtx(f.ctx).Str("interval", rlm.pollingInterval.String()).Msg("the chamber stream is down; polling until it recovers")
	}
	ctx, cancel := context.WithCancel(f.ctx)
	done := make(chan struct{})
	f.cancel, f.done = cancel, done
	go func() {
		defer close(done)
		rlm.fallbackPoll(ctx)
	}()
}

// stop ends the polling, waiting until it has, and its timer: the stream
// delivered, or realm stopped.
func (f *fallback) stop() {
	f.mu.Lock()
	if f.down != nil {
		f.down.Stop()
		f.down = nil
	}
	cancel, done := f.cancel, f.done
	f.cancel, f.done = nil, nil
	f.mu.Unlock()
	if cancel != nil {
		cancel()
		<-done
	}
}

// fallbackPoll polls the chamber while the stream is down, until ctx ends.
// The first poll comes at once when realm has no snapshot, and otherwise
// once the snapshot is streamDownAfter (or the polling interval, if shorter)
// old. After a failure it retries with backoff until realm has a snapshot,
// and then keeps to the polling interval, holding off as long as the
// failure asks (see holdOff): the stream retries on its own.
func (rlm *Realm) fallbackPoll(ctx context.Context) {
	retry := newRetryPolicy(min(maxRetryBackoff, rlm.pollingInterval))
	var wait time.Duration
	if rlm.hasSnapshot() {
		wait = time.Until(rlm.refreshedAt().Add(min(streamDownAfter, rlm.pollingInterval)))
	}
	for sleep(ctx, wait) {
		err := rlm.load(ctx)
		switch {
		case err == nil:
			retry.reset()
			wait = jitter(rlm.pollingInterval)
		case !rlm.hasSnapshot():
			wait = retry.delay(err)
		default:
			wait = max(jitter(rlm.pollingInterval), holdOff(err))
		}
	}
}

// logStreamEnd logs why a stream ended, unless that is routine: the server
// closed a stream that had delivered (streams have a maximum lifetime), or
// it does not stream (logged when polling starts). Failures are rate-limited.
func (rlm *Realm) logStreamEnd(ctx context.Context, received bool, err error) {
	switch {
	case errors.Is(err, errNotStreaming):
	case received && errors.Is(err, errStreamClosed):
		rlm.logger.DebugCtx(ctx).Msg("chamber stream ended; reconnecting")
	case errors.Is(err, errNotSubtree):
		if log, n := rlm.streamFailures.fail(time.Now()); log {
			rlm.logger.ErrorCtx(ctx).Err(err).Str("path", rlm.readPath()).Int("failures", n).Msg("the realm server answered a subtree watch with something other than a subtree; retrying in a few minutes")
		}
	default:
		if log, n := rlm.streamFailures.fail(time.Now()); log {
			rlm.logger.WarnCtx(ctx).Err(err).Int("failures", n).Msg("chamber stream unavailable; reconnecting")
		}
	}
}

// consumeStream opens one stream and applies the chambers it delivers until
// it ends, reporting whether it delivered: applied a chamber, or with a
// template, a whole subtree (its first synced event). It calls delivered the
// first time. errNotStreaming means the server answered with the chamber (or
// subtree) itself (it predates streaming), which has been applied.
func (rlm *Realm) consumeStream(ctx context.Context, delivered func()) (received bool, err error) {
	// The connection is torn down when nothing arrives for streamIdleTimeout,
	// including while waiting for the response headers.
	parent := ctx
	ctx, cancel := context.WithCancel(ctx)
	defer cancel()
	idle := time.AfterFunc(streamIdleTimeout, cancel)
	defer idle.Stop()
	idleErr := func(err error) error {
		if parent.Err() == nil && ctx.Err() != nil {
			return errStreamIdle
		}
		return err
	}

	h := rlm.snap.stream()
	version := rlm.snapshotVersion()
	resp, err := h.open(ctx)
	if err != nil {
		return false, idleErr(err)
	}
	defer resp.Body.Close()

	if resp.StatusCode != http.StatusOK {
		// An error from the server or a proxy in front of it (during a
		// deploy, say) is transient: retry the stream rather than giving up
		// on it.
		return false, fmt.Errorf("chamber stream: %w", newStatusError(resp))
	}
	if !strings.HasPrefix(resp.Header.Get("Content-Type"), "text/event-stream") {
		if err := h.answered(ctx, resp, version); !errors.Is(err, errNotStreaming) {
			return false, idleErr(err)
		}
		return false, errNotStreaming
	}

	err = readEvents(resp.Body, func() { idle.Reset(streamIdleTimeout) }, func(name, id string, data []byte) error {
		ok, err := h.event(ctx, name, id, data)
		if ok && !received {
			received = true
			delivered()
		}
		return err
	})
	if err == nil {
		err = errStreamClosed
	}
	return received, idleErr(err)
}

// applyEvent applies the chamber an event carries, at the server's revision
// rev (0 when unknown), reporting whether it did. One that does not hold a
// chamber is skipped (the last one stays) and logged, rate-limited.
func (s *chamberSnapshot) applyEvent(ctx context.Context, data []byte, rev uint64) bool {
	c, err := decodeChamber(data)
	if err != nil {
		s.rlm.badEvent(ctx, "", err)
		return false
	}
	_, _ = s.rlm.badEvents.ok()
	s.set(ctx, c, rev, nil)
	return true
}

// parseRevision parses a revision the server sent (see api.RevisionHeader),
// returning 0 when there is none or it is not a revision.
func parseRevision(s string) uint64 {
	rev, err := strconv.ParseUint(strings.TrimSpace(s), 10, 64)
	if err != nil {
		return 0
	}
	return rev
}

// retrieveChamber fetches the chamber at path, with the server's revision of
// it (0 when the server reports none).
func (rlm *Realm) retrieveChamber(ctx context.Context, path string) (_ *Chamber, rev uint64, err error) {
	ctx, span, end := rlm.traceRefresh(ctx, "retrieveChamber", path)
	defer func() { end(err) }()

	res, err := rlm.client.PerformRequest(ctx, http.MethodGet, path, nil)
	if err != nil {
		return nil, 0, fmt.Errorf("could not get %q: %w", path, err)
	}
	defer res.Body.Close()
	if res.StatusCode != http.StatusOK {
		return nil, 0, fmt.Errorf("could not get %q: %w", path, newStatusError(res))
	}
	c, rev, err := readChamberResponse(res)
	if err != nil {
		return nil, 0, fmt.Errorf("could not read %q: %w", path, err)
	}
	if rev != 0 {
		// as decimal text, like the header: an int64 cannot hold every revision
		span.SetAttributes(attribute.String("realm.revision", strconv.FormatUint(rev, 10)))
	}
	return c, rev, nil
}

// traceRefresh starts the span of a refresh (a chamber or subtree read) of
// path. Its end records the refresh's result, err, on the span and in
// realm.sdk.refreshes, and ends the span.
func (rlm *Realm) traceRefresh(ctx context.Context, name, path string) (context.Context, trace.Span, func(err error)) {
	ctx, span := rlm.tracer.Start(ctx, name, trace.WithAttributes(attribute.String("realm.path", path)))
	return ctx, span, func(err error) {
		result := "ok"
		if err != nil {
			span.RecordError(err)
			span.SetStatus(codes.Error, err.Error())
			result = "error"
		}
		refreshes.Add(ctx, 1, metric.WithAttributes(attribute.String("result", result)))
		span.End()
	}
}

// readChamberResponse reads a response envelope holding a chamber, of at
// most maxChamberBytes, and the server's revision of it (0 when the server
// reports none).
func readChamberResponse(res *http.Response) (*Chamber, uint64, error) {
	b, err := io.ReadAll(io.LimitReader(res.Body, maxChamberBytes+1))
	if err != nil {
		return nil, 0, err
	}
	if len(b) > maxChamberBytes {
		return nil, 0, fmt.Errorf("the response is larger than %d bytes", maxChamberBytes)
	}
	// Decoded leniently: fields added to the envelope by newer servers must
	// not break older SDKs.
	var envelope api.HTTPErrorAndDataResponse
	if err := json.Unmarshal(b, &envelope); err != nil {
		return nil, 0, fmt.Errorf("the response is not a realm response: %w", err)
	}
	if len(envelope.Errors) > 0 {
		return nil, 0, errors.New(strings.Join(envelope.Errors, "; "))
	}
	c, err := decodeChamber(envelope.Data)
	if err != nil {
		return nil, 0, err
	}
	return c, parseRevision(res.Header.Get(api.RevisionHeader)), nil
}

// decodeChamber decodes a chamber the server sent. Anything else (null, a
// value that is not an object, or an object without "rules", or whose
// "rules" is null) is an error rather than an empty chamber, so a stray
// payload never wipes out every flag.
func decodeChamber(data []byte) (*Chamber, error) {
	var probe struct {
		Rules json.RawMessage `json:"rules"`
	}
	if err := json.Unmarshal(data, &probe); err != nil {
		return nil, errNotChamber
	}
	return chamberFromRules(probe.Rules)
}

// chamberFromRules decodes a chamber's rules, as a chamber or a subtree's
// view holds them. Rules that are absent or null are errNotChamber.
func chamberFromRules(rules json.RawMessage) (*Chamber, error) {
	if rules == nil || bytes.Equal(rules, []byte("null")) {
		return nil, errNotChamber
	}
	c := &Chamber{}
	if err := json.Unmarshal(rules, &c.Rules); err != nil {
		return nil, err
	}
	return c, nil
}

// statusError is a response, from the realm server or a proxy in front of
// it, with a status other than 200.
type statusError struct {
	code int
	// status is the status line, such as "503 Service Unavailable".
	status string
	// messages are the errors the server reported, if any.
	messages []string
	// retryAfter is how long a 429 or 503 asked clients to wait.
	retryAfter time.Duration
}

// newStatusError describes res, reading what the server said from the start
// of its body.
func newStatusError(res *http.Response) *statusError {
	e := &statusError{code: res.StatusCode, status: res.Status, retryAfter: retryAfter(res)}
	var body api.HTTPErrorResponse
	if json.NewDecoder(io.LimitReader(res.Body, maxErrorBytes)).Decode(&body) == nil {
		e.messages = body.Errors
	}
	return e
}

func (e *statusError) Error() string {
	if len(e.messages) == 0 {
		return e.status
	}
	return e.status + ": " + strings.Join(e.messages, "; ")
}

// permanent reports whether retrying soon is pointless: the server refused
// realm's key, or has no chamber at its path.
func (e *statusError) permanent() bool {
	switch e.code {
	case http.StatusUnauthorized, http.StatusForbidden, http.StatusNotFound:
		return true
	}
	return false
}

// retryAfter returns how long a 429 or 503 response asks clients to wait
// (its Retry-After, in seconds or as a date), up to maxRetryAfter.
func retryAfter(res *http.Response) time.Duration {
	if res.StatusCode != http.StatusTooManyRequests && res.StatusCode != http.StatusServiceUnavailable {
		return 0
	}
	v := strings.TrimSpace(res.Header.Get("Retry-After"))
	if v == "" {
		return 0
	}
	if secs, err := strconv.Atoi(v); err == nil {
		return time.Duration(max(min(secs, int(maxRetryAfter/time.Second)), 0)) * time.Second
	}
	if t, err := http.ParseTime(v); err == nil {
		return max(min(time.Until(t), maxRetryAfter), 0)
	}
	return 0
}
