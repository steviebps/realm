# Configure the server

Where the server finds its config, every setting, the storage backends, and the
container image.

## Dev mode

Dev mode uses in-memory storage on port 8080. It needs no config file. When the
server stops, the data is lost.

```bash
realm server --dev
```

## Config file

1. Write a config file. Start from [configs/realm.json](../../configs/realm.json),
   which requires credentials:

   ```json
   {
     "client": { "address": "http://localhost:8080" },
     "server": {
       "storage": "cacheable",
       "port": "8080",
       "inheritable": true,
       "options": { "cache": "bigcache", "source": "file", "path": "./.realm" },
       "auth": {
         "secret": "${REALM_SECRET}",
         "adminKeyHashes": ["${REALM_ADMIN_KEY_HASH}"]
       }
     }
   }
   ```

2. Set the two variables it refers to, as
   [Turn it on](authentication.md#turn-it-on) shows. The server does not start
   without them.

3. Start the server:

   ```bash
   realm server --config ./configs/realm.json
   ```

   Or skip `--config` by putting the file where realm finds it; see
   [Where realm finds its config](#where-realm-finds-its-config).

The server refuses to start with a setting or a storage option it does not
know, so a misspelled one is never ignored.

> [!WARNING]
> [configs/realm.dev.json](../../configs/realm.dev.json) is the same without
> `auth`, for development on your own machine. Anyone who can reach that server
> can change its flags, and so can any website open in a browser that can.

## Where realm finds its config

`realm server`, `realm client`, and `realm health` use the first of:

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

## Server settings

These go under `server` in the config file.

| Key | Meaning |
|---|---|
| `storage` | The storage backend. Refer to [Storage backends](#storage-backends). |
| `options` | The settings of the storage backend. |
| `port` | The port, for HTTP/1.1 and HTTP/2. Default: `8080`. Refer to [Behind a proxy](production.md#behind-a-proxy). |
| `inheritable` | If `true`, child chambers inherit the flags of their parents, up to the root chamber `/`. Default: `false` (`true` with `--dev`). |
| `certFile`, `keyFile` | A TLS certificate and key. If you set both, the server uses HTTPS (TLS 1.2 or later). It checks the files every minute and loads a renewed certificate without a restart, and sends `Strict-Transport-Security`. |
| `logLevel` | The minimum level logged: `debug`, `info` (default), `warn`, or `error`. `--debug` overrides it. |
| `shutdownDelay` | How long to keep serving after `SIGTERM` while `/readyz` reports 503, such as `"5s"`. Gives load balancers time to stop routing to the server. Default: none. |
| `maxStreams` | The most watch streams the server holds open at once. Evaluation streams may take at most three quarters of them, so server SDKs always find room. Allow 9,000 to 25,000 per GiB of memory, depending on how clients reach the server ([Capacity](production.md#capacity)). Default: `10000`. |
| `maxSubtreeChambers` | The most chambers below the root of a subtree read or watch (`?subtree=true`), counting paths that only lead to chambers. It also applies to the writes that read every chamber below their path: a recursive delete, a change of constraints, and a lifted seal. The server refuses a larger subtree with 413. Default: `10000`. Refer to [Serve many tenants and locations](flags.md#serve-many-tenants-and-locations). |
| `disableSubtreeCompression` | Turns off gzip for subtree reads and watches (`?subtree=true`), which the server otherwise sends to clients that accept it. Each stream compresses its own copy of every event, so this trades bandwidth for CPU. Default: `false`. |
| `resumeStreamsFor` | On `postgres` and `etcd`, a client that reconnects to a subtree is sent only what changed, for this long after it was last sent everything. `"0"` always sends everything. Default: `"6h"`. Refer to [Resuming a stream](../design/subtree.md#resuming-a-stream). |
| `hostnameHeader` | If `true`, every response names the server's host in `X-Realm-Hostname`, to tell replicas apart. Anyone who can reach the server can read it. Default: `false`. |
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
| `postgres` | `url`, `max_conns` | PostgreSQL. Supports several server replicas. `max_conns` is the most connections each replica's pool opens. Default: the larger of 4 and the number of the host's CPUs. Refer to [Run several replicas](production.md#on-postgres), which says how to size it. |
| `etcd` | `endpoints`, `prefix`, `username`, `password`, `ca_file`, `cert_file`, `key_file` | An etcd v3 cluster. Supports several server replicas. Refer to [Run several replicas](production.md#on-etcd). |
| `cacheable` | `cache`, `source`, plus the options of both | A `cache` in front of a `source`. Reads fill the cache; writes go to the source and drop the entry from the cache. A `bigcache` cache keeps entries for `life_window` (default 5 minutes). The source cannot be `postgres` or `etcd`. |

For production, we recommend `postgres`, or `etcd` if you already run a
cluster (on Kubernetes, say). For a single replica, `cacheable` with
`bigcache` in front of `s3` also works.

> [!IMPORTANT]
> With any backend other than `postgres` and `etcd`, run only one server
> replica. Other backends check concurrent changes and send real-time updates
> only within one server.

## Docker

The image reads its config from `/etc/realm/realm.json`, a default location.
Mount your config file at that path, or set `REALM_CONFIG` to another path:

```bash
docker run -p 8080:8080 --stop-timeout 30 \
  -e REALM_SECRET -e REALM_ADMIN_KEY_HASH \
  -v "$PWD/configs/realm.json:/etc/realm/realm.json:ro" \
  ghcr.io/steviebps/realm
```

- The image is multi-arch (`linux/amd64`, `linux/arm64`). The `latest` tag and
  the semver tags are releases. The `edge` tag follows `master`.
- The image runs as a non-root user.
- `-e` passes in the variables the config refers to (refer to
  [Turn it on](authentication.md#turn-it-on)). You can also mount the secrets as
  files, and refer to them as `${file:/run/secrets/…}`.
- `--stop-timeout` is how many seconds `docker stop` waits before it kills the
  server. Docker's default, 10, is less than the server takes to
  [shut down](production.md#shutdown). Keep it above `shutdownDelay` + 25s.
- Docker reports the container as healthy while the server answers: the image's
  health check runs [`realm health`](production.md#health-checks). The check
  does not see the flags you give the server: name another config file with
  `-e REALM_CONFIG`, not `--config`, and set the port in that file, not with
  `--port`.
- To keep data from the `file` or `boltdb` backends, set `path` to a
  directory in `/var/lib/realm`. That directory is a volume.
- The `s3` and `gcs` backends work with Kubernetes workload identity. They need
  no more configuration.
- For liveness and readiness probes, refer to
  [Health checks](production.md#health-checks).

## Command-line flags and environment variables

A flag wins over its variable, and both win over the config file.

| Flag | Variable | Meaning |
|---|---|---|
| `-c`, `--config` | `REALM_CONFIG` | The realm config file. Default: the [default locations](#where-realm-finds-its-config). |
| `-a`, `--address` | `REALM_ADDRESS` | The address of the realm server (`realm client`). Default: `client.address` in the config file. `realm health` takes only the flag. |
| `--token` | `REALM_TOKEN` | The API key (`realm client`). Default: `client.token` in the config file. |
| `-d`, `--debug` | | Log at the `debug` level, whatever `logLevel` says. |
| `--traces` | `REALM_TRACES` | `off` (default), `otlp` to export [traces and metrics](production.md#metrics-and-traces), or `stdout` to print traces only. |
| | `REALM_LOG_FORMAT` | `json` or `console` [logs](production.md#logs). |

`realm server` also accepts `--dev` (in-memory storage, no config file) and
`--port`.
