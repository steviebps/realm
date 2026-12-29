# Configure the server

## Dev mode

Dev mode uses in-memory storage on port 8080. It needs no config file.

```bash
realm server --dev
```

## With a config file

1. Write a config file. Start from [configs/realm.json](../../configs/realm.json):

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

### Where realm finds its config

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
| `maxStreams` | The most watch streams the server holds open at once. Evaluation streams may take at most three quarters of them, so server SDKs always find room. Allow about 10,000 per GiB of memory ([Stream capacity](../capacity.md)). Default: `10000`. |
| `maxSubtreeChambers` | The most chambers below the root of a subtree read or watch (`?subtree=true`), counting paths that only lead to chambers. The server refuses a larger subtree with 413. Default: `10000`. Refer to [Serve many tenants and locations](flags.md#serve-many-tenants-and-locations). |
| `disableSubtreeCompression` | Turns off gzip for subtree reads and watches (`?subtree=true`), which the server otherwise sends to clients that accept it. Each stream compresses its own copy of every event, so this trades bandwidth for CPU. Default: `false`. |
| `resumeStreamsFor` | On `postgres` and `etcd`, a client that reconnects to a subtree is sent only what changed, for this long after it was last sent everything. `"0"` always sends everything. Default: `"6h"`. Refer to [Resuming a stream](../design/subtree.md#resuming-a-stream). |
| `auth` | Sign-in and API keys. Refer to [Authentication](authentication.md). |
| `webhooks` | URLs the server calls after the values at some chamber paths may have changed, so that a website can refresh the pages it built from them: a list of `name`, `url`, `paths` (up to 500), `secret` (a reference; `realm generate webhook-secret` makes one), and `fallbackSecrets`. Refer to [Refresh cached pages](cached-pages.md). |

## Storage backends

| `storage` | Options | Notes |
|---|---|---|
| `file` | `path` | JSON files on disk, in the directory `path`. Writes replace files atomically, and a lock file serializes changes, so other processes can share the directory. Chamber names may not contain `\` or `:` or end in `.` or a space, which some file systems would read as other names. A chamber's history is kept under one file name that holds its whole path, so chamber paths are limited to about 200 bytes. |
| `boltdb` | `path` | An embedded key/value database, `realm.db` in the directory `path`. Only one process can open the database: another fails after 1 second. Each change, such as a chamber and its history entry, is saved in one transaction, so a crash never leaves half of it. |
| `bigcache` | `shards`, `life_window`, `clean_window` | In memory, for development and tests: data is lost when the server stops, and memory grows with every write. Entries are kept until then, unless you set `life_window` (a duration such as `"24h"`), which deletes each entry that long after it was written. |
| `gcs` | `bucket`, `prefix`, `endpoint` | Google Cloud Storage. Uses the standard Google credential chain. For an emulator such as fake-gcs-server, set `STORAGE_EMULATOR_HOST` instead of `endpoint`, and make that host the emulator's public host (`-public-host`). Earlier versions ignored `prefix`: if your config sets it, move the objects under the prefix or remove the option when you upgrade. |
| `s3` | `bucket`, `region`, `prefix`, `endpoint`, `force_path_style` | Amazon S3 or an S3-compatible service. Uses the standard AWS credential chain. On Amazon S3, a general purpose bucket: subtree reads list keys in order, which directory buckets do not. |
| `postgres` | `url`, `max_conns` | PostgreSQL. Supports several server replicas. Refer to [Run several replicas](production.md#run-several-replicas). |
| `etcd` | `endpoints`, `prefix`, `username`, `password`, `ca_file`, `cert_file`, `key_file` | An etcd v3 cluster. Supports several server replicas. Refer to [Run several replicas on etcd](production.md#run-several-replicas-on-etcd). |
| `cacheable` | `cache`, `source`, plus the options of both | A `cache` in front of a `source`. Reads fill the cache; writes go to the source and drop the entry from the cache. A `bigcache` cache keeps entries for `life_window` (default 5 minutes). The source cannot be `postgres` or `etcd`. |

For production, we recommend `postgres`, or `etcd` if you already run a
cluster (on Kubernetes, say). For a single replica, `cacheable` with
`bigcache` in front of `s3` also works.

> [!IMPORTANT]
> With any backend other than `postgres` and `etcd`, run only one server
> replica. Other backends check concurrent changes and send real-time updates
> only within one server.

## With Docker

The image reads its config from `/etc/realm/realm.json`, a default location.
Mount your config file at that path, or set `REALM_CONFIG` to another path:

```bash
docker run -p 8080:8080 \
  -v "$PWD/configs/realm.json:/etc/realm/realm.json:ro" \
  ghcr.io/steviebps/realm
```

- The image is multi-arch (`linux/amd64`, `linux/arm64`). The `latest` tag and
  the semver tags are releases. The `edge` tag follows `master`.
- The image runs as a non-root user.
- To require authentication without setting up sign-in, set a server secret
  and an admin key's hash (refer to
  [Make the first API key](authentication.md#make-the-first-api-key)), and pass their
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

## Global CLI flags

| Flag | Meaning |
|---|---|
| `-c`, `--config` | The realm config file. Default: `$REALM_CONFIG`, then the [default locations](#where-realm-finds-its-config). |
| `-a`, `--address` | The address of the realm server (`realm client`). Default: `$REALM_ADDRESS`, then `client.address` in the config file. |
| `--token` | The API key (`realm client`). |
| `-d`, `--debug` | Run in debug mode. |
| `--traces` | Export traces and metrics: `off` (default), `otlp`, or `stdout`. Default: `$REALM_TRACES`, then `off`. |

`realm server` also accepts `--dev` (in-memory storage, no config file) and
`--port`.

## Environment variables

| Variable | Meaning |
|---|---|
| `REALM_CONFIG` | The config file, when `--config` is not given. |
| `REALM_ADDRESS` | The server address for `realm client`, when `--address` is not given. |
| `REALM_TOKEN` | The API key for `realm client`, when `--token` is not given. |
| `REALM_LOG_FORMAT` | `json` or `console` log output. |
| `REALM_TRACES` | `off`, `otlp`, or `stdout` telemetry export, when `--traces` is not given. |
