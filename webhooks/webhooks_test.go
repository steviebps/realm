package webhooks

import (
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"reflect"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/steviebps/realm/auth/authtest"
	"github.com/steviebps/realm/pkg/storage"
	"github.com/steviebps/realm/sdk/schema"
)

// TestSign checks a signature against the example Standard Webhooks'
// libraries test themselves with, and that every key signs.
func TestSign(t *testing.T) {
	key, err := parseSecret("whsec_MfKQ9r8GKYqrTwjUPD8ILPZIo2LaLaSw")
	if err != nil {
		t.Fatal(err)
	}
	const want = "v1,g0hM9SsE+OTPJTGt/tmIKtSyZlE3uFJELVlNIOLJ1OE="
	at, body := time.Unix(1614265330, 0), []byte(`{"test": 2432232314}`)
	if got := sign([][]byte{key}, "msg_p5jXN8AQM9LWM0D4loKWxJek", at, body); got != want {
		t.Errorf("signature %s, want %s", got, want)
	}
	both := strings.Fields(sign([][]byte{[]byte("another"), key}, "msg_p5jXN8AQM9LWM0D4loKWxJek", at, body))
	if len(both) != 2 || both[0] == want || both[1] != want {
		t.Errorf("two keys sign as %v, want a signature by each", both)
	}
}

// TestHears checks which changes a webhook hears of, and the paths it is
// sent, as docs/design/webhooks.md gives them.
func TestHears(t *testing.T) {
	for _, tt := range []struct {
		name      string
		paths     []string
		inherit   bool
		change    string
		recursive bool
		want      []string
	}{
		{"at its path", []string{"/prod/tenants/a/"}, true, "/prod/tenants/a/", false, []string{"/prod/tenants/a/"}},
		{"below its path", []string{"/prod/tenants/a/"}, true, "/prod/tenants/a/loc-7/", false, []string{"/prod/tenants/a/loc-7/"}},
		{"above its path", []string{"/prod/tenants/a/"}, true, "/prod/", false, []string{"/prod/tenants/a/"}},
		{"the root", []string{"/prod/tenants/a/"}, true, "/", false, []string{"/prod/tenants/a/"}},
		{"beside its path", []string{"/prod/tenants/a/"}, true, "/prod/tenants/b/", false, nil},
		{"a name that begins as its own", []string{"/prod/tenants/a/"}, true, "/prod/tenants/ab/", false, nil},
		{"above several of its paths", []string{"/prod/b/", "/staging/", "/prod/a/"}, true, "/prod/", false, []string{"/prod/a/", "/prod/b/"}},
		{"above, without inheritance", []string{"/prod/tenants/a/"}, false, "/prod/", false, nil},
		{"below, without inheritance", []string{"/prod/tenants/a/"}, false, "/prod/tenants/a/loc-7/", false, []string{"/prod/tenants/a/loc-7/"}},
		{"a recursive delete above, without inheritance", []string{"/prod/tenants/a/"}, false, "/prod/", true, []string{"/prod/tenants/a/"}},
		{"every chamber", []string{"/"}, true, "/prod/", false, []string{"/prod/"}},
	} {
		t.Run(tt.name, func(t *testing.T) {
			s := newServer(t, newMemory(), nil, tt.paths...)
			s.hooks.chambers = storage.NewChambers(s.store, tt.inherit)
			notes := s.hooks.Notes(tt.change, tt.recursive)
			if len(tt.want) == 0 {
				if len(notes.Keys()) != 0 {
					t.Errorf("the change leaves %v, want no note", notes.Keys())
				}
				return
			}
			// however many of its paths the change reaches
			if len(notes.Keys()) != 1 {
				t.Fatalf("the change leaves %v, want one note", notes.Keys())
			}
			name, path, ok := parseNoteKey(notes.Keys()[0])
			if !ok || name != "site" || path != tt.change || !storage.IsReservedPath(notes.Keys()[0]) {
				t.Errorf("the note's key is %s", notes.Keys()[0])
			}
			if b := newBatch([]*pending{{path: path}}, maxPaths, s.hooks.hooks[0].sent); !slices.Equal(b.paths, tt.want) {
				t.Errorf("sent %v, want %v", b.paths, tt.want)
			}
		})
	}
}

// TestBatch checks which notes a call carries, and that its paths are sorted,
// with none below another.
func TestBatch(t *testing.T) {
	h := &hook{paths: []string{"/prod/a/", "/prod/b/", "/staging/"}}
	for _, tt := range []struct {
		name  string
		notes []string
		max   int
		// carried is how many of the notes the call carries, from the first
		carried int
		want    []string
	}{
		{"one above some of the paths, and what is below it", []string{"/prod/", "/prod/a/", "/prod/a/x/", "/prod/b/y/", "/staging/z/"}, 3, 5, []string{"/prod/a/", "/prod/b/", "/staging/z/"}},
		{"no more than fit", []string{"/prod/a/x/", "/prod/a/y/", "/prod/a/y/z/", "/prod/b/"}, 2, 3, []string{"/prod/a/x/", "/prod/a/y/"}},
		{"none of one that does not fit whole", []string{"/prod/", "/staging/"}, 2, 1, []string{"/prod/a/", "/prod/b/"}},
		{"one above all of the paths", []string{"/", "/prod/", "/staging/z/"}, 3, 3, []string{"/prod/a/", "/prod/b/", "/staging/"}},
		{"names that begin alike", []string{"/staging/a/", "/staging/a/x/", "/staging/ab/"}, 3, 3, []string{"/staging/a/", "/staging/ab/"}},
	} {
		t.Run(tt.name, func(t *testing.T) {
			var notes []*pending
			for _, p := range tt.notes {
				notes = append(notes, &pending{path: p})
			}
			b := newBatch(notes, tt.max, h.sent)
			if len(b.notes) != tt.carried || !slices.Equal(b.paths, tt.want) {
				t.Errorf("carries %d notes, and sends %v; want %d and %v", len(b.notes), b.paths, tt.carried, tt.want)
			}
		})
	}
}

// TestNoWebhooks checks that a server without webhooks does nothing for
// them.
func TestNoWebhooks(t *testing.T) {
	store := newMemory()
	w, err := New(storage.NewChambers(store, true), nil)
	if w != nil || err != nil {
		t.Fatalf("New = %v, %v, want nil, nil", w, err)
	}
	w.Wake("/", noteKey("site", "/prod/"))
	w.Run(t.Context())
	notes := w.Notes("/prod/", true)
	if ops, err := notes.Ops(nil, time.Now()); len(notes.Keys()) != 0 || len(ops) != 0 || err != nil {
		t.Errorf("a change leaves notes %v, %v, %v", notes.Keys(), ops, err)
	}
	if store.rev != 0 {
		t.Error("the storage was written")
	}
}

// TestNotesMustBeRead checks that a change cannot leave a note it did not
// read, which would lose the note on storage without transactions.
func TestNotesMustBeRead(t *testing.T) {
	notes := newServer(t, newMemory(), nil, "/prod/").hooks.Notes("/prod/a/", false)
	if ops, err := notes.Ops(map[string]*storage.StorageEntry{"/prod/a/": nil}, time.Now()); err == nil {
		t.Errorf("Ops = %v, want an error", ops)
	}
}

// TestChangesAreBounded checks that a server that is not the sender remembers
// only so many changes, and that the sender then reads everything.
func TestChangesAreBounded(t *testing.T) {
	c := newChanges(100)
	c.wake("/a/")
	c.wake("/a/")
	if paths, all := c.take(); all || !slices.Equal(paths, []string{"/a/"}) {
		t.Errorf("took %v, all %v", paths, all)
	}
	for i := range 10 * c.max {
		c.wake("/" + strings.Repeat("a", i+1) + "/")
	}
	if len(c.dirty) > c.max {
		t.Errorf("%d paths are remembered", len(c.dirty))
	}
	if _, all := c.take(); !all {
		t.Error("the sender would not read everything")
	}
	if paths, all := c.take(); all || len(paths) != 0 {
		t.Errorf("took %v, all %v after taking everything", paths, all)
	}
}

// TestChangesDrain checks that what a drain fails to read is read by the
// next one, and nothing else is.
func TestChangesDrain(t *testing.T) {
	failure := errors.New("no storage")
	for _, tt := range []struct {
		name string
		wake func(c *changes)
		want []string
	}{
		{"nothing changed", func(*changes) {}, nil},
		{"paths", func(c *changes) { c.wake("/a/", "/b/", "/c/") }, []string{"/a/", "/b/", "/c/"}},
		{"everything", func(c *changes) { c.wake("/a/"); c.wakeAll() }, []string{"all"}},
	} {
		t.Run(tt.name, func(t *testing.T) {
			c := newChanges(100)
			tt.wake(c)
			var read []string
			drains := 0
			for failing := true; failing; drains++ {
				// each drain reads one thing, then fails
				reads := 0
				one := func(what string) error {
					if reads++; reads > 1 {
						return failure
					}
					read = append(read, what)
					return nil
				}
				failing = c.drain(one, func() error { return one("all") }) != nil
			}
			slices.Sort(read)
			if !slices.Equal(read, tt.want) || drains != max(1, len(tt.want)) {
				t.Errorf("read %v in %d drains, want %v, one each", read, drains, tt.want)
			}
		})
	}

	c := newChanges(100)
	c.wakeAll()
	_ = c.drain(nil, func() error { return failure }) // the failure is the point
	if _, all := c.take(); !all {
		t.Error("everything was not read, and would not be again")
	}
}

// manyPaths returns n paths below /prod/.
func manyPaths(n int) []string {
	paths := make([]string, n)
	for i := range paths {
		paths[i] = fmt.Sprintf("/prod/%04d/", i)
	}
	return paths
}

func TestConfig(t *testing.T) {
	secret := NewSecret()
	ref, other := authtest.Ref(t, secret), authtest.Ref(t, NewSecret())
	short := authtest.Ref(t, secretPrefix+base64.StdEncoding.EncodeToString([]byte("too short")))
	bare := authtest.Ref(t, strings.TrimPrefix(secret, secretPrefix))
	garbled := authtest.Ref(t, secret+"!hunter2")
	t.Setenv("SITE_URL", "https://www.example.com/hook?token=hunter2")
	t.Setenv("BAD_URL", "ftp://www.example.com/hunter2")
	site := func(change func(*Config)) []Config {
		c := Config{Name: "site", URL: "https://www.example.com/api/realm", Paths: []string{"/prod/"}, Secret: ref}
		change(&c)
		return []Config{c}
	}
	for _, tt := range []struct {
		name    string
		configs []Config
		// err is part of the error, "" for none
		err string
	}{
		{"a webhook", site(func(*Config) {}), ""},
		{"a URL by reference", site(func(c *Config) { c.URL = "${SITE_URL}" }), ""},
		{"http, at a private address", site(func(c *Config) { c.URL = "http://10.0.0.7:3000/" }), ""},
		{"paths not in canonical form", site(func(c *Config) { c.Paths = []string{"prod/a", "/prod//b/"} }), ""},
		{"a fallback secret", site(func(c *Config) { c.FallbackSecrets = []string{other} }), ""},
		{"no name", site(func(c *Config) { c.Name = "" }), "webhooks[0]: needs a name"},
		{"a name with a slash", site(func(c *Config) { c.Name = "a/b" }), "lowercase"},
		{"a name in upper case", site(func(c *Config) { c.Name = "Site" }), "lowercase"},
		{"a name too long for a file's", site(func(c *Config) { c.Name = strings.Repeat("a", maxName+1) }), "longer than"},
		{"a name used twice", append(site(func(*Config) {}), site(func(c *Config) { c.Secret = other })...), "two webhooks"},
		{"no URL", site(func(c *Config) { c.URL = "" }), "url must be"},
		{"a URL that is not http", site(func(c *Config) { c.URL = "${BAD_URL}" }), "url must be"},
		{"a URL that does not parse", site(func(c *Config) { c.URL = "https://hunter2 example.com/" }), "url must be"},
		{"a URL whose variable is unset", site(func(c *Config) { c.URL = "${NO_SUCH_URL}" }), "NO_SUCH_URL"},
		{"no paths", site(func(c *Config) { c.Paths = nil }), "at least one"},
		{"as many paths as a call holds", site(func(c *Config) { c.Paths = manyPaths(maxPaths) }), ""},
		{"more paths than a call holds", site(func(c *Config) { c.Paths = manyPaths(maxPaths + 1) }), "at most 500"},
		{"a path below another", site(func(c *Config) { c.Paths = []string{"/prod/a/", "/prod/"} }), "overlap"},
		{"a path twice", site(func(c *Config) { c.Paths = []string{"/prod", "/prod/"} }), "overlap"},
		{"a parent reference", site(func(c *Config) { c.Paths = []string{"/prod/../"} }), "parents"},
		{"realm's own data", site(func(c *Config) { c.Paths = []string{"/_realm/access/"} }), "reserved"},
		{"no secret", site(func(c *Config) { c.Secret = "" }), "secret must be a reference"},
		{"a secret written into it", site(func(c *Config) { c.Secret = secret }), "secret must be a reference"},
		{"a secret without its prefix", site(func(c *Config) { c.Secret = bare }), "must begin with whsec_"},
		{"a secret that is too short", site(func(c *Config) { c.Secret = short }), "24 to 64 bytes"},
		{"a secret that is not base64", site(func(c *Config) { c.Secret = garbled }), "base64"},
		{"a bad fallback secret", site(func(c *Config) { c.FallbackSecrets = []string{other, short} }), "fallbackSecrets[1]"},
		{"a secret two webhooks share", append(site(func(*Config) {}), site(func(c *Config) {
			c.Name, c.Secret, c.FallbackSecrets = "other", other, []string{ref}
		})...), `webhook "site" uses the same secret`},
	} {
		t.Run(tt.name, func(t *testing.T) {
			w, err := New(storage.NewChambers(newMemory(), true), tt.configs)
			if tt.err == "" {
				if err != nil {
					t.Fatal(err)
				}
				for _, p := range w.hooks[0].paths {
					if !strings.HasPrefix(p, "/prod/") || !strings.HasSuffix(p, "/") {
						t.Errorf("path %q is not canonical", p)
					}
				}
				return
			}
			if err == nil || !strings.Contains(err.Error(), tt.err) {
				t.Fatalf("New: %v, want an error with %q", err, tt.err)
			}
			if strings.Contains(err.Error(), "hunter2") || strings.Contains(err.Error(), strings.TrimPrefix(secret, secretPrefix)) {
				t.Errorf("the error holds a secret: %v", err)
			}
		})
	}
}

// TestMessageSchema holds Message to the wire schema's WebhookMessage, as
// package realm's tests hold the other wire types.
func TestMessageSchema(t *testing.T) {
	type object struct {
		Properties           map[string]json.RawMessage `json:"properties"`
		Required             []string                   `json:"required"`
		AdditionalProperties *bool                      `json:"additionalProperties"`
	}
	var doc struct {
		Defs map[string]json.RawMessage `json:"$defs"`
	}
	check := func(raw json.RawMessage, typ reflect.Type) object {
		var o object
		if err := json.Unmarshal(raw, &o); err != nil {
			t.Fatal(err)
		}
		var fields []string
		for f := range typ.Fields() {
			fields = append(fields, f.Tag.Get("json"))
		}
		slices.Sort(fields)
		slices.Sort(o.Required)
		if props := slices.Sorted(maps.Keys(o.Properties)); !slices.Equal(props, fields) || !slices.Equal(o.Required, fields) {
			t.Errorf("the schema has %v, of which %v are required; %v always writes %v", props, o.Required, typ, fields)
		}
		if o.AdditionalProperties == nil || *o.AdditionalProperties {
			t.Errorf("the schema of %v allows other properties", typ)
		}
		return o
	}
	if err := json.Unmarshal(schema.Wire, &doc); err != nil {
		t.Fatal(err)
	}
	message := check(doc.Defs["WebhookMessage"], reflect.TypeFor[Message]())
	data := check(message.Properties["data"], reflect.TypeFor[MessageData]())
	var kind struct {
		Const string `json:"const"`
	}
	if err := json.Unmarshal(message.Properties["type"], &kind); err != nil || kind.Const != ChambersChanged {
		t.Errorf("the schema's type is %q (%v), want %q", kind.Const, err, ChambersChanged)
	}
	var paths struct {
		MaxItems int `json:"maxItems"`
	}
	if err := json.Unmarshal(data.Properties["paths"], &paths); err != nil || paths.MaxItems != maxPaths {
		t.Errorf("the schema allows %d paths (%v), and a call holds %d", paths.MaxItems, err, maxPaths)
	}
}
