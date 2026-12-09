package http

import (
	"io"
	"net/http"
	"net/http/httptest"
	"testing"
)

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
