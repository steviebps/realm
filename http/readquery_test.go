package http

import (
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
)

func TestParseReadQuery(t *testing.T) {
	tests := []struct {
		method, query string
		mode          readMode
		watch         bool
		// err, when set, is part of the refusal's message
		err string
	}{
		{http.MethodGet, "", readInherited, false, ""},
		{http.MethodGet, "inherit=true", readInherited, false, ""},
		{http.MethodGet, "inherit=", readInherited, false, ""},
		{http.MethodGet, "inherit=false", readStored, false, ""},
		{http.MethodGet, "inherit=layers", readLayers, false, ""},
		{http.MethodGet, "inherit=maybe", 0, false, `"inherit" must be`},
		{http.MethodGet, "watch=true", readInherited, true, ""},
		{http.MethodGet, "watch=1", readInherited, false, ""},
		{http.MethodGet, "inherit=false&watch=true", 0, false, "inherit=false cannot be combined with watch=true"},
		{http.MethodGet, "inherit=layers&watch=true", 0, false, "inherit=layers cannot be combined with watch=true"},

		{http.MethodGet, "list=true", readList, false, ""},
		{http.MethodGet, "list=1", readList, false, ""},
		{"LIST", "", readList, false, ""},
		// a list ignores inherit and subtree, but not a bad inherit
		{http.MethodGet, "list=true&inherit=false&subtree=true", readList, false, ""},
		{http.MethodGet, "list=true&inherit=maybe", 0, false, `"inherit" must be`},
		{http.MethodGet, "list=true&watch=true", 0, false, "list=true cannot be combined with watch=true"},
		{"LIST", "watch=true", 0, false, "list=true cannot be combined with watch=true"},

		{http.MethodGet, "subtree=true", readSubtree, false, ""},
		{http.MethodGet, "subtree=true&inherit=true", readSubtree, false, ""},
		{http.MethodGet, "subtree=true&watch=true", readSubtree, true, ""},
		{http.MethodGet, "subtree=false", readInherited, false, ""},
		{http.MethodGet, "subtree=maybe", 0, false, "subtree"},
		{http.MethodGet, "subtree=true&inherit=false", 0, false, "subtree=true cannot be combined with inherit=false"},
		{http.MethodGet, "subtree=true&inherit=layers", 0, false, "subtree=true cannot be combined with inherit=layers"},
	}
	for _, tt := range tests {
		t.Run(tt.method+" "+tt.query, func(t *testing.T) {
			r := httptest.NewRequest(tt.method, "/v1/chambers/prod/?"+tt.query, nil)
			q, err := parseReadQuery(r, "/prod/")
			if tt.err != "" {
				if err == nil || !strings.Contains(err.Error(), tt.err) {
					t.Fatalf("err = %v, want one saying %q", err, tt.err)
				}
				return
			}
			if err != nil {
				t.Fatal(err)
			}
			if q != (readQuery{Path: "/prod/", Mode: tt.mode, Watch: tt.watch}) {
				t.Errorf("query = %+v, want mode %s, watch %v", q, tt.mode, tt.watch)
			}
		})
	}
}

// TestParseReadQuerySince checks that only subtree streams read since, and
// as it was sent.
func TestParseReadQuerySince(t *testing.T) {
	for query, want := range map[string]string{
		"subtree=true&watch=true&since=1.2%2B3": "1.2+3",
		"subtree=true&watch=true&since=":        "",
		"subtree=true&watch=true":               "",
		"subtree=true&since=1":                  "",
		"watch=true&since=1":                    "",
		"list=true&since=1":                     "",
		"since=1":                               "",
	} {
		q, err := parseReadQuery(httptest.NewRequest(http.MethodGet, "/v1/chambers/prod/?"+query, nil), "/prod/")
		if err != nil || q.Since != want {
			t.Errorf("%s: since %q, %v; want %q", query, q.Since, err, want)
		}
	}
}

func TestIsWatchRequest(t *testing.T) {
	tests := []struct {
		method, target string
		want           bool
	}{
		{http.MethodGet, "/v1/chambers/prod/?watch=true", true},
		{http.MethodGet, "/v1/chambers/prod/?subtree=true&watch=true", true},
		{http.MethodPost, "/v1/evaluate/prod/?watch=true", true},
		{http.MethodGet, "/v1/chambers/prod/", false},
		{http.MethodGet, "/v1/chambers/prod/?watch=1", false},
		// lists and writes never stream, so they keep the request timeout
		{http.MethodGet, "/v1/chambers/prod/?list=true&watch=true", false},
		{http.MethodGet, "/v1/chambers/prod/?list=1&watch=true", false},
		// nor do the reads a stream cannot serve, which are refused
		{http.MethodGet, "/v1/chambers/prod/?inherit=false&watch=true", false},
		{http.MethodGet, "/v1/chambers/prod/?inherit=layers&watch=true", false},
		{http.MethodGet, "/v1/chambers/prod/?subtree=maybe&watch=true", false},
		{"LIST", "/v1/chambers/prod/?watch=true", false},
		{http.MethodPost, "/v1/chambers/prod/?watch=true", false},
		{http.MethodPatch, "/v1/chambers/prod/?watch=true", false},
		{http.MethodDelete, "/v1/chambers/prod/?watch=true", false},
		{http.MethodGet, "/v1/evaluate/prod/?watch=true", false},
		{http.MethodGet, "/v1/history/prod/?watch=true", false},
	}
	for _, tt := range tests {
		r := httptest.NewRequest(tt.method, tt.target, nil)
		if got := isWatchRequest(r); got != tt.want {
			t.Errorf("%s %s: isWatchRequest = %v, want %v", tt.method, tt.target, got, tt.want)
		}
	}
}

func TestChamberReadQueries(t *testing.T) {
	base := subtreeTestServer(t, newBigCache(t), nil)
	seedSubtree(t, base)
	tests := []struct {
		method, query string
		want          int
	}{
		{http.MethodGet, "", http.StatusOK},
		{http.MethodGet, "inherit=true", http.StatusOK},
		{http.MethodGet, "inherit=false", http.StatusOK},
		{http.MethodGet, "list=true", http.StatusOK},
		{"LIST", "", http.StatusOK},
		{http.MethodGet, "inherit=maybe", http.StatusBadRequest},
		{http.MethodGet, "inherit=", http.StatusOK},
		// a stream serves only the inherited view
		{http.MethodGet, "inherit=false&watch=true", http.StatusBadRequest},
		{http.MethodGet, "inherit=layers&watch=true", http.StatusBadRequest},
		{http.MethodGet, "list=true&watch=true", http.StatusBadRequest},
		{"LIST", "watch=true", http.StatusBadRequest},
	}
	for _, tt := range tests {
		req, _ := http.NewRequest(tt.method, base+"/v1/chambers/prod/?"+tt.query, nil)
		resp, err := http.DefaultClient.Do(req)
		if err != nil {
			t.Fatal(err)
		}
		body, _ := io.ReadAll(resp.Body)
		resp.Body.Close()
		if resp.StatusCode != tt.want {
			t.Errorf("%s ?%s: %d %s, want %d", tt.method, tt.query, resp.StatusCode, body, tt.want)
		}
	}
}
