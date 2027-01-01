// Package http serves realm over HTTP: [NewHandler] returns the server's
// handler, with the API below /v1/, the health probes, and the UI at /ui/.
package http

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"net/http"
	"os"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/NYTimes/gziphandler"
	"github.com/steviebps/realm/api"
	"github.com/steviebps/realm/auth"
	"github.com/steviebps/realm/helper/logging"
	realm "github.com/steviebps/realm/pkg"
	"github.com/steviebps/realm/pkg/storage"
	"github.com/steviebps/realm/sdk/schema"
	"github.com/steviebps/realm/webhooks"
	"go.opentelemetry.io/contrib/instrumentation/net/http/otelhttp"
	"go.opentelemetry.io/otel"
	"go.opentelemetry.io/otel/attribute"
	"go.opentelemetry.io/otel/metric"
	semconv "go.opentelemetry.io/otel/semconv/v1.45.0"
	"go.opentelemetry.io/otel/trace"
)

// DefaultHandlerTimeout is the request timeout of a handler whose config
// sets none (see [HandlerConfig.RequestTimeout]).
const DefaultHandlerTimeout = 10 * time.Second

var uiExists = true

var meter = otel.Meter("github.com/steviebps/realm")

var errorCounter, _ = meter.Int64Counter(
	"handler.error.counter",
	metric.WithDescription("Number of Error Responses."),
	metric.WithUnit("{call}"))

// HandlerConfig is what [NewHandler] builds the server's handler from. Only
// Chambers is required.
type HandlerConfig struct {
	// Chambers are the chambers the server serves (see storage.Open), and
	// the storage that holds them, which also holds history, the catalog,
	// and API keys.
	Chambers *storage.Chambers
	// RequestTimeout bounds each request that is not a watch stream. Zero
	// or less means [DefaultHandlerTimeout].
	RequestTimeout time.Duration
	// Auth enables authentication. When nil every request is allowed.
	Auth *auth.Config
	// Draining, once closed, makes GET /readyz report 503 so load balancers
	// stop routing new requests here before the server shuts down.
	Draining <-chan struct{}
	// StreamDrain ends the server's watch streams a few at a time when it
	// shuts down. Close its Start once the server stops accepting
	// connections.
	StreamDrain StreamDrain
	// MaxStreams caps the watch (SSE) streams this server holds open at once;
	// beyond it, new streams get 503 and clients retry with backoff. Zero
	// means DefaultMaxStreams.
	MaxStreams int
	// MaxSubtreeChambers caps the chambers below the root of a subtree read
	// or watch (?subtree=true), or of a write that reads them all: a
	// recursive delete, a change of constraints, or a lifted seal. A larger
	// one is refused with 413. Zero means DefaultMaxSubtreeChambers.
	MaxSubtreeChambers int
	// DisableSubtreeCompression stops gzipping subtree reads and watches
	// (?subtree=true), which are otherwise gzipped for clients that accept
	// it. Each subtree stream compresses its own copy of every event, so
	// turning it off trades bandwidth for CPU.
	DisableSubtreeCompression bool
	// ResumeStreamsFor is how long a client that reconnects to a subtree
	// stream (?subtree=true&watch=true&since=…) may go on being sent only what
	// changed meanwhile, before it is sent every view again. Zero means
	// [DefaultResumeStreamsFor], and less than zero never resumes a stream.
	// Only storage that keeps a history of its changes (see
	// [storage.Resumable]) can resume them.
	ResumeStreamsFor time.Duration
	// HostnameHeader names this server's host in the X-Realm-Hostname header
	// of every response, those to unauthenticated requests included.
	HostnameHeader bool
	// Version is the realm version of this server. A client that reconnects
	// from a server of another version, which may build views differently, is
	// sent every view.
	Version string
	// Webhooks are left a note of each change they hear, and woken by it; nil
	// for none. The caller runs them (webhooks.Webhooks.Run) once NewHandler
	// has returned.
	Webhooks *webhooks.Webhooks
}

// DefaultMaxStreams is the default cap on concurrent watch streams per server,
// sized for about 1 GiB of memory (see docs/capacity.md).
const DefaultMaxStreams = 10000

// maxRequestBody bounds every request body (evaluation has a smaller limit).
const maxRequestBody = 4 << 20

// RealmHandler returns a handler that pins rlm's current chamber snapshot to
// each request's context (see [realm.Realm.NewContext]) before h serves it,
// so that every flag read with that context sees the same chamber.
func RealmHandler(rlm *realm.Realm, h http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		req := r.WithContext(rlm.NewContext(r.Context()))
		h.ServeHTTP(w, req)
	})
}

// NewHandler returns the handler of a realm server: its routes, behind the
// request lifecycle, tracing, and, when config.Auth is set, authentication.
// It returns an error when config.Chambers is nil or [auth.New] fails for
// config.Auth.
//
// The handler logs to the logger ctx carries. On storage that reports every
// change (see [storage.ChangeFeed]), it watches the changes until ctx is
// done.
func NewHandler(ctx context.Context, config HandlerConfig) (http.Handler, error) {
	if config.Chambers == nil {
		return nil, fmt.Errorf("chambers cannot be nil")
	}
	if config.RequestTimeout <= 0 {
		config.RequestTimeout = DefaultHandlerTimeout
	}
	if config.MaxStreams <= 0 {
		config.MaxStreams = DefaultMaxStreams
	}
	if config.MaxSubtreeChambers <= 0 {
		config.MaxSubtreeChambers = DefaultMaxSubtreeChambers
	}
	if config.ResumeStreamsFor == 0 {
		config.ResumeStreamsFor = DefaultResumeStreamsFor
	}
	var authn *auth.Authenticator
	if config.Auth != nil {
		var err error
		if authn, err = auth.New(ctx, *config.Auth, config.Chambers.Store()); err != nil {
			return nil, err
		}
	}
	return handle(ctx, config, authn, newRouter(ctx, config, authn)), nil
}

// handle puts the middleware every request goes through around the routes
// of mux.
func handle(ctx context.Context, hc HandlerConfig, authn *auth.Authenticator, mux *router) http.Handler {
	logger := logging.Ctx(ctx)
	timeoutHandler := wrapWithTimeout(withCORS(evaluatePrefix, withPrincipal(authn, mux)), hc.RequestTimeout)
	// One span per request, around authentication too, so refused requests
	// are traced and measured like the rest.
	instrumented := otelhttp.NewHandler(wrapCommonHandler(timeoutHandler, hc.HostnameHeader), "realm",
		otelhttp.WithFilter(traced),
		otelhttp.WithSpanNameFormatter(func(_ string, r *http.Request) string {
			return r.Method + " " + routeOf(r.URL.Path)
		}),
	)
	return withLifecycle(instrumented, logger, hc.RequestTimeout)
}

// router is a ServeMux that remembers the patterns registered on it, so that
// tests can hold the OpenAPI document (sdk/schema/openapi.json) to the
// routes the server serves.
type router struct {
	*http.ServeMux
	patterns []string
}

func (r *router) Handle(pattern string, h http.Handler) {
	r.ServeMux.Handle(pattern, h)
	r.patterns = append(r.patterns, pattern)
}

func (r *router) HandleFunc(pattern string, h func(http.ResponseWriter, *http.Request)) {
	r.Handle(pattern, http.HandlerFunc(h))
}

// newRouter registers the server's routes, each behind the middleware handle
// puts around them all.
func newRouter(ctx context.Context, hc HandlerConfig, authn *auth.Authenticator) *router {
	mux := &router{ServeMux: http.NewServeMux()}
	brk := newBroker(hc.MaxStreams)
	brk.drain = hc.StreamDrain

	if uiExists {
		mux.Handle("/ui/", gziphandler.GzipHandler(http.StripPrefix("/ui/", uiHandler(uiFiles()))))
	} else {
		mux.Handle("/ui/", handleUIEmpty())
	}

	meta := &metaStore{strg: hc.Chambers.Store()}

	// A backend that reports every change, including other servers' writes,
	// drives the broker and the webhooks; otherwise each write announces its
	// own changes.
	announce := announcer(brk, hc.Webhooks)
	notify := func(keys ...string) { announce(storage.Revision{Keys: keys}) }
	if followChanges(ctx, hc.Chambers.Store(), announce) {
		notify = func(...string) {}
	}

	reader := newChamberReader(hc.Chambers, brk, hc.RequestTimeout)
	trees := &subtrees{chambers: hc.Chambers, views: reader.views, brk: brk, limit: hc.MaxSubtreeChambers, compress: !hc.DisableSubtreeCompression, positions: newPositions(hc)}
	mux.Handle("/v1/chambers/", handleChambers(reader, newChamberWriter(hc.Chambers, hc.Webhooks, notify, hc.MaxSubtreeChambers), brk, trees))
	mux.Handle("/v1/evaluate/", handleEvaluate(reader, brk))
	mux.Handle("/v1/history/", handleHistory(meta))
	mux.Handle("/v1/catalog", handleCatalog(meta))
	mux.Handle("/v1/catalog/", handleCatalog(meta))
	mux.Handle("/v1/auth/me", handleMe(authn))
	if authn != nil {
		mux.Handle("/v1/auth/", authn.Handler())
		keys := requireAdmin(handleKeys(authn.Keys()))
		mux.Handle("/v1/keys", keys)
		mux.Handle("/v1/keys/", keys)
		grants := requireAdmin(handleGrants(authn.Grants()))
		mux.Handle("/v1/grants", grants)
		mux.Handle("/v1/grants/", grants)
		access := requireAdmin(handleAccess(authn.AccessLog()))
		mux.Handle("/v1/access", access)
		mux.Handle("/v1/access/", access)
	}
	// Liveness for orchestrators (e.g. Kubernetes probes); deliberately not
	// traced (see traced) so frequent probes do not flood trace exports. It is
	// public (see publicPaths).
	mux.HandleFunc("GET /healthz", handleHealth)
	// Readiness: storage answers and the server is not draining. Also public
	// and untraced.
	mux.HandleFunc("GET /readyz", handleReady(hc.Chambers.Store(), hc.Draining))
	// The API's contract, and the reference page that shows it (see
	// contract.go). Public (see publicPaths).
	mux.Handle("GET "+openAPIPath, serveFile(schema.OpenAPI, "application/openapi+json"))
	mux.Handle("GET "+wireSchemaPath, serveFile(schema.Wire, "application/schema+json"))
	mux.Handle("GET "+docsPath, serveDocs())
	return mux
}

// followChanges has hear called with every change committed to strg after it
// returns, a whole revision at a time and in order, until ctx is done. When
// strg cannot tell where a revision ends (see storage.Resumable), each change
// is heard alone, without its revision. It returns false when strg does not
// report its changes (see storage.ChangeFeed).
func followChanges(ctx context.Context, strg storage.Storage, hear func(storage.Revision)) bool {
	if history, ok := storage.History(strg); ok {
		revisions := history.WatchRevisions(ctx)
		go func() {
			for r := range revisions {
				hear(r)
			}
		}()
		return true
	}
	feed, ok := storage.ChangeFeed(strg)
	if !ok {
		return false
	}
	changes := feed.Watch(ctx)
	go func() {
		for c := range changes {
			r := storage.Revision{Keys: []string{c.Key}}
			if c.Key == "/" {
				// it may also mean that the feed missed changes
				r = storage.Revision{Missed: true}
			}
			hear(r)
		}
	}()
	return true
}

// announcer returns a function that announces what a revision of the storage
// changed to brk and hooks.
func announcer(brk *broker, hooks *webhooks.Webhooks) func(storage.Revision) {
	return func(r storage.Revision) {
		if r.Missed {
			hooks.Wake("/")
		}
		hooks.Wake(r.Keys...)
		brk.Announce(r)
	}
}

// routes are the registered route prefixes, used to name spans with low
// cardinality.
var routes = []string{"/v1/chambers/", "/v1/evaluate/", "/v1/history/", "/v1/catalog", "/v1/auth/", "/v1/keys", "/v1/grants", "/v1/access", openAPIPath, wireSchemaPath, docsPath, "/ui/"}

// routeOf returns the route prefix serving path, or "other".
func routeOf(path string) string {
	for _, r := range routes {
		if strings.HasPrefix(path, r) {
			return r
		}
	}
	return "other"
}

// traced reports whether a request gets a span: probes are too frequent to be
// worth one, and a watch stream would hold one open for its whole life.
func traced(r *http.Request) bool {
	return r.URL.Path != "/healthz" && r.URL.Path != "/readyz" && !isWatchRequest(r)
}

func wrapWithTimeout(h http.Handler, t time.Duration) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		// Streaming (watch) requests are long-lived and must not be subject to
		// the per-request timeout.
		if isWatchRequest(r) {
			h.ServeHTTP(w, r)
			return
		}
		ctx := r.Context()
		var cancelFunc context.CancelFunc
		ctx, cancelFunc = context.WithTimeout(ctx, t)
		r = r.WithContext(ctx)
		h.ServeHTTP(w, r)
		cancelFunc()
	})
}

// isWatchRequest reports whether r asks to stream changes (?watch=true) with
// a request that streams: a chamber read that parseReadQuery takes as a
// stream (a GET of the inherited view or a subtree), or an evaluation
// (POST). Such requests are exempt from the request timeout, so any other
// request carrying watch=true is not one.
func isWatchRequest(r *http.Request) bool {
	if r.URL.Query().Get("watch") != "true" {
		return false
	}
	switch {
	case strings.HasPrefix(r.URL.Path, "/v1/chambers/"):
		if r.Method != http.MethodGet {
			return false
		}
		q, err := parseReadQuery(r, "")
		return err == nil && q.Watch
	case strings.HasPrefix(r.URL.Path, evaluatePrefix):
		return r.Method == http.MethodPost
	}
	return false
}

func wrapCommonHandler(next http.Handler, hostnameHeader bool) http.Handler {
	meter := otel.Meter("github.com/steviebps/realm")
	apiCounter, _ := meter.Int64Counter(
		"handler.counter",
		metric.WithDescription("Number of API calls."),
		metric.WithUnit("{call}"),
	)

	var hostname string
	if hostnameHeader {
		hostname, _ = os.Hostname() // without one, there is no header
	}
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if info := requestInfoFrom(r.Context()); info != nil {
			info.span = trace.SpanContextFromContext(r.Context())
		}
		if strings.HasPrefix(r.URL.Path, auth.CallbackPath) {
			// otelhttp records the query, which here holds the provider's
			// authorization code; setting the attribute again replaces it.
			trace.SpanFromContext(r.Context()).SetAttributes(semconv.URLQuery("REDACTED"))
		}
		apiCounter.Add(r.Context(), 1)
		h := w.Header()
		h.Set("Cache-Control", "no-store")
		h.Set("X-Content-Type-Options", "nosniff")
		h.Set("X-Frame-Options", "DENY")
		h.Set("Content-Security-Policy", "frame-ancestors 'none'")
		h.Set("Referrer-Policy", "no-referrer")
		if isAPIPath(r.URL.Path) {
			h.Set("Link", describedBy)
		}
		if r.TLS != nil {
			// served over HTTPS by realm itself: keep browsers on HTTPS
			h.Set("Strict-Transport-Security", "max-age=31536000")
		}
		if r.Body != nil {
			r.Body = http.MaxBytesReader(w, r.Body, maxRequestBody)
		}

		if hostname != "" {
			w.Header().Set("X-Realm-Hostname", hostname)
		}
		next.ServeHTTP(w, r)
	})
}

func handleChambers(reader *chamberReader, writer *chamberWriter, brk *broker, trees *subtrees) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		defer r.Body.Close()
		ctx := r.Context()
		req := buildAgentRequest(r)
		trace.SpanFromContext(ctx).SetAttributes(attribute.String("realm.server.operation", string(req.Operation)))
		fail := func(err error) { respondErr(ctx, w, err) }
		if _, err := chamberPath(r, "/v1/chambers"); err != nil {
			fail(err)
			return
		}

		p := auth.FromContext(ctx)
		var read readQuery
		var user string
		switch req.Operation {
		case GetOperation, ListOperation:
			// every read, streams and subtrees included, needs this; Read
			// checks it again, with what each read needs beyond it
			if !p.CanRead(req.Path) {
				fail(forbiddenf("not allowed to read %s", req.Path))
				return
			}
			var err error
			if read, err = parseReadQuery(r, req.Path); err != nil {
				fail(withStatus(http.StatusBadRequest, err))
				return
			}
		default:
			if !p.CanWrite(req.Path) {
				fail(forbiddenf("not allowed to change %s", req.Path))
				return
			}
			var err error
			if user, err = actingFor(r, p); err != nil {
				fail(err)
				return
			}
		}

		// Writes decode and validate their body before touching storage.
		var body realm.Chamber
		if req.Operation == PutOperation || req.Operation == PatchOperation {
			raw, err := io.ReadAll(r.Body)
			if err != nil {
				fail(bodyError(err))
				return
			}
			if len(bytes.TrimSpace(raw)) == 0 {
				fail(withStatus(http.StatusBadRequest, errors.New("request body must not be empty")))
				return
			}
			parsed, err := realm.ParseChamber(raw)
			if err != nil {
				// surface validation errors (bad types, clauses, unknown or removed fields)
				fail(withStatus(http.StatusBadRequest, fmt.Errorf("invalid chamber: %w", err)))
				return
			}
			body = *parsed
		}

		// write applies the write and responds with status on success.
		write := func(status int, recursive bool) {
			res, err := writer.Write(ctx, writeRequest{
				Path:          req.Path,
				Operation:     req.Operation,
				Body:          &body,
				Recursive:     recursive,
				Preconditions: preconditions{IfMatch: r.Header.Get("If-Match"), IfNoneMatch: r.Header.Get("If-None-Match")},
				Actor:         p.Actor(),
				OnBehalfOf:    user,
			})
			var pf *preconditionError
			switch {
			case err != nil:
				// the chamber's current ETag, so a client can reload it
				if errors.As(err, &pf) && pf.current != "" {
					w.Header().Set("ETag", pf.current)
				}
				fail(err)
			case recursive:
				handleOkJSON(ctx, w, deleteResult{Deleted: res.Deleted})
			default:
				if res.ETag != "" {
					w.Header().Set("ETag", res.ETag)
				}
				if status == http.StatusCreated {
					handleCreated(w)
				} else {
					handleNoContent(w)
				}
			}
		}

		switch req.Operation {
		case GetOperation, ListOperation:
			switch {
			// the view of the path and of every chamber below it (see
			// subtree.go)
			case read.Mode == readSubtree && read.Watch:
				trees.stream(w, r, req.Path, read.Since)
			case read.Mode == readSubtree:
				trees.serve(w, r, req.Path)
			case read.Watch:
				streamChamber(w, r, reader, brk, req.Path)
			default:
				res, err := reader.Read(ctx, p, read)
				if err != nil {
					fail(err)
					return
				}
				if res.ETag != "" {
					w.Header().Set("ETag", res.ETag)
				}
				setRevision(w, res.Revision)
				handleOkRaw(w, res.Data)
			}
			return

		case PutOperation:
			write(http.StatusCreated, false)
			return

		case PatchOperation:
			write(http.StatusOK, false)
			return

		case DeleteOperation:
			recursive, err := queryBool(r, "recursive")
			if err != nil {
				fail(err)
				return
			}
			write(http.StatusOK, recursive)
			return

		default:
			fail(errMethodNotAllowed)
		}
	})
}

// actingFor returns the user a chamber write by p, a caller CanWrite let
// write it, names as the one it is made for (api.OnBehalfOfHeader), as
// auth.ParseNamedUser accepts it, or "" when it names none. A caller that
// may not name one is refused first, as its fix is a delegate key; one that
// may must name one user, once.
func actingFor(r *http.Request, p *auth.Principal) (string, error) {
	values := r.Header.Values(api.OnBehalfOfHeader)
	switch {
	case len(values) == 0:
		return "", nil
	case !p.CanNameUser() && p.Kind == auth.KindKey:
		return "", forbiddenf("this key may not name the user it acts for; create a delegate key")
	case !p.CanNameUser():
		return "", forbiddenf("only delegate keys may name the user they act for")
	case len(values) > 1:
		return "", withStatus(http.StatusBadRequest, fmt.Errorf("%s may be sent only once", api.OnBehalfOfHeader))
	}
	user, err := auth.ParseNamedUser(values[0])
	if err != nil {
		return "", fmt.Errorf("%s: %w", api.OnBehalfOfHeader, err)
	}
	return user, nil
}

// deleteResult is the response body of a recursive delete.
type deleteResult struct {
	// Deleted lists the chambers removed, sorted.
	Deleted []string `json:"deleted"`
}

// queryBool parses the boolean query parameter name, which is false when
// absent.
func queryBool(r *http.Request, name string) (bool, error) {
	v := r.URL.Query().Get(name)
	if v == "" {
		return false, nil
	}
	b, err := strconv.ParseBool(v)
	if err != nil {
		return false, withStatus(http.StatusBadRequest, fmt.Errorf("query parameter %q must be a boolean", name))
	}
	return b, nil
}

// setRevision sets the revision header (see api.RevisionHeader), unless the
// storage does not track revisions (rev is 0).
func setRevision(w http.ResponseWriter, rev uint64) {
	if rev != 0 {
		w.Header().Set(api.RevisionHeader, strconv.FormatUint(rev, 10))
	}
}

// handleHealth reports that the server is up and serving requests.
func handleHealth(w http.ResponseWriter, _ *http.Request) {
	respondProbe(w, true, "ok")
}

// readyTimeout bounds the storage check behind GET /readyz.
const readyTimeout = 2 * time.Second

// readyCacheFor is how long a storage check answers GET /readyz: the route is
// public, so frequent probes (or anyone else) must not each reach storage.
const readyCacheFor = time.Second

// handleReady reports whether this server should receive traffic: it is not
// draining for shutdown, its storage answers a read of the root chamber, and
// a storage that reports its own health (such as a change feed) is healthy.
func handleReady(strg storage.Storage, draining <-chan struct{}) http.HandlerFunc {
	var (
		mu        sync.Mutex
		checkedAt time.Time
		lastErr   error
	)
	// check runs the storage check, or returns the last one's result while
	// it is recent; concurrent probes wait for the check under way.
	check := func(ctx context.Context) error {
		mu.Lock()
		defer mu.Unlock()
		if !checkedAt.IsZero() && time.Since(checkedAt) < readyCacheFor {
			return lastErr
		}
		ctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), readyTimeout)
		defer cancel()
		lastErr = nil
		if _, err := strg.Get(ctx, "/"); err != nil {
			var nf *storage.NotFoundError
			if !errors.As(err, &nf) {
				lastErr = fmt.Errorf("storage unavailable: %w", err)
			}
		}
		if lastErr == nil {
			if err := storage.Health(strg); err != nil {
				lastErr = fmt.Errorf("storage unhealthy: %w", err)
			}
		}
		checkedAt = time.Now()
		return lastErr
	}
	return func(w http.ResponseWriter, r *http.Request) {
		select {
		case <-draining:
			respondProbe(w, false, "draining")
			return
		default:
		}
		if err := check(r.Context()); err != nil {
			logging.Ctx(r.Context()).WarnCtx(r.Context()).Str("error", err.Error()).Msg("readiness check failed")
			// the cause can name storage internals: it is logged, not sent
			respondProbe(w, false, "storage unavailable")
			return
		}
		respondProbe(w, true, "ok")
	}
}

func handleUIEmpty() http.Handler {
	stubHTML := `
	<!DOCTYPE html>
	<html>
	<body>
	<h1>Realm UI is not available</h1>
	</body>
	</html>
	`
	return http.HandlerFunc(func(w http.ResponseWriter, req *http.Request) {
		_, _ = w.Write([]byte(stubHTML))
	})
}
