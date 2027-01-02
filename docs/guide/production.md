# Run in production

How to run a server that others depend on: several replicas, restoring a
backup, shutting down, watching it, and sizing it. Turn on
[authentication](authentication.md) first. Without it, anyone who can reach the
server can read and change every flag.

## Run several replicas

Use the `postgres` backend, or `etcd` if you already run a cluster. With either,
every replica sees every change within milliseconds, and `If-Match` works across
replicas. With any other, run one server.

### On Postgres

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
- Each replica holds one connection open for `LISTEN`, to hear of the others'
  writes, and reconnects when it stops answering for 10 seconds. That connection
  cannot go through a pooler in transaction mode, such as PgBouncer's
  `pool_mode = transaction`. Use session mode or connect directly.
- An attempt to connect to the database is given up after 5 seconds. To wait
  longer, set `connect_timeout` in `url`, or `PGCONNECT_TIMEOUT`, in seconds.
- Each replica opens up to `max_conns` connections, and the one for `LISTEN`
  beside them. By default `max_conns` is the larger of 4 and the number of the
  host's CPUs, which a container's CPU limit does not lower: a replica limited
  to 1 CPU on a 64-CPU host may open 64. Set it so that all your replicas
  together, `replicas × (max_conns + 1)`, stay below the database's
  `max_connections` (100 by default), with room for the extra replicas of a
  rolling update and for the database's other clients.
- The first start creates the tables, which needs `CREATE` on the schema.
  After that, `SELECT`, `INSERT`, `UPDATE`, and `DELETE` on them are enough.
- Unless your server, database, role, or URL sets them, sessions use
  `statement_timeout` 30s, `lock_timeout` 15s, and
  `idle_in_transaction_session_timeout` 30s, so a replica that dies mid-write
  cannot block the others' writes for long.
- After a failover that rewinds the database, every stream re-reads its chamber.
- A recursive delete takes about three locks per chamber. With PostgreSQL's
  default settings, one of more than about 4,000 chambers is refused with 413,
  and nothing is deleted. Delete the tree in parts, or raise the database's
  `max_locks_per_transaction`.

### On etcd

realm needs etcd 3.5.18 or later on every member, and is tested with etcd 3.7.
Older versions can lose a change that a client missed while it was disconnected.
As it starts, the server asks one member, and stops when that one is older.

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
- `password` must be a reference, `${NAME}` or `${file:/path}`: realm refuses to
  start with the password itself in the config. With `https://` endpoints or
  `ca_file`, realm uses TLS; `cert_file` and `key_file` add a client certificate
  for `--client-cert-auth`.
- etcd caps each transaction at `--max-txn-ops` operations (128 by default) and
  each request at `--max-request-bytes` (1.5 MiB). Deleting a chamber together
  with the chambers below it takes three operations per chamber, or four once
  its history is full (200 edits), and one more for each
  [webhook](cached-pages.md) that hears of it. By default, a tree of more than
  about 30 to 40 chambers needs deleting in parts, or a higher limit. realm sends at most 2 MiB
  in one request, even when `--max-request-bytes` is higher. A change over any
  of these is refused with 413, and nothing is written.
- If the cluster compacts away revisions a replica's watch still needed, every
  stream re-reads its chamber.
- Turn on etcd's automatic compaction, for example with
  `--auto-compaction-retention=1h`. Without it, etcd keeps every old version
  of every key, including the one that
  [webhooks write every 10 seconds](../design/webhooks.md#what-it-costs).

## Restore a backup

A restored database is older than the flags your applications hold. These steps
make sure that every one of them gets the restored flags:

1. With authentication on, save the [access log](authentication.md#the-access-log),
   every page back to the time of the backup, from the Access page or
   `GET /v1/access`. The restore replaces it, and you need it in step 5.
2. Stop every server. With authentication on, one that keeps running refuses to
   change API keys and grants, because it remembers a newer access log.
3. Restore the database.

   - **Postgres:** then run

     ```sql
     UPDATE realm_revision SET rev = rev + 1000000000;
     DELETE FROM realm_changes;
     ```

   - **etcd:** restore with
     `etcdutl snapshot restore --bump-revision 1000000000 --mark-compacted`
     (etcd 3.5.10 or later).

   At each later restore, use at least twice the number you used the last time:
   2000000000, then 4000000000.

   Without this step, a client may keep flags from before the restore for up to
   25 minutes more than [`resumeStreamsFor`](server.md#server-settings), which is
   6 hours by default ([why](../design/subtree.md#after-a-restore)).
4. Start the servers. With authentication on, let no other traffic reach them
   until you finish step 5.

   If you changed the server secret (`auth.secret`) after the backup was made,
   first list the secret in use at that time in `auth.fallbackSecrets`. Then
   review and confirm the entries that it signed, on the Access page, and remove
   it again ([Rotating](../design/auth.md#rotating)). Without it, the servers
   refuse the backup's API keys, and repairing the log discards them.
5. With authentication on, the API keys and
   [stored grants](authentication.md#sign-in) are those of the backup, and realm
   does not tell you which ones changed since. From the log that you saved:

   - Revoke and remove again those that were revoked or removed since the backup,
     because they work again.
   - Make again those that were added since the backup, because they are gone.
     Give the new keys to their applications.

   If you could not save the log, review every API key and stored grant.
6. If a website caches the pages that it builds from flags, clear its cache. A
   restore makes no [webhook](cached-pages.md) call.

## Health checks

Use `GET /healthz` for liveness probes and `GET /readyz` for readiness probes.
`/readyz` reports 503 when storage does not answer within 2 seconds, when the
server has not caught up with the changes in `postgres` or `etcd` for 30
seconds, and while the server drains for shutdown. It checks storage at most
once a second, however often it is probed.

Where a liveness probe has to be a command, use `realm health`. It asks
`/healthz` of the server on the same machine, at the port in the config file,
and exits with status 1 when the server does not answer. It passes while storage
is down, so Docker Swarm does not replace your servers in an outage. With a
`certFile`, it checks the server's certificate against that file: it must not
have expired, and must name a host as a subject alternative name, as browsers
and SDKs need too. When a renewal changes the issuer, or the certificate is
self-signed, the check fails for up to a minute, until the server loads the new
one. The [container image](server.md#docker) runs it as its health check, which
Docker uses and Kubernetes does not.

## Services that restart during an outage

A service that is running when realm goes down keeps the flags it has. One that
starts while realm is down has none, and every read returns your fallback until
realm is back. So [a kill switch](flags.md#release-flags-and-kill-switches) that
you have turned on is off again in that service, and the feature it stopped runs.

To make that rare, run [several replicas](#run-several-replicas) and a highly
available database. When the database is down, more replicas do not help: soon
none of them can give flags to a new client.

To limit what it does, have a new instance wait for its flags before it takes
traffic. Answer your service's readiness probe from the SDK:

```go
started := time.Now()
mux.HandleFunc("GET /ready", func(w http.ResponseWriter, r *http.Request) {
	if !rlm.Ready() && time.Since(started) < 5*time.Minute {
		http.Error(w, "waiting for flags", http.StatusServiceUnavailable)
	}
})
```

```ts
const started = Date.now();
app.get('/ready', (req, res) => {
  const waiting = !realm.isReady() && Date.now() - started < 5 * 60_000;
  res.status(waiting ? 503 : 200).end();
});
```

A rolling update then keeps old instances, which still have their flags, until
new ones have theirs.

- **Set the limit to how long you would rather run fewer instances than run on
  fallbacks.** Without a limit, if every instance restarts during an outage,
  your service stays down for as long as realm does.
- **Use it for readiness, never for liveness.** A failed liveness probe restarts
  the service, which then has no flags at all.
- **Serve your probes before you start the SDK,** or allow for the wait. When
  the network drops packets, `Start` (`start()` in TypeScript) takes 15 seconds
  to fail.
- **Put off deploys while realm is down.**

## Shutdown

On `SIGTERM` the server:

1. fails `/readyz`, and keeps serving for `shutdownDelay` while load balancers
   notice;
2. stops accepting connections, and closes its open streams over 15 seconds,
   each at a random moment, so their clients reconnect to other replicas a few
   at a time rather than all at once (with `--dev`, at once);
3. lets in-flight requests finish, then closes the connections still open,
   whose clients stopped reading.

Keep `terminationGracePeriodSeconds`, or Docker's `--stop-timeout`, above
`shutdownDelay` + 25s.

## Logs

Logs are one JSON object per line on standard error. On a terminal they are
human-readable instead; set `REALM_LOG_FORMAT` to `json` or `console` to
choose.

Every request is logged when it ends, with its status, duration, caller
(`actor`), request ID, and, when it failed, why:

| Level | Requests |
|---|---|
| `error` | Server errors |
| `warn` | Refused credentials and permissions |
| `info` | Changes |
| `debug` | Reads (evaluations included) and probes |

Client mistakes, such as reading a chamber that does not exist, are never
logged as errors. Nor is a request whose client left before the answer: its
status is logged as 499. Every response carries its request ID in `X-Request-Id`; the
server reuses the ID your proxy sends in that header.

## Metrics and traces

Both are off by default. Turn them on with `--traces=otlp` (or
`REALM_TRACES=otlp`) to export over OTLP/HTTP, or `--traces=stdout` to print
traces. The exporter is configured by the standard `OTEL_*` variables:
`OTEL_EXPORTER_OTLP_ENDPOINT`, `OTEL_SERVICE_NAME` (default `realm`),
`OTEL_RESOURCE_ATTRIBUTES`, `OTEL_TRACES_SAMPLER`; `OTEL_SDK_DISABLED=true`
overrides `--traces`. Metrics are sent every minute, and traces within 5
seconds; to change that, set `OTEL_METRIC_EXPORT_INTERVAL` and
`OTEL_BSP_SCHEDULE_DELAY` to a positive number of milliseconds.

Every request except probes and streams gets a span. The server records these
metrics:

| Metric | What it says |
|---|---|
| `http.server.request.duration` | How long requests took, by method and status. Probes and streams are left out. |
| `handler.counter` | Requests, probes and streams included. |
| `handler.error.counter` | Requests answered with an error, by `http.status_code`. |
| `realm.server.streams.active` | Streams open now. |
| `realm.server.streams.resumes` | Subtree streams that a client asked to continue from where it was, by `outcome`: `resumed`, `behind` (told to try again), or why it was sent everything. |
| `realm.postgres.feed.age`, `realm.etcd.feed.age` | Seconds since the server last had every change. Past 30, `/readyz` fails. |
| `realm.postgres.feed.reconnects`, `realm.etcd.feed.restarts` | Times the change feed was lost, and started again. |
| `realm.webhook.calls` | Webhook calls, by webhook and outcome. |
| `realm.webhook.pending.age` | Seconds since the server first saw the oldest change a webhook has yet to announce. It grows while the website cannot be reached. |
| `realm.access.log.failures` | Entries of [the access log](../design/auth.md#the-access-log) that failed their checks, by `reason`. Look into any. |
| `realm.flag.evaluations` | Flags the evaluation endpoint serves, by flag and the rule that served them (see [Measure who got what](go-sdk.md#measure-who-got-what)). A stream counts its first event, then a flag only when another rule serves it. |

## Streams

- Beyond `maxStreams`, new streams get 503 and clients retry with backoff.
- Streams close after 20 to 25 minutes and clients reconnect, so a
  revoked key or expired session loses its stream within that time.
- A stream whose client takes over 30 seconds to accept an event is closed.
- When storage fails, streams stay open and retry with backoff; clients keep
  their values.

## Capacity

How many streams a server holds depends on how clients reach it. Set
`maxStreams` to match:

| Clients reach realm | Streams per GiB of memory |
|---|---|
| Over HTTP/2, through a proxy that shares connections between streams | 25,000 |
| Over HTTP/1.1, through a proxy that terminates TLS | 18,000 |
| Over HTTP/2, each on its own connection | 9,000 |

- Set `GOMEMLIMIT` a little below the container's memory limit, as a safety
  net: a server that stays near it spends much more CPU.
- A change costs 20 to 80 µs of CPU per stream, and reaches 10,000 streams
  within 0.1 to 0.3 seconds.

See [Stream capacity](../capacity.md) for the measurements.

### Behind a proxy

realm's port takes HTTP/2 and HTTP/1.1, with TLS (`certFile` and `keyFile`) or
without. Have your proxy speak HTTP/2 to it only if the proxy puts many streams
on one connection. One that opens a connection for each stream takes more of
realm's memory over HTTP/2 than over HTTP/1.1.

- **Caddy** shares connections:

  ```
  reverse_proxy h2c://realm:8080
  ```

- **HAProxy** shares them only with `http-reuse always`. Set
  `option http-no-delay` over HTTP/1.1 too: without it, HAProxy delays each
  change by about 200 ms.

  ```
  backend realm
    http-reuse always
    option http-no-delay
    server realm realm:8080 proto h2
  ```

- **nginx**: stay on HTTP/1.1. `proxy_http_version 2` came [without sharing
  connections](https://blog.nginx.org/blog/nginx-open-source-1-29-3-and-1-29-4).
- **Kubernetes**: [`appProtocol: kubernetes.io/h2c`](https://kubernetes.io/docs/concepts/services-networking/service/#application-protocol)
  on the Service's port tells an ingress or gateway that supports it to speak
  HTTP/2 without TLS. It must send to the pods themselves. A Service's cluster
  IP spreads connections, not streams, so all the streams of a shared
  connection would reach one pod.

## Limits

Request bodies are limited to 4 MiB (evaluation contexts to 64 KiB, or 8 KiB for
a stream). Request headers must arrive within 10 seconds (2 minutes over HTTP/2), and the rest of a request within the
10-second request timeout. A client has 60 seconds, from the start of its
request, to take the response.

When storage does not answer within the request timeout, the server returns 503
with `Retry-After`. A write that gets one may have been made all the same: read
the chamber, or send the write with `If-Match`, before you repeat it.

realm does not limit how many streams or requests one client makes. Anyone with
a published evaluate key can open evaluation streams until they hold all that
`maxStreams` allows them (three quarters), and then other visitors' streams are
refused (their clients poll instead). If your evaluate keys are on the public
internet, limit connections and requests per client address at your CDN, WAF,
or load balancer, which sees the traffic of every replica.

## Browser security

Responses forbid framing and MIME sniffing. The UI is served with a strict
`Content-Security-Policy` (only its own scripts, styles, and fonts; requests
only to this server). Only the evaluation endpoint allows cross-origin requests
(from any origin, never with cookies).
