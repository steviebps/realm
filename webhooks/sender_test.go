package webhooks

import (
	"bytes"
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
	"github.com/steviebps/realm/helper/logging"
	"github.com/steviebps/realm/pkg/storage"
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
// webhook's.
func TestNotesRealmDidNotWrite(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		store, site := newMemory(), &website{}
		s := newServer(t, store, site.as("a"), "/prod/")
		for key, value := range map[string]string{
			noteKey("site", "/prod/a/"):        `"what is this"`,
			noteKey("site", "/staging/"):       `{"id":"1"}`,
			notesKey("site") + "prod/no-slash": `{}`,
			noteKey("removed", "/prod/a/"):     `{}`,
		} {
			if err := store.Put(context.Background(), storage.StorageEntry{Key: key, Value: []byte(value)}); err != nil {
				t.Fatal(err)
			}
		}
		s.start()
		time.Sleep(time.Minute)
		checkCalls(t, site.received(), []string{"/prod/a/"})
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
		var logs bytes.Buffer
		s.ctx = logging.New(&logs).WithContext(context.Background())
		s.start()
		s.change("/prod/a/")
		time.Sleep(time.Hour)
		s.halt()

		out := logs.String()
		if n := strings.Count(out, "webhook call failed"); n < 2 || n > 3 {
			t.Errorf("%d lines for failures over 12 minutes, want one each 5 minutes:\n%s", n, out)
		}
		if strings.Count(out, "succeeded after earlier failures") != 1 {
			t.Errorf("want one line for the recovery:\n%s", out)
		}
		if strings.Contains(out, "example.com") || strings.Contains(out, "hunter2") {
			t.Errorf("the log holds the URL:\n%s", out)
		}
		if !strings.Contains(out, `"webhook":"site"`) || !strings.Contains(out, "connection refused") {
			t.Errorf("the log does not say which webhook failed, and why:\n%s", out)
		}
	})
}

// TestUnreachable checks what is said of a website that cannot be reached:
// why, and nothing of its URL, whose host may hold a token too.
func TestUnreachable(t *testing.T) {
	const host = "hunter2.example.com"
	certificate := func(err error) error { return &tls.CertificateVerificationError{Err: err} }
	for _, tt := range []struct {
		name string
		err  error
		want string
	}{
		{"no such host", &net.OpError{Op: "dial", Net: "tcp", Err: &net.DNSError{Err: "no such host", Name: host, Server: "10.0.0.2:53", IsNotFound: true}}, "no such host"},
		{"refused", &net.OpError{Op: "dial", Net: "tcp", Addr: &net.TCPAddr{IP: net.IPv4(10, 0, 0, 7), Port: 3000}, Err: os.NewSyscallError("connect", syscall.ECONNREFUSED)}, "refused"},
		{"a certificate for another host", certificate(x509.HostnameError{Certificate: &x509.Certificate{DNSNames: []string{"www.example.com"}}, Host: host}), "certificate"},
		{"an unknown authority", certificate(x509.UnknownAuthorityError{}), "unknown authority"},
		{"an error that names the host", errors.New("no route to HUNTER2.example.com"), "could not be reached"},
		{"closed", io.ErrUnexpectedEOF, "unexpected EOF"},
	} {
		t.Run(tt.name, func(t *testing.T) {
			site := roundTripper(func(*http.Request) (*http.Response, error) { return nil, tt.err })
			s := newServer(t, newMemory(), site, "/prod/")
			s.hooks.hooks[0].url = "https://" + host + "/"
			_, err := newSender(s.hooks, s.hooks.hooks[0]).post(t.Context(), batch{}, time.Now())
			if err == nil || !strings.Contains(err.Error(), tt.want) {
				t.Fatalf("the failure is %v, want one with %q", err, tt.want)
			}
			if strings.Contains(strings.ToLower(err.Error()), "hunter2") || strings.Contains(err.Error(), "10.0.0.7") {
				t.Errorf("the failure says where the website is: %v", err)
			}
		})
	}
}
