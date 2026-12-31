package realm

import (
	"bytes"
	"context"
	"maps"
	"slices"
	"strings"
	"testing"

	"github.com/rs/zerolog"
	"github.com/steviebps/realm/client"
)

func TestUnsupportedFlagsLoggedOnce(t *testing.T) {
	c, err := client.NewHttpClient(&client.HttpClientConfig{Address: "http://127.0.0.1:1"})
	if err != nil {
		t.Fatal(err)
	}
	var logs bytes.Buffer
	rlm, err := NewRealm(WithHttpClient(c), WithPath("/a/"), WithLogger(zerolog.New(&logs)))
	if err != nil {
		t.Fatal(err)
	}
	decode := func(s string) *receivedChamber {
		t.Helper()
		ch, err := decodeChamber([]byte(s))
		if err != nil {
			t.Fatal(err)
		}
		return ch
	}
	future := decode(`{"rules":{"later":{"type":"futureType","value":1}}}`)
	plain := decode(`{"rules":{"now":{"type":"boolean","value":true}}}`)
	both := decode(`{"rules":{"later":{"type":"futureType","value":1},"other":{"type":"futureType","value":2}}}`)

	snap := rlm.snap.(*chamberSnapshot)
	ctx := context.Background()
	for _, ch := range []*receivedChamber{future, plain, future, both} {
		snap.set(ctx, ch, 0, nil)
	}
	warnings := strings.Count(logs.String(), "does not support")
	if warnings != 2 {
		t.Fatalf("%d warnings, want 2 (later, then other):\n%s", warnings, logs.String())
	}
	if strings.Count(logs.String(), `"later"`) != 1 || strings.Count(logs.String(), `"other"`) != 1 {
		t.Errorf("each flag should be named once:\n%s", logs.String())
	}
	if got := rlm.ChamberPath(ctx); got != "/a/" {
		t.Errorf("ChamberPath = %q, want the configured path", got)
	}
}

// TestViewSet checks that a viewSet's version and refresh time advance only
// with a change, and that editIf changes nothing once the views changed
// from the version it was given.
func TestViewSet(t *testing.T) {
	var s viewSet
	if s.loaded() || s.currentVersion() != 0 || !s.refreshedAt().IsZero() {
		t.Fatal("a new viewSet is not empty")
	}
	a := &ChamberEntry{path: "/a/"}
	put := func(held *viewState) bool {
		held.views = map[string]*ChamberEntry{"/a/": a}
		return true
	}
	unchanged := func(*viewState) bool { return false }

	v0 := s.currentVersion()
	if !s.editIf(v0, put) || !s.loaded() || s.view("/a/") != a || s.currentVersion() != v0+1 {
		t.Fatalf("editIf at the current version: loaded %v, view %v, version %d", s.loaded(), s.view("/a/"), s.currentVersion())
	}
	at := s.refreshedAt()
	if at.IsZero() {
		t.Error("refreshedAt is zero after a change")
	}
	if s.edit(unchanged) || s.currentVersion() != v0+1 || s.refreshedAt() != at {
		t.Error("an edit that changed nothing advanced the version or refresh time")
	}
	s.setPosition("p")
	if s.currentPosition() != "p" || s.currentVersion() != v0+1 {
		t.Errorf("after setPosition: position %q, version %d; want it set, and the same version", s.currentPosition(), s.currentVersion())
	}
	if s.editIf(v0, func(*viewState) bool {
		t.Error("editIf ran fn at a stale version")
		return true
	}) {
		t.Error("editIf at a stale version reported a change")
	}
	if s.view("/a/") != a || s.view("/b/") != nil {
		t.Error("views changed by a refused editIf")
	}
}

// TestViewSetConcurrent reads a viewSet while it changes, for the race
// detector.
func TestViewSetConcurrent(t *testing.T) {
	var s viewSet
	tmpl, err := parsePathTemplate("/t/{x}/")
	if err != nil {
		t.Fatal(err)
	}
	done := make(chan struct{})
	go func() {
		defer close(done)
		for i := range 1000 {
			e := &ChamberEntry{path: "/t/"}
			s.edit(func(held *viewState) bool {
				if held.views == nil || i%10 == 0 {
					held.views = make(map[string]*ChamberEntry)
				}
				held.views["/t/"] = e
				return true
			})
		}
	}()
	ec := EvaluationContext{Attributes: map[string]string{"x": "y"}}
	for {
		select {
		case <-done:
			if s.currentVersion() != 1000 {
				t.Errorf("version %d, want 1000", s.currentVersion())
			}
			return
		default:
			_ = s.view("/t/")
			_ = s.resolve(tmpl, ec)
			_ = s.loaded()
		}
	}
}

// TestSubtreeSync checks what a subtree stream's events make of the views
// held, beyond the cases of sdk/conformance/stream.json: views apply only
// after the first synced event, deletions while staging, and synced events
// that change nothing.
func TestSubtreeSync(t *testing.T) {
	view := func(p string) *ChamberEntry { return &ChamberEntry{path: p} }
	sent := func(p string) viewChange { return viewChange{path: p, view: view(p)} }
	deleted := func(p string) viewChange { return viewChange{path: p, deleted: true} }
	count := func(n int) *syncedData { return &syncedData{Chambers: &n} }
	hold := func(paths ...string) *viewState {
		held := &viewState{views: make(map[string]*ChamberEntry)}
		for _, p := range paths {
			held.views[p] = view(p)
		}
		return held
	}
	paths := func(held *viewState) []string { return slices.Sorted(maps.Keys(held.views)) }

	t.Run("staged until the first synced", func(t *testing.T) {
		s := newSubtreeSync()
		held := hold("/r/", "/r/old/")
		r := sent("/r/")
		if s.sent(r) {
			t.Error("a view sent before the first synced applies now")
		}
		if s.sent(sent("/r/gone/")) || s.sent(deleted("/r/gone/")) {
			t.Error("a staged view or deletion applies now")
		}
		changed, _ := s.synced(count(1), held)
		if !changed || !slices.Equal(paths(held), []string{"/r/"}) || held.views["/r/"] != r.view {
			t.Errorf("first synced = %v, %v; want only the view sent", paths(held), changed)
		}
		if !s.sent(sent("/r/x/")) || !s.sent(deleted("/r/x/")) {
			t.Error("after the first synced, views and deletions do not apply as they arrive")
		}
	})

	t.Run("a synced that drops nothing changes nothing, but for the first", func(t *testing.T) {
		for _, resumed := range []bool{false, true} {
			s := newSubtreeSync()
			held := hold("/r/")
			ev := count(1)
			ev.Resumed = resumed
			if !resumed {
				s.sent(sent("/r/"))
			}
			if changed, err := s.synced(ev, held); !changed || err != nil {
				t.Errorf("the first synced (resumed: %v) reported %v, %v; want a change, so that a read begun before it does not replace the views", resumed, changed, err)
			}
			s.sent(sent("/r/"))
			if changed, _ := s.synced(count(1), held); changed {
				t.Error("synced reported a change, dropping nothing")
			}
		}
	})

	t.Run("an unbuilt view is sent but keeps the one held", func(t *testing.T) {
		s := newSubtreeSync()
		held := hold("/r/x/", "/r/y/")
		old := held.views["/r/x/"]
		s.sent(sent("/r/"))
		s.sent(viewChange{path: "/r/x/"})
		_, _ = s.synced(count(2), held)
		if !slices.Equal(paths(held), []string{"/r/", "/r/x/"}) || held.views["/r/x/"] != old {
			t.Errorf("views = %v; want the sent ones, with /r/x/ as held", paths(held))
		}
	})

	t.Run("a snapshot that starts over replaces what is staged", func(t *testing.T) {
		s := newSubtreeSync()
		for range 10 {
			s.sent(sent("/r/"))
			s.sent(sent("/r/x/"))
			s.sent(viewChange{path: "/r/x/"})
			s.sent(deleted("/r/y/"))
			s.sent(viewChange{path: "/r/y/"})
		}
		// the views of /r/ and /r/x/ and, of /r/y/, that it was deleted and
		// is back
		n := 0
		for _, changes := range s.staged {
			n += len(changes)
		}
		if n != 4 {
			t.Errorf("%d changes are staged, want 4", n)
		}
	})

	t.Run("a missed event keeps what was not sent, once", func(t *testing.T) {
		s := newSubtreeSync()
		held := hold()
		_, _ = s.synced(nil, held) // ends staging
		held = hold("/r/", "/r/x/")
		s.sent(sent("/r/"))
		s.missed()
		if changed, _ := s.synced(nil, held); changed || len(held.views) != 2 {
			t.Errorf("after a missed event: %v, %v; want both kept", paths(held), changed)
		}
		s.sent(sent("/r/"))
		if changed, _ := s.synced(nil, held); !changed || !slices.Equal(paths(held), []string{"/r/"}) {
			t.Errorf("the next synced: %v, %v; want /r/x/ dropped", paths(held), changed)
		}
	})
}
