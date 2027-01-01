package http

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"net/http/httptrace"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"testing/synctest"
	"time"

	"github.com/steviebps/realm/auth"
	"github.com/steviebps/realm/helper/logging"
	"github.com/steviebps/realm/internal/evaluations/evaluationstest"
	realm "github.com/steviebps/realm/pkg"
	"github.com/steviebps/realm/pkg/storage"
	"go.opentelemetry.io/otel"
	sdktrace "go.opentelemetry.io/otel/sdk/trace"
	"go.opentelemetry.io/otel/sdk/trace/tracetest"
)

// TestSlowRequestBodyIsCutOff verifies that a client trickling its request
// body loses the connection once the request timeout passes, instead of
// holding it (and a goroutine) for as long as it likes.
func TestSlowRequestBodyIsCutOff(t *testing.T) {
	stg, err := storage.NewBigCacheStorage(map[string]string{})
	if err != nil {
		t.Fatal(err)
	}
	h, err := NewHandler(context.Background(), HandlerConfig{Chambers: storage.NewChambers(stg, false), RequestTimeout: 300 * time.Millisecond})
	if err != nil {
		t.Fatal(err)
	}
	srv := httptest.NewServer(h)
	t.Cleanup(srv.Close)

	conn, err := net.Dial("tcp", srv.Listener.Addr().String())
	if err != nil {
		t.Fatal(err)
	}
	defer conn.Close()
	// promise 100 bytes, send one
	fmt.Fprint(conn, "POST /v1/chambers/a/ HTTP/1.1\r\nHost: realm\r\nContent-Type: application/json\r\nContent-Length: 100\r\n\r\n{")

	_ = conn.SetReadDeadline(time.Now().Add(5 * time.Second))
	start := time.Now()
	_, err = io.ReadAll(conn) // the response, if any, then EOF when the server hangs up
	if err != nil {
		t.Fatalf("the server held the connection for %v: %v", time.Since(start), err)
	}
}

// TestStalledStreamReaderLosesStream verifies that a watch stream whose client
// stops reading ends once a write cannot complete, freeing its slot.
func TestStalledStreamReaderLosesStream(t *testing.T) {
	old := streamWriteTimeout
	streamWriteTimeout = 100 * time.Millisecond
	t.Cleanup(func() { streamWriteTimeout = old })

	brk := newBroker(0)
	// The stream keeps writing until a write blocks, however much the socket
	// buffers of a client that does not read take (Windows has taken 32 MiB
	// of loopback writes without blocking): each payload differs from the one
	// before and changes at once, so the stream sends event after event.
	payloads := [2][]byte{bytes.Repeat([]byte("x"), 1<<20), bytes.Repeat([]byte("y"), 1<<20)}
	var sent atomic.Int64
	streamed := make(chan struct{})
	srv := httptest.NewServer(withLifecycle(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		streamEvents(w, r, brk, "/a/", false, func(context.Context, *eventBuffer) (streamPayload, error) {
			n := sent.Add(1)
			if n == 1 {
				close(streamed) // subscribed, and producing what it sends
			}
			payload := newStreamPayload("chamber", 0, payloads[n%2])
			payload.changesAt = time.Now()
			return payload, nil
		})
	}), logging.New(io.Discard), time.Second))
	t.Cleanup(srv.Close)

	conn, err := net.Dial("tcp", srv.Listener.Addr().String())
	if err != nil {
		t.Fatal(err)
	}
	defer conn.Close()
	fmt.Fprint(conn, "GET /v1/chambers/a/?watch=true HTTP/1.1\r\nHost: realm\r\n\r\n")

	deadline := time.After(10 * time.Second)
	select {
	case <-streamed:
	case <-deadline:
		t.Fatal("the stream never opened")
	}
	open := func() int {
		brk.mu.Lock()
		defer brk.mu.Unlock()
		return len(brk.subs)
	}
	for open() != 0 {
		select {
		case <-deadline:
			t.Fatalf("the stream outlived a client that stopped reading (%d events produced)", sent.Load())
		case <-time.After(10 * time.Millisecond):
		}
	}
}

// TestStalledStreamReaderLosesStreamOverHTTP2 verifies that write deadlines
// still bound each write of an HTTP/2 stream: a client that stops reading
// (its flow-control window runs out) loses the stream.
func TestStalledStreamReaderLosesStreamOverHTTP2(t *testing.T) {
	old := streamWriteTimeout
	streamWriteTimeout = 100 * time.Millisecond
	t.Cleanup(func() { streamWriteTimeout = old })

	brk := newBroker(0)
	payloads := [2][]byte{bytes.Repeat([]byte("x"), 1<<20), bytes.Repeat([]byte("y"), 1<<20)}
	var sent atomic.Int64
	ended := make(chan struct{})
	srv := httptest.NewUnstartedServer(withLifecycle(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		defer close(ended)
		streamEvents(w, r, brk, "/a/", false, func(context.Context, *eventBuffer) (streamPayload, error) {
			n := sent.Add(1)
			payload := newStreamPayload("chamber", 0, payloads[n%2])
			payload.changesAt = time.Now()
			return payload, nil
		})
	}), logging.New(io.Discard), time.Second))
	srv.EnableHTTP2 = true
	srv.StartTLS()
	t.Cleanup(srv.Close)

	resp, err := srv.Client().Get(srv.URL + "/v1/chambers/a/?watch=true")
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close() // never read
	if resp.ProtoMajor != 2 {
		t.Fatalf("served over %s, want HTTP/2", resp.Proto)
	}
	select {
	case <-ended:
	case <-time.After(10 * time.Second):
		t.Fatalf("the stream outlived a client that stopped reading (%d events produced)", sent.Load())
	}
}

// TestIdleStreamOutlivesWriteTimeout verifies that a watch stream with nothing
// new to send stays open past streamWriteTimeout, which bounds each write, not
// the time between writes. Over HTTP/2 a write deadline resets the stream
// when it passes, whether or not a write is under way, so one left set after
// a write would end every quiet stream.
func TestIdleStreamOutlivesWriteTimeout(t *testing.T) {
	oldTimeout, oldHeartbeat := streamWriteTimeout, heartbeatInterval
	streamWriteTimeout = 50 * time.Millisecond
	heartbeatInterval = 200 * time.Millisecond
	t.Cleanup(func() { streamWriteTimeout, heartbeatInterval = oldTimeout, oldHeartbeat })

	for _, proto := range []int{1, 2} {
		t.Run(fmt.Sprintf("HTTP/%d", proto), func(t *testing.T) {
			brk := newBroker(0)
			srv := httptest.NewUnstartedServer(withLifecycle(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				streamEvents(w, r, brk, "/a/", false, func(context.Context, *eventBuffer) (streamPayload, error) {
					return newStreamPayload("chamber", 0, []byte(`{"rules":{}}`)), nil
				})
			}), logging.New(io.Discard), time.Second))
			srv.EnableHTTP2 = proto == 2
			srv.StartTLS()
			t.Cleanup(srv.Close)

			resp, err := srv.Client().Get(srv.URL + "/v1/chambers/a/?watch=true")
			if err != nil {
				t.Fatal(err)
			}
			defer resp.Body.Close()
			if resp.ProtoMajor != proto {
				t.Fatalf("served over %s, want HTTP/%d", resp.Proto, proto)
			}
			// the event, then two heartbeats, each long after the write
			// before it
			scanner := bufio.NewScanner(resp.Body)
			pings := 0
			for pings < 2 && scanner.Scan() {
				if scanner.Text() == ": ping" {
					pings++
				}
			}
			if pings < 2 {
				t.Fatalf("the stream ended after %d heartbeats: %v", pings, scanner.Err())
			}
		})
	}
}

func TestRequestIDs(t *testing.T) {
	srv := httptest.NewServer(newTestHandler(t))
	t.Cleanup(srv.Close)

	tests := []struct {
		name, sent string
		echoed     bool
	}{
		{"made when missing", "", false},
		{"echoed from a proxy", "req-123:abc", true},
		{"replaced when unsafe", "bad id\twith spaces", false},
		{"replaced when too long", strings.Repeat("a", maxRequestIDLength+1), false},
	}
	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			headers := map[string]string{}
			if test.sent != "" {
				headers[RequestIDHeader] = test.sent
			}
			res, _ := do(t, http.MethodGet, srv.URL+"/v1/chambers/missing/", "", headers)
			got := res.Header.Get(RequestIDHeader)
			if got == "" {
				t.Fatal("no request ID in the response")
			}
			if (got == test.sent) != test.echoed {
				t.Errorf("request ID = %q, sent %q", got, test.sent)
			}
		})
	}
}

// lockedBuffer is a bytes.Buffer safe for a logger and a test to share.
type lockedBuffer struct {
	mu sync.Mutex
	b  bytes.Buffer
}

func (l *lockedBuffer) Write(p []byte) (int, error) {
	l.mu.Lock()
	defer l.mu.Unlock()
	return l.b.Write(p)
}

// lines returns the JSON log lines written so far.
func (l *lockedBuffer) lines(t *testing.T) []map[string]any {
	t.Helper()
	l.mu.Lock()
	defer l.mu.Unlock()
	var out []map[string]any
	for _, line := range bytes.Split(bytes.TrimSpace(l.b.Bytes()), []byte("\n")) {
		if len(line) == 0 {
			continue
		}
		m := map[string]any{}
		if err := json.Unmarshal(line, &m); err != nil {
			t.Fatalf("log line %q: %v", line, err)
		}
		out = append(out, m)
	}
	return out
}

func TestPanicsAreRecoveredAndLogged(t *testing.T) {
	var logs lockedBuffer
	srv := httptest.NewServer(withLifecycle(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/late" {
			w.WriteHeader(http.StatusOK)
			_, _ = w.Write([]byte("partial"))
		}
		panic("boom")
	}), logging.New(&logs), time.Second))
	t.Cleanup(srv.Close)

	res, out := do(t, http.MethodGet, srv.URL+"/early", "", nil)
	if res.StatusCode != http.StatusInternalServerError || len(out.Errors) != 1 {
		t.Fatalf("panic before the response = %d %v, want 500 with an error", res.StatusCode, out.Errors)
	}

	// a panic after the response began aborts it (on a fresh connection, so
	// the client does not retry the request)
	client := &http.Client{Transport: &http.Transport{DisableKeepAlives: true}}
	if res, err := client.Get(srv.URL + "/late"); err == nil {
		_, err = io.ReadAll(res.Body)
		res.Body.Close()
		if err == nil {
			t.Error("a response aborted by a panic read as complete")
		}
	}

	var panics, accesses int
	for _, line := range logs.lines(t) {
		switch line["message"] {
		case "panic serving request":
			panics++
			if line["panic"] != "boom" || line["stack"] == "" || line["request_id"] == "" {
				t.Errorf("panic log = %v", line)
			}
		case "request":
			accesses++
			if line["status"] != float64(http.StatusInternalServerError) && line["path"] == "/early" {
				t.Errorf("access log = %v", line)
			}
		}
	}
	if panics != 2 || accesses != 2 {
		t.Errorf("logged %d panics and %d requests, want 2 and 2", panics, accesses)
	}
}

func TestAccessLogLevels(t *testing.T) {
	var logs lockedBuffer
	status := map[string]int{"/read": 200, "/missing": 404, "/denied": 403, "/broken": 500}
	h := withLifecycle(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if info := requestInfoFrom(r.Context()); info != nil {
			info.actor = "key:ci"
		}
		code, ok := status[r.URL.Path]
		if !ok {
			code = http.StatusNoContent
		}
		w.WriteHeader(code)
	}), logging.New(&logs), time.Second)

	for _, req := range []struct{ method, path, level string }{
		{http.MethodGet, "/read", "debug"},
		{http.MethodGet, "/missing", "debug"},
		{http.MethodPost, "/write", "info"},
		{http.MethodPost, "/v1/evaluate/web/", "debug"}, // evaluation reads
		{http.MethodGet, "/denied", "warn"},
		{http.MethodPost, "/broken", "error"},
	} {
		logs.mu.Lock()
		logs.b.Reset()
		logs.mu.Unlock()
		h.ServeHTTP(httptest.NewRecorder(), httptest.NewRequest(req.method, req.path, nil))
		lines := logs.lines(t)
		if len(lines) != 1 {
			t.Fatalf("%s %s logged %d lines", req.method, req.path, len(lines))
		}
		if got := lines[0]["level"]; got != req.level || lines[0]["actor"] != "key:ci" || lines[0]["status"] == nil {
			t.Errorf("%s %s logged %v, want level %s", req.method, req.path, lines[0], req.level)
		}
	}
}

// countingStorage counts reads of each key and can delay or fail them.
type countingStorage struct {
	storage.Storage
	mu    sync.Mutex
	gets  map[string]int
	delay time.Duration
	fail  atomic.Bool
}

func (c *countingStorage) Get(ctx context.Context, key string) (*storage.StorageEntry, error) {
	c.mu.Lock()
	if c.gets == nil {
		c.gets = map[string]int{}
	}
	c.gets[key]++
	c.mu.Unlock()
	if c.fail.Load() {
		return nil, errors.New("storage unavailable")
	}
	time.Sleep(c.delay) //sleepcheck:allow the latency of slow storage
	return c.Storage.Get(ctx, key)
}

func (c *countingStorage) count(key string) int {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.gets[key]
}

func (c *countingStorage) reset() {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.gets = nil
}

// TestStreamsShareReads verifies that a write wakes every stream on a path
// without each reading storage itself.
func TestStreamsShareReads(t *testing.T) {
	raw, err := storage.NewBigCacheStorage(map[string]string{})
	if err != nil {
		t.Fatal(err)
	}
	stg := &countingStorage{Storage: raw, delay: 50 * time.Millisecond}
	h, err := NewHandler(context.Background(), HandlerConfig{Chambers: storage.NewChambers(stg, false)})
	if err != nil {
		t.Fatal(err)
	}
	srv := httptest.NewServer(h)
	t.Cleanup(srv.Close)
	putChamber(t, srv.URL, "a", `{"rules":{"f":{"type":"string","value":"one"}}}`)

	const streams = 20
	var all []<-chan string
	for range streams {
		res, err := http.Get(srv.URL + "/v1/chambers/a/?watch=true")
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { res.Body.Close() })
		events := dataEvents(bufio.NewScanner(res.Body))
		waitData(t, events, 5*time.Second)
		all = append(all, events)
	}

	stg.reset()
	putChamber(t, srv.URL, "a", `{"rules":{"f":{"type":"string","value":"two"}}}`)
	for _, events := range all {
		if got := waitData(t, events, 5*time.Second); !strings.Contains(got, `"two"`) {
			t.Fatalf("stream got %s", got)
		}
	}
	// the write itself reads the chamber once, to check it
	if reads := stg.count("/a/"); reads > 3 {
		t.Errorf("%d streams made %d reads of the changed chamber, want them to share", streams, reads)
	}
}

// gatedStorage blocks its first read until release is closed, returning the
// value stored when the read began. It closes began once that read has its
// value.
type gatedStorage struct {
	storage.Storage
	calls          atomic.Int32
	began, release chan struct{}
}

func (g *gatedStorage) Get(ctx context.Context, key string) (*storage.StorageEntry, error) {
	e, err := g.Storage.Get(ctx, key)
	if g.calls.Add(1) == 1 {
		close(g.began)
		<-g.release
	}
	return e, err
}

// TestSharedReadsNeverServeAReadBegunBeforeAChange verifies that a stream
// woken by a change does not share a read that started before it.
func TestSharedReadsNeverServeAReadBegunBeforeAChange(t *testing.T) {
	ctx := context.Background()
	raw := newBigCache(t)
	chamber := func(v string) []byte {
		return []byte(`{"rules":{"v":{"type":"string","value":"` + v + `"}}}`)
	}
	if err := raw.Put(ctx, storage.StorageEntry{Key: "/a/", Value: chamber("old")}); err != nil {
		t.Fatal(err)
	}
	gated := &gatedStorage{Storage: raw, began: make(chan struct{}), release: make(chan struct{})}
	brk := newBroker(0)
	reader := newChamberReader(storage.NewChambers(gated, false), brk, 5*time.Second)

	before := make(chan string, 1)
	go func() {
		c, err := reader.Watched(ctx, "/a/")
		if err != nil {
			before <- err.Error()
			return
		}
		before <- string(c.event)
	}()
	<-gated.began

	if err := raw.Put(ctx, storage.StorageEntry{Key: "/a/", Value: chamber("new")}); err != nil {
		t.Fatal(err)
	}
	brk.Notify("/a/")

	c, err := reader.Watched(ctx, "/a/")
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(c.event), `"new"`) {
		t.Errorf("a read after the change returned %s", c.event)
	}
	close(gated.release)
	if got := <-before; !strings.Contains(got, `"old"`) {
		t.Errorf("the read begun before the change returned %s", got)
	}
}

// TestSharedReadsAreBounded verifies that reads of more paths than the shared
// reads may hold are still served, read without being kept: evaluate keys
// are public, so anyone may evaluate as many paths as they like.
func TestSharedReadsAreBounded(t *testing.T) {
	old := maxSharedReads
	maxSharedReads = 4
	t.Cleanup(func() { maxSharedReads = old })

	ctx := context.Background()
	raw := newBigCache(t)
	if err := raw.Put(ctx, storage.StorageEntry{Key: "/a/", Value: []byte(`{"rules":{"v":{"type":"string","value":"a"}}}`)}); err != nil {
		t.Fatal(err)
	}
	reader := newChamberReader(storage.NewChambers(raw, true), newBroker(0), 5*time.Second)
	for i := range 20 {
		path := fmt.Sprintf("/a/missing%d/", i)
		if _, err := reader.Evaluate(ctx, path, realm.EvaluationContext{}, true); !errors.As(err, new(*storage.NotFoundError)) {
			t.Fatalf("evaluate %s: %v, want not found", path, err)
		}
	}
	ev, err := reader.Evaluate(ctx, "/a/", realm.EvaluationContext{}, true)
	if err != nil || ev.flags["v"].Value != "a" {
		t.Fatalf("evaluate /a/ past the bound = %v, %v", ev.flags, err)
	}
	g := reader.views.cur
	if len(g.layers) > maxSharedReads || len(g.views) > maxSharedReads {
		t.Errorf("shared reads hold %d layers and %d views, want at most %d each", len(g.layers), len(g.views), maxSharedReads)
	}
}

// TestStreamsSurviveStorageFailures verifies that a stream whose payload
// cannot be produced stays open and delivers it once it can.
func TestStreamsSurviveStorageFailures(t *testing.T) {
	brk := newBroker(0)
	var failing atomic.Bool
	failed := make(chan struct{}, 1)
	var value atomic.Value
	value.Store("one")
	srv := httptest.NewServer(withLifecycle(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		streamEvents(w, r, brk, "/a/", false, func(context.Context, *eventBuffer) (streamPayload, error) {
			if failing.Load() {
				select {
				case failed <- struct{}{}:
				default:
				}
				return streamPayload{}, errors.New("storage unavailable")
			}
			return newStreamPayload("chamber", 0, []byte(value.Load().(string))), nil
		})
	}), logging.New(io.Discard), time.Second))
	t.Cleanup(srv.Close)

	res, err := http.Get(srv.URL + "/v1/chambers/a/?watch=true")
	if err != nil {
		t.Fatal(err)
	}
	defer res.Body.Close()
	events := dataEvents(bufio.NewScanner(res.Body))
	if got := waitData(t, events, 2*time.Second); got != "one" {
		t.Fatalf("first event = %q", got)
	}

	failing.Store(true)
	value.Store("two")
	brk.Notify("/a/")
	select {
	case <-failed:
	case <-time.After(5 * time.Second):
		t.Fatal("the stream did not read the change it was told of")
	}
	failing.Store(false)
	// no further change is announced: the stream retries on its own
	if got := waitData(t, events, 5*time.Second); got != "two" {
		t.Fatalf("event after recovery = %q", got)
	}
}

// TestClientErrorsAreNotLoggedAsErrors verifies that a client's mistake (a
// read of a chamber that does not exist) yields one access log line with the
// reason, and no error line, while a server error is logged as one.
func TestClientErrorsAreNotLoggedAsErrors(t *testing.T) {
	var logs lockedBuffer
	raw, err := storage.NewBigCacheStorage(map[string]string{})
	if err != nil {
		t.Fatal(err)
	}
	stg := &countingStorage{Storage: raw}
	ctx := logging.New(&logs).WithContext(context.Background())
	h, err := NewHandler(ctx, HandlerConfig{Chambers: storage.NewChambers(stg, false)})
	if err != nil {
		t.Fatal(err)
	}
	levels := func(path string) (map[string]int, string) {
		t.Helper()
		logs.mu.Lock()
		logs.b.Reset()
		logs.mu.Unlock()
		h.ServeHTTP(httptest.NewRecorder(), httptest.NewRequest(http.MethodGet, path, nil))
		got := map[string]int{}
		reason := ""
		for _, line := range logs.lines(t) {
			got[line["level"].(string)]++
			if line["message"] == "request" {
				reason, _ = line["error"].(string)
			}
		}
		return got, reason
	}

	// (storage logs its own debug lines)
	got, reason := levels("/v1/chambers/missing/")
	if got["error"] != 0 || got["warn"] != 0 || !strings.Contains(reason, "missing") {
		t.Errorf("missing chamber logged %v with reason %q, want no errors and the reason in the access line", got, reason)
	}

	stg.fail.Store(true)
	got, _ = levels("/v1/chambers/missing/")
	if got["error"] != 2 {
		t.Errorf("storage failure logged %v, want the failure and the access line as errors", got)
	}
}

// TestRequestsAreCounted checks that handler.counter counts every request,
// whether it succeeds or fails.
func TestRequestsAreCounted(t *testing.T) {
	counted := func() (n int64) {
		for _, dp := range evaluationstest.Points(t, "handler.counter") {
			n += dp.Value
		}
		return n
	}
	before := counted()
	h := newTestHandler(t)
	for _, path := range []string{"/healthz", "/v1/chambers/missing/"} {
		serve(t, h, http.MethodGet, path, nil)
	}
	if got := counted() - before; got != 2 {
		t.Errorf("handler.counter rose by %d, want both requests", got)
	}
}

// TestSpansNeverHoldSignInCredentials checks that the span of a sign-in
// callback, whose query holds the provider's authorization code, does not
// export that query.
func TestSpansNeverHoldSignInCredentials(t *testing.T) {
	spans := tracetest.NewSpanRecorder()
	prev := otel.GetTracerProvider()
	tp := sdktrace.NewTracerProvider(sdktrace.WithSpanProcessor(spans))
	otel.SetTracerProvider(tp)
	t.Cleanup(func() {
		otel.SetTracerProvider(prev)
		// otel's default provider goes on forwarding to the first one set, so
		// without a shutdown later tests' spans would still be recorded.
		_ = tp.Shutdown(context.Background())
	})

	serve(t, newTestHandler(t), http.MethodGet, auth.CallbackPath+"test?code=secret-code&state=secret-state", nil)

	ended := spans.Ended()
	if len(ended) != 1 {
		t.Fatalf("%d spans ended, want the callback's", len(ended))
	}
	for _, kv := range ended[0].Attributes() {
		if v := kv.Value.String(); strings.Contains(v, "secret-") {
			t.Errorf("the span holds %s=%q", kv.Key, v)
		}
	}
}

// TestConnectionOutlivesASlowRequest checks that a request that takes longer
// than the request timeout leaves its connection fit for the next: a proxy
// sends other clients' requests over it.
func TestConnectionOutlivesASlowRequest(t *testing.T) {
	const timeout = time.Second
	for _, body := range []string{"", "{}"} {
		t.Run(fmt.Sprintf("body %q", body), func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				c := httptest.NewTestServer(t, withLifecycle(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
					_, _ = io.Copy(io.Discard, r.Body)
					if r.URL.Path == "/slow" {
						time.Sleep(2 * timeout)
					}
					if err := r.Context().Err(); err != nil {
						w.WriteHeader(http.StatusInternalServerError)
					}
				}), logging.New(io.Discard), timeout)).Client()

				for i, path := range []string{"/slow", "/next"} {
					var reused bool
					ctx := httptrace.WithClientTrace(t.Context(), &httptrace.ClientTrace{GotConn: func(info httptrace.GotConnInfo) { reused = info.Reused }})
					req, err := http.NewRequestWithContext(ctx, http.MethodPost, "http://realm.test"+path, strings.NewReader(body))
					if err != nil {
						t.Fatal(err)
					}
					resp, err := c.Do(req)
					if err != nil {
						t.Fatal(err)
					}
					_, _ = io.Copy(io.Discard, resp.Body)
					resp.Body.Close()
					if resp.StatusCode != http.StatusOK {
						t.Errorf("%s: its context was canceled", path)
					}
					if want := i > 0; reused != want {
						t.Errorf("%s: reused a connection = %t, want %t", path, reused, want)
					}
				}
			})
		})
	}
}

// TestRaisedPanicIsLoggedAsItBegan checks that a panic raised in a handler from
// a goroutine it waits for is logged as the handler's own is: its value alone,
// and the stack of where it began.
func TestRaisedPanicIsLoggedAsItBegan(t *testing.T) {
	stg := &panicOnce{Storage: newBigCache(t)}
	h := http.HandlerFunc(func(_ http.ResponseWriter, r *http.Request) {
		err := storage.Update(r.Context(), stg, []string{"/a/"}, func(map[string]*storage.StorageEntry) ([]storage.Op, error) { return nil, nil })
		t.Errorf("Update = %v, want its read's panic", err)
	})
	var logs lockedBuffer
	withLifecycle(h, logging.New(&logs), time.Second).ServeHTTP(httptest.NewRecorder(), httptest.NewRequest(http.MethodGet, "/", nil))
	line := logs.lines(t)[0]
	if stack, _ := line["stack"].(string); line["panic"] != "boom" || !strings.Contains(stack, "panicOnce") {
		t.Errorf("logged panic %q with stack %q, want boom and where it began", line["panic"], stack)
	}
}
