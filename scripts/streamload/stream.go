package main

import (
	"bufio"
	"bytes"
	"errors"
	"fmt"
	"io"
	"maps"
	"math/rand/v2"
	"net"
	"net/http"
	"strconv"
	"sync"
	"sync/atomic"
	"syscall"
	"time"
)

// fleet is the streams of one run. Each stream records when it received
// each event: event 0 is its first, and event k the one write k caused.
//
// A stream that fails before its first event tries again, as realm's SDKs
// do: after half a second to a second, doubling, or as long as a 503's
// Retry-After asks.
type fleet struct {
	streams []*stream
	// attempts bounds the tries of each stream; backoff is the wait
	// before its second.
	attempts int
	backoff  time.Duration
	// opened counts the streams that received their first event, failed
	// those that did not in attempts tries.
	opened, failed atomic.Int64
	// settled closes once every stream has opened or failed.
	settled    chan struct{}
	settleOnce sync.Once
	// got[k] counts the streams that received event k (k > 0), and done[k]
	// closes once every stream that opened has. Writes start once the
	// streams have settled, so that number is fixed by then.
	got  []atomic.Int64
	done []chan struct{}
	wg   sync.WaitGroup

	mu sync.Mutex
	// retries counts the tries that failed, by why.
	retries map[string]int
	// stop closes when the fleet closes, ending the streams' waits.
	stop    chan struct{}
	stopped bool
}

// stream is one client's stream.
type stream struct {
	// at[i] is when the stream received its event i.
	at []time.Time
	// bytes counts what the stream read from its connections.
	bytes atomic.Int64
	// conn is the stream's connection, guarded by fleet.mu.
	conn net.Conn
}

// newFleet returns n streams, each expecting its first event and one event
// for each of writes writes.
func newFleet(n, writes int) *fleet {
	f := &fleet{
		streams:  make([]*stream, n),
		attempts: 6,
		backoff:  time.Second,
		got:      make([]atomic.Int64, writes+1),
		done:     make([]chan struct{}, writes+1),
		settled:  make(chan struct{}),
		retries:  map[string]int{},
		stop:     make(chan struct{}),
	}
	for i := range f.done {
		f.done[i] = make(chan struct{})
	}
	for i := range f.streams {
		f.streams[i] = &stream{at: make([]time.Time, writes+1)}
	}
	return f
}

// open opens every stream at once, sending request(i) on stream i over a
// connection of its own to addr.
func (f *fleet) open(addr string, request func(i int) []byte) {
	f.wg.Add(len(f.streams))
	for i, s := range f.streams {
		go func() {
			defer f.wg.Done()
			f.run(s, addr, request(i))
		}()
	}
}

// run opens s, trying again after each try that fails before the first
// event, until a try succeeds or f.attempts have failed, and counts the
// events of the stream that opens until its connection ends.
func (f *fleet) run(s *stream, addr string, req []byte) {
	wait := f.backoff
	for try := 1; ; try++ {
		opened, retryAfter, err := f.try(s, addr, req)
		if opened {
			return
		}
		f.mu.Lock()
		f.retries[reason(err)]++
		f.mu.Unlock()
		if try == f.attempts {
			f.settle(&f.failed)
			return
		}
		d := max(wait/2+rand.N(wait/2+1), retryAfter)
		wait = min(wait*2, 30*time.Second)
		select {
		case <-time.After(d):
		case <-f.stop:
			f.settle(&f.failed)
			return
		}
	}
}

// try sends req to addr on a new connection of s's and counts the events of
// the stream it answers with, until the connection ends. It reports whether
// the stream opened (received its first event), and otherwise why not, with
// how long a 503 asked to wait.
func (f *fleet) try(s *stream, addr string, req []byte) (opened bool, retryAfter time.Duration, err error) {
	conn, err := net.Dial("tcp", addr)
	if err != nil {
		return false, 0, err
	}
	defer conn.Close()
	f.mu.Lock()
	stopped := f.stopped
	s.conn = conn
	f.mu.Unlock()
	if stopped {
		return false, 0, errors.New("stopped")
	}
	if _, err := conn.Write(req); err != nil {
		return false, 0, err
	}
	resp, err := http.ReadResponse(bufio.NewReaderSize(&countingReader{r: conn, n: &s.bytes}, 2048), nil)
	if err != nil {
		return false, 0, err
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		secs, _ := strconv.Atoi(resp.Header.Get("Retry-After"))
		return false, time.Duration(secs) * time.Second, errors.New(resp.Status)
	}
	err = readEvents(resp.Body, func(i int) {
		if i >= len(s.at) {
			return
		}
		s.at[i] = time.Now()
		switch {
		case i == 0:
			opened = true
			f.settle(&f.opened)
		case f.got[i].Add(1) == f.opened.Load():
			close(f.done[i])
		}
	})
	if !opened {
		err = fmt.Errorf("ended before its first event: %w", err)
	}
	return opened, 0, err
}

// reason returns why a try failed, without the addresses that make each
// connection's error its own.
func reason(err error) string {
	var errno syscall.Errno
	if errors.As(err, &errno) {
		return errno.Error()
	}
	return err.Error()
}

// settle counts a stream that opened or failed in c, closing settled with
// the last.
func (f *fleet) settle(c *atomic.Int64) {
	c.Add(1)
	if f.opened.Load()+f.failed.Load() == int64(len(f.streams)) {
		f.settleOnce.Do(func() { close(f.settled) })
	}
}

// retryCounts returns the tries that failed so far, by why.
func (f *fleet) retryCounts() map[string]int {
	f.mu.Lock()
	defer f.mu.Unlock()
	return maps.Clone(f.retries)
}

// bytes returns what the streams have read from their connections.
func (f *fleet) bytes() int64 {
	var n int64
	for _, s := range f.streams {
		n += s.bytes.Load()
	}
	return n
}

// close closes every stream's connection and waits for them to end.
func (f *fleet) close() {
	f.mu.Lock()
	if !f.stopped {
		f.stopped = true
		close(f.stop)
	}
	for _, s := range f.streams {
		if s.conn != nil {
			_ = s.conn.Close()
		}
	}
	f.mu.Unlock()
	f.wg.Wait()
}

// latencies returns how long after since each stream that received event i
// received it.
func (f *fleet) latencies(i int, since time.Time) []time.Duration {
	ds := make([]time.Duration, 0, len(f.streams))
	for _, s := range f.streams {
		if !s.at[i].IsZero() {
			ds = append(ds, s.at[i].Sub(since))
		}
	}
	return ds
}

// readEvents reads server-sent events from r, calling event with each one's
// index (from 0) once its blank line ends it, until r ends. Comments
// (heartbeats) are not events.
func readEvents(r io.Reader, event func(i int)) error {
	br := bufio.NewReaderSize(r, 1024)
	n := 0
	// inEvent marks that a field of an event has been read; partial that
	// the last read ended inside a line longer than the buffer.
	inEvent, partial := false, false
	for {
		line, err := br.ReadSlice('\n')
		switch {
		case err == bufio.ErrBufferFull:
			if !partial && !bytes.HasPrefix(line, []byte(":")) {
				inEvent = true
			}
			partial = true
			continue
		case err != nil:
			return err
		case partial:
			partial = false
			continue
		}
		if len(bytes.TrimRight(line, "\r\n")) == 0 {
			if inEvent {
				event(n)
				n++
				inEvent = false
			}
			continue
		}
		if line[0] != ':' {
			inEvent = true
		}
	}
}

// countingReader counts the bytes read through it in n.
type countingReader struct {
	r io.Reader
	n *atomic.Int64
}

func (c *countingReader) Read(p []byte) (int, error) {
	n, err := c.r.Read(p)
	c.n.Add(int64(n))
	return n, err
}

// evaluateRequest returns the HTTP/1.1 request of an evaluation stream of
// the chamber at path, for the context of key, sent to host.
func evaluateRequest(host, path, key string) []byte {
	body := fmt.Sprintf(`{"key":%q}`, key)
	return fmt.Appendf(nil, "POST /v1/evaluate%s?watch=true HTTP/1.1\r\nHost: %s\r\nAccept: text/event-stream\r\nContent-Type: application/json\r\nContent-Length: %d\r\n\r\n%s", path, host, len(body), body)
}

// chamberRequest returns the HTTP/1.1 request of a watch stream of the
// chamber at path, sent to host.
func chamberRequest(host, path string) []byte {
	return fmt.Appendf(nil, "GET /v1/chambers%s?watch=true HTTP/1.1\r\nHost: %s\r\nAccept: text/event-stream\r\n\r\n", path, host)
}
