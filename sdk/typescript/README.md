# @steviebps/realm-sdk

Feature flags for TypeScript and JavaScript, backed by
[realm](https://realmflags.com): an open-source, self-hosted
feature-flag and configuration server.

```ts
if (realm.bool('new-checkout', { key: user.id, attributes: { tenantId: user.tenantId } }, false)) {
  // ship the new checkout to the tenants you choose, then to everyone
}
```

- **Change behavior without a deploy.** Turn features on and off, change
  limits and copy, and roll back in seconds from the realm web UI or API.
- **Release gradually.** Target users by any attribute (tenant, location,
  environment, app version, …), roll out to a sticky percentage, or schedule
  a rule for a window of time.
- **Updates arrive in real time.** Clients hold flags in memory and receive
  changes over server-sent events, so reading a flag never waits on the
  network.
- **Keep working when realm doesn't.** If the server is unreachable, clients
  keep the last values they had and retry in the background; a flag that
  can't be read returns the fallback you passed. Getters never throw.
- **Runs anywhere.** No runtime dependencies. Node 18+, Bun, Deno, browsers,
  and edge runtimes, plus hooks for React.

## Contents

- [How realm works](#how-realm-works)
- [Install](#install)
- [Quick start](#quick-start)
- [Choose a client](#choose-a-client)
- [Read flags on a server: `ServerClient`](#read-flags-on-a-server-serverclient)
- [Read flags in a browser: `BrowserClient`](#read-flags-in-a-browser-browserclient)
- [React](#react)
  - [Server rendering](#server-rendering)
- [Roll out to visitors who aren't signed in](#roll-out-to-visitors-who-arent-signed-in)
- [How clients stay current](#how-clients-stay-current)
- [API reference](#api-reference)
- [Learn more](#learn-more)
- [Contributing](#contributing)

## How realm works

A few terms appear throughout this guide:

- **Flag:** a named, typed value (`boolean`, `string`, `number`, or `custom`
  JSON) with a default and, optionally, **targeting rules** that serve other
  values to some contexts.
- **Chamber:** a group of flags at a path, such as `/prod/checkout/`. A
  chamber inherits the flags of the chambers above it (`/prod/`, then `/`), and
  can override them. Each client reads one chamber, or every chamber below a
  path.
- **Evaluation context:** who or what a flag is evaluated for: a `key` (a
  user or device id, say) and string `attributes` such as
  `{ tenantId: 'acme', location: 'us-east' }`. Targeting rules match these
  attributes, and percentage rollouts bucket on them, so a user keeps the
  same value from one request to the next.
- **Fallback:** the value you pass to every getter. It is returned when the
  flag is missing, has another type, or hasn't loaded yet.
- **API key:** a token from your realm server, scoped to a path and to one of
  `evaluate`, `read`, or `write` access. Servers that don't enable
  authentication need none.

For example, this flag is `true` for the `acme` tenant, `true` for 20% of the
users of app version 2.0 or later, and `false` for everyone else:

```json
{
  "type": "boolean",
  "value": false,
  "targeting": [
    { "clauses": [{ "attribute": "tenantId", "op": "in", "values": ["acme"] }], "value": true },
    {
      "clauses": [{ "attribute": "version", "op": "semverGte", "values": ["2.0.0"] }],
      "value": true,
      "rollout": { "percentage": 20 }
    }
  ]
}
```

You manage flags in the realm web UI, with the `realm` CLI, or over its HTTP
API; this SDK only reads them. See the
[realm README](https://github.com/steviebps/realm#readme) to run a server.

## Install

```bash
npm install @steviebps/realm-sdk
```

- **ESM only:** use `import`, not `require`.
- **Runtimes:** anything with `fetch` and streaming responses: Node 18+, Bun,
  Deno, modern browsers, and edge runtimes.
- **React (optional):** `@steviebps/realm-sdk/react` needs React 18 or later,
  an optional peer dependency installed only if you use it.
- **Versions:** the SDK is released with every realm release, at the same
  version as the server.

## Quick start

This starts a realm server with in-memory storage, creates a flag, and reads
it from Node.

1. Start a server in dev mode (no authentication; data is lost when it stops):

   ```bash
   docker run --rm -p 8080:8080 ghcr.io/steviebps/realm server --dev
   ```

2. Create the chamber `/prod/checkout/` with one flag, on for the `acme`
   tenant:

   ```bash
   curl -X POST http://localhost:8080/v1/chambers/prod/checkout/ \
     -H 'Content-Type: application/json' \
     -d '{"rules":{"new-checkout":{"type":"boolean","value":false,
          "targeting":[{"clauses":[{"attribute":"tenantId","op":"in","values":["acme"]}],"value":true}]}}}'
   ```

3. Read it from Node, in `flags.mjs`:

   ```js
   import { ServerClient } from '@steviebps/realm-sdk';

   const realm = new ServerClient({ address: 'http://localhost:8080', path: '/prod/checkout/' });
   await realm.start();

   console.log(realm.bool('new-checkout', { key: 'user-1', attributes: { tenantId: 'acme' } }, false)); // true
   console.log(realm.bool('new-checkout', { key: 'user-2', attributes: { tenantId: 'globex' } }, false)); // false

   realm.stop();
   ```

   ```bash
   node flags.mjs
   ```

4. Open the web UI at <http://localhost:8080/ui/>, change the flag, and run
   the script again.

## Choose a client

The package has two clients. They share their options and getters, but
differ in where flags are evaluated, and so in which API key they need.

| | `ServerClient` | `BrowserClient` |
|---|---|---|
| **Use it in** | backend services: Node, Bun, Deno, edge functions | browsers, mobile web views, any code you ship to users |
| **API key** | `read` (keep it secret) | `evaluate` (safe to ship in front-end code) |
| **Evaluates flags** | locally, in your process: no request per read | on the server, for one context at a time |
| **Sees targeting rules** | yes | no: only the values for its context |
| **Contexts** | any context, passed to each getter | one context, set with `context` or `identify` |

Rule of thumb: if the code runs on a machine you control, use a
`ServerClient`. If it runs on a user's device, use a `BrowserClient`.

## Read flags on a server: `ServerClient`

A `ServerClient` downloads a chamber when it starts, keeps it current, and
evaluates flags in memory, so you can read flags on every request without adding
latency. Make one client when your service starts and share it.

```ts
import { ServerClient } from '@steviebps/realm-sdk';

const realm = new ServerClient({
  address: 'https://realm.example.com',
  token: process.env.REALM_TOKEN, // a read key
  path: '/prod/checkout/',
  attributes: { environment: 'prod', service: 'checkout' }, // defaults for every context
  version: process.env.APP_VERSION, // the "version" attribute, for semver rules
});

// Resolves once the chamber has loaded. If realm is unreachable, it rejects
// (after onError reports why) but keeps retrying, and getters return your
// fallbacks until then: don't let that stop your service.
await realm.start().catch(() => {});
```

Pass a context to each getter, with the attributes your rules target:

```ts
const context = { key: user.id, attributes: { tenantId: user.tenantId } };

realm.bool('new-checkout', context, false);
realm.string('banner', context, '');
realm.number('max-items', context, 50);
realm.json<{ limit: number }>('quota', context, { limit: 10 }); // a copy you may change
realm.allFlags(context); // every flag's value, for example to bootstrap a page
realm.initialState(context); // for a server-rendered page, without the client's own attributes
```

Attributes in the context win over the process-wide `attributes` and
`version`, which fill in for the ones a context doesn't set.

To read several flags for one request against the same chamber, pin it, as
the Go SDK's `NewContextWithEvaluation` does. A chamber that changes during
the request then changes none of its reads, `revision()` describes the values
read, and with `pathTemplate` the template is resolved once:

```ts
const flags = realm.pin(context);
flags.bool('new-checkout', false);
flags.number('max-items', 50);
span.setAttribute('realm.revision', String(flags.revision() ?? 0));
```

If you cache what you build from flags, such as a page, `validUntil()` says
how long you may keep it: until the next time a schedule in the chamber starts
or ends, or `undefined` when none will. Before the first load, when flags
return your fallbacks, it is the time you called `pin`, so that you don't keep
them.

```ts
const maxAge = 3600; // seconds
const until = flags.validUntil();
const seconds = until ? Math.floor((until.getTime() - Date.now()) / 1000) : maxAge;
const cacheFor = Math.max(1, Math.min(maxAge, seconds));
```

It counts every flag of the chamber, so nothing you read may have changed when
that time comes. A flag that someone changes sooner is not included: a
[webhook](https://github.com/steviebps/realm/blob/master/docs/guide/cached-pages.md) tells your
website of that. This package exports the type of the webhook's body,
`WebhookMessage`.

To find out why a read returned your fallback, use `read`. It returns the
value a getter would, and `fallback`, which is `undefined` when the value is
the flag's:

```ts
const { value, fallback } = realm.read('boolean', 'new-checkout', context, false);
if (fallback) log.warn(`new-checkout is off: ${fallback}`);
```

| `fallback` | Why |
|---|---|
| `'notLoaded'` | There is no chamber for the context: none has loaded, say. |
| `'notFound'` | The chamber has no such flag. |
| `'wrongType'` | The flag is of another type, or of one this version of the SDK doesn't know. |

A flag of a type this version of the SDK doesn't know, or a rule with an
operator it doesn't know, is reported once through `onError` (asking you to
upgrade): the flag returns your fallback, and the rule never matches.

To compare the contexts a rollout reached with the rest, pass an
OpenTelemetry meter. The client then counts each value a getter returns (not
its fallback) as the counter `realm.flag.evaluations`, with the attributes
`flag` and `rule`: the id of the targeting rule that served it, its position
(`#2`) when it has none, or `default`. It carries no chamber path, so a
`pathTemplate` over thousands of tenants adds no series; chambers that define
a flag differently count together. `allFlags` and `initialState`
count nothing: the server's evaluation endpoint counts what a browser is
served. This package depends on no OpenTelemetry package; the option takes any
`Meter` from `@opentelemetry/api`.

```ts
import { metrics } from '@opentelemetry/api';

const realm = new ServerClient({ address, token, path: '/prod/checkout/', meter: metrics.getMeter('checkout') });
```

To split a request's outcome (its errors, its latency, a conversion it
records) by what it was served, also pass OpenTelemetry's `trace` API. Each
value a getter returns (not its fallback) is then set on the active span, when
it records:

- `realm.rule.<flag>`: the rule that served it, named as `rule` above;
- `realm.flag.<flag>`: the value, for boolean and number flags only (string
  and `custom` values can be large or sensitive; the rule names them).

`<flag>` is the flag's key with every character outside `A-Z a-z 0-9 _`
replaced by `_`, so `new-checkout` sets `realm.flag.new_checkout`. A flag read
again in the same span holds the value served last. Nothing from the context
is set, and `allFlags` and `initialState` set nothing.

```ts
import { metrics, trace } from '@opentelemetry/api';

const realm = new ServerClient({ address, token, path: '/prod/checkout/', meter: metrics.getMeter('checkout'), trace });
```

When your service shuts down, call `realm.stop()` to close the stream.

### Serve many tenants from one client: `pathTemplate`

A service that serves many tenants or locations can give each one its own
chamber, and read all of them with one client. Pass `pathTemplate` instead of
`path`:

```ts
const realm = new ServerClient({
  address: 'https://realm.example.com',
  token: process.env.REALM_TOKEN, // a read key for /prod/tenants/
  pathTemplate: '/prod/tenants/{tenantId}/{locationId}/',
});
await realm.start().catch(() => {}); // reads and watches every chamber below /prod/tenants/

const context = { key: user.id, attributes: { tenantId: 't-42', locationId: 'loc-7' } };
realm.bool('new-checkout', context, false); // evaluated against /prod/tenants/t-42/loc-7/
realm.chamberPath(context); // which chamber the context got
```

The client reads every chamber below the template's literal prefix (here
`/prod/tenants/`). For each read, it fills the placeholders from the
context's attributes (`{key}` is the context's key, and process-wide
`attributes` fill in for missing ones) and uses the deepest of those paths
that has a chamber:

| Chambers that exist | Context gets |
|---|---|
| `/prod/tenants/t-42/loc-7/` | `/prod/tenants/t-42/loc-7/` |
| `/prod/tenants/t-42/` only | `/prod/tenants/t-42/`: the location has none of its own |
| neither | `/prod/tenants/`: the tenant has none either |

Resolution also stops at a placeholder whose value is missing or empty,
contains `/` or `..`, or is `.`. A path over 10 levels (`/prod/tenants/` has two)
or 512 bytes can't have a chamber, so the context gets one above it. Because a
mistyped attribute falls back silently as well, use `chamberPath(context)` to
check which chamber a context got.

A placeholder is a whole path segment, `{name}`, where the name uses letters,
digits, `_`, `-`, and `.`; other segments are literal. The constructor throws
a `TypeError` for an invalid template, or for one given together with `path`.
`subscribe` listeners run when any chamber in the subtree changes.

## Read flags in a browser: `BrowserClient`

A `BrowserClient` asks the server to evaluate every flag for one context and
holds the results. Your targeting rules (which tenants, which percentages)
never reach the browser.

```ts
import { BrowserClient } from '@steviebps/realm-sdk';

const flags = new BrowserClient({
  address: 'https://realm.example.com',
  token: 'realm_…', // an evaluate key: safe in front-end code
  path: '/prod/web/',
  context: { key: user.id, attributes: { tenantId: user.tenantId } },
});

const unsubscribe = flags.subscribe(() => render()); // runs when any value changes

// Resolves once the first evaluation has arrived. If that fails, getters
// return their fallbacks while the client retries.
await flags.start().catch(() => {});

flags.bool('new-checkout', false);
flags.string('banner', '');
```

When the user changes, such as on sign-in, re-evaluate for the new context:

```ts
await flags.identify({ key: otherUser.id, attributes: { tenantId: otherUser.tenantId } });
```

Until the new context's values arrive, getters return values stored for that
context (see [Start offline](#start-offline)) or their fallbacks, never the
previous user's values.

> [!IMPORTANT]
> Use only an `evaluate` key in a browser. The server refuses `read` and
> `write` keys on browser requests (`start` rejects with a 403), so shipping
> one by mistake fails in development instead of exposing your rules.

### Start offline

By default a `BrowserClient` starts empty, so an app that loads without a
network (a PWA reloaded offline, say) serves every flag's fallback until the
server answers. Two options give it values to start from:

```ts
import { BrowserClient, localStorageAdapter } from '@steviebps/realm-sdk';

const flags = new BrowserClient({
  address: 'https://realm.example.com',
  token: 'realm_…',
  path: '/prod/web/',
  context: { key: device.id, attributes: { location: device.location } },
  storage: localStorageAdapter(), // or indexedDbAdapter(): remember each context's latest values
  bootstrap: { 'new-checkout': { type: 'boolean', value: false } }, // values for `context`
});

flags.source(); // 'cache' if this context was evaluated here before, else 'bootstrap'
void flags.start().catch(() => {}); // offline: keeps serving those values and retries
```

For a page rendered on the server, use the `initialState` option instead;
see [Server rendering](#server-rendering).

**`storage`** saves the latest evaluated values (never the rules) for each
context, and reads them back for that context only:

- Entries are keyed by server, chamber, and a hash of the context, so one user
  on a shared device never sees values stored for another, and attributes
  stay out of the keys.
- Only the ten most recently used contexts are kept for each chamber, so
  contexts with volatile attributes can't fill the storage your app shares.
- `localStorageAdapter()` uses `localStorage` (or another Web Storage area
  you pass, such as `sessionStorage`). Where there is none, such as in server
  rendering, it stores nothing.
- `indexedDbAdapter({ dbName?, storeName? })` uses one object store in
  IndexedDB (database `realm`, store `flags` by default), for apps such as
  PWAs that keep their offline data there. It creates the database or the
  store if missing. Adding the store raises the database's version by one, and an
  app that opens the database at a fixed version then can't. If your app opens
  the same database, create the store in its own upgrade, before the client
  starts. Where IndexedDB is unavailable, as in some private modes, it rejects,
  and the client carries on without the cache.
- For another store, implement `StorageAdapter`:
  `getItem`, `setItem`, and optionally `removeItem`, each synchronous or
  returning a promise. Values from an asynchronous store apply when they
  arrive, unless the server answered first or the context changed.
- Storage failures go to `onError`; the client carries on without the cache.

**`bootstrap`** is a set of evaluated values for the `context` option, in the
shape `allFlags` returns, for example rendered by a `ServerClient` or shipped
with the app. It is never stored, and never served after `identify` switches
to another context. When storage holds values for the context, those win.

`source()` tells you where the current values came from:

| `source()` | Values are | `isReady()` |
|---|---|---|
| `undefined` | none yet: getters return their fallbacks | `false` |
| `'render'` | from the `initialState` option: a server render's evaluation | `true` |
| `'bootstrap'` | from the `bootstrap` option | `false` |
| `'cache'` | from `storage`: an earlier evaluation of this context | `false` |
| `'network'` | the server's evaluation for the current context | `true` |

`subscribe` listeners run when the source changes, even if no value does.

## React

`@steviebps/realm-sdk/react` connects a `BrowserClient` to React 18 or later.
Wrap your app in a `RealmProvider`, then read flags with hooks. A component
renders again when a flag it reads changes on the server.

```tsx
import { BrowserClient } from '@steviebps/realm-sdk';
import { RealmProvider, useBoolFlag, useRealmStatus } from '@steviebps/realm-sdk/react';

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

function Checkout() {
  const newCheckout = useBoolFlag('new-checkout', false);
  const { ready } = useRealmStatus();
  if (!ready) return <Spinner />; // optional: hooks return their fallbacks until then
  return newCheckout ? <NewCheckout /> : <LegacyCheckout />;
}
```

The provider starts the client when it mounts, and stops it when it unmounts
if providers started it and no other provider still uses it: a client your
app started itself keeps running, and providers that share a client don't
stop it for each other. When `context` changes, such as when a user signs
in, every flag is evaluated again for the new context. A context the server
would receive the same way (an inline object with the same value, attributes
in another order, or a number written for a string) is the same context, and
is not evaluated again.

| Hook | Returns |
|---|---|
| `useBoolFlag(flag, fallback)` | a boolean flag's value |
| `useStringFlag(flag, fallback)` | a string flag's value |
| `useNumberFlag(flag, fallback)` | a number flag's value |
| `useJsonFlag<T>(flag, fallback)` | a custom (JSON) flag's value: the component's own copy, the same object until the value changes |
| `useAllFlags()` | every flag's value (read only) |
| `useRealmStatus()` | `{ ready, source, error }`: whether the evaluation for the current context has arrived (or a server render's, from `initialState`), where the values came from, and why starting failed, if it did |
| `useRealmClient()` | the provider's `BrowserClient` |

Until the server answers for the provider's context, hooks return the values
`storage` holds for that context, else the `bootstrap` values if they are for
it, else their fallbacks; never another context's values. They do from the
first render with a context, such as the one right after sign-in; stored
values, when storage answers synchronously, as `localStorageAdapter()` does.
With `indexedDbAdapter()`, stored values appear once its read completes.
`ready` stays `false` until the server answers. Hooks throw outside a
`RealmProvider`.

### Server rendering

A page rendered on the server (`renderToString`, `renderToPipeableStream`,
Next.js, Remix, …) can render with the right flag values for its user, and
hydrate in the browser without a flash of fallbacks or a hydration mismatch.
Your server evaluates the user's flags once with a `ServerClient`, renders
with them, and sends them with the page; the browser's `BrowserClient` starts
from the same values, then keeps them current.

1. Make the client in one place, from an `InitialState`, so the server and the
   browser build it the same way:

   ```ts
   // flags.ts
   import { BrowserClient, localStorageAdapter, type InitialState } from '@steviebps/realm-sdk';

   export function createFlags(initialState?: InitialState) {
     return new BrowserClient({
       address: 'https://realm.example.com',
       token: 'realm_…', // an evaluate key
       path: '/prod/web/',
       initialState, // also sets the context
       storage: localStorageAdapter(), // stores nothing on the server
     });
   }
   ```

2. On the server, evaluate the request's context and render with a client
   made for that request (never share one between requests). Effects don't
   run on the server, so this client never makes a request:

   ```tsx
   import { serializeInitialState, ServerClient } from '@steviebps/realm-sdk';
   import { renderToString } from 'react-dom/server';

   const realm = new ServerClient({ address: 'https://realm.example.com', token: process.env.REALM_TOKEN, path: '/prod/web/' });
   await realm.start().catch(() => {}); // once, at startup

   app.get('/{*splat}', (req, res) => {
     const initialState = realm.initialState({ key: req.user.id, attributes: { tenantId: req.user.tenantId } });
     const html = renderToString(<App flags={createFlags(initialState)} />);
     res.send(`<!doctype html><div id="root">${html}</div>
       <script id="realm-state" type="application/json">${serializeInitialState(initialState)}</script>
       <script type="module" src="/client.js"></script>`);
   });
   ```

3. In the browser, hydrate with the same state:

   ```tsx
   import { hydrateRoot } from 'react-dom/client';

   const initialState = JSON.parse(document.getElementById('realm-state')!.textContent!);
   hydrateRoot(document.getElementById('root')!, <App flags={createFlags(initialState)} />);
   ```

   ```tsx
   export function App({ flags }: { flags: BrowserClient }) {
     return (
       <RealmProvider client={flags}>
         <Checkout />
       </RealmProvider>
     );
   }
   ```

`App` can also pass the provider a `context` prop, as above; give it the same
context the state was made for (attribute order doesn't matter, and numbers
match their strings), or hooks render fallbacks for it.

On the server and while the page hydrates (even content inside `Suspense`
that hydrates late), hooks return exactly the state's values, with
`useRealmStatus()` reporting `{ ready: true, source: 'render' }`, so
components that wait for `ready` render real content and React never sees a
mismatch. After hydration the client evaluates the same context on the
server and keeps it current; values in `storage`, which are older, never
show through.

`initialState(context)` evaluates the context as the browser's client will
ask the server to, so the values don't change when that evaluation arrives.
So the `ServerClient`'s process-wide `attributes` and `version` are not
applied: put attributes the browser needs in the context. The state carries
the `path` of the chamber it was evaluated from (with `pathTemplate`, resolved
the same way), which the browser's client evaluates unless you give it a
`path`. Until the `ServerClient` has a chamber for the context (before its
first load, say), the state has no flags, and the page renders fallbacks with
`ready` `false`.

If `start()` fails in the browser (a wrong key, say), `ready` stays `true`
for the rendered values, and `useRealmStatus().error` says why. A page served
from an HTTP cache carries its state from when it was rendered, which wins
over stored values until the browser's evaluation arrives; don't cache pages
rendered for a user.

Write the state into HTML with `serializeInitialState` (or your framework's
own serialization), not plain `JSON.stringify`: it escapes `<`, `>`, and `&`,
so a context attribute can't close the `<script>` element.

With a framework such as Next.js, pass the state as a prop from server code
and make the client once per page in a client component:

```tsx
'use client';
export function Flags({ initialState, children }: { initialState: InitialState; children: ReactNode }) {
  const [flags] = useState(() => createFlags(initialState));
  return <RealmProvider client={flags}>{children}</RealmProvider>;
}
```

```tsx
// app/layout.tsx, a server component
const initialState = realm.initialState({ key: user.id, attributes: { tenantId: user.tenantId } });
return <Flags initialState={initialState}>{children}</Flags>;
```

Server components can't use hooks; read flags in them with the
`ServerClient` directly (`realm.bool('new-checkout', context, false)`).

A client built with `bootstrap` instead also renders those values on the
server and while hydrating, but as `source: 'bootstrap'`, with `ready`
`false`. Without either option, hooks render their fallbacks on the server.

## Roll out to visitors who aren't signed in

A percentage rollout keeps each context in the same bucket by hashing one of
its attributes: its `key`, unless the rule's `bucketBy` names another. A
context without that attribute is never in a rollout, so a visitor who
isn't signed in, with no user ID, always gets the next rule or the default.
Give such a visitor a **visitor ID** instead: a random ID that stays with
the browser in a first-party cookie (`realm_visitor`), which your server and
the browser both read.

Make the visitor ID the key of a visitor who isn't signed in, and keep it as
an attribute once they are:

```ts
import type { EvaluationContext } from '@steviebps/realm-sdk';

function contextFor(user: User | undefined, visitorId: string): EvaluationContext {
  return user
    ? { key: user.id, attributes: { anonymous: 'false', visitorId, tenantId: user.tenantId } }
    : { key: visitorId, attributes: { anonymous: 'true', visitorId } };
}
```

Then each rule decides which 20% it serves:

| To serve 20% of… | Rule | Keep in mind |
|---|---|---|
| everyone, by user ID or visitor ID | `"rollout": { "percentage": 20 }` | A visitor's bucket can change when they sign in, as their key becomes their user ID. |
| visitors who aren't signed in | `"clauses": [{ "attribute": "anonymous", "op": "in", "values": ["true"] }], "rollout": { "percentage": 20 }` | Once signed in, they go on to the next rule. |
| browsers, kept through sign-in | `"rollout": { "percentage": 20, "bucketBy": "visitorId" }` | One user can get different values on different devices, and a context without a `visitorId` (a backend job, say) is never in it. |

**On a server**, read the ID from the request's cookies with
`serverVisitorId`. When the request has none, it creates one, with a
`Set-Cookie` header value for you to send with the response. With
[Server rendering](#server-rendering):

```ts
import { serverVisitorId } from '@steviebps/realm-sdk';

app.get('/{*splat}', (req, res) => {
  const visitor = serverVisitorId(req.headers.cookie);
  if (visitor.setCookie) res.append('Set-Cookie', visitor.setCookie);
  const initialState = realm.initialState(contextFor(req.user, visitor.id));
  // render and send the page as in Server rendering
});
```

With the Fetch API's `Request` and `Response` (edge runtimes, say), pass
`request.headers.get('cookie')` and append `visitor.setCookie` to the
response's headers. Call it where the response's headers can still be set:
where your pages render without access to them (as in React Server
Components), call it in middleware and pass the ID on to the render, since
the request's own cookies don't have a new one.

The browser's client starts from the state's context, so it needs no ID of
its own. When the visitor signs in, `browserVisitorId` reads the same ID:

```ts
await flags.identify(contextFor(user, browserVisitorId()));
```

**In an app that renders only in the browser**, `browserVisitorId` reads the
ID from `document.cookie`, or creates one and writes it there:

```ts
import { BrowserClient, browserVisitorId } from '@steviebps/realm-sdk';

const flags = new BrowserClient({
  address: 'https://realm.example.com',
  token: 'realm_…', // an evaluate key
  path: '/prod/web/',
  context: contextFor(currentUser, browserVisitorId()),
});
```

It throws where there is no document, as in server rendering: use
`serverVisitorId` there.

Things to know:

- **A visitor stays in their bucket as long as they keep the cookie.**
  Clearing cookies, a private window, or another device means a new ID, and
  perhaps another bucket, so "20% of visitors" is really 20% of visitor IDs.
  Safari keeps a cookie that script writes for at most seven days, so a
  browser-only app's Safari visitors who stay away longer get a new ID; a
  cookie your server sets lasts `maxAge`, and `browserVisitorId` never
  rewrites it.
- **Raising a rollout's percentage keeps everyone who was in it**, and adds
  more. Lowering it moves some out, and changing its `seed` reshuffles who
  is in. To give several flags the same 20%, give their rollouts the same
  `seed`.
- **The ID is not a secret.** It is a cookie the browser can read (not
  `HttpOnly`), and a visitor can replace it to pick a bucket, as they can
  with any context a browser sends. Rollouts decide what visitors see, never
  what they may access. Depending on where your visitors are, a cookie like
  this may need their consent.
- Only an ID these functions could have written (a lower-case version 4
  UUID) is read; a cookie holding anything else is replaced.

Both functions take the same options:

| Option | Default | Description |
|---|---|---|
| `cookieName` | `'realm_visitor'` | The cookie's name. |
| `domain` | none | The cookie's `Domain`, to share one ID with subdomains: `example.com` covers `www.example.com` and `app.example.com`. |
| `maxAge` | 400 days | How long the cookie lasts, in seconds; browsers keep none longer than 400 days. |
| `secure` | `true` on a server; in the browser, whether the page is served over HTTPS | Send the cookie only over HTTPS. Pass `false` to a server that serves plain HTTP, as in development: some browsers drop a `Secure` cookie that arrives over HTTP, so every page would get a new ID. |

## How clients stay current

**Starting.** `start()` resolves once the first load succeeds. If it fails,
`start()` rejects, but the client keeps retrying in the background and serves
values once the server is reachable. You don't need to restart it. Calling
`start()` again waits for the first load if it is still in flight. After that,
it resolves if values have arrived and otherwise rejects with the latest
failure, without loading again; after `stop()`, `start()` starts the client
again. A `stop()` during a `ServerClient`'s first load makes its `start()`
reject, since nothing was loaded; a `BrowserClient`'s resolves. The Go SDK's
`Start` behaves the same way. `isReady()` tells you whether the client has
values from the server. To keep a service without them from taking traffic, see
[Services that restart during an outage](https://github.com/steviebps/realm/blob/master/docs/guide/production.md#services-that-restart-during-an-outage).

**Updates.** By default each client keeps a server-sent event stream open and
applies changes as they are made. With `streaming: false` it polls instead,
every 15 minutes (`ServerClient`) or 5 minutes (`BrowserClient`). If the
stream can't deliver events (three attempts in a row, or a minute, even with
the stream open), because a proxy buffers or cuts it, say, the client also
polls until the stream recovers: at once and then with backoff while it has no
values, and otherwise starting once its values are a minute old, at the
polling interval. A server that doesn't stream (it answers a watch with the values
themselves) is polled instead, and its stream tried again every 5 minutes. A
stream that goes silent for 75 seconds (the server sends a heartbeat every 30)
is reconnected. When a `ServerClient` with a `pathTemplate` reconnects, a
server on Postgres or etcd sends it only the chambers that changed.

**Failures.** When a refresh fails, the client keeps its last known values,
calls `onError` (by default `console.warn`) when a failure starts, and again
every five minutes while it lasts, and retries:

- with exponential backoff and jitter, so clients that fail together don't retry
  together: each wait is up to a second at first, and up to 30 seconds later;
- after a 401 or 403 (a refused key), a 404 (no such chamber), or a server
  that doesn't serve subtrees (with `pathTemplate`), more slowly, since retrying
  sooner wouldn't help: up to a minute at first, and up to 5 minutes later;
- honoring `Retry-After` on a 429 or 503, up to 5 minutes;
- in a browser, within a second of the `online` event.

A response that isn't one realm sends, such as a gateway's error page, counts
as a failed refresh too. So does a chamber holding a flag the Go SDK would
refuse to read, such as a rollout percentage above 100, a `semverGte` bound
that isn't a version, or a schedule that ends before it starts: the client
keeps its last chamber and reports a `RealmError` naming the flag. With
`pathTemplate`, only that chamber's view is refused, and its path keeps the
view the client held; it is reported to `onError`, as is a view the server
could not build or sent without rules. Both SDKs refuse the
same chambers, and accept what a newer server may send: a flag of an unknown
type, or a clause with an unknown operator, is read but never served or
matched. A chamber over 16 MiB (decompressed) is refused too, as is a subtree over
512 MiB, about the longest string Node.js can hold. Field names must be spelled as documented (`type`, not `Type`):
unlike the Go SDK, this SDK doesn't match them in another case, which only a
chamber built by hand, not one from a realm server, can tell.

**Reading.** Getters never throw. A missing flag, a flag of another type, or a
flag of a type this SDK version doesn't know returns your fallback. Context
keys and attribute values are strings; from JavaScript, numbers and booleans
are read as strings and other values are ignored.

**Revisions.** `revision()` returns the server's storage revision of the chamber
a client uses: the highest among the chamber and the parents it inherits from.
While streaming, a write that changes nothing the client reads is not sent, so
the revision can be older than the server's. Use it to tag logs and spans with
the version of the flags that served a request. It is `undefined` until the
server's data arrives, and when the server's storage doesn't track revisions
(only `postgres`, `etcd`, and `boltdb` without a cache do). A revision identifies a version; it
doesn't order versions, since deleting a parent chamber can lower it.

## API reference

### Options

Both clients take these options:

| Option | Default | Description |
|---|---|---|
| `address` | required | The realm server, such as `https://realm.example.com`. One behind a gateway can have a path, such as `https://gw.example.com/realm/`. |
| `token` | none | An API key, sent as a bearer token. |
| `path` | required (`ServerClient`, unless `pathTemplate` is given), `initialState`'s, or else `/` (`BrowserClient`) | The chamber to read. Flags inherited from parent chambers are included. A path with a `..` segment is refused. |
| `streaming` | `true` | Receive changes over a server-sent event stream; `false` polls instead. |
| `pollingInterval` | 15 min (server), 5 min (browser) | Milliseconds between polls when not streaming, or while the stream keeps failing. Each wait varies by up to a tenth either way. A value that isn't positive means the default; one under a second is raised to a second, as in the Go SDK. |
| `requestTimeout` | 15 s | Milliseconds to wait for a response (or a stream's headers) before retrying; zero or less means the default. |
| `onError` | `console.warn` | Called when a refresh fails, the first load included (`start` rejects with it too). A failure that repeats the latest one of the stream or of the polling is reported again every five minutes while it lasts, whichever hit it; each is forgotten once that refresh works again, and both once the stream delivers. The default notes with `console.info` when neither is failing any more. An `onError` that throws is logged with `console.error`. It is also called once, before the first request, when an API key is sent over plain HTTP to a host that is not this machine. |
| `fetch` | global `fetch` | A custom `fetch` implementation. |

`ServerClient` only:

| Option | Default | Description |
|---|---|---|
| `attributes` | none | Process-wide attributes, such as `environment`, used when a context doesn't set them. |
| `version` | none | Your application's version, as the `version` attribute. |
| `pathTemplate` | none | Instead of `path`: picks a chamber below a path for each context. See [`pathTemplate`](#serve-many-tenants-from-one-client-pathtemplate). |
| `meter` | none | An OpenTelemetry `Meter` to count the values the client serves on, as `realm.flag.evaluations` (by `flag` and `rule`). |
| `trace` | none | OpenTelemetry's `trace` API, to set each value the client serves on the active span, as `realm.rule.<flag>` and (boolean and number flags) `realm.flag.<flag>`. See [`ServerClient`](#read-flags-on-a-server-serverclient). |

`BrowserClient` only:

| Option | Default | Description |
|---|---|---|
| `context` | `{}`, or `initialState`'s | Who flags are evaluated for; change it with `identify`. Keep it under 8 KiB as JSON: the server does not stream to a larger one, so the client reports the refusal to `onError` and polls instead. Over 64 KiB, it refuses that too. |
| `storage` | none | Where to keep each context's latest values. See [Start offline](#start-offline). |
| `bootstrap` | none | Evaluated values for `context` to serve until the server answers. |
| `initialState` | none | A server render's evaluation, from `ServerClient.initialState`. See [Server rendering](#server-rendering). |

### `ServerClient`

| Method | Description |
|---|---|
| `start()` | Loads the chamber and starts keeping it current. |
| `stop()` | Stops refreshing and closes the stream. |
| `isReady()` | Whether the client has data from the server. |
| `bool(flag, context, fallback)` | A boolean flag's value for `context`. |
| `string(flag, context, fallback)` | A string flag's value. |
| `number(flag, context, fallback)` | A number flag's value. |
| `json<T>(flag, context, fallback)` | A custom (JSON) flag's value, as a copy. |
| `read(type, flag, context, fallback)` | The value of a flag of `type` (`'boolean'`, `'string'`, `'number'`, or `'custom'`), and why it is the fallback, if it is: `{ value, fallback }`. |
| `allFlags(context)` | Every flag's value for `context`. |
| `initialState(context)` | `{ context, flags, path, revision }` for a page rendered on the server. See [Server rendering](#server-rendering). |
| `subscribe(listener)` | Calls `listener` when the data changes; returns a function that unsubscribes. An error `listener` throws is logged to the console. |
| `revision(context?)` | The server's revision of the chamber (the context's chamber, with `pathTemplate`). |
| `chamberPath(context?)` | The chamber a context is evaluated against. |
| `pin(context?)` | Reads for `context` against one chamber, picked once: `bool`, `string`, `number`, `json`, `read`, `allFlags`, `revision`, and `chamberPath`, without the context, and `validUntil`: when a schedule in that chamber next starts or ends. |

### `BrowserClient`

| Method | Description |
|---|---|
| `start()` | Evaluates for the current context and starts keeping values current. |
| `stop()` | Stops refreshing and closes the stream. |
| `identify(context)` | Switches to a new context and evaluates for it. The same context written another way (see `contextKeyOf`) keeps its values. |
| `isStarted()` | Whether the client is started. |
| `contextKey()` | The current context's key; compare it with `contextKeyOf(context)`. |
| `renderedValues(context?)` | The values a server render reads for `context` (its `initialState`, else `bootstrap`); the React provider uses it. |
| `startingValues(context)` | The values `identify(context)` serves until the server answers (`initialState`, stored, or `bootstrap` values), read without switching to `context`; the React provider uses it. |
| `isReady()` | Whether the values are the server's evaluation for the current context (or a server render's). |
| `source()` | Where the current values came from: `'render'`, `'bootstrap'`, `'cache'`, `'network'`, or `undefined`. |
| `bool(flag, fallback)` | A boolean flag's value. |
| `string(flag, fallback)` | A string flag's value. |
| `number(flag, fallback)` | A number flag's value. |
| `json<T>(flag, fallback)` | A custom (JSON) flag's value, as a copy. |
| `allFlags()` | Every flag's value. The object is shared: treat it as read only. |
| `subscribe(listener)` | Calls `listener` when a value or the source changes; returns a function that unsubscribes. An error `listener` throws is logged to the console. |
| `revision()` | The server's revision of the chamber the values came from. |

### Functions

| Function | Description |
|---|---|
| `serializeInitialState(state)` | `state` as JSON that is safe inside an HTML `<script>` element. |
| `serverVisitorId(cookieHeader, options?)` | A request's visitor ID, from its `Cookie` header, or a new one: `{ id, setCookie }`, where `setCookie`, set only for a new ID, is a `Set-Cookie` header value to send with the response. See [Roll out to visitors who aren't signed in](#roll-out-to-visitors-who-arent-signed-in). |
| `browserVisitorId(options?)` | This browser's visitor ID, from `document.cookie`, or a new one written there. Throws where there is no document. |

## Learn more

- [realm README](https://github.com/steviebps/realm#readme): start a server,
  and find the guides to writing flags, running realm in production, and
  authentication.
- [Targeting and rollouts](https://github.com/steviebps/realm/blob/master/docs/design/targeting.md):
  operators, rollouts, and schedules.
- [Server-side evaluation](https://github.com/steviebps/realm/blob/master/docs/design/evaluation.md):
  the endpoint `BrowserClient` uses, which you can also call from other
  languages.
- [Refresh cached pages](https://github.com/steviebps/realm/blob/master/docs/guide/cached-pages.md):
  have realm tell a website that caches pages when a flag changes.
- [Subtrees and path templates](https://github.com/steviebps/realm/blob/master/docs/design/subtree.md).
- [Issues](https://github.com/steviebps/realm/issues): report a bug or ask a
  question.

## Contributing

The SDK lives in
[`sdk/typescript`](https://github.com/steviebps/realm/tree/master/sdk/typescript)
of the realm repository.

```bash
npm ci
npm run lint
npm run typecheck
npm test
npm run build
```

Local evaluation is a port of the Go SDK's. The cases in
[`sdk/conformance/evaluation.json`](https://github.com/steviebps/realm/blob/master/sdk/conformance/evaluation.json)
run against both implementations; add one whenever evaluation changes.
[`sdk/conformance/subtree.json`](https://github.com/steviebps/realm/blob/master/sdk/conformance/subtree.json)
does the same for path templates, and
[`sdk/conformance/refresh.json`](https://github.com/steviebps/realm/blob/master/sdk/conformance/refresh.json)
for when the clients read, stream, retry, and poll, and
[`sdk/conformance/client.json`](https://github.com/steviebps/realm/blob/master/sdk/conformance/client.json)
for what starting, stopping, pinning, and reading do. A new method or option of
the `ServerClient` needs an entry in
[`sdk/conformance/api.json`](https://github.com/steviebps/realm/blob/master/sdk/conformance/api.json),
which says what the other SDKs do about it. Releases are described in
[RELEASING.md](https://github.com/steviebps/realm/blob/master/docs/RELEASING.md).

## License

[Apache-2.0](https://github.com/steviebps/realm/blob/master/sdk/typescript/LICENSE)
