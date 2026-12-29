<div align="center">

<picture>
  <source media="(prefers-color-scheme: dark)" srcset="docs/assets/hero-dark.svg">
  <img alt="realm: feature flags that inherit, target, and roll out" src="docs/assets/hero-light.svg" width="100%">
</picture>

<br>
<br>

[![CI](https://github.com/steviebps/realm/actions/workflows/ci.yml/badge.svg)](https://github.com/steviebps/realm/actions/workflows/ci.yml)
[![Release](https://img.shields.io/github/v/release/steviebps/realm?color=1b55c4)](https://github.com/steviebps/realm/releases)
[![Go Reference](https://pkg.go.dev/badge/github.com/steviebps/realm/pkg.svg)](https://pkg.go.dev/github.com/steviebps/realm/pkg)
[![npm](https://img.shields.io/npm/v/@steviebps/realm-sdk?color=1b55c4&label=npm)](https://www.npmjs.com/package/@steviebps/realm-sdk)
[![Go version](https://img.shields.io/github/go-mod/go-version/steviebps/realm?color=1b55c4)](go.mod)
[![License](https://img.shields.io/github/license/steviebps/realm?color=1b55c4)](LICENSE.txt)

**[Quick start](#quick-start)** · **[How it works](#how-it-works)** · **[Go SDK](#use-the-go-sdk)** · **[TypeScript SDK](#use-the-typescript-sdk)** · **[Architecture](docs/ARCHITECTURE.md)**

</div>

<br>

**realm** is an open-source feature-flag and configuration platform. Put a
flag in a chamber once, and every chamber below it inherits the flag. Target
it at any attribute, roll it out to a sticky percentage, schedule it, or seal
it, and stream each change to your services as it happens.

One self-hosted Go binary is the server, the web UI, and the CLI. The SDKs for
Go and TypeScript keep a local snapshot of your flags, so reading a flag never
waits on the network.

<picture>
  <source media="(prefers-color-scheme: dark)" srcset="docs/assets/ui-chamber-dark.webp">
  <img alt="The realm web UI showing the /prod chamber, with the tree of chambers beside it. Each flag is drawn as a flag with a stripe for each of its rules, as wide as its rollout, next to a sentence that says who gets which value" src="docs/assets/ui-chamber-light.webp">
</picture>

## Features

<table>
<tr>
<td valign="top" width="33%">
<b>Inheritance</b><br>
Chambers nest like folders: <code>/prod/tenants/t-42/</code> inherits from
<code>/prod/</code> and <code>/</code>. Seal a flag to stop the chambers below
from overriding it.
</td>
<td valign="top" width="33%">
<b>Targeting</b><br>
Rules match any attribute: tenant, location, environment, service, semver
<code>version</code>, build SHA, or your own.
</td>
<td valign="top" width="33%">
<b>Progressive rollout</b><br>
Deterministic, sticky percentages, bucketed on any attribute, so a whole
location can get a feature at once.
</td>
</tr>
<tr>
<td valign="top">
<b>Schedules</b><br>
Limit a rule to a one-off window of time, such as a holiday weekend or one
Wednesday afternoon.
</td>
<td valign="top">
<b>Real-time</b><br>
SDKs receive changes over server-sent events, or poll. If realm goes down,
they keep serving the last values they loaded. Webhooks tell a website to
refresh its cached pages.
</td>
<td valign="top">
<b>Pause and resume</b><br>
Turn a flag's targeting off without losing its rollout. Turn it back on, and
the same users get the feature again.
</td>
</tr>
<tr>
<td valign="top">
<b>Typed and constrained</b><br>
<code>boolean</code>, <code>number</code>, <code>string</code>, or any JSON,
checked against a JSON Schema subset on every write.
</td>
<td valign="top">
<b>Many tenants, one client</b><br>
A path template such as <code>/prod/tenants/{tenantId}/{locationId}/</code>
picks the chamber for each request.
</td>
<td valign="top">
<b>Safe editing</b><br>
Review a diff before you save. ETags stop lost updates, and each chamber keeps
a history that you can restore from.
</td>
</tr>
<tr>
<td valign="top">
<b>Your storage</b><br>
PostgreSQL or etcd for several replicas. S3, Google Cloud Storage, BoltDB, or
files for one.
</td>
<td valign="top">
<b>Sign-in and API keys</b><br>
OIDC or GitHub sign-in with viewer, editor, and admin roles, on every chamber
or beneath chosen paths. Path-scoped API keys.
</td>
<td valign="top">
<b>Private rules</b><br>
Browsers send a context and get back values, never the rules behind them.
React pages render on the server and hydrate cleanly.
</td>
</tr>
</table>

## Contents

- [Quick start](#quick-start)
- [Install](#install)
- [How it works](#how-it-works)
- [Concepts](#concepts)
- [Run the server](#run-the-server)
- [Manage flags](#manage-flags)
- [Use the Go SDK](#use-the-go-sdk)
- [Use the TypeScript SDK](#use-the-typescript-sdk)
- [Organize flags](#organize-flags)
- [Refresh cached pages](#refresh-cached-pages)
- [Authentication](#authentication)
- [Reference](#reference)
- [Documentation](#documentation)

## Quick start

In a minute: start a server, add a flag that is on for beta users and for 20%
of everyone else, and ask realm who gets it.

1. Start a server with in-memory storage:

   ```bash
   docker run --rm -p 8080:8080 ghcr.io/steviebps/realm server --dev
   ```

2. Create the chamber `/prod/checkout/` with one flag:

   ```bash
   curl -X POST http://localhost:8080/v1/chambers/prod/checkout/ \
     -H 'Content-Type: application/json' \
     -d '{"rules":{"new-checkout":{"type":"boolean","value":false,"targeting":[
           {"clauses":[{"attribute":"plan","op":"in","values":["beta"]}],"value":true},
           {"value":true,"rollout":{"percentage":20}}]}}}'
   ```

3. Evaluate the flag for a beta user:

   ```bash
   curl -X POST http://localhost:8080/v1/evaluate/prod/checkout/ \
     -H 'Content-Type: application/json' \
     -d '{"key":"user-1","attributes":{"plan":"beta"}}'
   ```

   ```json
   {
     "data": {
       "flags": {
         "new-checkout": { "type": "boolean", "value": true }
       }
     }
   }
   ```

   Leave out `plan` and try other keys: about one key in five gets `true`, and
   a key gets the same answer every time.

4. Open the web UI at <http://localhost:8080/ui/> to edit the rules, or read
   the chamber with `curl http://localhost:8080/v1/chambers/prod/checkout/`.

> [!NOTE]
> Dev mode keeps all data in memory. When the server stops, the data is lost.

## Install

### Server and CLI

| Method | Command | Web UI |
|---|---|---|
| Docker | `docker pull ghcr.io/steviebps/realm` | Included |
| Release binary | Download from [GitHub Releases](https://github.com/steviebps/realm/releases) | Included |
| `go install` | `go install github.com/steviebps/realm@latest` | Not included |
| From source | `make build-ui` (needs Node 22.18+) | Included |

Docker images are multi-arch (`linux/amd64`, `linux/arm64`). The `latest` tag
and the semver tags are releases. The `edge` tag follows `master`.

### SDKs

| SDK | Command | Guide |
|---|---|---|
| Go | `go get github.com/steviebps/realm` | [Use the Go SDK](#use-the-go-sdk) |
| TypeScript and React | `npm install @steviebps/realm-sdk` | [Use the TypeScript SDK](#use-the-typescript-sdk) |

## How it works

```mermaid
flowchart LR
    ui["Web UI"] --> server
    cli["realm client"] --> server
    api["HTTP API"] --> server
    server[("<b>realm server</b><br/>Postgres · etcd · S3 · GCS · BoltDB · files")]
    server -- "chambers: stream or poll" --> gosdk["<b>Go SDK</b><br/><i>evaluates in your process</i>"]
    server -- "chambers: stream or poll" --> node["<b>TypeScript ServerClient</b><br/><i>evaluates in your process</i>"]
    server -- "evaluated values" --> browser["<b>BrowserClient and React</b><br/><i>never sees the rules</i>"]

    classDef edge fill:none,stroke:#4a9ca9,stroke-width:1.5px
    classDef core fill:#155763,stroke:#155763,color:#ffffff
    class ui,cli,api,gosdk,node,browser edge
    class server core
    linkStyle default stroke:#4a9ca9,stroke-width:1.5px
```

- **Writes are checked.** The server refuses a write with an unknown field, a
  name repeated within an object, a value of the wrong type, or a value
  outside the flag's constraints. Send `If-Match` and it also refuses a write
  based on a stale read.
- **Services evaluate locally.** Server SDKs hold a snapshot of their chambers
  and evaluate flags in memory. A change reaches them over server-sent events,
  or at the next poll.
- **Browsers never see the rules.** A `BrowserClient` sends its context to
  `POST /v1/evaluate/<path>` and gets back only the values for that context.

## Concepts

| Term | Meaning |
|---|---|
| **Chamber** | A namespace of flags at a path, for example `/prod/checkout/`. In JSON, `rules` maps each flag key to its flag. When the server's [`inheritable`](#where-realm-finds-its-config) setting is on, a chamber inherits the flags of its parent chambers. A path cannot contain whitespace, nor `..`. |
| **Flag** | A typed default `value` and an ordered list of `targeting` rules. A flag with `"sealed": true` cannot be overridden by the chambers below its chamber. While a flag's targeting is turned off, its rules are kept in `pausedTargeting` instead. |
| **Targeting rule** | A `value`, with optional `clauses`, `rollout`, `schedule`, and `id`. All clauses must match, so a rule without clauses matches every context. |
| **Clause** | `{ "attribute", "op", "values" }`. A clause on an attribute that is not set never matches. |
| **Rollout** | `{ "percentage", "bucketBy", "seed" }`. Limits a rule to a sticky percentage of the matching contexts. |
| **Schedule** | `{ "start", "end" }`, RFC 3339 times with an offset, such as `{ "start": "2026-11-27T00:00:00-05:00" }`. Either may be left out, but not both. Limits a rule to one window that never repeats, from `start` until `end` (excluded), by the clock of the host that evaluates the flag. |
| **Evaluation context** | A `key` and a set of attributes that describe the subject of a request. |

### How realm evaluates a flag

1. realm examines the targeting rules in order.
2. If all clauses of a rule match, the context is in the rollout, and the
   time is inside the schedule, realm returns the value of that rule.
3. If no rule applies, realm returns the default `value` of the flag.

When a context is outside a rule's rollout, or the time is outside its
schedule, realm goes on to the next rule. Rules in `pausedTargeting` are never
examined (see [Turning targeting off](#turning-targeting-off)).

### Example flag

```json
{
  "rules": {
    "new-checkout": {
      "type": "boolean",
      "value": false,
      "targeting": [
        {
          "id": "pilot-locations",
          "clauses": [
            { "attribute": "environment", "op": "in", "values": ["prod"] },
            { "attribute": "locationId", "op": "in", "values": ["loc-123", "loc-456"] }
          ],
          "value": true
        },
        {
          "id": "gradual",
          "clauses": [{ "attribute": "version", "op": "semverGte", "values": ["v2.0.0"] }],
          "value": true,
          "rollout": { "percentage": 20, "bucketBy": "locationId" }
        }
      ]
    }
  }
}
```

In this example:

- Production contexts at `loc-123` and `loc-456` get `true`.
- 20% of the locations that run `v2.0.0` or later get `true`.
- All other contexts get `false`.

### Operators

| Operator | Matches when the attribute… |
|---|---|
| `in` | is equal to one of the values |
| `notIn` | is set and is not equal to any of the values |
| `startsWith` | starts with one of the values (for example, a build SHA prefix) |
| `semverGte` | is a semver version greater than or equal to the value (one value only) |
| `semverLte` | is a semver version less than or equal to the value (one value only) |

`bucketBy` is `key` by default. To roll out to a full group at once, bucket on a
larger attribute, for example `locationId`. A context without the bucketing
attribute is never in a rollout, so give visitors who aren't signed in a
random visitor ID as their key; the TypeScript SDK keeps one in a cookie (see
[Visitors who aren't signed in](docs/design/targeting.md#visitors-who-arent-signed-in)).
Refer to [docs/design/targeting.md](docs/design/targeting.md) for the full model.

### Descriptions and allowed values

A flag can say what it is for, who owns it, and whether it is `temporary` or
`permanent`, and can restrict the values it takes with `constraints`, a subset
of JSON Schema:

```json
"orders.holdHours": {
  "type": "number",
  "value": 24,
  "description": "How long an online order is held before its stock is released",
  "owner": "ordering",
  "lifecycle": "permanent",
  "constraints": { "minimum": 1, "maximum": 72, "multipleOf": 1 }
}
```

The server refuses a write whose default or targeting rule values (paused
too) fall outside a flag's constraints, or outside the constraints of the
flag in any chamber above: a child chamber can tighten them but not loosen
them. Changing a flag's constraints is refused while a chamber below holds a
value they would refuse. The supported keywords are `type`, `enum`,
`minimum`, `maximum`, `multipleOf`, `minLength`, `maxLength`, `properties`,
`required`, `additionalProperties`, and `items`; refer to
[docs/design/constraints.md](docs/design/constraints.md).

## Run the server

### Dev mode

Dev mode uses in-memory storage on port 8080. It needs no config file.

```bash
realm server --dev
```

### With a config file

1. Write a config file. Start from [configs/realm.json](configs/realm.json):

   ```json
   {
     "client": { "address": "http://localhost:8080" },
     "server": {
       "storage": "cacheable",
       "port": "8080",
       "inheritable": true,
       "options": { "cache": "bigcache", "source": "file", "path": "./.realm" }
     }
   }
   ```

2. Start the server:

   ```bash
   realm server --config ./configs/realm.json
   ```

   Or skip `--config` by putting the file where realm finds it; see
   [Where realm finds its config](#where-realm-finds-its-config).

#### Where realm finds its config

Every command (`server` and `client`) uses the first of:

1. `--config <file>`
2. `$REALM_CONFIG`
3. `realm/realm.json` in your user config directory: `$XDG_CONFIG_HOME` or
   `~/.config` on Linux, `~/Library/Application Support` on macOS, `%AppData%`
   on Windows
4. `/etc/realm/realm.json` (not on Windows)

A file named by `--config` or `$REALM_CONFIG` must exist; the default locations
are skipped if they do not. realm never reads a config file from the working
directory, so a `realm.json` in a cloned repository cannot redirect the CLI,
and your `$REALM_TOKEN`, to another server. `realm --help` prints the default
paths for your machine. `realm client` works without any config file; the
server needs one unless you use `--dev`.

Server settings:

| Key | Meaning |
|---|---|
| `storage` | The storage backend. Refer to [Storage backends](#storage-backends). |
| `options` | The settings of the storage backend. |
| `port` | The HTTP port. Default: `8080`. |
| `inheritable` | If `true`, child chambers inherit the flags of their parents, up to the root chamber `/`. Default: `false` (`true` with `--dev`). |
| `certFile`, `keyFile` | A TLS certificate and key. If you set both, the server uses HTTPS (TLS 1.2 or later). It checks the files every minute and loads a renewed certificate without a restart, and sends `Strict-Transport-Security`. |
| `logLevel` | The minimum level logged: `debug`, `info` (default), `warn`, or `error`. `--debug` overrides it. |
| `shutdownDelay` | How long to keep serving after `SIGTERM` while `/readyz` reports 503, such as `"5s"`. Gives load balancers time to stop routing to the server. Default: none. |
| `maxStreams` | The most watch streams the server holds open at once. Evaluation streams may take at most three quarters of them, so server SDKs always find room. Allow about 10,000 per GiB of memory ([Stream capacity](docs/capacity.md)). Default: `10000`. |
| `maxSubtreeChambers` | The most chambers below the root of a subtree read or watch (`?subtree=true`), counting paths that only lead to chambers. The server refuses a larger subtree with 413. Default: `10000`. Refer to [Serve many tenants and locations](#serve-many-tenants-and-locations). |
| `disableSubtreeCompression` | Turns off gzip for subtree reads and watches (`?subtree=true`), which the server otherwise sends to clients that accept it. Each stream compresses its own copy of every event, so this trades bandwidth for CPU. Default: `false`. |
| `resumeStreamsFor` | How long a client that watches a subtree may reconnect and be sent only what changed, before it is sent every chamber again, such as `"1h"`. `"0"` sends every chamber at each reconnect. Only `postgres` and `etcd` keep the history this needs; other storage always sends every chamber. Default: `"6h"`. Refer to [Resuming a stream](docs/design/subtree.md#resuming-a-stream). |
| `auth` | Sign-in and API keys. Refer to [Authentication](#authentication). |
| `webhooks` | URLs the server calls after the values at some chamber paths may have changed, so that a website can refresh the pages it built from them: a list of `name`, `url`, `paths` (up to 500), `secret` (a reference; `realm generate webhook-secret` makes one), and `fallbackSecrets`. Refer to [Refresh cached pages](#refresh-cached-pages). |

### Storage backends

| `storage` | Options | Notes |
|---|---|---|
| `file` | `path` | JSON files on disk, in the directory `path`. Writes replace files atomically, and a lock file serializes changes, so other processes can share the directory. Chamber names may not contain `\` or `:` or end in `.` or a space, which some file systems would read as other names. A chamber's history is kept under one file name that holds its whole path, so chamber paths are limited to about 200 bytes. |
| `boltdb` | `path` | An embedded key/value database, `realm.db` in the directory `path`. Only one process can open the database: another fails after 1 second. Each change, such as a chamber and its history entry, is saved in one transaction, so a crash never leaves half of it. |
| `bigcache` | `shards`, `life_window`, `clean_window` | In memory, for development and tests: data is lost when the server stops, and memory grows with every write. Entries are kept until then, unless you set `life_window` (a duration such as `"24h"`), which deletes each entry that long after it was written. |
| `gcs` | `bucket`, `prefix`, `endpoint` | Google Cloud Storage. Uses the standard Google credential chain. For an emulator such as fake-gcs-server, set `STORAGE_EMULATOR_HOST` instead of `endpoint`, and make that host the emulator's public host (`-public-host`). Earlier versions ignored `prefix`: if your config sets it, move the objects under the prefix or remove the option when you upgrade. |
| `s3` | `bucket`, `region`, `prefix`, `endpoint`, `force_path_style` | Amazon S3 or an S3-compatible service. Uses the standard AWS credential chain. On Amazon S3, a general purpose bucket: subtree reads list keys in order, which directory buckets do not. |
| `postgres` | `url`, `max_conns` | PostgreSQL. Supports several server replicas. Refer to [Run several replicas](#run-several-replicas). |
| `etcd` | `endpoints`, `prefix`, `username`, `password`, `ca_file`, `cert_file`, `key_file` | An etcd v3 cluster. Supports several server replicas. Refer to [Run several replicas on etcd](#run-several-replicas-on-etcd). |
| `cacheable` | `cache`, `source`, plus the options of both | A `cache` in front of a `source`. Reads fill the cache; writes go to the source and drop the entry from the cache. A `bigcache` cache keeps entries for `life_window` (default 5 minutes). The source cannot be `postgres` or `etcd`. |

For production, we recommend `postgres`, or `etcd` if you already run a
cluster (on Kubernetes, say). For a single replica, `cacheable` with
`bigcache` in front of `s3` also works.

> [!IMPORTANT]
> With any backend other than `postgres` and `etcd`, run only one server
> replica. Other backends check concurrent changes and send real-time updates
> only within one server.

### Run several replicas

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
- When you restore the database from a backup, run these statements before you
  start the servers. Every client is then sent all of its chambers again.
  Without them, a client may keep flags from before the restore for up to
  `resumeStreamsFor` (refer to
  [After a restore](docs/design/subtree.md#after-a-restore)).

  ```sql
  UPDATE realm_revision SET rev = rev + 1000000000;
  DELETE FROM realm_changes;
  ```

### Run several replicas on etcd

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
  [webhooks write every few seconds](docs/design/webhooks.md#what-it-costs).
  What etcd keeps is also what a client can catch up from when it reconnects:
  one that was away for longer is sent every chamber again.
- Before version 3.5.8, etcd does not say reliably what changed. If a member
  runs an earlier version when the server starts, the server logs a warning,
  and sends every chamber again to each client that reconnects.
- When you restore the cluster from a snapshot, add
  `--bump-revision 1000000000 --mark-compacted` to `etcdutl snapshot restore`
  (etcd 3.5.10 or later). Every client is then sent all of its chambers again.
  Without them, a client may keep flags from before the restore for up to
  `resumeStreamsFor` (refer to
  [After a restore](docs/design/subtree.md#after-a-restore)).

### With Docker

The image reads its config from `/etc/realm/realm.json`, a default location.
Mount your config file at that path, or set `REALM_CONFIG` to another path:

```bash
docker run -p 8080:8080 \
  -v "$PWD/configs/realm.json:/etc/realm/realm.json:ro" \
  ghcr.io/steviebps/realm
```

- The image runs as a non-root user.
- To require authentication without setting up sign-in, set a server secret
  and an admin key's hash (refer to
  [Make the first API key](#make-the-first-api-key)), and pass their
  variables into the container with
  `docker run -e REALM_SECRET -e REALM_ADMIN_KEY_HASH`, or mount them as
  files and refer to them as `${file:/run/secrets/…}`.

- To keep data from the `file` or `boltdb` backends, set `path` to a
  directory in `/var/lib/realm`. That directory is a volume.
- The `s3` and `gcs` backends work with Kubernetes workload identity. They need
  no more configuration.
- Use `GET /healthz` for liveness probes and `GET /readyz` for readiness
  probes. `/readyz` reports 503 when storage does not answer within 2 seconds,
  when the `postgres` or `etcd` change feed has stalled, and while the server drains for
  shutdown. It checks storage at most once a second, however often it is
  probed.

### Run in production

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
  `realm.server.streams.active`, `realm.server.streams.resumes` (the subtree
  streams that clients asked to continue, by `outcome`: `resumed`, or why
  not), `realm.postgres.feed.reconnects`,
  `realm.etcd.feed.restarts`, `realm.webhook.calls`,
  `realm.webhook.pending.age`, and `realm.flag.evaluations`: each flag the
  evaluation endpoint serves, by flag and the rule that served it (a
  stream counts its first event, then a flag only when another rule serves it;
  see [Measure who got what](#measure-who-got-what)).
- **Streams.** Beyond `maxStreams`, new streams get 503 and clients retry with
  backoff. Streams close after about 20 to 25 minutes and clients reconnect, so
  a revoked key or expired session loses its stream within that time. A stream
  whose client takes over 30 seconds to accept an event is closed. When storage
  fails, streams stay open and retry with backoff; clients keep their values.
  On `postgres` and `etcd`, a client that reconnects to a subtree is sent only
  the chambers that changed. It can reconnect to any replica: one that has yet
  to hear of the latest changes waits up to 3 seconds for them, then answers
  503, and the client tries again.
- **Capacity.** An idle stream takes about 50 KiB of memory (70 KiB when its
  chamber has 200 flags), and a change costs 40 to 260 µs of CPU per stream:
  allow about 10,000 streams per GiB of memory, and set `maxStreams` to
  match. 10,000 streams receive a change within 0.1 to 0.5 seconds. See
  [Stream capacity](docs/capacity.md) for the measurements.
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

## Manage flags

You can change flags in three ways:

- **Web UI** at `/ui/`. Edit targeting and rollouts, examine a diff before you
  save, and restore an earlier version from the history.
- **CLI** with `realm client`.
- **HTTP API** at `/v1/chambers/<path>`.

<picture>
  <source media="(prefers-color-scheme: dark)" srcset="docs/assets/ui-editor-dark.webp">
  <img alt="The flag editor in the realm web UI, open beside the list: the flag drawn as it is edited, and under it a rule that serves true to 25% of the tenants on version 4.2.0 or later in production" src="docs/assets/ui-editor-light.webp">
</picture>

### CLI

`realm client` sends requests to a running server. realm uses the first server
address it finds: `--address`, then `$REALM_ADDRESS`, then `client.address` in
the [config file](#where-realm-finds-its-config).

```bash
realm client list /                  # list the chambers below a path
realm client get /prod/checkout/     # show one chamber as JSON
realm client put /prod/checkout/     # make an empty chamber (fails if it exists)
realm client put /prod/checkout/ -f checkout.json  # create or replace from a file ("-" for stdin)
realm client delete /prod/checkout/  # delete a chamber (the chambers below it are kept)
realm client delete -r /prod/        # delete a chamber and every chamber below it
```

> [!NOTE]
> `realm client put -f` replaces the whole chamber. The file is validated
> first: an unknown field anywhere (a misspelled `schedule`, say) is an error,
> as is a name written twice in one object (a flag key, or a rule's
> `schedule`), as it is for every write to the server.

### Sealed flags

With `inheritable`, the nearest chamber that defines a flag wins, so anyone
who can write a child chamber can replace a parent's flag. To stop that, seal
the flag in the parent:

```json
{
  "rules": {
    "entitlement.onlineOrders": {
      "type": "boolean",
      "value": false,
      "sealed": true,
      "targeting": [
        { "clauses": [{ "attribute": "tenantId", "op": "in", "values": ["t-42"] }], "value": true }
      ]
    }
  }
}
```

- Every chamber below the parent serves the parent's definition. If several
  parents seal the flag, the farthest one wins.
- A write to a chamber below it that adds the flag, or changes the chamber's
  definition of it, fails with `400 Bad Request`. The error names the chamber
  that seals the flag. Admins get the same error.
- A definition saved below the parent before the seal is not served. It stays
  in its chamber until someone deletes it, and writes that leave it unchanged
  still succeed. `?inherit=layers` lists these definitions under `hidden`.
- To change the flag, edit it in the chamber that seals it, or unseal it there.
- Unsealing the flag, leaving it out of its chamber, or deleting that chamber
  serves the definitions the seal hid. If one breaks the `constraints` of a
  chamber above it, the write fails with `400 Bad Request`, naming it. Remove
  that definition first, or loosen the constraints in the same write.
- Without `inheritable`, `sealed` is stored but has no effect.

### Turning targeting off

To pull a feature in the middle of a rollout without losing the rollout, turn
the flag's targeting off. Its rules move from `targeting` to
`pausedTargeting`, and every context gets the default `value`:

```json
{
  "rules": {
    "checkout.newFlow": {
      "type": "boolean",
      "value": false,
      "pausedTargeting": [
        { "id": "pilots", "clauses": [{ "attribute": "locationId", "op": "in", "values": ["loc-123"] }], "value": true },
        { "id": "gradual", "value": true, "rollout": { "percentage": 25, "bucketBy": "locationId" } }
      ]
    }
  }
}
```

- To turn targeting back on, move the rules back to `targeting`. Rollouts are
  deterministic, so the same contexts get the feature again.
- In the web UI, use **Pause** and **Resume** on the flag's row, or
  **Turn targeting off** in the flag editor. You can still edit the rules
  while targeting is off.
- SDKs that predate `pausedTargeting` ignore it. They see no `targeting`, so
  they serve the default too.
- A write with rules in both `targeting` and `pausedTargeting` fails with
  `400 Bad Request`.
- Turning targeting off changes only this chamber's definition. Chambers below
  it that override the flag still serve their own definitions. To turn the
  flag off everywhere below, seal it as well.

### HTTP API

The OpenAPI 3.2 document [`sdk/schema/openapi.json`](sdk/schema/openapi.json)
describes the API, including its server-sent event streams, and each server
serves it at `/v1/openapi.json`. Every API response links to it with a
`Link: </v1/openapi.json>; rel="describedby"` header.

| Request | Result |
|---|---|
| `GET /v1/chambers/<path>` | Returns the chamber, with the flags that it inherits. |
| `GET /v1/chambers/<path>?inherit=false` | Returns the chamber as stored, with an `ETag`. |
| `GET /v1/chambers/<path>?inherit=layers` | Returns the chamber and each parent chamber its inherited view consults, nearest first, and which chamber serves each flag (`sources`). Also returns the flags that parents seal (`sealedBy`) and the definitions that those seals hide (`hidden`). Needs read access to the chamber only, as for the inherited view: its parents are what it is built from. |
| `GET /v1/chambers/<path>?list=true` | Lists the chambers below the path. |
| `GET /v1/chambers/<path>?watch=true` | Streams the chamber as server-sent events. |
| `GET /v1/chambers/<path>?subtree=true` | Returns the chamber and every chamber below it, each with the flags that it inherits. Refer to [Serve many tenants and locations](#serve-many-tenants-and-locations). |
| `GET /v1/chambers/<path>?subtree=true&watch=true` | Streams the chambers of the subtree as server-sent events: each chamber, then `synced`, then each change. With `&since=<position>`, sends only the chambers that changed after that position, then `synced`. |
| `POST /v1/chambers/<path>` | Creates or replaces the chamber. |
| `PATCH /v1/chambers/<path>` | Merges the body into the chamber. |
| `DELETE /v1/chambers/<path>` | Deletes the chamber. The chambers below it are kept. |
| `DELETE /v1/chambers/<path>?recursive=true` | Deletes the chamber and every chamber below it in one change, and returns the deleted paths. Refused for `/`. |
| `GET /v1/history/<path>` | Returns the change history of the chamber. |
| `POST /v1/evaluate/<path>` | Evaluates every flag for the context in the body. Returns only the values. |
| `POST /v1/evaluate/<path>?watch=true` | Streams the evaluated values as server-sent events. |
| `GET /healthz` | Returns the health of the server. |
| `GET /readyz` | Returns whether the server should receive traffic. |
| `GET /v1/openapi.json` | Returns the OpenAPI document of the API, which describes every route above and the rest (the catalog, keys, and sign-in). |
| `GET /v1/docs` | Shows the OpenAPI document and the wire schema as a reference page: every operation, with an example `curl` command, and every type. |

On storage that tracks revisions (`postgres`, `etcd`, and `boltdb` without a
cache), chamber reads and evaluations carry an `X-Realm-Revision` header, and
each event of a stream carries the same revision as its `id`. It is the
highest storage revision among the chamber and the parents its inherited view
merges, so a write to any of them changes it. A write that leaves a stream's
payload unchanged sends nothing, so a stream's last `id` may be older than the
chamber's revision while describing the same data. The revision names a
version of the chamber but does not order versions: deleting a parent chamber
can lower it.

On `postgres` and `etcd`, a subtree read carries an `X-Realm-Position` header,
and a subtree stream's `synced` and `position` events hold a `position`: how
far through the storage's changes the chambers you received are complete. When
you reconnect, send the last one back as `since`. The SDKs do this for you.
Don't look inside a position or compare two of them: after a restore, a newer
one can be lower. Refer to
[Resuming a stream](docs/design/subtree.md#resuming-a-stream).

To prevent lost updates, send `If-Match: <etag>` with a write. If the chamber
changed after you read it, the server returns `412 Precondition Failed`. To make
sure that you do not replace an existing chamber, send `If-None-Match: *`.

## Use the Go SDK

The SDK gets a chamber when it starts. It keeps a local copy of the chamber and
reads flags from that copy, so a flag read sends no network request. To read
the chambers of many tenants or locations with one client, refer to
[Serve many tenants and locations](#serve-many-tenants-and-locations).

### Read flags

```go
package main

import (
	"context"
	"fmt"
	"log"
	"net/http"
	"os"

	"github.com/steviebps/realm/client"
	realm "github.com/steviebps/realm/pkg"
)

func main() {
	c, err := client.NewHttpClient(&client.HttpClientConfig{
		Address: "http://localhost:8080",
		Token:   os.Getenv("REALM_TOKEN"), // only if the server has auth enabled
	})
	if err != nil {
		log.Fatal(err)
	}

	rlm, err := realm.NewRealm(
		realm.WithHttpClient(c),
		realm.WithPath("/prod/checkout/"),
		realm.WithVersion("v1.0.0"),
	)
	if err != nil {
		log.Fatal(err)
	}
	// If realm is unreachable, Start returns the error but keeps retrying in
	// the background; until it succeeds, reads return your fallbacks. Don't
	// exit: a service that cannot start without realm turns a realm outage
	// into its own. Calling Start again reports the current state (nil once
	// flags have loaded, else the latest failure) without loading again;
	// after Stop, Start starts realm again.
	if err := rlm.Start(); err != nil {
		log.Printf("serving fallback values until realm is reachable: %v", err)
	}
	defer rlm.Stop()

	// Outside a request, make a context that holds the current snapshot.
	ctx := rlm.NewContext(context.Background())
	port, _ := rlm.Float64(ctx, "port", 3000)

	mux := http.NewServeMux()
	mux.HandleFunc("/", func(w http.ResponseWriter, r *http.Request) {
		msg, _ := rlm.String(r.Context(), "message", "Hello, world!")
		// plain text: a flag value is data, never markup
		w.Header().Set("Content-Type", "text/plain; charset=utf-8")
		_, _ = w.Write([]byte(msg))
	})

	// Pin one snapshot to each request, so every flag read in it agrees.
	handler := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		mux.ServeHTTP(w, r.WithContext(rlm.NewContext(r.Context())))
	})
	log.Fatal(http.ListenAndServe(fmt.Sprintf(":%d", int(port)), handler))
}
```

The read methods are `Bool`, `String`, `Float64`, and `CustomValue` (decodes
JSON into a value that you supply). If a flag is missing or has a different
type, `Bool`, `String`, and `Float64` return your fallback, their last
argument, and an error. For a full example with graceful shutdown, refer to
[examples/go/main.go](examples/go/main.go).

### Set attributes for targeting

Attributes come from two sources. If the two sources set the same attribute,
the request value replaces the process value.

- **Process attributes** describe the deployment. Set them one time on the SDK.
- **Request attributes** describe the subject of a request. Attach them to the
  request context.

```go
rlm, _ := realm.NewRealm(
	realm.WithHttpClient(c),
	realm.WithPath("/prod/checkout/"),
	realm.WithVersion("v2.3.0"), // sets the "version" attribute
	realm.WithAttributes(map[string]string{
		"environment": "prod",
		"service":     "checkout",
		"buildSha":    sha,
	}),
)

ctx := rlm.NewContextWithEvaluation(r.Context(), realm.EvaluationContext{
	Key:        userID, // the "key" attribute
	Attributes: map[string]string{"tenantId": tenantID, "locationId": locationID},
})
enabled, _ := rlm.Bool(ctx, "new-checkout", false)
```

### Get updates

By default, the SDK gets changes in real time, as the TypeScript SDK does: the
server sends them over server-sent events. If the stream keeps failing (three
attempts in a row, or a minute without a delivery), for example because the
server is at its stream limit or a proxy buffers the stream, the SDK also polls
at the polling interval until the stream recovers. If the server does not
support streaming, the SDK polls, and tries the stream again every few
minutes. To only poll, use `WithStreaming(false)`; the SDK then polls every 15
minutes. To change the interval, use `WithPollingInterval` (at least 1
second):

```go
rlm, err := realm.NewRealm(
	realm.WithHttpClient(c),
	realm.WithPath("/prod/checkout/"),
	realm.WithStreaming(false),
	realm.WithPollingInterval(5*time.Minute),
)
```

To watch a chamber without the SDK, use curl:

```bash
curl -N 'http://localhost:8080/v1/chambers/prod/checkout/?watch=true'
```

The SDK never stops your service: when realm is unreachable it keeps serving
the last flags it loaded (or your fallbacks), and retries with jittered backoff,
honoring `Retry-After`. A refused key (401, 403) or a missing chamber (404) is
retried after minutes rather than seconds. It logs at `info` and above (set
your own logger with `WithLogger`), with a `component=realm` field: the first
failure and the recovery, and repeated failures at most every 5 minutes.

To record which configuration a request ran under (on its spans or logs, for
example), call `Revision` with the request's context. It returns the server's
revision of the snapshot pinned to the context (see `X-Realm-Revision` under
[HTTP API](#http-api)), or `0` before a chamber loads or when the server's
storage does not track revisions.

```go
ctx = rlm.NewContext(ctx)
span.SetAttributes(attribute.String("realm.revision", strconv.FormatUint(rlm.Revision(ctx), 10)))
```

If you cache what you build from flags, such as a page or a response, pin the
chamber, then call `ValidUntil`, then read the flags. `ValidUntil` returns
the next time a schedule in the chamber starts or ends, or the zero time when
none will. Drop what you built then, or at your usual maximum age if that is
sooner:

```go
ctx = rlm.NewContext(ctx) // or NewContextWithEvaluation
expires := time.Now().Add(time.Hour)
if t := rlm.ValidUntil(ctx); !t.IsZero() && t.Before(expires) {
	expires = t
}
banner, _ := rlm.String(ctx, "banner", "")
```

Before the first load, when flags return your fallbacks, it returns the
current time, so that you don't keep them. It cannot know that someone will
change a flag sooner. For that, use a [webhook](#refresh-cached-pages).

The SDK reads flags written by newer realm servers: a targeting rule that uses
an operator it does not know never applies, and a flag of a type it does not
know returns your fallback with an error. The server refuses both in writes it
does not support.

### Measure who got what

During a percentage rollout you will want to compare the contexts that got a
feature with the rest. The SDK counts every value a getter serves (not your
fallback, when a flag is missing or of another type) as the OpenTelemetry
counter `realm.flag.evaluations`, with two attributes:

- `flag`: the flag's key;
- `rule`: the targeting rule that served the value, by its `id`; by its
  position (`#2`) when it has none; or `default`.

It carries no chamber path, so a `WithPathTemplate` over thousands of tenants
adds no series. Chambers that define a flag differently count together: a
rollout's `default` includes the contexts of chambers that override the flag.
Record `ChamberPath(ctx)` yourself where you need it.

Recording the rule rather than the value keeps the number of series bounded,
for string and `custom` flags too; join `rule` to your own metrics by the rule
id. Give rules ids (the UI gives new ones an id such as `r-k3x9q2`): a rule's
position changes when rules are reordered. The ids `default` and those starting
with `#` are reserved.

The SDK uses the global meter provider (`otel.SetMeterProvider`), like its
traces. Counting adds an atomic increment to a flag read (and, on a flag's
first read after the chamber changes, finds its counters), never an allocation
after that; the counts are read when your exporter collects them.

To split a request's outcome (its errors, its latency, a conversion it
records) by what it was served, the SDK also sets each value a getter serves
on the span in the getter's context, when that span records:

- `realm.rule.<flag>`: the rule that served it, named as `rule` above;
- `realm.flag.<flag>`: the value, for boolean and number flags only (string
  and `custom` values can be large or sensitive; the rule names them).

`<flag>` is the flag's key with every character outside `A-Z a-z 0-9 _`
replaced by `_`, so `new-checkout` sets `realm.flag.new_checkout`. Group or
filter your spans by these in any tracing tool. Nothing from the evaluation
context is set; add what you need yourself. A span that does not record
(sampled out) gets nothing, and a read that does not record allocates nothing.
To keep them off a span, read with a context whose span does not record:

```go
quiet := trace.ContextWithSpanContext(ctx, trace.SpanContextFromContext(ctx))
enabled, _ := rlm.Bool(quiet, "new-checkout", false)
```

See [docs/design/monitoring.md](docs/design/monitoring.md) for why these.

## Use the TypeScript SDK

[`sdk/typescript`](sdk/typescript) has two clients. Install it with
`npm install @steviebps/realm-sdk`; it is released with realm, at the same
version.

| Client | Use it in | API key | Where flags are evaluated |
|---|---|---|---|
| `ServerClient` | Node services | `read` | in your process, like the Go SDK |
| `BrowserClient` | browsers | `evaluate` | on the server, so the rules stay private |

```ts
import { BrowserClient } from '@steviebps/realm-sdk';

const flags = new BrowserClient({
  address: 'https://realm.example.com',
  token: 'realm_…', // an evaluate key
  path: '/prod/web/',
  context: { key: userId, attributes: { tenantId } },
});
flags.subscribe(() => render()); // runs when a value changes
await flags.start().catch(() => {}); // on failure, it retries; getters return fallbacks meanwhile
flags.bool('new-checkout', false);
```

Both clients receive changes over server-sent events. For the options and the
`ServerClient` API, refer to [sdk/typescript/README.md](sdk/typescript/README.md).

Other languages can call the evaluation endpoint directly:

```bash
curl -X POST http://localhost:8080/v1/evaluate/prod/web/ \
  -H "Authorization: Bearer $REALM_TOKEN" \
  -H 'Content-Type: application/json' \
  -d '{"key": "user-123", "attributes": {"tenantId": "acme"}}'
```

### Use the BrowserClient in React

`@steviebps/realm-sdk/react` has a provider and hooks for a `BrowserClient`.

1. Make the client and wrap the app in a `RealmProvider`. The provider starts
   the client, and evaluates again when `context` changes, for example when a
   user signs in:

   ```tsx
   // App.tsx
   import { BrowserClient } from '@steviebps/realm-sdk';
   import { RealmProvider } from '@steviebps/realm-sdk/react';

   const flags = new BrowserClient({
     address: 'https://realm.example.com',
     token: 'realm_…', // an evaluate key
     path: '/prod/web/',
   });

   export function App({ user }: { user: User }) {
     return (
       <RealmProvider client={flags} context={{ key: user.id, attributes: { tenantId: user.tenantId } }}>
         <Checkout />
       </RealmProvider>
     );
   }
   ```

2. Read flags in your components:

   ```tsx
   // Checkout.tsx
   import { useBoolFlag } from '@steviebps/realm-sdk/react';

   export function Checkout() {
     const newCheckout = useBoolFlag('new-checkout', false);
     return newCheckout ? <NewCheckout /> : <LegacyCheckout />;
   }
   ```

Until the first evaluation arrives, the hooks return their fallbacks, or
the `bootstrap` or stored values for the context if you set the client's
`bootstrap` or `storage` options (see
[Start offline](sdk/typescript/README.md#start-offline));
`useRealmStatus()` tells you when it has arrived and where the values came from. When a value changes on the server,
React renders the components that use that flag again. For every hook, refer
to [sdk/typescript/README.md](sdk/typescript/README.md#react).

## Organize flags

### Serve many tenants and locations

A service that serves many tenants can keep one chamber per tenant and per
location, and read them all with one client. A layout that works well:

```text
/prod/                          release flags, kill switches, entitlements (rules on tenantId, locationId)
├── regions/<region>/           regulated values
└── tenants/<tenantId>/         tenant defaults
    └── <locationId>/           location overrides
```

Use one chamber per location, not one targeting rule per location. In a
shared chamber, every edit contends on one ETag (an edit made while someone
else saved fails with `412`), and the change history keeps only the last 200
edits of a chamber, so the edits of one location push out the history of the
others. Separate chambers also let you scope an API key to one tenant. Flags
that decide for many tenants at once, such as a release or an entitlement,
belong in `/prod/` as targeting rules on `tenantId` or `locationId`. Chambers
under `regions/` are not parents of the tenants' chambers, so a service that
needs them reads them with a second client.

To read every tenant's and location's chamber, give the SDK a path template
instead of a path. The SDK reads (or watches) every chamber below the
template's root, here `/prod/tenants/`, and picks the chamber for each
request from its attributes:

```go
rlm, err := realm.NewRealm(
	realm.WithHttpClient(c),
	realm.WithPathTemplate("/prod/tenants/{tenantId}/{locationId}/"),
)
// …
ctx := rlm.NewContextWithEvaluation(r.Context(), realm.EvaluationContext{
	Key:        userID,
	Attributes: map[string]string{"tenantId": tenantID, "locationId": locationID},
})
enabled, _ := rlm.Bool(ctx, "new-checkout", false)
log.Printf("flags from %s", rlm.ChamberPath(ctx)) // for example /prod/tenants/t-42/loc-7/
```

```ts
const realm = new ServerClient({
  address: 'https://realm.example.com',
  token: process.env.REALM_TOKEN, // a read key for /prod/tenants/
  pathTemplate: '/prod/tenants/{tenantId}/{locationId}/',
});
await realm.start().catch(() => {}); // on failure, it retries; getters return fallbacks meanwhile
realm.bool('new-checkout', { key: userId, attributes: { tenantId, locationId } }, false);
```

- **The deepest existing chamber wins.** A request gets the chamber of the
  deepest path that exists: a location without a chamber gets its tenant's,
  and a tenant without one gets the view of `/prod/tenants/` (which inherits
  `/prod/`). So you create a chamber only for a location that needs its own
  values. A missing or mistyped attribute falls back the same way, without
  an error: `ChamberPath(ctx)` in Go and `chamberPath(context)` in TypeScript
  return the path that a request got.
- **Every chamber inherits as usual**, so a location's chamber holds the
  flags of its tenant, of `/prod/`, and of `/`, and sealed flags stay sealed.
- **Size cap.** The server refuses a subtree with more than
  `maxSubtreeChambers` paths below its root (default 10,000; refer to
  [Server settings](#where-realm-finds-its-config)) with `413`. The SDK then keeps
  the chambers it has and retries. Raise the cap, or use a template with a
  deeper root.
- **Reconnects.** On `postgres` and `etcd`, an SDK that reconnects is sent only
  the chambers that changed while it was away. With other storage, it is sent
  every chamber again.
- The SDK's API key needs read access to the template's root.

For the HTTP API and the rules for templates, refer to
[docs/design/subtree.md](docs/design/subtree.md).

### Release flags and kill switches

Set your fallback to the safe state. The SDKs return it whenever they have no
value from realm: before the first load succeeds (for example, when realm is
unreachable as your service starts), and when the flag is missing or has
another type. For a release flag, the safe state is usually off, the code path
that is already in production.

A kill switch turns off a feature that is already live. Name it so that
`false` keeps the feature running (`search.disabled`, say). Make `false` its
default value and your fallback, and seal it in `/prod/` so no tenant's
chamber can override it. To pull the feature, set its `value` to `true` in
`/prod/`. Browser apps whose chambers inherit from `/prod/` receive its value
too; to keep a switch from them, seal it in a chamber that only your services
inherit from.

To pull a release flag in the middle of a rollout, turn its targeting off
(see [Turning targeting off](#turning-targeting-off)): every context gets
the default value, and the rollout is kept for when you turn targeting back on.

### What does not belong in realm

- **Secrets.** Every SDK that reads a chamber gets all of its flags, the web
  UI shows them, and the change history keeps them. Keep passwords, tokens,
  and keys in a secret manager.
- **Records that a database must constrain or join on**, such as the list of
  a tenant's locations or the data that other tables refer to. realm has no
  foreign keys, unique constraints, or queries across chambers. Keep those
  records in your database, and use realm for the flags that change how your
  service treats them.

## Refresh cached pages

A website that caches the pages it builds from flags keeps showing the old
value after the flag's value changes. That happens in two ways, and each has
its own fix:

- **Someone changes a flag.** Nobody knows that ahead, so realm tells your
  website with a **webhook**: it calls when the values at some chamber paths
  may have changed, and your website drops the pages it built from them.
- **A scheduled rule starts or ends.** The SDK knows when, so your website
  asks it and lets the page expire then. realm makes no call for this.

The example is a Next.js 16 website with a page for each tenant and location,
which picks each page's chamber with a
[path template](#serve-many-tenants-and-locations). The steps are the same for
any website with a cache.

1. Make a secret. realm signs its calls with it, and your website checks them.
   Give it to both as `REALM_WEBHOOK_SECRET`:

   ```bash
   realm generate webhook-secret
   ```

2. Add the webhook to the server's config, with the chamber paths your website
   reads. The secret must be a reference, as here:

   ```json
   "server": {
     "webhooks": [
       {
         "name": "site",
         "url": "https://www.example.com/api/realm",
         "paths": ["/prod/tenants/"],
         "secret": "${REALM_WEBHOOK_SECRET}"
       }
     ]
   }
   ```

3. Turn on Next.js's `'use cache'`, and connect the website to realm:

   ```ts
   // next.config.ts
   import type { NextConfig } from 'next';

   const config: NextConfig = {
     cacheComponents: true, // turns on 'use cache'
     partialPrefetching: true, // without it, visitors can get values that the build saved
   };
   export default config;
   ```

   ```ts
   // app/realm.ts
   import { ServerClient } from '@steviebps/realm-sdk';

   export const realm = new ServerClient({
     address: process.env.REALM_ADDRESS!,
     token: process.env.REALM_TOKEN, // a read key, if the server has auth
     pathTemplate: '/prod/tenants/{tenantId}/{locationId}/',
   });

   // not in `next build`, which must not save flag values
   if (process.env.NEXT_PHASE !== 'phase-production-build') {
     await realm.start().catch(() => {}); // on failure, it retries; getters return fallbacks meanwhile
   }
   ```

   Next.js 16.5 can show a value that `next build` saved long after your
   website dropped the page. So the SDK doesn't start in the build: until it
   does, `validUntil` is the present, and Next.js doesn't save what expires so
   soon.

4. Tag each cached page with the chamber path it reads and every path above
   it, so that a call for any of them drops the page. Let the page expire when
   the next schedule starts or ends, if that is before its usual maximum age:

   ```ts
   // app/realm-cache.ts
   export function realmTags(path: string): string[] {
     const names = path.split('/').slice(0, -1); // path ends with a slash
     return names.map((_, i) => `realm:${names.slice(0, i + 1).join('/')}/`);
   }

   // the lifetime of Next.js's 'hours', or until validUntil if that is sooner
   export function realmLife(validUntil: Date | undefined) {
     // at least a second, as validUntil may have passed since you asked
     const left = validUntil ? Math.max(1, Math.floor((validUntil.getTime() - Date.now()) / 1000)) : Infinity;
     // stale: how long a visitor's browser may reuse the page, 30 at the least
     return { stale: 30, revalidate: Math.min(3600, left), expire: Math.min(86400, left) };
   }
   ```

   ```tsx
   // app/banner.tsx
   import { cacheLife, cacheTag } from 'next/cache';
   import { realm } from './realm';
   import { realmLife, realmTags } from './realm-cache';

   export async function Banner({ tenantId, locationId }: { tenantId: string; locationId: string }) {
     'use cache';
     const flags = realm.pin({ attributes: { tenantId, locationId } });
     cacheLife(realmLife(flags.validUntil()));
     cacheTag(...realmTags(`/prod/tenants/${tenantId}/${locationId}/`));
     return <p>{flags.string('banner', '')}</p>;
   }
   ```

   Fill in the whole path, as here, even when the tenant or location has no
   chamber of its own. Don't use `chamberPath(context)`: it returns the
   chamber the page got its values from, so the page would miss the call when
   someone creates a nearer one.

   Render the component inside `<Suspense>`, as in
   `<Suspense><Banner tenantId={…} locationId={…} /></Suspense>`. Next.js does
   not prerender what expires within five minutes. In the build every banner
   does, so without `<Suspense>`, `next build` fails.

5. Handle the call. Check its signature, drop the pages, then answer `2xx`.
   realm's calls follow the
   [Standard Webhooks](https://www.standardwebhooks.com/) specification, which
   has libraries for many languages. For this one, run
   `npm install standardwebhooks`:

   ```ts
   // app/api/realm/route.ts
   import { revalidateTag } from 'next/cache';
   import { Webhook } from 'standardwebhooks';
   import type { WebhookMessage } from '@steviebps/realm-sdk';

   const webhook = new Webhook(process.env.REALM_WEBHOOK_SECRET!);

   export async function POST(request: Request) {
     const body = await request.text(); // the exact bytes realm signed
     let message: WebhookMessage;
     try {
       message = webhook.verify(body, Object.fromEntries(request.headers)) as WebhookMessage;
     } catch {
       return new Response(null, { status: 401 });
     }
     if (message.type === 'chambers.changed') {
       for (const path of message.data.paths) {
         // without expire: 0, the next visitor still gets the old page
         revalidateTag(`realm:${path}`, { expire: 0 });
       }
     }
     return new Response(null, { status: 204 });
   }
   ```

6. Deploy the website, restart every realm server with the new config, and
   then clear the website's cache. realm calls only about changes made after
   that.

7. Try it: open a page, change its flag in the UI, wait five seconds, and
   reload. The page shows the new value.

For pages to stay current, your website must:

- **Keep its SDK streaming**, the default. realm waits two seconds after a
  change before it calls, so that the SDK has the new value first. An SDK that
  polls may not have it for minutes, and the page would be rebuilt with the old
  value.
- **Give cached pages a maximum age** too, as `realmLife` does here.
  It corrects a page that was built while the SDK was disconnected from realm.
- **Clear its cache when a change could have passed it by:**
  - After every deployment, if your build saves flag values (the one above
    doesn't). When someone changes a flag between the build and the
    deployment, realm calls the website that is still deployed, and the new
    one starts with the old value.
  - After you change a webhook's `name`, `url`, or `paths`, once every realm
    server runs the new config. Changes made meanwhile may be announced as the
    old config says, or not at all.
  - After you restore realm's storage from a backup, which makes no call.

  In Next.js, call a route handler of the website's own that checks a secret
  and runs `revalidateTag('realm:/prod/tenants/', { expire: 0 })`, once for
  each of the webhook's `paths`.
- **Drop the page from every instance's cache.** A call reaches one instance.
  If each instance of your website has a cache of its own, share the cache or
  pass the call on. For Next.js, refer to its
  [cache handlers](https://nextjs.org/docs/app/api-reference/config/next-config-js/cacheHandlers).
- **Drop the page from a CDN** too, if one caches your pages, and limit how
  long it keeps them. Next.js tells a CDN the page's whole lifetime, however
  little of it is left, so a CDN can keep a page past the start or end of a
  schedule.
- **Answer `2xx` only once the pages are dropped.** After any other answer,
  or none within 15 seconds, realm calls again until your website answers
  `2xx`, at most about 5 minutes apart. It may also repeat a call that worked,
  which must do no harm.

A page that is already open in a browser doesn't change by itself. Next.js also
reuses a page for up to 30 seconds when a visitor follows links on the website,
whatever the webhook dropped. For values that must change in front of the
visitor, use the [`BrowserClient`](sdk/typescript/README.md).

If a page stays old after a schedule starts or ends, check that it uses
`validUntil` (in Go, `ValidUntil`, called [before you read the
flags](#use-the-go-sdk)).

If a page stays old after someone changes a flag, look at the server's log for
`webhook call`. It has a line for each call that worked, and says when your
website could not be reached or answered something other than `2xx`. When there
is no such line, the change was outside the webhook's `paths`, or `logLevel`
hides `info` lines. With several servers, one of them makes the calls, so look
in every server's log. For how realm sends calls, and how to replace the
secret, refer to
[docs/design/webhooks.md](docs/design/webhooks.md).

## Authentication

> [!WARNING]
> If the server config has no `auth` block, all users that can connect to the
> server can read and change all flags.

Authentication has three parts:

- **Sign-in** for the web UI, with any OIDC provider or GitHub. Each user gets
  the role `viewer`, `editor`, or `admin`. A grant can give a role only on the
  chambers beneath some paths, so support can edit the tenant chambers while
  engineers edit everything.
- **API keys** for applications and automation. An `evaluate` key is for
  browsers: it can only evaluate flags, so you can put it in front-end code. It
  gets the value of every flag its chambers hold or inherit, so keep
  server-only flags in a chamber that browser apps do not inherit from (refer to
  [Evaluate keys](docs/design/evaluation.md#evaluate-keys)). A `read` key is
  for server SDKs. A `write` key is for automation. Keep `read` and `write`
  keys secret: the evaluation endpoint refuses them, like the admin
  key, with 403 on requests with an `Origin` header, which browsers send.
  A key gives access to its path and to all chambers below it. A `read` or
  `write` key made with `--catalog` may also label values in the attribute
  catalog, so automation can name the tenants or locations it creates.
- **An admin key**, whose hash the server config lists, for headless
  installs and automation. It can do everything an `admin` user can, including making and
  revoking API keys.

To turn authentication on, add an `auth` block to the server settings with
a server `secret`, and sign-in, an admin key, or both. Without sign-in,
nobody can use the web UI and only API keys work, which suits a container
that only serves SDKs.

realm makes its secrets, and the config refers to them, never holding them:
realm refuses to start with a secret written into it. Keep each in a secret
manager, and let the platform put it in realm's environment (`${NAME}`) or
in a file (`${file:/path}`):

```bash
realm generate secret      # realm_secret_…, which every server shares
realm generate admin-key   # realm_admin_…, then its sha256: hash
```

```json
"auth": {
  "secret": "${REALM_SECRET}",
  "adminKeyHashes": ["sha256:…"]
}
```

realm derives from `secret` the key of its cookies, and the key that signs
its access log. realm records every access change (a key created or
revoked, a grant stored or removed, a config loaded) in that log, and its
API keys and stored grants are what the log says, so someone who can write
realm's storage but doesn't hold the secret cannot add an API key. The
config lists only each admin key's hash. Admins read the log on the UI's
Access page (Access, in the user menu), or with `GET /v1/access`. To rotate
the secret, refer to [Rotating](docs/design/auth.md#rotating); for
Terraform and secret managers, to
[Supplying secrets](docs/design/auth.md#supplying-secrets).

| Role | Can |
|---|---|
| `viewer` | Read chambers and their history. |
| `editor` | Also create, change, delete, and restore chambers. |
| `admin` | Also manage API keys, stored grants, and the attribute catalog, and read the access log. Admin grants cannot be limited to `paths`. |

Sign-in needs `providers` (OIDC issuers or GitHub, each with a client ID and
secret), an `externalURL` whose `/v1/auth/callback/<provider name>` you
register with each provider, and `access`, whose grants give roles by
email, email domain, GitHub organization, or group (an OIDC provider's
groups claim, or GitHub teams). Admins may also store grants of the `editor` and
`viewer` roles, which add to the config's, with `POST /v1/grants` (and
remove them with `DELETE /v1/grants/<id>`), or on the UI's Access page;
`GET /v1/grants` lists them with the config's. A user who matches no grant cannot sign in. Refer to
[docs/design/auth.md](docs/design/auth.md#configuration),
[Groups](docs/design/auth.md#groups), and
[Stored grants](docs/design/auth.md#stored-grants).

### Make the first API key

Administrators who sign in manage keys in the web UI (**API keys** in the
header menu). Without the UI, use the admin key:

1. Make a server secret and an admin key. Keep the key for the automation
   that uses it, and give the secret and the key's hash to the server as
   environment variables:

   ```bash
   export REALM_SECRET=$(realm generate secret)
   { read -r REALM_ADMIN_KEY; read -r REALM_ADMIN_KEY_HASH; } < <(realm generate admin-key)
   export REALM_ADMIN_KEY_HASH
   ```

2. Refer to them in the server config, and start the server:

   ```json
   "auth": {
     "secret": "${REALM_SECRET}",
     "adminKeyHashes": ["${REALM_ADMIN_KEY_HASH}"]
   }
   ```

3. Make a key with `realm client keys`, which calls the running server:

   ```bash
   REALM_TOKEN=$REALM_ADMIN_KEY realm client keys create --name checkout --access read --path /prod/
   ```

4. Copy the token from the output. realm shows the token one time only and
   keeps only a hash of it.

Other key commands:

```bash
realm client keys list
realm client keys revoke <id>
```

The server accepts a new key immediately. With several replicas, the others
stop accepting a revoked key in 30 seconds or less.

The admin key is not stored: realm keeps a hash of it in memory. To change it,
change the variable and restart the server.

### Use an API key

The SDK and the CLI send the key as a bearer token
(`Authorization: Bearer realm_…`).

- **SDK:** set `Token` in `client.HttpClientConfig`.
- **CLI:** realm uses the first value it finds: `--token`, then `$REALM_TOKEN`,
  then `client.token` in the config file.

```bash
export REALM_ADDRESS=https://realm.example.com
export REALM_TOKEN=realm_…
realm client get /prod/checkout/
```

## Reference

### Global CLI flags

| Flag | Meaning |
|---|---|
| `-c`, `--config` | The realm config file. Default: `$REALM_CONFIG`, then the [default locations](#where-realm-finds-its-config). |
| `-a`, `--address` | The address of the realm server (`realm client`). Default: `$REALM_ADDRESS`, then `client.address` in the config file. |
| `--token` | The API key (`realm client`). |
| `-d`, `--debug` | Run in debug mode. |
| `--traces` | Export traces and metrics: `off` (default), `otlp`, or `stdout`. Default: `$REALM_TRACES`, then `off`. |

`realm server` also accepts `--dev` (in-memory storage, no config file) and
`--port`.

### Environment variables

| Variable | Meaning |
|---|---|
| `REALM_CONFIG` | The config file, when `--config` is not given. |
| `REALM_ADDRESS` | The server address for `realm client`, when `--address` is not given. |
| `REALM_TOKEN` | The API key for `realm client`, when `--token` is not given. |
| `REALM_LOG_FORMAT` | `json` or `console` log output. |
| `REALM_TRACES` | `off`, `otlp`, or `stdout` telemetry export, when `--traces` is not given. |

## Documentation

- [docs/ARCHITECTURE.md](docs/ARCHITECTURE.md): the data model, request flow, storage, and roadmap.
- [docs/design/targeting.md](docs/design/targeting.md): the targeting and rollout design.
- [docs/design/constraints.md](docs/design/constraints.md): flag descriptions and value constraints.
- [docs/design/auth.md](docs/design/auth.md): the authentication design and the `auth` config.
- [docs/design/evaluation.md](docs/design/evaluation.md): server-side evaluation and the TypeScript SDK.
- [docs/design/subtree.md](docs/design/subtree.md): subtree reads and watches, and path templates.
- [docs/design/webhooks.md](docs/design/webhooks.md): webhooks that tell a website to refresh.
- [docs/capacity.md](docs/capacity.md): how many streams a server holds, and what a change costs.
- [CONTRIBUTING.md](CONTRIBUTING.md): build, test, and send a pull request.

## License

realm is licensed under the Apache License 2.0. Refer to [LICENSE.txt](LICENSE.txt).

The release archives and the container image (in `/usr/share/doc/realm/`)
also carry `THIRD_PARTY_NOTICES.md`: the licenses of the Go modules and UI
packages built into realm, written by `go run ./scripts/notices` after the UI
is built. The running server serves the UI's part at `/ui/licenses.md`.
