# Run in production

- **Shutdown.** On `SIGTERM` the server fails `/readyz`, waits
  `shutdownDelay`, and stops accepting connections. It then closes its open
  streams over 15 seconds, each at a random moment, so their clients
  reconnect to other replicas a few at a time rather than all at once (with
  `--dev`, at once), and lets in-flight requests finish. Then it closes the
  connections still open, whose clients stopped reading. Keep
  `terminationGracePeriodSeconds` above `shutdownDelay` + 25s.
- **Logs** are one JSON object per line on standard error. On a terminal they
  are human-readable instead; set `REALM_LOG_FORMAT` to `json` or `console` to
  choose.
- **Access logs.** Every request is logged when it ends, with its status,
  duration, caller (`actor`), request ID, and, when it failed, why: changes
  at `info`, refused credentials and permissions at `warn`, server errors at
  `error`, and reads (evaluations included) and probes at `debug`. Client
  mistakes, such as reading a chamber that does not exist, are never logged
  as errors. Every response carries its request ID in `X-Request-Id`; the
  server reuses the ID your proxy sends in that header.
- **Telemetry** (traces and metrics) is off by default. Turn it on with
  `--traces=otlp` (or `REALM_TRACES=otlp`) to export over OTLP/HTTP, or
  `--traces=stdout` to print traces. The exporter is configured by the
  standard `OTEL_*` variables: `OTEL_EXPORTER_OTLP_ENDPOINT`,
  `OTEL_SERVICE_NAME` (default `realm`), `OTEL_RESOURCE_ATTRIBUTES`,
  `OTEL_TRACES_SAMPLER`; `OTEL_SDK_DISABLED=true` overrides `--traces`. Every
  request except probes and streams gets a span, and the server records
  `realm.server.streams.active`, `realm.server.streams.resumes`,
  `realm.postgres.feed.reconnects`, `realm.etcd.feed.restarts`,
  `realm.webhook.calls`, `realm.webhook.pending.age`, and
  `realm.flag.evaluations`: each flag the evaluation endpoint serves, by flag
  and the rule that served it (a stream counts its first event, then a flag
  only when another rule serves it; see
  [Measure who got what](go-sdk.md#measure-who-got-what)).
- **Streams.** Beyond `maxStreams`, new streams get 503 and clients retry with
  backoff. Streams close after about 20 to 25 minutes and clients reconnect, so
  a revoked key or expired session loses its stream within that time. A stream
  whose client takes over 30 seconds to accept an event is closed. When storage
  fails, streams stay open and retry with backoff; clients keep their values.
- **Restores.** When you restore `postgres` or `etcd` from a backup, follow
  [After a restore](../design/subtree.md#after-a-restore). Without it, clients
  may keep flags from before the restore for up to 25 minutes more than
  `resumeStreamsFor`.
- **Capacity.** An idle stream takes about 50 KiB of memory (70 KiB when its
  chamber has 200 flags), and a change costs 40 to 260 µs of CPU per stream:
  allow about 10,000 streams per GiB of memory, and set `maxStreams` to
  match. 10,000 streams receive a change within 0.1 to 0.5 seconds. See
  [Stream capacity](../capacity.md) for the measurements.
- **Limits per client.** realm does not limit how many streams or requests
  one client makes. Anyone with a published evaluate key can open evaluation
  streams until they hold all that `maxStreams` allows them (three quarters),
  and then other visitors' streams are refused (their clients poll instead).
  If your evaluate keys are on the public internet, limit connections and
  requests per client address at your CDN, WAF, or load balancer, which sees
  the traffic of every replica.
- **Browser security.** Responses forbid framing and MIME sniffing. The UI is
  served with a strict `Content-Security-Policy` (only its own scripts,
  styles, and fonts; requests only to this server). Only the evaluation
  endpoint allows cross-origin requests (from any origin, never with cookies).
- **Limits.** Request bodies are limited to 4 MiB (evaluation contexts to
  64 KiB). Request headers must arrive within 10 seconds, the rest of a
  request within the 10-second request timeout, and a client must take the
  response within 30 seconds.

## Run several replicas

Use the `postgres` backend. The server creates its tables on startup.

```json
{
  "server": {
    "storage": "postgres",
    "options": { "url": "postgres://realm@db.internal:5432/realm?sslmode=verify-full" },
    "port": "8080",
    "inheritable": true
  }
}
```

- When `url` is empty, the standard `PG*` environment variables are used. Put
  the password in `PGPASSWORD` or a `.pgpass` file, not in the config.
- Every replica sees every change within milliseconds: writes are checked in
  the database (so `If-Match` works across replicas), and each replica learns
  of others' writes with `LISTEN`/`NOTIFY` and pushes them to its streams.
- Each replica holds one connection open for `LISTEN`. That connection cannot
  go through a pooler in transaction mode, such as PgBouncer's
  `pool_mode = transaction`. Use session mode or connect directly.
- The first start creates the tables, which needs `CREATE` on the schema.
  After that, `SELECT`, `INSERT`, `UPDATE`, and `DELETE` on them are enough.
- Unless your server, database, role, or URL sets them, sessions use
  `statement_timeout` 30s, `lock_timeout` 15s, and
  `idle_in_transaction_session_timeout` 30s, so a replica that dies mid-write
  cannot block the others' writes for long.
- A replica whose `LISTEN` connection stops answering for 10 seconds
  reconnects. `/readyz` fails when its change feed has not caught up for 30
  seconds, and the `realm.postgres.feed.age` metric reports how far behind it
  is. After a restore or failover that rewinds the database, every stream
  re-reads its chamber.

## Run several replicas on etcd

Use the `etcd` backend with an etcd v3 cluster (tested with etcd 3.7).

```json
{
  "server": {
    "storage": "etcd",
    "options": {
      "endpoints": "https://etcd-0.internal:2379,https://etcd-1.internal:2379,https://etcd-2.internal:2379",
      "ca_file": "/etc/realm/etcd-ca.pem",
      "username": "realm",
      "password": "${REALM_ETCD_PASSWORD}"
    },
    "port": "8080",
    "inheritable": true
  }
}
```

- Entries live under `prefix` (default `/realm`), so other applications, or
  other realm installations with their own prefix, can share the cluster.
  With etcd authentication, give realm's user read and write on that prefix.
- `password` may name an environment variable as `${NAME}`. With `https://`
  endpoints or `ca_file`, realm uses TLS; `cert_file` and `key_file` add a
  client certificate for `--client-cert-auth`.
- While any member runs an etcd older than 3.5.18, list each member's own
  address in `endpoints`, not a load balancer's: realm checks their versions
  before it [resumes streams](../design/subtree.md#resuming-a-stream).
- Every replica sees every change within milliseconds: etcd checks each
  write's versions (so `If-Match` works across replicas), and each replica
  watches realm's prefix and pushes changes to its streams.
- etcd caps each transaction at `--max-txn-ops` operations (128 by default)
  and each request at `--max-request-bytes` (1.5 MiB). Deleting a chamber
  together with the chambers below it takes two or three operations per
  chamber, so a large tree may need deleting in parts, or a higher limit. A
  change over either limit is refused with 413, and nothing is written.
- If the cluster compacts away revisions a replica's watch still needed, or
  is restored from an older backup, every stream re-reads its chamber.
  `/readyz` fails when the change feed has not been current for 30 seconds,
  and the `realm.etcd.feed.age` metric reports how long it has not been.
- Turn on etcd's automatic compaction, for example with
  `--auto-compaction-retention=1h`. Without it, etcd keeps every old version
  of every key, including the one that
  [webhooks write every few seconds](../design/webhooks.md#what-it-costs).
