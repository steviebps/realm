package http

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"testing"

	realm "github.com/steviebps/realm/pkg"
	"github.com/steviebps/realm/pkg/storage"
)

// TestConstraintsBindChambersBelow drives constraints through the API, on
// every kind of storage (with and without range scans): a parent's
// constraints bind the definitions of its flag below it, which may tighten
// them but never widen them or change the flag's type, and a parent cannot
// add or tighten constraints that a definition below breaks, unless a seal
// hides it.
func TestConstraintsBindChambersBelow(t *testing.T) {
	for name, newStorage := range deleteBackends {
		t.Run(name, func(t *testing.T) {
			srv := newInheritableTestServerOn(t, newStorage(t))
			base := srv.URL + "/v1/chambers"

			hold := func(value int, extra string) string {
				return fmt.Sprintf(`{"rules":{"hold":{"type":"number","value":%d%s}}}`, value, extra)
			}
			const bounds = `,"constraints":{"minimum":1,"maximum":72}`
			steps := []struct {
				name       string
				method     string
				path       string
				body       string
				want       int
				wantErrors []string
			}{
				{name: "the parent constrains the flag", method: http.MethodPost, path: "/", body: hold(24, bounds), want: http.StatusCreated},
				{name: "a child within them", method: http.MethodPost, path: "/t/a/", body: hold(48, ""), want: http.StatusCreated},
				{name: "a child outside them", method: http.MethodPost, path: "/t/b/", body: hold(7200, ""), want: http.StatusBadRequest,
					wantErrors: []string{`flag "hold" must satisfy its constraints in /: default value: 7200 is greater than the maximum, 72`}},
				{name: "a child's rule outside them", method: http.MethodPost, path: "/t/b/", body: hold(24, `,"targeting":[{"id":"long","value":96}]`), want: http.StatusBadRequest,
					wantErrors: []string{`flag "hold" must satisfy its constraints in /: targeting rule long: 96 is greater than the maximum, 72`}},
				{name: "a child's paused rule outside them", method: http.MethodPost, path: "/t/b/", body: hold(24, `,"pausedTargeting":[{"value":0}]`), want: http.StatusBadRequest,
					wantErrors: []string{`flag "hold" must satisfy its constraints in /: paused targeting rule #1: 0 is less than the minimum, 1`}},
				{name: "a child widening them", method: http.MethodPost, path: "/t/b/", body: hold(96, `,"constraints":{"maximum":100}`), want: http.StatusBadRequest,
					wantErrors: []string{`flag "hold" must satisfy its constraints in /: default value: 96 is greater than the maximum, 72`}},
				{name: "a child changing the type", method: http.MethodPost, path: "/t/b/", body: `{"rules":{"hold":{"type":"string","value":"24"}}}`, want: http.StatusBadRequest,
					wantErrors: []string{`flag "hold" is a number flag in /, whose constraints bind the chambers below it, so it cannot be a string flag here`}},
				{name: "a child tightening them", method: http.MethodPost, path: "/t/b/", body: hold(24, `,"constraints":{"maximum":48}`), want: http.StatusCreated},
				{name: "the tighter bound binds below it", method: http.MethodPost, path: "/t/b/c/", body: hold(60, ""), want: http.StatusBadRequest,
					wantErrors: []string{`flag "hold" must satisfy its constraints in /t/b/: default value: 60 is greater than the maximum, 48`}},
				{name: "a patch beside it", method: http.MethodPatch, path: "/t/a/", body: `{"rules":{"other":{"type":"boolean","value":true}}}`, want: http.StatusNoContent},
				{name: "a patch of it", method: http.MethodPatch, path: "/t/a/", body: hold(100, ""), want: http.StatusBadRequest,
					wantErrors: []string{`flag "hold" must satisfy its constraints in /: default value: 100 is greater than the maximum, 72`}},
				{name: "tightening the parent's past a child", method: http.MethodPost, path: "/", body: hold(24, `,"constraints":{"minimum":1,"maximum":36}`), want: http.StatusBadRequest,
					wantErrors: []string{`flag "hold": chambers below define it outside its new constraints: /t/a/ (default value: 48 is greater than the maximum, 36)`}},
				{name: "changing the parent's type past the children", method: http.MethodPost, path: "/", body: `{"rules":{"hold":{"type":"string","value":"24","constraints":{"maxLength":3}}}}`, want: http.StatusBadRequest,
					wantErrors: []string{`flag "hold": chambers below define it outside its new constraints: /t/a/ (a number flag), /t/b/ (a number flag)`}},
				{name: "a patch of the parent's is checked too", method: http.MethodPatch, path: "/", body: hold(24, `,"constraints":{"maximum":40}`), want: http.StatusBadRequest,
					wantErrors: []string{`flag "hold": chambers below define it outside its new constraints: /t/a/ (default value: 48 is greater than the maximum, 40)`}},
				{name: "rewriting the parent with the same constraints", method: http.MethodPost, path: "/", body: `{"rules":{"hold":{"type":"number","value":30` + bounds + `}}}`, want: http.StatusCreated},
				{name: "a definition below a seal", method: http.MethodPost, path: "/t/h/x/", body: hold(70, ""), want: http.StatusCreated},
				{name: "the seal", method: http.MethodPost, path: "/t/h/", body: hold(24, `,"sealed":true`), want: http.StatusCreated},
				{name: "tightening past a hidden definition", method: http.MethodPost, path: "/", body: hold(24, `,"constraints":{"minimum":1,"maximum":50}`), want: http.StatusCreated},
				{name: "removing the parent's constraints", method: http.MethodPost, path: "/", body: hold(24, ""), want: http.StatusCreated},
				{name: "the child's own still bind below it", method: http.MethodPost, path: "/t/b/c/", body: hold(60, ""), want: http.StatusBadRequest,
					wantErrors: []string{`flag "hold" must satisfy its constraints in /t/b/: default value: 60 is greater than the maximum, 48`}},
				{name: "and only below it", method: http.MethodPost, path: "/t/d/", body: hold(7200, ""), want: http.StatusCreated},
			}
			for _, s := range steps {
				status, out := call(t, nil, s.method, base+s.path, s.body, "")
				if status != s.want {
					t.Fatalf("%s: %s %s = %d %v, want %d", s.name, s.method, s.path, status, out.Errors, s.want)
				}
				if s.wantErrors != nil && !slices.Equal(out.Errors, s.wantErrors) {
					t.Errorf("%s: errors = %q, want %q", s.name, out.Errors, s.wantErrors)
				}
			}
		})
	}
}

// TestConstraintsNameOffenders checks that a refused change of constraints
// names a bounded number of the definitions below that break it, in path
// order, and counts the rest.
func TestConstraintsNameOffenders(t *testing.T) {
	srv := newInheritableTestServer(t)
	base := srv.URL + "/v1/chambers"
	for i := range 12 {
		if status, out := call(t, nil, http.MethodPost, fmt.Sprintf("%s/t/n%02d/", base, i), `{"rules":{"hold":{"type":"number","value":60}}}`, ""); status != http.StatusCreated {
			t.Fatalf("child %d: %d %v", i, status, out.Errors)
		}
	}
	status, out := call(t, nil, http.MethodPost, base+"/", `{"rules":{"hold":{"type":"number","value":24,"constraints":{"maximum":50}}}}`, "")
	var listed []string
	for i := range 10 {
		listed = append(listed, fmt.Sprintf("/t/n%02d/ (default value: 60 is greater than the maximum, 50)", i))
	}
	want := `flag "hold": chambers below define it outside its new constraints: ` + strings.Join(listed, ", ") + ", and 2 more"
	if status != http.StatusBadRequest || len(out.Errors) != 1 || out.Errors[0] != want {
		t.Fatalf("= %d %q, want 400 %q", status, out.Errors, want)
	}
}

func TestConstraintsWithoutInheritance(t *testing.T) {
	stg, err := storage.NewBigCacheStorage(map[string]string{})
	if err != nil {
		t.Fatal(err)
	}
	h, err := NewHandler(context.Background(), HandlerConfig{Chambers: storage.NewChambers(stg, false)})
	if err != nil {
		t.Fatal(err)
	}
	srv := httptest.NewServer(h)
	t.Cleanup(srv.Close)
	base := srv.URL + "/v1/chambers"

	for _, s := range []struct {
		path, body string
		want       int
	}{
		{"/", `{"rules":{"hold":{"type":"number","value":24,"constraints":{"maximum":72}}}}`, http.StatusCreated},
		{"/t/", `{"rules":{"hold":{"type":"number","value":7200}}}`, http.StatusCreated},
		{"/", `{"rules":{"hold":{"type":"number","value":24,"constraints":{"maximum":36}}}}`, http.StatusCreated},
		{"/", `{"rules":{"hold":{"type":"number","value":48,"constraints":{"maximum":36}}}}`, http.StatusBadRequest},
	} {
		if status, out := call(t, nil, http.MethodPost, base+s.path, s.body, ""); status != s.want {
			t.Fatalf("POST %s %s = %d %v, want %d", s.path, s.body, status, out.Errors, s.want)
		}
	}
}

// TestFlagMetadataRoundTrips checks that what a flag says about itself is
// stored and served as written.
func TestFlagMetadataRoundTrips(t *testing.T) {
	srv := newInheritableTestServer(t)
	base := srv.URL + "/v1/chambers"
	const flag = `{"type":"number","value":24,"description":"How long an online order is held before its stock is released","owner":"ordering","lifecycle":"permanent","constraints":{"minimum":1,"maximum":72,"multipleOf":1}}`
	if status, out := call(t, nil, http.MethodPost, base+"/", `{"rules":{"orders.holdHours":`+flag+`}}`, ""); status != http.StatusCreated {
		t.Fatalf("POST: %d %v", status, out.Errors)
	}
	for _, p := range []string{"/", "/t/a/"} {
		if p != "/" {
			if status, out := call(t, nil, http.MethodPost, base+p, `{"rules":{}}`, ""); status != http.StatusCreated {
				t.Fatalf("POST %s: %d %v", p, status, out.Errors)
			}
		}
		status, out := call(t, nil, http.MethodGet, base+p, "", "")
		var c struct {
			Rules map[string]json.RawMessage `json:"rules"`
		}
		if status != http.StatusOK || json.Unmarshal(out.Data, &c) != nil {
			t.Fatalf("GET %s: %d %s", p, status, out.Data)
		}
		if got := string(c.Rules["orders.holdHours"]); got != flag {
			t.Errorf("GET %s serves\n %s\nwant\n %s", p, got, flag)
		}
	}
	// the SDK reads it
	status, out := call(t, nil, http.MethodGet, base+"/t/a/", "", "")
	var c realm.Chamber
	if status != http.StatusOK || json.Unmarshal(out.Data, &c) != nil {
		t.Fatalf("GET: %d %s", status, out.Data)
	}
	f := c.Rules["orders.holdHours"]
	if f.Owner != "ordering" || f.Lifecycle != realm.LifecyclePermanent {
		t.Errorf("flag = %+v", f)
	}
}

// storeChambers puts each chamber in stg at its path, around the server, so
// that it may hold what a write would be refused.
func storeChambers(t *testing.T, stg storage.Storage, chambers map[string]string) {
	t.Helper()
	for p, body := range chambers {
		if err := stg.Put(context.Background(), storage.StorageEntry{Key: p, Value: []byte(body)}); err != nil {
			t.Fatal(err)
		}
	}
}

// TestLiftingASealChecksBelow checks that a write that stops sealing a flag,
// however it does, is refused when it would uncover a definition that breaks
// the constraints of any chamber above it, and otherwise goes through.
func TestLiftingASealChecksBelow(t *testing.T) {
	const (
		plain       = `{"rules":{"hold":{"type":"number","value":24}}}`
		sealed      = `{"rules":{"hold":{"type":"number","value":24,"sealed":true}}}`
		constrained = `{"rules":{"hold":{"type":"number","value":24,"constraints":{"maximum":72}}}}`
		both        = `{"rules":{"hold":{"type":"number","value":24,"sealed":true,"constraints":{"maximum":72}}}}`
		over        = `{"rules":{"hold":{"type":"number","value":90}}}`
		within      = `{"rules":{"hold":{"type":"number","value":48}}}`
		empty       = `{"rules":{}}`
		broken      = `{"rules":{"hold":{"type":"number","value":"x"}}}`
	)
	refusal := func(offenders string) string {
		return `flag "hold": lifting its seal would serve definitions below that break its constraints: ` + offenders
	}
	overIn := func(path string) string {
		return refusal("/t/a/ (default value: 90 is greater than the maximum, 72, against the constraints in " + path + ")")
	}
	type write struct{ method, path, body string }
	tests := []struct {
		name string
		// stored is what the chambers hold, by path, before the write.
		stored map[string]string
		write  write
		// want is the refusal, a 400; empty when the write succeeds.
		want string
	}{
		{"a PUT unsealing it", map[string]string{"/t/": both, "/t/a/": over},
			write{http.MethodPost, "/t/", constrained}, overIn("/t/")},
		{"a PATCH unsealing it", map[string]string{"/t/": both, "/t/a/": over},
			write{http.MethodPatch, "/t/", constrained}, overIn("/t/")},
		{"a PUT unsealing it below the constraints", map[string]string{"/": constrained, "/t/": sealed, "/t/a/": over},
			write{http.MethodPost, "/t/", plain}, overIn("/")},
		{"a PUT leaving it out", map[string]string{"/": constrained, "/t/": sealed, "/t/a/": over},
			write{http.MethodPost, "/t/", empty}, overIn("/")},
		{"a DELETE of the chamber", map[string]string{"/": constrained, "/t/": sealed, "/t/a/": over},
			write{http.MethodDelete, "/t/", ""}, overIn("/")},
		{"a definition of another type", map[string]string{"/": `{"rules":{"hold":{"type":"string","value":"x","constraints":{"maxLength":3}}}}`, "/t/": sealed, "/t/a/": over},
			write{http.MethodDelete, "/t/", ""}, refusal("/t/a/ (a number flag, against the constraints in /)")},
		{"constraints between the seal and the definition", map[string]string{"/t/": sealed, "/t/a/": constrained, "/t/a/b/": over},
			write{http.MethodPost, "/t/", plain}, refusal("/t/a/b/ (default value: 90 is greater than the maximum, 72, against the constraints in /t/a/)")},
		{"constraints changed as it is unsealed", map[string]string{"/t/": sealed, "/t/a/": over},
			write{http.MethodPost, "/t/", constrained}, overIn("/t/")},
		{"constraints that cannot be read", map[string]string{"/": `{"rules":{"hold":{"type":"number","value":24,"constraints":{"newer":1}}}}`, "/t/": sealed, "/t/a/": within},
			write{http.MethodDelete, "/t/", ""}, refusal(`/t/a/ (cannot be checked: unknown keyword "newer": realm checks only type, enum, minimum, maximum, multipleOf, minLength, maxLength, properties, required, additionalProperties, and items, against the constraints in /)`)},

		{"a definition within the constraints", map[string]string{"/t/": both, "/t/a/": within},
			write{http.MethodPost, "/t/", constrained}, ""},
		{"no constraints", map[string]string{"/t/": sealed, "/t/a/": over},
			write{http.MethodPost, "/t/", plain}, ""},
		{"loosening the constraints too", map[string]string{"/t/": both, "/t/a/": over},
			write{http.MethodPost, "/t/", `{"rules":{"hold":{"type":"number","value":24,"constraints":{"maximum":100}}}}`}, ""},
		{"a recursive DELETE", map[string]string{"/": constrained, "/t/": sealed, "/t/a/": over},
			write{http.MethodDelete, "/t/?recursive=true", ""}, ""},
		{"keeping it sealed", map[string]string{"/t/": both, "/t/a/": over},
			write{http.MethodPost, "/t/", sealed}, ""},
		{"a chamber above seals it too", map[string]string{"/": both, "/t/": sealed, "/t/a/": over},
			write{http.MethodDelete, "/t/", ""}, ""},
		{"a seal between hides the definition", map[string]string{"/t/": both, "/t/a/": sealed, "/t/a/b/": over},
			write{http.MethodPost, "/t/", constrained}, ""},
		{"a definition already served", map[string]string{"/": constrained, "/t/": plain, "/t/a/": over},
			write{http.MethodDelete, "/t/", ""}, ""},
		{"replacing a broken chamber", map[string]string{"/": constrained, "/t/": broken, "/t/a/": over},
			write{http.MethodPost, "/t/", plain}, ""},
		{"deleting a broken chamber", map[string]string{"/": constrained, "/t/": broken, "/t/a/": over},
			write{http.MethodDelete, "/t/", ""}, ""},
		{"deleting below a broken chamber", map[string]string{"/": broken, "/t/": both, "/t/a/": over},
			write{http.MethodDelete, "/t/", ""}, ""},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			stg := newBigCache(t)
			storeChambers(t, stg, tt.stored)
			srv := newInheritableTestServerOn(t, stg)
			status, out := call(t, nil, tt.write.method, srv.URL+"/v1/chambers"+tt.write.path, tt.write.body, "")
			if tt.want == "" {
				if status >= 300 {
					t.Fatalf("= %d %q, want success", status, out.Errors)
				}
				return
			}
			if status != http.StatusBadRequest || !slices.Equal(out.Errors, []string{tt.want}) {
				t.Fatalf("= %d %q, want 400 %q", status, out.Errors, tt.want)
			}
			e, err := stg.Get(context.Background(), "/t/")
			if err != nil || string(e.Value) != tt.stored["/t/"] {
				t.Errorf("the refused write changed /t/: %v, %v", e, err)
			}
		})
	}
}

// TestLiftingASealAfterRemovingWhatItHides checks the way past a refusal: a
// hidden definition may be removed below the seal, and the seal then lifted.
func TestLiftingASealAfterRemovingWhatItHides(t *testing.T) {
	srv := newInheritableTestServer(t)
	base := srv.URL + "/v1/chambers"
	const open = `{"rules":{"hold":{"type":"number","value":24,"constraints":{"maximum":72}}}}`
	for _, s := range []struct {
		path, body string
		want       int
	}{
		{"/t/a/", `{"rules":{"hold":{"type":"number","value":90}}}`, http.StatusCreated},
		{"/t/", `{"rules":{"hold":{"type":"number","value":24,"sealed":true,"constraints":{"maximum":72}}}}`, http.StatusCreated},
		{"/t/", open, http.StatusBadRequest},
		{"/t/a/", `{"rules":{}}`, http.StatusCreated},
		{"/t/", open, http.StatusCreated},
	} {
		if status, out := call(t, nil, http.MethodPost, base+s.path, s.body, ""); status != s.want {
			t.Fatalf("POST %s %s = %d %v, want %d", s.path, s.body, status, out.Errors, s.want)
		}
	}
}

// changingStorage changes the chamber at key to value just before the
// second read of it: after a write is checked, and before it is applied.
type changingStorage struct {
	storage.Storage
	key, value string
	reads      int
}

func (s *changingStorage) Get(ctx context.Context, key string) (*storage.StorageEntry, error) {
	if key == s.key {
		if s.reads++; s.reads == 2 {
			if err := s.Put(ctx, storage.StorageEntry{Key: key, Value: []byte(s.value)}); err != nil {
				return nil, err
			}
		}
	}
	return s.Storage.Get(ctx, key)
}

// TestLiftingASealAddedMeanwhile checks that a write that lifts a seal it did
// not find when it was checked, because another write added it since, is
// refused as a conflict: what it would uncover has not been checked.
func TestLiftingASealAddedMeanwhile(t *testing.T) {
	const plain = `{"rules":{"hold":{"type":"number","value":24}}}`
	for _, tt := range []struct{ method, body string }{
		{http.MethodPost, plain},
		{http.MethodPatch, plain},
		{http.MethodDelete, ""},
	} {
		t.Run(tt.method, func(t *testing.T) {
			stg := &changingStorage{Storage: newBigCache(t), key: "/t/", value: `{"rules":{"hold":{"type":"number","value":24,"sealed":true}}}`}
			if err := stg.Put(context.Background(), storage.StorageEntry{Key: "/t/", Value: []byte(plain)}); err != nil {
				t.Fatal(err)
			}
			srv := newInheritableTestServerOn(t, stg)
			if status, out := call(t, nil, tt.method, srv.URL+"/v1/chambers/t/", tt.body, ""); status != http.StatusConflict {
				t.Fatalf("= %d %v, want 409", status, out.Errors)
			}
		})
	}
}

// TestLiftingASealChecksPreconditionsFirst checks that a write made against
// a chamber that has since changed is told so, rather than refused for a
// seal its author never saw.
func TestLiftingASealChecksPreconditionsFirst(t *testing.T) {
	const constrained = `{"rules":{"hold":{"type":"number","value":24,"constraints":{"maximum":72}}}}`
	for _, tt := range []struct{ method, body string }{
		{http.MethodPost, `{"rules":{"hold":{"type":"number","value":24}}}`},
		{http.MethodPost, constrained},
		{http.MethodPatch, `{"rules":{"hold":{"type":"number","value":24}}}`},
		{http.MethodDelete, ""},
	} {
		t.Run(tt.method+" "+tt.body, func(t *testing.T) {
			stg := newBigCache(t)
			storeChambers(t, stg, map[string]string{
				"/":     constrained,
				"/t/":   `{"rules":{"hold":{"type":"number","value":24,"sealed":true}}}`,
				"/t/a/": `{"rules":{"hold":{"type":"number","value":90}}}`,
			})
			srv := newInheritableTestServerOn(t, stg)
			if status, out := callWith(t, nil, tt.method, srv.URL+"/v1/chambers/t/", tt.body, "", http.Header{"If-Match": {`"stale"`}}); status != http.StatusPreconditionFailed {
				t.Fatalf("= %d %v, want 412", status, out.Errors)
			}
		})
	}
}

// TestLiftingASealBehindACache checks that a write is checked against the
// chamber as stored, not a cached copy: a seal the cache has missed is found
// and lifted, rather than taken for a conflict on every retry.
func TestLiftingASealBehindACache(t *testing.T) {
	ctx := context.Background()
	source := newBigCache(t)
	stg, err := storage.NewCacheableStorage(newBigCache(t), source)
	if err != nil {
		t.Fatal(err)
	}
	srv := newInheritableTestServerOn(t, stg)
	url := srv.URL + "/v1/chambers/t/"
	if status, out := call(t, nil, http.MethodPost, url, `{"rules":{"hold":{"type":"number","value":24}}}`, ""); status != http.StatusCreated {
		t.Fatalf("POST = %d %v", status, out.Errors)
	}
	if status, out := call(t, nil, http.MethodGet, url, "", ""); status != http.StatusOK {
		t.Fatalf("GET, filling the cache = %d %v", status, out.Errors)
	}
	if err := source.Put(ctx, storage.StorageEntry{Key: "/t/", Value: []byte(`{"rules":{"hold":{"type":"number","value":24,"sealed":true}}}`)}); err != nil {
		t.Fatal(err)
	}
	if status, out := call(t, nil, http.MethodDelete, url, "", ""); status != http.StatusNoContent {
		t.Fatalf("DELETE = %d %v, want 204", status, out.Errors)
	}
}

// storedChamber decodes the chamber stored at p as a write does: a missing
// chamber, or one that cannot be parsed, keeps no flags.
func storedChamber(p string, stored *storage.StorageEntry) *realm.Chamber {
	if stored == nil {
		return orEmpty(nil)
	}
	return orEmpty(storage.ParseLayer(p, stored).Chamber)
}

// TestWriteGuardRechecksChanges checks that a write whose constraint changes
// differ, within its transaction, from those checked against the chambers
// below (because the chamber changed in between) is refused as a conflict,
// so that the client retries and the new changes are checked.
func TestWriteGuardRechecksChanges(t *testing.T) {
	next := mustChamber(t, `{"rules":{"hold":{"type":"number","value":24,"constraints":{"maximum":72}},"plain":{"type":"boolean","value":true}}}`)
	stored := &storage.StorageEntry{Key: "/t/", Value: []byte(`{"rules":{"hold":{"type":"number","value":24,"constraints":{"maximum":72}}}}`)}
	empty := &storage.Ancestry{Seals: map[string]string{}, Constraints: map[string][]storage.Constrained{}}

	tests := []struct {
		name   string
		guard  *writeGuard
		stored *storage.StorageEntry
		want   error
	}{
		{"checked", &writeGuard{ancestry: empty, scanned: true, checkedBelow: []string{"hold"}}, nil, nil},
		{"unchanged since", &writeGuard{ancestry: empty, scanned: true}, stored, nil},
		{"changed since", &writeGuard{ancestry: empty, scanned: true}, nil, storage.ErrConflict},
		{"nothing checked below", &writeGuard{ancestry: empty}, nil, nil},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			if err := tt.guard.check(storedChamber("/t/", tt.stored), next); err != tt.want {
				t.Fatalf("check = %v, want %v", err, tt.want)
			}
		})
	}
}

// TestConstraintChecksOrder checks that a write is judged by the chambers
// above it before those below: a flag a parent seals is refused as sealed,
// whatever definitions below it would break. It also checks that constraints
// that differ only in member order are not a change, so they are not
// checked against the chambers below again.
func TestConstraintChecksOrder(t *testing.T) {
	stg, err := storage.NewBigCacheStorage(map[string]string{})
	if err != nil {
		t.Fatal(err)
	}
	srv := newInheritableTestServerOn(t, stg)
	base := srv.URL + "/v1/chambers"
	steps := []struct {
		name, method, path, body string
		want                     int
		wantErrors               []string
	}{
		{"the parent", http.MethodPost, "/", `{"rules":{"hold":{"type":"number","value":24}}}`, http.StatusCreated, nil},
		{"a grandchild", http.MethodPost, "/t/a/b/", `{"rules":{"hold":{"type":"number","value":70}}}`, http.StatusCreated, nil},
		{"the parent seals it", http.MethodPost, "/", `{"rules":{"hold":{"type":"number","value":24,"sealed":true}}}`, http.StatusCreated, nil},
		{"constraints below the seal", http.MethodPost, "/t/a/", `{"rules":{"hold":{"type":"number","value":10,"constraints":{"maximum":20}}}}`, http.StatusBadRequest,
			[]string{`flag "hold" is sealed by /: chambers below it cannot define it`}},
		{"the parent constrains it", http.MethodPost, "/", `{"rules":{"hold":{"type":"number","value":24,"constraints":{"minimum":1,"maximum":72}}}}`, http.StatusCreated, nil},
	}
	for _, s := range steps {
		status, out := call(t, nil, s.method, base+s.path, s.body, "")
		if status != s.want {
			t.Fatalf("%s: %s %s = %d %v, want %d", s.name, s.method, s.path, status, out.Errors, s.want)
		}
		if s.wantErrors != nil && !slices.Equal(out.Errors, s.wantErrors) {
			t.Errorf("%s: errors = %q, want %q", s.name, out.Errors, s.wantErrors)
		}
	}

	// a definition below that breaks them, stored around the server (as a
	// concurrent write might land), is checked only when they change
	if err := stg.Put(context.Background(), storage.StorageEntry{Key: "/u/", Value: []byte(`{"rules":{"hold":{"type":"number","value":7200}}}`)}); err != nil {
		t.Fatal(err)
	}
	for _, s := range []struct {
		body string
		want int
	}{
		{`{"rules":{"hold":{"type":"number","value":30,"constraints":{"maximum":72,"minimum":1}}}}`, http.StatusCreated},
		{`{"rules":{"hold":{"type":"number","value":30,"constraints":{"minimum":1,"maximum":70}}}}`, http.StatusBadRequest},
	} {
		if status, out := call(t, nil, http.MethodPost, base+"/", s.body, ""); status != s.want {
			t.Fatalf("POST / %s = %d %v, want %d", s.body, status, out.Errors, s.want)
		}
	}
}
