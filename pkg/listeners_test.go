package realm

import (
	"net/http"
	"testing"
	"testing/synctest"
	"time"

	"github.com/rs/zerolog"
	"github.com/steviebps/realm/client"
)

// listenedRealm returns a started Realm whose chamber changes at each poll,
// about every minute, and the server it polls.
func listenedRealm(t *testing.T) (*Realm, *pathServer) {
	t.Helper()
	responses := make([]refreshResponse, 100)
	for i := range responses {
		msg := string(rune('a' + i%2))
		responses[i].Chamber = &msg
	}
	srv := &pathServer{t: t, responses: map[string][]refreshResponse{"/a/": responses}}
	c, err := client.NewHttpClient(&client.HttpClientConfig{Address: "http://realm.test", Transport: http.RoundTripper(srv)})
	if err != nil {
		t.Fatal(err)
	}
	rlm, err := NewRealm(WithHttpClient(c), WithPath("/a/"), WithLogger(zerolog.Nop()), WithStreaming(false), WithPollingInterval(time.Minute))
	if err != nil {
		t.Fatal(err)
	}
	if err := rlm.Start(); err != nil {
		t.Fatal(err)
	}
	return rlm, srv
}

// polls lets rlm poll at least twice more.
func polls() {
	time.Sleep(3 * time.Minute)
	synctest.Wait()
}

func TestSlowListener(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		rlm, srv := listenedRealm(t)
		defer rlm.Stop()
		calls, release := make(chan struct{}, 100), make(chan struct{})
		unsubscribe := rlm.Subscribe(func() {
			calls <- struct{}{}
			<-release
		})
		defer unsubscribe()
		others := 0
		defer rlm.Subscribe(func() { others++ })()

		polls()
		if got := srv.made(); got < 3 {
			t.Errorf("%d requests made while a listener blocks, want at least 3", got)
		}
		changes := srv.made() - 1
		if others != changes {
			t.Errorf("the other listener was called %d times, want %d", others, changes)
		}
		if len(calls) != 1 {
			t.Errorf("the blocked listener was called %d times, want 1", len(calls))
		}
		rlm.Stop()
		release <- struct{}{}
		synctest.Wait()
		if len(calls) != 2 {
			t.Errorf("after the changes during its first call, it was called %d times, want 2", len(calls))
		}
		close(release)
		synctest.Wait()
		if len(calls) != 2 {
			t.Errorf("without another change, it was called %d times, want 2", len(calls))
		}
	})
}

func TestUnsubscribeDuringCall(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		rlm, _ := listenedRealm(t)
		defer rlm.Stop()
		calls, release := make(chan struct{}, 100), make(chan struct{})
		unsubscribe := rlm.Subscribe(func() {
			calls <- struct{}{}
			<-release
		})
		polls()
		unsubscribe()
		unsubscribe()
		close(release)
		polls()
		if len(calls) != 1 {
			t.Errorf("the listener was called %d times, want only the call under way when it unsubscribed", len(calls))
		}
	})
}

func TestListenerStopsAndUnsubscribes(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		rlm, srv := listenedRealm(t)
		calls := 0
		var unsubscribe func()
		subscribed := make(chan struct{})
		unsubscribe = rlm.Subscribe(func() {
			<-subscribed
			calls++
			rlm.Stop()
			unsubscribe()
		})
		close(subscribed)
		polls()
		made := srv.made()
		polls()
		if calls != 1 || srv.made() != made {
			t.Errorf("%d calls and %d more requests, want 1 and none", calls, srv.made()-made)
		}
	})
}
