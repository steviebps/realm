package main

import (
	"bufio"
	"bytes"
	"fmt"
	"io"
	"net"
	"net/http"
	"sync"
	"sync/atomic"
	"time"
)

// fleet is the streams of one run. Each stream records when it received
// each event: event 0 is its first, and event k the one write k caused.
type fleet struct {
	streams []*stream
	// opened counts the streams that received their first event, failed
	// those that did not.
	opened, failed atomic.Int64
	// settled closes once every stream has opened or failed.
	settled    chan struct{}
	settleOnce sync.Once
	// got[k] counts the streams that received event k (k > 0), and done[k]
	// closes once every stream that opened has. Writes start once the
	// streams have settled, so that number is fixed by then.
	got  []atomic.Int64
	done []chan struct{}
	// errs counts why streams failed, by message.
	mu   sync.Mutex
	errs map[string]int
	wg   sync.WaitGroup
}

// stream is one client's stream.
type stream struct {
	// at[i] is when the stream received its event i.
	at []time.Time
	// bytes counts what the stream read from its connection.
	bytes atomic.Int64
	conn  net.Conn
}

// newFleet returns n streams, each expecting its first event and one event
// for each of writes writes.
func newFleet(n, writes int) *fleet {
	f := &fleet{
		streams: make([]*stream, n),
		got:     make([]atomic.Int64, writes+1),
		done:    make([]chan struct{}, writes+1),
		settled: make(chan struct{}),
		errs:    map[string]int{},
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

// run sends req to addr on a connection of s's own and counts the events of
// the stream it answers with, until the connection ends.
func (f *fleet) run(s *stream, addr string, req []byte) {
	opened := false
	defer func() {
		if !opened {
			f.settle(&f.failed)
		}
	}()
	conn, err := net.Dial("tcp", addr)
	if err != nil {
		f.fail(err.Error())
		return
	}
	f.mu.Lock()
	s.conn = conn
	f.mu.Unlock()
	defer conn.Close()
	if _, err := conn.Write(req); err != nil {
		f.fail(err.Error())
		return
	}
	resp, err := http.ReadResponse(bufio.NewReaderSize(&countingReader{r: conn, n: &s.bytes}, 2048), nil)
	if err != nil {
		f.fail(err.Error())
		return
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		f.fail(resp.Status)
		return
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
		f.fail(fmt.Sprintf("ended before its first event: %v", err))
	}
}

// settle counts a stream that opened or failed in c, closing settled with
// the last.
func (f *fleet) settle(c *atomic.Int64) {
	c.Add(1)
	if f.opened.Load()+f.failed.Load() == int64(len(f.streams)) {
		f.settleOnce.Do(func() { close(f.settled) })
	}
}

// fail records why a stream failed.
func (f *fleet) fail(reason string) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.errs[reason]++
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
