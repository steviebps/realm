# What every SDK does

Status: proposed. Nothing here is built.

Two SDKs evaluate flags in the application's process: the Go SDK (`Realm`) and
the TypeScript SDK's `ServerClient`. Java and Kotlin
[are next](../GOALS.md#what-comes-first). This document is the contract they
share beyond evaluation, and says how a difference between them is found when
it is made.

The cases in `sdk/conformance/` already hold both SDKs to evaluation, path
templates, stream events, the timing of refreshes, and span attributes. On
those, a comparison of the two found no difference. Nearly every difference it
did find is where there are no cases: which calls an SDK has, what starting and
stopping do, limits, and what it says when something fails.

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

An SDK without a capability says why under `without`, in one of two ways:

- `"never"`: a reason it will not have it. Go has no `trace` option, because it
  sets spans through the context it is given.
- `"open"`: the issue that will settle it.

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

"Today" says which SDK changes.

### Loading and stopping

| Rule | Today |
|---|---|
| **A client must be told its path.** One made with neither a path nor a template is refused. A missing setting would otherwise read the root chamber without a word. | TypeScript reads `/` |
| **A start that `stop` cuts short fails.** Nothing was loaded, so it does not report success. | TypeScript resolves |
| **A client says whether it is ready:** whether a chamber, or a subtree, has ever arrived. It stays ready after `stop`. | Go cannot say |

### Changes

An application can ask to be told when what it reads changes. It is told:

- after the new values are served, never before
- at the first load, and after each change to a flag. Changes that come close
  together may be told once.
- not when the server sends again what the client holds, which it does at every
  reconnect, and not when only the revision changed

A slow listener never delays a refresh. Go has no such call today.

### Pins

A pin belongs to the client that made it. In Go today, a context pinned by one
`Realm` is read by every other, so a process with two clients can serve one's
flags as the other's. After this, a context can hold a pin for each. The
`EvaluationContext` in it is still shared: it says who the request is for.

### When there is no value

A getter returns the caller's default, and the application can find out which
of three reasons it was:

| Reason | Go | TypeScript |
|---|---|---|
| no chamber for the context | `ErrChamberEmpty` | `'notLoaded'` |
| no such flag | `*ErrRuleNotFound` | `'notFound'` |
| a flag of another type, or of a type the SDK does not know | `*ErrCouldNotConvertRule` | `'wrongType'` |

TypeScript cannot tell them apart today.

### Limits and timeouts

| Rule | Today |
|---|---|
| **A chamber is at most 16 MiB**, decompressed, whether read, streamed, or one view of a subtree. A larger one is refused, and the client keeps what it has. | TypeScript has no limit ([#354](https://github.com/steviebps/realm/issues/354)) |
| **A request has 15 seconds** to be answered in full, and a stream has 15 seconds to send its headers. | Go: 15 and 75. TypeScript: 10 and 10 |
| **A timeout that is not positive means the default**, as it does for the polling interval. | TypeScript waits forever at `0` |

Fifteen seconds is the longer of the two request timeouts, so no load that
works today starts to fail. The 75 seconds after which a silent stream is
reopened are unchanged.

### A view that cannot be read

One bad view never costs a subtree the others. An entry whose `rules` are
missing, null, or not an object is a view that could not be built, on a read as
on a stream: the client keeps the one it holds for that path. An entry with
both `rules` and an `error` could not be built either. An entry without a
`path` still refuses the whole read.

Today, TypeScript refuses the whole read for unusable `rules` too, and ignores
an `error` beside usable ones.

### Reporting a failure

A failure is reported when it starts, and again every five minutes while it
lasts, so that a log's last hour shows an outage that began yesterday.
TypeScript reports it once today. An SDK may report a different failure sooner.

## The new calls

**Go**

```go
// Ready reports whether a chamber (or a subtree) has arrived from the server.
func (rlm *Realm) Ready() bool

// Subscribe calls fn after each change, until unsubscribe is called.
func (rlm *Realm) Subscribe(fn func()) (unsubscribe func())
```

- Each subscription calls `fn` from a goroutine of its own, one call at a time.
  Changes during a call lead to one more. `fn` may therefore block, or call
  `Stop`.
- To tell an unchanged chamber, each view keeps a digest of its rules as they
  were received. It is computed when a view arrives, and never on a flag read.
- `RequestContextKey` is removed: a pin's key is the client's own. Nothing in
  this repository uses it but `Realm`.

**TypeScript**

```ts
const { value, fallback } = realm.read('boolean', 'new-checkout', context, false);
// fallback: undefined | 'notLoaded' | 'notFound' | 'wrongType'
```

- `pin()` returns the same call without the context. It counts and traces what
  it serves as the getters do, which stay as they are.
- It returns an object so that it can say more later. Whether the SDKs also
  tell a caller the rule that served a value is
  [#283](https://github.com/steviebps/realm/issues/283)'s, and stays open.

## Differences to keep

`api.json` records these as decided.

- **`validUntil`.** Go counts from the call, and TypeScript from the pin.
  [Webhooks](webhooks.md#schedules) says why: a Go context can live as long as
  the process, and must still see schedules start and end.
- **Counters and spans.** Always on in Go, which has a global provider. Given
  as options in TypeScript, which depends on no OpenTelemetry package.
- **A subtree's size.** Go stops at 1 GiB. TypeScript stops at 512 MiB, about
  the longest string its commonest engine can hold.
- **Field names in another case.** Go reads `Type` as `type`. The server never
  writes one.
- **Revisions above 2^53.** TypeScript reports none, since it cannot hold them
  exactly.

## Left open

The comparison found these too. Each gets an `open` entry in `api.json`, and an
issue:

| Missing from Go | Missing from TypeScript |
|---|---|
| every flag for a context (`allFlags`) | telemetry of refreshes (`realm.sdk.refreshes`) |
| state for a page rendered on a server, and visitor IDs | a `User-Agent` that names the SDK |
| a callback for failures (it has a logger) | a warning when a key is sent over plain HTTP |

Neither SDK has these, so the comparison did not count them as differences:

- **How old the values are**, which [the goals](../GOALS.md#what-realm-promises)
  promise.
- **Refusing `..` in a path.** Both serve `/b/` for `/a/../b/`, though a path
  template with `..` is refused. #354 lists this for TypeScript alone.

## Adding to it

- **A capability:** add its entry to `api.json`, and its cases to `client.json`
  when it does something a case can show. Build it in every SDK, or say why
  not.
- **An SDK:** add its column to `api.json`, all `open`, and write a runner for
  each file in `sdk/conformance/`. It is done when every case passes and every
  entry is filled in or has a reason.

## What this changes for callers

realm is before 1.0, so these go in a minor release, under "Behavior changes":

- **TypeScript:** `new ServerClient({ address })` throws; pass `path: '/'`.
  `start()` rejects when `stop()` cuts it short. `requestTimeout: 0` means 15
  seconds. `onError` hears again of a failure that lasts. A chamber over 16 MiB
  is refused.
- **Go:** `RequestContextKey` is gone. A context pinned by one `Realm` no longer
  pins another.

These tests say the opposite today, and change:

- `clients.test.ts`: "stops a stream started again before the first load
  finished" expects the first start to resolve.
- `subtree.test.ts`: "refuses an entry with neither rules nor an error".
- TypeScript tests that make a `ServerClient` without a path, or that count on
  a lasting failure being reported once.

No case in `sdk/conformance/` changes.

## Building it

One pull request each. Each case is added with the change that makes it pass,
and is red before it.

1. **The two files**, their runners, and the rules' rows in `CLAUDE.md`. Its
   cases are those both SDKs pass today. The gaps are `open` in `api.json`.
2. **Timeouts**, which change both SDKs.
3. **Go:** pins, `Ready`, and `Subscribe`.
4. **TypeScript:** `read`, size limits, unreadable views, the path, starting
   and stopping, and repeated failures.

## Alternatives considered

- **Generate the SDKs from a description.** What differs is behavior over
  time, such as what a stop does to a load, which a description of an API does
  not hold. The generated calls would also fit no language well.
- **A test harness that drives each SDK over HTTP**, as some flag platforms
  have. Each SDK would need a small server of its own to be driven through,
  and the cases would run on the real clock. Cases that wait minutes, as many
  here do, need a virtual one.
- **This document alone.** Prose did not find the differences listed here.
  Several are documented, each in one SDK's guide.
- **A list of capabilities without cases.** Both SDKs had pins, timeouts, and
  subtree reads. They did different things.
- **The same names in every SDK.** Go's `Float64` and TypeScript's `number`
  each suit their language. `api.json` pairs them instead.
