// Package client is the HTTP client of a realm server that the CLI and the
// Go SDK share: it addresses chambers by path, authenticates with an API
// key, and opens the streams that watch them.
package client

import (
	"context"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/url"
	"runtime/debug"
	"strings"
	"sync/atomic"
	"time"

	"github.com/steviebps/realm/api"
	"github.com/steviebps/realm/helper/logging"
	"github.com/steviebps/realm/utils"
	"go.opentelemetry.io/contrib/instrumentation/net/http/otelhttp"
	"go.opentelemetry.io/otel"
	"go.opentelemetry.io/otel/attribute"
	"go.opentelemetry.io/otel/propagation"
	"go.opentelemetry.io/otel/trace"
)

// DefaultClientTimeout bounds each request of a client whose config sets no
// timeout.
const DefaultClientTimeout = 15 * time.Second

// HttpClientConfig is what [NewHttpClient] makes a client from.
type HttpClientConfig struct {
	// Address is the server's URL. Only its scheme and host (with a port, if
	// any) are used.
	Address string
	// Timeout bounds each request, the reading of its response's body
	// included, but not the watches ([HttpClient.Watch]); the Go SDK also
	// waits this long for a watch's headers. Zero or less means
	// [DefaultClientTimeout].
	Timeout time.Duration
	// Token is an API key sent as a bearer token. Servers with
	// authentication enabled require one.
	Token string
	// Transport makes the client's requests; nil means
	// http.DefaultTransport. One that is not an *http.Transport must
	// decompress gzipped responses itself, as http.Transport does.
	Transport http.RoundTripper
}

// HttpClient sends requests to one realm server. Each carries realm's
// User-Agent, the config's token as a bearer API key, and the user its
// context names ([WithOnBehalfOf]), unless the request already sets them.
// It is safe for concurrent use.
type HttpClient struct {
	underlying *http.Client
	// streaming is used for long-lived watch connections and therefore has no
	// overall client timeout (which would sever the stream).
	streaming  *http.Client
	address    *url.URL
	token      string
	tracer     trace.Tracer
	propagator propagation.TextMapPropagator
	// warnedPlaintext is set once the client has warned that it sends its
	// token unencrypted.
	warnedPlaintext atomic.Bool
}

// userAgent identifies realm's Go client to servers and proxies.
var userAgent = "realm-go/" + moduleVersion()

// moduleVersion returns the version of the realm module built into this
// binary, without its "v", or "dev" when it has none (a build from a
// checkout, say).
func moduleVersion() string {
	info, ok := debug.ReadBuildInfo()
	if !ok {
		return "dev"
	}
	const module = "github.com/steviebps/realm"
	m := &info.Main
	if m.Path != module {
		m = nil
		for _, dep := range info.Deps {
			if dep.Path == module {
				m = dep
				break
			}
		}
	}
	if m != nil && m.Replace != nil {
		m = m.Replace
	}
	if m == nil || m.Version == "" || m.Version == "(devel)" {
		return "dev"
	}
	return strings.TrimPrefix(m.Version, "v")
}

// NewHttpClient returns a client of the server at c.Address. It returns an
// error when the address is empty or is not a URL with a scheme and a host.
// It sets a c.Timeout of zero or less to [DefaultClientTimeout].
func NewHttpClient(c *HttpClientConfig) (*HttpClient, error) {
	if c.Address == "" {
		return nil, errors.New("address must not be empty")
	}
	u, err := utils.ParseURL(c.Address)
	if err != nil {
		return nil, fmt.Errorf("could not parse address %q: %w", c.Address, err)
	}
	if c.Timeout <= 0 {
		c.Timeout = DefaultClientTimeout
	}

	tracer := otel.Tracer("github.com/steviebps/realm")
	transport := c.Transport
	if transport == nil {
		transport = http.DefaultTransport
	}

	return &HttpClient{
		// Both clients use the transport, by default http.DefaultTransport,
		// which asks for gzip and decompresses gzipped bodies as they are
		// read, unless a request sets Accept-Encoding itself (it would then
		// get the compressed bytes): requests leave it unset. Readers bound
		// how much of a body they read, which bounds the decompressed bytes,
		// so a small gzipped body cannot inflate past the bound.
		underlying: &http.Client{Timeout: c.Timeout, Transport: otelhttp.NewTransport(transport)},
		// Not traced: a span would stay open for the stream's whole life.
		streaming:  &http.Client{Transport: transport},
		address:    u,
		token:      c.Token,
		tracer:     tracer,
		propagator: otel.GetTextMapPropagator(),
	}, nil
}

// Timeout returns the config's Timeout, or [DefaultClientTimeout] when that
// was not positive.
func (c *HttpClient) Timeout() time.Duration {
	return c.underlying.Timeout
}

// Watch opens a long-lived server-sent-events stream of the chamber at path.
// The request is not subject to the client's overall timeout, so the stream can
// stay open. The caller must close the returned response body.
func (c *HttpClient) Watch(ctx context.Context, path string) (*http.Response, error) {
	return c.watch(ctx, path, "watch=true")
}

// WatchSubtree opens a long-lived server-sent-events stream of every chamber
// at and below path (GET /v1/chambers/<path>?subtree=true&watch=true; see
// docs/design/subtree.md). Like Watch, it is not subject to the client's
// overall timeout. The caller must close the returned response body.
//
// Servers gzip subtree streams. The transport asks for gzip and
// decompresses the body as it is read, so the caller reads each event as
// soon as the server flushes it.
func (c *HttpClient) WatchSubtree(ctx context.Context, path string) (*http.Response, error) {
	return c.WatchSubtreeSince(ctx, path, "")
}

// WatchSubtreeSince is [HttpClient.WatchSubtree] for a caller that holds the
// views of an earlier read or stream of the same path. since is the last
// position the server gave with them ([api.PositionHeader]), sent as it was
// given: the stream then sends only what changed after it, and says so in its
// synced event. It sends every view when since is empty, or when the server
// cannot tell what changed.
func (c *HttpClient) WatchSubtreeSince(ctx context.Context, path string, since string) (*http.Response, error) {
	query := "subtree=true&watch=true"
	if since != "" {
		query += "&since=" + url.QueryEscape(since)
	}
	return c.watch(ctx, path, query)
}

// GetSubtree reads the inherited view of every chamber at and below path
// (GET /v1/chambers/<path>?subtree=true; see docs/design/subtree.md). The
// caller must close the returned response body. Servers gzip subtree
// reads, which the transport decompresses as the body is read.
func (c *HttpClient) GetSubtree(ctx context.Context, path string) (*http.Response, error) {
	req, err := c.NewRequest(ctx, http.MethodGet, path, nil)
	if err != nil {
		return nil, err
	}
	req.URL.RawQuery = "subtree=true"
	return c.Do(req)
}

// watch opens a server-sent-events stream of the chamber at path, asking
// with query.
func (c *HttpClient) watch(ctx context.Context, path string, query string) (*http.Response, error) {
	logger := logging.Ctx(ctx)
	logger.DebugCtx(ctx).Str("path", path).Str("query", query).Msg("opening chamber watch stream")

	req, err := c.NewRequest(ctx, http.MethodGet, path, nil)
	if err != nil {
		return nil, err
	}
	req.URL.RawQuery = query
	req.Header.Set("Accept", "text/event-stream")
	c.prepare(req)
	c.propagator.Inject(ctx, propagation.HeaderCarrier(req.Header))
	return c.streaming.Do(req)
}

// NewRequest returns a request for the chamber at path, which names the
// chamber as the server does ("/prod/tenants/"), unescaped. Each segment is
// escaped here, so a chamber whose name holds "%", "?", "#", or a space is
// the one addressed, rather than another chamber (or none). A query belongs
// in the returned request's URL.RawQuery, not in path.
func (c *HttpClient) NewRequest(ctx context.Context, method string, path string, body io.Reader) (*http.Request, error) {
	return c.NewAPIRequest(ctx, method, chamberAPIPath(path), body)
}

// chamberAPIPath returns the server path of the chamber at path, escaped for
// a URL: "prod/x?y/" becomes "/v1/chambers/prod/x%3Fy/".
func chamberAPIPath(path string) string {
	u := url.URL{Path: "/v1/chambers/" + strings.TrimPrefix(path, "/")}
	return u.EscapedPath()
}

// NewAPIRequest returns a request for apiPath, a path on the server such as
// "/v1/keys", already escaped for a URL (see url.PathEscape).
func (c *HttpClient) NewAPIRequest(ctx context.Context, method string, apiPath string, body io.Reader) (*http.Request, error) {
	logger := logging.Ctx(ctx)
	logger.DebugCtx(ctx).Str("method", method).Str("path", apiPath).Msg("creating a new request")
	return http.NewRequestWithContext(ctx, method, c.address.Scheme+"://"+c.address.Host+"/"+strings.TrimPrefix(apiPath, "/"), body)
}

// Do sends r within the client's timeout, adding what every request of the
// client carries (see [HttpClient]) and the trace context of r's context.
// The caller must close the returned response body.
func (c *HttpClient) Do(r *http.Request) (*http.Response, error) {
	ctx, span := c.tracer.Start(r.Context(), "client Do", trace.WithAttributes(attribute.String("realm.client.path", r.URL.Path), attribute.String("realm.client.method", r.Method), attribute.String("realm.client.host", r.URL.Host)))
	defer span.End()

	logger := logging.Ctx(ctx)
	logger.DebugCtx(ctx).Str("method", r.Method).Str("path", r.URL.Path).Str("host", r.URL.Host).Msg("executing request")

	c.prepare(r)
	c.propagator.Inject(ctx, propagation.HeaderCarrier(r.Header))
	return c.underlying.Do(r)
}

// onBehalfOfKey is the context key of the user WithOnBehalfOf names.
type onBehalfOfKey struct{}

// WithOnBehalfOf returns a copy of ctx with which the client's requests name
// user as the one they are made for: each request made with it carries user
// in the X-Realm-On-Behalf-Of header (api.OnBehalfOfHeader), unless the
// request sets that header itself. Calling it again on the returned context
// names another user in place of the first.
//
// The server records the user in the history of each chamber a write (POST,
// PATCH, or DELETE of a chamber) changes, beside the key that made it, as
// the key's claim; it ignores the header on every other request. With
// authentication on, only a delegate key may send it: a write by any other
// caller is refused (403). user is sent as given, and the server trims it:
// one that is blank, longer than 256 characters, or holds control characters
// is refused (400), so a user that went missing fails the write rather than
// recording a change that names nobody (one holding a line break is never
// sent: Do returns an error). Make writes a service makes for itself
// (scheduled jobs, migrations) with a context that names no user.
//
//	ctx = client.WithOnBehalfOf(ctx, "manager@tenant.example")
//	res, err := c.PerformRequest(ctx, http.MethodPatch, "/prod/tenants/t-42/", body)
func WithOnBehalfOf(ctx context.Context, user string) context.Context {
	return context.WithValue(ctx, onBehalfOfKey{}, user)
}

// prepare adds realm's User-Agent, the user r's context names
// (WithOnBehalfOf), and the client's API key to r, unless r already carries
// them. The first time it sends the key unencrypted to a host other than this
// machine, it warns.
func (c *HttpClient) prepare(r *http.Request) {
	if r.Header.Get("User-Agent") == "" {
		r.Header.Set("User-Agent", userAgent)
	}
	if user, ok := r.Context().Value(onBehalfOfKey{}).(string); ok && r.Header.Values(api.OnBehalfOfHeader) == nil {
		r.Header.Set(api.OnBehalfOfHeader, user)
	}
	if c.token == "" || r.Header.Get("Authorization") != "" {
		return
	}
	if r.URL.Scheme == "http" && !isLoopback(r.URL.Hostname()) && c.warnedPlaintext.CompareAndSwap(false, true) {
		ctx := r.Context()
		logging.Ctx(ctx).WarnCtx(ctx).Str("host", r.URL.Host).Msg("sending the realm API key over plain http, where anyone on the network path can read it; use an https address")
	}
	r.Header.Set("Authorization", "Bearer "+c.token)
}

// isLoopback reports whether host names this machine.
func isLoopback(host string) bool {
	if host == "localhost" || strings.HasSuffix(host, ".localhost") {
		return true
	}
	ip := net.ParseIP(host)
	return ip != nil && ip.IsLoopback()
}

// PerformRequest sends a request for the chamber at path: it is
// [HttpClient.NewRequest], then [HttpClient.Do]. The caller must close the
// returned response body.
func (c *HttpClient) PerformRequest(ctx context.Context, method string, path string, body io.Reader) (*http.Response, error) {
	logger := logging.Ctx(ctx)
	logger.DebugCtx(ctx).Str("method", method).Str("path", path).Msg("performing a new request")
	req, err := c.NewRequest(ctx, method, path, body)
	if err != nil {
		return nil, err
	}
	return c.Do(req)
}
