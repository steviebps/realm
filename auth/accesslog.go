package auth

import (
	"context"
	"crypto/ecdsa"
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"strconv"
	"sync"
	"sync/atomic"
	"time"

	"github.com/steviebps/realm/helper/logging"
	"github.com/steviebps/realm/pkg/storage"
	"go.opentelemetry.io/otel"
	"go.opentelemetry.io/otel/attribute"
	"go.opentelemetry.io/otel/metric"
	"golang.org/x/sync/errgroup"
)

// The access log records every change to who may do what: an API key
// created or revoked, a config loaded. It is append-only: each entry is
// stored under its own key (entryKey), holds the hash of the entry before
// it and, with auth.signingKey, a signature, so that someone who can only
// write the storage cannot add to the log, change it, or remove from it
// unnoticed. realm's API keys are what the log says: the state its entries
// build, from the newest checkpoint on. See docs/design/auth.md, "The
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
	// CheckpointImported holds, unsigned, the keys of a server from before
	// the log.
	CheckpointImported = "imported"
	// CheckpointAdopted signs the state of unsigned entries
	// (auth.adoptUnsigned).
	CheckpointAdopted = "adopted"
	// CheckpointRotated is signed with a new signing key, so that entries
	// signed with the old one need not be read again.
	CheckpointRotated = "rotated"
	// CheckpointRepaired holds the state as of the last good entry, after
	// entries failed their checks.
	CheckpointRepaired = "repaired"
)

// The actors of entries realm writes itself, and of those a config starts.
const (
	actorRealm  = "realm"
	actorConfig = "config"
)

// Entry is an entry of the access log.
type Entry struct {
	Seq  uint64    `json:"seq"`
	Time time.Time `json:"time"`
	// Actor is who made the change, as chamber history names it: "config"
	// for a config loaded, or what it set off, and "realm" for what realm
	// does by itself.
	Actor string    `json:"actor"`
	Kind  EntryKind `json:"kind"`
	// Prev is the hash of the entry before (hashBody); "" for the first.
	Prev string `json:"prev,omitempty"`
	// SignedBy is the fingerprint of the key that signed the entry; ""
	// when it is unsigned.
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
	// AdminKey is a fingerprint of the admin key; "" without one.
	AdminKey string `json:"adminKey,omitempty"`
	// SigningKey and PreviousSigningKeys are the fingerprints (keyID) of
	// the signing keys.
	SigningKey          string   `json:"signingKey,omitempty"`
	PreviousSigningKeys []string `json:"previousSigningKeys,omitempty"`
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

// The reasons of a LogProblem.
const (
	// problemSignature: an entry is unsigned, or not signed by a key realm
	// knows, or its signature fails.
	problemSignature = "signature"
	// problemChain: an entry is missing, cannot be read, is out of place,
	// or does not follow the one before it.
	problemChain = "chain"
	// problemRollback: storage holds an older log than this server read.
	problemRollback = "rollback"
)

// LogProblem is why a server ignores entries of the access log. It exists
// only with a signing key: without one, nothing is checked.
type LogProblem struct {
	// Reason is "signature", "chain", or "rollback".
	Reason string `json:"reason"`
	// Seq is the entry that failed its checks; for a rollback, the newest
	// entry this server had read.
	Seq     uint64 `json:"seq"`
	Message string `json:"message"`
	// unsigned reports an entry that has no signature, which may have been
	// written before the signing key was set: adoptUnsigned keeps what it
	// says, where a repair would discard it.
	unsigned bool
}

var (
	// ErrAccessChangesRefused wraps why access changes are refused: the
	// access log failed its checks.
	ErrAccessChangesRefused = errors.New("access changes are refused")
	// ErrNothingToRepair is returned by a repair of a log that passes its
	// checks.
	ErrNothingToRepair = errors.New("the access log has nothing to repair")
)

// AccessLog is a server's view of the access log: the state as of the last
// good entry, kept current from storage.
type AccessLog struct {
	strg storage.Storage
	// signer signs what this server writes; nil without a signing key,
	// when nothing is signed or checked.
	signer *logSigner
	// verifiers are the public keys entries may be signed with, by keyID:
	// the signing key's and those of auth.previousSigningKeys.
	verifiers map[string]*ecdsa.PublicKey
	// failures counts realm.access.log.failures.
	failures metric.Int64Counter

	// mu lets one refresh or write at a time change view.
	mu sync.Mutex
	// view is what this server knows; immutable once stored.
	view atomic.Pointer[accessView]
	// failed is the last read of refreshIfOlder that failed, so that it is
	// not tried again at once.
	failed atomic.Pointer[readFailure]
}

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
	// checkpoint is the newest checkpoint applied.
	checkpoint uint64
	// foreign reports that an entry applied since the newest checkpoint
	// was signed by a key other than the signing key.
	foreign bool
	// problem is why the entries after seq are ignored, or nil.
	problem  *LogProblem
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

// clone returns a copy of v that can be changed: its keys and grants are
// its own.
func (v *accessView) clone() *accessView {
	n := *v
	n.state = v.state.clone()
	return &n
}

// apply changes v by the entry e, whose hash is hash, which passed its
// checks; current is the signing key's keyID. Entries of a kind this
// version does not know change nothing but the position.
func (v *accessView) apply(e *Entry, hash, current string) {
	v.seq, v.hash = e.Seq, hash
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

// clone returns a copy of st whose keys and grants are its own.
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
// with verifiers (unsigned, and unchecked, when signer is nil). It reads
// nothing until it is used.
func newAccessLog(strg storage.Storage, signer *logSigner, verifiers map[string]*ecdsa.PublicKey) *AccessLog {
	l := &AccessLog{strg: strg, signer: signer, verifiers: verifiers}
	l.failures, _ = otel.Meter("github.com/steviebps/realm").Int64Counter("realm.access.log.failures",
		metric.WithDescription("Entries of the access log that failed their checks, and rollbacks of it, by reason"),
		metric.WithUnit("{failure}"))
	l.view.Store(emptyView())
	return l
}

// openAccessLog opens the access log in strg as a server starting with cfg
// does. It moves the keys of a server from before the log into it, adopts
// unsigned entries if cfg says to, reads the log, signs a checkpoint with
// a new signing key, and records cfg's access settings if they changed. A
// log that fails its checks does not stop the server: it uses the state as
// of the last good entry, and records nothing until an admin repairs it.
func openAccessLog(ctx context.Context, strg storage.Storage, cfg *Config) (*AccessLog, error) {
	ctx, span := otel.Tracer("github.com/steviebps/realm").Start(ctx, "auth openAccessLog")
	defer span.End()
	l := newAccessLog(strg, cfg.signer, cfg.verifiers)
	if err := l.importKeys(ctx); err != nil {
		return nil, err
	}
	if cfg.AdoptUnsigned {
		if err := l.adopt(ctx); err != nil {
			return nil, err
		}
	}
	if err := l.refresh(ctx); err != nil {
		return nil, err
	}
	if p := l.Problem(); p != nil {
		logging.Ctx(ctx).WarnCtx(ctx).Msg("not recording this config's access settings in the access log, which failed its checks: " + p.Message)
		return l, nil
	}
	if l.signer != nil {
		_, err := l.write(ctx, l.current, func(v *accessView, _ *logHead) ([]*Entry, error) {
			if v.problem != nil || !v.foreign {
				return nil, nil
			}
			return []*Entry{{Actor: actorConfig, Kind: EntryCheckpoint, Reason: CheckpointRotated, State: ptr(v.state.clone())}}, nil
		})
		if err != nil {
			return nil, err
		}
	}
	settings := cfg.accessSettings()
	_, err := l.write(ctx, l.current, func(v *accessView, _ *logHead) ([]*Entry, error) {
		if v.problem != nil || v.state.Config == settings.hash() {
			return nil, nil
		}
		return []*Entry{{Actor: actorConfig, Kind: EntryConfigLoaded, Config: settings}}, nil
	})
	if err != nil {
		return nil, err
	}
	return l, nil
}

func ptr[T any](v T) *T { return &v }

// importKeys moves the API keys of a server from before the access log
// into it, in an unsigned checkpoint: nobody vouched for them. It does
// nothing once the log exists.
func (l *AccessLog) importKeys(ctx context.Context) error {
	return storage.Update(ctx, l.strg, []string{accessKey, keysKey}, func(cur map[string]*storage.StorageEntry) ([]storage.Op, error) {
		if cur[accessKey] != nil || cur[keysKey] == nil {
			return nil, nil
		}
		keys := map[string]Key{}
		if err := json.Unmarshal(cur[keysKey].Value, &keys); err != nil {
			return nil, fmt.Errorf("could not read the API keys to move into the access log: %w", err)
		}
		if len(keys) == 0 {
			return nil, nil
		}
		cp := &Entry{Actor: actorRealm, Kind: EntryCheckpoint, Reason: CheckpointImported, State: &AccessState{Keys: keys}}
		ops, _, err := l.seal(emptyView(), nil, []*Entry{cp}, nil)
		return ops, err
	})
}

// errAdoptedAlready refuses auth.adoptUnsigned once a signed checkpoint
// exists.
var errAdoptedAlready = errors.New("auth.adoptUnsigned is set, but the access log already has a signed checkpoint: remove adoptUnsigned from the config")

// adopt signs a checkpoint of what the log's entries say, unsigned ones
// included (auth.adoptUnsigned), and refuses once a signed checkpoint
// exists, so that the setting cannot be left on: left on, someone who
// deleted the signed entries could have keys they planted adopted.
func (l *AccessLog) adopt(ctx context.Context) error {
	_, err := l.write(ctx, func(ctx context.Context, head *logHead) (*accessView, error) {
		return l.replay(ctx, emptyView(), head, true)
	}, func(v *accessView, head *logHead) ([]*Entry, error) {
		cp := &Entry{Actor: actorConfig, Kind: EntryCheckpoint, Reason: CheckpointAdopted, State: ptr(v.state.clone())}
		if v.problem != nil {
			cp.Discarded = seqsAfter(v.seq, head)
		}
		return []*Entry{cp}, nil
	})
	return err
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
// An unsigned log has none.
func (l *AccessLog) CurrentProblem(ctx context.Context) *LogProblem {
	if l.signer == nil {
		return nil
	}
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
// stored lets its user in. There are none without a signing key, since
// anyone who can write the storage can then write the log, nor from a
// stale view, when this server could not read the log for that long.
func (l *AccessLog) storedGrants(ctx context.Context, signIn bool) []roleGrant {
	if l.signer == nil {
		return nil
	}
	if v := l.recent(ctx, signIn); !v.stale() {
		return v.grants
	}
	return nil
}

// refreshIfOlder returns this server's view, read again from storage first
// when it is older than maxAge. With wait, it waits for a read or write in
// progress, and reads unless that one left a view young enough; without,
// it returns the view as it is while another is in progress.
//
// A read that fails while it waits fails it too, so that requests waiting
// on failing storage do not each read it in turn.
func (l *AccessLog) refreshIfOlder(ctx context.Context, maxAge time.Duration, wait bool) (*accessView, error) {
	asked := time.Now()
	if v := l.view.Load(); time.Since(v.loadedAt) < maxAge {
		return v, nil
	}
	if wait {
		l.mu.Lock()
	} else if !l.mu.TryLock() {
		return l.view.Load(), nil
	}
	defer l.mu.Unlock()
	if v := l.view.Load(); time.Since(v.loadedAt) < maxAge {
		return v, nil
	}
	if f := l.failed.Load(); f != nil && f.at.After(asked) {
		return nil, f.err
	}
	if err := l.refreshLocked(ctx); err != nil {
		l.failed.Store(&readFailure{at: time.Now(), err: err})
		return nil, err
	}
	return l.view.Load(), nil
}

// refresh brings this server's view up to date with storage.
func (l *AccessLog) refresh(ctx context.Context) error {
	l.mu.Lock()
	defer l.mu.Unlock()
	return l.refreshLocked(ctx)
}

// refreshLocked is refresh, for callers that hold l.mu.
func (l *AccessLog) refreshLocked(ctx context.Context) error {
	head, err := l.readHead(ctx)
	if err != nil {
		return err
	}
	v, err := l.current(ctx, head)
	if err != nil {
		return err
	}
	l.store(ctx, v)
	return nil
}

// current returns this server's view brought up to date with the log
// whose head is head.
func (l *AccessLog) current(ctx context.Context, head *logHead) (*accessView, error) {
	return l.advance(ctx, l.view.Load(), head)
}

// readHead reads the log's head; nil when there is no log yet.
func (l *AccessLog) readHead(ctx context.Context) (*logHead, error) {
	var head logHead
	found, err := storage.ReadJSON(ctx, l.strg, accessKey, &head)
	if err != nil {
		return nil, fmt.Errorf("could not read the access log: %w", err)
	}
	if !found {
		return nil, nil
	}
	return &head, nil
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
	e, err := l.strg.Get(ctx, entryKey(seq))
	var nf *storage.NotFoundError
	if errors.As(err, &nf) {
		return nil, nil
	}
	if err != nil {
		return nil, fmt.Errorf("could not read entry %d of the access log: %w", seq, err)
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

// check returns why the entry r, stored at seq, cannot follow the entry
// whose hash is prev; nil if it may. Unsigned entries pass only when
// acceptUnsigned is set (auth.adoptUnsigned).
func (l *AccessLog) check(seq uint64, prev string, r *record, acceptUnsigned bool) *LogProblem {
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
		if acceptUnsigned {
			return nil
		}
		p := signature("entry %d is not signed. If it was written before auth.signingKey was set, start one server once with auth.adoptUnsigned, which keeps what it says", seq)
		p.unsigned = true
		return p
	}
	pub := l.verifiers[r.entry.SignedBy]
	if pub == nil {
		return signature("entry %d is signed by key %q, which is neither auth.signingKey nor one of auth.previousSigningKeys", seq, r.entry.SignedBy)
	}
	if !verifySig(pub, r.body, r.sig) {
		return signature("entry %d fails its signature", seq)
	}
	return nil
}

// advance returns the view that follows v when the log's head is head: v
// itself when nothing changed. It reads entries, but holds no lock and
// writes nothing. With a signing key, it stops at the first entry that
// fails its checks, and keeps v when storage holds an older log than v
// (a rollback); without one, nothing is checked, and the view is whatever
// storage holds.
func (l *AccessLog) advance(ctx context.Context, v *accessView, head *logHead) (*accessView, error) {
	if head == nil {
		head = &logHead{}
	}
	behind := head.Seq < v.seq || (head.Seq == v.seq && head.Hash != v.hash)
	switch {
	case l.signer == nil:
		if behind {
			v = emptyView()
		}
	case v.problem != nil && v.problem.Reason == problemRollback:
		// kept until the server restarts
		return v, nil
	case v.problem == nil && behind:
		n := *v
		n.problem = &LogProblem{Reason: problemRollback, Seq: v.seq, Message: fmt.Sprintf(
			"the access log in storage ends at entry %d, but this server had read entry %d: an older copy of the log was restored. "+
				"This server keeps what it had read, and refuses access changes. Once the log is as it should be, restart every server", head.Seq, v.seq)}
		return &n, nil
	case v.problem != nil:
		// Past an entry that failed, only a newer checkpoint helps: one a
		// repair, or an adoption, wrote.
		if head.Checkpoint <= v.seq {
			return v, nil
		}
		cp, err := l.checkpointView(ctx, head.Checkpoint)
		if cp == nil || err != nil {
			return v, err
		}
		v = cp
	}
	if v.seq == 0 && head.Checkpoint > 0 {
		// start from the newest checkpoint, if it passes its checks
		cp, err := l.checkpointView(ctx, head.Checkpoint)
		if err != nil {
			return nil, err
		}
		if cp != nil {
			v = cp
		}
	}
	n, err := l.replay(ctx, v, head, false)
	if err != nil {
		return nil, err
	}
	if n.problem != nil && head.Checkpoint > n.seq+1 {
		// a checkpoint written after the entry that failed
		cp, err := l.checkpointView(ctx, head.Checkpoint)
		if err != nil {
			return nil, err
		}
		if cp != nil {
			return l.replay(ctx, cp, head, false)
		}
	}
	return n, nil
}

// replay returns v with the entries after it, up to head's newest,
// applied; v itself when there are none. With a signing key it stops at
// the first entry that fails its checks, and records why (acceptUnsigned
// passes unsigned entries, and refuses a signed checkpoint: see adopt);
// without one, it skips entries it cannot read.
func (l *AccessLog) replay(ctx context.Context, v *accessView, head *logHead, acceptUnsigned bool) (*accessView, error) {
	if head == nil || head.Seq <= v.seq {
		return v, nil
	}
	n := v.clone()
	current := l.signerID()
	for seq := v.seq + 1; seq <= head.Seq; seq++ {
		r, err := l.readRecord(ctx, seq)
		if err != nil {
			return nil, err
		}
		if l.signer != nil {
			if p := l.check(seq, n.hash, r, acceptUnsigned); p != nil {
				n.problem = p
				return n, nil
			}
			if acceptUnsigned && r.entry.Kind == EntryCheckpoint && r.sig != "" {
				return nil, errAdoptedAlready
			}
		} else if r == nil || r.entry == nil {
			logging.Ctx(ctx).WarnCtx(ctx).Uint64("seq", seq).Msg("skipping an entry of the access log that cannot be read")
			n.seq, n.hash = seq, ""
			if seq == head.Seq {
				// so that the next refresh does not take the view for behind
				n.hash = head.Hash
			}
			continue
		}
		n.apply(r.entry, hashBody(r.body), current)
	}
	return n, nil
}

// checkpointView returns the view the checkpoint at seq gives, or nil when
// the entry there is not a checkpoint that passes its checks. A checkpoint
// stands alone: the entries before it are not read.
func (l *AccessLog) checkpointView(ctx context.Context, seq uint64) (*accessView, error) {
	r, err := l.readRecord(ctx, seq)
	if err != nil || r == nil || r.entry == nil || r.entry.Kind != EntryCheckpoint {
		return nil, err
	}
	if l.signer != nil && l.check(seq, r.entry.Prev, r, false) != nil {
		return nil, nil
	}
	if r.entry.State == nil {
		return nil, nil
	}
	v := emptyView()
	v.apply(r.entry, hashBody(r.body), l.signerID())
	return v, nil
}

// signerID returns the signing key's keyID, or "".
func (l *AccessLog) signerID() string {
	if l.signer == nil {
		return ""
	}
	return l.signer.id
}

// store makes v this server's view, as of now, and reports a new problem
// (in the log, and realm.access.log.failures) and a new newest entry.
func (l *AccessLog) store(ctx context.Context, v *accessView) {
	n := *v
	n.loadedAt = time.Now()
	// stored grants give nothing without a signing key; and the same entry
	// gives the same state
	switch old := l.view.Load(); {
	case l.signer == nil:
		n.grants = nil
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

// write appends, in one storage.Update with the log's head, the entries
// build returns from the view load gives for the head storage holds, and
// makes the view after them this server's. build returns no entries to
// write nothing, or an error to refuse.
func (l *AccessLog) write(ctx context.Context, load func(context.Context, *logHead) (*accessView, error), build func(*accessView, *logHead) ([]*Entry, error)) ([]*Entry, error) {
	l.mu.Lock()
	defer l.mu.Unlock()
	var loaded, sealed *accessView
	var written []*Entry
	err := storage.Update(ctx, l.strg, []string{accessKey}, func(cur map[string]*storage.StorageEntry) ([]storage.Op, error) {
		loaded, sealed, written = nil, nil, nil
		var head *logHead
		if e := cur[accessKey]; e != nil {
			head = &logHead{}
			if err := json.Unmarshal(e.Value, head); err != nil {
				return nil, fmt.Errorf("could not read the access log's head: %w", err)
			}
		}
		v, err := load(ctx, head)
		if err != nil {
			return nil, err
		}
		loaded = v
		entries, err := build(v, head)
		if err != nil || len(entries) == 0 {
			return nil, err
		}
		ops, n, err := l.seal(v, head, entries, l.signer)
		if err != nil {
			return nil, err
		}
		sealed, written = n, entries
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

// seal numbers entries after head's newest, chains them, signs them with s
// (unsigned when it is nil), and adds a checkpoint when one is due. It
// returns the ops that store them, with the head, and the keys document
// when they change the keys, and the view after them, from v.
func (l *AccessLog) seal(v *accessView, head *logHead, entries []*Entry, s *logSigner) ([]storage.Op, *accessView, error) {
	n := v.clone()
	n.seq, n.hash = 0, ""
	if head != nil {
		n.seq, n.hash = head.Seq, head.Hash
	}
	now := time.Now().UTC()
	var ops []storage.Op
	keysChanged := false
	add := func(e *Entry) error {
		e.Seq, e.Prev, e.Time, e.SignedBy = n.seq+1, n.hash, now, ""
		if s != nil {
			e.SignedBy = s.id
		}
		body, err := json.Marshal(e)
		if err != nil {
			return err
		}
		rec, err := s.record(body)
		if err != nil {
			return err
		}
		ops = append(ops, storage.Op{Key: entryKey(e.Seq), Value: rec})
		n.apply(e, hashBody(body), l.signerID())
		switch {
		case e.Kind == EntryKeyCreated, e.Kind == EntryKeyRevoked,
			e.Kind == EntryCheckpoint && (e.Reason == CheckpointAdopted || e.Reason == CheckpointRepaired):
			keysChanged = true
		}
		return nil
	}
	for _, e := range entries {
		if err := add(e); err != nil {
			return nil, nil, err
		}
	}
	if n.seq-n.checkpoint >= checkpointEvery {
		cp := &Entry{Actor: actorRealm, Kind: EntryCheckpoint, Reason: CheckpointPeriodic, State: ptr(n.state.clone())}
		if err := add(cp); err != nil {
			return nil, nil, err
		}
	}
	if keysChanged {
		// for servers from before the log, which read only this
		doc, err := json.Marshal(n.state.Keys)
		if err != nil {
			return nil, nil, err
		}
		ops = append(ops, storage.Op{Key: keysKey, Value: doc})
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

// change appends the entries build returns from the current state, made
// by actor, refusing while the log has a problem. build must not change
// the state it is given.
func (l *AccessLog) change(ctx context.Context, actor string, build func(st *AccessState) ([]*Entry, error)) ([]*Entry, error) {
	return l.write(ctx, l.current, func(v *accessView, _ *logHead) ([]*Entry, error) {
		if v.problem != nil {
			return nil, refused(v.problem)
		}
		entries, err := build(&v.state)
		for _, e := range entries {
			e.Actor = actor
		}
		return entries, err
	})
}

// refused returns the error that refuses an access change because of p.
func refused(p *LogProblem) error {
	if p.Reason == problemRollback {
		return fmt.Errorf("%w: %s", ErrAccessChangesRefused, p.Message)
	}
	if p.unsigned {
		return fmt.Errorf("%w: %s. Otherwise, an admin must repair the access log (POST /v1/access/repair), which discards it and every entry after it", ErrAccessChangesRefused, p.Message)
	}
	return fmt.Errorf("%w: %s. An admin must repair the access log (POST /v1/access/repair), which discards it and every entry after it", ErrAccessChangesRefused, p.Message)
}

// AccessLogPage is a page of the access log, newest first.
type AccessLogPage struct {
	Entries []LoggedEntry `json:"entries"`
	// Newest is the newest entry this server has applied, which
	// monitoring can compare across servers.
	Newest LogPosition `json:"newest"`
	// Signed reports whether this server signs the log, and checks it.
	Signed  bool        `json:"signed"`
	Problem *LogProblem `json:"problem,omitempty"`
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

// pageReads is how many entries of a page are read at once.
const pageReads = 10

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
	newest := uint64(0)
	if head != nil {
		newest = head.Seq
	}
	if before == 0 || before > newest+1 {
		before = newest + 1
	}
	v := l.view.Load()
	page := AccessLogPage{Entries: []LoggedEntry{}, Newest: LogPosition{Seq: v.seq, Hash: v.hash}, Signed: l.signer != nil, Problem: v.problem}
	broken := v.problem != nil && v.problem.Reason != problemRollback
	n := min(uint64(limit), before-1)
	// sized by MaxLogPage rather than by n, which comes from the request
	var read [MaxLogPage]*record
	records := read[:n]
	g, gctx := errgroup.WithContext(ctx)
	g.SetLimit(pageReads)
	for i := range n {
		g.Go(func() (err error) {
			records[i], err = l.readRecord(gctx, before-1-i)
			return err
		})
	}
	if err := g.Wait(); err != nil {
		return AccessLogPage{}, err
	}
	for i, r := range records {
		seq := before - 1 - uint64(i)
		var e LoggedEntry
		switch {
		case r == nil:
			e.Seq, e.Kind, e.Ignored = seq, EntryMissing, true
		case r.entry == nil:
			e.Seq, e.Kind, e.Ignored = seq, EntryUnreadable, true
		default:
			e = logged(*r.entry)
			e.Ignored = broken && seq > v.seq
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
	ctx, span := otel.Tracer("github.com/steviebps/realm").Start(ctx, "AccessLog Repair")
	defer span.End()
	written, err := l.write(ctx, l.current, func(v *accessView, head *logHead) ([]*Entry, error) {
		switch {
		case v.problem == nil:
			return nil, ErrNothingToRepair
		case v.problem.Reason == problemRollback:
			return nil, refused(v.problem)
		}
		return []*Entry{{Actor: actor, Kind: EntryCheckpoint, Reason: CheckpointRepaired, State: ptr(v.state.clone()), Discarded: seqsAfter(v.seq, head)}}, nil
	})
	if err != nil {
		return LoggedEntry{}, err
	}
	return logged(*written[0]), nil
}
