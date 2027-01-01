package realm

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"net/http"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"testing/synctest"
	"time"

	"github.com/rs/zerolog"
	"github.com/steviebps/realm/api"
	"github.com/steviebps/realm/client"
)

// shortTimings shortens realm's retry and stream timings for a test.
func shortTimings(t *testing.T) {
	t.Helper()
	backoff, idle, down, fallback := retryBackoff, streamIdleTimeout, streamDownAfter, streamRetryAfterFallback
	retryBackoff, streamIdleTimeout, streamDownAfter, streamRetryAfterFallback = 20*time.Millisecond, 300*time.Millisecond, time.Second, time.Second
	t.Cleanup(func() {
		retryBackoff, streamIdleTimeout, streamDownAfter, streamRetryAfterFallback = backoff, idle, down, fallback
	})
}

// testRealm returns a started-ready Realm reading the chamber "root" from
// server, in memory (see inMemory), logging to logs (when not nil) at Info
// and above.
func testRealm(t *testing.T, server http.Handler, logs *syncBuffer, options ...RealmOption) *Realm {
	t.Helper()
	logger := zerolog.Nop()
	if logs != nil {
		logger = zerolog.New(logs).Level(zerolog.InfoLevel)
	}
	// polling unless options stream
	rlm, err := NewRealm(append([]RealmOption{inMemory(t, server), WithPath("root"), WithLogger(logger), WithPollingInterval(time.Second), WithStreaming(false)}, options...)...)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(rlm.Stop)
	return rlm
}

func msg(rlm *Realm) string {
	v, _ := rlm.String(context.Background(), "msg", "default")
	return v
}

type syncBuffer struct {
	mu  sync.Mutex
	buf bytes.Buffer
}

func (b *syncBuffer) Write(p []byte) (int, error) {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.buf.Write(p)
}

// String returns what has been written so far.
func (b *syncBuffer) String() string {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.buf.String()
}

// count returns how many lines contain s.
func (b *syncBuffer) count(s string) int {
	b.mu.Lock()
	defer b.mu.Unlock()
	return strings.Count(b.buf.String(), s)
}

type chamberServer struct {
	mu    sync.Mutex
	value string
	watch http.HandlerFunc
	gets  atomic.Int32
}

func (s *chamberServer) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	if r.URL.Query().Get("watch") == "true" {
		s.mu.Lock()
		watch := s.watch
		s.mu.Unlock()
		watch(w, r)
		return
	}
	s.gets.Add(1)
	fmt.Fprintf(w, `{"data":%s}`, chamberJSON(s.get()))
}

func (s *chamberServer) get() string {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.value
}

func (s *chamberServer) set(value string) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.value = value
}

func (s *chamberServer) setWatch(watch http.HandlerFunc) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.watch = watch
}

// streamOf streams the chamber {"msg": value}, which plain GETs do not serve,
// then holds the stream open.
func streamOf(value string) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "text/event-stream")
		fmt.Fprintf(w, "event: chamber\ndata: %s\n\n", chamberJSON(value))
		w.(http.Flusher).Flush()
		<-r.Context().Done()
	}
}

// TestStreamPollsWhileDown verifies that while the stream delivers nothing,
// realm polls at the polling interval, and stops once the stream is back.
func TestStreamPollsWhileDown(t *testing.T) {
	tests := []struct {
		name  string
		watch http.HandlerFunc
	}{
		{"refused", func(w http.ResponseWriter, r *http.Request) {
			w.WriteHeader(http.StatusServiceUnavailable)
			fmt.Fprint(w, `{"errors":["too many open streams; try again later"]}`)
		}},
		{"buffered by a proxy", func(w http.ResponseWriter, r *http.Request) {
			w.Header().Set("Content-Type", "text/event-stream")
			w.WriteHeader(http.StatusOK)
			w.(http.Flusher).Flush()
			<-r.Context().Done()
		}},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				shortTimings(t)
				srv := &chamberServer{value: "one", watch: tt.watch}
				rlm := testRealm(t, srv, nil, WithStreaming(true))
				if err := rlm.Start(); err != nil {
					t.Fatal(err)
				}
				srv.set("two")
				if !eventually(5*time.Second, func() bool { return msg(rlm) == "two" }) {
					t.Fatalf("a change was not polled while the stream was down; msg = %q", msg(rlm))
				}

				srv.setWatch(streamOf("streamed"))
				if !eventually(5*time.Second, func() bool { return msg(rlm) == "streamed" }) {
					t.Fatalf("the stream did not recover; msg = %q", msg(rlm))
				}
				gets := srv.gets.Load()
				time.Sleep(2500 * time.Millisecond)
				if n := srv.gets.Load(); n != gets {
					t.Errorf("polled %d more times after the stream was back", n-gets)
				}
			})
		})
	}
}

// TestStreamHonorsRetryAfter verifies a 503's Retry-After delays the next
// attempt beyond the backoff.
func TestStreamHonorsRetryAfter(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		var mu sync.Mutex
		var attempts []time.Time
		srv := &chamberServer{value: "one", watch: func(w http.ResponseWriter, r *http.Request) {
			mu.Lock()
			attempts = append(attempts, time.Now())
			mu.Unlock()
			w.Header().Set("Retry-After", "2")
			w.WriteHeader(http.StatusServiceUnavailable)
		}}
		rlm := testRealm(t, srv, nil, WithStreaming(true))
		if err := rlm.Start(); err != nil {
			t.Fatal(err)
		}
		if !eventually(4*time.Second, func() bool { mu.Lock(); defer mu.Unlock(); return len(attempts) >= 2 }) {
			t.Fatal("the stream was not retried")
		}
		mu.Lock()
		defer mu.Unlock()
		if gap := attempts[1].Sub(attempts[0]); gap < 2*time.Second {
			t.Errorf("retried after %v, before Retry-After's 2s", gap)
		}
	})
}

// TestStreamFallsBackOnlyForChambers verifies realm polls instead of
// streaming only when the server answers a watch with a chamber, and asks for
// the stream again later; any other answer is a failed attempt.
func TestStreamFallsBackOnlyForChambers(t *testing.T) {
	t.Run("a server that does not stream", func(t *testing.T) {
		synctest.Test(t, func(t *testing.T) {
			shortTimings(t)
			srv := &chamberServer{value: "one"}
			srv.setWatch(func(w http.ResponseWriter, r *http.Request) {
				fmt.Fprintf(w, `{"data":%s}`, chamberJSON(srv.get()))
			})
			rlm := testRealm(t, srv, nil, WithStreaming(true))
			if err := rlm.Start(); err != nil {
				t.Fatal(err)
			}
			srv.set("two")
			if !eventually(5*time.Second, func() bool { return msg(rlm) == "two" }) {
				t.Fatalf("not polled; msg = %q", msg(rlm))
			}
			srv.setWatch(streamOf("streamed"))
			if !eventually(5*time.Second, func() bool { return msg(rlm) == "streamed" }) {
				t.Fatalf("the stream was not tried again; msg = %q", msg(rlm))
			}
		})
	})

	t.Run("a sign-in page", func(t *testing.T) {
		synctest.Test(t, func(t *testing.T) {
			shortTimings(t)
			var watches atomic.Int32
			srv := &chamberServer{value: "one", watch: func(w http.ResponseWriter, r *http.Request) {
				watches.Add(1)
				w.Header().Set("Content-Type", "text/html")
				fmt.Fprint(w, "<html>sign in</html>")
			}}
			rlm := testRealm(t, srv, nil, WithStreaming(true))
			if err := rlm.Start(); err != nil {
				t.Fatal(err)
			}
			time.Sleep(time.Second)
			// streamRetryAfterFallback (1s here) would allow one or two attempts
			if n := watches.Load(); n < 4 {
				t.Errorf("only %d stream attempts in a second: the page was taken for a server that does not stream", n)
			}
			if got := msg(rlm); got != "one" {
				t.Errorf("msg = %q, want the loaded chamber kept", got)
			}
		})
	})
}

// TestStreamAppliesOnlyChamberEvents verifies events of other types, and
// data that is not a chamber, are skipped without touching the snapshot.
func TestStreamAppliesOnlyChamberEvents(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		srv := &chamberServer{value: "zero", watch: func(w http.ResponseWriter, r *http.Request) {
			w.Header().Set("Content-Type", "text/event-stream")
			fmt.Fprintf(w, "event: chamber\ndata: %s\n\n", chamberJSON("one"))
			for _, ev := range []string{
				`event: revision` + "\n" + `data: {"revision":42}`,
				`event: revision` + "\n" + `data: ` + chamberJSON("other event"),
				`data: null`,
				`data: {"foo":1}`,
				`data: [1]`,
				`data: "text"`,
				`event: chamber` + "\n" + `data: {"rules":`,
				`event: chamber` + "\n" + `data: {"rules":null}`,
				// unnamed events, which carry no chamber, as in the TypeScript SDK
				`data: ` + chamberJSON("unnamed"),
			} {
				fmt.Fprintf(w, "%s\n\n", ev)
			}
			// a chamber event, split over two data lines
			fmt.Fprintf(w, "event: chamber\ndata: {\"rules\":\ndata: %s}\n\n", `{"msg":{"type":"string","value":"two"}}`)
			w.(http.Flusher).Flush()
			<-r.Context().Done()
		}}
		rlm := testRealm(t, srv, nil, WithStreaming(true))
		if err := rlm.Start(); err != nil {
			t.Fatal(err)
		}
		if !eventually(5*time.Second, func() bool { return msg(rlm) == "two" }) {
			t.Fatalf("msg = %q, want two", msg(rlm))
		}
		// the load, "one", and "two": nothing in between replaced the snapshot
		if v := rlm.snapshotVersion(); v != 3 {
			t.Errorf("the snapshot was replaced %d times, want 3", v)
		}
	})
}

// TestLoadRejectsNonChambers verifies a response that does not hold a
// chamber fails the refresh and keeps the snapshot.
func TestLoadRejectsNonChambers(t *testing.T) {
	tests := []struct {
		name   string
		body   string
		accept bool
	}{
		{"null data", `{"data":null}`, false},
		{"no data", `{}`, false},
		{"empty object", `{"data":{}}`, false},
		{"another object", `{"data":{"revision":42}}`, false},
		{"an array", `{"data":[1]}`, false},
		{"bad rules", `{"data":{"rules":5}}`, false},
		{"not an envelope", `"text"`, false},
		{"not JSON", `<html>sign in</html>`, false},
		{"errors", `{"errors":["boom"],"data":{"rules":{}}}`, false},
		{"null rules", `{"data":{"rules":null}}`, false},
		{"an empty chamber", `{"data":{"rules":{}}}`, true},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			var calls atomic.Int32
			srv := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				if calls.Add(1) == 1 {
					fmt.Fprintf(w, `{"data":%s}`, chamberJSON("kept"))
					return
				}
				fmt.Fprint(w, tt.body)
			})
			rlm := testRealm(t, srv, nil)
			ctx := context.Background()
			if err := rlm.load(ctx); err != nil {
				t.Fatal(err)
			}
			err := rlm.load(ctx)
			if tt.accept {
				if err != nil || msg(rlm) != "default" {
					t.Errorf("err = %v, msg = %q; want the empty chamber applied", err, msg(rlm))
				}
				return
			}
			if err == nil {
				t.Error("the refresh succeeded")
			}
			if got := msg(rlm); got != "kept" {
				t.Errorf("msg = %q, want the snapshot kept", got)
			}
		})
	}
}

// TestLoadBoundsResponses verifies an oversized response is refused rather
// than read whole.
func TestLoadBoundsResponses(t *testing.T) {
	srv := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		fmt.Fprintf(w, `{"data":{"rules":{"msg":{"type":"string","value":"%s"}}}}`, strings.Repeat("a", maxChamberBytes))
	})
	rlm := testRealm(t, srv, nil)
	if err := rlm.load(context.Background()); err == nil || !strings.Contains(err.Error(), "larger than") {
		t.Errorf("err = %v, want the response refused for its size", err)
	}
}

// TestRefusalsBackOffForMinutes verifies a 401 is not retried within
// seconds, by polling or by streaming.
func TestRefusalsBackOffForMinutes(t *testing.T) {
	for _, streaming := range []bool{false, true} {
		t.Run(fmt.Sprintf("streaming=%v", streaming), func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				shortTimings(t)
				var requests atomic.Int32
				srv := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
					requests.Add(1)
					w.WriteHeader(http.StatusUnauthorized)
					fmt.Fprint(w, `{"errors":["invalid API key"]}`)
				})
				rlm := testRealm(t, srv, nil, WithStreaming(streaming))
				if err := rlm.Start(); err == nil {
					t.Fatal("Start succeeded with a refused key")
				}
				// Polling every second, or a stream down for a second (as here)
				// and polled, would retry several times in two seconds.
				time.Sleep(1500 * time.Millisecond)
				before := requests.Load()
				time.Sleep(2 * time.Second)
				if n := requests.Load(); n != before {
					t.Errorf("%d more requests in 2s after %d", n-before, before)
				}
			})
		})
	}
}

// TestFailuresAreLoggedOnce verifies a failure that repeats is logged when it
// starts and when it ends, not on every retry.
func TestFailuresAreLoggedOnce(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		shortTimings(t)
		var up atomic.Bool
		var requests atomic.Int32
		srv := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			requests.Add(1)
			if !up.Load() {
				w.WriteHeader(http.StatusInternalServerError)
				return
			}
			fmt.Fprintf(w, `{"data":%s}`, chamberJSON("one"))
		})
		logs := &syncBuffer{}
		rlm := testRealm(t, srv, logs)
		if err := rlm.Start(); err == nil {
			t.Fatal("Start succeeded against a failing server")
		}
		if !eventually(5*time.Second, func() bool { return requests.Load() >= 5 }) {
			t.Fatal("not retried")
		}
		up.Store(true)
		if !eventually(5*time.Second, func() bool { return msg(rlm) == "one" }) {
			t.Fatal("did not recover")
		}
		// The recovery is logged just after the new snapshot is published, so
		// wait for the line rather than count it as soon as the flags change.
		const recovered = "flags loaded after earlier failures"
		if !eventually(5*time.Second, func() bool { return logs.count(recovered) > 0 }) {
			t.Fatalf("recovery not logged:\n%s", logs.String())
		}
		if n := logs.count("could not load flags"); n != 1 {
			t.Errorf("%d failure lines for %d failures, want 1:\n%s", n, requests.Load()-1, logs.String())
		}
		if n := logs.count(recovered); n != 1 {
			t.Errorf("%d recovery lines, want 1", n)
		}
	})
}

// TestOutageLogs verifies what a client that streams logs while its loads, its
// streams, or both fail: a failure both meet once, and two that differ each,
// with the recovery from either.
func TestOutageLogs(t *testing.T) {
	const (
		blocked   = "chamber stream unavailable"
		silent    = "delivers nothing"
		stale     = "could not refresh flags"
		loaded    = "flags loaded after earlier failures"
		connected = "the chamber stream is connected again"
	)
	// What a server answers: the status of a load and that of a stream, where
	// 200 is a stream that works, or one of these.
	type answers struct{ load, stream int }
	const (
		heartbeats = iota // a stream that is open, without events
		signIn            // a proxy's page, with status 200
	)
	tests := []struct {
		name   string
		during []answers // each for 90 seconds, polled every 30
		want   map[string]int
	}{
		{"both fail alike, and loads recover", []answers{{503, 503}, {200, 503}}, map[string]int{blocked: 1, stale: 0, loaded: 1, connected: 0}},
		{"both fail alike, and the stream recovers", []answers{{503, 503}, {200, 200}}, map[string]int{blocked: 1, stale: 0, connected: 1}},
		{"loads are refused while the stream is blocked", []answers{{200, 502}, {401, 502}}, map[string]int{blocked: 1, stale: 1}},
		{"loads come and go while the stream is blocked", []answers{{200, 503}, {503, 503}, {200, 503}, {503, 503}, {200, 503}}, map[string]int{stale: 1, loaded: 1}},
		{"a proxy answers both with a page", []answers{{signIn, signIn}}, map[string]int{blocked: 1, stale: 0}},
		{"the stream is silent soon after it failed", []answers{{200, 503}, {200, 200}, {200, heartbeats}}, map[string]int{blocked: 1, silent: 1, stale: 0}},
		{"the stream is open and silent", []answers{{200, heartbeats}}, map[string]int{blocked: 0, silent: 1, stale: 0}},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				var now atomic.Pointer[answers]
				now.Store(&answers{200, 200})
				srv := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
					a := *now.Load()
					watch := r.URL.Query().Has("watch")
					if status := map[bool]int{false: a.load, true: a.stream}[watch]; status == signIn {
						fmt.Fprint(w, "<html>")
						return
					}
					if !watch {
						w.WriteHeader(a.load)
						fmt.Fprintf(w, `{"data":%s}`, chamberJSON("one"))
						return
					}
					if a.stream != 200 && a.stream != heartbeats {
						w.WriteHeader(a.stream)
						return
					}
					w.Header().Set("Content-Type", "text/event-stream")
					if a.stream == 200 {
						fmt.Fprintf(w, "event: chamber\ndata: %s\n\n", chamberJSON("one"))
					}
					for *now.Load() == a { // ends when the server's answers change
						fmt.Fprint(w, ": heartbeat\n\n")
						w.(http.Flusher).Flush()
						select {
						case <-r.Context().Done():
							return
						case <-time.After(10 * time.Second):
						}
					}
				})
				logs := &syncBuffer{}
				rlm := testRealm(t, srv, logs, WithStreaming(true), WithPollingInterval(30*time.Second))
				if err := rlm.Start(); err != nil {
					t.Fatal(err)
				}
				time.Sleep(time.Second)
				for _, a := range tt.during {
					now.Store(&a)
					time.Sleep(90 * time.Second)
				}
				synctest.Wait()
				for line, want := range tt.want {
					if n := logs.count(line); n != want {
						t.Errorf("%q logged %d times, want %d:\n%s", line, n, want, logs)
					}
				}
			})
		})
	}
}

// TestSilentStreamIsLoggedAfterAFailedStart verifies that a stream that
// delivers nothing is logged, though the first load failed for a reason of
// its own.
func TestSilentStreamIsLoggedAfterAFailedStart(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		var up atomic.Bool
		srv := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			switch {
			case !up.Load():
				w.WriteHeader(http.StatusServiceUnavailable)
			case !r.URL.Query().Has("watch"):
				fmt.Fprintf(w, `{"data":%s}`, chamberJSON("one"))
			default:
				w.Header().Set("Content-Type", "text/event-stream")
				for r.Context().Err() == nil {
					fmt.Fprint(w, ": heartbeat\n\n")
					w.(http.Flusher).Flush()
					time.Sleep(10 * time.Second)
				}
			}
		})
		logs := &syncBuffer{}
		rlm := testRealm(t, srv, logs, WithStreaming(true))
		if err := rlm.Start(); err == nil {
			t.Fatal("Start succeeded against a failing server")
		}
		up.Store(true)
		time.Sleep(2 * time.Minute)
		if n := logs.count("the chamber stream delivers nothing"); n != 1 {
			t.Errorf("the silent stream was logged %d times, want 1:\n%s", n, logs)
		}
	})
}

// TestOutageLogsBeforeAStream verifies that an outage a start met is not logged
// again while the client waits as long as the server asked to open a stream.
func TestOutageLogsBeforeAStream(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		srv := http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
			w.Header().Set("Retry-After", "240")
			w.WriteHeader(http.StatusServiceUnavailable)
		})
		logs := &syncBuffer{}
		rlm := testRealm(t, srv, logs, WithStreaming(true))
		if err := rlm.Start(); err == nil {
			t.Fatal("Start succeeded against a failing server")
		}
		time.Sleep(200 * time.Second)
		synctest.Wait()
		if n := logs.reports(); n != 1 {
			t.Errorf("%d failures logged, want 1:\n%s", n, logs)
		}
	})
}

// TestStreamRecoveryIsLoggedAfterAFailedStart verifies that the recovery from
// an outage that only the first load met is logged when the stream brings it.
func TestStreamRecoveryIsLoggedAfterAFailedStart(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		var up atomic.Bool
		srv := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			if !up.Load() {
				w.WriteHeader(http.StatusServiceUnavailable)
				return
			}
			streamOf("one")(w, r)
		})
		logs := &syncBuffer{}
		rlm := testRealm(t, srv, logs, WithStreaming(true))
		if err := rlm.Start(); err == nil {
			t.Fatal("Start succeeded against a failing server")
		}
		up.Store(true)
		time.Sleep(10 * time.Second)
		synctest.Wait()
		if got := msg(rlm); got != "one" {
			t.Fatalf("msg = %q, want the streamed chamber", got)
		}
		if n := logs.count("the chamber stream is connected again"); n != 1 {
			t.Errorf("%d recovery lines, want 1:\n%s", n, logs.String())
		}
	})
}

// TestDefaultLogger verifies the default logger writes Info and above,
// without caller paths, and leaves zerolog's global level alone.
func TestDefaultLogger(t *testing.T) {
	global := zerolog.GlobalLevel()
	var buf bytes.Buffer
	l := newDefaultLogger(&buf)
	l.Debug().Msg("hidden")
	l.Info().Msg("shown")
	out := buf.String()
	if strings.Contains(out, "hidden") || !strings.Contains(out, "shown") {
		t.Errorf("wrote %q, want Info and above", out)
	}
	if strings.Contains(out, `"caller"`) || !strings.Contains(out, `"component":"realm"`) {
		t.Errorf("wrote %q, want no caller and a component", out)
	}
	if zerolog.GlobalLevel() != global {
		t.Error("changed zerolog's global level")
	}
}

// TestStopCancelsTheFirstLoad verifies Stop does not wait for a first load
// that hangs, and that Start after Stop starts again.
func TestStopCancelsTheFirstLoad(t *testing.T) {
	for _, streaming := range []bool{false, true} {
		t.Run(fmt.Sprintf("streaming=%v", streaming), func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				var gets atomic.Int32
				srv := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
					if r.URL.Query().Get("watch") == "true" {
						<-r.Context().Done()
						return
					}
					if gets.Add(1) == 1 {
						<-r.Context().Done()
						return
					}
					fmt.Fprintf(w, `{"data":%s}`, chamberJSON("restarted"))
				})
				rlm := testRealm(t, srv, nil, WithStreaming(streaming))
				started := make(chan error, 1)
				go func() { started <- rlm.Start() }()
				synctest.Wait() // until the first load hangs
				begin := time.Now()
				rlm.Stop()
				if took := time.Since(begin); took > time.Second {
					t.Errorf("Stop took %v", took)
				}
				if err := <-started; err == nil {
					t.Error("Start succeeded although Stop canceled its load")
				}
				if err := rlm.Start(); err != nil {
					t.Fatalf("Start after Stop = %v, want a new first load", err)
				}
				if got := msg(rlm); got != "restarted" || gets.Load() != 2 {
					t.Errorf("msg = %q after %d loads, want the second load's", got, gets.Load())
				}
			})
		})
	}
}

// TestRepeatedStartReportsState verifies Start while started reports the
// current state without loading again, as the TypeScript SDK's start does:
// the latest failure until a load succeeds, then nil.
func TestRepeatedStartReportsState(t *testing.T) {
	for _, streaming := range []bool{false, true} {
		t.Run(fmt.Sprintf("streaming=%v", streaming), func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				shortTimings(t)
				var gets atomic.Int32
				var status atomic.Int32
				status.Store(http.StatusServiceUnavailable)
				srv := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
					if r.URL.Query().Get("watch") == "true" {
						w.WriteHeader(int(status.Load()))
						return
					}
					gets.Add(1)
					if s := int(status.Load()); s != http.StatusOK {
						w.WriteHeader(s)
						return
					}
					fmt.Fprintf(w, `{"data":%s}`, chamberJSON("up"))
				})
				rlm := testRealm(t, srv, nil, WithStreaming(streaming), WithPollingInterval(time.Hour))
				if err := rlm.Start(); err == nil {
					t.Fatal("the first Start succeeded")
				}
				loads := gets.Load()
				err := rlm.Start()
				var se *statusError
				if !errors.As(err, &se) || se.code != http.StatusServiceUnavailable {
					t.Errorf("repeated Start = %v, want the latest failure", err)
				}
				if gets.Load() != loads {
					t.Error("a repeated Start loaded again")
				}
				status.Store(http.StatusOK)
				if !eventually(5*time.Second, func() bool { return msg(rlm) == "up" }) {
					t.Fatal("realm did not recover")
				}
				if err := rlm.Start(); err != nil {
					t.Errorf("repeated Start after a load = %v, want nil", err)
				}
			})
		})
	}
}

func TestPollingIntervalIsClamped(t *testing.T) {
	tests := []struct {
		given, want time.Duration
	}{
		{0, DefaultPollingInterval},
		{-time.Second, DefaultPollingInterval},
		{time.Nanosecond, MinPollingInterval},
		{999 * time.Millisecond, MinPollingInterval},
		{time.Second, time.Second},
		{2 * time.Minute, 2 * time.Minute},
	}
	for _, tt := range tests {
		t.Run(tt.given.String(), func(t *testing.T) {
			c, _ := client.NewHttpClient(&client.HttpClientConfig{Address: "http://localhost"})
			rlm, err := NewRealm(WithHttpClient(c), WithPath("root"), WithPollingInterval(tt.given))
			if err != nil {
				t.Fatal(err)
			}
			if rlm.pollingInterval != tt.want {
				t.Errorf("polling interval = %v, want %v", rlm.pollingInterval, tt.want)
			}
		})
	}
}

// TestRetryDelay verifies how long realm waits after each kind of failure.
func TestRetryDelay(t *testing.T) {
	tests := []struct {
		name     string
		err      error
		min, max time.Duration
	}{
		{"connection refused", errors.New("connection refused"), retryBackoff / 2, retryBackoff},
		{"server error", &statusError{code: 500}, retryBackoff / 2, retryBackoff},
		{"Retry-After", fmt.Errorf("wrapped: %w", &statusError{code: 503, retryAfter: 7 * time.Second}), 7 * time.Second, 7 * time.Second},
		{"unauthorized", &statusError{code: 401}, slowRetryBackoff / 2, slowRetryBackoff},
		{"forbidden", &statusError{code: 403}, slowRetryBackoff / 2, slowRetryBackoff},
		{"not found", &statusError{code: 404}, slowRetryBackoff / 2, slowRetryBackoff},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			if d := newRetryPolicy(maxRetryBackoff).delay(tt.err); d < tt.min || d > tt.max {
				t.Errorf("delay = %v, want within [%v, %v]", d, tt.min, tt.max)
			}
		})
	}
}

// TestFlappingStreamLogsSparingly verifies a stream that keeps dropping right
// after it connects is not logged on every reconnect.
func TestFlappingStreamLogsSparingly(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		shortTimings(t)
		var watches atomic.Int32
		srv := &chamberServer{value: "one", watch: func(w http.ResponseWriter, r *http.Request) {
			watches.Add(1)
			w.Header().Set("Content-Type", "text/event-stream")
			fmt.Fprintf(w, "event: chamber\ndata: %s\n\n", chamberJSON("one"))
			w.(http.Flusher).Flush()
			// then drop the connection mid-stream
			conn, _, err := w.(http.Hijacker).Hijack()
			if err == nil {
				conn.Close()
			}
		}}
		logs := &syncBuffer{}
		rlm := testRealm(t, srv, logs, WithStreaming(true))
		if err := rlm.Start(); err != nil {
			t.Fatal(err)
		}
		if !eventually(5*time.Second, func() bool { return watches.Load() >= 10 }) {
			t.Fatalf("only %d reconnects", watches.Load())
		}
		if n := logs.count("chamber stream unavailable"); n != 1 {
			t.Errorf("%d failure lines for %d drops, want 1", n, watches.Load())
		}
		if n := logs.count("connected again"); n > 1 {
			t.Errorf("%d recovery lines, want at most 1", n)
		}
	})
}

// TestStreamedRevisions verifies that each streamed chamber takes the
// revision of its own event's id, and none when the event has no usable id.
func TestStreamedRevisions(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		next := make(chan string)
		srv := &chamberServer{value: "zero", watch: func(w http.ResponseWriter, r *http.Request) {
			w.Header().Set("Content-Type", "text/event-stream")
			for {
				select {
				case ev := <-next:
					fmt.Fprintf(w, "%s\n\n", ev)
					w.(http.Flusher).Flush()
				case <-r.Context().Done():
					return
				}
			}
		}}
		rlm := testRealm(t, srv, nil, WithStreaming(true))
		if err := rlm.Start(); err != nil {
			t.Fatal(err)
		}
		ctx := context.Background()
		if got := rlm.Revision(ctx); got != 0 {
			t.Errorf("revision of a load without the header = %d, want 0", got)
		}
		tests := []struct {
			event string
			want  uint64
		}{
			{"event: chamber\nid: 7\ndata: " + chamberJSON("one"), 7},
			// the id does not carry over to the next event
			{"event: chamber\ndata: " + chamberJSON("two"), 0},
			{"id: 9\nevent: chamber\ndata: " + chamberJSON("three"), 9},
			{"event: chamber\nid: soon\ndata: " + chamberJSON("four"), 0},
			{"event: chamber\nid: 18446744073709551615\ndata: " + chamberJSON("five"), 18446744073709551615},
		}
		for _, tt := range tests {
			next <- tt.event
			value := strings.TrimSuffix(strings.SplitN(tt.event, `"value":"`, 2)[1], `"}}}`)
			if !eventually(5*time.Second, func() bool { return msg(rlm) == value }) {
				t.Fatalf("msg = %q, want %q", msg(rlm), value)
			}
			if got := rlm.Revision(ctx); got != tt.want {
				t.Errorf("after %q: revision = %d, want %d", value, got, tt.want)
			}
		}
	})
}

// TestLoadedRevision verifies that a polled chamber takes the revision the
// server reports in its header.
func TestLoadedRevision(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		var rev atomic.Value
		rev.Store("12")
		srv := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			w.Header().Set(api.RevisionHeader, rev.Load().(string))
			fmt.Fprintf(w, `{"data":%s}`, chamberJSON("one"))
		})
		rlm := testRealm(t, srv, nil)
		if err := rlm.Start(); err != nil {
			t.Fatal(err)
		}
		ctx := context.Background()
		if got := rlm.Revision(ctx); got != 12 {
			t.Errorf("revision = %d, want 12", got)
		}
		// an unchanged chamber at a newer revision still updates it
		rev.Store("13")
		if !eventually(5*time.Second, func() bool { return rlm.Revision(ctx) == 13 }) {
			t.Errorf("revision = %d, want 13", rlm.Revision(ctx))
		}
	})
}

// TestPathNamesItsChamber verifies that realm loads, and watches, the chamber
// its path names when the name holds a character that is special in URLs:
// "/prod/x?y/" is not "/prod/x/" with a query.
func TestPathNamesItsChamber(t *testing.T) {
	for _, streaming := range []bool{false, true} {
		t.Run(fmt.Sprintf("streaming=%v", streaming), func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				srv := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
					if r.URL.Path != "/v1/chambers/prod/x?y/" {
						http.NotFound(w, r)
						return
					}
					if r.URL.Query().Get("watch") == "true" {
						streamOf("streamed")(w, r)
						return
					}
					fmt.Fprintf(w, `{"data":%s}`, chamberJSON("loaded"))
				})
				rlm := testRealm(t, srv, nil, WithPath("/prod/x?y/"), WithStreaming(streaming))
				if err := rlm.Start(); err != nil {
					t.Fatal(err)
				}
				want := "loaded"
				if streaming {
					want = "streamed"
				}
				if !eventually(5*time.Second, func() bool { return msg(rlm) == want }) {
					t.Errorf("msg = %q, want %q", msg(rlm), want)
				}
			})
		})
	}
}
