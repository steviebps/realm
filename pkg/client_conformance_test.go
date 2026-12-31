package realm

import (
	"bytes"
	"context"
	"encoding/json"
	"net/http"
	"os"
	"strings"
	"sync"
	"testing"
	"testing/synctest"
	"time"

	"github.com/rs/zerolog"
	"github.com/steviebps/realm/client"
)

// The cases of sdk/conformance/client.json, which describes them and which
// the TypeScript SDK runs too (test/client-conformance.test.ts). They run on
// testing/synctest's virtual clock, which starts at the cases' epoch, against
// a server in memory.

type clientCase struct {
	Name   string                       `json:"name"`
	Server map[string][]refreshResponse `json:"server"`
	Steps  []clientStep                 `json:"steps"`
}

type clientStep struct {
	New             string `json:"new"`
	Path            string `json:"path"`
	PathTemplate    string `json:"pathTemplate"`
	PollingInterval int64  `json:"pollingInterval"`
	Refused         bool   `json:"refused"`

	Start string `json:"start"`
	Fails bool   `json:"fails"`

	Stop string `json:"stop"`

	Pin        string            `json:"pin"`
	Attributes map[string]string `json:"attributes"`

	Read   string `json:"read"`
	Flag   string `json:"flag"`
	Pinned bool   `json:"pinned"`
	Serves string `json:"serves"`

	ValidUntil string    `json:"validUntil"`
	Is         time.Time `json:"is"`

	Reports string `json:"reports"`
	Count   int    `json:"count"`

	Advance  int64 `json:"advance"`
	Requests *int  `json:"requests"`
}

func TestClientConformance(t *testing.T) {
	b, err := os.ReadFile("../sdk/conformance/client.json")
	if err != nil {
		t.Fatal(err)
	}
	var file struct {
		Description string       `json:"description"`
		Cases       []clientCase `json:"cases"`
	}
	dec := json.NewDecoder(bytes.NewReader(b))
	// A step this runner does not know would otherwise pass unchecked.
	dec.DisallowUnknownFields()
	if err := dec.Decode(&file); err != nil {
		t.Fatal(err)
	}
	if len(file.Cases) == 0 {
		t.Fatal("no cases")
	}
	for _, tc := range file.Cases {
		t.Run(tc.Name, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) { runClientCase(t, tc) })
		})
	}
}

// caseClient is a client a case made, and where it logs.
type caseClient struct {
	*Realm
	log *syncBuffer
}

func runClientCase(t *testing.T, tc clientCase) {
	srv := &pathServer{t: t, responses: tc.Server}
	clients := map[string]caseClient{}
	get := func(name string) caseClient {
		c, ok := clients[name]
		if !ok {
			t.Fatalf("the case has no client %q", name)
		}
		return c
	}
	// One request's context, which every client a case pins is pinned to.
	pinned := context.Background()

	for i, s := range tc.Steps {
		switch {
		case s.New != "":
			log := &syncBuffer{}
			rlm, err := newCaseRealm(srv, s, log)
			if refused := err != nil; refused != s.Refused {
				t.Fatalf("step %d: NewRealm's error is %v, want one: %v", i+1, err, s.Refused)
			}
			if err == nil {
				defer rlm.Stop()
				clients[s.New] = caseClient{rlm, log}
			}
		case s.Start != "":
			if err := get(s.Start).Start(); (err != nil) != s.Fails {
				t.Errorf("step %d: Start's error is %v, want one: %v", i+1, err, s.Fails)
			}
		case s.Stop != "":
			get(s.Stop).Stop()
		case s.Pin != "":
			if s.Attributes == nil {
				pinned = get(s.Pin).NewContext(pinned)
			} else {
				pinned = get(s.Pin).NewContextWithEvaluation(pinned, EvaluationContext{Attributes: s.Attributes})
			}
		case s.Read != "":
			ctx := pinned
			if !s.Pinned {
				ctx = context.WithValue(context.Background(), EvaluationContextKey, EvaluationContext{Attributes: s.Attributes})
			}
			flag := s.Flag
			if flag == "" {
				flag = "msg"
			}
			if got, err := get(s.Read).String(ctx, flag, "default"); got != s.Serves {
				t.Errorf("step %d: %s is %q (%v), want %q", i+1, flag, got, err, s.Serves)
			}
		case s.ValidUntil != "":
			if got := get(s.ValidUntil).ValidUntil(pinned); !got.Equal(s.Is) {
				t.Errorf("step %d: ValidUntil is %v, want %v", i+1, got, s.Is)
			}
		case s.Reports != "":
			if got := get(s.Reports).log.reports(); got != s.Count {
				t.Errorf("step %d: %d failures reported, want %d:\n%s", i+1, got, s.Count, get(s.Reports).log)
			}
		case s.Advance > 0:
			time.Sleep(ms(s.Advance))
			synctest.Wait()
		case s.Requests != nil:
			if got := srv.made(); got != *s.Requests {
				t.Errorf("step %d: %d requests made, want %d", i+1, got, *s.Requests)
			}
		default:
			t.Fatalf("step %d does nothing", i+1)
		}
	}
}

func newCaseRealm(srv http.RoundTripper, s clientStep, log *syncBuffer) (*Realm, error) {
	c, err := client.NewHttpClient(&client.HttpClientConfig{Address: "http://realm.test", Transport: srv})
	if err != nil {
		return nil, err
	}
	options := []RealmOption{WithHttpClient(c), WithLogger(zerolog.New(log)), WithStreaming(s.PollingInterval == 0)}
	if s.PollingInterval != 0 {
		options = append(options, WithPollingInterval(ms(s.PollingInterval)))
	}
	if s.Path != "" {
		options = append(options, WithPath(s.Path))
	}
	if s.PathTemplate != "" {
		options = append(options, WithPathTemplate(s.PathTemplate))
	}
	return NewRealm(options...)
}

// reports counts the failures logged: the lines of a warning or an error.
func (b *syncBuffer) reports() int {
	log := b.String()
	return strings.Count(log, `"level":"warn"`) + strings.Count(log, `"level":"error"`)
}

// pathServer answers each path's requests with its responses, in order, and
// every request after them with the last.
type pathServer struct {
	t         *testing.T
	mu        sync.Mutex
	responses map[string][]refreshResponse
	requests  int
}

func (s *pathServer) made() int {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.requests
}

func (s *pathServer) RoundTrip(req *http.Request) (*http.Response, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.requests++
	path := strings.TrimPrefix(req.URL.Path, "/v1/chambers")
	queue := s.responses[path]
	if len(queue) == 0 {
		s.t.Errorf("an unexpected request of %s", req.URL)
		return respond(req, http.StatusTeapot, nil, ""), nil
	}
	if len(queue) > 1 {
		s.responses[path] = queue[1:]
	}
	return answer(req, queue[0]), nil
}
