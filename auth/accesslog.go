package auth

import (
	"context"
	"crypto/ecdsa"
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"slices"
	"strconv"
	"strings"
	"sync/atomic"
	"time"

	"github.com/steviebps/realm/helper/logging"
	"github.com/steviebps/realm/internal/panics"
	"github.com/steviebps/realm/pkg/storage"
	"go.opentelemetry.io/otel"
	"go.opentelemetry.io/otel/attribute"
	"go.opentelemetry.io/otel/metric"
	"golang.org/x/sync/errgroup"
	"golang.org/x/sync/semaphore"
)

// The access log records every change to who may do what: an API key
// created or revoked, a grant stored or removed, a config loaded. It is
// append-only: each entry is stored under its own key (entryKey), holds the
// hash of the entry before it and a signature, with the key realm derives
// from auth.secret, so that someone who can only write the storage cannot
// add to the log, and a server notices a changed or missing entry when it
// applies it. They can still put back an older copy of the log, and change
// entries that no server applies any more, which Entries does not check.
// realm's API keys and stored grants are what the log says: the state its
// entries build, from the newest checkpoint on. See docs/design/auth.md, "The
// access log".

// accessKey is the log's head (logHead), beneath realm's reserved metadata
// prefix; each entry is stored below it.
const accessKey = storage.ReservedPrefix + "access/"

// entryKey is where the entry numbered seq is stored.
func entryKey(seq uint64) string {
	return accessKey + strconv.FormatUint(seq, 10) + "/"
}

// checkpointEvery is how many entries may follow a checkpoint before realm
// writes another, so that a server starts from one rather than from the
// first entry. A variable for tests.
var checkpointEvery uint64 = 100

// EntryKind says what an entry of the access log records.
type EntryKind string

// The kinds of entry. What each records is in the fields of [Entry] that
// name it.
const (
	EntryKeyCreated   EntryKind = "keyCreated"
	EntryKeyRevoked   EntryKind = "keyRevoked"
	EntryConfigLoaded EntryKind = "configLoaded"
	EntryGrantAdded   EntryKind = "grantAdded"
	EntryGrantRemoved EntryKind = "grantRemoved"
	EntryCheckpoint   EntryKind = "checkpoint"
	// EntryMissing and EntryUnreadable stand, in a page of the log, for an
	// entry that is not stored, or that cannot be read.
	EntryMissing    EntryKind = "missing"
	EntryUnreadable EntryKind = "unreadable"
)

// Why a checkpoint was written.
const (
	// CheckpointPeriodic follows checkpointEvery entries.
	CheckpointPeriodic = "periodic"
	// CheckpointRotated adopts, once an admin has confirmed them
	// (AccessLog.Confirm), the entries a fallback key signed, so that the
	// fallback secret can be removed.
	CheckpointRotated = "rotated"
	// CheckpointRepaired holds the state as of the last good entry, after
	// entries failed their checks.
	CheckpointRepaired = "repaired"
)

// The actors of entries realm writes itself, and of a config loaded.
const (
	actorRealm  = "realm"
	actorConfig = "config"
)

// Entry is an entry of the access log.
type Entry struct {
	Seq  uint64    `json:"seq"`
	Time time.Time `json:"time"`
	// Actor is who made the change, as chamber history names it: "config"
	// for a config loaded, and "realm" for what realm does by itself.
	Actor string    `json:"actor"`
	Kind  EntryKind `json:"kind"`
	// Prev is the hash of the entry before (hashBody); "" for the first.
	Prev string `json:"prev,omitempty"`
	// SignedBy is the fingerprint of the key that signed the entry.
	SignedBy string `json:"signedBy,omitempty"`

	// Key is the key created or revoked (keyCreated, keyRevoked).
	Key *Key `json:"key,omitempty"`
	// Grant is the grant added or removed (grantAdded, grantRemoved).
	Grant *StoredGrant `json:"grant,omitempty"`
	// Config holds the access settings of a config loaded (configLoaded).
	Config *AccessSettings `json:"config,omitempty"`
	// Reason says why a checkpoint was written (Checkpoint…).
	Reason string `json:"reason,omitempty"`
	// State is everything the log says as of a checkpoint.
	State *AccessState `json:"state,omitempty"`
	// Discarded lists the entries a checkpoint leaves out, because they
	// failed their checks.
	Discarded []uint64 `json:"discarded,omitempty"`
}

// AccessState is what the access log says, as of an entry.
type AccessState struct {
	// Keys are the API keys, by ID, with their hashes.
	Keys map[string]Key `json:"keys"`
	// Grants are the stored grants, by ID.
	Grants map[string]StoredGrant `json:"grants,omitempty"`
	// Config is the hash of the access settings of the last config the
	// log recorded (AccessSettings.hash).
	Config string `json:"config,omitempty"`
}

// AccessSettings are the settings of a config that decide access, as the
// access log records them. They never hold a secret.
type AccessSettings struct {
	Access    GrantSettings      `json:"access"`
	Providers []ProviderSettings `json:"providers,omitempty"`
	// AdminKeys are the fingerprints of the admin keys, in the config's
	// order.
	AdminKeys []string `json:"adminKeys,omitempty"`
	// SigningKey and FallbackSigningKeys are the fingerprints (keyID) of
	// the signing keys derived from auth.secret and auth.fallbackSecrets.
	SigningKey          string   `json:"signingKey"`
	FallbackSigningKeys []string `json:"fallbackSigningKeys,omitempty"`
}

// GrantSettings are the grants of a config, by role.
type GrantSettings struct {
	Admins  []Grant `json:"admins,omitempty"`
	Editors []Grant `json:"editors,omitempty"`
	Viewers []Grant `json:"viewers,omitempty"`
}

// ProviderSettings are the settings of a sign-in provider that decide who
// it signs in, and as whom.
type ProviderSettings struct {
	Name                 string   `json:"name"`
	Type                 string   `json:"type"`
	Issuer               string   `json:"issuer,omitempty"`
	HostedDomains        []string `json:"hostedDomains,omitempty"`
	AuthoritativeDomains []string `json:"authoritativeDomains,omitempty"`
	GroupsClaim          string   `json:"groupsClaim,omitempty"`
}

// logHead is stored at accessKey: the newest entry, and the newest
// checkpoint, which a server starting reads from. It is not signed: the
// entries are.
type logHead struct {
	Seq        uint64 `json:"seq"`
	Hash       string `json:"hash"`
	Checkpoint uint64 `json:"checkpoint,omitempty"`
}

const (
	// problemSignature: an entry is unsigned, or not signed by a key realm
	// knows, or its signature fails.
	problemSignature = "signature"
	// problemChain: an entry is missing, cannot be read, is out of place,
	// or does not follow the one before it, or the log does not end at the
	// entry its head names.
	problemChain = "chain"
	// problemRollback: storage holds an older log than this server read.
	problemRollback = "rollback"
)

// LogProblem is why a server ignores entries of the access log.
type LogProblem struct {
	// Reason is "signature", "chain", or "rollback".
	Reason string `json:"reason"`
	// Seq is the entry that failed its checks, or the one after the newest
	// when only the log's head did; for a rollback, the newest entry this
	// server had read.
	Seq     uint64 `json:"seq"`
	Message string `json:"message"`
}

var (
	// ErrAccessChangesRefused wraps why access changes are refused: the
	// access log failed its checks.
	ErrAccessChangesRefused = errors.New("access changes are refused")
	// ErrNothingToRepair is returned by a repair of a log that passes its
	// checks.
	ErrNothingToRepair = errors.New("the access log has nothing to repair")
	// ErrNothingToConfirm is returned by a confirmation when no entry
	// since the newest checkpoint was signed by a fallback key.
	ErrNothingToConfirm = errors.New("the access log has nothing to confirm: no entry since the newest checkpoint was signed by a fallback key")
)

// AccessLog is a server's view of the access log: the state as of the last
// good entry, kept current from storage.
type AccessLog struct {
	strg storage.Storage
	// signer signs what this server writes: the key derived from
	// auth.secret.
	signer *logSigner
	// verifiers are the public keys entries may be signed with, by keyID:
	// those derived from auth.secret and auth.fallbackSecrets.
	verifiers map[string]*ecdsa.PublicKey
	// failures counts realm.access.log.failures.
	failures metric.Int64Counter

	// mu lets one refresh or write at a time change view.
	mu *semaphore.Weighted
	// view is what this server knows; immutable once stored.
	view atomic.Pointer[accessView]
	// failed is the last read of refreshIfOlder that failed, so that it is
	// not tried again at once.
	failed atomic.Pointer[readFailure]
}

// logReadTimeout bounds the read of the log that requests share (see
// refreshIfOlder).
const logReadTimeout = 10 * time.Second

// readFailure is a read of the log that failed, and when.
type readFailure struct {
	at  time.Time
	err error
}

// accessView is what one server knows of the access log.
type accessView struct {
	state AccessState
	// seq and hash are the last entry applied (0 and "" before the first).
	seq  uint64
	hash string
	// time is when the last entry applied was written.
	time time.Time
	// checkpoint is the newest checkpoint applied.
	checkpoint uint64
	// foreign reports that an entry applied since the newest checkpoint,
	// or that checkpoint, was signed by a key other than the signing key: a
	// fallback key, whose entries wait for an admin to confirm them.
	foreign bool
	// problem is why the entries after seq are ignored, or nil.
	problem *LogProblem
	// passedWith is the head advance last looked past problem with, for a
	// rollback (replaced) and for a checkpoint (passFailures): that can read
	// many entries, so it looks once for each head.
	passedWith logHead
	// end is where the log ends when problem is set, as passFailures found it:
	// at the newest entry stored, or a little after, where the head says so.
	end      logHead
	loadedAt time.Time
	// grants are the state's stored grants, highest role first, as roles
	// are worked out from them; set when the view is stored.
	grants []roleGrant
}

// stale reports whether v was read longer ago than keyCacheTTL: too long
// for the stored grants it holds to count, or for a key it holds to keep
// working without a read.
func (v *accessView) stale() bool {
	return time.Since(v.loadedAt) >= keyCacheTTL
}

func emptyView() *accessView {
	return &accessView{state: AccessState{Keys: map[string]Key{}, Grants: map[string]StoredGrant{}}}
}

func (v *accessView) clone() *accessView {
	n := *v
	n.state = v.state.clone()
	return &n
}

// apply changes v by the entry e, whose hash is hash, which passed its
// checks; current is the signing key's keyID. Entries of a kind this
// version does not know change nothing but the position.
func (v *accessView) apply(e *Entry, hash, current string) {
	v.seq, v.hash, v.time = e.Seq, hash, e.Time
	switch e.Kind {
	case EntryKeyCreated:
		if e.Key != nil {
			v.state.Keys[e.Key.ID] = *e.Key
		}
	case EntryKeyRevoked:
		if e.Key != nil {
			delete(v.state.Keys, e.Key.ID)
		}
	case EntryGrantAdded:
		if e.Grant != nil {
			v.state.Grants[e.Grant.ID] = *e.Grant
		}
	case EntryGrantRemoved:
		if e.Grant != nil {
			delete(v.state.Grants, e.Grant.ID)
		}
	case EntryConfigLoaded:
		if e.Config != nil {
			v.state.Config = e.Config.hash()
		}
	case EntryCheckpoint:
		v.state = e.State.clone()
		v.checkpoint, v.foreign, v.problem = e.Seq, false, nil
	}
	if e.SignedBy != current {
		v.foreign = true
	}
}

func (st *AccessState) clone() AccessState {
	keys := maps.Clone(st.Keys)
	if keys == nil {
		keys = map[string]Key{}
	}
	grants := maps.Clone(st.Grants)
	if grants == nil {
		grants = map[string]StoredGrant{}
	}
	return AccessState{Keys: keys, Grants: grants, Config: st.Config}
}

// hash identifies the settings, so a server records a config only when
// they changed.
func (s *AccessSettings) hash() string {
	b, err := json.Marshal(s)
	if err != nil {
		panic(err) // plain data: it always marshals
	}
	return hashBody(b)
}

// newAccessLog returns the access log in strg, signed by signer and checked
// with verifiers. It reads nothing until it is used.
func newAccessLog(strg storage.Storage, signer *logSigner, verifiers map[string]*ecdsa.PublicKey) *AccessLog {
	l := &AccessLog{strg: strg, signer: signer, verifiers: verifiers, mu: semaphore.NewWeighted(1)}
	l.failures, _ = otel.Meter("github.com/steviebps/realm").Int64Counter("realm.access.log.failures",
		metric.WithDescription("Entries of the access log that failed their checks, and rollbacks of it, by reason"),
		metric.WithUnit("{failure}"))
	l.view.Store(emptyView())
	return l
}

// openAccessLog opens the access log in strg as a server starting with cfg
// does: it reads the log, and records cfg's access settings if they
// changed. A log that fails its checks does not stop the server: it uses
// the state as of the last good entry, and records nothing until an admin
// repairs it. Entries a fallback key signed wait for an admin to confirm
// them (Confirm): a server never adopts them by itself.
func openAccessLog(ctx context.Context, strg storage.Storage, cfg *Config) (*AccessLog, error) {
	ctx, span := otel.Tracer("github.com/steviebps/realm").Start(ctx, "auth openAccessLog")
	defer span.End()
	l := newAccessLog(strg, cfg.keys.signer, cfg.verifiers)
	if err := l.refresh(ctx); err != nil {
		return nil, err
	}
	if p := l.Problem(); p != nil {
		logging.Ctx(ctx).WarnCtx(ctx).Msg("not recording this config's access settings in the access log, which failed its checks: " + p.Message)
		return l, nil
	}
	settings := cfg.accessSettings()
	_, err := l.write(ctx, func(v *accessView, _ *logHead) (*Entry, error) {
		if v.problem != nil || v.state.Config == settings.hash() {
			return nil, nil
		}
		return &Entry{Actor: actorConfig, Kind: EntryConfigLoaded, Config: settings}, nil
	})
	if err != nil {
		return nil, err
	}
	return l, nil
}

// seqsAfter lists the entries after seq up to head's newest.
func seqsAfter(seq uint64, head *logHead) []uint64 {
	var out []uint64
	for s := seq + 1; head != nil && s <= head.Seq; s++ {
		out = append(out, s)
	}
	return out
}

// Problem returns why this server ignores entries of the log, or nil.
func (l *AccessLog) Problem() *LogProblem {
	return l.view.Load().problem
}

// CurrentProblem is Problem as of a read of the log at most a few seconds
// old: it reads the log again when this server last did longer ago, unless
// a request is reading or writing it at that moment. A failed read is
// logged, and the problem seen last returned; the next read waits as long.
func (l *AccessLog) CurrentProblem(ctx context.Context) *LogProblem {
	return l.recent(ctx, false).problem
}

// recent returns this server's view, read again first when it is older
// than keyRefreshInterval, unless a read failed less than
// keyRefreshInterval ago. While a request is reading or writing the log,
// it returns the view as it is, unless wait is set or the view is stale,
// when it waits for that request. A failed read is logged, and the view
// returned as it is.
func (l *AccessLog) recent(ctx context.Context, wait bool) *accessView {
	if f := l.failed.Load(); f == nil || time.Since(f.at) >= keyRefreshInterval {
		if _, err := l.refreshIfOlder(ctx, keyRefreshInterval, wait || l.view.Load().stale()); err != nil {
			logging.Ctx(ctx).WarnCtx(ctx).Err(err).Msg("could not read the access log")
		}
	}
	return l.view.Load()
}

// storedGrants returns the stored grants that roles count, highest role
// first, as of a recent view (see recent). A sign-in waits for the read,
// as an API key this server does not know does, so that a grant just
// stored lets its user in. There are none from a stale view, when this
// server could not read the log for that long.
func (l *AccessLog) storedGrants(ctx context.Context, signIn bool) []roleGrant {
	if v := l.recent(ctx, signIn); !v.stale() {
		return v.grants
	}
	return nil
}

// refreshIfOlder returns this server's view, read again from storage first
// when it is older than maxAge. With wait, it waits (until ctx is done) for a
// read or write in progress, and reads unless that one left a view young
// enough; without, it returns the view as it is while another is in progress.
//
// A read that fails while it waits fails it too, so that requests waiting
// on failing storage do not each read it in turn. The read ends after
// logReadTimeout, not with ctx: it serves every request waiting for it, and
// its failure keeps recent from reading again for keyRefreshInterval, so a
// client that hangs up must not be able to fail it.
func (l *AccessLog) refreshIfOlder(ctx context.Context, maxAge time.Duration, wait bool) (*accessView, error) {
	return l.refreshAsked(ctx, time.Now(), maxAge, wait)
}

// refreshAsked is refreshIfOlder for a request that began at asked: a read
// that failed after asked fails it too.
func (l *AccessLog) refreshAsked(ctx context.Context, asked time.Time, maxAge time.Duration, wait bool) (*accessView, error) {
	if v := l.view.Load(); time.Since(v.loadedAt) < maxAge {
		return v, nil
	}
	// TryAcquire first: Acquire refuses even a free lock once ctx is done, and
	// this read must not depend on ctx (see refreshIfOlder)
	if !l.mu.TryAcquire(1) {
		if !wait {
			return l.view.Load(), nil
		}
		if err := l.lock(ctx); err != nil {
			return nil, err
		}
	}
	defer l.mu.Release(1)
	if v := l.view.Load(); time.Since(v.loadedAt) < maxAge {
		return v, nil
	}
	if f := l.failed.Load(); f != nil && f.at.After(asked) {
		return nil, f.err
	}
	readCtx, cancel := context.WithTimeout(context.WithoutCancel(ctx), logReadTimeout)
	defer cancel()
	if err := l.refreshLocked(readCtx); err != nil {
		l.failed.Store(&readFailure{at: time.Now(), err: err})
		return nil, err
	}
	return l.view.Load(), nil
}

// refresh brings this server's view up to date with storage.
func (l *AccessLog) refresh(ctx context.Context) error {
	if err := l.lock(ctx); err != nil {
		return err
	}
	defer l.mu.Release(1)
	return l.refreshLocked(ctx)
}

// lock takes l.mu, or returns an error when ctx is done first.
func (l *AccessLog) lock(ctx context.Context) error {
	if err := l.mu.Acquire(ctx, 1); err != nil {
		return fmt.Errorf("could not wait for another read or write of the access log: %w", err)
	}
	return nil
}

// refreshLocked is refresh, for callers that hold l.mu.
func (l *AccessLog) refreshLocked(ctx context.Context) error {
	head, err := l.readHead(ctx)
	if err != nil {
		return err
	}
	v, err := l.advance(ctx, l.view.Load(), head)
	if err != nil {
		return err
	}
	l.store(ctx, v)
	return nil
}

// readHead reads the log's head; nil when none is stored: there is no log yet,
// or its head was deleted.
func (l *AccessLog) readHead(ctx context.Context) (*logHead, error) {
	e, err := storage.GetOptional(ctx, l.strg, accessKey)
	if err != nil {
		return nil, fmt.Errorf("could not read the access log: %w", err)
	}
	if e == nil {
		return nil, nil
	}
	return decodeHead(e.Value), nil
}

// damagedHash is a hash no entry has.
const damagedHash = "damaged"

// decodeHead returns the head stored as value, or one that names no entry
// when value is not a head: a problem to repair, as any damaged head is, and
// not an error, which would keep a server from starting.
func decodeHead(value []byte) *logHead {
	head := &logHead{}
	if json.Unmarshal(value, head) != nil || head.Hash == "" {
		return &logHead{Hash: damagedHash}
	}
	return head
}

// record is an entry as stored: its body, as written and signed, its
// signature, and the entry, or nil when the body cannot be read.
type record struct {
	body  []byte
	sig   string
	entry *Entry
}

// readRecord reads the entry at seq; nil when it is missing. Its error is
// a failure to read the storage, never a fault of the entry.
func (l *AccessLog) readRecord(ctx context.Context, seq uint64) (*record, error) {
	e, err := storage.GetOptional(ctx, l.strg, entryKey(seq))
	if err != nil {
		return nil, fmt.Errorf("could not read entry %d of the access log: %w", seq, err)
	}
	if e == nil {
		return nil, nil
	}
	var raw struct {
		Body json.RawMessage `json:"body"`
		Sig  string          `json:"sig"`
	}
	r := &record{}
	if json.Unmarshal(e.Value, &raw) == nil && len(raw.Body) > 0 {
		r.body, r.sig = raw.Body, raw.Sig
		var entry Entry
		if json.Unmarshal(raw.Body, &entry) == nil {
			r.entry = &entry
		}
	}
	return r, nil
}

// recordReads is how many entries readRecords reads at once.
const recordReads = 10

// readRecords returns what readRecord reads at each of seqs.
func (l *AccessLog) readRecords(ctx context.Context, seqs []uint64) ([]*record, error) {
	records := make([]*record, len(seqs))
	var caught panics.Catcher
	defer caught.Repanic()
	g, gctx := errgroup.WithContext(ctx)
	g.SetLimit(recordReads)
	for i, seq := range seqs {
		g.Go(func() (err error) {
			defer caught.Catch(&err)
			records[i], err = l.readRecord(gctx, seq)
			return err
		})
	}
	if err := g.Wait(); err != nil {
		return nil, err
	}
	return records, nil
}

// check returns why the entry r, stored at seq, cannot follow the entry
// whose hash is prev; nil if it may.
func (l *AccessLog) check(seq uint64, prev string, r *record) *LogProblem {
	chain := func(format string, args ...any) *LogProblem {
		return &LogProblem{Reason: problemChain, Seq: seq, Message: fmt.Sprintf(format, args...)}
	}
	switch {
	case r == nil:
		return chain("entry %d is missing", seq)
	case r.entry == nil:
		return chain("entry %d cannot be read", seq)
	case r.entry.Seq != seq:
		return chain("the entry stored as entry %d says it is entry %d", seq, r.entry.Seq)
	case r.entry.Prev != prev:
		return chain("entry %d does not follow entry %d", seq, seq-1)
	case r.entry.Kind == EntryCheckpoint && r.entry.State == nil:
		return chain("checkpoint %d holds no state", seq)
	}
	signature := func(format string, args ...any) *LogProblem {
		return &LogProblem{Reason: problemSignature, Seq: seq, Message: fmt.Sprintf(format, args...)}
	}
	if r.sig == "" {
		return signature("entry %d is not signed", seq)
	}
	pub := l.verifiers[r.entry.SignedBy]
	if pub == nil {
		return signature("entry %d is signed by key %q, which is derived neither from auth.secret nor from one of auth.fallbackSecrets", seq, r.entry.SignedBy)
	}
	if !verifySig(pub, r.body, r.sig) {
		return signature("entry %d fails its signature", seq)
	}
	return nil
}

// advance returns the view that follows v when the log's head is head, nil
// when none is stored. It reads entries, but holds no lock and writes nothing.
// It stops at the first entry that fails its checks, unless a checkpoint
// follows, and keeps v when storage holds an older log than v, written to since
// or not (a rollback).
func (l *AccessLog) advance(ctx context.Context, v *accessView, head *logHead) (*accessView, error) {
	if head == nil && v.seq == 0 && v.problem == nil {
		// a new log, unless more is stored than entry 1, which a first write
		// that never finished leaves
		seqs, err := l.storedAfter(ctx, 1)
		if err != nil {
			return nil, err
		}
		if len(seqs) == 0 {
			head = &logHead{}
		} else if head, err = l.readHead(ctx); err != nil {
			// read again: another server may have begun the log since
			return nil, err
		}
	}
	if head == nil {
		head = &logHead{Hash: damagedHash}
	}
	// a server that has read no entry has nothing to compare head with
	behind := v.seq > 0 && (head.Seq < v.seq || (head.Seq == v.seq && head.Hash != v.hash))
	switch {
	case v.problem != nil && v.problem.Reason == problemRollback:
		// kept until the server restarts
		return v, nil
	case v.problem == nil && behind:
		return v.rolledBack(head, v.seq, v.hash), nil
	}
	if v.seq == 0 && head.Checkpoint > 0 {
		cp, err := l.checkpointView(ctx, head.Checkpoint)
		if err != nil {
			return nil, err
		}
		if cp != nil {
			v = cp
		}
	}
	n, err := l.replay(ctx, v, head)
	if err != nil {
		return nil, err
	}
	if n.problem != nil && n.seq == v.seq && v.passedWith != *head {
		// an entry that follows v's would have shown that v's is still there,
		// and a write in its place would have changed head
		replaced, err := l.replaced(ctx, v)
		if err != nil {
			return nil, err
		}
		if replaced {
			return v.rolledBack(head, v.seq, v.hash), nil
		}
	}
	if n.problem != nil {
		return l.passFailures(ctx, n, head)
	}
	if v.problem != nil && head.Seq < v.end.Seq {
		// the entries that failed are gone, not put right
		return n.rolledBack(head, v.end.Seq, v.end.Hash), nil
	}
	return n, nil
}

// replaced reports whether storage holds, in place of the last entry applied
// to v, another that realm signed: an older copy of the log was restored, and
// written to since. A damaged or missing entry is not one: after a repair, the
// log goes on past it.
func (l *AccessLog) replaced(ctx context.Context, v *accessView) (bool, error) {
	if v.seq == 0 {
		return false, nil
	}
	r, err := l.readRecord(ctx, v.seq)
	if err != nil || r == nil || r.entry == nil || hashBody(r.body) == v.hash {
		return false, err
	}
	return l.check(v.seq, r.entry.Prev, r) == nil, nil
}

// rolledBack returns v with the problem that storage's head is head, though
// this server had read the entry seq, whose hash is hash.
func (v *accessView) rolledBack(head *logHead, seq uint64, hash string) *accessView {
	n := *v
	n.problem = &LogProblem{Reason: problemRollback, Seq: seq, Message: fmt.Sprintf(
		"the access log in storage ends at entry %d (hash %.8s), without the entry %d (hash %.8s) that this server had read: an older copy of the log was restored, or its head was changed. "+
			"This server keeps what it had read, and refuses access changes. Once the log is as it should be, restart every server", head.Seq, head.Hash, seq, hash)}
	return &n
}

// replay returns v with the entries after it, up to head's newest,
// applied; v itself when there are none. It stops at the first entry that
// fails its checks, and records why. A problem of v's is checked again: what
// failed, an entry or the head, may have been put right since.
//
// When head's hash is not its entry's, head is at fault: it is not signed,
// and the entries are. That is a problem too, but every entry that passes
// its checks still counts, those after head's newest included, so that the
// damage undoes no revocation. An entry after the one a sound head names
// does not count: its write never finished.
func (l *AccessLog) replay(ctx context.Context, v *accessView, head *logHead) (*accessView, error) {
	if v.problem == nil && head.Seq == v.seq && head.Hash == v.hash {
		return v, nil
	}
	n := v.clone()
	n.problem = nil
	for n.seq != head.Seq || n.hash != head.Hash {
		seq := n.seq + 1
		r, err := l.readRecord(ctx, seq)
		if err != nil {
			return nil, err
		}
		if p := l.check(seq, n.hash, r); p != nil {
			if seq > head.Seq && r == nil {
				p = &LogProblem{Reason: problemChain, Seq: seq, Message: fmt.Sprintf(
					"the access log's head does not name entry %d, the newest that passes its checks", n.seq)}
			}
			n.problem = p
			return n, nil
		}
		n.apply(r.entry, hashBody(r.body), l.signer.id)
	}
	return n, nil
}

// passFailures returns the view that a checkpoint after v, whose problem
// stopped it, and the entries after that one give: a repair writes one, as does
// the confirmation of a new secret's entries. Without one, it is v.
//
// The checkpoint is the one head names. But head is not signed, so when that
// does not get past every failure, it is looked for among the newest entries
// stored, maxPassed at most. One older than the last good entry before it does
// not count: a backup restored over a newer log leaves signed entries behind.
func (l *AccessLog) passFailures(ctx context.Context, v *accessView, head *logHead) (*accessView, error) {
	if head.Checkpoint > v.seq+1 {
		cp, err := l.checkpointView(ctx, head.Checkpoint)
		if err != nil {
			return nil, err
		}
		if cp != nil && !cp.time.Before(v.time) {
			if v, err = l.replay(ctx, cp, head); err != nil || v.problem == nil {
				return v, err
			}
		}
	}
	if v.passedWith == *head {
		return v, nil
	}
	seqs, err := l.storedAfter(ctx, v.seq)
	if err != nil {
		return nil, err
	}
	named, err := l.readRecord(ctx, head.Seq)
	if err != nil {
		return nil, err
	}
	if named != nil && hashBody(named.body) == head.Hash {
		// as in replay, no entry after the one a sound head names counts
		seqs = slices.DeleteFunc(seqs, func(seq uint64) bool { return seq > head.Seq })
	}
	seqs = seqs[max(0, len(seqs)-int(maxPassed())):]
	records, err := l.readRecords(ctx, seqs)
	if err != nil {
		return nil, err
	}
	n := v.clone()
	n.passedWith, n.end = *head, logHead{Seq: v.seq, Hash: v.hash}
	for i, seq := range seqs {
		r := records[i]
		follows := seq == n.seq+1 && l.check(seq, n.hash, r) == nil
		if follows || (l.isCheckpoint(seq, r) && !r.entry.Time.Before(n.time)) {
			n.apply(r.entry, hashBody(r.body), l.signer.id)
		}
		if r != nil {
			n.end = logHead{Seq: seq, Hash: hashBody(r.body)}
		}
	}
	if head.Seq >= n.end.Seq && head.Seq-n.end.Seq <= maxPassed() {
		// the entries it names after the newest stored were deleted
		n.end = *head
	}
	return l.replay(ctx, n, head)
}

// maxPassed is the most entries passFailures reads, and the most that may be
// missing in a row: entries are numbered one by one, so a number further past
// the one before it is not the log's.
func maxPassed() uint64 { return 10 * checkpointEvery }

// storedAfter lists the entries stored after the entry seq, in order, up to the
// first number that is not the log's (see maxPassed).
func (l *AccessLog) storedAfter(ctx context.Context, seq uint64) ([]uint64, error) {
	names, err := l.strg.List(ctx, accessKey)
	if err != nil {
		return nil, fmt.Errorf("could not list the access log: %w", err)
	}
	var seqs []uint64
	for _, name := range names {
		// any other name is the head's, or not realm's
		if n, err := strconv.ParseUint(strings.TrimSuffix(name, "/"), 10, 64); err == nil && n > seq {
			seqs = append(seqs, n)
		}
	}
	slices.Sort(seqs)
	for i, n := range seqs {
		if n-seq > maxPassed() {
			return seqs[:i], nil
		}
		seq = n
	}
	return seqs, nil
}

// checkpointView returns the view the checkpoint at seq gives, or nil when
// the entry there is not a checkpoint that passes its checks.
func (l *AccessLog) checkpointView(ctx context.Context, seq uint64) (*accessView, error) {
	r, err := l.readRecord(ctx, seq)
	if err != nil || !l.isCheckpoint(seq, r) {
		return nil, err
	}
	v := emptyView()
	v.apply(r.entry, hashBody(r.body), l.signer.id)
	return v, nil
}

// isCheckpoint reports whether r, stored at seq, is a checkpoint that passes
// its checks. A checkpoint stands alone, so which entry it follows is not one
// of them.
func (l *AccessLog) isCheckpoint(seq uint64, r *record) bool {
	return r != nil && r.entry != nil && r.entry.Kind == EntryCheckpoint && l.check(seq, r.entry.Prev, r) == nil
}

// store makes v this server's view, as of now, and reports a new problem
// (in the log, and realm.access.log.failures) and a new newest entry.
func (l *AccessLog) store(ctx context.Context, v *accessView) {
	n := *v
	n.loadedAt = time.Now()
	if n.problem == nil {
		n.passedWith, n.end = logHead{}, logHead{}
	}
	// the same entry gives the same state
	switch old := l.view.Load(); {
	case old.seq == n.seq && old.hash == n.hash:
		n.grants = old.grants
	default:
		n.grants = roleGrantsOf(n.state.Grants)
	}
	old := l.view.Swap(&n)
	if p := n.problem; p != nil && (old.problem == nil || *old.problem != *p) {
		l.failures.Add(ctx, 1, metric.WithAttributes(attribute.String("reason", p.Reason)))
		logging.Ctx(ctx).ErrorCtx(ctx).Str("reason", p.Reason).Uint64("seq", p.Seq).
			Msg("the access log failed its checks, so access changes are refused: " + p.Message)
	}
	if n.seq != old.seq || n.hash != old.hash {
		logging.Ctx(ctx).InfoCtx(ctx).Uint64("seq", n.seq).Str("hash", n.hash).Msg("access log")
	}
}

// write appends, in one storage.Update with the log's head, the entry build
// returns from the current view, makes the view after it this server's, and
// returns the entry. build returns a nil entry to write nothing, or an error
// to refuse.
func (l *AccessLog) write(ctx context.Context, build func(*accessView, *logHead) (*Entry, error)) (*Entry, error) {
	if err := l.lock(ctx); err != nil {
		return nil, err
	}
	defer l.mu.Release(1)
	var loaded, sealed *accessView
	var written *Entry
	err := storage.Update(ctx, l.strg, []string{accessKey}, func(cur map[string]*storage.StorageEntry) ([]storage.Op, error) {
		loaded, sealed, written = nil, nil, nil
		var head *logHead
		if e := cur[accessKey]; e != nil {
			head = decodeHead(e.Value)
		}
		// look again for what follows a failure: the entries may have changed
		// since, though head has not
		from := *l.view.Load()
		from.passedWith = logHead{}
		v, err := l.advance(ctx, &from, head)
		if err != nil {
			return nil, err
		}
		loaded = v
		if v.problem != nil {
			// a repair must overwrite no entry that a damaged head leaves out
			head = &v.end
		}
		entry, err := build(v, head)
		if err != nil || entry == nil {
			return nil, err
		}
		ops, n, err := l.seal(v, head, entry)
		if err != nil {
			return nil, err
		}
		sealed, written = n, entry
		return ops, nil
	})
	switch {
	case err == nil && sealed != nil:
		l.store(ctx, sealed)
	case loaded != nil:
		// what storage held is still what the log says
		l.store(ctx, loaded)
	}
	if err != nil {
		return nil, err
	}
	return written, nil
}

// seal numbers entry after the newest of v and head, chains it, signs it,
// and adds a checkpoint when one is due. It returns the ops that store them,
// with the head, and the view after them, from v.
//
// No checkpoint is due while entries a fallback key signed wait for an
// admin to confirm them: a checkpoint would adopt them unseen.
func (l *AccessLog) seal(v *accessView, head *logHead, entry *Entry) ([]storage.Op, *accessView, error) {
	n := v.clone()
	if head != nil && head.Seq > v.seq {
		n.seq, n.hash = head.Seq, head.Hash
	}
	now := time.Now().UTC()
	var ops []storage.Op
	add := func(e *Entry) error {
		e.Seq, e.Prev, e.Time, e.SignedBy = n.seq+1, n.hash, now, l.signer.id
		body, err := json.Marshal(e)
		if err != nil {
			return err
		}
		rec, err := l.signer.record(body)
		if err != nil {
			return err
		}
		ops = append(ops, storage.Op{Key: entryKey(e.Seq), Value: rec})
		n.apply(e, hashBody(body), l.signer.id)
		return nil
	}
	if err := add(entry); err != nil {
		return nil, nil, err
	}
	if !n.foreign && n.seq-n.checkpoint >= checkpointEvery {
		cp := &Entry{Actor: actorRealm, Kind: EntryCheckpoint, Reason: CheckpointPeriodic, State: new(n.state.clone())}
		if err := add(cp); err != nil {
			return nil, nil, err
		}
	}
	h, err := json.Marshal(logHead{Seq: n.seq, Hash: n.hash, Checkpoint: n.checkpoint})
	if err != nil {
		return nil, nil, err
	}
	// the head last, so that a backend that applies ops one by one never
	// points it at an entry not yet stored
	ops = append(ops, storage.Op{Key: accessKey, Value: h})
	return ops, n, nil
}

// change appends the entry build returns from the current state, made by
// actor, refusing while the log has a problem. build returns an entry or an
// error, and must not change the state it is given.
func (l *AccessLog) change(ctx context.Context, actor string, build func(st *AccessState) (*Entry, error)) error {
	_, err := l.write(ctx, func(v *accessView, _ *logHead) (*Entry, error) {
		if v.problem != nil {
			return nil, refused(v.problem)
		}
		entry, err := build(&v.state)
		if err != nil {
			return nil, err
		}
		entry.Actor = actor
		return entry, nil
	})
	return err
}

// refused returns the error that refuses an access change because of p.
func refused(p *LogProblem) error {
	if p.Reason == problemRollback {
		return fmt.Errorf("%w: %s", ErrAccessChangesRefused, p.Message)
	}
	return fmt.Errorf("%w: %s. An admin must repair the access log (POST /v1/access/repair), which discards entry %d and every entry after it", ErrAccessChangesRefused, p.Message, p.Seq)
}

// AccessLogPage is a page of the access log, newest first.
type AccessLogPage struct {
	Entries []LoggedEntry `json:"entries"`
	// Newest is the newest entry this server has applied, which
	// monitoring can compare across servers.
	Newest LogPosition `json:"newest"`
	// SigningKey is the fingerprint of the key this server signs with.
	SigningKey string `json:"signingKey"`
	// AwaitingConfirmation reports that entries since the newest checkpoint,
	// or that checkpoint, were signed by a fallback key: an admin confirms
	// them (Confirm) before the fallback secret is removed.
	AwaitingConfirmation bool        `json:"awaitingConfirmation,omitempty"`
	Problem              *LogProblem `json:"problem,omitempty"`
}

// LogPosition names an entry of the log.
type LogPosition struct {
	Seq  uint64 `json:"seq"`
	Hash string `json:"hash"`
}

// LoggedEntry is an entry as the API shows it: without keys' hashes.
type LoggedEntry struct {
	Entry
	// Ignored reports that this server ignores the entry: it, or one
	// before it, failed its checks.
	Ignored bool `json:"ignored,omitempty"`
	// Unconfirmed reports that a fallback key signed the entry, and that it
	// waits for an admin to confirm it (AccessLogPage.AwaitingConfirmation).
	Unconfirmed bool `json:"unconfirmed,omitempty"`
}

// logged returns e as the API shows it.
func logged(e Entry) LoggedEntry {
	if e.Key != nil {
		k := *e.Key
		k.Hash = ""
		e.Key = &k
	}
	if e.State != nil {
		st := e.State.clone()
		for id, k := range st.Keys {
			k.Hash = ""
			st.Keys[id] = k
		}
		e.State = &st
	}
	return LoggedEntry{Entry: e}
}

// DefaultLogPage and MaxLogPage bound the entries a page of the log holds.
const (
	DefaultLogPage = 50
	MaxLogPage     = 200
)

// Entries returns up to limit entries (DefaultLogPage when it is not
// positive, at most MaxLogPage) before the entry numbered before, or from
// the newest when it is 0, newest first.
func (l *AccessLog) Entries(ctx context.Context, before uint64, limit int) (AccessLogPage, error) {
	ctx, span := otel.Tracer("github.com/steviebps/realm").Start(ctx, "AccessLog Entries")
	defer span.End()
	if err := l.refresh(ctx); err != nil {
		return AccessLogPage{}, err
	}
	head, err := l.readHead(ctx)
	if err != nil {
		return AccessLogPage{}, err
	}
	if limit <= 0 {
		limit = DefaultLogPage
	}
	limit = min(limit, MaxLogPage)
	v := l.view.Load()
	newest := uint64(0)
	if head != nil {
		newest = head.Seq
	}
	if v.problem != nil && v.problem.Reason != problemRollback {
		// the head may be what is damaged
		newest = max(v.end.Seq, v.seq)
	}
	if before == 0 || before > newest+1 {
		before = newest + 1
	}
	page := AccessLogPage{Entries: []LoggedEntry{}, Newest: LogPosition{Seq: v.seq, Hash: v.hash}, SigningKey: l.signer.id, AwaitingConfirmation: v.foreign, Problem: v.problem}
	var seqs []uint64
	for seq := before - 1; seq > 0 && len(seqs) < limit; seq-- {
		seqs = append(seqs, seq)
	}
	records, err := l.readRecords(ctx, seqs)
	if err != nil {
		return AccessLogPage{}, err
	}
	for i, r := range records {
		seq := seqs[i]
		var e LoggedEntry
		switch {
		case r == nil:
			e.Seq, e.Kind, e.Ignored = seq, EntryMissing, true
		case r.entry == nil:
			e.Seq, e.Kind, e.Ignored = seq, EntryUnreadable, true
		default:
			e = logged(*r.entry)
			e.Ignored = v.problem != nil && seq > v.seq
			e.Unconfirmed = v.foreign && !e.Ignored && seq >= v.checkpoint && seq <= v.seq && e.SignedBy != l.signer.id
		}
		page.Entries = append(page.Entries, e)
	}
	return page, nil
}

// Repair writes a signed checkpoint of the state as of the last good
// entry, made by actor, listing the entries after it as discarded. It
// returns ErrNothingToRepair when the log passes its checks, and refuses
// to repair a rollback, which only restarting every server clears.
func (l *AccessLog) Repair(ctx context.Context, actor string) (LoggedEntry, error) {
	return l.writeCheckpoint(ctx, "AccessLog Repair", func(v *accessView, head *logHead) (*Entry, error) {
		switch {
		case v.problem == nil:
			return nil, ErrNothingToRepair
		case v.problem.Reason == problemRollback:
			return nil, refused(v.problem)
		}
		return &Entry{Actor: actor, Kind: EntryCheckpoint, Reason: CheckpointRepaired, State: new(v.state.clone()), Discarded: seqsAfter(v.seq, head)}, nil
	})
}

// Confirm writes a checkpoint, made by actor and signed with the signing
// key, that adopts the entries a fallback key signed since the newest
// checkpoint, once an admin has reviewed them, so that the fallback secret
// can be removed. It returns ErrNothingToConfirm when there are none, and
// refuses while the log fails its checks.
func (l *AccessLog) Confirm(ctx context.Context, actor string) (LoggedEntry, error) {
	return l.writeCheckpoint(ctx, "AccessLog Confirm", func(v *accessView, _ *logHead) (*Entry, error) {
		switch {
		case v.problem != nil:
			return nil, refused(v.problem)
		case !v.foreign:
			return nil, ErrNothingToConfirm
		}
		return &Entry{Actor: actor, Kind: EntryCheckpoint, Reason: CheckpointRotated, State: new(v.state.clone())}, nil
	})
}

func (l *AccessLog) writeCheckpoint(ctx context.Context, span string, checkpoint func(*accessView, *logHead) (*Entry, error)) (LoggedEntry, error) {
	ctx, s := otel.Tracer("github.com/steviebps/realm").Start(ctx, span)
	defer s.End()
	written, err := l.write(ctx, checkpoint)
	if err != nil {
		return LoggedEntry{}, err
	}
	return logged(*written), nil
}
