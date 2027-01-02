# What every SDK does

Status: built, but for [flags that survive a
restart](#flags-that-survive-a-restart), and the capabilities whose entry in
`api.json` is `open`, each of which links its issue.

This is the contract, beyond evaluation, of every SDK that evaluates flags in
the application's process, such as the Go SDK (`Realm`) and the TypeScript
SDK's `ServerClient`. It also says how a difference between them is found when
it is made.

Other cases in `sdk/conformance/` hold the SDKs to evaluation, path templates,
stream events, the timing of refreshes, and span attributes. This covers the
rest: which calls an SDK has, what starting and stopping do, limits, and what
it says when something fails.

The `BrowserClient` asks the server to evaluate, so it is not held to this. It
shares the `ServerClient`'s transport, and so its size limits and timeouts.

## Two files hold the contract

| File | Holds | Finds |
|---|---|---|
| `sdk/conformance/client.json` | cases: steps an application takes, against a scripted server | an SDK that behaves differently |
| `sdk/conformance/api.json` | every capability, and what each SDK calls it | an SDK that lacks something, or has something the others do not know of |

### `client.json`

A case scripts a server's answers, then lists steps in order. Like
`refresh.json`, it runs on each language's virtual clock and in-memory
transport, so nothing waits.

```json
{
  "name": "a pin belongs to its client",
  "server": {"/a/": [{"chamber": "a"}], "/b/": [{"chamber": "b"}]},
  "steps": [
    {"new": "a", "path": "/a/"}, {"new": "b", "path": "/b/"},
    {"start": "a"}, {"start": "b"},
    {"pin": "a"}, {"pin": "b"},
    {"read": "a", "pinned": true, "serves": "a"},
    {"read": "b", "pinned": true, "serves": "b"}
  ]
}
```

**A case never names a language.** It says that a start `fails`, and each
SDK's runner knows that this is an error in Go and a rejected promise in
TypeScript. Where the languages differ in style, the runner does what an
application would: in Go it pins both clients to one `context.Context`, as one
request does.

### `api.json`

One entry for each capability:

```json
{
  "name": "changes",
  "does": "Tells the application when the values it reads may have changed.",
  "go": ["Realm.Subscribe"],
  "typescript": ["ServerClient.subscribe"]
}
```

An SDK with no call for a capability says why under `without`, in one of three
ways:

- `"always"`: it has the capability without a call, and how. Go has no `trace`
  option, because it sets spans through the context it is given.
- `"never"`: the reason it will not have the capability.
- `"open"`: the issue that will settle it.

`differs` records a difference between the SDKs that is to stay.

A test in each SDK compares the file with what the SDK exports, both ways: a
new method, option, or getter error that no entry names fails, and so does an
entry naming something that is gone. So adding a call to one SDK means writing
down, in the same change, what the others do about it.

It covers the client an application uses: `Realm`'s methods, the `With…`
options, `HttpClientConfig`, and the getters' errors in Go; `ServerClient`,
`PinnedClient`, and their options in TypeScript. The Go package also holds the
model it shares with the server (`ParseChamber`, `Chamber`), which is not an
SDK's.

## What every SDK does alike

### Loading and stopping

- **A client must be told its path.** One made with neither a path nor a
  template is refused. A missing setting would otherwise read the root chamber
  without a word. So is a path with a `..` segment: what resolves it, on the way
  to the server, would read another chamber than the one named.
- **A path is plain text, not part of a URL.** The client percent-encodes each
  segment once. So `/a/%2e%2e/b/` is allowed: its middle segment is the literal
  name `%2e%2e`, not `..`.
- **A start that `stop` cuts short fails.** Nothing was loaded, so it does not
  report success.
- **A client says whether it is ready:** whether a chamber, or a subtree, has
  ever arrived. It stays ready after `stop`.

### Changes

An application can ask to be told when what it reads changes. It is told:

- after the new values are served, never before
- at the first load, and after each change to a flag. Changes that come close
  together may be told once.
- not when the server sends again what the client holds, as it can at a
  reconnect, and not when only the revision changed

In Go, a slow listener never delays a refresh: each subscription has a goroutine
of its own. In TypeScript, one that awaits doesn't either, but one that computes
for long does, as it holds up the whole thread. A listener that throws (or
panics) ends only that call, and the SDK logs it.

### Pins

A pin belongs to the client that made it, so a process with two clients never
serves one's flags as the other's. A Go context can hold a pin for each. They
share the context's `EvaluationContext`, which says who the request is for.

### When there is no value

A getter returns the caller's default, and the application can find out which
of three reasons it was:

| Reason | Go | TypeScript |
|---|---|---|
| no chamber for the context | `ErrChamberEmpty` | `'notLoaded'` |
| no such flag | `*ErrRuleNotFound` | `'notFound'` |
| a flag of another type, or of a type the SDK does not know | `*ErrCouldNotConvertRule` | `'wrongType'` |

### Limits and timeouts

- **A chamber is at most 16 MiB**, decompressed, whether read, streamed, or one
  view of a subtree. A larger one is refused, and the client keeps what it has.
  One that a stream sends ends the stream, since skipping it would mean reading
  all of it. While a subtree holds such a view, its other changes arrive by
  polling.
- **A request has 15 seconds** to be answered in full.
- **A stream has 15 seconds** to send its headers. One that is open and
  receives nothing for 75 seconds is closed and reopened.
- **A timeout that is not positive means the default**, as it does for the
  polling interval.

### A view that cannot be read

One bad view never costs a subtree the others. An entry whose `rules` are
missing, null, or not an object is a view that could not be built, on a read as
on a stream: the client keeps the one it holds for that path. An entry with
both `rules` and an `error` could not be built either. An entry without a
`path` refuses the whole read.

### Reporting a failure

A failure is reported when it starts, and again every five minutes while it
lasts, so that a log's last hour shows an outage that began yesterday.

- A failure that the stream and the polling both meet is one, reported once.
- An SDK may hold back a failure that starts within five minutes of the last
  one it reported, so that a server that keeps failing and recovering does not
  fill the log. It may also report one that differs at once.

## Flags that survive a restart

Status: designed, not built.

An application that restarts while realm is unreachable has no flags, so each
read returns the caller's default. For a kill switch that is the wrong way
round. The guide has its default [keep the feature
running](../guide/flags.md#release-flags-and-kill-switches), so a restart turns
a feature back on that someone had pulled.

So an SDK can keep a copy of its flags where the application chooses, and an
application can ask how old the flags it reads are, which [the
goals](../GOALS.md#what-realm-promises) promise. One rule decides the rest:
**saved flags are read as the server's are until those arrive, and the client
still counts as not loaded.**

### How old the flags are

```go
// LastCurrent returns when realm last knew its flags to be up to date, or the
// zero time when it does not know.
func (rlm *Realm) LastCurrent() time.Time
```

```ts
/** When the client last knew its flags to be up to date, or undefined when it does not know. */
lastCurrent(): Date | undefined;
```

It works with or without a saved copy. It is a time and not a duration, so that
"not known" is not mistaken for "new".

- **What moves it on:** a read that succeeds, changed or not. On a stream, the
  chamber, or a subtree's `synced`, and each `: ping` heartbeat after it. An
  event for one view of a subtree does not, since others may be behind.
- **What stops it,** until the flags next arrive whole: a chamber the SDK cannot
  read, and in a subtree, an event whose path it cannot read, or a snapshot with
  fewer views than it counts. A view that could not be built, by the server or
  the SDK, does not: one broken tenant would make every other look old, and it
  is reported as a failure already.
- **A server that may be behind says so.** Its streams now send the same
  heartbeat whether or not it can vouch for what it sent, so old flags would
  look new for as long as the stream lasts. It will send `: behind` in place of
  `: ping` while it has lost its change feed
  ([#350](https://github.com/steviebps/realm/issues/350)), while a read that a
  stream needs is failing, and once the chamber is deleted. Either one keeps the
  stream open, in older SDKs too, and only `: ping` counts. An older server
  always sends `: ping`, so the age can then be too low: upgrade the servers
  first.
- **It is as right as the clocks.** A time later than now, from a copy that
  another host saved, is not known.

### The saved copy

It is off unless the application gives the SDK a place to keep it: a store that
loads and saves text by key. TypeScript's `ServerClient` takes the
`StorageAdapter` that `BrowserClient` has, under the same option.

```go
// StorageAdapter keeps saved flags for a Realm.
type StorageAdapter interface {
	// Load returns what was last saved under key, or nil when nothing was.
	Load(ctx context.Context, key string) ([]byte, error)
	// Save replaces what is saved under key.
	Save(ctx context.Context, key string, flags []byte) error
}

func WithStorage(s StorageAdapter) RealmOption

// FileStorage keeps each key in a file of its own in dir.
func FileStorage(dir string) StorageAdapter
```

```ts
import { fileStorage } from '@steviebps/realm-sdk/node';

new ServerClient({ address, path, storage: fileStorage('/var/lib/app/flags') });
```

- **Each SDK comes with a file store, and no other.** A file outlives a process,
  and a container that restarts in place. It does not outlive a container that
  is replaced, as in a deploy, unless its directory is on a volume that does.
  For those, an application writes the two methods over the Redis or S3 it
  already has.
- **The file store is an entry of its own in TypeScript,** so that the main one
  still loads in browsers and edge runtimes, which have no `node:fs`.
- **The file store** makes its directory if it is missing, and names each file by
  the SHA-256 of its key. It writes a temporary file, of a name no other process
  uses, and renames it, so a reader never sees half a copy. Only the file's
  owner can read it: rules can name customers.
- **Whoever can write to the store decides the flags.** The guide says so.

The key is the URL that the SDK reads: the server, the path, and `?subtree=true`
with a path template. So staging's flags never serve production. The copy is
what that URL answers, with one more field:

```json
{"saved": {"current": "2027-01-01T12:00:00Z", "revision": 42}, "data": {"rules": {}}}
```

- **It keeps every field the server sent,** also those this version does not
  know, which the next version, started from the copy, might need. TypeScript
  holds them already. Go's types drop them, so with a store it also holds the
  text of each chamber.
- **A subtree's entries have their own `revision`,** so its `saved` has none. A
  path whose view was never built is written with an `error`, as the server
  writes it.
- **A response without `saved` is used,** and its age is not known. An
  application can therefore ship one, fetched with `curl` as it is built, from
  an adapter that only loads.
- **A copy that is damaged, or over the [limits](#limits-and-timeouts), is no
  copy.** It is reported once.

**Loading.** `Start` loads the copy before its first request, and waits for it
up to 5 seconds. One that comes later, or after a stop, is not used. A server
that hangs takes 15 seconds to fail, and reads have the saved flags meanwhile. A
client that holds flags already, as after a stop, loads nothing.

**Saving.**

- **When:** as the server's flags first arrive, even if the copy has the same;
  after a change, at once or 10 seconds after the last save, whichever is later;
  and every 15 minutes without a change, if the flags are known to be newer than
  the copy. So a restart makes the age at most about 15 minutes too high.
- **Only flags that came from the server are saved,** so instances that share a
  store do not pass an old copy on as a new one. The last save wins. It can be
  the older one, and its `current` says so.
- **One save runs at a time.** One that fails is reported as a refresh is, stops
  nothing, and is tried again 10 seconds later.
- **A stop does not wait for a save,** and drops one that is due. Changes of the
  last 10 seconds can then be missing from the copy.

### While only saved flags are held

| | |
|---|---|
| start | fails, and keeps trying, as it does without a copy |
| ready | no: nothing has arrived from the server |
| listeners | told when the saved flags are served, and again only if the server's differ |
| reads | the saved value, and no reason, since it is not the caller's default |
| revision, chamber path, validity | the saved chamber's |
| failure reports | the same ones, which say that saved flags are served, and from when |
| refresh counts | unchanged |

An outage is then as visible as it is today. A service that would rather take
traffic on saved flags than wait has its readiness probe accept a `LastCurrent`
that is set.

**A refused key (401, 403) and a missing chamber (404) are failures like any
other,** so the saved flags stay. An application that is running keeps its flags
then too, and a key that was badly rotated should not turn features back on. It
costs this: revoking a key does not take the flags away from an application that
saved them, even when it restarts.

**Saved flags can be worse than defaults.** A flag that was turned off while the
application was stopped is still on in the copy. realm takes [the old
value](principles.md#an-old-value-beats-no-value), as it does in an application
that is running. It sets no limit on the age, and an application that wants one
reads `LastCurrent`.

### What it changes in this contract

No case changes. One sentence of [Changes](#changes) does: a listener is told at
the first load, unless the saved flags it was told of are the same.

`client.json` gains a store that two clients of a case can share, so that the
second stands for the first after a restart, and a step that asks a client when
its flags were last current. Its cases cover:

- a restart while the server is down, and while it hangs
- the server's flags replacing the saved ones, and a listener not told twice
- a subtree
- copies that are damaged or too large, and one without `saved`
- two paths in one store
- a store that fails, or answers late
- a refused key
- what moves the age on, and what stops it, `: behind` included
- the save of flags that did not change, and none while the server is down

### Order of work

1. Heartbeats that say when the server is behind, and the rest of
   [#350](https://github.com/steviebps/realm/issues/350).
2. `LastCurrent`, in both SDKs.
3. The saved copy, in both SDKs, and its place in the guides.

### Alternatives considered

- **An application that saves responses itself,** in the transport it gives the
  SDK. It misses what a stream delivers. In a test, a service went back to a
  value from before the last change, without even restarting, and its client
  said that all was well.
- **Loading the copy only once the first request fails.** When the server hangs,
  reads would return defaults for 15 seconds.
- **Loading it during the first request.** The two would race, and `Start` would
  still have to wait for the copy when the request fails first. Loading it
  before costs well under a millisecond for a chamber of 50 flags. It costs a
  Go service with 1,000 such chambers about 0.3 seconds at each start.
- **A file only.** It is no help in most deploys.
- **Stores for Redis and others.** Each is a dependency, and two methods for an
  application that has its client already.
- **On by default,** as in some SDKs. They write to a temporary directory, which
  containers lose and applications share.
- **Saving [the position](subtree.md#resuming-a-stream) of a subtree.** It
  would only make one reconnect cheaper.

## Ready, changes, and reasons in each language

**Go**

```go
// Ready reports whether a chamber (or a subtree) has arrived from the server.
func (rlm *Realm) Ready() bool

// Subscribe calls fn after each change, until unsubscribe is called.
func (rlm *Realm) Subscribe(fn func()) (unsubscribe func())
```

- Each subscription calls `fn` from a goroutine of its own, one call at a time,
  which lasts only while there are calls to make.
  Changes during a call lead to one more. `fn` may therefore block, or call
  `Stop`. In a goroutine of the SDK's, a panic would end an application that has
  no way to recover it, so the SDK does.
- To tell an unchanged chamber, each view keeps a digest of the JSON of its
  rules, without the whitespace: the server indents a read, and not a stream's
  events. It is computed when a view arrives, and never on a flag read.

**TypeScript**

```ts
const { value, fallback } = realm.read('boolean', 'new-checkout', context, false);
// fallback: undefined | 'notLoaded' | 'notFound' | 'wrongType'
```

- `pin()` returns the same call without the context. It counts and traces what
  it serves as the getters do.
- It returns an object so that it can say more later.

## Differences to keep

`api.json` records these as decided.

- **`validUntil`.** Go counts from the call, and TypeScript from the pin.
  [Webhooks](webhooks.md#schedules) says why: a Go context can live as long as
  the process, and must still see schedules start and end.
- **Counters and spans.** Always on in Go, which has a global provider. Given
  as options in TypeScript, which depends on no OpenTelemetry package.
- **A subtree's size.** Go stops at 1 GiB. TypeScript stops at 512 MiB, about
  the longest string its commonest engine can hold.
- **A path in the server's address.** TypeScript keeps it, for a server behind
  a gateway. Go uses only the scheme and host.
- **Field names in another case.** Go reads `Type` as `type`. The server never
  writes one.
- **Revisions above 2^53.** TypeScript reports none, since it cannot hold them
  exactly.

## Adding to it

- **A capability:** add its entry to `api.json`, and its cases to `client.json`
  when it does something a case can show. Build it in every SDK, or say why
  not.
- **An SDK:** add its column to `api.json`, all `open`, and write a runner for
  each file in `sdk/conformance/`. It is done when every case passes and every
  entry is filled in or has a reason.

## Alternatives considered

- **Generate the SDKs from a description.** What an SDK does over time, such as
  what a stop does to a load, is not in a description of an API. The generated
  calls would also fit no language well.
- **A test harness that drives each SDK over HTTP**, as some flag platforms
  have. Each SDK would need a small server of its own to be driven through,
  and the cases would run on the real clock. Cases that wait minutes need a
  virtual one.
- **This document alone.** Nothing fails when an SDK departs from prose.
- **A list of capabilities without cases.** Two SDKs can both have a call, and
  have it do different things.
- **The same names in every SDK.** Go's `Float64` and TypeScript's `number`
  each suit their language. `api.json` pairs them instead.
