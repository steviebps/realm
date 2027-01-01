package http

import (
	"context"
	"encoding/json"
	"errors"
	"hash/maphash"
	"math/rand/v2"
	"net/http"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/steviebps/realm/helper/logging"
	"github.com/steviebps/realm/pkg/storage"
	"go.opentelemetry.io/otel/attribute"
	"go.opentelemetry.io/otel/trace"
)

// streamChamber holds an SSE connection open and pushes the chamber at path
// whenever it changes. Clients evaluate the chamber themselves, so its
// schedules need no pushes of their own.
func streamChamber(w http.ResponseWriter, r *http.Request, reader *chamberReader, brk *broker, path string) {
	streamEvents(w, r, brk, path, false, func(ctx context.Context, _ *eventBuffer) (streamPayload, error) {
		return reader.Watched(ctx, path)
	})
}

// streamPayload is what a stream sends as one event.
type streamPayload struct {
	// event is the whole event (see eventText). Streams may share it.
	event []byte
	// sum identifies the event's data, whatever its id (see payloadSum).
	sum uint64
	// changesAt is when the data changes by itself (a schedule boundary of an
	// evaluated flag); zero when it changes only with writes.
	changesAt time.Time
	// sent, when set, is called once the stream has sent the event, and not
	// for one it leaves unsent because its data is unchanged.
	sent func()
}

// newStreamPayload returns data as an event, with id rev unless rev is 0.
func newStreamPayload(event string, rev uint64, data []byte) streamPayload {
	return streamPayload{event: eventText(event, rev, data), sum: payloadSum(data)}
}

var payloadSeed = maphash.MakeSeed()

// payloadSum returns a hash of an event's data, which a stream keeps in place
// of what it last sent. It differs from one process to the next, so nobody
// can choose data whose hashes collide; any two collide once in 2^64.
func payloadSum(data []byte) uint64 {
	return maphash.Bytes(payloadSeed, data)
}

// eventBuffer is where a stream builds an event of its own. Streams borrow
// one from eventBuffers only while they send, so an idle stream holds none.
type eventBuffer struct {
	text   []byte
	values []*streamedValue
}

var eventBuffers = sync.Pool{New: func() any { return new(eventBuffer) }}

// release returns b to eventBuffers.
func (b *eventBuffer) release() {
	clear(b.values) // or the pool would keep the JSON of chambers since changed
	b.text, b.values = b.text[:0], b.values[:0]
	eventBuffers.Put(b)
}

// streamEvents holds an SSE connection open and sends the payload produced by
// current as a single event: once at the start, then again whenever the broker
// signals a change at or above path and the payload differs from the last one
// sent. It emits periodic heartbeats so dead connections and idle
// intermediaries are handled.
//
// Each event's id is the revision its payload was produced from, when the
// storage tracks revisions. A write that leaves the payload unchanged sends
// nothing, so the last id names the first revision that produced the payload
// the client holds, which may be older than storage's.
//
// current may build the payload's event in the buffer it is given, which is
// reused once the event is sent. It may also return a time at which the
// payload changes by itself (a schedule boundary of an evaluated flag); the
// payload is produced again then.
//
// A payload whose source does not exist yet is not fatal: the stream waits for
// it to be created. Neither is a failure to produce it (storage unreachable,
// say): the client keeps the payload it has, and it is produced again with
// backoff, so a storage outage does not make every client reconnect at once.
//
// The request must have been read in full: the stream lifts the request's
// read deadline, and bounds each write instead, so a client that stops
// reading loses its stream rather than holding it.
//
// public marks a stream anyone may open, which the broker limits to a share
// of its streams (see broker.publicMax).
func streamEvents(w http.ResponseWriter, r *http.Request, brk *broker, path string, public bool, current func(context.Context, *eventBuffer) (streamPayload, error)) {
	ctx := r.Context()
	logger := logging.Ctx(ctx)
	span := trace.SpanFromContext(ctx)
	span.SetAttributes(attribute.Bool("realm.server.watch", true))

	// The headers are committed as it opens, so clients see the stream open
	// even while they wait for the payload's source to be created.
	st := openStream(ctx, w, brk.drain, func() (<-chan struct{}, func(), bool) { return brk.Subscribe(path, public) }, nil)
	if st == nil {
		return
	}
	defer st.close()
	retry := &st.retry

	// last is the sum of the payload last sent, once one was.
	var last uint64
	sentAny := false
	// send writes the current payload unless it is unchanged. It returns
	// false when the connection should be torn down.
	send := func() bool {
		buf := eventBuffers.Get().(*eventBuffer)
		defer buf.release()
		payload, err := current(ctx, buf)
		if ctx.Err() != nil {
			return false
		}
		if err != nil {
			var nfError *storage.NotFoundError
			if errors.As(err, &nfError) {
				// wait for it to be created
				retry.failures = 0
				st.recheck.stop()
				return true
			}
			if errors.Is(err, storage.ErrInvalidPath) {
				// storage refuses the path: it will never exist
				return false
			}
			delay := retry.fail()
			// the shared read logs the failure itself, once for every stream
			logger.DebugCtx(ctx).Str("path", path).Str("error", err.Error()).Dur("retryIn", delay).Msg("could not produce a stream payload")
			return true
		}
		retry.succeed()
		if payload.changesAt.IsZero() {
			st.recheck.stop()
		} else {
			st.recheck.set(time.Until(payload.changesAt))
		}
		if sentAny && payload.sum == last {
			return true
		}
		if !st.conn.write(payload.event) {
			// an HTTP/2 connection may still be reading what a failed write
			// was given, so no other stream may have it
			buf.text = nil
			return false
		}
		if payload.sent != nil {
			payload.sent()
		}
		last, sentAny = payload.sum, true
		return true
	}

	if !send() {
		return
	}
	st.run(ctx, send, send)
}

// eventStream is an open server-sent event stream, subscribed to the changes
// it streams.
type eventStream struct {
	conn *streamConn
	// signals receives the broker's signals of changes.
	signals <-chan struct{}
	// retry schedules a failed attempt to produce what the stream sends.
	retry streamBackoff
	// recheck goes off when what was last sent changes by itself.
	recheck alarm
	// beat, when not nil, returns what to send with each heartbeat.
	beat func() []byte
	// drain ends the stream when the server shuts down.
	drain StreamDrain
	// release undoes what opening the stream did, last first.
	release []func()
}

// StreamDrain ends a server's watch streams once it starts shutting down:
// each at a random moment within Period after Start closes (at once when
// Period is zero), so their clients reconnect to other replicas a few at a
// time rather than all at once. A nil Start never closes.
type StreamDrain struct {
	Start  <-chan struct{}
	Period time.Duration
}

// openStream opens a server-sent event stream on w, ended by drain, in the
// order every stream needs:
//
//  1. it responds 500 when w cannot stream;
//  2. it subscribes to the changes the stream sends with subscribe, which
//     returns the broker's signals, how to unsubscribe, and whether the
//     broker had room (otherwise it responds 503, and the client retries
//     later);
//  3. it runs prepare, when not nil, which may still respond with a status
//     of its own (returning ok false) or wrap w (to compress it), returning
//     the writer to stream on and what to run when the stream ends;
//  4. and only then starts the response (see startStream).
//
// Subscribing comes before anything is read, so that a change made while
// the stream reads what it first sends is signaled rather than lost; prepare
// comes before the response starts, so that it can still refuse with a
// status. openStream returns nil when the stream did not open, having
// responded; otherwise the caller closes the stream when it ends. A step
// that fails or panics has what came before it undone, so a panic the
// request lifecycle recovers from does not keep a broker subscription.
func openStream(ctx context.Context, w http.ResponseWriter, drain StreamDrain, subscribe func() (<-chan struct{}, func(), bool), prepare func(http.ResponseWriter) (http.ResponseWriter, func(), bool)) *eventStream {
	if _, ok := w.(http.Flusher); !ok {
		respondErr(ctx, w, errors.New("streaming is not supported"))
		return nil
	}
	signals, unsubscribe, ok := subscribe()
	if !ok {
		respondErr(ctx, w, withStatus(http.StatusServiceUnavailable, errors.New("too many open streams; try again later")))
		return nil
	}
	st := &eventStream{signals: signals, drain: drain, release: []func(){unsubscribe}}
	opened := false
	defer func() {
		if !opened {
			st.close()
		}
	}()
	if prepare != nil {
		pw, end, ok := prepare(w)
		if !ok {
			return nil
		}
		w = pw
		st.release = append(st.release, end)
	}
	if st.conn = startStream(w); st.conn == nil {
		return nil
	}
	st.release = append(st.release, st.conn.close, st.retry.stop, st.recheck.stop)
	opened = true
	return st
}

// close undoes what opening the stream did.
func (st *eventStream) close() {
	for i := len(st.release) - 1; i >= 0; i-- {
		st.release[i]()
	}
}

// run serves the stream until ctx is done, its lifetime ends (sooner once
// the server drains its streams), or a callback returns false: it calls
// onSignal for each change the broker signals, and onRefresh when a failed
// attempt is due again (see retry) or recheck goes off, and sends heartbeats
// in between so dead connections and idle intermediaries are noticed.
func (st *eventStream) run(ctx context.Context, onSignal, onRefresh func() bool) {
	heartbeat := time.NewTicker(heartbeatInterval)
	defer heartbeat.Stop()
	drain := st.drain.Start

	for {
		var ok bool
		select {
		case <-ctx.Done():
			return
		case <-st.conn.lifetime.C:
			return
		case <-drain:
			// end at a moment of its own, so clients reconnect a few at a time
			st.conn.lifetime.Reset(rand.N(st.drain.Period + 1))
			drain = nil
			continue
		case <-st.signals:
			ok = onSignal()
		case <-st.recheck.c():
			ok = onRefresh()
		case <-st.retry.c():
			ok = onRefresh()
		case <-heartbeat.C:
			text := []byte(": ping\n\n")
			if st.beat != nil {
				text = append(text, st.beat()...)
			}
			ok = st.conn.write(text)
		}
		if !ok {
			return
		}
	}
}

// streamConn is an open server-sent event stream.
type streamConn struct {
	w  http.ResponseWriter
	rc *http.ResponseController
	// lifetime fires when the stream has been open long enough (see
	// maxStreamLifetime).
	lifetime *time.Timer
}

// startStream starts a server-sent event response on w (see openStream, which
// starts it once the stream has subscribed to the changes it sends). The request must have been read in
// full: the stream lifts the request's read deadline, and bounds each write
// instead, so a client that stops reading loses its stream rather than
// holding it. It returns nil when the client is gone; otherwise the caller
// closes the stream when it ends.
func startStream(w http.ResponseWriter) *streamConn {
	rc := http.NewResponseController(w)
	_ = rc.SetReadDeadline(time.Time{})
	// Streams end after a while and clients reconnect, which re-checks their
	// credentials (a revoked key or expired session loses its stream) and
	// spreads streams over replicas added since.
	c := &streamConn{w: w, rc: rc, lifetime: time.NewTimer(maxStreamLifetime + rand.N(maxStreamLifetime/4))}

	w.Header().Set("Content-Type", "text/event-stream")
	w.Header().Set("Cache-Control", "no-cache")
	w.Header().Set("Connection", "keep-alive")
	w.WriteHeader(http.StatusOK) //nolint:forbidigo // a stream's response starts here, before its first event
	if !c.write(nil) {
		c.close()
		return nil
	}
	return c
}

// close releases the stream's timers.
func (c *streamConn) close() {
	c.lifetime.Stop()
}

// buffer writes b without flushing it, giving the client streamWriteTimeout
// to take what the write sends. It returns false when the stream should end.
func (c *streamConn) buffer(b []byte) bool {
	return c.timed(func() error {
		_, err := c.w.Write(b)
		return err
	})
}

// flush sends what was buffered. It returns false when the stream should end.
func (c *streamConn) flush() bool {
	return c.timed(c.rc.Flush)
}

// write writes and flushes b. It returns false when the stream should end.
func (c *streamConn) write(b []byte) bool {
	// one deadline for both: over HTTP/2, setting or lifting one is a message
	// to the connection's goroutine
	return c.timed(func() error {
		if _, err := c.w.Write(b); err != nil {
			return err
		}
		return c.rc.Flush()
	})
}

// timed runs send, which writes to the client, giving it streamWriteTimeout.
// It returns false when send fails.
func (c *streamConn) timed(send func() error) bool {
	_ = c.rc.SetWriteDeadline(time.Now().Add(streamWriteTimeout))
	err := send()
	// Over HTTP/2 a write deadline is a timer that resets the stream when it
	// fires, whether or not a write is under way, so a deadline left set would
	// end a stream that sends nothing for streamWriteTimeout (as
	// heartbeatInterval allows).
	_ = c.rc.SetWriteDeadline(time.Time{})
	return err == nil
}

// alarm is a timer that takes no memory until it is first set, as most of a
// stream's never are.
type alarm struct{ timer *time.Timer }

// set has the alarm go off once d has passed, and not before.
func (a *alarm) set(d time.Duration) {
	if a.timer == nil {
		a.timer = time.NewTimer(d)
		return
	}
	a.timer.Reset(d)
}

// stop keeps the alarm from going off.
func (a *alarm) stop() {
	if a.timer != nil {
		a.timer.Stop()
	}
}

// c returns the channel the alarm goes off on, which changes when it is first
// set: nil until then, and so never ready.
func (a *alarm) c() <-chan time.Time {
	if a.timer == nil {
		return nil
	}
	return a.timer.C
}

// streamBackoff goes off when a stream's next attempt is due, after failures
// to produce what it sends (see streamRetryDelay).
type streamBackoff struct {
	alarm
	failures int
}

// fail records a failure and schedules the next attempt, returning its delay.
func (b *streamBackoff) fail() time.Duration {
	b.failures++
	delay := streamRetryDelay(b.failures)
	b.set(delay)
	return delay
}

// succeed records a success and cancels any scheduled attempt.
func (b *streamBackoff) succeed() {
	b.failures = 0
	b.stop()
}

// jsonEvent returns v as one server-sent event without an id.
func jsonEvent(event string, v any) []byte {
	data, _ := json.Marshal(v) // the events' types always marshal
	return eventText(event, 0, data)
}

// eventText returns data as one server-sent event, with id rev unless rev is
// 0. Each line of data becomes a data field, which clients join back with
// newlines: a payload spanning lines (a chamber stored pretty-printed, say)
// would otherwise end the event's fields at its first line, and clients would
// drop the rest.
func eventText(event string, rev uint64, data []byte) []byte {
	b := appendEventStart(nil, event, rev)
	text := newlines.Replace(string(data))
	for line := range strings.SplitSeq(strings.TrimRight(text, "\n"), "\n") {
		b = append(b, "data: "...)
		b = append(b, line...)
		b = append(b, '\n')
	}
	return append(b, '\n')
}

// appendEventStart appends the fields of an event that come before its data.
func appendEventStart(b []byte, event string, rev uint64) []byte {
	b = append(b, "event: "...)
	b = append(b, event...)
	b = append(b, '\n')
	if rev != 0 {
		b = append(b, "id: "...)
		b = strconv.AppendUint(b, rev, 10)
		b = append(b, '\n')
	}
	return b
}

// newlines makes every line of a text end with a newline alone.
var newlines = strings.NewReplacer("\r\n", "\n", "\r", "\n")

// maxStreamLifetime is how long a watch stream stays open before the server
// closes it (plus up to a quarter more, at random, so streams opened together
// do not all reconnect together).
var maxStreamLifetime = 20 * time.Minute

// streamWriteTimeout bounds each write to a watch stream.
var streamWriteTimeout = 30 * time.Second

var heartbeatInterval = 30 * time.Second

// streamRetryDelay is how long a stream waits before producing its payload
// again after failures consecutive failures: doubling from one second to 30,
// with jitter so streams on many paths do not retry together.
func streamRetryDelay(failures int) time.Duration {
	d := 30 * time.Second
	if failures <= 5 {
		d = time.Second << (failures - 1)
	}
	return d/2 + rand.N(d/2+1)
}
