# Compare realm with LaunchDarkly, Unleash, and Flagsmith

realm is an open-source alternative to LaunchDarkly that you run yourself. We
make it, so check what we say here. What we say about the other three comes
from their own pages, which we link to. We read them in January 2027, and plans
change. If something is wrong or out of date, [tell
us](https://github.com/steviebps/realm/issues).

## Which one to choose

If your services are in Python, Java, .NET, Ruby, PHP, or Rust, or you need an
SDK for a mobile app, choose one of the other three: realm has none for those.
Otherwise, choose:

- **realm**, if you want to run it yourself with every feature in one free
  edition, and can accept a release before 1.0. It fits best when many tenants,
  regions, or locations share most of their flags.
  [Start a server](https://realmflags.com/docs/) with one Docker command.
- **LaunchDarkly**, if you want a hosted service, with experiments and
  monitoring in the same product as your flags.
- **Unleash**, if you want to start with a free edition, and may later pay for
  approvals or single sign-on. You can [move to the paid
  edition](https://docs.getunleash.io/support/oss-comparison) without changing
  your application's code.
- **Flagsmith**, if you want to run experiments in an open-source tool that you
  host.

[Unleash](https://docs.getunleash.io/support/oss-comparison) and
[Flagsmith](https://www.flagsmith.com/pricing) also sell a hosted service.

## Side by side

For Unleash and Flagsmith, this is the free, open-source edition that you run
yourself. Their paid editions do more.

| | realm | LaunchDarkly, hosted | Unleash, open source | Flagsmith, open source |
|---|---|---|---|---|
| SDKs | [Go](go-sdk.md), [Node, browsers, React](../../sdk/typescript/README.md); none for mobile | [More than 30](https://launchdarkly.com/pricing/) | [8 for servers, 9 for browsers and mobile](https://docs.getunleash.io/sdks) | [9 for servers](https://docs.flagsmith.com/integrating-with-flagsmith/sdks/server-side), [6 for browsers and mobile](https://docs.flagsmith.com/integrating-with-flagsmith/sdks/) |
| License | Apache 2.0 | Commercial | [AGPLv3 from version 8; the Docker images are Apache 2.0](https://docs.getunleash.io/support/oss-comparison) | [BSD 3-Clause](https://docs.flagsmith.com/support/faq/open-source-self-hosted) |
| Limits set by the plan or edition | None: there is one edition | [The free plan is capped; then you pay by usage](https://launchdarkly.com/pricing/) | [1 project, 2 environments](https://docs.getunleash.io/support/oss-comparison) | [No limit on requests](https://docs.flagsmith.com/support/faq/open-source-self-hosted) |
| How one tenant gets its own value | A rule, or [a path of its own that inherits the rest](flags.md#serve-many-tenants-and-locations) | [A rule or a segment](https://launchdarkly.com/docs/home/flags/segments) | [A strategy with a constraint or a segment](https://docs.getunleash.io/concepts/activation-strategies) | [An override for a segment or an identity](https://docs.flagsmith.com/flagsmith-concepts/data-model) |
| How a change reaches a server SDK | Streamed | [Streamed](https://launchdarkly.com/docs/home/getting-started/architecture) | [Polled, every 15 seconds by default](https://docs.getunleash.io/sdks) | [Fetched for each read, or polled every 60 seconds by default](https://docs.flagsmith.com/integrating-with-flagsmith/sdks/) |
| What a service has if it restarts while the tool is down | Your fallback values | Your fallback values, or [a database that you add](https://launchdarkly.com/docs/sdk/concepts/data-stores) | [The last flags, from a file](https://docs.getunleash.io/sdks/go#local-caching-and-offline-behavior) if its disk is kept, [except in Rust](https://docs.getunleash.io/sdks) | Your default values, or [a file that you supply](https://docs.flagsmith.com/integrating-with-flagsmith/sdks/server-side), in some SDKs |
| Sign-in | [OIDC, GitHub](authentication.md) | [SAML, on every plan](https://launchdarkly.com/pricing/) | [Password, or a hook that you write](https://docs.getunleash.io/deploy/configuring-unleash) | [Password, Google, GitHub](https://docs.flagsmith.com/administration-and-security/access-control/) |
| Roles | [Three; viewer and editor can be limited to paths](authentication.md#roles) | [Built in; your own on Enterprise](https://launchdarkly.com/pricing/) | [Basic](https://docs.getunleash.io/support/oss-comparison) | [Paid](https://docs.flagsmith.com/administration-and-security/access-control/rbac) |
| Approval before a change | No | [Paid](https://launchdarkly.com/pricing/) | [Paid](https://docs.getunleash.io/support/oss-comparison) | [Paid](https://docs.flagsmith.com/administration-and-security/governance-and-compliance/change-requests) |
| Experiment statistics | No | [Yes](https://launchdarkly.com/pricing/) | [No](https://docs.getunleash.io/guides/a-b-testing) | [In beta](https://docs.flagsmith.com/experimentation/self-hosting) |

## Flags that inherit

All four can target a tenant with a rule. realm can also give each tenant a set
of flags of its own. Flags live at paths, and with
[`inheritable`](server.md#server-settings) on, a path has the flags of the
paths above it. `/prod/tenants/t-42/` has every flag of `/prod/`, and you write
down only what differs. [Seal a flag](flags.md#sealed-flags), and no path below
can change it. The pages we read of the other three describe environments,
segments, and rules, but no inheritance between sets of flags.

## realm vs LaunchDarkly

With realm, you pay nobody for usage, and your flags stay on your own servers.
LaunchDarkly has a free plan, then [charges by
usage](https://launchdarkly.com/pricing/): each replica, worker, and staging
environment that connects counts, and so does each browser or mobile user in a
month. It does not charge for seats or flags. Its SDKs [send information about
evaluations](https://launchdarkly.com/docs/home/getting-started/architecture)
back to LaunchDarkly.

In return, LaunchDarkly runs the service for you, and has experiments and
monitoring that realm does not. With realm, you keep the server running, back
it up, and upgrade it.

The server SDKs work alike. Changes stream to them, they evaluate in your
process, and they [keep the values they
have](https://launchdarkly.com/docs/home/getting-started/architecture) when the
connection is lost.

## realm vs Unleash

realm has one edition, and streaming, sign-in with OIDC, and roles limited to
paths are in it. In Unleash, single sign-on, project roles, change requests,
and more than two environments [are
paid](https://docs.getunleash.io/support/oss-comparison). Streaming to its SDKs
is [in beta](https://docs.getunleash.io/unleash-edge/configure-streaming), and
needs its paid Edge.

Unleash's server SDKs also evaluate in your process, and most [keep a copy of
the flags on disk](https://docs.getunleash.io/sdks), which realm's do not. Its
makers [recommend the paid edition for
production](https://docs.getunleash.io/support/oss-comparison), and also say
that [thousands of teams](https://www.getunleash.io/pricing) run the
open-source one there.

## realm vs Flagsmith

realm's server SDKs evaluate in your process, and changes stream to them, by
default. Flagsmith's [call the server for each
read](https://docs.flagsmith.com/integrating-with-flagsmith/sdks/) unless you
turn on local evaluation, which polls. Its [real-time
updates](https://docs.flagsmith.com/performance/real-time-flags) need the
Enterprise plan, and among its server SDKs only Python and Ruby have them.

Flagsmith's open-source edition has
[experiments](https://docs.flagsmith.com/experimentation/self-hosting), in
beta, which realm does not. In production they need a database for the events,
such as PostgreSQL or ClickHouse, and Kafka and two more services that you run.

## What realm does not do

Besides what the table shows:

- **Other languages, and mobile apps.** Only Go and TypeScript have an SDK.
  Anything else [asks the server over
  HTTP](api.md#evaluate-flags-from-any-language). One request returns every flag
  for one user, but nothing keeps the values for you if the server is down.
- **Statistics for experiments.** realm [counts what it
  served](go-sdk.md#measure-who-got-what) in OpenTelemetry, and another tool has
  to say whether it helped.
- **Rich rule operators.** [Rules](flags.md#operators) compare text and
  versions. None compare numbers or dates, or match a regular expression.
- **Flag dependencies and shared segments.** A flag cannot depend on another,
  and flags cannot share a saved group of users.
- **SAML, SCIM, and passwords.** Sign-in is with OIDC or GitHub.
- **OpenFeature.** realm has no provider for it.
  [LaunchDarkly](https://launchdarkly.com/docs/sdk/openfeature),
  [Unleash](https://docs.getunleash.io/sdks/openfeature), and
  [Flagsmith](https://docs.flagsmith.com/integrating-with-flagsmith/openfeature)
  do.
- **Importing.** realm cannot read another tool's flags. You write them in the
  web UI, or with a script over the [HTTP API](api.md). Flagsmith can [import
  from
  LaunchDarkly](https://docs.flagsmith.com/administration-and-security/data-management/import-from-launchdarkly).
- **A 1.0 release.** A minor version can still break something, and the release
  notes say what.
