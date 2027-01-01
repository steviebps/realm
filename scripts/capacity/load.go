//go:build unix

package main

import (
	"bytes"
	"context"
	"crypto/tls"
	"encoding/json"
	"fmt"
	"io"
	"net"
	"net/http"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/steviebps/realm/internal/retry"
)

// result is what a run measured.
type result struct {
	run run
	// empty is the server before any stream opened, opened once all had,
	// idle once it had settled, and written after the last write.
	empty, opened, idle, written usage
	// storm is how long the streams took to open.
	storm spread
	// refused counts the connections that failed and were tried again.
	refused int64
	writes  []write
}

// spread is how long the streams of a run took to receive one change, from
// when it was made, in seconds.
type spread struct{ p50, p99, last float64 }

// write is what one write cost: the server's CPU time in seconds, and the
// bytes its streams received.
type write struct {
	spread
	cpu, bytes float64
}

// perStream divides what all the run's streams used among them.
func (r result) perStream(total float64) float64 { return total / float64(r.run.streams) }

// medianOf returns the median of what of returns for each write.
func medianOf(writes []write, of func(write) float64) float64 {
	values := make([]float64, 0, len(writes))
	for _, w := range writes {
		values = append(values, of(w))
	}
	slices.Sort(values)
	return values[len(values)/2]
}

// changeTimeout bounds how long the streams may take to receive a change.
const changeTimeout = 2 * time.Minute

// measure makes the run against a fresh server.
func (r run) measure(ctx context.Context) (result, error) {
	ctx, cancel := context.WithCancel(ctx)
	defer cancel()
	srv, err := startServer(ctx, r.streams, r.proto == http2)
	if err != nil {
		return result{}, err
	}
	defer srv.stop()
	l := newLoad(r, srv)
	body, err := chamber(r.flags, 0)
	if err != nil {
		return result{}, err
	}
	if err := l.put(ctx, body); err != nil {
		return result{}, err
	}
	res := result{run: r}
	if res.empty, err = srv.usage(ctx, true); err != nil {
		return result{}, err
	}

	opening := l.expect(0)
	for i := range r.streams {
		go l.stream(ctx, i)
	}
	if res.storm, err = l.await(ctx, opening); err != nil {
		return result{}, err
	}
	res.refused = l.refused.Load()
	if res.opened, err = srv.usage(ctx, false); err != nil {
		return result{}, err
	}
	if !retry.Sleep(ctx, r.settle) {
		return result{}, ctx.Err()
	}
	if res.idle, err = srv.usage(ctx, true); err != nil {
		return result{}, err
	}
	if r.profiles != "" {
		if err := srv.profile(ctx, "heap?gc=1", filepath.Join(r.profiles, "heap.pprof")); err != nil {
			return result{}, err
		}
	}

	profiled := make(chan error, 1)
	if r.profiles != "" {
		go func() {
			// for as long as the writes should take, pauses included
			seconds := 1 + int((time.Duration(r.writes) * (r.settle + time.Second)).Seconds())
			profiled <- srv.profile(ctx, fmt.Sprintf("profile?seconds=%d", seconds), filepath.Join(r.profiles, "cpu.pprof"))
		}()
	} else {
		profiled <- nil
	}
	for n := 1; n <= r.writes; n++ {
		w, err := l.write(ctx, n)
		if err != nil {
			return result{}, err
		}
		res.writes = append(res.writes, w)
		if !retry.Sleep(ctx, r.settle) {
			return result{}, ctx.Err()
		}
	}
	if res.written, err = srv.usage(ctx, false); err != nil {
		return result{}, err
	}
	if err := <-profiled; err != nil {
		return result{}, err
	}
	if n := l.dropped.Load(); n > 0 {
		return result{}, fmt.Errorf("the server ended %d streams", n)
	}
	return res, nil
}

// load is the clients of a run: its streams, and who writes the changes they
// receive.
type load struct {
	run run
	srv *server
	tls *tls.Config
	// shared are the connections of HTTP/2 streams, run.perConn to each.
	shared []sharedConn
	// writer makes the writes, on a connection of its own.
	writer *http.Client
	// expected is the change the streams are to receive.
	expected atomic.Pointer[change]
	received atomic.Int64
	refused  atomic.Int64
	dropped  atomic.Int64
	// lastErr is why the latest connection failed.
	lastErr atomic.Pointer[error]
}

func newLoad(r run, srv *server) *load {
	l := &load{run: r, srv: srv, writer: &http.Client{}}
	if r.proto != http1 {
		l.shared = make([]sharedConn, (r.streams+r.perConn-1)/r.perConn)
	}
	if srv.roots != nil {
		l.tls = &tls.Config{RootCAs: srv.roots, MinVersion: tls.VersionTLS12}
		l.writer.Transport = &http.Transport{TLSClientConfig: l.tls}
	}
	return l
}

// change is a write, and which of the streams have received it.
type change struct {
	// marker is the value it gave markedFlag, which no other change did.
	marker []byte
	made   time.Time
	// all is closed once every stream has received it.
	all chan struct{}

	mu sync.Mutex
	// took holds how long each stream that received it waited, in seconds.
	took []float64
}

// expect makes the nth change the one the streams are to receive.
func (l *load) expect(n int) *change {
	c := &change{marker: []byte(marker(n)), made: time.Now(), all: make(chan struct{}), took: make([]float64, 0, l.run.streams)}
	l.expected.Store(c)
	return c
}

// await waits until every stream has received c.
func (l *load) await(ctx context.Context, c *change) (spread, error) {
	timeout := time.NewTimer(changeTimeout)
	defer timeout.Stop()
	select {
	case <-ctx.Done():
		return spread{}, ctx.Err()
	case <-timeout.C:
		c.mu.Lock()
		defer c.mu.Unlock()
		err := fmt.Errorf("%d of %d streams received %q within %s", len(c.took), l.run.streams, c.marker, changeTimeout)
		if last := l.lastErr.Load(); last != nil {
			err = fmt.Errorf("%w; the latest connection to fail: %w", err, *last)
		}
		return spread{}, err
	case <-c.all:
	}
	slices.Sort(c.took)
	at := func(part float64) float64 { return c.took[min(int(part*float64(len(c.took))), len(c.took)-1)] }
	return spread{p50: at(.5), p99: at(.99), last: at(1)}, nil
}

// receive records that one more stream received c.
func (c *change) receive(streams int) {
	took := time.Since(c.made).Seconds()
	c.mu.Lock()
	defer c.mu.Unlock()
	c.took = append(c.took, took)
	if len(c.took) == streams {
		close(c.all)
	}
}

// write makes the nth change, and waits until every stream has received it.
func (l *load) write(ctx context.Context, n int) (write, error) {
	body, err := chamber(l.run.flags, n)
	if err != nil {
		return write{}, err
	}
	before, err := l.srv.usage(ctx, false)
	if err != nil {
		return write{}, err
	}
	received := l.received.Load()
	c := l.expect(n)
	if err := l.put(ctx, body); err != nil {
		return write{}, err
	}
	took, err := l.await(ctx, c)
	if err != nil {
		return write{}, err
	}
	after, err := l.srv.usage(ctx, false)
	return write{spread: took, cpu: after.CPU - before.CPU, bytes: float64(l.received.Load() - received)}, err
}

// chamberPath is the chamber the streams are of, which every write changes.
const chamberPath = "/capacity"

// markedFlag is the flag each write changes. It comes after every other in an
// event, whose flags are in order, so a stream that has received the marker
// has received the event.
const markedFlag = "marked"

func marker(n int) string { return fmt.Sprintf("write-%06d", n) }

// chamber returns a chamber of n flags of all three simple types, as the
// writeth write leaves it. A quarter of them have a targeting rule no context
// matches, and another quarter a 50% rollout.
func chamber(n, write int) ([]byte, error) {
	rules := map[string]any{}
	for i := 1; i < n; i++ {
		var flagType string
		var value, other any
		switch i % 3 {
		case 0:
			flagType, value, other = "boolean", i%2 == 0, i%2 != 0
		case 1:
			flagType, value, other = "string", fmt.Sprintf("value-%d", i), "other"
		case 2:
			flagType, value, other = "number", i, -1
		}
		flag := map[string]any{"type": flagType, "value": value}
		switch i % 4 {
		case 1:
			flag["targeting"] = []any{map[string]any{"value": other, "clauses": []any{
				map[string]any{"attribute": "plan", "op": "in", "values": []string{"none"}},
			}}}
		case 2:
			flag["targeting"] = []any{map[string]any{"value": other, "rollout": map[string]any{"percentage": 50}}}
		}
		rules[fmt.Sprintf("flag-%03d", i)] = flag
	}
	rules[markedFlag] = map[string]any{"type": "string", "value": marker(write)}
	return json.Marshal(map[string]any{"rules": rules})
}

// scheme returns the URL scheme the server is reached by.
func (l *load) scheme() string {
	if l.tls != nil {
		return "https"
	}
	return "http"
}

// put writes body to the streams' chamber.
func (l *load) put(ctx context.Context, body []byte) error {
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, l.scheme()+"://"+l.srv.address+"/v1/chambers"+chamberPath, bytes.NewReader(body))
	if err != nil {
		return err
	}
	res, err := l.writer.Do(req)
	if err != nil {
		return err
	}
	defer res.Body.Close()
	answer, err := io.ReadAll(res.Body)
	if err == nil && res.StatusCode >= http.StatusMultipleChoices {
		err = fmt.Errorf("writing %s: %s: %s", chamberPath, res.Status, answer)
	}
	return err
}

// stream opens the ith stream, trying again as realm's SDKs do, and records
// each expected change it receives, until ctx is done.
func (l *load) stream(ctx context.Context, i int) {
	backoff := retry.NewBackoff(time.Second, 30*time.Second)
	events, err := l.open(ctx, i)
	for err != nil {
		if ctx.Err() != nil {
			return
		}
		l.refused.Add(1)
		failed := err // await may read it while the next try sets err
		l.lastErr.Store(&failed)
		if !retry.Sleep(ctx, backoff.Wait()) {
			return
		}
		events, err = l.open(ctx, i)
	}
	defer events.Close()
	defer context.AfterFunc(ctx, func() { events.Close() })()

	var got *change
	buf := make([]byte, 2<<10)
	// seen is what was received since got, as far as a marker may begin in it
	var seen []byte
	for {
		n, err := events.Read(buf)
		if err != nil {
			if ctx.Err() == nil {
				l.dropped.Add(1)
			}
			return
		}
		l.received.Add(int64(n))
		want := l.expected.Load()
		if want == got {
			continue
		}
		seen = append(seen, buf[:n]...)
		if bytes.Contains(seen, want.marker) {
			got, seen = want, seen[:0]
			want.receive(l.run.streams)
		} else if extra := len(seen) - len(want.marker); extra > 0 {
			seen = append(seen[:0], seen[extra:]...)
		}
	}
}

// open opens the ith stream, and returns what it receives: the whole
// connection over HTTP/1.1, so that it costs the client
// no more than it must, and the response's body over HTTP/2.
func (l *load) open(ctx context.Context, i int) (io.ReadCloser, error) {
	method, url, body := http.MethodGet, "/v1/chambers"+chamberPath+"?watch=true", ""
	if l.run.kind == evalStreams {
		method, url = http.MethodPost, "/v1/evaluate"+chamberPath+"?watch=true"
		body = fmt.Sprintf(`{"key":"user-%d","attributes":{"plan":"pro","country":"us"}}`, i)
	}
	req, err := http.NewRequestWithContext(ctx, method, l.scheme()+"://"+l.srv.address+url, strings.NewReader(body))
	if err != nil {
		return nil, err
	}
	req.Header.Set("Accept", "text/event-stream")
	// a browser's, as the server holds a stream's headers while it is open
	req.Header.Set("User-Agent", "Mozilla/5.0 (X11; Linux x86_64) AppleWebKit/537.36 (KHTML, like Gecko) Chrome/140.0.0.0 Safari/537.36")
	if l.run.proto != http1 {
		return l.openHTTP2(req, i)
	}
	conn, err := (&net.Dialer{}).DialContext(ctx, "tcp", l.srv.address)
	if err != nil {
		return nil, err
	}
	if err := req.Write(conn); err != nil {
		conn.Close()
		return nil, err
	}
	status := make([]byte, len("HTTP/1.1 200"))
	if _, err := io.ReadFull(conn, status); err != nil {
		conn.Close()
		return nil, err
	}
	if string(status) != "HTTP/1.1 200" {
		conn.Close()
		return nil, fmt.Errorf("the server answered %q", status)
	}
	return conn, nil
}

// openHTTP2 opens the stream req asks for, the ith, on its HTTP/2 connection.
func (l *load) openHTTP2(req *http.Request, i int) (io.ReadCloser, error) {
	conn, err := l.shared[i/l.run.perConn].get(req.Context(), l)
	if err != nil {
		return nil, err
	}
	res, err := conn.RoundTrip(req)
	if err != nil {
		return nil, err
	}
	if res.ProtoMajor != 2 || res.StatusCode != http.StatusOK {
		res.Body.Close()
		return nil, fmt.Errorf("the server answered %s %s", res.Proto, res.Status)
	}
	return res.Body, nil
}

// sharedConn is an HTTP/2 connection, opened by the first of its streams.
type sharedConn struct {
	mu   sync.Mutex
	conn *http.ClientConn
}

// get returns the connection, opening it unless another stream has and it
// still works.
func (s *sharedConn) get(ctx context.Context, l *load) (*http.ClientConn, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.conn != nil && s.conn.Err() == nil {
		return s.conn, nil
	}
	protocols := new(http.Protocols)
	protocols.SetHTTP2(true)
	protocols.SetUnencryptedHTTP2(true)
	transport := &http.Transport{TLSClientConfig: l.tls.Clone(), Protocols: protocols, DisableCompression: true}
	conn, err := transport.NewClientConn(ctx, l.scheme(), l.srv.address)
	if err != nil {
		return nil, err
	}
	s.conn = conn
	return conn, nil
}
