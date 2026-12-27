package realm

import (
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/steviebps/realm/client"
)

// inMemory makes a Realm send its requests to handler through net/http's
// own client and server, over httptest's network in memory, so that a test
// can run the Realm in a synctest bubble: a goroutine that waits on a
// socket keeps a bubble's clock from moving. The server is shut down when
// the test ends, and a handler that panics fails the test.
func inMemory(t *testing.T, handler http.Handler) RealmOption {
	t.Helper()
	srv := httptest.NewTestServer(t, handler)
	// no request reaches the address: srv's client sends them all to srv
	c, err := client.NewHttpClient(&client.HttpClientConfig{Address: "http://realm.test", Transport: srv.Client().Transport})
	if err != nil {
		t.Fatal(err)
	}
	return WithHttpClient(c)
}
