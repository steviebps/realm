# What every SDK does

Status: built, but for the capabilities whose entry in `api.json` is `open`,
each of which links its issue.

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
