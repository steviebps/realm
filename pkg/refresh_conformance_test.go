package realm

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"os"
	"strings"
	"sync"
	"testing"
	"testing/synctest"
	"time"

	"github.com/rs/zerolog"
	"github.com/steviebps/realm/client"
)

// The cases of sdk/conformance/refresh.json, which the TypeScript SDK runs
// too (test/refresh.test.ts): a scripted server, and the requests a client
// must make to it, when, and what it serves meanwhile. They run on
// testing/synctest's virtual clock, against a server in memory.

type refreshCase struct {
	Name            string            `json:"name"`
	Streaming       bool              `json:"streaming"`
	PollingInterval int64             `json:"pollingInterval"`
	End             int64             `json:"end"`
	Exchanges       []refreshExchange `json:"exchanges"`
}

type refreshExchange struct {
	Request string          `json:"request"`
	After   [2]int64        `json:"after"`
	Respond refreshResponse `json:"respond"`
	Serves  string          `json:"serves"`
}

type refreshResponse struct {
	Chamber   *string           `json:"chamber"`
	Status    int               `json:"status"`
	Headers   map[string]string `json:"headers"`
	Body      json.RawMessage   `json:"body"`
	Events    []refreshEvent    `json:"events"`
	Close     *int64            `json:"close"`
	Heartbeat *bool             `json:"heartbeat"`
}

type refreshEvent struct {
	Event   string          `json:"event"`
	Chamber *string         `json:"chamber"`
	Data    json.RawMessage `json:"data"`
	At      int64           `json:"at"`
}

func ms(n int64) time.Duration { return time.Duration(n) * time.Millisecond }

// msgChamber is the chamber whose string flag msg is value.
func msgChamber(value string) string {
	b, _ := json.Marshal(map[string]any{"rules": map[string]any{"msg": map[string]any{"type": "string", "value": value}}})
	return string(b)
}

// raw is data as the cases write it: a string as written, else its JSON.
func raw(data json.RawMessage) string {
	var s string
	if json.Unmarshal(data, &s) == nil {
		return s
	}
	return string(data)
}

func TestRefreshConformance(t *testing.T) {
	b, err := os.ReadFile("../sdk/conformance/refresh.json")
	if err != nil {
		t.Fatal(err)
	}
	var file struct {
		Cases []refreshCase `json:"cases"`
	}
	if err := json.Unmarshal(b, &file); err != nil {
		t.Fatal(err)
	}
	for _, tc := range file.Cases {
		t.Run(tc.Name, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) { runRefreshCase(t, tc) })
		})
	}
}

func runRefreshCase(t *testing.T, tc refreshCase) {
	srv := &scriptedServer{t: t, exchanges: tc.Exchanges, last: time.Now(), done: make(chan struct{})}
	c, err := client.NewHttpClient(&client.HttpClientConfig{Address: "http://realm.test", Transport: srv})
	if err != nil {
		t.Fatal(err)
	}
	rlm, err := NewRealm(WithHttpClient(c), WithPath("app"), WithLogger(zerolog.Nop()),
		WithPollingInterval(ms(tc.PollingInterval)), WithStreaming(tc.Streaming))
	if err != nil {
		t.Fatal(err)
	}
	srv.serving = func() string { return msg(rlm) }
	_ = rlm.Start()
	defer rlm.Stop()

	select {
	case <-srv.done:
	case <-time.After(24 * time.Hour):
		t.Fatalf("the client made %d of the %d requests in a day", srv.made(), len(tc.Exchanges))
	}
	// the case runs until its end, its last event, or its stream's close
	last := tc.Exchanges[len(tc.Exchanges)-1]
	end := tc.End
	for _, ev := range last.Respond.Events {
		end = max(end, ev.At)
	}
	if last.Respond.Close != nil {
		end = max(end, *last.Respond.Close)
	}
	time.Sleep(ms(end))
	synctest.Wait()
	if got := msg(rlm); got != last.Serves {
		t.Errorf("after the last exchange, the client serves %q, want %q", got, last.Serves)
	}
	srv.finish()
}

// scriptedServer answers the client's requests as a case's exchanges say,
// checking each is the one expected, when expected.
type scriptedServer struct {
	t         *testing.T
	exchanges []refreshExchange
	serving   func() string
	done      chan struct{}

	mu sync.Mutex
	// next is the index of the next exchange, and last when the previous
	// request came.
	next     int
	last     time.Time
	finished bool
}

func (s *scriptedServer) made() int {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.next
}

// finish ends the case: later requests are the client's, stopping.
func (s *scriptedServer) finish() {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.finished = true
}

func (s *scriptedServer) RoundTrip(req *http.Request) (*http.Response, error) {
	kind := "read"
	if req.URL.Query().Get("watch") == "true" {
		kind = "watch"
	}
	s.mu.Lock()
	now := time.Now()
	if s.finished {
		s.mu.Unlock()
		return nil, context.Canceled
	}
	if s.next == len(s.exchanges) {
		s.mu.Unlock()
		s.t.Errorf("an unexpected %s, %v after the last request", kind, now.Sub(s.last))
		return respond(req, http.StatusTeapot, nil, ""), nil
	}
	i := s.next
	x := s.exchanges[i]
	elapsed := now.Sub(s.last)
	s.next++
	s.last = now
	if s.next == len(s.exchanges) {
		close(s.done)
	}
	s.mu.Unlock()

	if req.URL.Path != "/v1/chambers/app/" {
		s.t.Errorf("request %d: path %q, want /v1/chambers/app/", i+1, req.URL.Path)
	}
	if kind != x.Request {
		s.t.Errorf("request %d: a %s, want a %s", i+1, kind, x.Request)
	}
	if elapsed < ms(x.After[0]) || elapsed > ms(x.After[1]) {
		s.t.Errorf("request %d (%s): %v after the previous one, want %v to %v", i+1, kind, elapsed, ms(x.After[0]), ms(x.After[1]))
	}
	if i > 0 {
		if got, want := s.serving(), s.exchanges[i-1].Serves; got != want {
			s.t.Errorf("before request %d, the client serves %q, want %q", i+1, got, want)
		}
	}
	return s.answer(req, x.Respond), nil
}

// answer makes the response r describes.
func (s *scriptedServer) answer(req *http.Request, r refreshResponse) *http.Response {
	switch {
	case r.Chamber != nil:
		return respond(req, http.StatusOK, nil, fmt.Sprintf(`{"data":%s}`, msgChamber(*r.Chamber)))
	case r.Status != 0:
		return respond(req, r.Status, r.Headers, fmt.Sprintf(`{"errors":[%q]}`, http.StatusText(r.Status)))
	case r.Body != nil:
		var text string
		if json.Unmarshal(r.Body, &text) == nil {
			res := respond(req, http.StatusOK, nil, text)
			res.Header.Set("Content-Type", "text/html")
			return res
		}
		return respond(req, http.StatusOK, nil, string(r.Body))
	}
	pr, pw := io.Pipe()
	go stream(req.Context(), pw, r)
	res := respond(req, http.StatusOK, nil, "")
	res.Header.Set("Content-Type", "text/event-stream")
	res.Body = pr
	return res
}

// stream writes r's events to w at their times, a heartbeat every 30
// seconds unless r turns them off, until r closes the stream or ctx ends.
func stream(ctx context.Context, w *io.PipeWriter, r refreshResponse) {
	start := time.Now()
	type write struct {
		at   time.Duration
		text string
	}
	var writes []write
	for _, ev := range r.Events {
		data := raw(ev.Data)
		if ev.Chamber != nil {
			data = msgChamber(*ev.Chamber)
		}
		writes = append(writes, write{ms(ev.At), fmt.Sprintf("event: %s\ndata: %s\n\n", ev.Event, data)})
	}
	heartbeat := r.Heartbeat == nil || *r.Heartbeat
	nextBeat := 30 * time.Second
	for {
		until := time.Duration(1<<62 - 1)
		if len(writes) > 0 {
			until = writes[0].at
		}
		if heartbeat {
			until = min(until, nextBeat)
		}
		if r.Close != nil {
			until = min(until, ms(*r.Close))
		}
		if until == time.Duration(1<<62-1) {
			<-ctx.Done()
			_ = w.CloseWithError(ctx.Err())
			return
		}
		timer := time.NewTimer(time.Until(start.Add(until)))
		select {
		case <-ctx.Done():
			timer.Stop()
			_ = w.CloseWithError(ctx.Err())
			return
		case <-timer.C:
		}
		switch {
		case len(writes) > 0 && writes[0].at == until:
			_, _ = io.WriteString(w, writes[0].text)
			writes = writes[1:]
		case r.Close != nil && ms(*r.Close) == until:
			_ = w.Close()
			return
		default:
			_, _ = io.WriteString(w, ": ping\n\n")
			nextBeat += 30 * time.Second
		}
	}
}

// respond makes a response to req, whose body is body.
func respond(req *http.Request, status int, headers map[string]string, body string) *http.Response {
	h := http.Header{"Content-Type": {"application/json"}}
	for k, v := range headers {
		h.Set(k, v)
	}
	return &http.Response{
		StatusCode: status,
		Status:     fmt.Sprintf("%d %s", status, http.StatusText(status)),
		Proto:      "HTTP/1.1", ProtoMajor: 1, ProtoMinor: 1,
		Header:  h,
		Body:    io.NopCloser(strings.NewReader(body)),
		Request: req,
	}
}
