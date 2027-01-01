package http

import (
	"bufio"
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"testing"
	"testing/synctest"
	"time"

	"github.com/steviebps/realm/pkg/storage"
)

func newTestHandler(t *testing.T) http.Handler {
	t.Helper()
	stg, err := storage.NewBigCacheStorage(map[string]string{})
	if err != nil {
		t.Fatalf("could not create storage: %v", err)
	}
	h, err := NewHandler(context.Background(), HandlerConfig{Chambers: storage.NewChambers(stg, false), RequestTimeout: DefaultHandlerTimeout})
	if err != nil {
		t.Fatalf("could not create handler: %v", err)
	}
	return h
}

func putChamber(t testing.TB, baseURL, path, body string) {
	t.Helper()
	resp, err := http.Post(baseURL+"/v1/chambers/"+path, "application/json", strings.NewReader(body))
	if err != nil {
		t.Fatalf("put %q: %v", path, err)
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusCreated {
		t.Fatalf("put %q: expected 201, got %d", path, resp.StatusCode)
	}
}

// dataEvents reads an SSE body and emits the payload of each `data:` line.
func dataEvents(scanner *bufio.Scanner) <-chan string {
	return fieldLines(scanner, "data")
}

func fieldLines(scanner *bufio.Scanner, field string) <-chan string {
	prefix := field + ":"
	out := make(chan string)
	go func() {
		defer close(out)
		for scanner.Scan() {
			line := scanner.Text()
			if strings.HasPrefix(line, prefix) {
				out <- strings.TrimSpace(strings.TrimPrefix(line, prefix))
			}
		}
	}()
	return out
}

func waitData(t *testing.T, events <-chan string, timeout time.Duration) string {
	t.Helper()
	select {
	case d, ok := <-events:
		if !ok {
			t.Fatal("event stream closed unexpectedly")
		}
		return d
	case <-time.After(timeout):
		t.Fatal("timed out waiting for an SSE event")
		return ""
	}
}

func TestStreamChamberPushesInitialAndUpdates(t *testing.T) {
	srv := httptest.NewServer(newTestHandler(t))
	defer srv.Close()

	putChamber(t, srv.URL, "root", `{"rules":{"flag":{"type":"string","value":"one"}}}`)

	req, _ := http.NewRequest(http.MethodGet, srv.URL+"/v1/chambers/root?watch=true", nil)
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatalf("open stream: %v", err)
	}
	defer resp.Body.Close()

	if ct := resp.Header.Get("Content-Type"); !strings.HasPrefix(ct, "text/event-stream") {
		t.Fatalf("expected text/event-stream, got %q", ct)
	}

	events := dataEvents(bufio.NewScanner(resp.Body))

	if first := waitData(t, events, 2*time.Second); !strings.Contains(first, `"one"`) {
		t.Fatalf("initial event missing seeded value: %s", first)
	}

	putChamber(t, srv.URL, "root", `{"rules":{"flag":{"type":"string","value":"two"}}}`)

	if second := waitData(t, events, 2*time.Second); !strings.Contains(second, `"two"`) {
		t.Fatalf("update event missing new value: %s", second)
	}
}

// TestStreamChamberFramesMultiLinePayloads checks that a chamber stored
// pretty-printed (edited by hand, or written by a tool that formats JSON)
// reaches clients whole. Every line of an event's payload must be a data
// field: a client takes any other line for a field it does not know and
// drops it, and is left with a fragment of the chamber.
func TestStreamChamberFramesMultiLinePayloads(t *testing.T) {
	stg, err := storage.NewBigCacheStorage(map[string]string{})
	if err != nil {
		t.Fatal(err)
	}
	h, err := NewHandler(context.Background(), HandlerConfig{Chambers: storage.NewChambers(stg, false)})
	if err != nil {
		t.Fatal(err)
	}
	srv := httptest.NewServer(h)
	defer srv.Close()

	pretty := "{\n  \"rules\": {\n    \"flag\": {\n      \"type\": \"string\",\n      \"value\": \"one\"\n    }\n  }\n}\n"
	if err := stg.Put(context.Background(), storage.StorageEntry{Key: "/root/", Value: []byte(pretty)}); err != nil {
		t.Fatal(err)
	}

	resp, err := http.Get(srv.URL + "/v1/chambers/root?watch=true")
	if err != nil {
		t.Fatalf("open stream: %v", err)
	}
	defer resp.Body.Close()
	stop := time.AfterFunc(5*time.Second, func() { resp.Body.Close() })
	defer stop.Stop()

	// read the first event as a client does
	var data, stray []string
	scanner := bufio.NewScanner(resp.Body)
	for scanner.Scan() {
		line := scanner.Text()
		switch {
		case line == "" && len(data) > 0:
		case line == "", strings.HasPrefix(line, "event:"), strings.HasPrefix(line, ":"):
			continue
		case strings.HasPrefix(line, "data:"):
			data = append(data, strings.TrimPrefix(strings.TrimPrefix(line, "data:"), " "))
			continue
		default:
			stray = append(stray, line)
			continue
		}
		break
	}
	if len(stray) > 0 {
		t.Errorf("lines of the event that are not fields: %q", stray)
	}
	var chamber struct {
		Rules map[string]struct{ Value string }
	}
	if err := json.Unmarshal([]byte(strings.Join(data, "\n")), &chamber); err != nil || chamber.Rules["flag"].Value != "one" {
		t.Errorf("event data = %q, which does not hold the chamber (%v)", data, err)
	}
}

// TestOpenStreamOrder checks that openStream subscribes before it prepares,
// prepares before the response starts, refuses with the right status at each
// step, and undoes each step when a later one fails, panics, or the stream
// closes.
func TestOpenStreamOrder(t *testing.T) {
	ctx := context.Background()
	var steps []string
	subscribe := func(ok bool) func() (<-chan struct{}, func(), bool) {
		return func() (<-chan struct{}, func(), bool) {
			steps = append(steps, "subscribe")
			return make(chan struct{}), func() { steps = append(steps, "unsubscribe") }, ok
		}
	}
	prepare := func(outcome string) func(http.ResponseWriter) (http.ResponseWriter, func(), bool) {
		return func(w http.ResponseWriter) (http.ResponseWriter, func(), bool) {
			if w.(*httptest.ResponseRecorder).Code != http.StatusOK || len(w.Header()) != 0 {
				t.Error("prepare ran after the response started")
			}
			steps = append(steps, "prepare")
			switch outcome {
			case "refuse":
				w.WriteHeader(http.StatusRequestEntityTooLarge)
				return nil, nil, false
			case "panic":
				panic("prepare failed")
			}
			return w, func() { steps = append(steps, "end") }, true
		}
	}

	tests := []struct {
		name       string
		canStream  bool
		subscribe  bool
		prepare    string
		wantStatus int
		opens      bool
		wantSteps  []string
	}{
		{"cannot stream", false, true, "open", http.StatusInternalServerError, false, nil},
		{"no room", true, false, "open", http.StatusServiceUnavailable, false, []string{"subscribe"}},
		{"prepare refuses", true, true, "refuse", http.StatusRequestEntityTooLarge, false, []string{"subscribe", "prepare", "unsubscribe"}},
		// the request lifecycle recovers the panic and responds 500
		{"prepare panics", true, true, "panic", http.StatusOK, false, []string{"subscribe", "prepare", "unsubscribe"}},
		{"opens", true, true, "open", http.StatusOK, true, []string{"subscribe", "prepare", "end", "unsubscribe"}},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			steps = nil
			rec := httptest.NewRecorder()
			var w http.ResponseWriter = rec
			if !tt.canStream {
				w = struct{ http.ResponseWriter }{rec} // hides Flush
			}
			var st *eventStream
			func() {
				defer func() {
					if v := recover(); (v != nil) != (tt.prepare == "panic") {
						t.Errorf("recovered %v", v)
					}
				}()
				st = openStream(ctx, w, StreamDrain{}, subscribe(tt.subscribe), prepare(tt.prepare))
			}()
			if (st != nil) != tt.opens {
				t.Fatalf("opened = %v, want %v", st != nil, tt.opens)
			}
			if st != nil {
				st.close()
			}
			if rec.Code != tt.wantStatus {
				t.Errorf("status = %d, want %d", rec.Code, tt.wantStatus)
			}
			if !slices.Equal(steps, tt.wantSteps) {
				t.Errorf("steps = %v, want %v", steps, tt.wantSteps)
			}
		})
	}
}

// failingWriter is a discardWriter whose every write of a body fails.
type failingWriter struct{ discardWriter }

func (*failingWriter) Write(b []byte) (int, error) {
	if len(b) == 0 {
		return 0, nil
	}
	return 0, errors.New("stream closed")
}

// TestStreamKeepsTextOfFailedWrite checks that what a stream failed to write
// is not handed to another stream to build its event in: an HTTP/2 connection
// may still be sending it, and would send the other stream's flags.
func TestStreamKeepsTextOfFailedWrite(t *testing.T) {
	r := httptest.NewRequestWithContext(t.Context(), http.MethodPost, "/v1/evaluate/a/?watch=true", nil)
	var built *eventBuffer
	w := &failingWriter{discardWriter{header: http.Header{}}}
	streamEvents(w, r, newBroker(0), "/a/", true, func(_ context.Context, buf *eventBuffer) (streamPayload, error) {
		built = buf
		return buf.writeFlags(1), nil
	})
	if built == nil {
		t.Fatal("the stream built no event")
	}
	if cap(built.text) != 0 {
		t.Error("the buffer went back to the pool with the text of the failed write")
	}
}

// TestStreamsDrain verifies that once a server starts shutting down, each of
// its streams ends at a random moment within the drain period, so their
// clients reconnect elsewhere a few at a time rather than all at once, and
// that they all end at once when the period is zero.
func TestStreamsDrain(t *testing.T) {
	const streams = 20
	for _, period := range []time.Duration{0, time.Minute} {
		t.Run(period.String(), func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				start := make(chan struct{})
				brk := newBroker(0)
				brk.drain = StreamDrain{Start: start, Period: period}
				ended := make(chan time.Time, streams)
				for range streams {
					go func() {
						r := httptest.NewRequestWithContext(t.Context(), http.MethodGet, "/v1/chambers/a/?watch=true", nil)
						// a writer with no network, so the stream runs in the bubble
						streamEvents(&discardWriter{header: http.Header{}}, r, brk, "/a/", false, func(context.Context, *eventBuffer) (streamPayload, error) {
							return newStreamPayload("chamber", 0, []byte(`{"rules":{}}`)), nil
						})
						ended <- time.Now()
					}()
				}
				synctest.Wait()
				if n := len(ended); n != 0 {
					t.Fatalf("%d streams ended before the drain", n)
				}

				began := time.Now()
				close(start)
				var first, last time.Duration
				for i := range streams {
					d := (<-ended).Sub(began)
					if i == 0 || d < first {
						first = d
					}
					last = max(last, d)
				}
				if last > period {
					t.Errorf("the last stream ended %v into a %v drain", last, period)
				}
				// 20 moments drawn at random within the period all fall
				// within a quarter of it about once in 10^10 draws
				if period > 0 && last-first < period/4 {
					t.Errorf("streams ended within %v of each other, want them spread over the %v drain", last-first, period)
				}
			})
		})
	}
}
