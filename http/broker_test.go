package http

import (
	"context"
	"fmt"
	"slices"
	"testing"
	"testing/synctest"
	"time"

	"github.com/steviebps/realm/pkg/storage"
)

// Notify announces a change of the chambers at changedPaths by a revision that
// is not known.
func (b *broker) Notify(changedPaths ...string) {
	b.Announce(storage.Revision{Keys: changedPaths})
}

func TestBrokerTreeSubscription(t *testing.T) {
	tests := []struct {
		name    string
		changed string
		woken   bool
	}{
		{"the root", "/a/b/", true},
		{"above the root", "/a/", true},
		{"the top", "/", true},
		{"below the root", "/a/b/c/", true},
		{"far below the root", "/a/b/c/d/e/", true},
		{"a sibling", "/a/c/", false},
		{"a name sharing a prefix", "/a/bc/", false},
		{"elsewhere", "/x/", false},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			b := newBroker(0)
			sub, unsub, ok := b.SubscribeTree("/a/b")
			if !ok {
				t.Fatal("subscription refused")
			}
			defer unsub()
			b.Notify(tt.changed)
			if got := received(sub.C()); got != tt.woken {
				t.Fatalf("woken = %v, want %v", got, tt.woken)
			}
			var want treeChanges
			if tt.woken {
				want.paths = []string{tt.changed}
			}
			if got := sub.Take(); !sameChanges(got, want) {
				t.Errorf("Take() = %+v, want %+v", got, want)
			}
		})
	}
}

func TestBrokerTreeSubscriptionCoalesces(t *testing.T) {
	b := newBroker(0)
	sub, unsub, _ := b.SubscribeTree("/a/")
	defer unsub()

	for range 3 {
		b.Notify("/a/x/")
		b.Notify("/a/y")
	}
	if !received(sub.C()) || received(sub.C()) {
		t.Fatal("expected one pending signal")
	}
	if got := sub.Take(); !sameChanges(got, treeChanges{paths: []string{"/a/x/", "/a/y/"}}) {
		t.Errorf("Take() = %+v, want each path once", got)
	}
	if got := sub.Take(); !sameChanges(got, treeChanges{}) {
		t.Errorf("second Take() = %+v, want nothing", got)
	}
}

// limitDirtyPaths sets maxDirtyPaths to n until t ends.
func limitDirtyPaths(t *testing.T, n int) {
	old := maxDirtyPaths
	maxDirtyPaths = n
	t.Cleanup(func() { maxDirtyPaths = old })
}

func TestBrokerTreeSubscriptionOverflows(t *testing.T) {
	limitDirtyPaths(t, 3)
	b := newBroker(0)
	sub, unsub, _ := b.SubscribeTree("/a/")
	defer unsub()
	for i := range 4 {
		b.Notify(fmt.Sprintf("/a/%d/", i))
	}
	if got := sub.Take(); !sameChanges(got, treeChanges{overflow: true}) {
		t.Errorf("Take() = %+v, want an overflow", got)
	}
	// and recording starts again
	b.Notify("/a/x/")
	if got := sub.Take(); !sameChanges(got, treeChanges{paths: []string{"/a/x/"}}) {
		t.Errorf("Take() after an overflow = %+v", got)
	}
	// one change of many paths overflows before it signals
	b.Notify("/a/0/", "/a/1/", "/a/2/", "/a/3/")
	if !received(sub.C()) || received(sub.C()) {
		t.Fatal("expected one pending signal")
	}
	if got := sub.Take(); !sameChanges(got, treeChanges{overflow: true}) {
		t.Errorf("Take() after one change of four paths = %+v, want an overflow", got)
	}
	// paths outside the subtree are not recorded
	b.Notify("/b/", "/a/x/")
	if got := sub.Take(); !sameChanges(got, treeChanges{paths: []string{"/a/x/"}}) {
		t.Errorf("Take() after a change in and outside the subtree = %+v", got)
	}
}

// sameChanges reports whether got is want, whatever the order of its paths.
func sameChanges(got, want treeChanges) bool {
	slices.Sort(got.paths)
	return got.overflow == want.overflow && got.missed == want.missed && got.heard == want.heard && slices.Equal(got.paths, want.paths)
}

// TestBrokerMissedChanges verifies that changes that may have been missed wake
// every subscriber, and that a subtree's is told so once, beside the paths
// it heard of.
func TestBrokerMissedChanges(t *testing.T) {
	b := newBroker(0)
	ch, unsub, _ := b.Subscribe("/x/", false)
	defer unsub()
	sub, unsubTree, _ := b.SubscribeTree("/a/")
	defer unsubTree()

	gen := b.Generation()
	b.Notify("/a/1/")
	b.Announce(storage.Revision{Missed: true})
	if got := b.Generation(); got != gen+2 {
		t.Errorf("generation = %d after two changes from %d", got, gen)
	}
	if !received(ch) || !received(sub.C()) {
		t.Fatal("expected a signal for every subscriber")
	}
	if got := sub.Take(); !sameChanges(got, treeChanges{paths: []string{"/a/1/"}, missed: true}) {
		t.Errorf("Take() = %+v, want /a/1/ and missed changes", got)
	}
	if got := sub.Take(); !sameChanges(got, treeChanges{}) {
		t.Errorf("second Take() = %+v, want nothing", got)
	}
}

// TestBrokerHeard verifies that a subtree's subscriber takes each change
// together with the revision up to which it has then heard everything,
// whether or not the change concerns it.
func TestBrokerHeard(t *testing.T) {
	b := newBroker(0)
	b.Announce(storage.Revision{Rev: 5})
	sub, unsub, _ := b.SubscribeTree("/a/")
	defer unsub()
	gen := b.Generation()
	for _, step := range []struct {
		announced storage.Revision
		want      treeChanges
	}{
		{storage.Revision{}, treeChanges{heard: 5}},
		{storage.Revision{Rev: 6, Keys: []string{"/a/x/", "/a/y/", "/b/"}}, treeChanges{paths: []string{"/a/x/", "/a/y/"}, heard: 6}},
		{storage.Revision{Rev: 7, Keys: []string{"/b/"}}, treeChanges{heard: 7}},
		{storage.Revision{Rev: 8}, treeChanges{heard: 8}},
		{storage.Revision{Keys: []string{"/a/x/"}}, treeChanges{paths: []string{"/a/x/"}, heard: 8}},
		{storage.Revision{Rev: 3, Missed: true}, treeChanges{missed: true, heard: 3}},
		{storage.Revision{Missed: true}, treeChanges{missed: true}},
	} {
		b.Announce(step.announced)
		if got := sub.Take(); !sameChanges(got, step.want) {
			t.Errorf("after %+v, Take() = %+v, want %+v", step.announced, got, step.want)
		}
		if got := b.Heard(); got != step.want.heard {
			t.Errorf("after %+v, Heard() = %d, want %d", step.announced, got, step.want.heard)
		}
	}
	// only what changes something makes shared reads stale
	if got := b.Generation() - gen; got != 5 {
		t.Errorf("counted %d changes, want 5", got)
	}
}

// TestBrokerLeavesOutMetadata verifies that a change of realm's own metadata,
// which every write of a chamber makes, wakes nobody and leaves shared reads
// as they are.
func TestBrokerLeavesOutMetadata(t *testing.T) {
	const history = storage.ReservedPrefix + "history/a"
	b := newBroker(0)
	sub, unsub, _ := b.SubscribeTree("/")
	defer unsub()
	gen := b.Generation()
	b.Announce(storage.Revision{Rev: 5, Keys: []string{history}})
	if len(sub.C()) != 0 || b.Generation() != gen {
		t.Errorf("a change of metadata alone was signaled (%t), or counted (%t)", len(sub.C()) != 0, b.Generation() != gen)
	}
	b.Announce(storage.Revision{Rev: 6, Keys: []string{history, "/a/"}})
	if got := sub.Take(); !sameChanges(got, treeChanges{paths: []string{"/a/"}, heard: 6}) {
		t.Errorf("Take() = %+v, want /a/ alone", got)
	}
}

// TestBrokerAwait verifies that Await waits for the revision it is asked for,
// and not once its context is done.
func TestBrokerAwait(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		b := newBroker(0)
		b.Announce(storage.Revision{Rev: 5})
		await := func(rev uint64) <-chan bool {
			ctx, cancel := context.WithTimeout(context.Background(), time.Minute)
			reached := make(chan bool, 1)
			go func() {
				defer cancel()
				reached <- b.Await(ctx, rev)
			}()
			synctest.Wait()
			return reached
		}
		if at := await(5); len(at) == 0 || !<-at {
			t.Error("waited for a revision announced before")
		}
		seven, nine := await(7), await(9)
		b.Announce(storage.Revision{Rev: 6})
		b.Announce(storage.Revision{Rev: 8})
		synctest.Wait()
		if len(seven) == 0 || !<-seven {
			t.Error("still waits for 7 after 8 was announced")
		}
		if len(nine) != 0 {
			t.Error("no longer waits for 9")
		}
		if start := time.Now(); <-nine || time.Since(start) != time.Minute {
			t.Error("did not give up on 9 once its context was done")
		}
		if len(b.waiting) != 0 {
			t.Errorf("%d are waited for still", len(b.waiting))
		}
	})
}

func TestBrokerTreeSubscriptionsCount(t *testing.T) {
	b := newBroker(1)
	_, unsub, ok := b.SubscribeTree("/a/")
	if !ok {
		t.Fatal("first subscription refused")
	}
	if _, _, ok := b.Subscribe("/b/", false); ok {
		t.Fatal("subscription beyond the cap was accepted")
	}
	unsub()
	if _, _, ok := b.Subscribe("/b/", false); !ok {
		t.Fatal("subscription refused after the tree subscription ended")
	}
}

func received(ch <-chan struct{}) bool {
	select {
	case <-ch:
		return true
	case <-time.After(100 * time.Millisecond):
		return false
	}
}

func TestBrokerNotifyExactPath(t *testing.T) {
	b := newBroker(0)
	ch, unsub, _ := b.Subscribe("root/", false)
	defer unsub()

	b.Notify("root/")
	if !received(ch) {
		t.Fatal("expected a signal for an exact path match")
	}
}

func TestBrokerNotifyParentWakesChild(t *testing.T) {
	b := newBroker(0)
	// A watcher on the child must be notified when the parent changes, because
	// under inheritable storage the child's merged view changes too.
	ch, unsub, _ := b.Subscribe("a/b/", false)
	defer unsub()

	b.Notify("a/")
	if !received(ch) {
		t.Fatal("expected a parent write to wake a child watcher")
	}
}

func TestBrokerNotifyChildDoesNotWakeParent(t *testing.T) {
	b := newBroker(0)
	ch, unsub, _ := b.Subscribe("a/", false)
	defer unsub()

	b.Notify("a/b/c/")
	if received(ch) {
		t.Fatal("a deeper write should not wake an ancestor watcher")
	}
}

func TestBrokerNotifyUnrelatedPath(t *testing.T) {
	b := newBroker(0)
	ch, unsub, _ := b.Subscribe("a/b/", false)
	defer unsub()

	b.Notify("x/y/")
	if received(ch) {
		t.Fatal("an unrelated write should not wake the watcher")
	}
}

func TestBrokerUnsubscribeStopsSignals(t *testing.T) {
	b := newBroker(0)
	ch, unsub, _ := b.Subscribe("root/", false)
	unsub()

	b.Notify("root/")
	if received(ch) {
		t.Fatal("expected no signal after unsubscribe")
	}
}

func TestBrokerNotifyIsNonBlockingAndCoalesces(t *testing.T) {
	b := newBroker(0)
	ch, unsub, _ := b.Subscribe("root/", false)
	defer unsub()

	// Many notifies with no reader must not block; they coalesce into the
	// single-slot buffer.
	for i := 0; i < 100; i++ {
		b.Notify("root/")
	}

	if !received(ch) {
		t.Fatal("expected at least one pending signal")
	}
	if received(ch) {
		t.Fatal("expected signals to coalesce into a single pending slot")
	}
}

func TestBrokerNormalizesTrailingSlash(t *testing.T) {
	b := newBroker(0)
	// Subscribe without a trailing slash; Notify without one either.
	ch, unsub, _ := b.Subscribe("root", false)
	defer unsub()

	b.Notify("root")
	if !received(ch) {
		t.Fatal("expected trailing-slash normalization to match paths")
	}
}

func TestBrokerMaxSubscriptions(t *testing.T) {
	b := newBroker(1)
	_, unsub, ok := b.Subscribe("a/", false)
	if !ok {
		t.Fatal("first subscription refused")
	}
	if _, _, ok := b.Subscribe("b/", false); ok {
		t.Fatal("subscription beyond the cap was accepted")
	}
	unsub()
	unsub() // idempotent: must not free a second slot
	if _, _, ok := b.Subscribe("b/", false); !ok {
		t.Fatal("subscription refused after a slot was freed")
	}
	if _, _, ok := b.Subscribe("c/", false); ok {
		t.Fatal("double unsubscribe freed two slots")
	}
}

// TestBrokerReservesStreamsForSDKs verifies that public subscriptions cannot
// take the whole cap: a quarter stays free for the others.
func TestBrokerReservesStreamsForSDKs(t *testing.T) {
	b := newBroker(8)
	var unsubs []func()
	for i := range 6 {
		_, unsub, ok := b.Subscribe("web/", true)
		if !ok {
			t.Fatalf("public subscription %d refused", i+1)
		}
		unsubs = append(unsubs, unsub)
	}
	if _, _, ok := b.Subscribe("web/", true); ok {
		t.Fatal("a public subscription took a reserved slot")
	}
	for i := range 2 {
		if _, _, ok := b.Subscribe("api/", false); !ok {
			t.Fatalf("subscription %d refused while public ones were capped", i+1)
		}
	}
	if _, _, ok := b.Subscribe("api/", false); ok {
		t.Fatal("subscription beyond the cap was accepted")
	}
	unsubs[0]()
	if _, _, ok := b.Subscribe("web/", true); !ok {
		t.Fatal("public subscription refused after one ended")
	}
}
