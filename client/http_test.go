package client

import (
	"bufio"
	"bytes"
	"compress/gzip"
	"context"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/rs/zerolog"
	"github.com/steviebps/realm/api"
	"github.com/steviebps/realm/helper/logging"
)

// TestUserAgent verifies every request names realm's Go client, unless the
// caller set its own User-Agent.
func TestUserAgent(t *testing.T) {
	var mu sync.Mutex
	var agents []string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		mu.Lock()
		agents = append(agents, r.UserAgent())
		mu.Unlock()
	}))
	defer srv.Close()
	c, err := NewHttpClient(&HttpClientConfig{Address: srv.URL})
	if err != nil {
		t.Fatal(err)
	}
	ctx := context.Background()

	tests := []struct {
		name string
		do   func() (*http.Response, error)
		want string
	}{
		{"request", func() (*http.Response, error) { return c.PerformRequest(ctx, http.MethodGet, "a", nil) }, userAgent},
		{"watch", func() (*http.Response, error) { return c.Watch(ctx, "a") }, userAgent},
		{"the caller's own", func() (*http.Response, error) {
			req, err := c.NewRequest(ctx, http.MethodGet, "a", nil)
			if err != nil {
				return nil, err
			}
			req.Header.Set("User-Agent", "mine/1")
			return c.Do(req)
		}, "mine/1"},
	}
	for i, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			res, err := tt.do()
			if err != nil {
				t.Fatal(err)
			}
			res.Body.Close()
			mu.Lock()
			defer mu.Unlock()
			if agents[i] != tt.want {
				t.Errorf("User-Agent = %q, want %q", agents[i], tt.want)
			}
		})
	}
	if !strings.HasPrefix(userAgent, "realm-go/") || userAgent == "realm-go/" {
		t.Errorf("userAgent = %q", userAgent)
	}
}

// TestWithOnBehalfOf verifies a request made with WithOnBehalfOf's context
// names its user in X-Realm-On-Behalf-Of, as given, unless the request names
// one itself, and that a request made without it names nobody.
func TestWithOnBehalfOf(t *testing.T) {
	var mu sync.Mutex
	var named [][]string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		mu.Lock()
		named = append(named, r.Header.Values(api.OnBehalfOfHeader))
		mu.Unlock()
	}))
	defer srv.Close()
	c, err := NewHttpClient(&HttpClientConfig{Address: srv.URL, Token: "key"})
	if err != nil {
		t.Fatal(err)
	}
	ctx := context.Background()
	manager := WithOnBehalfOf(ctx, "manager@tenant.example")
	body := func() io.Reader { return strings.NewReader(`{"rules":{}}`) }

	tests := []struct {
		name string
		do   func() (*http.Response, error)
		want []string
	}{
		{"none", func() (*http.Response, error) { return c.PerformRequest(ctx, http.MethodPost, "a", body()) }, nil},
		{"named", func() (*http.Response, error) { return c.PerformRequest(manager, http.MethodPost, "a", body()) }, []string{"manager@tenant.example"}},
		{"delete", func() (*http.Response, error) { return c.PerformRequest(manager, http.MethodDelete, "a", nil) }, []string{"manager@tenant.example"}},
		{"named again", func() (*http.Response, error) {
			return c.PerformRequest(WithOnBehalfOf(manager, "owner@tenant.example"), http.MethodPatch, "a", body())
		}, []string{"owner@tenant.example"}},
		{"beyond ASCII", func() (*http.Response, error) {
			return c.PerformRequest(WithOnBehalfOf(ctx, "josé@tenant.example"), http.MethodPost, "a", body())
		}, []string{"josé@tenant.example"}},
		// for the server to refuse, rather than record a write naming nobody
		{"blank", func() (*http.Response, error) {
			return c.PerformRequest(WithOnBehalfOf(ctx, ""), http.MethodPost, "a", body())
		}, []string{""}},
		{"the request's own", func() (*http.Response, error) {
			req, err := c.NewRequest(manager, http.MethodPost, "a", body())
			if err != nil {
				return nil, err
			}
			req.Header.Set(api.OnBehalfOfHeader, "ops@tenant.example")
			return c.Do(req)
		}, []string{"ops@tenant.example"}},
		{"another endpoint", func() (*http.Response, error) {
			req, err := c.NewAPIRequest(manager, http.MethodGet, "/v1/history/a/", nil)
			if err != nil {
				return nil, err
			}
			return c.Do(req)
		}, []string{"manager@tenant.example"}},
		{"watch", func() (*http.Response, error) { return c.Watch(manager, "a") }, []string{"manager@tenant.example"}},
	}
	for i, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			res, err := tt.do()
			if err != nil {
				t.Fatal(err)
			}
			res.Body.Close()
			mu.Lock()
			defer mu.Unlock()
			if !slices.Equal(named[i], tt.want) {
				t.Errorf("%s = %q, want %q", api.OnBehalfOfHeader, named[i], tt.want)
			}
		})
	}

	if _, err := c.PerformRequest(WithOnBehalfOf(ctx, "manager\r\nX-Injected: 1"), http.MethodPost, "a", body()); err == nil {
		t.Error("a name holding a line break was sent")
	}
	mu.Lock()
	defer mu.Unlock()
	if len(named) != len(tests) {
		t.Errorf("the server saw %d requests, want %d", len(named), len(tests))
	}
}

func TestPlaintextTokenWarning(t *testing.T) {
	tests := []struct {
		address string
		token   string
		warn    bool
	}{
		{"http://realm.example.com", "key", true},
		{"http://10.0.0.5:8080", "key", true},
		{"https://realm.example.com", "key", false},
		{"http://localhost:8080", "key", false},
		{"http://realm.localhost", "key", false},
		{"http://127.0.0.1:8080", "key", false},
		{"http://[::1]:8080", "key", false},
		{"http://realm.example.com", "", false},
	}
	for _, tt := range tests {
		t.Run(tt.address+" "+tt.token, func(t *testing.T) {
			var buf bytes.Buffer
			ctx := logging.FromZerolog(zerolog.New(&buf)).WithContext(context.Background())
			c, err := NewHttpClient(&HttpClientConfig{Address: tt.address, Token: tt.token})
			if err != nil {
				t.Fatal(err)
			}
			for range 2 {
				req, err := c.NewRequest(ctx, http.MethodGet, "a", nil)
				if err != nil {
					t.Fatal(err)
				}
				c.prepare(req)
				if got, want := req.Header.Get("Authorization"), "Bearer "+tt.token; tt.token != "" && got != want {
					t.Errorf("Authorization = %q, want %q", got, want)
				}
			}
			warnings := strings.Count(buf.String(), "plain http")
			if want := map[bool]int{true: 1, false: 0}[tt.warn]; warnings != want {
				t.Errorf("%d warnings, want %d: %s", warnings, want, buf.String())
			}
		})
	}
}

// TestSubtreeRequests verifies the requests for a subtree read and watch.
func TestSubtreeRequests(t *testing.T) {
	type seen struct{ uri, accept, auth string }
	var mu sync.Mutex
	var got []seen
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		mu.Lock()
		got = append(got, seen{r.URL.RequestURI(), r.Header.Get("Accept"), r.Header.Get("Authorization")})
		mu.Unlock()
	}))
	defer srv.Close()
	c, err := NewHttpClient(&HttpClientConfig{Address: srv.URL, Token: "key"})
	if err != nil {
		t.Fatal(err)
	}
	ctx := context.Background()
	tests := []struct {
		name string
		do   func() (*http.Response, error)
		want seen
	}{
		{"read", func() (*http.Response, error) { return c.GetSubtree(ctx, "/prod/tenants/") }, seen{"/v1/chambers/prod/tenants/?subtree=true", "", "Bearer key"}},
		{"watch", func() (*http.Response, error) { return c.WatchSubtree(ctx, "/prod/tenants/") }, seen{"/v1/chambers/prod/tenants/?subtree=true&watch=true", "text/event-stream", "Bearer key"}},
		{"watch since", func() (*http.Response, error) { return c.WatchSubtreeSince(ctx, "/prod/tenants/", "1.5&x=+y") }, seen{"/v1/chambers/prod/tenants/?subtree=true&watch=true&since=1.5%26x%3D%2By", "text/event-stream", "Bearer key"}},
		{"watch since nothing", func() (*http.Response, error) { return c.WatchSubtreeSince(ctx, "/prod/tenants/", "") }, seen{"/v1/chambers/prod/tenants/?subtree=true&watch=true", "text/event-stream", "Bearer key"}},
		{"single watch", func() (*http.Response, error) { return c.Watch(ctx, "prod") }, seen{"/v1/chambers/prod?watch=true", "text/event-stream", "Bearer key"}},
	}
	for i, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			res, err := tt.do()
			if err != nil {
				t.Fatal(err)
			}
			res.Body.Close()
			mu.Lock()
			defer mu.Unlock()
			if got[i] != tt.want {
				t.Errorf("got %+v, want %+v", got[i], tt.want)
			}
		})
	}
}

// TestChamberPathsAreEscaped verifies that every request for a chamber
// addresses the chamber its path names, whatever its name holds: a "?", "#",
// or "%" in a name is part of the name, not the start of a query, a
// fragment, or an escape that names another chamber.
func TestChamberPathsAreEscaped(t *testing.T) {
	type seen struct{ path, query string }
	var mu sync.Mutex
	var got seen
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		mu.Lock()
		got = seen{r.URL.Path, r.URL.RawQuery}
		mu.Unlock()
	}))
	defer srv.Close()
	c, err := NewHttpClient(&HttpClientConfig{Address: srv.URL})
	if err != nil {
		t.Fatal(err)
	}
	ctx := context.Background()

	requests := []struct {
		name  string
		do    func(path string) (*http.Response, error)
		query string
	}{
		{"request", func(p string) (*http.Response, error) { return c.PerformRequest(ctx, http.MethodGet, p, nil) }, ""},
		{"watch", func(p string) (*http.Response, error) { return c.Watch(ctx, p) }, "watch=true"},
		{"subtree read", func(p string) (*http.Response, error) { return c.GetSubtree(ctx, p) }, "subtree=true"},
		{"subtree watch", func(p string) (*http.Response, error) { return c.WatchSubtree(ctx, p) }, "subtree=true&watch=true"},
	}
	paths := []struct{ path, want string }{
		{"/prod/tenants/", "/v1/chambers/prod/tenants/"},
		{"prod/x?y/", "/v1/chambers/prod/x?y/"},
		{"prod/x#1/", "/v1/chambers/prod/x#1/"},
		{"prod/50%/", "/v1/chambers/prod/50%/"},
		{"prod/a%41/", "/v1/chambers/prod/a%41/"},
		{"/prod/my tenant/", "/v1/chambers/prod/my tenant/"},
		{"/prod/münchen/", "/v1/chambers/prod/münchen/"},
	}
	for _, rq := range requests {
		for _, p := range paths {
			t.Run(rq.name+" "+p.path, func(t *testing.T) {
				res, err := rq.do(p.path)
				if err != nil {
					t.Fatal(err)
				}
				res.Body.Close()
				mu.Lock()
				defer mu.Unlock()
				if want := (seen{p.want, rq.query}); got != want {
					t.Errorf("the server saw %+v, want %+v", got, want)
				}
			})
		}
	}
}

// TestSubtreeResponsesAreDecompressed verifies that subtree reads and
// watches ask for gzip and get bodies decompressed as they are read: a
// watch's first event before the server sends more.
func TestSubtreeResponsesAreDecompressed(t *testing.T) {
	more := make(chan struct{})
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if !strings.Contains(r.Header.Get("Accept-Encoding"), "gzip") {
			http.Error(w, "gzip not accepted: "+r.Header.Get("Accept-Encoding"), http.StatusBadRequest)
			return
		}
		w.Header().Set("Content-Encoding", "gzip")
		gz := gzip.NewWriter(w)
		defer gz.Close()
		if r.URL.Query().Get("watch") != "true" {
			fmt.Fprint(gz, `{"data":{"chambers":[]}}`)
			return
		}
		w.Header().Set("Content-Type", "text/event-stream")
		fmt.Fprint(gz, "event: synced\ndata: {\"chambers\":0}\n\n")
		_ = gz.Flush()
		w.(http.Flusher).Flush()
		select {
		case <-more:
		case <-r.Context().Done():
		}
	}))
	defer srv.Close()
	defer close(more)
	c, err := NewHttpClient(&HttpClientConfig{Address: srv.URL})
	if err != nil {
		t.Fatal(err)
	}
	ctx := context.Background()

	res, err := c.GetSubtree(ctx, "/prod/")
	if err != nil {
		t.Fatal(err)
	}
	body, err := io.ReadAll(res.Body)
	res.Body.Close()
	if err != nil || res.StatusCode != http.StatusOK || string(body) != `{"data":{"chambers":[]}}` || !res.Uncompressed {
		t.Errorf("read: %d %q, %v (decompressed: %v)", res.StatusCode, body, err, res.Uncompressed)
	}

	res, err = c.WatchSubtree(ctx, "/prod/")
	if err != nil {
		t.Fatal(err)
	}
	defer res.Body.Close()
	if res.StatusCode != http.StatusOK || !res.Uncompressed {
		t.Fatalf("watch: %d (decompressed: %v)", res.StatusCode, res.Uncompressed)
	}
	line := make(chan string, 1)
	go func() {
		s, _ := bufio.NewReader(res.Body).ReadString('\n')
		line <- s
	}()
	select {
	case got := <-line:
		if got != "event: synced\n" {
			t.Errorf("first line %q", got)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("the first event did not arrive while the stream was open")
	}
}
