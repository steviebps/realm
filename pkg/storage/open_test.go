package storage

import (
	"context"
	"strings"
	"testing"
)

// TestOpen checks that Open creates the named backend, wraps it for
// inheritance when asked, and creates the root chamber unless it exists.
func TestOpen(t *testing.T) {
	ctx := context.Background()
	if _, err := Open(ctx, "nope", nil, true); err == nil || !strings.Contains(err.Error(), `"nope" does not exist`) {
		t.Errorf("an unknown type = %v", err)
	}

	for _, inheritable := range []bool{false, true} {
		s, err := Open(ctx, "bigcache", map[string]string{}, inheritable)
		if err != nil {
			t.Fatal(err)
		}
		if s.Inheritable() != inheritable {
			t.Errorf("inheritable %v: Inheritable = %v", inheritable, s.Inheritable())
		}
		root, err := s.Store().Get(ctx, "/")
		if err != nil || string(root.Value) != `{"rules":{}}` {
			t.Errorf("inheritable %v: root = %v, %v; want an empty chamber", inheritable, root, err)
		}
		if err := s.Close(ctx); err != nil {
			t.Errorf("inheritable %v: Close = %v", inheritable, err)
		}
	}
}

// TestOpenKeepsAnExistingRoot checks that Open leaves a root chamber that
// exists as it is, as servers starting against shared storage do.
func TestOpenKeepsAnExistingRoot(t *testing.T) {
	ctx := context.Background()
	dir := t.TempDir()
	opts := map[string]string{"path": dir}
	first, err := Open(ctx, "file", opts, true)
	if err != nil {
		t.Fatal(err)
	}
	if err := first.Store().Put(ctx, StorageEntry{Key: "/", Value: []byte(`{"rules":{"a":{"type":"boolean","value":true}}}`)}); err != nil {
		t.Fatal(err)
	}
	_ = first.Close(ctx)

	second, err := Open(ctx, "file", opts, true)
	if err != nil {
		t.Fatal(err)
	}
	defer second.Close(ctx)
	root, err := second.Store().Get(ctx, "/")
	if err != nil || !strings.Contains(string(root.Value), `"a"`) {
		t.Errorf("root = %v, %v; want the existing chamber kept", root, err)
	}
}

// TestOpenRefusesUnknownOptions checks that a misspelled option stops the
// server, rather than leaving its default in place unnoticed, and that every
// option a backend has is taken.
func TestOpenRefusesUnknownOptions(t *testing.T) {
	const secret = "hunter2"
	dir := t.TempDir()
	tests := []struct {
		name    string
		typ     string
		options map[string]string
		// err is part of the error; "" when the storage opens
		err string
	}{
		{"every option", "bigcache", map[string]string{"shards": "16", "life_window": "1h", "clean_window": "1m"}, ""},
		{"misspelled", "postgres", map[string]string{"max_cons": secret}, `storage type "postgres" has no option "max_cons": its options are url, max_conns`},
		{"several, in order", "file", map[string]string{"path": dir, "b": "", "a": ""}, `no option "a", "b"`},
		{"cacheable, with its tiers' options", "cacheable", map[string]string{"cache": "bigcache", "source": "file", "path": dir, "life_window": "1h"}, ""},
		{"cacheable, with its default cache's options", "cacheable", map[string]string{"source": "file", "path": dir, "life_window": "1h"}, ""},
		{"cacheable, an option of neither tier", "cacheable", map[string]string{"source": "file", "path": dir, "bucket": "b"}, `no option "bucket"`},
		{"cacheable, without a source", "cacheable", map[string]string{"sorce": "file"}, "'source' option for cacheable must be set"},
		{"cacheable, over a type that does not exist", "cacheable", map[string]string{"source": "nope"}, `"nope" does not exist`},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			s, err := Open(t.Context(), tt.typ, tt.options, true)
			if err == nil {
				_ = s.Close(t.Context())
			}
			if tt.err == "" {
				if err != nil {
					t.Fatal(err)
				}
				return
			}
			if err == nil || !strings.Contains(err.Error(), tt.err) {
				t.Fatalf("Open = %v, want an error saying %q", err, tt.err)
			}
			if strings.Contains(err.Error(), secret) {
				t.Errorf("the error shows the option's value: %v", err)
			}
		})
	}
}

// TestOptionNames checks that Open knows the options of every storage type:
// it lets any option of one it does not know through.
func TestOptionNames(t *testing.T) {
	for typ := range StorageOptions {
		if _, ok := optionNames[typ]; !ok {
			t.Errorf("optionNames has no %q", typ)
		}
	}
}
