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

**[Quick start](#quick-start)** · **[How it works](#how-it-works)** · **[Go SDK](docs/guide/go-sdk.md)** · **[TypeScript SDK](#use-the-typescript-sdk)** · **[Architecture](docs/ARCHITECTURE.md)**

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
- [Concepts](docs/guide/flags.md#concepts)
- [Run the server](docs/guide/server.md)
- [Manage flags](docs/guide/api.md)
- [Use the Go SDK](docs/guide/go-sdk.md)
- [Use the TypeScript SDK](#use-the-typescript-sdk)
- [Organize flags](docs/guide/flags.md#organize-flags)
- [Refresh cached pages](docs/guide/cached-pages.md)
- [Authentication](docs/guide/authentication.md)
- [Reference](docs/guide/server.md#global-cli-flags)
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
| Go | `go get github.com/steviebps/realm` | [Use the Go SDK](docs/guide/go-sdk.md) |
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
