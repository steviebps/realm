package webhooks

import (
	"context"
	"crypto/tls"
	"crypto/x509"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"os"
	"slices"
	"strings"
	"sync/atomic"
	"syscall"
	"testing"
	"testing/synctest"
	"time"

	"github.com/steviebps/realm/auth/authtest"
	"github.com/steviebps/realm/pkg/storage"
	"go.opentelemetry.io/otel"
	sdktrace "go.opentelemetry.io/otel/sdk/trace"
	"go.opentelemetry.io/otel/sdk/trace/tracetest"
)

// checkCalls checks the paths of each call the website received.
func checkCalls(t *testing.T, got []call, want ...[]string) {
	t.Helper()
	paths := make([][]string, len(got))
	for i, c := range got {
		paths[i] = c.paths
	}
	if !slices.EqualFunc(paths, want, slices.Equal) {
		t.Fatalf("the website was called for %v, want %v", paths, want)
	}
}

func checkNotes(t *testing.T, s *server, want ...string) {
	t.Helper()
	if got := s.notes(); !slices.Equal(got, want) {
		t.Errorf("the notes left are for %v, want %v", got, want)
	}
}

// TestBurst checks that a burst of changes, to one path and to several,
// shares one call, two seconds after the last, and that its notes are gone
// after it.
func TestBurst(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		site := &website{}
		s := newServer(t, newMemory(), site.as("a"), "/prod/").start()
		for _, p := range []string{"/prod/b/", "/prod/a/x/", "/prod/a/", "/prod/b/", "/prod/a-b/"} {
			s.change(p)
			time.Sleep(time.Second)
		}
		last := time.Now().Add(-time.Second)
		time.Sleep(time.Minute)

		calls := site.received()
		checkCalls(t, calls, []string{"/prod/a-b/", "/prod/a/", "/prod/b/"})
		if d := calls[0].at.Sub(last); d != 2*time.Second {
			t.Errorf("called %v after the last change, want 2s", d)
		}
		want := fmt.Sprintf(`{"type":"chambers.changed","timestamp":%q,"data":{"paths":["/prod/a-b/","/prod/a/","/prod/b/"]}}`, last.UTC().Format(time.RFC3339Nano))
		if calls[0].body != want {
			t.Errorf("the call says %s, want %s", calls[0].body, want)
		}
		checkNotes(t, s)
	})
}

// TestChangeDuringCall checks that a change is never lost to a call that was
// already under way when it was made, whichever way that call ends.
func TestChangeDuringCall(t *testing.T) {
	for _, tt := range []struct {
		name   string
		status int
		change string
		want   [][]string
		// sameID says whether the second call repeats the first's id
		sameID bool
	}{
		{"it succeeds", 204, "/prod/a/", [][]string{{"/prod/a/"}, {"/prod/a/"}}, false},
		{"it fails", 500, "/prod/a/", [][]string{{"/prod/a/"}, {"/prod/a/"}}, false},
		{"it fails, and another path changed", 500, "/prod/b/", [][]string{{"/prod/a/"}, {"/prod/a/", "/prod/b/"}}, false},
		{"it fails, and nothing changed", 500, "", [][]string{{"/prod/a/"}, {"/prod/a/"}}, true},
	} {
		t.Run(tt.name, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				site := &website{}
				s := newServer(t, newMemory(), site.as("a"), "/prod/")
				site.answer = func(n int, _ *http.Request) (*http.Response, error) {
					if n > 1 {
						return respond(204), nil
					}
					if tt.change != "" {
						s.change(tt.change)
					}
					time.Sleep(time.Second)
					return respond(tt.status), nil
				}
				s.start()
				s.change("/prod/a/")
				time.Sleep(time.Minute)

				calls := site.received()
				checkCalls(t, calls, tt.want...)
				if same := calls[0].id == calls[1].id; same != tt.sameID {
					t.Errorf("the calls have ids %s and %s, want them the same: %v", calls[0].id, calls[1].id, tt.sameID)
				}
				checkNotes(t, s)
			})
		})
	}
}

// TestChangesWithoutPause checks that a path that never stops changing is
// sent every ten seconds all the same, and once more after its last change,
// under an id of its own: the website may not have had that change before.
func TestChangesWithoutPause(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		site := &website{}
		s := newServer(t, newMemory(), site.as("a"), "/prod/").start()
		began := time.Now()
		for range 20 {
			s.change("/prod/a/")
			time.Sleep(time.Second)
		}
		time.Sleep(time.Minute)

		var at []time.Duration
		ids := map[string]bool{}
		for _, c := range site.received() {
			at = append(at, c.at.Sub(began))
			ids[c.id] = true
		}
		// the last change is made at 19s
		if want := []time.Duration{10 * time.Second, 20 * time.Second, 21 * time.Second}; !slices.Equal(at, want) {
			t.Errorf("called at %v, want %v", at, want)
		}
		if len(ids) != len(at) {
			t.Errorf("%d calls have %d ids", len(at), len(ids))
		}
		checkNotes(t, s)
	})
}

// TestChangeSettlesDuringCall checks that a change sent before it settled is
// sent again, though it settled while that call was made: the website may have
// refreshed before it had the change.
func TestChangeSettlesDuringCall(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		site := &website{answer: func(int, *http.Request) (*http.Response, error) {
			time.Sleep(5 * time.Second)
			return respond(204), nil
		}}
		s := newServer(t, newMemory(), site.as("a"), "/prod/").start()
		for range 10 { // the call is made 10 seconds after the first
			s.change("/prod/a/")
			time.Sleep(time.Second)
		}
		time.Sleep(time.Minute)
		checkCalls(t, site.received(), []string{"/prod/a/"}, []string{"/prod/a/"})
		checkNotes(t, s)
	})
}

// TestRetries checks that realm calls a website that is down until it
// answers, less and less often, however long that takes, that further
// changes do not hurry it, and that the changes of the whole outage then
// share a call.
func TestRetries(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		site := &website{}
		var up atomic.Bool
		site.answer = func(n int, _ *http.Request) (*http.Response, error) {
			switch {
			case up.Load():
				return respond(200), nil
			case n%3 == 0:
				return nil, fmt.Errorf("connection refused")
			case n%3 == 1:
				// a failure, never followed
				return respond(302, "Location", "https://elsewhere.example.com/"), nil
			}
			return respond(410), nil
		}
		s := newServer(t, newMemory(), site.as("a"), "/prod/").start()
		for i := range 24 * 60 {
			s.change(fmt.Sprintf("/prod/%d/", i%3))
			time.Sleep(time.Minute)
		}
		calls := site.received()
		step := 5 * time.Second
		for i := 1; i < len(calls); i++ {
			if gap := calls[i].at.Sub(calls[i-1].at); gap < step/2 || gap > step {
				t.Errorf("call %d came %v after the one before, want within %v and %v", i+1, gap, step/2, step)
			}
			step = min(step*2, 5*time.Minute)
		}
		checkNotes(t, s, "/prod/0/", "/prod/1/", "/prod/2/")

		up.Store(true)
		time.Sleep(5 * time.Minute)
		checkCalls(t, site.received()[len(calls):], []string{"/prod/0/", "/prod/1/", "/prod/2/"})
		checkNotes(t, s)
	})
}

// TestRetryAfter checks that a website that says when to call again is not
// called sooner, and that one that never answers is given 15 seconds.
func TestRetryAfter(t *testing.T) {
	for _, tt := range []struct {
		name     string
		answer   func(req *http.Request) (*http.Response, error)
		min, max time.Duration
	}{
		{"it says when", func(*http.Request) (*http.Response, error) { return respond(503, "Retry-After", "120"), nil }, 2 * time.Minute, 2 * time.Minute},
		{"it asks for hours", func(*http.Request) (*http.Response, error) { return respond(503, "Retry-After", "7200"), nil }, 5 * time.Minute, 5 * time.Minute},
		{"it never answers", func(req *http.Request) (*http.Response, error) {
			<-req.Context().Done()
			return nil, req.Context().Err()
		}, 17500 * time.Millisecond, 20 * time.Second},
	} {
		t.Run(tt.name, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				site := &website{}
				site.answer = func(n int, req *http.Request) (*http.Response, error) {
					if n == 1 {
						return tt.answer(req)
					}
					return respond(204), nil
				}
				s := newServer(t, newMemory(), site.as("a"), "/prod/").start()
				s.change("/prod/a/")
				time.Sleep(10 * time.Minute)
				calls := site.received()
				checkCalls(t, calls, []string{"/prod/a/"}, []string{"/prod/a/"})
				if gap := calls[1].at.Sub(calls[0].at); gap < tt.min || gap > tt.max {
					t.Errorf("called again after %v, want within %v and %v", gap, tt.min, tt.max)
				}
			})
		})
	}
}

// TestLargeBacklog checks that more changed paths than a call holds are sent
// in several, one after another, and that a path stands for those below it.
func TestLargeBacklog(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		site := &website{}
		s := newServer(t, newMemory(), site.as("a"), "/prod/")
		// left while no server was running
		for i := range maxPaths + 200 {
			s.change(fmt.Sprintf("/prod/%04d/", i))
			s.change(fmt.Sprintf("/prod/%04d/below/", i))
		}
		s.start()
		time.Sleep(time.Minute)
		calls := site.received()
		if len(calls) != 2 || len(calls[0].paths) != maxPaths || len(calls[1].paths) != 200 {
			t.Fatalf("%d calls, want one of %d paths and one of 200", len(calls), maxPaths)
		}
		if d := calls[1].at.Sub(calls[0].at); d != 0 {
			t.Errorf("the second call waited %v", d)
		}
		checkNotes(t, s)
	})
}

// TestMissedNotes checks that the sender finds a note that nothing told it
// of: soon after the change feed says that it may have missed some, and
// otherwise within five minutes.
func TestMissedNotes(t *testing.T) {
	for _, tt := range []struct {
		name string
		then func(sending *server)
		// within is how soon after then the website is called
		within time.Duration
	}{
		// a server that is stopping saved it, on storage only one should use
		{"nothing", func(*server) {}, 5*time.Minute + 2*time.Second},
		{"the feed starts over", func(s *server) { s.hooks.Wake("/") }, 2 * time.Second},
	} {
		t.Run(tt.name, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				store, site := alone{newMemory()}, &website{}
				sending := newServer(t, store, site.as("a"), "/prod/").start()
				time.Sleep(time.Second)
				newServer(t, store, site.as("b"), "/prod/").change("/prod/a/")
				time.Sleep(time.Second)
				tt.then(sending)
				time.Sleep(tt.within + time.Millisecond)
				checkCalls(t, site.received(), []string{"/prod/a/"})
				checkNotes(t, sending)
			})
		})
	}
}

// TestNoteGone checks that the sender forgets a note that is deleted before
// its call, as when the sender before it had made that call.
func TestNoteGone(t *testing.T) {
	for _, tt := range []struct{ name, wake string }{
		{"the feed reports it", noteKey("site", "/prod/a/")},
		{"the feed starts over", "/"},
	} {
		t.Run(tt.name, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				store, site := alone{newMemory()}, &website{}
				s := newServer(t, store, site.as("a"), "/prod/").start()
				s.change("/prod/a/")
				time.Sleep(time.Second)
				if err := store.Delete(t.Context(), noteKey("site", "/prod/a/")); err != nil {
					t.Fatal(err)
				}
				s.hooks.Wake(tt.wake)
				time.Sleep(time.Minute)
				checkCalls(t, site.received())
			})
		})
	}
}

// slowWrite is storage of a single server that takes a while to write the
// chamber at /prod/a/, and wakes the sender meanwhile.
type slowWrite struct {
	storage.Storage
	wake   func()
	landed atomic.Bool
}

func (s *slowWrite) Put(ctx context.Context, e storage.StorageEntry) error {
	if e.Key != "/prod/a/" {
		return s.Storage.Put(ctx, e)
	}
	s.wake()
	time.Sleep(50 * time.Millisecond) //sleepcheck:allow the fake's latency
	err := s.Storage.Put(ctx, e)
	s.landed.Store(true)
	return err
}

// TestNoteBeforeItsChange checks that storage that saves a note before its
// chamber causes no call until the chamber is saved, whichever way the sender
// comes across the note: the website would keep the old values.
func TestNoteBeforeItsChange(t *testing.T) {
	for name, key := range map[string]string{"woken": noteKey("site", "/prod/a/"), "listing": "/"} {
		t.Run(name, func(t *testing.T) {
			store := &slowWrite{Storage: alone{newMemory()}}
			early := make(chan bool, 10)
			site := &website{answer: func(int, *http.Request) (*http.Response, error) {
				early <- !store.landed.Load()
				return respond(204), nil
			}}
			s := newServer(t, store, site.as("a"), "/prod/")
			s.hooks.timing = shortTiming
			store.wake = func() { s.hooks.Wake(key) }
			s.start()
			// once it has made a call, the sender lists the notes no more
			// unless it is told to
			s.change("/prod/first/")
			receive(t, early, "the first call")
			s.change("/prod/a/")
			if receive(t, early, "the call") {
				t.Error("the website was called before the change was saved")
			}
		})
	}
}

// TestSlowList checks that a list of notes may take longer than the storage
// has to answer, as long as they keep coming.
func TestSlowList(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		store, site := newMemory(), &website{}
		store.scanning = time.Second
		s := newServer(t, store, site.as("a"), "/prod/")
		for i := range 100 {
			s.change(fmt.Sprintf("/prod/%d/", i))
		}
		s.start()
		time.Sleep(4 * time.Minute)
		sent := 0
		for _, c := range site.received() {
			sent += len(c.paths)
		}
		if sent != 100 {
			t.Errorf("%d paths were sent, want 100", sent)
		}
	})
}

// TestManyUnsentNotes checks that the sender says how many notes it leaves
// alone however long it takes to read them, or why it cannot.
func TestManyUnsentNotes(t *testing.T) {
	for _, tt := range []struct {
		name string
		down bool
		want string
	}{
		{"a slow scan", false, `"webhook":"removed","notes":100`},
		{"the storage is down", true, "could not look for changes that no webhook sends"},
	} {
		t.Run(tt.name, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				store, site := newMemory(), &website{}
				store.scanning = time.Second
				for i := range 100 {
					if err := store.Put(t.Context(), storage.StorageEntry{Key: noteKey("removed", fmt.Sprintf("/prod/%d/", i)), Value: []byte(`{}`)}); err != nil {
						t.Fatal(err)
					}
				}
				var strg storage.Storage = store
				if tt.down { // no server becomes the sender where that takes a lease
					strg = alone{store}
				}
				s := newServer(t, strg, site.as("a"), "/prod/")
				logs := s.capture()
				store.setDown(tt.down)
				s.start()
				time.Sleep(4 * time.Minute)
				s.halt()
				if strings.Count(logs.String(), tt.want) != 1 {
					t.Errorf("want one line with %s:\n%s", tt.want, logs)
				}
			})
		})
	}
}

// TestWebhooksDoNotWaitForEachOther checks that one website that hangs does
// not delay another.
func TestWebhooksDoNotWaitForEachOther(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		site := &website{}
		site.answer = func(_ int, req *http.Request) (*http.Response, error) {
			if req.URL.Host == "slow.example.com" {
				<-req.Context().Done()
				return nil, req.Context().Err()
			}
			return respond(204), nil
		}
		s := newServer(t, newMemory(), site.as("a"), "/prod/")
		slow, err := parseConfigs([]Config{{Name: "slow", URL: "https://slow.example.com/", Paths: []string{"/prod/"}, Secret: authtest.Ref(t, NewSecret())}})
		if err != nil {
			t.Fatal(err)
		}
		s.hooks.hooks = append(slow, s.hooks.hooks...)
		s.start()
		s.change("/prod/a/")
		time.Sleep(3 * time.Second)
		s.change("/prod/b/")
		time.Sleep(3 * time.Second)
		checkCalls(t, site.received(), []string{"/prod/a/"}, []string{"/prod/a/"}, []string{"/prod/b/"})
	})
}

// TestSchedulesCauseNoCalls checks that only the write of a schedule causes a
// call, and not its start or end, which the website's SDK tells it.
func TestSchedulesCauseNoCalls(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		site := &website{}
		s := newServer(t, newMemory(), site.as("a"), "/prod/a/").start()
		now := time.Now()
		s.write("/prod/a/", fmt.Sprintf(`{"rules":{"banner":{"type":"boolean","value":false,"targeting":[
			{"value":true,"schedule":{"start":%q,"end":%q}}]}}}`,
			now.Add(time.Minute).Format(time.RFC3339), now.Add(2*time.Minute).Format(time.RFC3339)), now)
		time.Sleep(3 * time.Minute)
		checkCalls(t, site.received(), []string{"/prod/a/"})
	})
}

// TestStorageDown checks that notes survive storage that fails, before a call
// and right after one, and are sent, or deleted, once it is back.
func TestStorageDown(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		store, site := newMemory(), &website{}
		site.answer = func(n int, _ *http.Request) (*http.Response, error) {
			store.setDown(n == 1)
			return respond(204), nil
		}
		s := newServer(t, store, site.as("a"), "/prod/").start()
		s.change("/prod/a/")
		time.Sleep(3 * time.Second)
		checkCalls(t, site.received(), []string{"/prod/a/"})
		store.setDown(false)
		checkNotes(t, s, "/prod/a/")
		time.Sleep(time.Minute)
		calls := site.received()
		checkCalls(t, calls, []string{"/prod/a/"}, []string{"/prod/a/"})
		if calls[0].id != calls[1].id {
			t.Error("the repeated call has a new id")
		}
		checkNotes(t, s)
	})
}

// TestStorageHangs checks that a request the storage never answers holds up
// the sender only for a while.
func TestStorageHangs(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		store, site := newMemory(), &website{}
		site.answer = func(n int, _ *http.Request) (*http.Response, error) {
			if n == 1 {
				store.setHung(true) // the notes of this call cannot be deleted
			}
			return respond(204), nil
		}
		s := newServer(t, store, site.as("a"), "/prod/")
		s.start()
		s.change("/prod/a/")
		time.Sleep(3 * time.Second)
		store.setHung(false) // for later requests: the one in flight stays lost
		time.Sleep(time.Minute)
		checkCalls(t, site.received(), []string{"/prod/a/"}, []string{"/prod/a/"})
		checkNotes(t, s)

		// and when it is the note that cannot be read
		// (the change wakes the sender, which finds the storage hung)
		s.change("/prod/b/")
		store.setHung(true)
		time.Sleep(time.Second)
		store.setHung(false)
		time.Sleep(time.Minute)
		checkCalls(t, site.received()[2:], []string{"/prod/b/"})
		checkNotes(t, s)
	})
}

// TestNotesRealmDidNotWrite checks that what someone else wrote among the
// notes does no more than cause a refresh, and never of a path outside the
// webhook's. The sender says how many notes it leaves alone, and whose.
func TestNotesRealmDidNotWrite(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		store, site := newMemory(), &website{}
		s := newServer(t, store, site.as("a"), "/prod/")
		logs := s.capture()
		for key, value := range map[string]string{
			noteKey("site", "/prod/a/"):        `"what is this"`,
			noteKey("site", "/prod/b/"):        `{"id":"1","time":"9999-12-31T23:59:59-12:00"}`, // the year 10000, which JSON cannot hold
			noteKey("site", "/staging/"):       `{"id":"1"}`,
			notesKey("site") + "prod/no-slash": `{}`,
			noteKey("removed", "/prod/a/"):     `{}`,
			noteKey("removed", "/prod/b/"):     `{}`,
		} {
			if err := store.Put(context.Background(), storage.StorageEntry{Key: key, Value: []byte(value)}); err != nil {
				t.Fatal(err)
			}
		}
		s.start()
		time.Sleep(time.Hour)
		s.halt()
		checkCalls(t, site.received(), []string{"/prod/a/", "/prod/b/"})
		for _, want := range []string{`"webhook":"site","notes":1`, `"webhook":"removed","notes":2`} {
			if strings.Count(logs.String(), want) != 1 {
				t.Errorf("want one line with %s:\n%s", want, logs)
			}
		}
		// a replica with a newer config may have left it
		if e, _ := storage.GetOptional(context.Background(), store, noteKey("site", "/staging/")); e == nil {
			t.Error("the note outside the webhook's paths was deleted")
		}
	})
}

// TestLogs checks that a failure that persists is logged sparingly, with its
// recovery, and that no line holds the URL, which may hold a token.
func TestLogs(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		site := &website{}
		began := time.Now()
		site.answer = func(n int, _ *http.Request) (*http.Response, error) {
			if time.Since(began) < 12*time.Minute {
				return nil, fmt.Errorf("connection refused")
			}
			return respond(204), nil
		}
		s := newServer(t, newMemory(), site.as("a"), "/prod/")
		s.hooks.hooks[0].url = "https://www.example.com/api/realm?token=hunter2"
		logs := s.capture()
		s.start()
		s.change("/prod/a/")
		time.Sleep(30 * time.Minute)
		s.change("/prod/b/")
		time.Sleep(time.Minute)
		s.halt()

		out := logs.String()
		if n := strings.Count(out, "webhook call failed"); n < 2 || n > 3 {
			t.Errorf("%d lines for failures over 12 minutes, want one each 5 minutes:\n%s", n, out)
		}
		if strings.Count(out, "succeeded after earlier failures") != 1 {
			t.Errorf("want one line for the recovery:\n%s", out)
		}
		if strings.Count(out, `"paths":1`) != 2 {
			t.Errorf("want one line for each of the two calls that succeeded:\n%s", out)
		}
		if strings.Contains(out, "example.com") || strings.Contains(out, "hunter2") {
			t.Errorf("the log holds the URL:\n%s", out)
		}
		if !strings.Contains(out, `"webhook":"site"`) || !strings.Contains(out, "connection refused") {
			t.Errorf("the log does not say which webhook failed, and why:\n%s", out)
		}
	})
}

// TestUnreachable checks what is said of a website that cannot be reached, or
// refuses a call: why, and nothing of its URL, whose host may hold a token too,
// nor what the website says, which may repeat it.
func TestUnreachable(t *testing.T) {
	const host = "hunter2.example.com"
	certificate := func(err error) error { return &tls.CertificateVerificationError{Err: err} }
	for _, tt := range []struct {
		name string
		// err is nil for a website that answers 404
		err  error
		want string
	}{
		{"refuses", nil, "the website answered 404 Not Found"},
		{"no such host", &net.OpError{Op: "dial", Net: "tcp", Err: &net.DNSError{Err: "no such host", Name: host, Server: "10.0.0.2:53", IsNotFound: true}}, "no such host"},
		{"refused", &net.OpError{Op: "dial", Net: "tcp", Addr: &net.TCPAddr{IP: net.IPv4(10, 0, 0, 7), Port: 3000}, Err: os.NewSyscallError("connect", syscall.ECONNREFUSED)}, "refused"},
		{"a certificate for another host", certificate(x509.HostnameError{Certificate: &x509.Certificate{DNSNames: []string{"www.example.com"}}, Host: host}), "certificate"},
		{"an unknown authority", certificate(x509.UnknownAuthorityError{}), "unknown authority"},
		{"an error that names the host", errors.New("no route to HUNTER2.example.com"), "could not be reached"},
		{"closed", io.ErrUnexpectedEOF, "unexpected EOF"},
		{"plain HTTP", http.ErrSchemeMismatch, "HTTP response to HTTPS client"},
		{"an answer that is not HTTP", answerError(t, "hunter2\r\n\r\n"), "could not be read"},
		{"a malformed status", answerError(t, "HTTP/1.1 hunter2 OK\r\n\r\n"), "could not be read"},
		{"a malformed header", answerError(t, "HTTP/1.1 200 OK\r\nhunter2\r\n\r\n"), "could not be read"},
		{"a malformed length", answerError(t, "HTTP/1.1 200 OK\r\nContent-Length: hunter2\r\n\r\n"), "could not be read"},
		{"an unknown encoding", answerError(t, "HTTP/1.1 200 OK\r\nTransfer-Encoding: hunter2\r\n\r\n"), "could not be read"},
		{"a certificate no one vouches for", certificate(errors.New(`signed by "Example CA"`)), "Example CA"},
	} {
		t.Run(tt.name, func(t *testing.T) {
			spans := tracetest.NewSpanRecorder()
			before := otel.GetTracerProvider()
			otel.SetTracerProvider(sdktrace.NewTracerProvider(sdktrace.WithSpanProcessor(spans)))
			t.Cleanup(func() { otel.SetTracerProvider(before) })
			site := roundTripper(func(*http.Request) (*http.Response, error) {
				if tt.err == nil {
					return &http.Response{StatusCode: 404, Status: "404 no /api/hunter2 here", Header: http.Header{}, Body: http.NoBody}, nil
				}
				return nil, tt.err
			})
			s := newServer(t, newMemory(), site, "/prod/")
			s.hooks.hooks[0].url = "https://" + host + "/"
			_, err := newSender(s.hooks, s.hooks.hooks[0]).post(t.Context(), batch{}, time.Now())
			if err == nil || !strings.Contains(err.Error(), tt.want) {
				t.Fatalf("the failure is %v, want one with %q", err, tt.want)
			}
			if ended := spans.Ended(); len(ended) != 1 || ended[0].Status().Description != err.Error() {
				t.Errorf("the call's spans are %v, want one that says %q", ended, err)
			}
			if strings.Contains(strings.ToLower(err.Error()), "hunter2") || strings.Contains(err.Error(), "10.0.0.7") {
				t.Errorf("the failure says where the website is: %v", err)
			}
		})
	}
}

// TestSenderSurvivesAPanic checks that a panic of the storage is a failure like
// any other to the sender: it is logged at once, with where it was, and not on
// every attempt, and the note is sent once the storage answers.
func TestSenderSurvivesAPanic(t *testing.T) {
	note := noteKey("site", "/prod/a/")
	for _, tt := range []struct {
		name string
		at   string // where the storage panics
		want string // what the sender logs
	}{
		{"reading and listing the notes", notesPrefix, "could not read a webhook's notes; trying again"},
		{"deleting the note", note, "webhook call failed; calling again until one succeeds"},
		{"renewing the lease", leaseKey, "could not read or renew the webhooks' lease; trying again"},
	} {
		t.Run(tt.name, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				site := &website{}
				store := newMemory()
				s := newServer(t, store, site.as("a"), "/prod/")
				logs := s.capture()
				s.change("/prod/a/")
				s.start()
				synctest.Wait() // it holds the lease, and waits for the note to settle
				store.setPanicsAt(tt.at)
				s.hooks.Wake(note)
				time.Sleep(time.Minute)

				if got := logs.String(); strings.Count(got, tt.want) != 1 || !strings.Contains(got, "(*memory).checkPanic") {
					t.Errorf("logged %s, want %q once, and where the panic was", got, tt.want)
				}
				store.setPanicsAt("")
				time.Sleep(5 * time.Minute)
				if len(site.received()) == 0 {
					t.Error("the website was not called once the storage answered")
				}
				checkNotes(t, s)
			})
		})
	}
}

// TestPanicAsTheSenderStartsAndStops checks that a panic of the storage in what
// the sender does only once, and does not try again, is logged as its failure.
func TestPanicAsTheSenderStartsAndStops(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		store := newMemory()
		s := newServer(t, store, (&website{}).as("a"), "/prod/")
		logs := s.capture()
		store.setPanicsAt(notesPrefix)
		s.start()
		synctest.Wait()
		store.setPanicsAt(leaseKey)
		s.halt()
		for _, want := range []string{"could not look for changes that no webhook sends", "could not release the webhooks' lease"} {
			if got := logs.String(); !strings.Contains(got, want) {
				t.Errorf("logged %s, want %q", got, want)
			}
		}
	})
}
