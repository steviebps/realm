package realm

import (
	"testing"
	"testing/synctest"
	"time"
)

// listenedRealm returns a started Realm whose chamber changes at each poll,
// about every minute, the server it polls, and where it logs.
func listenedRealm(t *testing.T) (*Realm, *pathServer, *syncBuffer) {
	t.Helper()
	responses := make([]refreshResponse, 100)
	for i := range responses {
		msg := string(rune('a' + i%2))
		responses[i].Chamber = &msg
	}
	srv := &pathServer{t: t, responses: map[string][]refreshResponse{"/a/": responses}}
	log := &syncBuffer{}
	rlm, err := newCaseRealm(srv, clientStep{Path: "/a/", PollingInterval: time.Minute.Milliseconds()}, log)
	if err != nil {
		t.Fatal(err)
	}
	if err := rlm.Start(); err != nil {
		t.Fatal(err)
	}
	return rlm, srv, log
}

// polls lets rlm poll at least twice more.
func polls() {
	time.Sleep(3 * time.Minute)
	synctest.Wait()
}

func TestSlowListener(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		rlm, srv, _ := listenedRealm(t)
		defer rlm.Stop()
		calls, release := make(chan struct{}, 100), make(chan struct{})
		unsubscribe := rlm.Subscribe(func() {
			calls <- struct{}{}
			<-release
		})
		defer unsubscribe()
		others := 0
		// never unsubscribed: synctest fails if that leaves a goroutine behind
		rlm.Subscribe(func() { others++ })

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

func TestListenerPanics(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		rlm, srv, log := listenedRealm(t)
		defer rlm.Stop()
		calls, others := 0, 0
		rlm.Subscribe(func() {
			calls++
			panic("boom")
		})
		rlm.Subscribe(func() { others++ })
		polls()
		changes := srv.made() - 1
		if changes < 2 || calls != changes || others != changes {
			t.Errorf("after %d changes, the listener was called %d times and the other %d, want each told of at least 2", changes, calls, others)
		}
		if got := log.count(`"panic":"boom"`); got != calls {
			t.Errorf("%d panics logged, want %d:\n%s", got, calls, log)
		}
	})
}

func TestUnsubscribeDuringCall(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		rlm, _, _ := listenedRealm(t)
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
		rlm, srv, _ := listenedRealm(t)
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
