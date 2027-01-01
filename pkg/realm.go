// Package realm is realm's Go SDK, and the model of flags it shares with the
// server. A [Realm] keeps a snapshot of a chamber's flags current, by
// streaming or polling a realm server, and evaluates them in the process:
// its getters ([Realm.Bool] and the like) return the value a request's
// [EvaluationContext] receives. The model is a [Chamber] of flags, each a [Flag]: a default
// value (a [Rule]) with ordered targeting ([TargetingRule]). [ParseChamber]
// decodes a chamber strictly, as the server does for writes.
package realm

import (
	"context"
	"errors"
	"fmt"
	"io"
	"maps"
	"os"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/rs/zerolog"
	"github.com/steviebps/realm/client"
	"github.com/steviebps/realm/helper/logging"
	"github.com/steviebps/realm/internal/panics"
	"github.com/steviebps/realm/internal/retry"
	"github.com/steviebps/realm/utils"
	"go.opentelemetry.io/otel"
	"go.opentelemetry.io/otel/trace"
)

// Realm is the SDK's client. It holds a snapshot of the chamber at a path
// (or, with [WithPathTemplate], of the chambers at and below one), keeps it
// current in the background from [Realm.Start] until [Realm.Stop], and
// serves flag values from it without calling the server. Make one with
// [NewRealm]. It is safe for concurrent use.
type Realm struct {
	attributes map[string]string
	// semver caches the canonical form of the "version" attribute for the
	// views realm builds.
	semver semverCache
	// lifecycle guards running.
	lifecycle sync.Mutex
	// running is the background refresh, from Start until Stop.
	running *refreshRun
	// snap is what flag reads evaluate against: the chamber at a path, or
	// the subtree a path template picks from.
	snap snapshot
	// views are snap's views, which count its changes.
	views *viewSet
	// mu guards unsupportedSeen and failure.
	mu sync.Mutex
	// unsupportedSeen holds the flags this SDK cannot fully evaluate, as
	// logged (once each).
	unsupportedSeen map[string]struct{}
	// failure is why the latest load or stream attempt failed, unless one
	// has succeeded since; a repeated Start reports it.
	failure error

	client          *client.HttpClient
	pollingInterval time.Duration
	streaming       bool
	logger          *logging.TracedLogger
	tracer          trace.Tracer

	// refreshLog, streamDown, badEvents, and badViews keep a failure that
	// repeats from flooding the log.
	refreshLog                      refreshLog
	streamDown, badEvents, badViews retry.FailureLog
}

// RealmConfig holds the settings of a [Realm]. Only a [RealmOption] sets
// them.
type RealmConfig struct {
	client             *client.HttpClient
	path               string
	pathTemplate       *string
	applicationVersion string
	attributes         map[string]string
	// pollingInterval is how often realm will refetch the chamber from the realm server
	pollingInterval time.Duration
	// polling makes realm keep its chamber current only by polling, instead
	// of a server-sent-events stream (with polling as an automatic fallback),
	// the default
	polling bool
	logger  *logging.TracedLogger
}

const (
	// DefaultPollingInterval is used as the default polling interval for realm
	DefaultPollingInterval time.Duration = 15 * time.Minute

	// MinPollingInterval is the shortest polling interval realm uses; a
	// shorter one is raised to it.
	MinPollingInterval time.Duration = time.Second

	// DefaultStartTimeout bounded the load a repeated Start used to make.
	//
	// Deprecated: a repeated Start reports the current state without loading
	// again, so nothing uses it.
	DefaultStartTimeout = 15 * time.Second
)

type contextKey struct {
	name string
}

// pinKey is the context key of the view a Realm pinned, so that no other
// Realm reads it. It holds one pointer, so looking a pin up does not allocate.
type pinKey struct{ rlm *Realm }

var (
	// EvaluationContextKey is the context key used to associate an
	// EvaluationContext with a context so that rule retrievals can apply
	// per-subject targeting (such as percentage rollouts) consistently
	// throughout the client's request
	EvaluationContextKey = &contextKey{"realm-evaluation"}
)

// RealmOption is a setting of [NewRealm], made by one of the With
// functions.
type RealmOption interface {
	apply(RealmConfig) RealmConfig
}

type realmOptionFunc func(RealmConfig) RealmConfig

func (fn realmOptionFunc) apply(cfg RealmConfig) RealmConfig {
	return fn(cfg)
}

// WithHttpClient sets the client realm reads and watches chambers with.
// [NewRealm] requires one.
func WithHttpClient(c *client.HttpClient) RealmOption {
	return realmOptionFunc(func(rc RealmConfig) RealmConfig {
		rc.client = c
		return rc
	})
}

// WithPath sets the path of the chamber realm serves flags from, such as
// "/prod/tenants/". [NewRealm] requires either it or [WithPathTemplate], and
// refuses both, and a path with a ".." segment.
func WithPath(path string) RealmOption {
	return realmOptionFunc(func(rc RealmConfig) RealmConfig {
		rc.path = path
		return rc
	})
}

// WithPathTemplate makes realm serve many chambers at once, picking one for
// each request from its evaluation context, instead of the single chamber of
// WithPath (which it cannot be combined with). A template is a path whose
// segments may be placeholders named after attributes, such as
// "/prod/tenants/{tenantId}/{locationId}/".
//
// Realm reads (or, with WithStreaming, watches) every chamber below the
// template's root: its literal prefix up to the first placeholder
// ("/prod/tenants/"). A request gets the view of the deepest path, filling
// placeholders in order from its attributes (as targeting clauses look them
// up, "key" being EvaluationContext.Key), that has a chamber: a location
// without a chamber gets its tenant's, and a tenant without one the root's.
// Filling stops at an attribute that is missing or empty, or holds "/" or
// "..", or is ".". ChamberPath reports the path a context resolved to.
//
// NewContextWithEvaluation resolves the template once and pins the view it
// picked to the context; NewContext pins the root's view. A flag getter with
// a context that pins nothing resolves it on each call.
//
// NewRealm refuses a template that does not start with "/", or has an empty
// segment, a placeholder that is not a whole segment, or a placeholder name
// with characters other than A-Z a-z 0-9 _ - and ".". See
// docs/design/subtree.md.
func WithPathTemplate(template string) RealmOption {
	return realmOptionFunc(func(rc RealmConfig) RealmConfig {
		rc.pathTemplate = &template
		return rc
	})
}

// WithPollingInterval sets how often realm refetches the chamber: while the
// stream is down when streaming (the default), and always when polling. Zero or
// a negative interval means DefaultPollingInterval; one shorter than
// MinPollingInterval is raised to it.
func WithPollingInterval(d time.Duration) RealmOption {
	return realmOptionFunc(func(rc RealmConfig) RealmConfig {
		rc.pollingInterval = d
		return rc
	})
}

// WithVersion sets the application version, exposed to targeting clauses as
// the "version" attribute. It is shorthand for a "version" entry in
// WithAttributes and takes precedence over it.
func WithVersion(version string) RealmOption {
	return realmOptionFunc(func(rc RealmConfig) RealmConfig {
		rc.applicationVersion = version
		return rc
	})
}

// WithAttributes sets process-wide targeting attributes, such as "service",
// "environment", "region", or "buildSha". They apply to every evaluation and
// are overridden by attributes of the same name on a request's
// EvaluationContext. Repeated calls merge.
func WithAttributes(attributes map[string]string) RealmOption {
	return realmOptionFunc(func(rc RealmConfig) RealmConfig {
		merged := maps.Clone(rc.attributes)
		if merged == nil {
			merged = make(map[string]string, len(attributes))
		}
		maps.Copy(merged, attributes)
		rc.attributes = merged
		return rc
	})
}

// WithStreaming chooses how realm keeps its chamber current: over a
// server-sent-events stream (true, the default, as in the TypeScript SDK), or
// only by polling (false). Streaming, realm applies chamber changes as the
// server pushes them, reconnecting with backoff. While the stream is down (it
// has delivered nothing for a few attempts or about a minute), realm also
// polls at the polling interval; against a server that does not stream, it
// polls and tries the stream again every few minutes.
func WithStreaming(streaming bool) RealmOption {
	return realmOptionFunc(func(rc RealmConfig) RealmConfig {
		rc.polling = !streaming
		return rc
	})
}

// WithLogger sets the logger realm reports refresh failures, reconnects, and
// panics of Subscribe's functions to. By default realm writes its lines at Info
// and above to standard error, as JSON (human-readable on a terminal;
// REALM_LOG_FORMAT=json or console chooses), without changing zerolog's global
// settings; pass zerolog.Nop() to silence it. Refresh failures are logged when
// they start, at most every few minutes while they last, and when they end.
func WithLogger(logger zerolog.Logger) RealmOption {
	return realmOptionFunc(func(rc RealmConfig) RealmConfig {
		rc.logger = logging.FromZerolog(logger)
		return rc
	})
}

// NewRealm returns a new Realm struct that carries out all of the core features
func NewRealm(options ...RealmOption) (*Realm, error) {
	cfg := RealmConfig{}

	for _, opt := range options {
		cfg = opt.apply(cfg)
	}

	if cfg.client == nil {
		return nil, errors.New("client option must not be nil")
	}

	var template *pathTemplate
	switch {
	case cfg.pathTemplate != nil && cfg.path != "":
		return nil, errors.New("WithPath and WithPathTemplate cannot be combined")
	case cfg.pathTemplate != nil:
		t, err := parsePathTemplate(*cfg.pathTemplate)
		if err != nil {
			return nil, err
		}
		template = t
	case cfg.path == "":
		return nil, errors.New("path must not be empty")
	case slices.Contains(strings.Split(cfg.path, "/"), ".."):
		// The server would redirect to the path it resolves to, and so serve
		// another chamber than the one named.
		return nil, fmt.Errorf("invalid path %q: it has a \"..\" segment", cfg.path)
	}

	switch {
	case cfg.pollingInterval <= 0:
		cfg.pollingInterval = DefaultPollingInterval
	case cfg.pollingInterval < MinPollingInterval:
		cfg.pollingInterval = MinPollingInterval
	}

	attributes := maps.Clone(cfg.attributes)
	if cfg.applicationVersion != "" {
		if attributes == nil {
			attributes = make(map[string]string, 1)
		}
		// stored as given, so in/notIn/startsWith clauses see the same value
		// as server-side evaluation; semver clauses use a canonical form
		// cached by the ChamberEntry
		attributes[VersionAttribute] = cfg.applicationVersion
	}

	logger := cfg.logger
	if logger == nil {
		logger = defaultLogger()
	}

	v := attributes[VersionAttribute]
	rlm := &Realm{
		tracer:          otel.Tracer("github.com/steviebps/realm"),
		logger:          logger,
		client:          cfg.client,
		attributes:      attributes,
		semver:          semverCache{raw: v, canonical: canonicalSemver(v)},
		pollingInterval: cfg.pollingInterval,
		streaming:       !cfg.polling,
		views:           &viewSet{},
	}
	if template != nil {
		rlm.snap = &subtreeSnapshot{rlm: rlm, template: template, views: rlm.views}
	} else {
		rlm.snap = &chamberSnapshot{rlm: rlm, path: utils.CanonicalPath(cfg.path), views: rlm.views}
	}
	return rlm, nil
}

func defaultLogger() *logging.TracedLogger {
	var w io.Writer = os.Stderr
	console := zerolog.ConsoleWriter{Out: os.Stderr, TimeFormat: time.RFC3339}
	switch os.Getenv("REALM_LOG_FORMAT") {
	case "json":
	case "console":
		w = console
	default:
		if fi, err := os.Stderr.Stat(); err == nil && fi.Mode()&os.ModeCharDevice != 0 {
			w = console
		}
	}
	return newDefaultLogger(w)
}

// newDefaultLogger returns realm's default logger writing to w: Info and
// above, timestamped, and tagged as realm's, with no caller paths.
func newDefaultLogger(w io.Writer) *logging.TracedLogger {
	return logging.FromZerolog(zerolog.New(w).Level(zerolog.InfoLevel).With().Timestamp().Str("component", "realm").Logger())
}

// refreshRun is one background refresh, from Start until Stop.
type refreshRun struct {
	cancel context.CancelFunc
	// first is closed once the first load has settled, with firstErr its
	// error.
	first    chan struct{}
	firstErr error
	// done is closed once the refresh goroutine has exited.
	done chan struct{}
}

// Start loads the chamber (or, with WithPathTemplate, the subtree), then
// keeps it current in the background (streaming, or polling with
// WithStreaming(false)) until Stop.
//
// If the first load fails, Start returns its error but keeps retrying in the
// background, with backoff, so a service can start while realm is
// unreachable: until a load succeeds, flag reads return their defaults along
// with ErrChamberEmpty. Stop cancels a first load still in flight.
//
// Calling Start again while started reports the current state, as the
// TypeScript SDK's start does, without loading again: it waits for the
// first load while that is in flight; after that, it returns nil once any
// load (or the stream) has delivered, and otherwise the latest failure.
// After Stop, Start starts again, with a new first load.
func (rlm *Realm) Start() error {
	rlm.lifecycle.Lock()
	if r := rlm.running; r != nil {
		rlm.lifecycle.Unlock()
		<-r.first
		if rlm.Ready() {
			return nil
		}
		rlm.mu.Lock()
		defer rlm.mu.Unlock()
		if rlm.failure != nil {
			return rlm.failure
		}
		return r.firstErr
	}
	ctx, cancel := context.WithCancel(rlm.logger.WithContext(context.Background()))
	r := &refreshRun{cancel: cancel, first: make(chan struct{}), done: make(chan struct{})}
	rlm.running = r
	rlm.lifecycle.Unlock()

	// The first load runs in the background goroutine, so Stop can cancel it.
	go func() {
		defer close(r.done)
		err := rlm.load(ctx)
		r.firstErr = err
		close(r.first)
		if rlm.streaming {
			rlm.stream(ctx, err)
		} else {
			rlm.poll(ctx, err)
		}
		rlm.logger.InfoCtx(ctx).Msg("realm stopped")
	}()
	<-r.first
	return r.firstErr
}

// Stop stops realm, canceling any load in flight, and blocks until the
// background refresh goroutine has exited. It is safe to call more than once.
// The last snapshot stays available to flag reads, and Start starts realm
// again.
func (rlm *Realm) Stop() {
	rlm.lifecycle.Lock()
	r := rlm.running
	rlm.running = nil
	rlm.lifecycle.Unlock()
	if r != nil {
		r.cancel()
		<-r.done
	}
}

// Ready reports whether a chamber (or with WithPathTemplate, a subtree) has
// ever arrived from the server. It stays true after Stop, since flag reads
// keep serving what arrived.
func (rlm *Realm) Ready() bool {
	return rlm.snap.loaded()
}

// Subscribe calls fn after the flags realm serves change: at the first load,
// and after each change to a flag of the chamber (or with WithPathTemplate, of
// any chamber of the subtree), when flag reads already serve the new values.
// It does not call fn for a chamber sent again unchanged, nor when a schedule
// starts or ends (see ValidUntil). To miss no change, subscribe before reading
// the values fn will replace.
//
// fn runs in a goroutine of the subscription's own, one call at a time, so it
// may block, or call Stop or unsubscribe. Changes during a call lead to one
// more. A panic of fn is logged (see WithLogger) and ends only that call. The
// subscription lasts through Stop and a later Start, until unsubscribe is
// called, which does not wait for a call already under way.
func (rlm *Realm) Subscribe(fn func()) (unsubscribe func()) {
	ctx := rlm.logger.WithContext(context.Background())
	return rlm.views.listeners.add(func() {
		defer func() {
			if v := recover(); v != nil {
				panics.Log(ctx, v, "a subscriber panicked")
			}
		}()
		fn()
	})
}

// noteFailure records the outcome of a load or a stream attempt: why it
// failed, or nil when it delivered (see Start).
func (rlm *Realm) noteFailure(err error) {
	rlm.mu.Lock()
	rlm.failure = err
	rlm.mu.Unlock()
}

// snapshotVersion returns the version of the snapshot, for snapshot.fetch
// and streamHandler.answered.
func (rlm *Realm) snapshotVersion() uint64 {
	return rlm.views.currentVersion()
}

// refreshedAt returns when the snapshot last changed, or the zero time if it
// never did.
func (rlm *Realm) refreshedAt() time.Time {
	return rlm.views.refreshedAt()
}

// pick returns the view flag reads with ec use (see snapshot.pick).
func (rlm *Realm) pick(ec EvaluationContext) *ChamberEntry {
	return rlm.snap.pick(ec)
}

// pinned returns the view NewContext pins (see snapshot.pinned).
func (rlm *Realm) pinned() *ChamberEntry {
	return rlm.snap.pinned()
}

// chamberFromContext returns the view pinned to ctx or, when it pins none,
// the current chamber, or with a template the view the context's
// EvaluationContext resolves to.
func (rlm *Realm) chamberFromContext(ctx context.Context) *ChamberEntry {
	c, _ := rlm.read(ctx)
	return c
}

// read returns the view flag reads with ctx use (see chamberFromContext),
// and ctx's EvaluationContext.
func (rlm *Realm) read(ctx context.Context) (*ChamberEntry, EvaluationContext) {
	ec := evaluationFromContext(ctx)
	if c, _ := ctx.Value(pinKey{rlm}).(*ChamberEntry); c != nil {
		return c, ec
	}
	return rlm.pick(ec), ec
}

// NewContext pins the current chamber snapshot to ctx, so every flag read
// from this Realm with the returned context sees the same chamber. With
// WithPathTemplate, it pins the view of the template's root.
//
// A context holds a pin for each Realm that made one, and no Realm reads
// another's.
func (rlm *Realm) NewContext(ctx context.Context) context.Context {
	return context.WithValue(ctx, pinKey{rlm}, rlm.pinned())
}

// ChamberPath returns the path of the chamber flag reads with ctx use: with
// WithPathTemplate, the path of the view pinned to ctx (see
// NewContextWithEvaluation) or that its evaluation context resolves to, and
// otherwise the canonical form of the path given to WithPath ("prod/x" →
// "/prod/x/"). It is "" when there is no chamber
// (before the first load, say), when flag reads return ErrChamberEmpty.
//
// A placeholder filled from a mistyped or missing attribute falls back to a
// shallower chamber silently; ChamberPath shows where a request landed.
func (rlm *Realm) ChamberPath(ctx context.Context) string {
	if c := rlm.chamberFromContext(ctx); c != nil {
		return c.path
	}
	return ""
}

// Revision returns the server's storage revision of the chamber snapshot
// pinned to ctx (see NewContext), or of the current snapshot when ctx has
// none, so a service can record which configuration a request ran under (on
// its spans or logs, say). It is the highest revision among the chamber and
// the parents its inherited view merges, so it changes whenever any of them
// does. With WithPathTemplate, it is the revision of the view pinned to ctx,
// or that its evaluation context resolves to.
//
// It is 0 before a chamber has loaded, and when the server does not report
// revisions: only servers on transactional storage (such as postgres, etcd,
// or boltdb) do. Revisions identify a version of the chamber rather than
// order versions: deleting a parent chamber can lower it.
func (rlm *Realm) Revision(ctx context.Context) uint64 {
	c := rlm.chamberFromContext(ctx)
	if c == nil {
		return 0
	}
	return c.revision
}

// ValidUntil returns the next time a schedule starts or ends in the chamber
// flag reads with ctx use, or the zero time when none is due, so that an
// application can cache what it builds from flags until then. Call it before
// reading the flags: called after, it misses a change that came between, and
// the cache would keep the old values. Pin a chamber to ctx first (see
// NewContext), or a chamber that arrives between the two brings schedules it
// did not count.
//
// It counts every flag of the chamber, also those whose rules do not match
// ctx's EvaluationContext, so values may be the same after it. They may also
// change before it, when someone changes a flag. When there is no chamber
// (before the first load, say), it is the current time: flag reads return
// ErrChamberEmpty and the caller's defaults, which are not worth keeping.
func (rlm *Realm) ValidUntil(ctx context.Context) time.Time {
	c := rlm.chamberFromContext(ctx)
	if c == nil {
		return time.Now()
	}
	return nextScheduleChange(c.rules, time.Now())
}

// NewContextWithEvaluation pins the current chamber snapshot (like NewContext)
// and additionally associates the provided EvaluationContext with the context.
// Flag retrievals performed with the returned context apply targeting rules
// against the context's Key and Attributes (merged over WithAttributes).
//
// With WithPathTemplate, it pins the view ec resolves to instead, so flag
// reads with the returned context do not resolve the template again. Before
// the first load there is none to pin, and each read resolves it.
//
// The EvaluationContext is the context's, for every Realm that reads with it;
// the pin is this Realm's (see NewContext).
func (rlm *Realm) NewContextWithEvaluation(ctx context.Context, ec EvaluationContext) context.Context {
	ctx = context.WithValue(ctx, pinKey{rlm}, rlm.pick(ec))
	return context.WithValue(ctx, EvaluationContextKey, ec)
}

// evaluationFromContext returns the EvaluationContext associated with ctx, or
// the zero EvaluationContext (no targeting) when none is present.
func evaluationFromContext(ctx context.Context) EvaluationContext {
	ec, ok := ctx.Value(EvaluationContextKey).(EvaluationContext)
	if !ok {
		return EvaluationContext{}
	}
	return ec
}

// Bool retrieves a bool by the key of the rule.
// Returns the default value if it does not exist and an error if the chamber is empty or could not be converted
//
// A value served (not defaultValue) is counted in realm.flag.evaluations
// and, when ctx carries a span that records, set on it: realm.rule.<flag>
// names the rule that served it, as the counter does, and for a boolean or
// number flag, realm.flag.<flag> holds the value. <flag> is the key with
// every character outside A-Z, a-z, 0-9, and _ replaced by _ (see
// docs/design/monitoring.md). Nothing from ctx's EvaluationContext is set.
func (rlm *Realm) Bool(ctx context.Context, ruleKey string, defaultValue bool) (bool, error) {
	c, ec := rlm.read(ctx)
	if c == nil {
		return defaultValue, ErrChamberEmpty
	}
	return entryValue(c, trace.SpanFromContext(ctx), ruleKey, ec, defaultValue)
}

// String retrieves a string by the key of the rule.
// Returns the default value if it does not exist and an error if the chamber is empty or could not be converted
//
// A value served (not defaultValue) is recorded as Bool records one.
func (rlm *Realm) String(ctx context.Context, ruleKey string, defaultValue string) (string, error) {
	c, ec := rlm.read(ctx)
	if c == nil {
		return defaultValue, ErrChamberEmpty
	}
	return entryValue(c, trace.SpanFromContext(ctx), ruleKey, ec, defaultValue)
}

// Float64 retrieves a float64 by the key of the rule.
// Returns the default value if it does not exist and an error if the chamber is empty or could not be converted
//
// A value served (not defaultValue) is recorded as Bool records one.
func (rlm *Realm) Float64(ctx context.Context, ruleKey string, defaultValue float64) (float64, error) {
	c, ec := rlm.read(ctx)
	if c == nil {
		return defaultValue, ErrChamberEmpty
	}
	return entryValue(c, trace.SpanFromContext(ctx), ruleKey, ec, defaultValue)
}

// CustomValue retrieves an arbitrary value by the key of the rule
// and unmarshals the value into the custom value v
//
// A value served (unmarshaled into v) is recorded as Bool records one.
func (rlm *Realm) CustomValue(ctx context.Context, ruleKey string, v any) error {
	c, ec := rlm.read(ctx)
	if c == nil {
		return ErrChamberEmpty
	}
	err := c.customValueFor(trace.SpanFromContext(ctx), ruleKey, ec, v)
	if err != nil {
		return fmt.Errorf("could not convert custom rule %q: %w", ruleKey, err)
	}
	return nil
}
