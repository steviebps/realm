package http

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/steviebps/realm/auth"
	realm "github.com/steviebps/realm/pkg"
	"github.com/steviebps/realm/pkg/storage"
)

// newBrokenParentReader returns a chamberReader over inheritable storage in
// which /prod/ cannot be parsed and /prod/eu/ below it can.
func newBrokenParentReader(t *testing.T) *chamberReader {
	t.Helper()
	ctx := context.Background()
	raw := newBigCache(t)
	for k, v := range map[string]string{
		"/prod/":    `{"rules":{"x":{"type":"boolean","value":"no"}}}`,
		"/prod/eu/": `{"rules":{"y":{"type":"boolean","value":true}}}`,
	} {
		if err := raw.Put(ctx, storage.StorageEntry{Key: k, Value: []byte(v)}); err != nil {
			t.Fatal(err)
		}
	}
	inh := storage.NewChambers(raw, true)
	return newChamberReader(inh, newBroker(0), time.Second)
}

// TestReadFailuresTellOnlyThoseWhoMayRead checks that why a chamber cannot be
// parsed is told only to principals that may read it, on every read route
// the chamber reader serves.
func TestReadFailuresTellOnlyThoseWhoMayRead(t *testing.T) {
	ctx := context.Background()
	reader := newBrokenParentReader(t)
	scoped := &auth.Principal{Kind: auth.KindKey, ID: "k", Access: auth.AccessRead, Path: "/prod/eu/"}
	evaluateKey := &auth.Principal{Kind: auth.KindKey, ID: "e", Access: auth.AccessEvaluate, Path: "/"}
	principals := []struct {
		name string
		p    *auth.Principal
		told bool
	}{
		{"may read the broken parent", auth.Anonymous, true},
		{"may read only below it", scoped, false},
		{"an evaluate key", evaluateKey, false},
	}

	_, readErr := reader.Read(ctx, auth.Anonymous, readQuery{Path: "/prod/eu/"})
	_, evalErr := reader.Evaluate(ctx, "/prod/eu/", realm.EvaluationContext{}, false)
	_, watchErr := reader.Watched(ctx, "/prod/eu/")
	view, err := reader.views.view(ctx, "/prod/eu/")
	if err != nil {
		t.Fatal(err)
	}
	for name, err := range map[string]error{"read": readErr, "evaluation": evalErr, "watch": watchErr} {
		var ce *storage.ChamberError
		if !errors.As(err, &ce) || ce.Path != "/prod/" {
			t.Fatalf("%s: %v, want the broken parent's ChamberError", name, err)
		}
	}

	for _, pr := range principals {
		t.Run(pr.name, func(t *testing.T) {
			rec := httptest.NewRecorder()
			respondErr(auth.WithPrincipal(ctx, pr.p), rec, readErr)
			body := rec.Body.String()
			if rec.Code != http.StatusInternalServerError || strings.Contains(body, "/prod/") != pr.told {
				t.Errorf("response %d %s; want 500, told why: %v", rec.Code, body, pr.told)
			}

			ev, err := view.event(pr.p)
			if err != nil {
				t.Fatal(err)
			}
			data := string(ev.event)
			if strings.Contains(data, "could not parse parent chamber") != pr.told || !strings.Contains(data, "/prod/eu/") {
				t.Errorf("subtree event %s; want its path, told why: %v", data, pr.told)
			}
			if got := visibleError(pr.p, readErr); (got != hiddenChamberError) != pr.told {
				t.Errorf("visibleError = %q, told why: %v", got, pr.told)
			}

			// the lineage names the broken parent to whoever may read the
			// chamber, and says why only to those who may read the parent
			if !pr.p.CanRead("/prod/eu/") {
				return
			}
			res, err := reader.Read(ctx, pr.p, readQuery{Path: "/prod/eu/", Mode: readLayers})
			if err != nil {
				t.Fatal(err)
			}
			var lineage layersResponse
			if err := json.Unmarshal(res.Data, &lineage); err != nil {
				t.Fatal(err)
			}
			wantLayer, wantView := hiddenLayerError, hiddenChamberError
			if pr.told {
				wantLayer, wantView = readErr.Error(), readErr.Error()
			}
			if parent := lineage.Layers[1]; parent.Path != "/prod/" || parent.Status != layerInvalid || parent.Error != wantLayer {
				t.Errorf("parent layer = %+v; want /prod/, invalid, saying %q", parent, wantLayer)
			}
			if lineage.Error != wantView {
				t.Errorf("lineage error = %q, want %q", lineage.Error, wantView)
			}
		})
	}
}

// TestEvaluateMissingChamber checks that both kinds of evaluation report a
// missing chamber as not found, so streams wait for it.
func TestEvaluateMissingChamber(t *testing.T) {
	reader := newBrokenParentReader(t)
	for _, shared := range []bool{false, true} {
		var nf *storage.NotFoundError
		if _, err := reader.Evaluate(context.Background(), "/nope/", realm.EvaluationContext{}, shared); !errors.As(err, &nf) {
			t.Errorf("shared %v: %v, want a NotFoundError", shared, err)
		}
	}
}

// TestChamberReaderRead checks what Read returns for each read mode, and
// whom it refuses, without a server.
func TestChamberReaderRead(t *testing.T) {
	ctx := context.Background()
	raw := newBigCache(t)
	stored := map[string]string{
		"/":          `{"rules":{"root":{"type":"boolean","value":true}}}`,
		"/prod/":     `{"rules":{"p":{"type":"number","value":1}}}`,
		"/prod/eu/":  `{"rules":{"e":{"type":"string","value":"eu"}}}`,
		"/prod/us/":  `{"rules":{}}`,
		"/_realm/x/": `{}`,
	}
	for k, v := range stored {
		if err := raw.Put(ctx, storage.StorageEntry{Key: k, Value: []byte(v)}); err != nil {
			t.Fatal(err)
		}
	}
	reader := newChamberReader(storage.NewChambers(raw, true), newBroker(0), time.Second)
	euKey := &auth.Principal{Kind: auth.KindKey, ID: "k", Access: auth.AccessRead, Path: "/prod/eu/"}
	evaluateKey := &auth.Principal{Kind: auth.KindKey, ID: "e", Access: auth.AccessEvaluate, Path: "/"}

	tests := []struct {
		name string
		p    *auth.Principal
		q    readQuery
		// want is what Data holds, in part; status is errorStatus's for the
		// error, 0 when Read succeeds
		want   []string
		etag   bool
		status int
	}{
		{"inherited view", auth.Anonymous, readQuery{Path: "/prod/eu/"}, []string{`"root"`, `"p"`, `"e"`}, false, 0},
		{"inherited view, read beneath its parents", euKey, readQuery{Path: "/prod/eu/"}, []string{`"root"`, `"e"`}, false, 0},
		{"stored", auth.Anonymous, readQuery{Path: "/prod/eu/", Mode: readStored}, []string{stored["/prod/eu/"]}, true, 0},
		{"layers", auth.Anonymous, readQuery{Path: "/prod/eu/", Mode: readLayers}, []string{`"path":"/prod/eu/"`, `"path":"/prod/"`, `"sources":{`}, true, 0},
		{"list", auth.Anonymous, readQuery{Path: "/prod/", Mode: readList}, []string{`[".","eu/","us/"]`}, false, 0},
		{"list of the root hides realm's metadata", auth.Anonymous, readQuery{Path: "/", Mode: readList}, []string{`[".","prod/"]`}, false, 0},
		{"list of a chamber with nothing below", auth.Anonymous, readQuery{Path: "/prod/eu/", Mode: readList}, []string{`["."]`}, false, 0},

		{"missing chamber", auth.Anonymous, readQuery{Path: "/nope/"}, nil, false, http.StatusNotFound},
		{"missing chamber as stored", auth.Anonymous, readQuery{Path: "/nope/", Mode: readStored}, nil, false, http.StatusNotFound},
		{"a key beneath the path", euKey, readQuery{Path: "/prod/"}, nil, false, http.StatusForbidden},
		// the chamber is built from its parents, so its lineage is the key's
		// to read, though the parents themselves are not
		{"layers with parents the key may not read", euKey, readQuery{Path: "/prod/eu/", Mode: readLayers}, []string{`"path":"/prod/","status":"ok","rules":{"p":`, `"path":"/","status":"ok","rules":{"root":`}, true, 0},
		{"layers for an evaluate key", evaluateKey, readQuery{Path: "/prod/eu/", Mode: readLayers}, nil, false, http.StatusForbidden},
		{"an evaluate key", evaluateKey, readQuery{Path: "/prod/eu/"}, nil, false, http.StatusForbidden},
		{"subtrees are not Read's", auth.Anonymous, readQuery{Path: "/prod/", Mode: readSubtree}, nil, false, http.StatusInternalServerError},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			res, err := reader.Read(ctx, tt.p, tt.q)
			if tt.status != 0 {
				if status := errorStatus(err); err == nil || status != tt.status {
					t.Fatalf("Read = %s, %v; want a %d", res.Data, err, tt.status)
				}
				return
			}
			if err != nil {
				t.Fatal(err)
			}
			for _, w := range tt.want {
				if !strings.Contains(string(res.Data), w) {
					t.Errorf("data %s, want it to hold %s", res.Data, w)
				}
			}
			if (res.ETag != "") != tt.etag {
				t.Errorf("ETag %q, want one: %v", res.ETag, tt.etag)
			}
			if tt.etag && res.ETag != etagOf([]byte(stored[tt.q.Path])) {
				t.Errorf("ETag %q is not the stored chamber's", res.ETag)
			}
		})
	}
}
