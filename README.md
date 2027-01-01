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

**[Website](https://realmflags.com)** · **[Quick start](#quick-start)** · **[How it works](#how-it-works)** · **[Go to production](#go-to-production)** · **[Guides](#guides)**

</div>

<br>

**realm** is an open-source feature-flag and configuration platform that you
host yourself. One Go binary is the server, the web UI, and the CLI. The SDKs
for Go and TypeScript keep a local snapshot of your flags, so reading a flag
never waits on the network.

<picture>
  <source media="(prefers-color-scheme: dark)" srcset="docs/assets/ui-chamber-dark.webp">
  <img alt="The realm web UI showing the /prod chamber, with the tree of chambers beside it. Each flag is drawn as a flag with a stripe for each of its rules, as wide as its rollout, next to a sentence that says who gets which value" src="docs/assets/ui-chamber-light.webp">
</picture>

## Why realm

- **Flags inherit.** Chambers nest like folders: `/prod/tenants/t-42/` has the
  flags of `/prod/`, and overrides only what differs. Seal a flag, and nothing
  below can override it.
- **Release a little at a time.** Turn a flag on for one tenant, for 20% of
  your locations, or for one weekend. Whoever has the feature keeps it as you
  raise the percentage.
- **Reads are local, changes are live.** SDKs evaluate in your process and
  hear of each change as it happens. If realm goes down, they keep the values
  they have.
- **Browsers never see the rules.** They say who is asking, and get back
  values.
- **Edits are safe.** Values must fit the flag's type and constraints, the UI
  shows a diff before you save, and each chamber keeps a history to restore
  from.
- **It runs where you do.** Use Postgres or etcd for several replicas, and S3,
  Google Cloud Storage, or files for one. Sign in with OIDC or GitHub.

## Quick start

Start a server, make a flag, read it from your code, and change it while the
code runs.

1. **Start a server.** Dev mode needs no config, and keeps its data in memory:

   ```bash
   docker run --rm -p 8080:8080 ghcr.io/steviebps/realm server --dev
   ```

2. **Make a flag**, on for beta users and for 20% of everyone else:

   ```bash
   curl -X POST http://localhost:8080/v1/chambers/prod/checkout/ \
     -H 'Content-Type: application/json' \
     -d '{"rules":{"new-checkout":{"type":"boolean","value":false,"targeting":[
           {"clauses":[{"attribute":"plan","op":"in","values":["beta"]}],"value":true},
           {"value":true,"rollout":{"percentage":20}}]}}}'
   ```

3. **Read it from your code.** Each program prints the flag for one beta user.

   In Go, after `go get github.com/steviebps/realm`:

   ```go
   package main

   import (
   	"context"
   	"fmt"
   	"log"
   	"time"

   	"github.com/steviebps/realm/client"
   	realm "github.com/steviebps/realm/pkg"
   )

   func main() {
   	c, err := client.NewHttpClient(&client.HttpClientConfig{Address: "http://localhost:8080"})
   	if err != nil {
   		log.Fatal(err)
   	}
   	flags, err := realm.NewRealm(realm.WithHttpClient(c), realm.WithPath("/prod/checkout/"))
   	if err != nil {
   		log.Fatal(err)
   	}
   	if err := flags.Start(); err != nil {
   		log.Print(err) // not fatal: it retries, and reads return the fallback meanwhile
   	}

   	user := realm.EvaluationContext{Key: "user-1", Attributes: map[string]string{"plan": "beta"}}
   	for range time.Tick(time.Second) {
   		ctx := flags.NewContextWithEvaluation(context.Background(), user)
   		on, _ := flags.Bool(ctx, "new-checkout", false) // false is the fallback
   		fmt.Println("new checkout:", on)
   	}
   }
   ```

   In Node, after `npm install @steviebps/realm-sdk`:

   ```js
   // flags.mjs
   import { ServerClient } from '@steviebps/realm-sdk';

   const flags = new ServerClient({ address: 'http://localhost:8080', path: '/prod/checkout/' });
   const user = { key: 'user-1', attributes: { plan: 'beta' } };

   flags.subscribe(() => console.log('new checkout:', flags.bool('new-checkout', user, false)));
   await flags.start().catch(console.error); // it retries; from now on, each change prints a line
   ```

4. **Change it.** Open <http://localhost:8080/ui/prod/checkout/>. In the menu
   (**⋯**) beside the flag, choose **Pause targeting**, and save. Your program
   prints `false`, without a restart. **Resume targeting** turns the flag back
   on, for the same users as before.

Browsers and React have a client of their own in the
[TypeScript SDK](sdk/typescript/README.md). Any other language can ask the
server:

```bash
curl -X POST http://localhost:8080/v1/evaluate/prod/checkout/ \
  -H 'Content-Type: application/json' \
  -d '{"key":"user-1","attributes":{"plan":"beta"}}'
```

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

- A **chamber** is a group of flags at a path, such as `/prod/checkout/`. It
  inherits the flags of the chambers above it.
- A **flag** has a type, a default value, and rules. The first rule that
  matches decides the value. When none does, the default does.
- A **context** says who is asking: a `key`, and attributes such as a tenant, a
  location, or a version.
- A **fallback** is the value your code passes to every read. It is returned
  when realm has no value to give.

## Go to production

> [!WARNING]
> Without an `auth` block in its config, realm lets anyone who can reach it
> read and change every flag.

```json
{
  "server": {
    "inheritable": true,
    "storage": "postgres",
    "options": { "url": "postgres://realm@db.internal:5432/realm?sslmode=verify-full" },
    "auth": {
      "secret": "${REALM_SECRET}",
      "adminKeyHashes": ["${REALM_ADMIN_KEY_HASH}"]
    }
  }
}
```

- **`auth`** turns on API keys, and sign-in for the UI when you add a
  provider. `realm generate secret` and `realm generate admin-key` make the two
  values above. [Authentication](docs/guide/authentication.md) has the steps.
- **`storage`** decides how many servers you can run. With `postgres` or
  `etcd`, run as many as you like. With any other, run one.
- **`inheritable`** makes chambers inherit. It is on in dev mode, and off in a
  config file that leaves it out.

Start it with `realm server --config realm.json`. Before you depend on it, read
[Run in production](docs/guide/production.md).

## Guides

| To… | Read |
|---|---|
| Choose between realm, LaunchDarkly, Unleash, and Flagsmith | [Compare realm with other tools](docs/guide/compare.md) |
| Write rules, rollouts, schedules, constraints, and kill switches | [Write flags](docs/guide/flags.md) |
| Read flags in Go | [Go SDK](docs/guide/go-sdk.md) |
| Read flags in Node, browsers, and React | [TypeScript SDK](sdk/typescript/README.md) |
| Look up a setting, a storage backend, or the Docker image | [Configure the server](docs/guide/server.md) |
| Run several replicas, restore a backup, and monitor realm | [Run in production](docs/guide/production.md) |
| Set up sign-in, roles, and API keys | [Authentication](docs/guide/authentication.md) |
| Change flags from a script | [CLI and HTTP API](docs/guide/api.md), and `/v1/docs` on your server |
| Keep a website's cached pages in step with its flags | [Refresh cached pages](docs/guide/cached-pages.md) |
| Learn how realm is built, and why | [Architecture](docs/ARCHITECTURE.md) and the [designs](docs/design/) |

## Install

| Method | Command | Web UI |
|---|---|---|
| Docker | `docker pull ghcr.io/steviebps/realm` | Included |
| Release binary | Download from [GitHub Releases](https://github.com/steviebps/realm/releases) | Included |
| `go install` | `go install github.com/steviebps/realm@latest` | Not included |
| From source | `make build-ui` (needs Node 22.18+) | Included |

To work on realm itself, read [CONTRIBUTING.md](CONTRIBUTING.md).

## License

realm is licensed under the [Apache License 2.0](LICENSE.txt). The release
archives and the container image carry the licenses of what is built into them,
in `THIRD_PARTY_NOTICES.md`.
