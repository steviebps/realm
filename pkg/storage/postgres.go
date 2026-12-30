package storage

import (
	"context"
	"errors"
	"fmt"
	"iter"
	"net"
	"net/url"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/steviebps/realm/helper/logging"
	"github.com/steviebps/realm/utils"
	"go.opentelemetry.io/otel"
	"go.opentelemetry.io/otel/attribute"
	"go.opentelemetry.io/otel/metric"
	"go.opentelemetry.io/otel/trace"
)

// PostgresStorage stores entries in PostgreSQL. It is Transactional and
// Watchable, so any number of servers can share one database: writes are
// version-checked in the database, and every server learns of every change
// through LISTEN/NOTIFY. It is Resumable from the records it keeps of its
// last changeRetention revisions.
//
// Every write gets the next value of one database-wide revision counter.
// Taking the counter locks it until the write commits, so revisions commit in
// order and a reader that has seen revision N has seen everything before it.
type PostgresStorage struct {
	pool   *pgxpool.Pool
	tracer trace.Tracer
	feed   *changeFeed
}

var (
	_ Transactional  = (*PostgresStorage)(nil)
	_ Resumable      = (*PostgresStorage)(nil)
	_ HealthReporter = (*PostgresStorage)(nil)
	_ Scanner        = (*PostgresStorage)(nil)
)

const (
	// notifyChannel is the LISTEN/NOTIFY channel that announces commits.
	notifyChannel = "realm_changes"
	// lockClass namespaces realm's advisory locks: the first key of the
	// two-key pg_advisory_xact_lock form.
	lockClass = 0x7265616c // "real"
	// migrationLock serializes schema creation when servers start together.
	migrationLock = 0
	// changeRetention is how many revisions of change records are kept for
	// servers catching up after a lost connection, and for ChangedSince.
	changeRetention = 10000
	// maxCatchUp is the most changes a Watch replays one by one; beyond it,
	// it reports a change to "/" instead.
	maxCatchUp = 1000
)

var (
	// watchPollInterval is how often a Watch checks for changes when no
	// notification arrives, in case one was lost.
	watchPollInterval = 5 * time.Second
	// watchRetryInterval is how long a Watch first waits before reconnecting;
	// the wait doubles up to maxWatchRetryInterval.
	watchRetryInterval    = time.Second
	maxWatchRetryInterval = 30 * time.Second
	// pruneInterval is how often a Watch deletes old change records.
	pruneInterval = 10 * time.Minute
	// feedTimeout bounds every round trip on a Watch's connection (LISTEN, a
	// catch-up, a prune) and every attempt to connect it. A connection that
	// does not answer in time is treated as dead and replaced, so a database
	// or network that stops responding without closing the connection cannot
	// stall the feed.
	feedTimeout = 10 * time.Second
	// feedStaleAfter is how long a Watch may go without catching up with the
	// database before Health reports it.
	feedStaleAfter = 30 * time.Second
)

// postgresConnectTimeout is the default connect_timeout: an attempt that hangs
// keeps its place in the pool after its request has given up.
const postgresConnectTimeout = 5 * time.Second

// keepAlive probes idle connections, so the operating system notices a
// database host that has gone away within about half a minute.
var keepAlive = net.KeepAliveConfig{Enable: true, Idle: 15 * time.Second, Interval: 5 * time.Second, Count: 3}

var (
	// postgresScanPage is the most entries, with their values, that Scan
	// reads per query.
	postgresScanPage = 256
	// postgresScanPageBytes ends a page of Scan with the entry whose value
	// brings the page's values to this many bytes, so that a scan holds
	// about this much, plus one entry, however large the entries are.
	postgresScanPageBytes = 1 << 20
	// postgresScanKeysPage is how many keys ScanKeys reads per query.
	postgresScanKeysPage = 4096
)

// sessionDefaults are settings realm gives its sessions when nothing else has
// set them (the server's configuration, the database or role, or the
// connection string). They bound how long a session that died in the middle
// of a transaction, or a statement waiting on a lock, can hold the locks that
// every write needs, such as the revision counter.
var sessionDefaults = [][2]string{
	{"idle_in_transaction_session_timeout", "30s"},
	{"lock_timeout", "15s"},
	{"statement_timeout", "30s"},
}

const schema = `
CREATE TABLE IF NOT EXISTS realm_entries (
	key   text COLLATE "C" PRIMARY KEY,
	value bytea NOT NULL,
	rev   bigint NOT NULL
);
CREATE TABLE IF NOT EXISTS realm_changes (
	rev bigint NOT NULL,
	key text COLLATE "C" NOT NULL,
	PRIMARY KEY (rev, key)
);
CREATE TABLE IF NOT EXISTS realm_revision (
	id  boolean PRIMARY KEY DEFAULT true CHECK (id),
	rev bigint NOT NULL
);
` + seedRevision

// seedRevision creates the revision counter's row.
const seedRevision = `INSERT INTO realm_revision (id, rev) VALUES (true, 0) ON CONFLICT DO NOTHING;`

// passwordParam finds a password, or an SSL key's password, in a
// connection string: a keyword, or a URL's query parameter.
var passwordParam = regexp.MustCompile(`(?i)(^|[\s?&])(ssl)?password\s*=`)

// postgresURL returns the connection string that the option url gives: a
// reference resolved, or a string written into the config, which may not
// hold a password. Its errors never show the string.
func postgresURL(v string) (string, error) {
	s, isRef, err := utils.ResolveRef(v)
	if err != nil {
		return "", fmt.Errorf("postgres 'url': %w", err)
	}
	if isRef || !holdsPassword(s) {
		return s, nil
	}
	return "", errors.New("postgres 'url' holds a password, written into the config: make the whole url a reference, " +
		"such as ${REALM_POSTGRES_URL} or ${file:/run/secrets/postgres_url}, or leave the password out of it and set PGPASSWORD or a passfile (PGPASSFILE)")
}

// holdsPassword reports whether the connection string s holds a password:
// in a URL's user info, or as a password or sslpassword keyword or
// parameter. User info that does not parse is taken for one.
func holdsPassword(s string) bool {
	if passwordParam.MatchString(s) {
		return true
	}
	if !strings.HasPrefix(s, "postgres://") && !strings.HasPrefix(s, "postgresql://") {
		return false
	}
	u, err := url.Parse(s)
	if err != nil {
		return strings.Contains(s, "@")
	}
	for k := range u.Query() {
		// keys as the driver reads them, decoded: pass%77ord is password
		if k = strings.ToLower(k); k == "password" || k == "sslpassword" {
			return true
		}
	}
	password, _ := u.User.Password()
	// a "#" or "/" in a password ends the user info early when unescaped
	return password != "" || strings.Contains(u.Host, "@") || strings.Contains(u.Fragment, "@")
}

// NewPostgresStorage creates PostgreSQL-backed storage, creating its tables
// if needed. Options:
//
//	url        connection string (postgres://user@host:5432/db?sslmode=…),
//	           or a reference to one (utils.ResolveRef); when empty, the
//	           standard PG* environment variables are used
//	max_conns  optional maximum size of the connection pool; when empty, the
//	           url's pool_max_conns, or else the larger of 4 and the number
//	           of CPUs
//
// Each watch (WatchRevisions) holds a connection outside the pool.
//
// Connecting to an address times out after 5 seconds, unless connect_timeout in
// the url, or PGCONNECT_TIMEOUT, sets another number (0 counts as unset).
//
// A url written into the config may not hold a password: make the whole
// url a reference, or leave the password out of it and set PGPASSWORD or a
// passfile (PGPASSFILE).
// Watching needs one connection that is not behind a transaction-pooling
// proxy (such as PgBouncer in transaction mode), because LISTEN holds a
// session.
//
// Creating the tables needs the CREATE privilege on the schema; once they
// exist, a role with SELECT, INSERT, UPDATE, and DELETE on them suffices.
// Sessions get the timeouts in sessionDefaults unless the server, database,
// role, or url sets them.
func NewPostgresStorage(conf map[string]string) (Storage, error) {
	cfg, err := postgresConfig(conf)
	if err != nil {
		return nil, err
	}

	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()
	pool, err := pgxpool.NewWithConfig(ctx, cfg)
	if err != nil {
		return nil, fmt.Errorf("could not connect to postgres: %w", err)
	}
	if err := migrate(ctx, pool); err != nil {
		pool.Close()
		return nil, fmt.Errorf("could not create postgres tables: %w", err)
	}

	p := &PostgresStorage{
		pool:   pool,
		tracer: otel.Tracer("github.com/steviebps/realm"),
		feed: newChangeFeed(feedConfig{
			name:       "postgres",
			retry:      &watchRetryInterval,
			maxRetry:   &maxWatchRetryInterval,
			staleAfter: &feedStaleAfter,
			restarts:   feedReconnects,
			age:        feedAgeGauge,
		}),
	}
	return p, nil
}

func postgresConfig(conf map[string]string) (*pgxpool.Config, error) {
	connString, err := postgresURL(conf["url"])
	if err != nil {
		return nil, err
	}
	cfg, err := pgxpool.ParseConfig(connString)
	if err != nil {
		return nil, fmt.Errorf("invalid postgres 'url': %w", err)
	}
	if v := conf["max_conns"]; v != "" {
		n, err := strconv.ParseInt(v, 10, 32)
		if err != nil || n < 1 {
			return nil, fmt.Errorf("'max_conns' must be a positive integer")
		}
		cfg.MaxConns = int32(n)
	}
	if cfg.ConnConfig.ConnectTimeout == 0 {
		cfg.ConnConfig.ConnectTimeout = postgresConnectTimeout
	}
	// keep connect_timeout, which ParseConfig gave the dialer this replaces
	dialer := &net.Dialer{Timeout: cfg.ConnConfig.ConnectTimeout, KeepAliveConfig: keepAlive}
	cfg.ConnConfig.DialFunc = dialer.DialContext
	cfg.AfterConnect = applySessionDefaults
	return cfg, nil
}

// applySessionDefaults gives a new connection each of sessionDefaults that
// nothing else has set. It is best effort: a server that refuses it (one
// that is only compatible with Postgres, say) runs without the timeouts.
func applySessionDefaults(ctx context.Context, conn *pgx.Conn) error {
	names := make([]string, len(sessionDefaults))
	values := make([]string, len(sessionDefaults))
	for i, d := range sessionDefaults {
		names[i], values[i] = d[0], d[1]
	}
	_, _ = conn.Exec(ctx, `SELECT set_config(s.name, d.value, false)
		FROM pg_settings s JOIN unnest($1::text[], $2::text[]) AS d(name, value) ON s.name = d.name
		WHERE s.source = 'default'`, names, values)
	return nil
}

// migrate creates realm's tables. When they already exist, as on every start
// but the first, it changes no schema, so a role without the CREATE privilege
// can run realm.
func migrate(ctx context.Context, pool *pgxpool.Pool) error {
	var exist bool
	if err := pool.QueryRow(ctx, `SELECT to_regclass('realm_entries') IS NOT NULL
		AND to_regclass('realm_changes') IS NOT NULL
		AND to_regclass('realm_revision') IS NOT NULL`).Scan(&exist); err != nil {
		return err
	}
	if exist {
		var seeded bool
		if err := pool.QueryRow(ctx, "SELECT EXISTS (SELECT 1 FROM realm_revision)").Scan(&seeded); err != nil || seeded {
			return err
		}
		_, err := pool.Exec(ctx, seedRevision)
		return err
	}
	return pgx.BeginTxFunc(ctx, pool, readCommitted, func(tx pgx.Tx) error {
		if _, err := tx.Exec(ctx, "SELECT pg_advisory_xact_lock($1, $2)", lockClass, migrationLock); err != nil {
			return err
		}
		_, err := tx.Exec(ctx, schema)
		return err
	})
}

// readCommitted is the isolation of every transaction: commit relies on its
// re-reading the revision counter after waiting for the counter's lock, which
// REPEATABLE READ and SERIALIZABLE (should the database default to them)
// refuse with serialization failures.
var readCommitted = pgx.TxOptions{IsoLevel: pgx.ReadCommitted}

func key(k string) string {
	return utils.EnsureTrailingSlash(k)
}

// Get implements [Storage].
func (p *PostgresStorage) Get(ctx context.Context, logicalPath string) (*StorageEntry, error) {
	ctx, span := p.tracer.Start(ctx, "PostgresStorage Get", trace.WithAttributes(attribute.String("realm.postgres.logicalPath", logicalPath)))
	defer span.End()

	logging.Ctx(ctx).DebugCtx(ctx).Str("logicalPath", logicalPath).Msg("get operation")

	if err := ValidatePath(logicalPath); err != nil {
		recordError(span, err)
		return nil, err
	}

	e := &StorageEntry{Key: logicalPath}
	err := p.pool.QueryRow(ctx, "SELECT value, rev FROM realm_entries WHERE key = $1", key(logicalPath)).Scan(&e.Value, &e.Version)
	if errors.Is(err, pgx.ErrNoRows) {
		return nil, &NotFoundError{Key: logicalPath}
	}
	if err != nil {
		recordError(span, err)
		return nil, err
	}
	return e, nil
}

// Put implements [Storage].
func (p *PostgresStorage) Put(ctx context.Context, e StorageEntry) error {
	ctx, span := p.tracer.Start(ctx, "PostgresStorage Put", trace.WithAttributes(attribute.String("realm.postgres.entry.key", e.Key)))
	defer span.End()

	logging.Ctx(ctx).DebugCtx(ctx).Str("logicalPath", e.Key).Msg("put operation")

	if err := ValidatePath(e.Key); err != nil {
		recordError(span, err)
		return err
	}
	value := e.Value
	if value == nil {
		// a nil Value deletes in a transaction; Put always stores
		value = []byte{}
	}
	err := p.commit(ctx, nil, []Op{{Key: e.Key, Value: value}}, false)
	if err != nil {
		recordError(span, err)
	}
	return err
}

// Delete implements [Storage].
func (p *PostgresStorage) Delete(ctx context.Context, logicalPath string) error {
	ctx, span := p.tracer.Start(ctx, "PostgresStorage Delete", trace.WithAttributes(attribute.String("realm.postgres.logicalPath", logicalPath)))
	defer span.End()

	logging.Ctx(ctx).DebugCtx(ctx).Str("logicalPath", logicalPath).Msg("delete operation")

	if err := ValidatePath(logicalPath); err != nil {
		recordError(span, err)
		return err
	}
	err := p.commit(ctx, nil, []Op{{Key: logicalPath}}, true)
	if err != nil {
		recordError(span, err)
	}
	return err
}

// List returns the names directly beneath prefix: "." when an entry exists at
// prefix itself, and "<child>/" for each child that has entries.
func (p *PostgresStorage) List(ctx context.Context, prefix string) ([]string, error) {
	ctx, span := p.tracer.Start(ctx, "PostgresStorage List", trace.WithAttributes(attribute.String("realm.postgres.prefix", prefix)))
	defer span.End()

	logging.Ctx(ctx).DebugCtx(ctx).Str("prefix", prefix).Msg("list operation")

	if err := ValidatePath(prefix); err != nil {
		recordError(span, err)
		return nil, err
	}

	lower := key(prefix)
	// keys beginning with lower sort below lower with its final "/"
	// replaced by the next byte, "0" (the column uses byte order)
	upper := strings.TrimSuffix(lower, "/") + "0"
	rows, err := p.pool.Query(ctx, `SELECT DISTINCT CASE WHEN key = $1 THEN '.'
		ELSE split_part(substr(key, length($1) + 1), '/', 1) || '/' END AS name
		FROM realm_entries WHERE key >= $1 AND key < $2 ORDER BY name`, lower, upper)
	if err != nil {
		recordError(span, err)
		return nil, err
	}
	names, err := pgx.CollectRows(rows, pgx.RowTo[string])
	if err != nil {
		recordError(span, err)
		return nil, err
	}
	if names == nil {
		names = []string{}
	}
	return names, nil
}

// Scan yields the entry at prefix and every entry below it, in key order (see
// Scanner). It reads a page of entries per query (at most postgresScanPage,
// and about postgresScanPageBytes), and holds only the page it is yielding:
// none of the pool's connections. At "/", it skips the range under
// ReservedPrefix in the index rather than reading and discarding realm's
// metadata.
func (p *PostgresStorage) Scan(ctx context.Context, prefix string) iter.Seq2[*StorageEntry, error] {
	return p.scan(ctx, "Scan", prefix, true)
}

// ScanKeys yields the keys Scan would yield, reading only the key index, a
// page of postgresScanKeysPage per query.
func (p *PostgresStorage) ScanKeys(ctx context.Context, prefix string) iter.Seq2[string, error] {
	return scanKeysOf(p.scan(ctx, "ScanKeys", prefix, false))
}

// scanQuery reads a page of entries in key order: of the first $3 from the
// key $1 (with ">=") or after it (with ">") and before the key $2, those up
// to the one that brings their sizes to $4 bytes. Its first argument is the
// columns read, its second the comparison with $1, and its third an entry's
// size. Each row ends with how many entries the page was cut from.
const scanQuery = `SELECT %[1]s, found FROM (
	SELECT %[1]s, count(*) OVER () AS found, sum(%[3]s) OVER (ORDER BY key) - %[3]s AS before
	FROM (SELECT %[1]s FROM realm_entries WHERE key %[2]s $1 AND key < $2 ORDER BY key LIMIT $3) AS page
) AS sized WHERE before < $4 ORDER BY key`

// scan runs Scan (with values) or ScanKeys (without), in a span named name.
func (p *PostgresStorage) scan(ctx context.Context, name, prefix string, values bool) iter.Seq2[*StorageEntry, error] {
	return func(yield func(*StorageEntry, error) bool) {
		ctx, span := p.tracer.Start(ctx, "PostgresStorage "+name, trace.WithAttributes(attribute.String("realm.postgres.prefix", prefix)))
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
		// keys alone are small: their pages are cut by count only
		cols, size, limit := "key", "0", postgresScanKeysPage
		if values {
			cols, size, limit = "key, value, rev", "octet_length(value)", postgresScanPage
		}
		n := 0
		defer func() { span.SetAttributes(attribute.Int("realm.postgres.entries", n)) }()
		for _, r := range scanRanges(prefix) {
			from, op := r[0], ">="
			for {
				rows, err := p.pool.Query(ctx, fmt.Sprintf(scanQuery, cols, op, size), from, r[1], limit, postgresScanPageBytes)
				if err != nil {
					fail(err)
					return
				}
				found := 0
				// CollectRows gives the connection back before any entry is
				// yielded (see Scanner).
				page, err := pgx.CollectRows(rows, func(row pgx.CollectableRow) (*StorageEntry, error) {
					e := &StorageEntry{}
					if values {
						return e, row.Scan(&e.Key, &e.Value, &e.Version, &found)
					}
					return e, row.Scan(&e.Key, &found)
				})
				if err != nil {
					fail(err)
					return
				}
				for _, e := range page {
					if scanSkips(prefix, e.Key) {
						continue
					}
					n++
					if !yield(e, nil) {
						return
					}
				}
				if len(page) == found && found < limit {
					break
				}
				from, op = page[len(page)-1].Key, ">"
			}
		}
	}
}

// Txn applies ops atomically if every check holds.
func (p *PostgresStorage) Txn(ctx context.Context, checks []Check, ops []Op) error {
	ctx, span := p.tracer.Start(ctx, "PostgresStorage Txn", trace.WithAttributes(attribute.Int("realm.postgres.checks", len(checks)), attribute.Int("realm.postgres.ops", len(ops))))
	defer span.End()

	for _, k := range append(checkKeys(checks), opKeys(ops)...) {
		if err := ValidatePath(k); err != nil {
			recordError(span, err)
			return err
		}
	}
	err := p.commit(ctx, checks, ops, false)
	if err != nil && !errors.Is(err, ErrConflict) {
		recordError(span, err)
	}
	return err
}

// commit runs one write transaction in two round trips (plus BEGIN and
// COMMIT): one that locks the keys and reads the checked versions, and one
// that writes. When mustExist is set, deleting a key that does not exist
// returns a NotFoundError (Storage.Delete's contract).
func (p *PostgresStorage) commit(ctx context.Context, checks []Check, ops []Op, mustExist bool) error {
	return conflictError(pgx.BeginTxFunc(ctx, p.pool, readCommitted, func(tx pgx.Tx) error {
		// Lock every key involved, in a fixed order so transactions cannot
		// deadlock. Advisory locks also cover keys that do not exist yet,
		// which row locks cannot. A batch runs its statements in order.
		batch := &pgx.Batch{}
		locks := lockOrder(normalize(append(checkKeys(checks), opKeys(ops)...)))
		for _, id := range locks {
			batch.Queue("SELECT pg_advisory_xact_lock($1, $2)", lockClass, int32(id))
		}
		current := map[string]uint64{}
		if len(checks) > 0 {
			batch.Queue("SELECT key, rev FROM realm_entries WHERE key = ANY($1)", normalize(checkKeys(checks))).Query(func(rows pgx.Rows) error {
				var k string
				var v uint64
				_, err := pgx.ForEachRow(rows, []any{&k, &v}, func() error {
					current[k] = v
					return nil
				})
				return err
			})
		}
		if err := tx.SendBatch(ctx, batch).Close(); err != nil {
			return lockError(err, len(locks))
		}
		for _, c := range checks {
			if current[key(c.Key)] != c.Version {
				return ErrConflict
			}
		}
		if len(ops) == 0 {
			return nil
		}

		// Taking the next revision locks the counter until commit, so
		// revisions commit in order. Later statements read it back.
		const rev = "(SELECT rev FROM realm_revision)"
		batch = &pgx.Batch{}
		batch.Queue("UPDATE realm_revision SET rev = rev + 1")
		for _, op := range ops {
			if op.Value == nil {
				q := batch.Queue("DELETE FROM realm_entries WHERE key = $1", key(op.Key))
				if mustExist {
					q.Exec(func(tag pgconn.CommandTag) error {
						if tag.RowsAffected() == 0 {
							return &NotFoundError{Key: op.Key}
						}
						return nil
					})
				}
				continue
			}
			batch.Queue(`INSERT INTO realm_entries (key, value, rev) VALUES ($1, $2, `+rev+`)
				ON CONFLICT (key) DO UPDATE SET value = excluded.value, rev = excluded.rev`, key(op.Key), []byte(op.Value))
		}
		batch.Queue("INSERT INTO realm_changes (rev, key) SELECT "+rev+", k FROM unnest($1::text[]) AS k", slices.Compact(slices.Sorted(slices.Values(normalize(opKeys(ops))))))
		batch.Queue("SELECT pg_notify($1, rev::text) FROM realm_revision", notifyChannel)
		return tx.SendBatch(ctx, batch).Close()
	}))
}

// conflictError maps the errors with which Postgres aborts one of two
// transactions that got in each other's way (a serialization failure or a
// deadlock) to ErrConflict, so that Update retries them.
func conflictError(err error) error {
	var pe *pgconn.PgError
	if errors.As(err, &pe) && (pe.Code == "40001" || pe.Code == "40P01") {
		return fmt.Errorf("%w: %w", ErrConflict, err)
	}
	return err
}

// lockShare is how many locks Postgres's lock table, which all its sessions
// share, has room for per transaction by default (max_locks_per_transaction).
const lockShare = 64

// lockError explains the error with which Postgres refuses a transaction whose
// locks its lock table has no room for, wrapping ErrTooLarge. It returns the
// error as it is for a transaction within its lockShare, which is not the one
// that filled the table.
func lockError(err error, locks int) error {
	var pe *pgconn.PgError
	if errors.As(err, &pe) && pe.Code == "53200" && locks > lockShare {
		return fmt.Errorf("%w: it needs %d locks, more than the database has room for (see its max_locks_per_transaction): %w", ErrTooLarge, locks, err)
	}
	return err
}

func checkKeys(checks []Check) []string {
	out := make([]string, len(checks))
	for i, c := range checks {
		out[i] = c.Key
	}
	return out
}

func opKeys(ops []Op) []string {
	out := make([]string, len(ops))
	for i, op := range ops {
		out[i] = op.Key
	}
	return out
}

func normalize(keys []string) []string {
	out := make([]string, len(keys))
	for i, k := range keys {
		out[i] = key(k)
	}
	return out
}

// Watch reports every change committed after it is called, by any server
// sharing the database. Notifications wake it immediately; it also checks
// every few seconds and after reconnecting, and reports a change to "/" when
// it cannot tell exactly what changed while it was disconnected, or when the
// database went back to an earlier revision (restored from a backup, or
// failed over to a replica that missed commits).
func (p *PostgresStorage) Watch(ctx context.Context) <-chan Change {
	return p.feed.watch(ctx, p.startWatcher)
}

// WatchRevisions implements [Resumable]. It reports missed changes where
// Watch reports a change to "/" for them.
func (p *PostgresStorage) WatchRevisions(ctx context.Context) <-chan Revision {
	return p.feed.watchRevisions(ctx, p.startWatcher)
}

// startWatcher returns the session of a Watch that is starting (see
// startSession).
func (p *PostgresStorage) startWatcher(ctx context.Context, fw *feedWatch) feedSession {
	w := &watcher{p: p, fw: fw}
	qctx, cancel := context.WithTimeout(ctx, feedTimeout)
	defer cancel()
	var err error
	if w.last, err = p.Head(qctx); err != nil {
		w.lost = true
		return w
	}
	// fails only once ctx is done, when the Watch reports nothing more
	_ = fw.send(ctx, Revision{Rev: w.last})
	return w
}

// Head implements [Resumable]. A Watch hears of every commit by itself, so
// there is nothing to hasten.
func (p *PostgresStorage) Head(ctx context.Context) (rev uint64, err error) {
	err = p.pool.QueryRow(ctx, "SELECT rev FROM realm_revision").Scan(&rev)
	return rev, err
}

// changedQuery reads, from one snapshot, the current revision, the first
// revision after $1 that still has records, and up to $3 keys changed after
// $1 that are at $2, above it, or below it, but not reserved. Without such
// keys, it returns one row with none. It looks for prefixes with strpos:
// PostgreSQL has starts_with only from version 11.
const changedQuery = `SELECT h.rev, (SELECT min(rev) FROM realm_changes WHERE rev > $1), c.key
	FROM realm_revision h LEFT JOIN LATERAL (
		SELECT DISTINCT key FROM realm_changes
		WHERE rev > $1 AND (strpos(key, $2) = 1 OR strpos($2, key) = 1)
			AND strpos(lower(key), '` + ReservedPrefix + `') <> 1
		LIMIT $3
	) c ON true`

// ChangedSince implements [Resumable].
func (p *PostgresStorage) ChangedSince(ctx context.Context, rev uint64, root string, limit int) (Changes, error) {
	ctx, span := p.tracer.Start(ctx, "PostgresStorage ChangedSince", trace.WithAttributes(attribute.String("realm.postgres.root", root)))
	defer span.End()

	fail := func(err error) (Changes, error) {
		recordError(span, err)
		return Changes{}, err
	}
	if err := ValidatePath(root); err != nil {
		return fail(err)
	}
	rows, err := p.pool.Query(ctx, changedQuery, signedRevision(rev), key(root), limit+1)
	if err != nil {
		return fail(err)
	}
	var c Changes
	var first *uint64
	var k *string
	if _, err := pgx.ForEachRow(rows, []any{&c.Head, &first, &k}, func() error {
		if k != nil {
			c.Keys = append(c.Keys, *k)
		}
		return nil
	}); err != nil {
		return fail(err)
	}
	switch {
	case c.Head > rev && (first == nil || *first != rev+1):
		// revisions are contiguous, so a missing first one means its records
		// were pruned
		return Changes{Head: c.Head, Unknown: true}, nil
	case len(c.Keys) > limit:
		return Changes{Head: c.Head, TooMany: true}, nil
	}
	return c, nil
}

// watcher is a Watch's session: one LISTEN connection at a time.
type watcher struct {
	p  *PostgresStorage
	fw *feedWatch
	// last is the revision up to which every change has been reported.
	last uint64
	// lost is set when changes may have been missed.
	lost      bool
	lastPrune time.Time
}

var (
	feedReconnects, _ = meter.Int64Counter(
		"realm.postgres.feed.reconnects",
		metric.WithDescription("Times the Postgres change feed lost its LISTEN connection."),
		metric.WithUnit("{reconnect}"))
	feedAgeGauge, _ = meter.Float64ObservableGauge(
		"realm.postgres.feed.age",
		metric.WithDescription("Seconds since the Postgres change feed last caught up with the database; it grows while the feed cannot reach the database."),
		metric.WithUnit("s"))
)

// run holds one LISTEN connection, catching up whenever a notification
// arrives or the poll interval passes, until the connection fails or a round
// trip on it takes longer than feedTimeout. It implements feedSession.
func (w *watcher) run(ctx context.Context) error {
	actx, cancel := context.WithTimeout(ctx, feedTimeout)
	pooled, err := w.p.pool.Acquire(actx)
	cancel()
	if err != nil {
		return err
	}
	// the connection carries a LISTEN, so it never returns to the pool
	conn := pooled.Hijack()
	defer func() {
		// bounded, in case the connection stopped answering
		cctx, cancel := context.WithTimeout(context.Background(), feedTimeout)
		defer cancel()
		_ = conn.Close(cctx)
	}()

	lctx, cancel := context.WithTimeout(ctx, feedTimeout)
	_, err = conn.Exec(lctx, "LISTEN "+notifyChannel)
	cancel()
	if err != nil {
		return err
	}
	for {
		// catch up first: notifications sent before LISTEN took effect, or
		// while disconnected, were missed
		if err := w.catchUp(ctx, conn); err != nil {
			return err
		}
		for {
			wctx, cancel := context.WithTimeout(ctx, watchPollInterval)
			n, err := conn.WaitForNotification(wctx)
			cancel()
			// a timeout leaves the connection usable: poll, then wait again
			if err != nil && (ctx.Err() != nil || !pgconn.Timeout(err)) {
				return err
			}
			// a revision an earlier catch-up already reported needs none
			if err != nil || !w.seen(n.Payload) {
				break
			}
		}
	}
}

// seen reports whether a notification's revision was already reported.
func (w *watcher) seen(payload string) bool {
	rev, err := strconv.ParseUint(payload, 10, 64)
	return err == nil && rev <= w.last
}

// catchUp reports the revisions after w.last.
func (w *watcher) catchUp(ctx context.Context, conn *pgx.Conn) error {
	head, revisions, tooMany, err := w.readChanges(ctx, conn)
	if err != nil {
		return err
	}

	switch {
	case head < w.last:
		// The database went back to an earlier revision: it was restored, or
		// failed over to a replica that missed commits. Its revisions no longer
		// match the ones reported, so anything may have changed.
		revisions = []Revision{{Rev: head, Missed: true}}
	case head > w.last:
		// Revisions are contiguous, so a missing first revision means its
		// records were pruned; too many to replay are summarized too.
		if w.lost || tooMany || len(revisions) == 0 || revisions[0].Rev != w.last+1 {
			revisions = []Revision{{Rev: head, Missed: true}}
		}
	default:
		revisions = nil
	}
	for _, r := range revisions {
		if err := w.fw.send(ctx, r); err != nil {
			return err
		}
	}
	w.last = head
	w.lost = false
	w.fw.caughtUp()

	if time.Since(w.lastPrune) > pruneInterval && head > changeRetention {
		w.lastPrune = time.Now()
		pctx, cancel := context.WithTimeout(ctx, feedTimeout)
		_, err := conn.Exec(pctx, "DELETE FROM realm_changes WHERE rev <= $1", head-changeRetention)
		cancel()
		if err != nil {
			// a connection that stopped answering is replaced; anything else
			// is retried at the next prune
			if conn.IsClosed() || pgconn.Timeout(err) {
				return err
			}
			logging.Ctx(ctx).WarnCtx(ctx).Str("error", err.Error()).Msg("could not prune postgres change records")
		}
	}
	return nil
}

// readChanges returns the head revision and the revisions after w.last, from
// one snapshot, within feedTimeout. When tooMany is set, they hold more than
// maxCatchUp changes, and revisions only the first of them.
func (w *watcher) readChanges(ctx context.Context, conn *pgx.Conn) (head uint64, revisions []Revision, tooMany bool, err error) {
	ctx, cancel := context.WithTimeout(ctx, feedTimeout)
	defer cancel()
	// one statement, so the head and the changes come from one snapshot
	rows, err := conn.Query(ctx, `SELECT h.rev, c.rev, c.key FROM realm_revision h
		LEFT JOIN LATERAL (SELECT rev, key FROM realm_changes WHERE rev > $1 ORDER BY rev, key LIMIT $2) c ON true`,
		w.last, maxCatchUp+1)
	if err != nil {
		return 0, nil, false, err
	}
	var rev *uint64
	var k *string
	changes := 0
	_, err = pgx.ForEachRow(rows, []any{&head, &rev, &k}, func() error {
		if rev == nil {
			return nil
		}
		changes++
		revisions = addChange(revisions, *rev, *k)
		return nil
	})
	return head, revisions, changes > maxCatchUp, err
}

// Health implements HealthReporter. It fails while a Watch has gone longer
// than feedStaleAfter without catching up with the database: the server may
// be missing other servers' changes, and its streams with them.
func (p *PostgresStorage) Health() error {
	return p.feed.health()
}

// Close stops every Watch and closes the connection pool.
func (p *PostgresStorage) Close(ctx context.Context) error {
	return p.feed.close(func() error {
		p.pool.Close()
		return nil
	})
}
