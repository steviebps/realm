package realm

import (
	"context"
	"encoding/json"
	"net/http"
	"net/url"
	"os"
	"slices"
	"testing"

	"github.com/steviebps/realm/client"
)

// streamCase is one case of sdk/conformance/stream.json.
type streamCase struct {
	Name      string            `json:"name"`
	Held      []json.RawMessage `json:"held"`
	Position  string            `json:"position"`
	Events    []streamCaseEvent `json:"events"`
	Streams   []streamCaseRun   `json:"streams"`
	Views     map[string]string `json:"views"`
	Revisions map[string]uint64 `json:"revisions"`
}

// streamCaseRun is one stream of a case.
type streamCaseRun struct {
	// Since is what the client must ask with; nil when it must not ask to
	// continue.
	Since  *string           `json:"since"`
	Events []streamCaseEvent `json:"events"`
	Closes bool              `json:"closes"`
}

// streamCaseEvent is an event a stream sends or, with Read, a poll that
// arrives while it is open.
type streamCaseEvent struct {
	Event    string            `json:"event"`
	ID       string            `json:"id"`
	Data     json.RawMessage   `json:"data"`
	Read     []json.RawMessage `json:"read"`
	Position string            `json:"position"`
}

// eventData returns the data an event of the case file sends: a string as
// written, anything else as JSON.
func eventData(raw json.RawMessage) []byte {
	var s string
	if json.Unmarshal(raw, &s) == nil {
		return []byte(s)
	}
	return raw
}

// watchRecorder answers every request with an empty event stream, and keeps
// the last one's query.
type watchRecorder struct{ query url.Values }

func (r *watchRecorder) RoundTrip(req *http.Request) (*http.Response, error) {
	r.query = req.URL.Query()
	return respond(req, http.StatusOK, map[string]string{"Content-Type": "text/event-stream"}, ""), nil
}

// TestStreamConformance applies the subtree stream cases the TypeScript SDK
// runs too (sdk/typescript/test/subtree.test.ts).
func TestStreamConformance(t *testing.T) {
	b, err := os.ReadFile("../sdk/conformance/stream.json")
	if err != nil {
		t.Fatal(err)
	}
	var file struct {
		Cases []streamCase `json:"cases"`
	}
	if err := json.Unmarshal(b, &file); err != nil {
		t.Fatal(err)
	}
	for _, tc := range file.Cases {
		t.Run(tc.Name, func(t *testing.T) { runStreamCase(t, tc) })
	}
}

func runStreamCase(t *testing.T, tc streamCase) {
	ctx := context.Background()
	watches := &watchRecorder{}
	c, err := client.NewHttpClient(&client.HttpClientConfig{Address: "http://realm.test", Transport: watches})
	if err != nil {
		t.Fatal(err)
	}
	rlm := templateRealm(t, "/r/{t}/", nil, WithHttpClient(c))
	snap := subtreeOf(rlm)

	// deliver applies a read of entries, carrying position
	deliver := func(entries []json.RawMessage, position string) {
		read := subtreeRead{position: position}
		for _, raw := range entries {
			var e subtreeEntry
			if err := json.Unmarshal(raw, &e); err != nil {
				t.Fatal(err)
			}
			v, err := e.decode()
			if err != nil {
				t.Fatal(err)
			}
			read.views = append(read.views, v)
		}
		snap.setIf(ctx, read, rlm.snapshotVersion())
	}
	deliver(tc.Held, tc.Position)

	streams := tc.Streams
	if streams == nil {
		streams = []streamCaseRun{{Events: tc.Events}}
	}
	for i, run := range streams {
		st := newSubtreeStream(snap)
		res, err := st.open(ctx)
		if err != nil {
			t.Fatal(err)
		}
		res.Body.Close()
		var since []string
		if run.Since != nil {
			since = []string{*run.Since}
		}
		if got := watches.query["since"]; !slices.Equal(got, since) {
			t.Errorf("stream %d asks since %q, want %q", i+1, got, since)
		}
		for j, ev := range run.Events {
			if ev.Read != nil {
				deliver(ev.Read, ev.Position)
				continue
			}
			_, err := st.event(ctx, ev.Event, ev.ID, eventData(ev.Data))
			if tc.Streams == nil {
				continue // only the views count
			}
			if closes := run.Closes && j == len(run.Events)-1; (err != nil) != closes {
				t.Errorf("stream %d, event %d: ends the stream with %v, want an end: %v", i+1, j+1, err, closes)
			}
		}
	}

	views := heldViews(rlm)
	got := make(map[string]string, len(views))
	for p, v := range views {
		if v == nil {
			continue // known of, but not held
		}
		msg, _ := v.rules["msg"].Value.(string)
		got[p] = msg
	}
	if len(got) != len(tc.Views) {
		t.Errorf("views = %v, want %v", got, tc.Views)
	}
	for p, want := range tc.Views {
		if got[p] != want {
			t.Errorf("view %s = %q, want %q (views %v)", p, got[p], want, got)
		}
	}
	for p, want := range tc.Revisions {
		if v := views[p]; v == nil || v.revision != want {
			t.Errorf("revision of %s = %v, want %d", p, v, want)
		}
	}
}
