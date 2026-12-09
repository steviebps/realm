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

// TestUnsupportedFlagsLoggedOnce checks that a chamber snapshot warns about
// each flag this SDK cannot fully evaluate once, as a subtree snapshot does,
// however often the chamber changes.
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
	decode := func(s string) *Chamber {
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
	for _, ch := range []*Chamber{future, plain, future, both} {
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
	put := func(views map[string]*ChamberEntry) (map[string]*ChamberEntry, bool) {
		return map[string]*ChamberEntry{"/a/": a}, true
	}
	unchanged := func(views map[string]*ChamberEntry) (map[string]*ChamberEntry, bool) { return views, false }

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
	if s.editIf(v0, func(map[string]*ChamberEntry) (map[string]*ChamberEntry, bool) {
		t.Error("editIf ran fn at a stale version")
		return nil, true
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
			s.edit(func(views map[string]*ChamberEntry) (map[string]*ChamberEntry, bool) {
				if views == nil || i%10 == 0 {
					views = make(map[string]*ChamberEntry)
				}
				views["/t/"] = e
				return views, true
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
	count := func(n int) *int { return &n }
	paths := func(views map[string]*ChamberEntry) []string {
		return slices.Sorted(maps.Keys(views))
	}

	t.Run("staged until the first synced", func(t *testing.T) {
		s := newSubtreeSync()
		held := map[string]*ChamberEntry{"/r/": view("/r/"), "/r/old/": view("/r/old/")}
		r := view("/r/")
		if s.sent("/r/", r) {
			t.Error("a view sent before the first synced applies now")
		}
		if s.sent("/r/gone/", view("/r/gone/")) || s.deleted("/r/gone/") {
			t.Error("a staged view or deletion applies now")
		}
		got, changed := s.synced(count(1), held)
		if !changed || !slices.Equal(paths(got), []string{"/r/"}) || got["/r/"] != r {
			t.Errorf("first synced = %v, %v; want only the view sent", paths(got), changed)
		}
		if !s.sent("/r/x/", view("/r/x/")) || !s.deleted("/r/x/") {
			t.Error("after the first synced, views and deletions do not apply as they arrive")
		}
	})

	t.Run("a synced that drops nothing changes nothing", func(t *testing.T) {
		s := newSubtreeSync()
		_, _ = s.synced(nil, nil) // ends staging
		s.sent("/r/", view("/r/"))
		held := map[string]*ChamberEntry{"/r/": view("/r/")}
		if _, changed := s.synced(count(1), held); changed {
			t.Error("synced reported a change, dropping nothing")
		}
	})

	t.Run("an unbuilt view is sent but keeps the one held", func(t *testing.T) {
		s := newSubtreeSync()
		old := view("/r/x/")
		s.sent("/r/", view("/r/"))
		s.unbuilt("/r/x/")
		got, _ := s.synced(count(2), map[string]*ChamberEntry{"/r/x/": old, "/r/y/": view("/r/y/")})
		if !slices.Equal(paths(got), []string{"/r/", "/r/x/"}) || got["/r/x/"] != old {
			t.Errorf("views = %v; want the sent ones, with /r/x/ as held", paths(got))
		}
	})

	t.Run("a missed event keeps what was not sent, once", func(t *testing.T) {
		s := newSubtreeSync()
		_, _ = s.synced(nil, nil) // ends staging
		held := map[string]*ChamberEntry{"/r/": view("/r/"), "/r/x/": view("/r/x/")}
		s.sent("/r/", view("/r/"))
		s.missed()
		if got, changed := s.synced(nil, held); changed || len(got) != 2 {
			t.Errorf("after a missed event: %v, %v; want both kept", paths(got), changed)
		}
		s.sent("/r/", view("/r/"))
		if got, changed := s.synced(nil, held); !changed || !slices.Equal(paths(got), []string{"/r/"}) {
			t.Errorf("the next synced: %v, %v; want /r/x/ dropped", paths(got), changed)
		}
	})
}
