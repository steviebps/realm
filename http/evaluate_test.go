package http

import (
	"bufio"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/steviebps/realm/api"
	"github.com/steviebps/realm/pkg/storage"
)

const evaluateParent = `{"rules":{"theme":{"type":"string","value":"light"}}}`

// evaluateChild serves "beta" to tenant acme and to half of everyone else.
const evaluateChild = `{"rules":{"beta":{"type":"boolean","value":false,"targeting":[
	{"clauses":[{"attribute":"tenantId","op":"in","values":["acme"]}],"value":true},
	{"value":true,"rollout":{"percentage":50}}]}}}`

func TestEvaluate(t *testing.T) {
	srv := newInheritableTestServer(t)
	putChamber(t, srv.URL, "app/", evaluateParent)
	putChamber(t, srv.URL, "app/web/", evaluateChild)
	url := srv.URL + "/v1/evaluate/app/web/"

	tests := []struct {
		name, method, url, body string
		status                  int
		want                    string
	}{
		{"targeted", http.MethodPost, url, `{"key":"u1","attributes":{"tenantId":"acme"}}`, http.StatusOK,
			`{"flags":{"beta":{"type":"boolean","value":true},"theme":{"type":"string","value":"light"}}}`},
		{"no context gets defaults", http.MethodPost, url, "", http.StatusOK,
			`{"flags":{"beta":{"type":"boolean","value":false},"theme":{"type":"string","value":"light"}}}`},
		{"missing chamber", http.MethodPost, srv.URL + "/v1/evaluate/nope/", `{}`, http.StatusNotFound, ""},
		{"reserved path", http.MethodPost, srv.URL + "/v1/evaluate/_realm/keys/", `{}`, http.StatusBadRequest, ""},
		{"invalid context", http.MethodPost, url, `{"attributes":{"tenantId":1}}`, http.StatusBadRequest, ""},
		{"GET is not allowed", http.MethodGet, url, "", http.StatusMethodNotAllowed, ""},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			status, out := call(t, nil, tt.method, tt.url, tt.body, "")
			if status != tt.status {
				t.Fatalf("status = %d, want %d (%v)", status, tt.status, out.Errors)
			}
			if tt.want != "" && string(out.Data) != tt.want {
				t.Errorf("data = %s, want %s", out.Data, tt.want)
			}
		})
	}
}

// TestEvaluatePausedTargeting verifies that turning a flag's targeting off
// serves its default to every context and keeps its rules as written, that
// turning it on again applies them, and that the server refuses a flag with
// rules in both lists.
func TestEvaluatePausedTargeting(t *testing.T) {
	srv := newInheritableTestServer(t)
	const rules = `[{"id":"pilots","clauses":[{"attribute":"tenantId","op":"in","values":["acme"]}],"value":true}]`
	chambers := srv.URL + "/v1/chambers/app/"
	evaluate := srv.URL + "/v1/evaluate/app/"
	acme := `{"key":"u1","attributes":{"tenantId":"acme"}}`

	steps := []struct {
		name   string
		write  string
		status int
		want   string // the chamber as stored, when written
		beta   bool   // what acme is served after the step
	}{
		{"targeting on", `{"rules":{"beta":{"type":"boolean","value":false,"targeting":` + rules + `}}}`, http.StatusCreated,
			`{"rules":{"beta":{"type":"boolean","value":false,"targeting":` + rules + `}}}`, true},
		{"targeting off", `{"rules":{"beta":{"type":"boolean","value":false,"pausedTargeting":` + rules + `}}}`, http.StatusCreated,
			`{"rules":{"beta":{"type":"boolean","value":false,"pausedTargeting":` + rules + `}}}`, false},
		{"rules in both are refused", `{"rules":{"beta":{"type":"boolean","value":false,"targeting":` + rules + `,"pausedTargeting":` + rules + `}}}`, http.StatusBadRequest,
			"", false},
		{"targeting on again", `{"rules":{"beta":{"type":"boolean","value":false,"targeting":` + rules + `}}}`, http.StatusCreated,
			`{"rules":{"beta":{"type":"boolean","value":false,"targeting":` + rules + `}}}`, true},
	}
	for _, step := range steps {
		t.Run(step.name, func(t *testing.T) {
			status, out := call(t, nil, http.MethodPost, chambers, step.write, "")
			if status != step.status {
				t.Fatalf("write status = %d, want %d (%v)", status, step.status, out.Errors)
			}
			if step.want != "" {
				if _, got := call(t, nil, http.MethodGet, chambers, "", ""); string(got.Data) != step.want {
					t.Errorf("stored %s, want %s", got.Data, step.want)
				}
			}
			status, out = call(t, nil, http.MethodPost, evaluate, acme, "")
			if status != http.StatusOK {
				t.Fatalf("evaluate status = %d (%v)", status, out.Errors)
			}
			if want := fmt.Sprintf(`{"flags":{"beta":{"type":"boolean","value":%t}}}`, step.beta); string(out.Data) != want {
				t.Errorf("evaluated %s, want %s", out.Data, want)
			}
		})
	}
}

func TestEvaluateRolloutIsSticky(t *testing.T) {
	srv := newInheritableTestServer(t)
	putChamber(t, srv.URL, "app/", evaluateChild)
	on := 0
	for i := range 200 {
		body := fmt.Sprintf(`{"key":"user-%d"}`, i)
		_, first := call(t, nil, http.MethodPost, srv.URL+"/v1/evaluate/app/", body, "")
		_, again := call(t, nil, http.MethodPost, srv.URL+"/v1/evaluate/app/", body, "")
		if string(first.Data) != string(again.Data) {
			t.Fatalf("%s evaluated to %s, then %s", body, first.Data, again.Data)
		}
		if strings.Contains(string(first.Data), `"value":true`) {
			on++
		}
	}
	if on < 60 || on > 140 {
		t.Errorf("%d of 200 contexts in a 50%% rollout", on)
	}
}

func TestEvaluateStreamSendsOnlyChanges(t *testing.T) {
	srv := newInheritableTestServer(t)
	putChamber(t, srv.URL, "app/", evaluateParent)

	req, _ := http.NewRequest(http.MethodPost, srv.URL+"/v1/evaluate/app/?watch=true", strings.NewReader(`{"attributes":{"tenantId":"acme"}}`))
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	if ct := resp.Header.Get("Content-Type"); !strings.HasPrefix(ct, "text/event-stream") {
		t.Fatalf("Content-Type = %q", ct)
	}
	events := dataEvents(bufio.NewScanner(resp.Body))
	if first := waitData(t, events, 2*time.Second); !strings.Contains(first, `"light"`) {
		t.Fatalf("initial event = %s", first)
	}

	// A change that leaves this context's values alone sends nothing, so the
	// next event is the change that does affect it.
	putChamber(t, srv.URL, "app/", `{"rules":{"theme":{"type":"string","value":"light","targeting":[
		{"clauses":[{"attribute":"tenantId","op":"in","values":["other"]}],"value":"dark"}]}}}`)
	putChamber(t, srv.URL, "app/", `{"rules":{"theme":{"type":"string","value":"light","targeting":[
		{"clauses":[{"attribute":"tenantId","op":"in","values":["acme"]}],"value":"dark"}]}}}`)
	if next := waitData(t, events, 2*time.Second); !strings.Contains(next, `"dark"`) {
		t.Fatalf("next event = %s, want the change for acme", next)
	}
}

// TestEvaluateStreamSendsWhatAnEvaluationReturns checks that an event of an
// evaluation stream, which the server puts together from flags it encoded
// before, holds the JSON that a single evaluation for the same context does.
func TestEvaluateStreamSendsWhatAnEvaluationReturns(t *testing.T) {
	for name, chamber := range map[string]string{
		"no flags": `{"rules":{}}`,
		"one flag": `{"rules":{"a":{"type":"boolean","value":true}}}`,
		"keys and values that JSON escapes": `{"rules":{
			"\"quoted\" \\ <b>&</b> \u2028 é": {"type":"string","value":"\"<&>\" \\ \n \u2028 é"},
			"large": {"type":"number","value":1e21},
			"small": {"type":"number","value":0.1},
			"custom": {"type":"custom","value":{
				"z": [1, 2.50, null, "<"],
				"a": {"nested": "line\nbreak"}
			}},
			"targeted": {"type":"string","value":"no","targeting":[{"clauses":[{"attribute":"tenantId","op":"in","values":["acme"]}],"value":"yes"}]}
		}}`,
	} {
		t.Run(name, func(t *testing.T) {
			srv := newInheritableTestServer(t)
			putChamber(t, srv.URL, "app/", chamber)
			const acme = `{"key":"u1","attributes":{"tenantId":"acme"}}`
			status, single := call(t, nil, http.MethodPost, srv.URL+"/v1/evaluate/app/", acme, "")
			if status != http.StatusOK {
				t.Fatalf("status = %d (%v)", status, single.Errors)
			}

			stream, err := http.Post(srv.URL+"/v1/evaluate/app/?watch=true", "application/json", strings.NewReader(acme))
			if err != nil {
				t.Fatal(err)
			}
			defer stream.Body.Close()
			if got := waitData(t, dataEvents(bufio.NewScanner(stream.Body)), 2*time.Second); got != string(single.Data) {
				t.Errorf("the stream sent\n%s\nwant what an evaluation returns\n%s", got, single.Data)
			}
		})
	}
}

func TestEvaluateCORS(t *testing.T) {
	srv := newAuthTestServer(t)

	preflight := func(path string) *http.Response {
		t.Helper()
		req, _ := http.NewRequest(http.MethodOptions, srv.URL+path, nil)
		req.Header.Set("Origin", "https://app.example.com")
		req.Header.Set("Access-Control-Request-Method", "POST")
		req.Header.Set("Access-Control-Request-Headers", "authorization, content-type")
		res, err := http.DefaultClient.Do(req)
		if err != nil {
			t.Fatal(err)
		}
		res.Body.Close()
		return res
	}

	res := preflight("/v1/evaluate/prod/")
	if res.StatusCode != http.StatusNoContent || res.Header.Get("Access-Control-Allow-Origin") != "*" ||
		!strings.Contains(res.Header.Get("Access-Control-Allow-Headers"), "Authorization") {
		t.Errorf("evaluate preflight = %d %v", res.StatusCode, res.Header)
	}
	if res.Header.Get("Access-Control-Allow-Credentials") != "" {
		t.Error("evaluate preflight allows credentials")
	}
	if res := preflight("/v1/chambers/prod/"); res.Header.Get("Access-Control-Allow-Origin") != "" {
		t.Errorf("chambers preflight allows cross-origin requests: %v", res.Header)
	}
}

// TestEvaluateStreamRefusalIsReadableCrossOrigin verifies that a page on
// another origin whose evaluation stream is refused for want of room can read
// how long to wait: Retry-After is not a CORS-safelisted response header, so
// it must be exposed.
func TestEvaluateStreamRefusalIsReadableCrossOrigin(t *testing.T) {
	inh := storage.NewChambers(newBigCache(t), true)
	h, err := NewHandler(context.Background(), HandlerConfig{Chambers: inh, MaxStreams: 1})
	if err != nil {
		t.Fatal(err)
	}
	srv := httptest.NewServer(h)
	t.Cleanup(srv.Close)
	putChamber(t, srv.URL, "app/", evaluateParent)

	open := func() *http.Response {
		t.Helper()
		req, _ := http.NewRequest(http.MethodPost, srv.URL+"/v1/evaluate/app/?watch=true", strings.NewReader(`{"key":"u1"}`))
		req.Header.Set("Origin", "https://app.example.com")
		res, err := http.DefaultClient.Do(req)
		if err != nil {
			t.Fatal(err)
		}
		return res
	}
	first := open()
	defer first.Body.Close()
	if first.StatusCode != http.StatusOK {
		t.Fatalf("first stream = %d", first.StatusCode)
	}
	second := open()
	second.Body.Close()
	if second.StatusCode != http.StatusServiceUnavailable || second.Header.Get("Retry-After") == "" {
		t.Fatalf("stream beyond the cap = %d %v, want 503 with Retry-After", second.StatusCode, second.Header)
	}
	exposed := map[string]bool{}
	for _, name := range strings.Split(second.Header.Get("Access-Control-Expose-Headers"), ",") {
		exposed[http.CanonicalHeaderKey(strings.TrimSpace(name))] = true
	}
	for _, name := range []string{"Retry-After", api.RevisionHeader} {
		if !exposed[http.CanonicalHeaderKey(name)] {
			t.Errorf("Access-Control-Expose-Headers = %q, want it to include %s", second.Header.Get("Access-Control-Expose-Headers"), name)
		}
	}
}

func TestEvaluateKeys(t *testing.T) {
	srv := newAuthTestServer(t)
	admin := srv.signIn(t, "admin@example.com")
	if status, _ := call(t, admin, http.MethodPost, srv.URL+"/v1/chambers/prod/web/", evaluateChild, ""); status != http.StatusCreated {
		t.Fatalf("seed chamber = %d", status)
	}
	status, out := call(t, admin, http.MethodPost, srv.URL+"/v1/keys", `{"name":"web","access":"evaluate","path":"/prod/"}`, "")
	var created createdKey
	if status != http.StatusCreated || json.Unmarshal(out.Data, &created) != nil {
		t.Fatalf("create evaluate key = %d %s", status, out.Data)
	}
	token := created.Token

	tests := []struct {
		name, method, path string
		want               int
	}{
		{"evaluates in scope", http.MethodPost, "/v1/evaluate/prod/web/", http.StatusOK},
		{"cannot evaluate outside scope", http.MethodPost, "/v1/evaluate/staging/", http.StatusForbidden},
		{"cannot read chambers", http.MethodGet, "/v1/chambers/prod/web/", http.StatusForbidden},
		{"cannot watch chambers", http.MethodGet, "/v1/chambers/prod/web/?watch=true", http.StatusForbidden},
		{"cannot read history", http.MethodGet, "/v1/history/prod/web/", http.StatusForbidden},
		{"cannot read the catalog", http.MethodGet, "/v1/catalog", http.StatusForbidden},
		{"cannot write", http.MethodPost, "/v1/chambers/prod/web/", http.StatusForbidden},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			body := `{"key":"u1"}`
			if tt.method == http.MethodPost && strings.HasPrefix(tt.path, "/v1/chambers/") {
				body = chamberBody
			}
			if status, _ := call(t, nil, tt.method, srv.URL+tt.path, body, token); status != tt.want {
				t.Errorf("status = %d, want %d", status, tt.want)
			}
		})
	}
	if status, _ := call(t, nil, http.MethodPost, srv.URL+"/v1/evaluate/prod/web/", `{}`, ""); status != http.StatusUnauthorized {
		t.Errorf("evaluate without credentials = %d, want 401", status)
	}
	viewer := srv.signIn(t, "viewer@example.com")
	if status, _ := call(t, viewer, http.MethodPost, srv.URL+"/v1/evaluate/prod/web/", `{}`, ""); status != http.StatusOK {
		t.Errorf("viewer evaluate = %d, want 200", status)
	}
}

// TestEvaluateKeysShareReads verifies that evaluations made with an evaluate
// key, which browsers make on every page and poll with, share the reads that
// streams share rather than each reading storage, and still see a write at
// once; and that callers that may write read storage every time.
func TestEvaluateKeysShareReads(t *testing.T) {
	old := sharedViewsTTL
	// the shared reads outlast the test, however slowly it runs
	sharedViewsTTL = time.Hour
	t.Cleanup(func() { sharedViewsTTL = old })

	stg := &countingStorage{Storage: newBigCache(t)}
	h, err := NewHandler(context.Background(), HandlerConfig{Chambers: storage.NewChambers(stg, true), Auth: adminKeyAuth(t)})
	if err != nil {
		t.Fatal(err)
	}
	srv := httptest.NewServer(h)
	t.Cleanup(srv.Close)

	write := func(value string) {
		t.Helper()
		body := `{"rules":{"f":{"type":"string","value":"` + value + `"}}}`
		if status, out := call(t, nil, http.MethodPost, srv.URL+"/v1/chambers/prod/web/", body, testAdminKey); status != http.StatusCreated {
			t.Fatalf("write %s = %d %v", value, status, out.Errors)
		}
	}
	token := func(access string) string {
		t.Helper()
		status, out := call(t, nil, http.MethodPost, srv.URL+"/v1/keys", fmt.Sprintf(`{"name":%q,"access":%q,"path":"/prod/"}`, access, access), testAdminKey)
		var created createdKey
		if status != http.StatusCreated || json.Unmarshal(out.Data, &created) != nil {
			t.Fatalf("create %s key = %d %s", access, status, out.Data)
		}
		return created.Token
	}
	evaluate := func(token string) string {
		t.Helper()
		status, out := call(t, nil, http.MethodPost, srv.URL+"/v1/evaluate/prod/web/", `{"key":"u1"}`, token)
		var res evaluateResponse
		if status != http.StatusOK || json.Unmarshal(out.Data, &res) != nil {
			t.Fatalf("evaluate = %d %s %v", status, out.Data, out.Errors)
		}
		return fmt.Sprint(res.Flags["f"].Value)
	}
	evaluateKey, writeKey := token("evaluate"), token("write")

	write("one")
	stg.reset()
	const evaluations = 20
	for range evaluations {
		if got := evaluate(evaluateKey); got != "one" {
			t.Fatalf("evaluate key got %q, want one", got)
		}
	}
	if reads := stg.count("/prod/web/"); reads != 1 {
		t.Errorf("%d evaluations with an evaluate key read the chamber %d times, want them to share one read", evaluations, reads)
	}

	write("two")
	if got := evaluate(evaluateKey); got != "two" {
		t.Errorf("evaluate key after a write got %q, want two", got)
	}

	stg.reset()
	for range 3 {
		if got := evaluate(writeKey); got != "two" {
			t.Fatalf("write key got %q, want two", got)
		}
	}
	if reads := stg.count("/prod/web/"); reads != 3 {
		t.Errorf("3 evaluations with a write key read the chamber %d times, want each to read it", reads)
	}
}

func TestEvaluateRefusesSecretKeysFromBrowsers(t *testing.T) {
	srv := newAuthTestServer(t)
	admin := srv.signIn(t, "admin@example.com")
	if status, _ := call(t, admin, http.MethodPost, srv.URL+"/v1/chambers/prod/web/", evaluateChild, ""); status != http.StatusCreated {
		t.Fatalf("seed chamber = %d", status)
	}
	token := func(access string) string {
		t.Helper()
		status, out := call(t, admin, http.MethodPost, srv.URL+"/v1/keys", fmt.Sprintf(`{"name":%q,"access":%q,"path":"/prod/"}`, access, access), "")
		var created createdKey
		if status != http.StatusCreated || json.Unmarshal(out.Data, &created) != nil {
			t.Fatalf("create %s key = %d %s", access, status, out.Data)
		}
		return created.Token
	}
	tokens := map[string]string{"evaluate": token("evaluate"), "read": token("read"), "write": token("write")}

	tests := []struct {
		name, access, origin string
		want                 int
	}{
		{"evaluate key from a browser", "evaluate", "https://app.example.com", http.StatusOK},
		{"evaluate key from a backend", "evaluate", "", http.StatusOK},
		{"read key from a browser", "read", "https://app.example.com", http.StatusForbidden},
		{"read key from a backend", "read", "", http.StatusOK},
		{"write key from a browser", "write", "https://app.example.com", http.StatusForbidden},
		{"write key from a browser on the server's origin", "write", srv.URL, http.StatusForbidden},
		{"write key from a backend", "write", "", http.StatusOK},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			for _, path := range []string{"/v1/evaluate/prod/web/", "/v1/evaluate/prod/web/?watch=true"} {
				req, _ := http.NewRequest(http.MethodPost, srv.URL+path, strings.NewReader(`{"key":"u1"}`))
				req.Header.Set("Authorization", "Bearer "+tokens[tt.access])
				if tt.origin != "" {
					req.Header.Set("Origin", tt.origin)
				}
				res, err := http.DefaultClient.Do(req)
				if err != nil {
					t.Fatal(err)
				}
				res.Body.Close()
				if res.StatusCode != tt.want {
					t.Errorf("%s = %d, want %d", path, res.StatusCode, tt.want)
				}
				// the browser must be able to read why it was refused
				if tt.origin != "" && res.Header.Get("Access-Control-Allow-Origin") != "*" {
					t.Errorf("%s has no CORS header", path)
				}
			}
		})
	}

	viewer := srv.signIn(t, "viewer@example.com")
	req, _ := http.NewRequest(http.MethodPost, srv.URL+"/v1/evaluate/prod/web/", strings.NewReader(`{}`))
	req.Header.Set("Origin", srv.URL)
	if res, err := viewer.Do(req); err != nil || res.StatusCode != http.StatusOK {
		t.Errorf("signed-in user from the UI = %v %v, want 200", res, err)
	} else {
		res.Body.Close()
	}
}

func TestEvaluateStreamSendsAtScheduleBounds(t *testing.T) {
	srv := newInheritableTestServer(t)
	start := time.Now().Add(300 * time.Millisecond).Truncate(time.Millisecond)
	end := start.Add(300 * time.Millisecond)
	putChamber(t, srv.URL, "app/", fmt.Sprintf(`{"rules":{"window":{"type":"boolean","value":false,"targeting":[
		{"value":true,"schedule":{"start":%q,"end":%q}}]}}}`, start.Format(time.RFC3339Nano), end.Format(time.RFC3339Nano)))

	req, _ := http.NewRequest(http.MethodPost, srv.URL+"/v1/evaluate/app/?watch=true", strings.NewReader(`{}`))
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	events := dataEvents(bufio.NewScanner(resp.Body))

	// No writes follow: the stream re-evaluates when the window opens and
	// again when it closes.
	for i, want := range []string{`"value":false`, `"value":true`, `"value":false`} {
		if got := waitData(t, events, 2*time.Second); !strings.Contains(got, want) {
			t.Fatalf("event %d = %s, want %s", i, got, want)
		}
	}
	if now := time.Now(); now.Before(end) {
		t.Errorf("window closed early, %s before its end", end.Sub(now))
	}
}

// endedBody is a request body that notes when it has been read to its end.
type endedBody struct {
	io.Reader
	ended atomic.Bool
}

func (b *endedBody) Read(p []byte) (int, error) {
	n, err := b.Reader.Read(p)
	if err == io.EOF {
		b.ended.Store(true)
	}
	return n, err
}

// TestEvaluateStreamReadsItsWholeRequest checks that a stream reads its
// request's body to the end before it sends anything: an HTTP/2 server keeps
// the buffer of a body that it does not, for as long as the stream is open.
func TestEvaluateStreamReadsItsWholeRequest(t *testing.T) {
	h := newTestHandler(t)
	ctx, cancel := context.WithCancel(t.Context())
	body := &endedBody{Reader: strings.NewReader(`{"key":"u1"}`)}
	started := false
	w := startWriter{discardWriter: discardWriter{header: http.Header{}}, start: func() {
		started = true
		if !body.ended.Load() {
			t.Error("the stream started before its request was read to the end")
		}
		cancel()
	}}
	h.ServeHTTP(&w, httptest.NewRequestWithContext(ctx, http.MethodPost, "/v1/evaluate/app/?watch=true", body))
	if !started {
		t.Error("the stream did not start")
	}
}

// startWriter calls start when a response starts.
type startWriter struct {
	discardWriter
	start func()
}

func (w *startWriter) WriteHeader(int) { w.start() }

// TestEvaluateContextLimits checks that a stream, which holds its context as
// long as it is open, takes a smaller one than a single evaluation.
func TestEvaluateContextLimits(t *testing.T) {
	srv := newInheritableTestServer(t)
	putChamber(t, srv.URL, "prod/", `{"rules":{}}`)
	tests := []struct {
		query string
		size  int
		want  int
	}{
		{"", maxEvaluateBody, http.StatusOK},
		{"", maxEvaluateBody + 1, http.StatusRequestEntityTooLarge},
		{"?watch=true", maxStreamedContext, http.StatusOK},
		{"?watch=true", maxStreamedContext + 1, http.StatusRequestEntityTooLarge},
	}
	for _, tt := range tests {
		const empty = `{"key":""}`
		body := `{"key":"` + strings.Repeat("u", tt.size-len(empty)) + `"}`
		resp, err := http.Post(srv.URL+"/v1/evaluate/prod/"+tt.query, "application/json", strings.NewReader(body))
		if err != nil {
			t.Fatal(err)
		}
		resp.Body.Close()
		if resp.StatusCode != tt.want {
			t.Errorf("%d bytes to %q: %d, want %d", tt.size, tt.query, resp.StatusCode, tt.want)
		}
	}
}
