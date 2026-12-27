package realm

import (
	"context"
	"io"
	"net/http"
	"sync"
	"testing"

	"github.com/steviebps/realm/client"
)

// inMemoryAddress is an address for a Realm that inMemory serves: none of
// its requests reach it.
const inMemoryAddress = "http://realm.test"

// inMemory makes a Realm send its requests to handler without a network, so
// that a test can run the Realm in a synctest bubble: a goroutine that waits
// on a socket keeps a bubble's clock from moving. A handler sees its
// request's context end when the Realm cancels the request or closes the
// response, as it does on a server.
func inMemory(t *testing.T, handler http.Handler) RealmOption {
	t.Helper()
	c, err := client.NewHttpClient(&client.HttpClientConfig{Address: inMemoryAddress, Transport: handlerTransport{handler}})
	if err != nil {
		t.Fatal(err)
	}
	return WithHttpClient(c)
}

// handlerTransport answers each request by running handler in a goroutine.
// A response is returned once the handler writes its status, and its body
// is what the handler writes from then on, each write waiting for the read
// that takes it.
type handlerTransport struct{ handler http.Handler }

func (h handlerTransport) RoundTrip(req *http.Request) (*http.Response, error) {
	ctx, cancel := context.WithCancel(req.Context())
	body, w := io.Pipe()
	res := &handlerResponse{header: http.Header{}, body: w, headerWritten: make(chan struct{})}
	// what ends the request ends the handler's writes and the caller's reads
	context.AfterFunc(ctx, func() { body.CloseWithError(context.Cause(ctx)) })
	go func() {
		h.handler.ServeHTTP(res, req.WithContext(ctx))
		res.WriteHeader(http.StatusOK)
		w.Close()
	}()
	select {
	case <-res.headerWritten:
	case <-ctx.Done():
		cancel()
		return nil, context.Cause(ctx)
	}
	out := respond(req, res.status, nil, "")
	out.Header, out.Body = res.sent, cancelOnClose{body, cancel}
	return out, nil
}

// handlerResponse is the http.ResponseWriter of a handlerTransport's
// handler.
type handlerResponse struct {
	header        http.Header
	body          *io.PipeWriter
	once          sync.Once
	headerWritten chan struct{}
	// set when headerWritten is closed
	status int
	sent   http.Header
}

func (r *handlerResponse) Header() http.Header { return r.header }

func (r *handlerResponse) WriteHeader(status int) {
	r.once.Do(func() {
		r.status, r.sent = status, r.header.Clone()
		close(r.headerWritten)
	})
}

func (r *handlerResponse) Write(p []byte) (int, error) {
	r.WriteHeader(http.StatusOK)
	return r.body.Write(p)
}

// Flush does nothing: each write has been read by the time it returns.
func (r *handlerResponse) Flush() {}

type cancelOnClose struct {
	io.ReadCloser
	cancel context.CancelFunc
}

func (c cancelOnClose) Close() error {
	c.cancel()
	return c.ReadCloser.Close()
}
