package storage

import (
	"context"
	"crypto/tls"
	"crypto/x509"
	"errors"
	"fmt"
	"iter"
	"maps"
	"os"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/steviebps/realm/helper/logging"
	"github.com/steviebps/realm/utils"
	"go.etcd.io/etcd/api/v3/etcdserverpb"
	"go.etcd.io/etcd/api/v3/v3rpc/rpctypes"
	clientv3 "go.etcd.io/etcd/client/v3"
	"go.opentelemetry.io/otel"
	"go.opentelemetry.io/otel/attribute"
	"go.opentelemetry.io/otel/metric"
	"go.opentelemetry.io/otel/trace"
	"go.uber.org/zap"
	"golang.org/x/mod/semver"
)

// EtcdStorage stores entries in an etcd cluster. It is Transactional and
// Watchable, so any number of servers can share one cluster: writes are
// version-checked by etcd, and every server learns of every change through an
// etcd watch. It is Resumable for as long as the cluster keeps its history,
// which ends where it was last compacted; NewEtcdStorage returns storage that
// is not when that history cannot be relied on.
//
// An entry's Version is the etcd revision that last modified it. etcd issues
// one revision per committed write, cluster-wide, so revisions increase but
// skip numbers when other clients share the cluster.
type EtcdStorage struct {
	client *clientv3.Client
	// prefix namespaces realm's keys; an entry at key k is stored at
	// prefix + etcdPath(k).
	prefix string
	tracer trace.Tracer

	// feed runs the Watches (see changeFeed).
	feed *changeFeed
}

var (
	_ Transactional  = (*EtcdStorage)(nil)
	_ Resumable      = (*EtcdStorage)(nil)
	_ HealthReporter = (*EtcdStorage)(nil)
	_ Scanner        = (*EtcdStorage)(nil)
)

var (
	// etcdTimeout bounds connecting, the checks NewEtcdStorage makes, and
	// every request a Watch makes of its own.
	etcdTimeout = 10 * time.Second
	// etcdListPage is how many keys List reads per request.
	etcdListPage int64 = 512
	// etcdScanPage is how many entries, with their values, Scan reads per
	// request.
	etcdScanPage int64 = 256
	// etcdProgressInterval is how often a Watch checks that it is current
	// (see etcdWatcher.probe), which is how it notices a feed that stopped
	// because the cluster is unreachable.
	etcdProgressInterval = 5 * time.Second
	// etcdSyncInterval is how often etcd serves the watches that are behind.
	// It confirms progress only to those that are not, so a request for it
	// that went unanswered is worth repeating once that has passed.
	etcdSyncInterval = 100 * time.Millisecond
	// etcdReplayTimeout bounds a replay of etcd's history, and
	// etcdReplayAsk is how often a replay asks whether it is complete: often
	// enough to learn it soon after the round of etcd's that completes it.
	etcdReplayTimeout = 2 * time.Second
	etcdReplayAsk     = etcdSyncInterval / 5
	// etcdFeedStaleAfter is how long a Watch may go without being found
	// current before Health reports it.
	etcdFeedStaleAfter = 30 * time.Second
	// etcdRetryInterval is how long a Watch first waits before restarting
	// after etcd ends it; the wait doubles up to etcdMaxRetryInterval.
	etcdRetryInterval    = time.Second
	etcdMaxRetryInterval = 30 * time.Second
)

// NewEtcdStorage creates etcd-backed storage. Options:
//
//	endpoints  comma-separated client URLs, such as https://etcd-0:2379
//	prefix     the key prefix realm's entries live under (default /realm),
//	           so that several realm installations, or other applications,
//	           can share a cluster; "/" for none
//	username   optional user for etcd's authentication
//	password   its password; it may name an environment variable as ${NAME}
//	ca_file    optional CA bundle to verify the servers' certificates with,
//	           instead of the system's
//	cert_file, key_file
//	           optional client certificate and key, for etcd's
//	           --client-cert-auth
//
// TLS is used when an endpoint is an https:// URL or any of the files are
// set. It checks that the cluster answers before returning.
//
// The storage is an [EtcdStorage] when every member that endpoints names is
// known to run etcd 3.5.18 or later. Otherwise it is one that is not
// [Resumable], whose Watch logs why. An endpoint that several members share,
// such as a load balancer's, says the version of only one of them.
//
// A transaction is limited by the cluster's --max-txn-ops (128 by default):
// deleting a chamber tree takes two or three operations per chamber. Writes
// are limited by --max-request-bytes (1.5 MiB by default).
func NewEtcdStorage(conf map[string]string) (Storage, error) {
	var endpoints []string
	for e := range strings.SplitSeq(conf["endpoints"], ",") {
		if e = strings.TrimSpace(e); e != "" {
			endpoints = append(endpoints, e)
		}
	}
	if len(endpoints) == 0 {
		return nil, fmt.Errorf("'endpoints' must be set")
	}
	prefix := conf["prefix"]
	if prefix == "" {
		prefix = "/realm"
	}
	// "/" places entries at the root of the cluster's keys
	prefix = strings.TrimRight(prefix, "/")
	if err := ValidatePath(prefix); err != nil {
		return nil, fmt.Errorf("invalid 'prefix': %w", err)
	}

	tlsConf, err := etcdTLS(endpoints, conf)
	if err != nil {
		return nil, err
	}
	var password string
	if conf["password"] != "" {
		if password, err = utils.ResolveSecretRef("etcd 'password'", conf["password"]); err != nil {
			return nil, err
		}
	}
	client, err := clientv3.New(clientv3.Config{
		Endpoints:   endpoints,
		DialTimeout: etcdTimeout,
		// ping idle connections, so a member that went away is noticed in
		// about 20 seconds rather than the operating system's minutes
		DialKeepAliveTime:    15 * time.Second,
		DialKeepAliveTimeout: 5 * time.Second,
		PermitWithoutStream:  true,
		TLS:                  tlsConf,
		Username:             conf["username"],
		Password:             password,
		// realm reports what goes wrong itself
		Logger: zap.NewNop(),
	})
	if err != nil {
		return nil, fmt.Errorf("could not connect to etcd: %w", err)
	}

	ctx, cancel := context.WithTimeout(context.Background(), etcdTimeout)
	defer cancel()
	if _, err := client.Get(ctx, prefix+"/", clientv3.WithCountOnly()); err != nil {
		_ = client.Close()
		return nil, fmt.Errorf("could not reach etcd at %s: %w", strings.Join(endpoints, ", "), err)
	}

	s := &EtcdStorage{
		client: client,
		prefix: prefix,
		tracer: otel.Tracer("github.com/steviebps/realm"),
		feed: newChangeFeed(feedConfig{
			name:       "etcd",
			retry:      &etcdRetryInterval,
			maxRetry:   &etcdMaxRetryInterval,
			staleAfter: &etcdFeedStaleAfter,
			restarts:   etcdFeedRestarts,
			age:        etcdFeedAgeGauge,
		}),
	}
	return onEtcdMembers(ctx, s, client, endpoints), nil
}

const (
	// etcdReplaysHistory is the version from which a watch started at an
	// earlier revision reports every change after it, and says when it has.
	// Older ones have confirmed changes that they had yet to send (before
	// 3.5.8, etcd's issue 15220), or never confirmed them (before 3.5.13, its
	// pull request 17566). They have also lost a deletion made at the very
	// revision they compacted at (before 3.5.16, its pull request 18474, and
	// before 3.5.18 when the member crashed meanwhile, 19249).
	etcdReplaysHistory = "v3.5.18"
	// etcdStoresVersion is the version from which a cluster's storage says
	// what version every member runs at least.
	etcdStoresVersion = "v3.6.0"
	// etcdVersionTimeout bounds asking the members for their versions: etcd's
	// client keeps trying one that is down, and the server starts only after.
	etcdVersionTimeout = 2 * time.Second
)

// onEtcdMembers returns s, a cluster's storage, as one that is Resumable only
// when every member that endpoints names is known to run etcdReplaysHistory or
// later. It asks each endpoint for its version, for at most etcdVersionTimeout
// and only until the answers settle that.
func onEtcdMembers(ctx context.Context, s *EtcdStorage, members clientv3.Maintenance, endpoints []string) Storage {
	ctx, cancel := context.WithTimeout(ctx, etcdVersionTimeout)
	defer cancel() // which ends the requests whose answers are not needed
	type answer struct {
		endpoint string
		status   *clientv3.StatusResponse
		err      error
	}
	answers := make(chan answer, len(endpoints))
	for _, endpoint := range endpoints {
		go func() {
			status, err := members.Status(ctx, endpoint)
			answers <- answer{endpoint, status, err}
		}()
	}
	var reason error
	for range endpoints {
		a := <-answers
		switch {
		case a.err != nil:
			reason = fmt.Errorf("etcd at %s did not say which version it runs: %w", a.endpoint, a.err)
		case semver.Compare("v"+a.status.Version, etcdReplaysHistory) < 0:
			return etcdWithoutHistory{s, fmt.Errorf("etcd at %s runs version %s", a.endpoint, a.status.Version)}
		case semver.Compare("v"+a.status.StorageVersion, etcdStoresVersion) >= 0:
			return s
		}
	}
	if reason != nil {
		return etcdWithoutHistory{s, reason}
	}
	return s
}

// sharedStorage is what an EtcdStorage is, but for Resumable.
type sharedStorage interface {
	Transactional
	Watchable
	HealthReporter
	Scanner
}

// etcdWithoutHistory is an EtcdStorage that is not Resumable, for the reason
// it holds (see onEtcdMembers).
type etcdWithoutHistory struct {
	sharedStorage
	reason error
}

// Watch implements [Watchable]. It logs the reason, which NewEtcdStorage has
// no logger for: a server watches its storage once, as it starts.
func (s etcdWithoutHistory) Watch(ctx context.Context) <-chan Change {
	logging.Ctx(ctx).WarnCtx(ctx).Str("reason", s.reason.Error()).Msg("clients that reconnect to a subtree are sent every chamber again, rather than what changed, until realm starts with every etcd member at version " + etcdReplaysHistory[1:] + " or later")
	return s.sharedStorage.Watch(ctx)
}

// etcdTLS returns the TLS configuration for endpoints, or nil when they are
// reached without TLS.
func etcdTLS(endpoints []string, conf map[string]string) (*tls.Config, error) {
	caFile, certFile, keyFile := conf["ca_file"], conf["cert_file"], conf["key_file"]
	secure := caFile != "" || certFile != "" || keyFile != ""
	for _, e := range endpoints {
		secure = secure || strings.HasPrefix(e, "https://")
	}
	if !secure {
		return nil, nil
	}
	cfg := &tls.Config{MinVersion: tls.VersionTLS12}
	if caFile != "" {
		pem, err := os.ReadFile(caFile)
		if err != nil {
			return nil, fmt.Errorf("could not read 'ca_file': %w", err)
		}
		cfg.RootCAs = x509.NewCertPool()
		if !cfg.RootCAs.AppendCertsFromPEM(pem) {
			return nil, fmt.Errorf("'ca_file' %s holds no PEM certificates", caFile)
		}
	}
	if (certFile == "") != (keyFile == "") {
		return nil, fmt.Errorf("'cert_file' and 'key_file' must be set together")
	}
	if certFile != "" {
		cert, err := tls.LoadX509KeyPair(certFile, keyFile)
		if err != nil {
			return nil, fmt.Errorf("could not load the etcd client certificate: %w", err)
		}
		cfg.Certificates = []tls.Certificate{cert}
	}
	return cfg, nil
}

// etcdPath normalizes a storage key: every key begins and ends with a slash,
// like the paths the server uses.
func etcdPath(k string) string {
	k = utils.EnsureTrailingSlash(k)
	if !strings.HasPrefix(k, "/") {
		k = "/" + k
	}
	return k
}

// key returns where the entry at k is stored in etcd.
func (s *EtcdStorage) key(k string) string {
	return s.prefix + etcdPath(k)
}

// Get implements [Storage].
func (s *EtcdStorage) Get(ctx context.Context, logicalPath string) (*StorageEntry, error) {
	ctx, span := s.tracer.Start(ctx, "EtcdStorage Get", trace.WithAttributes(attribute.String("realm.etcd.logicalPath", logicalPath)))
	defer span.End()

	logging.Ctx(ctx).DebugCtx(ctx).Str("logicalPath", logicalPath).Msg("get operation")

	if err := ValidatePath(logicalPath); err != nil {
		recordError(span, err)
		return nil, err
	}
	resp, err := s.client.Get(ctx, s.key(logicalPath))
	if err != nil {
		recordError(span, err)
		return nil, err
	}
	if len(resp.Kvs) == 0 {
		return nil, &NotFoundError{Key: logicalPath}
	}
	kv := resp.Kvs[0]
	return &StorageEntry{Key: logicalPath, Value: kv.Value, Version: uint64(kv.ModRevision)}, nil
}

// Put implements [Storage]. Its error wraps [ErrTooLarge] when etcd refuses
// the entry for its size.
func (s *EtcdStorage) Put(ctx context.Context, e StorageEntry) error {
	ctx, span := s.tracer.Start(ctx, "EtcdStorage Put", trace.WithAttributes(attribute.String("realm.etcd.entry.key", e.Key)))
	defer span.End()

	logging.Ctx(ctx).DebugCtx(ctx).Str("logicalPath", e.Key).Msg("put operation")

	if err := ValidatePath(e.Key); err != nil {
		recordError(span, err)
		return err
	}
	if _, err := s.client.Put(ctx, s.key(e.Key), string(e.Value)); err != nil {
		err = etcdLimitError(err, 1)
		recordError(span, err)
		return err
	}
	return nil
}

// Delete implements [Storage].
func (s *EtcdStorage) Delete(ctx context.Context, logicalPath string) error {
	ctx, span := s.tracer.Start(ctx, "EtcdStorage Delete", trace.WithAttributes(attribute.String("realm.etcd.logicalPath", logicalPath)))
	defer span.End()

	logging.Ctx(ctx).DebugCtx(ctx).Str("logicalPath", logicalPath).Msg("delete operation")

	if err := ValidatePath(logicalPath); err != nil {
		recordError(span, err)
		return err
	}
	resp, err := s.client.Delete(ctx, s.key(logicalPath))
	if err != nil {
		recordError(span, err)
		return err
	}
	if resp.Deleted == 0 {
		return &NotFoundError{Key: logicalPath}
	}
	return nil
}

// List returns the names directly beneath prefix: "." when an entry exists at
// prefix itself, and "<child>/" for each child that has entries, in order.
// It reads one snapshot, a page of keys at a time, skipping the rest of a
// child's keys once it has seen the child.
func (s *EtcdStorage) List(ctx context.Context, prefix string) ([]string, error) {
	ctx, span := s.tracer.Start(ctx, "EtcdStorage List", trace.WithAttributes(attribute.String("realm.etcd.prefix", prefix)))
	defer span.End()

	logging.Ctx(ctx).DebugCtx(ctx).Str("prefix", prefix).Msg("list operation")

	if err := ValidatePath(prefix); err != nil {
		recordError(span, err)
		return nil, err
	}

	lower := s.key(prefix)
	end := clientv3.GetPrefixRangeEnd(lower)
	names := []string{}
	start := lower
	var rev int64
	for {
		opts := []clientv3.OpOption{clientv3.WithRange(end), clientv3.WithKeysOnly(), clientv3.WithLimit(etcdListPage)}
		if rev != 0 {
			opts = append(opts, clientv3.WithRev(rev))
		}
		resp, err := s.client.Get(ctx, start, opts...)
		if err != nil {
			recordError(span, err)
			return nil, err
		}
		rev = resp.Header.Revision
		for _, kv := range resp.Kvs {
			name := "."
			if rel := string(kv.Key[len(lower):]); rel != "" {
				child, _, _ := strings.Cut(rel, "/")
				name = child + "/"
			}
			if len(names) == 0 || names[len(names)-1] != name {
				names = append(names, name)
			}
		}
		if !resp.More || len(resp.Kvs) == 0 {
			break
		}
		// every key of the last child seen sorts below its name followed by
		// "0", the byte after "/"
		if last := names[len(names)-1]; last == "." {
			start = lower + "\x00"
		} else {
			start = lower + strings.TrimSuffix(last, "/") + "0"
		}
	}
	slices.Sort(names)
	return names, nil
}

// Scan yields the entry at prefix and every entry below it, in key order (see
// Scanner). It reads one revision of the cluster, a page of entries
// (etcdScanPage) per request, and holds only the page it is yielding. At "/",
// it skips the range under ReservedPrefix rather than reading realm's
// metadata.
func (s *EtcdStorage) Scan(ctx context.Context, prefix string) iter.Seq2[*StorageEntry, error] {
	return s.scan(ctx, "Scan", prefix, true)
}

// ScanKeys yields the keys Scan would yield, reading keys alone, a page of
// etcdListPage per request.
func (s *EtcdStorage) ScanKeys(ctx context.Context, prefix string) iter.Seq2[string, error] {
	return scanKeysOf(s.scan(ctx, "ScanKeys", prefix, false))
}

// scan runs Scan (with values) or ScanKeys (without), in a span named name.
func (s *EtcdStorage) scan(ctx context.Context, name, prefix string, values bool) iter.Seq2[*StorageEntry, error] {
	return func(yield func(*StorageEntry, error) bool) {
		ctx, span := s.tracer.Start(ctx, "EtcdStorage "+name, trace.WithAttributes(attribute.String("realm.etcd.prefix", prefix)))
		defer span.End()

		logging.Ctx(ctx).DebugCtx(ctx).Str("prefix", prefix).Msg("scan operation")

		fail := func(err error) {
			recordError(span, err)
			yield(nil, err)
		}
		if err := ValidatePath(prefix); err != nil {
			fail(err)
			return
		}
		prefix = scanPrefix(prefix)
		n := 0
		defer func() { span.SetAttributes(attribute.Int("realm.etcd.entries", n)) }()
		// every page after the first reads the first one's revision, so the
		// scan sees one snapshot
		var rev int64
		for _, r := range scanRanges(prefix) {
			start, end := s.prefix+r[0], s.prefix+r[1]
			for {
				opts := []clientv3.OpOption{clientv3.WithRange(end), clientv3.WithLimit(etcdScanPage)}
				if !values {
					opts = append(opts, clientv3.WithKeysOnly(), clientv3.WithLimit(etcdListPage))
				}
				if rev != 0 {
					opts = append(opts, clientv3.WithRev(rev))
				}
				resp, err := s.client.Get(ctx, start, opts...)
				if err != nil {
					fail(err)
					return
				}
				rev = resp.Header.Revision
				for _, kv := range resp.Kvs {
					e := &StorageEntry{Key: string(kv.Key[len(s.prefix):]), Value: kv.Value, Version: uint64(kv.ModRevision)}
					if scanSkips(prefix, e.Key) {
						continue
					}
					n++
					if !yield(e, nil) {
						return
					}
				}
				if !resp.More || len(resp.Kvs) == 0 {
					break
				}
				// the next key after the last one read
				start = string(resp.Kvs[len(resp.Kvs)-1].Key) + "\x00"
			}
		}
	}
}

// Txn applies ops atomically if every check holds. A later op on a key
// replaces an earlier one, since etcd refuses a transaction that names a key
// twice.
func (s *EtcdStorage) Txn(ctx context.Context, checks []Check, ops []Op) error {
	ctx, span := s.tracer.Start(ctx, "EtcdStorage Txn", trace.WithAttributes(attribute.Int("realm.etcd.checks", len(checks)), attribute.Int("realm.etcd.ops", len(ops))))
	defer span.End()

	for _, k := range append(checkKeys(checks), opKeys(ops)...) {
		if err := ValidatePath(k); err != nil {
			recordError(span, err)
			return err
		}
	}
	if len(checks) == 0 && len(ops) == 0 {
		return nil
	}

	cmps := make([]clientv3.Cmp, len(checks))
	for i, c := range checks {
		// a missing key compares as revision 0
		cmps[i] = clientv3.Compare(clientv3.ModRevision(s.key(c.Key)), "=", int64(c.Version))
	}
	final := map[string]Op{}
	for _, op := range ops {
		final[s.key(op.Key)] = op
	}
	writes := make([]clientv3.Op, 0, len(final))
	// in key order, so the changes of one transaction are reported in order
	for _, k := range slices.Sorted(maps.Keys(final)) {
		if v := final[k].Value; v != nil {
			writes = append(writes, clientv3.OpPut(k, string(v)))
		} else {
			writes = append(writes, clientv3.OpDelete(k))
		}
	}

	resp, err := s.client.Txn(ctx).If(cmps...).Then(writes...).Commit()
	if err != nil {
		err = etcdLimitError(err, max(len(cmps), len(writes)))
		recordError(span, err)
		return err
	}
	if !resp.Succeeded {
		return ErrConflict
	}
	return nil
}

// etcdLimitError explains the errors with which etcd refuses a request that
// exceeds the cluster's limits, wrapping ErrTooLarge.
func etcdLimitError(err error, ops int) error {
	switch {
	case errors.Is(err, rpctypes.ErrTooManyOps):
		return fmt.Errorf("%w: it needs %d operations in one transaction, more than the etcd cluster allows (its --max-txn-ops, 128 by default): %w", ErrTooLarge, ops, err)
	case errors.Is(err, rpctypes.ErrRequestTooLarge):
		return fmt.Errorf("%w: it is more than the etcd cluster accepts in one request (its --max-request-bytes, 1.5 MiB by default): %w", ErrTooLarge, err)
	}
	return err
}

// Watch reports every change committed after it is called, by any server
// sharing the cluster, from an etcd watch on realm's prefix. It restarts the
// watch where it left off when etcd ends it (when the member it is connected
// to loses the cluster's leader, say), and reports a change to "/" when it
// cannot tell what changed in between: the revisions it needed were
// compacted, or the cluster's revision went back (it was restored from an
// older backup), so that its revisions no longer match the ones reported.
func (s *EtcdStorage) Watch(ctx context.Context) <-chan Change {
	return s.feed.watch(ctx, s.startWatcher)
}

// WatchRevisions implements [Resumable]. It reports missed changes where
// Watch reports a change to "/" for them.
func (s *EtcdStorage) WatchRevisions(ctx context.Context) <-chan Revision {
	return s.feed.watchRevisions(ctx, s.startWatcher)
}

// startWatcher returns the session of a Watch that is starting (see
// startSession).
func (s *EtcdStorage) startWatcher(ctx context.Context, fw *feedWatch) feedSession {
	w := &etcdWatcher{s: s, fw: fw, asked: make(chan struct{}, 1)}
	head, err := s.head(ctx)
	if err != nil {
		w.lost = true
		return w
	}
	w.last = head
	w.confirmed.Store(head)
	// fails only once ctx is done, when the Watch reports nothing more
	_ = fw.send(ctx, Revision{Rev: head})
	return w
}

// head returns the cluster's current revision.
func (s *EtcdStorage) head(ctx context.Context) (uint64, error) {
	ctx, cancel := context.WithTimeout(ctx, etcdTimeout)
	defer cancel()
	resp, err := s.client.Get(ctx, s.prefix+"/", clientv3.WithCountOnly())
	if err != nil {
		return 0, err
	}
	return uint64(resp.Header.Revision), nil
}

// Head implements [Resumable].
func (s *EtcdStorage) Head(ctx context.Context) (uint64, error) {
	head, err := s.head(ctx)
	if err != nil {
		return 0, err
	}
	s.hasten(head)
	return head, nil
}

// hasten has every running Watch learn soon whether it has every change up
// to rev. Left to itself, a Watch learns of the revisions that changed none
// of realm's keys every etcdProgressInterval.
func (s *EtcdStorage) hasten(rev uint64) {
	s.feed.eachSession(func(fs feedSession) { fs.(*etcdWatcher).hasten(rev) })
}

// ChangedSince implements [Resumable]. It lists the keys written after rev,
// and replays the deletions after it from etcd's history: the listing cannot
// show a key that was created and then deleted.
func (s *EtcdStorage) ChangedSince(ctx context.Context, rev uint64, root string, limit int) (Changes, error) {
	ctx, span := s.tracer.Start(ctx, "EtcdStorage ChangedSince", trace.WithAttributes(attribute.String("realm.etcd.root", root)))
	defer span.End()

	if err := ValidatePath(root); err != nil {
		recordError(span, err)
		return Changes{}, err
	}
	root = etcdPath(root)
	head, err := s.Head(ctx)
	if err != nil {
		recordError(span, err)
		return Changes{}, err
	}
	if head <= rev {
		return Changes{Head: head}, nil
	}
	since := signedRevision(rev)

	changed := map[string]struct{}{}
	// note adds key when it is a path ChangedSince reports
	note := func(key []byte) {
		path := string(key[len(s.prefix):])
		if !IsReservedPath(path) && (strings.HasPrefix(path, root) || strings.HasPrefix(root, path)) {
			changed[path] = struct{}{}
		}
	}

	// the root and what is below it, then each key above it
	ranges := scanRanges(root)
	for _, a := range consultedAncestors(root) {
		ranges = append(ranges, [2]string{a, a + "\x00"})
	}
	for _, r := range ranges {
		resp, err := s.client.Get(ctx, s.prefix+r[0], clientv3.WithRange(s.prefix+r[1]), clientv3.WithRev(int64(head)),
			clientv3.WithMinModRev(since+1), clientv3.WithKeysOnly(), clientv3.WithLimit(int64(limit)+1))
		if err != nil {
			recordError(span, err)
			return Changes{}, err
		}
		for _, kv := range resp.Kvs {
			note(kv.Key)
		}
		if resp.More || len(changed) > limit {
			return Changes{Head: head, TooMany: true}, nil
		}
	}
	for key, err := range s.deletions(ctx, since, int64(head)) {
		if ctx.Err() != nil {
			recordError(span, ctx.Err())
			return Changes{}, ctx.Err()
		}
		if err != nil {
			recordError(span, err)
			if !errors.Is(err, rpctypes.ErrCompacted) {
				logging.Ctx(ctx).WarnCtx(ctx).Str("error", err.Error()).Msg("could not replay etcd's history")
			}
			return Changes{Head: head, Unknown: true}, nil
		}
		note(key)
		if len(changed) > limit {
			return Changes{Head: head, TooMany: true}, nil
		}
	}
	return Changes{Head: head, Keys: slices.Collect(maps.Keys(changed))}, nil
}

// deletions yields the etcd key of each of realm's entries deleted after the
// revision since, up to the revision head, replaying etcd's history. It ends
// after a failure, which it yields; the error wraps rpctypes.ErrCompacted
// when etcd no longer has the history.
//
// It opens a watch stream of its own. Through the client's Watch, it would
// share the feed's, on which etcd confirms no progress to either while the
// other is behind; and that client leaves a stream open for good when
// progress is requested of a watch that is just ending.
func (s *EtcdStorage) deletions(ctx context.Context, since, head int64) iter.Seq2[[]byte, error] {
	return func(yield func([]byte, error) bool) {
		ctx, cancel := context.WithTimeout(clientv3.WithRequireLeader(ctx), etcdReplayTimeout)
		var asking sync.WaitGroup
		defer asking.Wait()
		defer cancel() // which ends the stream

		stream, err := etcdserverpb.NewWatchClient(s.client.ActiveConnection()).Watch(ctx)
		if err != nil {
			yield(nil, rpctypes.Error(err))
			return
		}
		all := s.prefix + "/"
		// when a Send fails, Recv returns why
		_ = stream.Send(&etcdserverpb.WatchRequest{RequestUnion: &etcdserverpb.WatchRequest_CreateRequest{CreateRequest: &etcdserverpb.WatchCreateRequest{
			Key:           []byte(all),
			RangeEnd:      []byte(clientv3.GetPrefixRangeEnd(all)),
			StartRevision: since + 1,
			Filters:       []etcdserverpb.WatchCreateRequest_FilterType{etcdserverpb.WatchCreateRequest_NOPUT},
		}}})
		asking.Go(func() {
			tick := time.NewTicker(etcdReplayAsk)
			defer tick.Stop()
			for {
				select {
				case <-ctx.Done():
					return
				case <-tick.C:
					_ = stream.Send(&etcdserverpb.WatchRequest{RequestUnion: &etcdserverpb.WatchRequest_ProgressRequest{ProgressRequest: &etcdserverpb.WatchProgressRequest{}}})
				}
			}
		})
		created := false
		for {
			resp, err := stream.Recv()
			switch {
			case err != nil:
				err = rpctypes.Error(err)
			case resp.CompactRevision != 0:
				err = rpctypes.ErrCompacted
			case resp.Canceled:
				err = fmt.Errorf("etcd refused the watch: %s", resp.CancelReason)
			}
			if err != nil {
				yield(nil, err)
				return
			}
			if resp.Created {
				created = true
				continue
			}
			for _, ev := range resp.Events {
				if ev.Kv.ModRevision > head {
					return
				}
				if !yield(ev.Kv.Key, nil) {
					return
				}
			}
			// A response without events says up to where etcd has sent them
			// all. An early one does not: until etcd says that it created the
			// watch, it holds the watch's events back, but not these.
			if created && len(resp.Events) == 0 && resp.Header.GetRevision() >= head {
				return
			}
		}
	}
}

// etcdWatcher is a Watch's session: one etcd watch at a time.
type etcdWatcher struct {
	s  *EtcdStorage
	fw *feedWatch
	// last is the revision up to which every change has been reported.
	last uint64
	// lost is set when changes may have been missed.
	lost bool
	// confirmed is the revision up to which etcd has confirmed delivering
	// every change; probe reads it while run updates it.
	confirmed atomic.Uint64
	// rewound is set by probe when the cluster's revision went below
	// confirmed.
	rewound atomic.Bool
	// wanted is the highest revision hasten was given, and asked, which holds
	// one signal, wakes probe to look at it. Only hasten sets wanted, with
	// the feed's lock held.
	wanted atomic.Uint64
	asked  chan struct{}
}

var (
	etcdFeedRestarts, _ = meter.Int64Counter(
		"realm.etcd.feed.restarts",
		metric.WithDescription("Times the etcd change feed's watch ended and was restarted."),
		metric.WithUnit("{restart}"))
	etcdFeedAgeGauge, _ = meter.Float64ObservableGauge(
		"realm.etcd.feed.age",
		metric.WithDescription("Seconds since the etcd change feed was last found current; it grows while the feed cannot reach the cluster."),
		metric.WithUnit("s"))
)

// run runs one etcd watch from the revision after w.last, reporting its
// changes, until etcd ends it or ctx is done. It implements feedSession.
func (w *etcdWatcher) run(ctx context.Context) error {
	if w.lost {
		head, err := w.s.head(ctx)
		if err != nil {
			return err
		}
		if err := w.fw.send(ctx, Revision{Rev: head, Missed: true}); err != nil {
			return err
		}
		w.last, w.lost = head, false
		w.confirmed.Store(head)
	}

	// a member that loses the cluster's leader ends the watch, rather than
	// holding it silently while it misses changes
	wctx, cancel := context.WithCancel(clientv3.WithRequireLeader(ctx))
	probed := make(chan struct{})
	defer func() {
		cancel()
		<-probed
	}()
	changes := w.s.client.Watch(wctx, w.s.prefix+"/", clientv3.WithPrefix(), clientv3.WithRev(int64(w.last)+1))
	go func() {
		defer close(probed)
		w.probe(wctx, cancel)
	}()
	for {
		resp, ok := <-changes
		if !ok {
			if err := ctx.Err(); err != nil {
				return err
			}
			if w.rewound.Swap(false) {
				// etcd would hold a watch from a revision it has not
				// reached, skipping the changes below it
				w.lost = true
				return errors.New("the cluster's revision went back; it was restored from an older backup")
			}
			return errors.New("the watch closed")
		}
		if err := resp.Err(); err != nil {
			if errors.Is(err, rpctypes.ErrCompacted) || errors.Is(err, rpctypes.ErrFutureRev) {
				w.lost = true
			}
			return err
		}
		for _, r := range w.revisions(resp.Events) {
			if err := w.fw.send(ctx, r); err != nil {
				return err
			}
			w.last = r.Rev
		}
		if resp.IsProgressNotify() {
			// every change up to the revision etcd was at has been delivered
			if at := uint64(resp.Header.Revision); at > w.last {
				if err := w.fw.send(ctx, Revision{Rev: at}); err != nil {
					return err
				}
				w.last = at
			}
			w.confirmed.Store(w.last)
			w.fw.caughtUp()
		} else if w.last > w.confirmed.Load() {
			w.confirmed.Store(w.last)
		}
	}
}

// revisions returns events, one response's in the order etcd sent them, by
// the revision that made them. A response holds every event of its revisions.
func (w *etcdWatcher) revisions(events []*clientv3.Event) []Revision {
	var revisions []Revision
	for _, ev := range events {
		revisions = addChange(revisions, uint64(ev.Kv.ModRevision), strings.TrimPrefix(string(ev.Kv.Key), w.s.prefix))
	}
	return revisions
}

// hasten has probe find out soon whether the watch has every change up to
// rev. The caller holds the feed's lock.
func (w *etcdWatcher) hasten(rev uint64) {
	if rev <= w.confirmed.Load() {
		return
	}
	w.wanted.Store(max(rev, w.wanted.Load()))
	select {
	case w.asked <- struct{}{}:
	default: // probe has yet to take the last signal, and will see wanted
	}
}

// probe checks, every etcdProgressInterval until ctx is done, that the watch
// is current: that the cluster answers, and that it has committed nothing
// past the revision the watch has confirmed. When it has, probe asks etcd for
// a progress notification, which watch receives once it has every change.
// (etcd answers that request only once its revision has reached the watch's
// next one, so on a quiet cluster the first check is what finds the watch
// current.) When the cluster's revision is below the confirmed one, probe
// sets rewound and ends the watch with stop.
//
// In between, it asks for progress as soon as hasten wants a revision, and
// again until the watch has confirmed it, for at most etcdProgressInterval.
func (w *etcdWatcher) probe(ctx context.Context, stop context.CancelFunc) {
	tick := time.NewTicker(etcdProgressInterval)
	defer tick.Stop()
	var giveUp time.Time
	for {
		var askAgain <-chan time.Time
		if w.wanted.Load() > w.confirmed.Load() && time.Now().Before(giveUp) {
			w.requestProgress(ctx)
			askAgain = time.After(etcdSyncInterval)
		}
		select {
		case <-ctx.Done():
			return
		case <-w.asked:
			giveUp = time.Now().Add(etcdProgressInterval)
			continue
		case <-askAgain:
			continue
		case <-tick.C:
		}
		// read before head: confirmed only grows, and a read of the head
		// issued after etcd confirmed a revision cannot return a lower one
		// unless the cluster went back
		confirmed := w.confirmed.Load()
		head, err := w.s.head(ctx)
		if err != nil {
			continue
		}
		if head < confirmed {
			w.rewound.Store(true)
			stop()
			return
		}
		if head == confirmed {
			w.fw.caughtUp()
			continue
		}
		w.requestProgress(ctx)
	}
}

// requestProgress asks etcd for a progress notification of the watch, whose
// stream the metadata of ctx, a context of the watch's, selects. A request
// that fails is made again at the next check.
func (w *etcdWatcher) requestProgress(ctx context.Context) {
	ctx, cancel := context.WithTimeout(ctx, etcdTimeout)
	defer cancel()
	_ = w.s.client.RequestProgress(ctx)
}

// Health implements HealthReporter. It fails while a Watch has gone longer
// than etcdFeedStaleAfter without being found current: the server may be
// missing other servers' changes, and its streams with them.
func (s *EtcdStorage) Health() error {
	return s.feed.health()
}

// Close stops every Watch and closes the connection to the cluster.
func (s *EtcdStorage) Close(ctx context.Context) error {
	return s.feed.close(func() error {
		err := s.client.Close()
		if errors.Is(err, context.Canceled) {
			err = nil
		}
		return err
	})
}
