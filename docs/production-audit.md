# Production readiness audit

Audited commit `1bba426a144bc136f7a89e891b6ac761720d8c9c` on 2026-12-19.
The audit changed no code. This file is its only write to the repository.

## Verdict: NO-GO, until two fixes land

> **Status.** Both fixes are written and verified in the working tree, as
> each finding's *Status* says. The verdict becomes GO when they merge.

Two defects let a caller who needs little or no access take service away
from everyone else. Both are small, local fixes with a clear failing test to
start from. With H1 and H2 fixed, the verdict is **GO**: nothing else found
blocks a launch.

| | Finding | Who can trigger it | Effect |
|---|---|---|---|
| **H1** | A Postgres subtree read holds a pool connection while it writes to the client | Any caller that may read a subtree root (anyone, with auth off), or a slow legitimate client | One replica answers 500 to every read and write, and 503 on `/readyz`, for about 60 seconds per round |
| **H2** | The shared access-log read runs on the context of the request that triggered it | Anyone who can reach the server, without credentials | Stored grants stop counting: users granted access on the Access page are refused |

Everything else is Medium or Low and can follow the launch. The baseline is
clean: every gate passes, locally and in CI, and no dependency has a known
vulnerability.

## How to read this report

- **CONFIRMED**: reproduced against a running server or a test, or proven by
  the code cited. **SUSPECTED**: the code reads that way, but it was not
  reproduced; verify at runtime before fixing.
- **VERIFIED SOUND**: checked, with what was checked, and nothing found.
- Severity is for this project as it stands: a pre-production, open-source
  server that an operator deploys behind their own edge.
- "Contract change" marks a fix that changes `sdk/schema/`,
  `sdk/conformance/`, or `docs/design/`, which needs the owner's approval
  before work starts.

## Baseline gate

All on the audited commit, on macOS, with Go 1.27.5.

| Gate | Command | Result |
|---|---|---|
| Vet | `go vet ./...`, `go vet -tags=ui ./...` | exit 0 |
| Format | `gofmt -l -s .` | 0 files |
| Modules | `go mod tidy -diff` | exit 0 |
| Build | `go build .`, `go build -tags=ui .` | exit 0 |
| Lint | `golangci-lint run` (v2.16.0 locally; CI pins v2.15) | 0 issues |
| Go tests, race | `go test -race -count=1 ./...` | 12 packages ok, 9 without tests, 0 failed |
| Go tests, counted | `go test -count=1 -json ./...` | 417 passed, 24 skipped, 0 failed (1,985 passed and 30 skipped, counting subtests) |
| TypeScript SDK | `npm run typecheck`, `npm test`, `npm run build` | typecheck exit 0; 16 files and 600 tests passed, 2 files and 18 tests skipped; build exit 0 |
| UI | `npm run lint`, `npm test`, `npm run build` | lint exit 0; 22 files and 357 tests passed, 0 failed; build exit 0 |
| End to end | `scripts/e2e.sh` against the built binary | PASS, 9 sections |
| Go vulnerabilities | `govulncheck ./...` (v1.10.0) | none found |
| npm vulnerabilities | `npm audit` in `sdk/typescript` and `http/realm-ui` | 0 each |
| CI on the same commit | GitHub Actions | all 18 jobs passed, with the Postgres, etcd, S3, GCS, e2e, and three-OS stress jobs among them; CodeQL and the Docker build also passed |

Every skipped test is gated on an environment variable, not disabled: 18 in
`pkg/storage` (Postgres, etcd, S3, GCS), 5 in `http` (`TestReplicas*`), 1 in
`pkg`, and the TypeScript SDK's 18 end-to-end tests. CI sets those variables
and runs them.

## Launch blockers

### H1. A Postgres subtree read pins the connection pool (High, CONFIRMED)

**Where.**
[http/subtree.go:115-146](../http/subtree.go) writes each chamber to the
client inside `for v, err := range s.chambers.ReadTree(ctx, paths)`.
[pkg/storage/subtree.go:307](../pkg/storage/subtree.go) pulls that scan
lazily (`iter.Pull2`).
[pkg/storage/postgres.go:430-456](../pkg/storage/postgres.go) yields each
row with `rows` still open, so the pool connection is held until the caller
stops iterating. The pool is `max(4, NumCPU)` connections unless `max_conns`
is set ([pkg/storage/postgres.go:192](../pkg/storage/postgres.go)).

**Why it fails in production.** `w.Write` does not watch the request
context. When a client stops reading, the handler blocks in `Write` until
the write deadline, 60 seconds after the request began
([http/lifecycle.go:25,68](../http/lifecycle.go)), and the connection stays
out of the pool for all of it. As many stalled subtree reads as the pool has
connections stop the replica: every other request waits for a connection
until its own 10-second deadline.

A client need not be hostile. A multi-tenant service reading a subtree from
a paused process or a congested link does the same.

**Reproduced.** Server on Postgres 18 with `max_conns=4`; 300 chambers of
about 20 KB (a 6 MB subtree response, normally served in 0.05 s). Four
clients requested `GET /v1/chambers/big?subtree=true` and never read. For
about 60 seconds every single-chamber read answered 500 after 10.0 s
(`context deadline exceeded`), writes answered 500, and `/readyz` answered
503. The server recovered when the write deadline closed the four
connections. Repeating the four requests each minute keeps it down.

**Fix.**
1. In `PostgresStorage`'s scan
   ([pkg/storage/postgres.go:430-456](../pkg/storage/postgres.go)), read
   every row into a slice, close `rows`, and only then yield, as
   `BoltStorage.scan` already does
   ([pkg/storage/boltdb.go:290](../pkg/storage/boltdb.go)). No pool
   connection is then held across the caller's code. The handler has already
   refused a subtree over `maxSubtreeChambers`
   ([http/subtree.go:74](../http/subtree.go)), which bounds the slice.
2. State the `Scanner` contract in its doc comment: a backend holds no
   pooled or locked resource while it yields. Add a case to the shared
   storage tests that stops pulling mid-scan and then requires a `Get` to
   succeed.
3. Give `max_conns` a stated default in the Postgres options doc and the
   README, sized for the replica rather than for the host's CPU count.

Start red: a test in `pkg/storage/postgres_test.go` with a pool of one that
pulls one entry from `Scan`, then calls `Get` with a short deadline.

**Status: fixed.** The scan now reads a page per query, bounded in entries
and in bytes, and gives its connection back before it yields
(`TestPostgresScanHoldsNoConnection`, `TestPostgresScanPages`). It pages,
as the etcd backend does, rather than reading every row first as step 1
proposed: `docs/design/subtree.md` promises that a subtree read does not
hold the whole subtree in memory. The `Scanner` contract says what a scan
may hold. Repeated live with eight stalled clients on a pool of four: every
read, write, and `/readyz` answered normally. Step 3, a stated default for
`max_conns`, is still open; it no longer bears on this defect.

### H2. A hung-up request fails the access-log read for everyone (High, CONFIRMED)

**Where.** `refreshLocked` reads the log with the caller's context
([auth/accesslog.go:447-458](../auth/accesslog.go)). A failed read is
remembered, and `recent` then skips reading for `keyRefreshInterval`, 5
seconds ([auth/accesslog.go:386-394](../auth/accesslog.go),
[auth/keys.go:24](../auth/keys.go)). `KeyStore.Verify` makes that read for
any well-formed key the server does not know
([auth/keys.go:167-192](../auth/keys.go)), before the caller is
authenticated. Stored grants count for nothing once the view is 30 seconds
old ([auth/accesslog.go:401-406](../auth/accesslog.go)).

**Why it fails in production.** A caller sends a well-formed, unknown key
and closes the connection. The read fails with `context canceled`, and for
the next 5 seconds no signed-in request reads the log. One such request
every 4 seconds keeps it that way. After 30 seconds, users whose access
comes from a stored grant are refused, on that replica, although storage is
healthy. The caller needs no credentials and one request every 4 seconds.

Grants in the config file, the admin key, and API keys the server already
knows keep working. A request with a known key reads the log again once the
view is stale, so the length of the outage depends on API-key traffic to
that replica.

**Reproduced.**
- A scratch test in package `auth`, run with `go test -overlay` so that
  nothing was written to the repository, on `synctest`'s clock: a signed-in
  request each second and a cancelled unknown-key `Verify` every 4 seconds.
  The control kept its stored grant after 31 seconds; under the pattern, 7
  reads failed and no stored grant counted.
- Over 120 seconds of that pattern, stored grants did not count in 91
  seconds with no API-key traffic, in 62 with a known key verified once a
  minute, and in 3 with one verified every 10 seconds or every second.
- Live, on Postgres with auth on: 5 of 5 hung-up requests with an unknown
  key were logged `500 "could not read API keys: could not read the access
  log: context canceled"`. The same key from a client that stayed got 401.
- Not reproduced end to end: a browser session being refused. The probe had
  no identity provider.

**Fix.** In `refreshLocked`, read on a context detached from the caller and
bounded by its own timeout:

```go
ctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), logReadTimeout)
defer cancel()
```

`WithoutCancel` keeps the trace and logger. Choose `logReadTimeout` below
`keyRefreshInterval`. Start red from the test above, written against the
package's own helpers: one stored grant, a storage wrapper that refuses a
read whose context is done, and the 4-second pattern inside `synctest.Test`.

**Status: fixed.** The shared read in `refreshIfOlder` runs on a context
detached from the caller, bounded by `logReadTimeout`
(`TestAccessLogReadOutlivesItsRequest`). The bound is 10 seconds, what a
request's own deadline allowed the read before, not the under-5-seconds
proposed above. Repeated live on Postgres: four of four hung-up requests
with an unknown key were answered 401, and no read of the log failed.

## Non-blocking findings

### Medium

**M1. A replica with a stale change feed keeps its streams open and silent
(SUSPECTED).**
[http/handler.go:160-172](../http/handler.go) drives the broker from the
storage feed, and the only reader of the feed's health is `/readyz`
([http/handler.go:584](../http/handler.go),
[pkg/storage/feed.go:183-188](../pkg/storage/feed.go)). A replica cut off
from Postgres or etcd fails readiness, so it gets no new requests, but the
streams it already serves stay open and get heartbeats. Their SDKs serve
old flag values, with no error, until the stream's lifetime ends after 20 to
25 minutes ([http/stream.go:393-396](../http/stream.go)).
*Fix:* when the feed turns unhealthy, end the replica's streams a few at a
time, as `StreamDrain` does at shutdown; clients reconnect to a replica that
is current. Test with a feed session that stops delivering.

**M2. Recursive delete and the constraint check below are unbounded
(CONFIRMED in code).**
[http/write.go:249](../http/write.go) and
[http/constraints.go:116-123](../http/constraints.go) list the whole
subtree with no cap (`ListTree(..., 0)`), and
[pkg/storage/txn.go:201-215](../pkg/storage/txn.go) reads the entries one
after another inside the 10-second request. On a large subtree the write
times out every time it is tried. On backends without transactions a
recursive delete that times out has removed part of the tree.
*Fix:* refuse a recursive delete or a constraint change over
`maxSubtreeChambers` with 413 and a message naming the limit; read the
entries with `Scan` where the backend has one.

**M3. Evaluation streams with large contexts use five times the documented
memory (CONFIRMED by measurement).**
A stream keeps its context, up to 64 KiB
([http/evaluate.go:22](../http/evaluate.go)). Measured at 500 streams: about
40 KiB a stream with 49-byte contexts, and about 200 KiB with 61 KB
contexts. `docs/capacity.md:10-21` sizes memory at 46 to 70 KiB a stream.
7,500 public streams with large contexts need about 1.4 GiB, against the
0.5 to 0.7 GiB the document gives for 10,000. A caller with a public
evaluate key chooses the context size.
*Fix:* cap the context of a `watch=true` evaluation well below 64 KiB (for
example 8 KiB), or state the per-stream cost by context size in
`docs/capacity.md` and size `maxStreams` from it.

**M4. The request timeout is fixed at 10 seconds (SUSPECTED).**
[cmd/server.go:126](../cmd/server.go) sets it from a constant, and the
config has no field for it. A subtree read on S3 or GCS fetches ten objects
at a time, so a tree near the 10,000-chamber cap cannot finish in 10
seconds, and the SDK's path-template mode then never starts.
*Fix:* add a `requestTimeout` server option, validated at startup with the
other durations, and derive the write deadline and shutdown wait from it as
now.

**M5. A deadline that expires in storage answers 500 (CONFIRMED, seen
live).** `errorStatus` has no case for `context.DeadlineExceeded`
([http/errors.go:92-99](../http/errors.go)), so an overloaded or slow
backend reads as a server bug, pages as one, and gives clients no hint to
back off.
*Fix:* add the case: 503 with `Retry-After`. Add the status to the
operations in `sdk/schema/openapi.json` (an addition to the contract).

**M6. The UI cannot save for a user whose name is outside Latin-1
(CONFIRMED).** [http/realm-ui/src/api.ts:108](../http/realm-ui/src/api.ts)
sends the name typed in the UI as the `X-Realm-Actor` header, unencoded.
`fetch` throws on a header value that is not a byte string (checked in
Node: `new Headers({'X-Realm-Actor': 'Łukasz'})` throws), so every save
fails with a network error.
*Fix:* percent-encode the value in `api.ts` and decode it where the server
reads the header. That changes what the header carries, so it is a contract
change. Without one: refuse such a name in the field with a message.

**M7. The Go SDK can keep using a dead HTTP/2 connection (SUSPECTED).**
[client/http.go:98-112](../client/http.go) uses `http.DefaultTransport`
with no HTTP/2 ping (`HTTP2Config.SendPingTimeout` is zero, which the
standard library documents as no health check). After a load balancer drops
an idle connection without a reset, requests on it hang until the client's
own timeout; the stream's idle timer
([pkg/refresh.go:484-490](../pkg/refresh.go)) covers streams only.
*Fix:* give the client its own `http.Transport` with
`HTTP2: &http.HTTP2Config{SendPingTimeout: 15 * time.Second, PingTimeout:
15 * time.Second}`. Verify first against a proxy that drops idle
connections.

**M8. A Postgres connection attempt has no timeout of realm's own
(SUSPECTED).** The dialer's timeout is `ConnectTimeout`
([pkg/storage/postgres.go:200](../pkg/storage/postgres.go)), which is zero
unless the URL sets `connect_timeout`. An attempt to an unreachable
database then lasts as long as the operating system allows, and holds a pool
slot meanwhile.
*Fix:* when the URL sets no `connect_timeout`, set 5 seconds.

**M9. The released artifacts are never run before they ship, and the
release jobs are not pinned (CONFIRMED in the workflows).**
- CI compiles the `-tags=ui` binary but discards it
  ([.github/workflows/ci.yml:304-311](../.github/workflows/ci.yml)); the
  end-to-end job runs a binary without the UI. Nothing starts the Docker
  image.
- The jobs that hold release credentials use actions by tag
  ([.github/workflows/release.yml:81-163](../.github/workflows/release.yml)),
  GoReleaser at `~> v2` (line 95), and `npm install -g npm@11` (line 162).
- `.goreleaser.yml:36-37` publishes checksums with no signature and no SBOM.
- `govulncheck` runs on pushes only (`ci.yml:229`); a vulnerability
  published between pushes goes unseen. `.github/dependabot.yml` has no
  `docker` ecosystem, and the `Dockerfile` (lines 20, 30, 48) takes base
  images by tag.

*Fix:* run `scripts/e2e.sh` against the `-tags=ui` binary and start the
built image with a `/readyz` check in CI; pin actions in `release.yml` and
`docker.yml` to commit SHAs and pin the GoReleaser and npm versions; sign
`checksums.txt` and attach an SBOM; add a weekly scheduled `govulncheck`
and a `docker` entry to Dependabot.

**M10. The sample config ships open, and unknown storage options are
ignored (CONFIRMED).** [configs/realm.json](../configs/realm.json) has no
`auth` and no TLS, and every release archive carries it
(`.goreleaser.yml:35`). With auth off, any site a user visits can write
flags: a cross-site `POST` with `Content-Type: text/plain` answered 201 in
the probe. The server does warn at startup
([cmd/server.go:120](../cmd/server.go)). Separately, the config refuses
unknown fields, but each backend reads `options` by name and ignores the
rest ([pkg/storage/postgres.go:184-192](../pkg/storage/postgres.go)), so
`max_cons` for `max_conns` is silently dropped.
*Fix:* ship a sample with `auth` filled with `${…}` references and name the
current one as a development config; have each backend refuse an option it
does not know, at startup.

### Low

| # | Finding | Where | Tag | Fix |
|---|---|---|---|---|
| L1 | A path with a NUL byte or invalid UTF-8 answers 500 on Postgres (`invalid byte sequence`); a newline in a path is accepted | `ValidatePath` in [pkg/storage/storage.go](../pkg/storage/storage.go); seen live | CONFIRMED | Refuse paths that are not valid UTF-8 or hold control characters in `chamberPath`, with 400, for every backend |
| L2 | Every response, unauthenticated ones too, names the host in `X-Realm-Hostname` | [http/handler.go:299-301](../http/handler.go) | CONFIRMED | Make the header an option, off by default |
| L3 | The shared view read runs in a goroutine with no `recover`; a panic there ends the process, where a handler panic is recovered | [http/views.go:141](../http/views.go) | CONFIRMED in code; no panic found in 189 malformed-chamber requests | Recover, and return the panic to the waiters as an error |
| L4 | `/v1/grants` is missing from `routes`, so its spans and metrics are named `other` | [http/handler.go:211](../http/handler.go) (registered at 188) | CONFIRMED | Add it |
| L5 | A write over the etcd client's 2 MiB send limit answers 500, not 413: the client's own error is not one `etcdLimitError` maps | [pkg/storage/etcd.go:457-465](../pkg/storage/etcd.go) | SUSPECTED | Map gRPC `ResourceExhausted` to `ErrTooLarge` |
| L6 | The periodic checkpoint is written in the same transaction as the entry; once the state outgrows etcd's request limit, every access change is refused | [auth/accesslog.go:750-755](../auth/accesslog.go) | SUSPECTED | Write the checkpoint in its own transaction, and let the entry succeed when the checkpoint cannot |
| L7 | `seqsAfter` builds a slice up to the head's sequence number before the head is checked; someone who can write storage can exhaust a server's memory | [auth/accesslog.go:361-366](../auth/accesslog.go) | CONFIRMED in code | Refuse a head too far past the view. Contract change (`docs/design/auth.md`) |
| L8 | A key created with no `path` is scoped to `/` | [auth/keys.go:92](../auth/keys.go) | CONFIRMED | Require `path`. Contract change (`openapi.json`) |
| L9 | A session keeps every GitHub organization of its user; for a member of many, the cookie can pass 4 KB and the browser drops it | [auth/authenticator.go:371](../auth/authenticator.go) | SUSPECTED | Keep only the organizations some grant names, as `keptGroups` does for groups |
| L10 | GCS writes and deletes are never retried | [pkg/storage/gcs.go:112-117](../pkg/storage/gcs.go) | SUSPECTED | Set a retry policy on writes that carry no precondition |
| L11 | A subtree stream's resync lists storage on the stream's context, with no deadline | [http/subtree.go:335](../http/subtree.go) | SUSPECTED | Bound it with `context.WithTimeout` |
| L12 | The TypeScript SDK resolves `..` in `path` on the client and drops a path prefix in `address` (`https://gw.example.com/realm/` loses `/realm/`) | [sdk/typescript/src/transport.ts:224](../sdk/typescript/src/transport.ts) | CONFIRMED in Node | Append to the base's pathname; refuse `.` and `..` segments |
| L13 | The TypeScript SDK reads responses and stream events of any size; the Go SDK stops at 16 MiB | [sdk/typescript/src/sse.ts:19](../sdk/typescript/src/sse.ts), [transport.ts:307](../sdk/typescript/src/transport.ts); [pkg/refresh.go:48](../pkg/refresh.go) | CONFIRMED in code | Apply the same limit |
| L14 | `RealmProvider` drops the promise of `identify`; a rejection is unhandled | [sdk/typescript/src/react.ts:131](../sdk/typescript/src/react.ts) | SUSPECTED | Catch it and report through the client's error event |
| L15 | Backoff resets on a stream's first delivery, so an intermediary that cuts every response gives a reconnect each 0.5 to 1 s | [pkg/refresh.go:319-322](../pkg/refresh.go) | SUSPECTED | Reset after the stream has lasted a minimum time. Contract change (`sdk/conformance/refresh.json`) |
| L16 | The README says a client must take a response within 30 seconds; the code allows 60 from the start of the request (the 10-second timeout plus `responseWriteGrace`) | [README.md:575](../README.md); [http/lifecycle.go:25,68](../http/lifecycle.go) | CONFIRMED | Correct the README |
| L17 | The image has no health check and no way to run one (distroless, no `health` subcommand); `docker stop` waits 10 s, less than the 15 s stream drain | [Dockerfile:48](../Dockerfile) | CONFIRMED | Add `realm health` (a GET of `/readyz`), a `HEALTHCHECK`, and a note on `--stop-timeout` |
| L18 | The design doc and a Go comment show a full, real-looking admin key hash | [docs/design/auth.md:27](design/auth.md), line 860; [auth/config.go:40](../auth/config.go) | CONFIRMED; it matches no key in the repository | Replace with `sha256:<hash>` |
| L19 | No `SECURITY.md`; `docker.yml` grants `packages: write` to the whole workflow; the binary's version carries no commit | [.github/workflows/docker.yml:21-23](../.github/workflows/docker.yml), [Dockerfile:45](../Dockerfile) | CONFIRMED | Add the file; grant the permission to the push job only; stamp the commit |

## Verified sound

**Security and auth.**
- Secrets: the config takes every secret as a reference and refuses one
  written into it; API keys are stored hashed and compared in constant
  time; session cookies are AES-256-GCM under keys derived with HKDF, and
  are `HttpOnly`, `SameSite=Lax`, and `Secure` when the server is reached
  over HTTPS ([auth/authenticator.go:278-280](../auth/authenticator.go)). No secret is in the repository
  (the `authtest` values are test-only and named as such). The debug log
  masks storage options.
- Route guards: every `/v1/keys`, `/v1/grants`, and `/v1/access` route is
  behind the admin check; chamber, history, catalog, and evaluation routes
  check the principal against the canonical path. Reserved paths answer 400,
  plain or percent-encoded, as does `..`.
- Injection: all SQL is parameterized, and no query builds `LIKE` patterns
  from input. The NOTIFY payload is a revision only. The UI renders no HTML
  from stored values and is served under a strict CSP. The API reference
  page has no scripts.
- CSRF: writes authenticated by cookie check `Sec-Fetch-Site` and the
  origin ([auth/authenticator.go:229](../auth/authenticator.go)). OIDC
  sign-in uses state, nonce, and PKCE, requires `email_verified`, and
  returns only to a same-origin path.
- CORS: `*` only on the evaluation endpoint, without credentials; a secret
  key sent with an `Origin` is refused.
- Headers: `no-store`, `nosniff`, `X-Frame-Options: DENY`,
  `frame-ancestors`, and a referrer policy on every response. TLS is 1.2 or
  newer.
- Errors: a 5xx never carries its cause to the caller. The one `recover` is
  in the request lifecycle and answers 500 without a stack.

**Data and state.**
- Input: chamber writes go through `ParseChamber`, which refuses unknown
  fields at every level. Bodies are capped at 4 MiB (64 KiB for evaluation
  contexts); a 5 MB body answered 413.
- Transactions: every read-modify-write goes through `storage.Update`. A
  chamber and its history entry are written in one update
  ([http/write.go:177,226](../http/write.go)). 40 concurrent PATCHes to one
  chamber produced 40 successes, 41 flags, and 41 history entries. Six
  writers with the same `If-Match` produced one 204 and five 412s.
- Migrations: the Postgres schema is created idempotently and safely under
  concurrent starts; there is no migration chain yet to be unsafe.
- Idempotency: a write retried with `If-Match` cannot apply twice. realm
  receives no webhooks.
- Malformed storage: 21 hand-broken chambers across 9 routes produced no
  panic; unparseable chambers answer 500 on reads and 409 on writes below
  them, as designed.

**Reliability and performance.**
- Timeouts: every request has a deadline; header, body, and write deadlines
  are set; etcd dials with a timeout; both SDKs back off with jitter and
  honor `Retry-After`.
- Bounds: streams are capped (10,000, with at most three quarters public)
  and live 20 to 25 minutes; subtree subscriptions resync past 1,024
  pending paths; `Update` retries at most 10 times.
- Queries: an inherited read is one read per ancestor, cached per change; a
  subtree is one range read on Postgres, etcd, and boltdb. No N+1 pattern
  was found.
- Evaluation allocates nothing per call, and benchmarks hold it there.
- Rate limiting per client is the edge's job by the owner's decision; the
  README says so.

**Deployment and operations.**
- `/healthz` and `/readyz` exist; readiness reads storage, checks the
  change feed, and fails while draining.
- SIGINT and SIGTERM are handled: readiness fails, the server waits
  `shutdownDelay`, drains streams over 15 seconds, and finishes requests in
  flight. With a stream open, the server exited cleanly 12.4 s after
  SIGTERM.
- Startup validation: the config is decoded strictly; durations, ports, TLS
  files, and auth settings are checked before the server listens; a missing
  secret reference stops startup.
- Logs are structured JSON with request IDs and trace correlation; traces
  and metrics are exported over OpenTelemetry. A Prometheus `/metrics`
  endpoint is deferred by the owner.
- The image is multi-stage, distroless, and runs as a non-root user.

## Test gaps

No test is skipped unconditionally. The paths below matter in production
and have no automated cover.

| Gap | Why it matters | Test to add |
|---|---|---|
| A stalled reader of a subtree response | H1 | The red test in H1, and an HTTP test with a client that stops reading |
| An access-log read on a cancelled request | H2 | The red test in H2 |
| No table of route by principal expecting 403 | One missed guard exposes keys or grants; viewer and editor on `/v1/access` and on `/v1/keys` writes are untested | A table test over `newRouter`'s routes, for each kind of principal |
| Expired session cookie; OIDC state or nonce mismatch | The sign-in failure paths | Cases against `authtest`'s issuer |
| Concurrent `If-Match` writers on one server; a 409 by contention | Verified by hand in this audit only | An HTTP test with a channel-gated storage wrapper |
| A failure between the chamber write and its history entry on a backend without transactions | Partial writes | A storage wrapper that fails the second op |
| `runServer`: startup validation, an unknown config field, a drain with streams open | e2e runs `--dev`, where the drain is zero | A Go test that starts the server with a config and signals it |
| `/readyz` when the storage read fails or takes over 2 s | The load balancer's view of the replica | A handler test with a failing store |
| 413 end to end, at 4 MiB and at 64 KiB | The caps are tested as units only | Two HTTP cases |
| e2e with OIDC, TLS, a backend other than bigcache, the UI binary, or the image | The released configuration | See M9 |

One test breaks the project's own norm:
[http/hardening_test.go:338](../http/hardening_test.go) sleeps 250 ms
outside a `synctest` bubble to wait.

## Decisions not raised again

The owner has settled these, and the audit did not count them as findings:
per-client rate limits belong to the edge; an evaluate key can read flags
defined at the root; an open stream is not re-authorized before its
lifetime ends; backends other than Postgres and etcd run one replica; a
constraint check can race a concurrent write below, as
`docs/design/constraints.md` records.

## Fixes that change the contract

Ask the owner before starting these: L7 (a limit on the access log's head),
L8 (`path` required when a key is created), L15 (backoff reset, in
`refresh.json`), and the encoding fix of M6 (`X-Realm-Actor`). M5 adds a
status to `openapi.json`, which is an addition.

## What the audit ran and left behind

- Throwaway servers from a binary built outside the repository, a scratch
  Postgres 18 cluster, and raw-socket clients, all in a temporary directory.
  All are stopped.
- One scratch Go test, run with `go test -overlay`, so it was never a file
  in the repository.
- Four read-only reviewers (deployment and CI, auth, storage, SDKs and UI),
  whose reports were checked against the code before anything was written
  here.
- One slip: a module-graph listing added lines to `go.sum`. It was restored
  with `git restore go.sum` before any gate ran again; the tree has been
  clean since.
- Ignored build outputs remain: `http/realm-ui/node_modules`,
  `http/realm-ui/dist`, `sdk/typescript/dist`, and `e2e-server.log`.
