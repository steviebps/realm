# Subtree reads and watches

Status: built in the server, the Go SDK, and the TypeScript SDK (issue
#144, and #234 for [resuming a stream](#resuming-a-stream)). This document is
the contract the three are built against.

A service that serves many tenants needs the chamber of every location it
may be asked about. Rather than one SDK client and one stream per chamber, it
reads and watches every chamber below a path at once, and picks the chamber
for each request from the evaluation context.

## Reading a subtree

```text
GET /v1/chambers/<root>?subtree=true
```

The response holds the inherited view (the same `rules` a plain `GET` of
that path returns) of the root and of every chamber below it:

```json
{"data": {"chambers": [
  {"path": "/prod/tenants/", "rules": {}, "revision": 41},
  {"path": "/prod/tenants/t-42/", "rules": {"…": {}}, "revision": 57},
  {"path": "/prod/tenants/t-42/loc-7/", "error": "could not parse parent chamber /prod/tenants/t-42/: …"}
]}}
```

- **Paths** are canonical: they start and end with `/`.
- **Order:** parents come before children. Siblings are sorted by path.
- **The root comes first, always.** When no chamber exists at the root, its
  entry is the view built from the root's ancestors alone. With no chamber
  above it either, its `rules` is `{}`. A subtree read therefore never
  answers `404` for a missing root.
- **Below the root**, there is one entry for each path that holds a chamber.
  A path that only leads to chambers below it has no entry.
- **`revision`** is the view's revision, as `X-Realm-Revision` reports for a
  plain read: the highest storage revision among the chamber and the parents
  its view merges. It is omitted when the storage does not track revisions.
  The response carries no revision header.
- **`X-Realm-Position`**, a response header, is the position of the views,
  which a stream can [continue from](#positions). It is absent when the server
  does not resume streams, or does not know yet how far it has heard of the
  database's changes.
- **A view that cannot be built** (this chamber or one above it cannot be
  parsed) has an entry with `path` and `error` instead of `rules`, and the
  response carries on. Clients keep any view they already hold for that path,
  and so they do for a view whose rules hold a flag they cannot read (see
  `refused` in `sdk/conformance/evaluation.json`). Both SDKs report such
  views: the Go SDK logs them (rate-limited), and the TypeScript SDK reports
  them to `onError` (once until every view is built again, and each such
  stream event).
- **Written as read.** The server writes entries as it reads them, without
  holding the whole subtree in memory. A failure partway through ends the
  body early, and the client sees JSON that does not parse, which it treats
  as a failed load and retries.
- **Limits.** `HandlerConfig.MaxSubtreeChambers` (`maxSubtreeChambers` in
  the server config; default 10,000) caps the number of paths below the
  root, counting paths that only lead to chambers: which paths hold one is
  known only after reading them, and a larger subtree is refused with `413`
  before anything is written. A watched subtree that grows past the cap ends
  its stream, and the reconnect is refused with `413`.
- **Timeouts.** A subtree read is bounded by the server's request timeout,
  like any other request.
- **Combinations.** `subtree=true` cannot be combined with `inherit=false` or
  `inherit=layers` (`400`).
- **Auth.** The caller needs read access to the root (`CanRead(root)`). A
  key's scope covers every path below its own. At `/`, realm's reserved
  `/_realm/` paths are left out, as they are from listings.

## Watching a subtree

```text
GET /v1/chambers/<root>?subtree=true&watch=true
```

The response is a server-sent event stream:

```text
event: chamber
id: 57
data: {"path":"/prod/tenants/t-42/","rules":{…}}

event: deleted
data: {"path":"/prod/tenants/t-42/loc-9/"}

event: synced
data: {"chambers":512}
```

- **On connect**, the server sends one `chamber` event for each entry a
  subtree read would return (the root first, then parents before children),
  then `synced`. `chambers` counts the views the snapshot held, including
  any it could not build. A stream that [resumes](#resuming-a-stream) sends
  only what changed, and its `chambers` also counts the chambers it did not
  send.
- **After `synced`**, the server sends a `chamber` event for each view that
  changed, and a `deleted` event for each chamber that was deleted. A write
  that leaves a view unchanged sends nothing for it, except that a stream that
  resumed may send it once. The root is never `deleted`: when its chamber is
  deleted, its view becomes the one built from its ancestors.
- **`id`** is the view's revision, absent when the storage does not track
  revisions. `deleted`, `synced`, `position`, and error events carry none.
- **A view that cannot be built** is sent as a `chamber` event with `path`
  and `error` instead of `rules`, and no `id`: in every snapshot, and
  afterwards when a view newly fails or its error changes. It counts in
  `synced`'s `chambers`. Clients keep the last view they received for that
  path, as single-chamber streams do.
- **Resync.** When the server cannot tell which views changed (too many
  changes at once, say), it sends the whole snapshot again, then `deleted`
  for each path the client holds, whether this stream or an earlier one sent
  it, that the snapshot no longer holds, then `synced`. Clients cannot tell
  where a resync starts, so the server names what disappeared.
- **Reconnects.** A stream may end at any time (streams have a maximum
  lifetime). The client reconnects, and unless the new stream's `synced` says
  that it [resumed](#resuming-a-stream), drops every path that stream did not
  send. That is how it learns of deletions made while it was disconnected. A
  client drops them only when the stream is known to have sent every path: it
  read every event's path, and received at least as many paths as `synced`'s
  `chambers`; otherwise it keeps the views it cannot account for. Both SDKs
  run the cases in `sdk/conformance/stream.json`.
- Heartbeats (`: ping`), the stream cap (`503` with `Retry-After`), and
  stream lifetimes work as for single-chamber watches.
- Clients ignore events with other names, which newer servers may send.

### Cost of a write high in the tree

A write to `/prod/` can change the view of every chamber below it. The
server keeps that cheap:

1. Each stored chamber is read at most once per change, and every affected
   view is merged from those reads in memory. All streams on a replica share
   the reads.
2. Each stream remembers what it last sent for each path, and sends only
   views that changed.
3. The events from one change are written together and flushed once.
4. They are gzipped (see Compression), and merged chambers repeat each
   other: a `/prod/` write that changes 500 views costs a stream about 19 KB
   rather than 1.2 MB.

A subtree read, and a stream's snapshot, list and read the subtree in as
few round trips as the storage allows:

| Storage | Reads a subtree with |
|---|---|
| Postgres, etcd, boltdb | one range read |
| S3, GCS | one listing, then the chambers' reads, 10 at a time |
| bigcache | one pass over the cache |
| file | a listing per level and a read per chamber, by design: a walk of the directories would read as many, and listing follows symlinks where a walk does not |
| cacheable | its source's listing of the keys, then each chamber from the cache, and those it misses from the source, 10 at a time; over file, a listing per level |

## Resuming a stream

Streams end after 20 to 25 minutes, and sooner when a server restarts or a
connection drops. By the time the client reconnects, usually nothing has
changed. Sending it every view again (a **full snapshot**) would be a waste:
with 10,000 chambers, that takes the server about a second.

Instead, the server gives each client a **position**: how far through the
database's changes the client's views are complete. A client that reconnects
sends back its last position as `since`, and is sent only what changed after
it:

```text
GET /v1/chambers/prod/tenants/?subtree=true&watch=true&since=1.48213.1798416000.5c1d9e02

event: chamber
id: 48220
data: {"path":"/prod/tenants/t-42/","rules":{…}}

event: deleted
data: {"path":"/prod/tenants/t-17/"}

event: synced
data: {"chambers":512,"resumed":true,"position":"1.48231.1798416000.5c1d9e02"}
```

When nothing changed, `synced` comes alone.

Only Postgres and etcd (from version 3.5.18) keep the history this needs. With
other storage, every stream starts with a full snapshot. Streams of one chamber
and of evaluations hold one view each, and always send it.

As it starts, the server asks each address in etcd's `endpoints` for its
version. When one is older, or does not answer within 2 seconds, the server logs
a warning and sends full snapshots until it starts again. (Once the whole
cluster runs 3.6 or later, one answer is enough.) An address that several
members share, such as a load balancer's, answers for only one of them. So while
any member is older than 3.5.18, `endpoints` must name each member by its own
address.

### Positions

The server gives a client its position in three places:

- **`synced`** carries the position its snapshot is complete up to.
- **`position`** is an event, with the data `{"position":"…"}`. It follows
  the events of each change, in the same flush. It also comes with the
  heartbeat, every 30 seconds, when changes elsewhere have moved the position
  on, so that it never grows older than the history the database keeps.
- **`X-Realm-Position`** is a header of subtree reads. Both SDKs read the
  subtree when they start and then open a stream, so their first stream
  resumes too.

Clients send back the last position they were given. They never look inside
one, and never compare two: after a restore, a newer one can be lower. Only
subtree streams read `since`; other requests ignore it.

Inside are a format number, the storage revision, the time the client was
last sent everything, and a hash of the realm version, the `inheritable`
setting, and the root. A position is not signed. The server checks access to
the root as for any request, so a made-up one misleads only the client that
sends it. It does show how many changes the whole database has had, much as
view revisions do now.

**How a position differs from a revision.** A view's revision, which its
event carries as `id`, says when one chamber's flags last changed. A position
says how far through all of the database's changes the client is up to date.
Both count the same writes. Say write 48,220 last changed tenant A, and other
tenants have since taken the database to 48,900. Tenant A's revision is still
48,220, and the position of an up-to-date client is 48,900.

- The revision answers "which version of these flags did this request use?".
  SDKs report it, for logs.
- The position answers "where should this stream continue?".

The highest revision a client holds cannot stand in for a position. Views are
sent in path order, and deletions carry no revision, so a client can hold
48,231 and still miss 48,230. It also falls behind: where flags seldom change,
the revisions held are soon older than the history the database keeps. And
`id` cannot be the position, because SDKs report it as the revision.

**What a write elsewhere does.** A write outside the subtree and the chambers
above it wakes no stream of the subtree. The next heartbeat brings one
`position` event, however many such writes there were, and the application
sees no change. A client that reconnects after them gets `synced` alone.
Saving a chamber of the subtree again with nothing changed does count as a
change: it may send that view once, after a resume.

### What a resumed stream sends

- `chamber` for each chamber written since the position, and for each chamber
  below one written or deleted, because those inherit from it.
- `deleted` for each chamber deleted since. The client may never have held it.
- Then `synced`, with `"resumed": true`. Its `chambers` counts every chamber
  the client should now know of: the root and each chamber below it, including
  those whose view cannot be built.

From then on the stream is like any other, with one exception: it may send a
view once although it did not change. The server has not read the views it
left out, so the first time a write may have changed one, it sends it.

### When everything is sent

A client whose position the server cannot use gets a full snapshot, never an
error. That happens when:

- **The history is gone.** Postgres keeps the records of its last 10,000
  revisions, and etcd keeps its history until it is compacted.
- **The database could not say in time what changed.** Its query failed, or
  etcd took more than 2 seconds to replay its history.
- **The position is ahead of the database**, which went back to an earlier
  revision: it was restored, or failed over to a server that missed commits.
- **A chamber at or above the root changed**, so every view may have.
- **More than 1,024 chambers changed.**
- **The replica finds, while the stream opens, that it may have missed
  changes itself** (see [How the server does it](#how-the-server-does-it)).
- **Another realm version gave the position**, and may build views
  differently. An upgrade therefore costs each client a full snapshot. The
  same goes for another `inheritable` setting, or another root. For a build that
  is not a release, a hash of its executable stands in for the version.
- **The client was last sent everything more than 6 hours ago.** A full
  snapshot repairs a copy that has gone wrong, for whatever reason, and this
  limit bounds how long such a copy can last. A client that resumes just before
  the limit keeps its copy until that stream ends, up to 25 minutes later.
  `resumeStreamsFor` in the server config sets the limit (default `"6h"`), and
  `"0"` turns resuming off.

### Reconnecting to another replica

A client can resume on any replica, without sticky sessions. Its position
refers to the shared database, not to the replica that gave it, and replicas
keep nothing about a client that has left.

| The replica… | The client gets |
|---|---|
| has caught up with the database, as it nearly always has | what changed |
| is a moment behind | what changed, once the replica has caught up: it waits up to 3 seconds, as Kubernetes' API server does |
| stays behind, because its change feed is stuck | `503` with `Retry-After` |
| has just started | what changed: the history is in the database, not in the replica's memory |
| runs another realm version, as during an upgrade | everything |
| runs a version that cannot resume | everything: it ignores `since` |

**How a replica knows that it is behind.** It asks the database what changed
after the position. Then it waits until its own change feed has delivered
everything the database held at that moment, which takes a healthy feed
milliseconds. It does so even when it goes on to send everything. Without
this, a replica could answer from reads older than the views the client
holds, and flags would go back to old values for a moment. That can still
happen to a client that sends no position.

**After a `503`**, the SDK keeps its values and tries again. The `503` closes
its connection: SDKs reuse theirs, so the next try could otherwise reach the
same replica. If the stream stays down, the SDK polls: a poll reads the
database itself, so it is current whichever replica answers. A replica whose
feed is stuck for 30 seconds also fails `/readyz`, so that load balancers stop
using it.

### What clients do

The cases in `sdk/conformance/stream.json` hold both SDKs to these rules:

- **A position belongs to the views it came with.** Each `synced`,
  `position`, and read replaces it. When one that brings every view has none
  (an older server's, say), the client drops the position it held.
- **Nothing applies before `synced`.** When it says `resumed`, the views and
  deletions received apply together, and every other view stays. Otherwise
  the views received replace those held. A stream that ends before `synced`
  changes nothing, the position included.
- **A client that missed something does not resume.** When it cannot read an
  event's path, or a full snapshot sends fewer paths than `synced` counts, it
  drops its position and takes no other until it has received everything
  again.
- **When in doubt, it keeps its views.** When it asked to resume and cannot
  read `synced`, or when a resumed `synced` counts more or fewer chambers than
  it knows of, it keeps the views it was not sent, drops its position, and
  reconnects for a full snapshot. The counts can differ when a poll replaced
  the views while the stream was opening. Otherwise they differ only by a
  mistake, which is then repaired within seconds rather than hours.

In Go, `client.HttpClient.WatchSubtreeSince` opens a stream that continues
from a position, and `api.PositionHeader` names the header.

Older SDKs never send `since`, and skip the event and the fields they do not
know. Newer SDKs get no position from an older server, and so always a full
snapshot.

### After a restore

Restoring a backup takes the database back to an earlier revision. A position
newer than the backup is then ahead of the database, so its client is sent
everything. But once new writes have taken the database past that position,
the server cannot tell, and the client may keep views from before the restore
until its next full snapshot. The 6-hour limit bounds this. It also bounds how
long an edit made directly in the database, which realm never hears of, can go
unnoticed.

To leave no gap, make every position unusable as part of the restore, before
the servers start:

- **Postgres:** run
  `UPDATE realm_revision SET rev = rev + 1000000000; DELETE FROM realm_changes;`
- **etcd:** add `--bump-revision 1000000000 --mark-compacted` to
  `etcdutl snapshot restore` (etcd 3.5.10 or later).

Every client then gets a full snapshot. The number is added to the backup's
revision, so at each later restore use at least twice the number used the last
time (2000000000, then 4000000000). With the same number again, a position given
out since the last restore could become usable again.

Moving realm to another database is like a restore, because a position says
nothing about the new database's changes. Where the revision cannot be raised,
turn resuming off (`resumeStreamsFor` at `"0"`) for as long as a position lasts,
6 hours by default.

### How the server does it

- **Storage** has an optional interface beside `Watchable`, `Resumable`, which
  Postgres and etcd implement and shared contract tests hold them to. It does
  two things:
  - It feeds changes one whole revision at a time, so that a replica knows up
    to which revision it has heard everything. It also says when it may have
    missed some, after a restore or a long disconnection.
  - It returns the chambers changed after a revision, or says that it cannot.
    Postgres reads its change records. etcd lists the keys written since, and
    replays the deletions from its history. Comparing two listings instead
    would miss a chamber created and then deleted in between, and leave the
    views below it wrong.
- **Missed changes.** When the feed may have missed some, no change names the
  chambers created in between. So each open stream lists its subtree again,
  and sends what differs.
- **To resume a stream**, the server subscribes to changes, lists the keys
  below the root (refusing a subtree over the cap with `413`), and only then
  asks what changed after the position, so that the answer covers everything
  the listing saw. It waits for its feed, and reads only the views it has to
  send. When those are many, one scan of the subtree reads them, as for a full
  snapshot. Streams that resume between two changes share one listing, because
  the clients of a replica that went away all come back at once.
- **A counter**, `realm.server.streams.resumes`, counts the streams opened
  with `since` by `outcome`: `resumed`, `behind` (a `503`), or the reason
  everything was sent. Without it, a server that never manages to resume
  would go unnoticed.

### What it costs

| 10,000 chambers of 20 flags | Full snapshot | Resumed, nothing changed |
|---|---|---|
| Time, when only this stream reads the views | 1 s | 13 ms on Postgres; 0.1 s on etcd, nearly all of it waiting for the replay |
| Time, when other streams read them too | 0.1 to 0.2 s | 2 ms on Postgres; 0.1 s on etcd |
| Sent, gzipped | 240 KB | under 1 KB |

With 100 chambers changed, a resumed stream took 50 ms on Postgres and 0.2 s on
etcd. When 500 clients came back at once, as after a replica goes away, all had
resumed after 0.3 s on Postgres and 0.9 s on etcd. Sending each of them a full
snapshot took 25 s. All were measured on a 4-core cloud machine that also ran
the database and the clients, with no password on etcd.

- With the 6-hour limit, about 1 reconnect in 16 still sends everything.
- Each change sends each stream one more event, of about 70 bytes. A quiet
  stream sends at most one every 30 seconds.

### Alternatives considered

- **The event's `id`, sent back in `Last-Event-ID`.** That is the standard for
  server-sent events. But existing SDKs read `id` as the view's revision, and
  many clients send the header by themselves. One that does not know of
  resuming would drop every view the stream left out. LaunchDarkly's newer
  protocol has a
  [parameter of its own](https://github.com/launchdarkly/python-server-sdk/blob/main/ldclient/impl/datasourcev2/streaming.py)
  too.
- **A log of changes in each replica's memory.** It would work on any storage.
  But it is empty after a deploy, just when every client reconnects.
- **A hash of all the views, compared on reconnect.** It would work on any
  storage too. But the server would still read and build every view, which is
  most of the cost, and one change would send everything.
- **SDKs that refuse older data**, rather than a replica that answers `503`.
  After a restore the data is older, and SDKs would refuse it until their
  application restarts.
- **Recognizing every restored database**, by its identity or by a random ID
  kept with each revision. The first misses some restores, and the second
  stores more with each write. Either can be added later without changing
  clients, because they never look inside a position.

## Compression

Subtree reads and watches are gzipped when the request's `Accept-Encoding`
allows gzip (q-values are honoured, so `gzip;q=0` turns it off):

- Compressed responses carry `Content-Encoding: gzip`. Every subtree
  response carries `Vary: Accept-Encoding`.
- Errors sent before the body (`400`, `403`, `413`, `503`) are never
  compressed.
- Each flush is a deflate sync flush: a read's batch of entries, a stream's
  events from one change, a heartbeat. Events therefore arrive as promptly
  as uncompressed ones. A stream that ends closes its gzip body cleanly.
- The server config's `disableSubtreeCompression` turns compression off, for
  CPU: each stream compresses its own copy of every event.
- Single-chamber reads and watches, `inherit=layers`, and evaluation streams
  are not compressed.

Clients should ask for gzip and decompress as they read: the Go SDK (through
Go's transport, so it must not set `Accept-Encoding` itself) and the
TypeScript SDK (through `fetch`) do. Size limits apply to the decompressed
bytes.

## Picking a chamber from a path template

The SDKs read a subtree when given a path template instead of a path:

```text
/prod/tenants/{tenantId}/{locationId}/
```

### Templates

- A template starts with `/`. A missing trailing `/` is added.
- Each segment between slashes is either literal text without braces, or a
  placeholder that is the whole segment: `{name}`, where `name` is one or
  more of `A-Z a-z 0-9 _ - .`.
- Empty segments (`//`), literal `.` or `..` segments, partial placeholders
  (`x{a}`), and empty names (`{}`) are invalid. The SDK refuses an invalid template when it is
  constructed.
- A template without placeholders is valid, and always resolves to its root.
- The **root** of a template is its literal prefix up to the first
  placeholder, for example `/prod/tenants/`. The SDK reads and watches the
  subtree at the root.

### Resolution

For an evaluation context:

1. Start with the root as the only candidate.
2. Take the remaining segments in order:
   - A literal segment is appended to the path so far.
   - A placeholder is filled with the attribute of that name, looked up as
     targeting clauses look it up. `key` is the context's key, and the
     context's attributes take precedence over process-wide ones (including
     `version`). Resolution stops at a placeholder whose value is missing or
     empty, contains `/`, equals `.`, or contains `..`.

   Each path built this way, after each segment, is another candidate.
3. The chamber is the view of the **deepest candidate the snapshot holds a
   view for**. A candidate need not have a chamber for a deeper one to be
   used.
4. If the snapshot holds no view for any candidate (before the first load,
   say), there is no chamber. Getters return the caller's default with the
   SDK's usual "no chamber" error.

So a new location with no chamber yet gets its tenant's view, and a tenant
with no chamber gets the root's view. Because a mistyped attribute falls back
silently too, the SDKs report which path a context resolved to
(`Realm.ChamberPath(ctx)` in Go, `chamberPath(context)` in TypeScript).

`sdk/conformance/subtree.json` holds resolution cases that both SDKs run.

### Go SDK

- **`WithPathTemplate(template)`** cannot be combined with `WithPath`.
  Streaming (the default) watches the subtree, and polling
  (`WithStreaming(false)`) reads it.
- **`NewContextWithEvaluation`** resolves the template once and pins the
  chosen view to the context, so flag getters stay allocation-free.
- **`NewContext`** (no evaluation context) pins the root's view.
- **A getter called with a context that pins nothing** resolves from the
  context's evaluation context (or the process-wide attributes alone) on
  every call.
- **`ChamberPath(ctx)`** is the path of the view the context pins or
  resolves to; in single-chamber mode, the configured path.
- **`Revision(ctx)`** is the pinned view's revision.

### TypeScript SDK

- **`ServerClient`** takes a `pathTemplate` option instead of `path`. An
  invalid template, or one combined with `path`, throws a `TypeError` from
  the constructor.
- Getters resolve the template from the context passed to them.
- `revision(context)` and `chamberPath(context)` report the revision and the
  path of the view that context resolves to.

## Not covered yet

- Subtrees in the evaluation endpoint, or for `evaluate` keys.
