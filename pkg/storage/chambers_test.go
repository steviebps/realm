package storage

import (
	"context"
	"errors"
	"slices"
	"testing"
)

type testStorage struct{}

func (f *testStorage) Get(ctx context.Context, logicalPath string) (*StorageEntry, error) {
	return &StorageEntry{Key: "test", Value: []byte{}}, nil
}

func (f *testStorage) Put(ctx context.Context, e StorageEntry) error {
	return nil

}
func (f *testStorage) List(ctx context.Context, prefix string) ([]string, error) {
	return []string{}, nil

}
func (f *testStorage) Delete(ctx context.Context, key string) error {
	return nil
}

func (f *testStorage) Close(ctx context.Context) error {
	return nil
}

// mapStorage serves fixed entries, at the revisions in versions (0 when
// unlisted), and fails reads of keys listed in failing.
type mapStorage struct {
	testStorage
	entries  map[string]string
	versions map[string]uint64
	failing  map[string]error
}

func (m *mapStorage) Get(ctx context.Context, key string) (*StorageEntry, error) {
	if err := m.failing[key]; err != nil {
		return nil, err
	}
	v, ok := m.entries[key]
	if !ok {
		return nil, &NotFoundError{key}
	}
	return &StorageEntry{Key: key, Value: []byte(v), Version: m.versions[key]}, nil
}

func TestGetSurfacesParentReadErrors(t *testing.T) {
	src := &mapStorage{
		entries: map[string]string{
			"/app/":      `{"rules":{"beta":{"type":"boolean","value":true}}}`,
			"/app/prod/": `{"rules":{}}`,
		},
	}
	s := NewChambers(src, true)

	// a parent that was never created is simply skipped
	delete(src.entries, "/app/")
	if _, err := s.View(context.Background(), "/app/prod/"); err != nil {
		t.Fatalf("missing parent should be skipped, got %v", err)
	}

	// but a parent that fails to read must not silently drop its rules
	src.entries["/app/"] = `{"rules":{"beta":{"type":"boolean","value":true}}}`
	boom := errors.New("storage unavailable")
	src.failing = map[string]error{"/app/": boom}
	if _, err := s.View(context.Background(), "/app/prod/"); !errors.Is(err, boom) {
		t.Fatalf("expected the parent's read error, got %v", err)
	}
}

func TestInheritableFailsOnUnparsableParent(t *testing.T) {
	ctx := context.Background()
	src, err := NewBigCacheStorage(map[string]string{})
	if err != nil {
		t.Fatal(err)
	}
	if err := src.Put(ctx, StorageEntry{Key: "/a/", Value: []byte(`{"rules":{"kill":{"type":"boolean","value":true,"overrides":[]}}}`)}); err != nil {
		t.Fatal(err)
	}
	if err := src.Put(ctx, StorageEntry{Key: "/a/b/", Value: []byte(`{"rules":{}}`)}); err != nil {
		t.Fatal(err)
	}
	inh := NewChambers(src, true)
	if e, err := inh.View(ctx, "/a/b/"); err == nil {
		t.Fatalf("Get = %s, want an error for the unparsable parent", e.Value)
	}
}

// TestChambersShareParses verifies that every read of a chamber through
// Chambers (its layer, a lineage, a view, a subtree) reuses the chamber last
// parsed while its stored bytes are unchanged, and parses it again once they
// change.
func TestChambersShareParses(t *testing.T) {
	ctx := context.Background()
	src := &mapStorage{entries: map[string]string{
		"/":     `{"rules":{"a":{"type":"boolean","value":true}}}`,
		"/x/":   `{"rules":{"b":{"type":"boolean","value":true}}}`,
		"/x/y/": `{"rules":{}}`,
	}}
	c := NewChambers(src, true)

	first, err := c.Layer(ctx, "/x/")
	if err != nil || first.Chamber == nil {
		t.Fatalf("Layer: %+v, %v", first, err)
	}
	lin, err := c.Lineage(ctx, "/x/y/")
	if err != nil {
		t.Fatal(err)
	}
	if lin.Layers[1].Path != "/x/" || lin.Layers[1].Chamber != first.Chamber {
		t.Error("Lineage parsed the parent again")
	}
	built, err := c.LineageFrom(ctx, c.Layer, "/x/y/")
	if err != nil {
		t.Fatal(err)
	}
	if built.Layers[1].Chamber != first.Chamber {
		t.Error("LineageFrom with Layer parsed the parent again")
	}
	for v, err := range c.ReadTree(ctx, []string{"/x/y/"}) {
		if err != nil || v.Chamber.Rules["b"] != first.Chamber.Rules["b"] {
			t.Errorf("ReadTree: %+v, %v; want the parent's parsed flag", v, err)
		}
	}

	src.entries["/x/"] = `{"rules":{"b":{"type":"boolean","value":false}}}`
	again, err := c.Layer(ctx, "/x/")
	if err != nil {
		t.Fatal(err)
	}
	if again.Chamber == first.Chamber || again.Chamber.Rules["b"].Value != false {
		t.Errorf("a changed chamber was not parsed again: %+v", again.Chamber.Rules["b"])
	}
}

// TestChambersWithoutInheritance verifies that chambers that do not inherit
// read each chamber alone, and serve it exactly as stored.
func TestChambersWithoutInheritance(t *testing.T) {
	ctx := context.Background()
	src := &mapStorage{entries: map[string]string{
		"/":   `{"rules":{"a":{"type":"boolean","value":true}}}`,
		"/x/": `{ "rules": {} }`,
	}}
	c := NewChambers(src, false)
	if c.Inheritable() {
		t.Error("Inheritable = true")
	}
	e, err := c.View(ctx, "/x/")
	if err != nil || string(e.Value) != `{ "rules": {} }` {
		t.Errorf("View = %v, %v; want the chamber as stored", e, err)
	}
	lin, err := c.LineageFrom(ctx, c.Layer, "/x/")
	if err != nil || lin.Inheritable || len(lin.Layers) != 1 {
		t.Errorf("LineageFrom = %+v, %v; want the chamber alone", lin, err)
	}
	v, err := c.ViewFrom(ctx, c.Layer, "/x/")
	if err != nil || len(v.Chamber.Rules) != 0 {
		t.Errorf("ViewFrom = %+v, %v; want no inherited flags", v, err)
	}
}

// TestLineageForUpdate checks that the chamber itself is read past a cache
// that lags it, as Update reads it, and that it need not be stored.
func TestLineageForUpdate(t *testing.T) {
	ctx := context.Background()
	source, err := NewBigCacheStorage(map[string]string{})
	if err != nil {
		t.Fatal(err)
	}
	cache, err := NewBigCacheStorage(map[string]string{})
	if err != nil {
		t.Fatal(err)
	}
	stg, err := NewCacheableStorage(cache, source)
	if err != nil {
		t.Fatal(err)
	}
	chambers := NewChambers(stg, true)
	const old, now = `{"rules":{"x":{"type":"boolean","value":false}}}`, `{"rules":{"x":{"type":"boolean","value":true}}}`
	for _, p := range []string{"/", "/a/"} {
		if err := stg.Put(ctx, StorageEntry{Key: p, Value: []byte(old)}); err != nil {
			t.Fatal(err)
		}
	}
	if _, err := chambers.Lineage(ctx, "/a/"); err != nil { // fills the cache
		t.Fatal(err)
	}
	if err := source.Put(ctx, StorageEntry{Key: "/a/", Value: []byte(now)}); err != nil {
		t.Fatal(err)
	}

	lin, err := chambers.LineageForUpdate(ctx, "/a/")
	if err != nil {
		t.Fatal(err)
	}
	if len(lin.Layers) != 2 || lin.Layers[1].Path != "/" || lin.Layers[1].Chamber == nil {
		t.Fatalf("layers = %+v, want /a/ then /", lin.Layers)
	}
	if own := lin.Layers[0]; string(own.Raw) != now || own.Chamber.Rules["x"].Value != true {
		t.Errorf("own layer = %s, want the stored %s", own.Raw, now)
	}

	lin, err = chambers.LineageForUpdate(ctx, "/b/")
	if err != nil || lin.Stored() || len(lin.Layers) != 2 {
		t.Errorf("a chamber not stored: %+v, %v; want its ancestors alone", lin, err)
	}
}

// TestChambersAffecting verifies that Affecting yields each chamber that the
// values at or below the paths come from, reading each once.
func TestChambersAffecting(t *testing.T) {
	const flag = `{"rules":{"f":{"type":"boolean","value":true}}}`
	entries := map[string]string{
		"/": flag, "/a/": flag, "/a/b/": flag, "/a/b/c/": "{", "/a/z/": flag, "/ab/": flag,
		"/_realm/history/a/": flag,
	}
	for _, tt := range []struct {
		name        string
		inheritable bool
		paths       []string
		// want are the paths yielded with a chamber, or with why it cannot be
		// parsed
		want []string
	}{
		{"no paths", true, nil, nil},
		{"with those above", true, []string{"/a/b/"}, []string{"/", "/a/", "/a/b/", "/a/b/c/"}},
		{"without inheritance", false, []string{"/a/b/"}, []string{"/a/b/", "/a/b/c/"}},
		{"everything", true, []string{"/"}, []string{"/", "/a/", "/a/b/", "/a/b/c/", "/a/z/", "/ab/"}},
		{"paths that share parents, or are below another", true, []string{"/a/z/", "/a/b/c/", "/a/b/"}, []string{"/", "/a/", "/a/b/", "/a/b/c/", "/a/z/"}},
		{"where nothing is stored", true, []string{"/a/n/o/"}, []string{"/", "/a/"}},
	} {
		listing := newListingStorage(entries)
		for name, store := range map[string]Storage{"listing": listing, "scanning": &scanningStorage{listingStorage: newListingStorage(entries)}} {
			t.Run(tt.name+"/"+name, func(t *testing.T) {
				var got []string
				for layer, err := range NewChambers(store, tt.inheritable).Affecting(t.Context(), tt.paths) {
					if err != nil {
						t.Fatal(err)
					}
					if (layer.Err != nil) != (layer.Path == "/a/b/c/") {
						t.Errorf("%s: Err = %v", layer.Path, layer.Err)
					}
					if layer.Chamber != nil || layer.Err != nil {
						got = append(got, layer.Path)
					}
				}
				slices.Sort(got)
				if !slices.Equal(got, tt.want) {
					t.Errorf("yielded %v, want %v", got, tt.want)
				}
			})
		}
		for p, n := range listing.reads {
			if n != 1 {
				t.Errorf("%s: %s was read %d times", tt.name, p, n)
			}
		}
	}
}
