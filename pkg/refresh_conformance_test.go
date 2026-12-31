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
// testing/synctest's virtual clock, which starts at the cases' epoch
// (2000-01-01T00:00:00Z), against a server in memory.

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
	Chamber *string           `json:"chamber"`
	Status  int               `json:"status"`
	Headers map[string]string `json:"headers"`
	Body    *string           `json:"body"`
	Events  []refreshEvent    `json:"events"`
	Close   int64             `json:"close"`
	Silent  bool              `json:"silent"`
	Hang    bool              `json:"hang"`
}

type refreshEvent struct {
	Event   string  `json:"event"`
	Chamber *string `json:"chamber"`
	Data    string  `json:"data"`
	At      int64   `json:"at"`
}

func ms(n int64) time.Duration { return time.Duration(n) * time.Millisecond }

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
	time.Sleep(ms(tc.End))
	synctest.Wait()
	if got, want := msg(rlm), tc.Exchanges[len(tc.Exchanges)-1].Serves; got != want {
		t.Errorf("after the last exchange, the client serves %q, want %q", got, want)
	}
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
	next int
	last time.Time
}

func (s *scriptedServer) made() int {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.next
}

func (s *scriptedServer) RoundTrip(req *http.Request) (*http.Response, error) {
	kind := "read"
	if req.URL.Query().Get("watch") == "true" {
		kind = "watch"
	}
	s.mu.Lock()
	now := time.Now()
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
	return answer(req, x.Respond)
}

// answer makes the response r describes, once req ends when r hangs.
func answer(req *http.Request, r refreshResponse) (*http.Response, error) {
	switch {
	case r.Hang:
		<-req.Context().Done()
		return nil, req.Context().Err()
	case r.Chamber != nil:
		return respond(req, http.StatusOK, nil, fmt.Sprintf(`{"data":%s}`, chamberJSON(*r.Chamber))), nil
	case r.Status != 0:
		return respond(req, r.Status, r.Headers, fmt.Sprintf(`{"errors":[%q]}`, http.StatusText(r.Status))), nil
	case r.Body != nil:
		return respond(req, http.StatusOK, nil, *r.Body), nil
	}
	pr, pw := io.Pipe()
	go stream(req.Context(), pw, r)
	res := respond(req, http.StatusOK, nil, "")
	res.Header.Set("Content-Type", "text/event-stream")
	res.Body = pr
	return res, nil
}

// stream writes r's events to w at their times, and a heartbeat every 30
// seconds unless r is silent, until r closes the stream or ctx ends.
func stream(ctx context.Context, w *io.PipeWriter, r refreshResponse) {
	if !r.Silent {
		go func() {
			beat := time.NewTicker(30 * time.Second)
			defer beat.Stop()
			for {
				select {
				case <-ctx.Done():
					return
				case <-beat.C:
					if _, err := io.WriteString(w, ": ping\n\n"); err != nil {
						return
					}
				}
			}
		}()
	}
	start := time.Now()
	until := func(at int64) bool {
		select {
		case <-ctx.Done():
			return false
		case <-time.After(time.Until(start.Add(ms(at)))):
			return true
		}
	}
	for _, ev := range r.Events {
		if !until(ev.At) {
			break
		}
		data := ev.Data
		if ev.Chamber != nil {
			data = chamberJSON(*ev.Chamber)
		}
		_, _ = fmt.Fprintf(w, "event: %s\ndata: %s\n\n", ev.Event, data)
	}
	if r.Close > 0 && until(r.Close) {
		_ = w.Close()
		return
	}
	<-ctx.Done()
	_ = w.CloseWithError(ctx.Err())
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
