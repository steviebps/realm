# Authentication and access

realm has three kinds of callers, and each authenticates differently:

| Caller | Credential | Can do |
|---|---|---|
| Applications (SDKs, browsers), automation, the CLI | **API key**, sent as `Authorization: Bearer realm_…` | `evaluate`, `read`, or `write` chambers at or beneath the key's **path**; with the **catalog** capability, also label catalog values |
| Headless installs and provisioning | an **admin key** whose hash the config lists, sent the same way | everything an admin may do |
| People using the UI | **Sign-in** with an OIDC provider or GitHub, kept in a session cookie | depends on their **role**: viewer, editor, or admin, on every chamber or on the chambers beneath some **paths** |

Authentication is **off unless the server config has an `auth` block**. Without
it the server is open to anyone who can reach it (it logs a warning at
startup), which keeps `realm server --dev` and existing installs working.

The code lives in `auth/` (keys, stored grants, the access log, sessions,
providers, roles) and `http/auth.go` (middleware, `/v1/auth/me`, `/v1/keys`,
`/v1/grants`, `/v1/access`).

## Configuration

```json
{
  "server": {
    "storage": "s3",
    "options": { "bucket": "my-realm" },
    "auth": {
      "secret": "${REALM_SECRET}",
      "adminKeyHashes": ["sha256:3efb6f962ef0d62f5d154466d42877ca464bed5a998252b475ecb6843c0e92da"],
      "externalURL": "https://realm.example.com",
      "sessionTTL": "12h",
      "groupsTTL": "1h",
      "access": {
        "admins":  { "emails": ["owner@example.com"] },
        "editors": [
          { "githubOrgs": ["example-org"] },
          { "groups": ["okta:release-engineers"], "paths": ["/prod/"] },
          { "domains": ["example.com"], "paths": ["/prod/tenants/"] }
        ],
        "viewers": { "domains": ["example.com"] }
      },
      "providers": [
        {
          "name": "google",
          "displayName": "Google",
          "type": "oidc",
          "issuer": "https://accounts.google.com",
          "clientId": "1234.apps.googleusercontent.com",
          "clientSecret": "${GOOGLE_CLIENT_SECRET}",
          "hostedDomains": ["example.com"],
          "authoritativeDomains": ["example.com"]
        },
        {
          "name": "okta",
          "displayName": "Okta",
          "type": "oidc",
          "issuer": "https://example.okta.com",
          "clientId": "0oa1example",
          "clientSecret": "${OKTA_CLIENT_SECRET}",
          "scopes": ["openid", "email", "profile", "groups"],
          "groupsClaim": "groups"
        },
        {
          "name": "github",
          "displayName": "GitHub",
          "type": "github",
          "clientId": "Iv1.abc123",
          "clientSecret": "${GITHUB_CLIENT_SECRET}"
        }
      ]
    }
  }
}
```

- **`secret`**: realm's one secret, from which it derives the key of its
  cookies and the key that signs the [access log](#the-access-log), so
  every replica must share it. Required. Changing it signs everyone out.
  It must be a reference, never the secret itself, as must each provider's
  `clientSecret`: see [Secrets](#secrets).
- **`adminKeyHashes`**: optional; see [The admin key](#the-admin-key).
- **`externalURL`**: the address users reach realm at. Sign-in callbacks are
  `<externalURL>/v1/auth/callback/<provider name>`; register that URL with each
  provider. When it is `https`, cookies are marked `Secure` and named with the
  `__Host-` prefix (`__Host-realm_session`), so a site on a sibling subdomain
  cannot plant one.

The block needs `secret`, plus `providers`, `adminKeyHashes`, or both. With
no providers nobody can sign in, only API keys authenticate, and
`externalURL` and `access` are not needed:

```json
"auth": { "secret": "${REALM_SECRET}", "adminKeyHashes": ["sha256:…"] }
```

### Providers

- **`oidc`**: any OpenID Connect issuer, configured by discovery from
  `issuer`, such as Google, Okta, Auth0, Keycloak, Microsoft Entra or Dex.
  realm requests the `openid email profile` scopes (override with `scopes`)
  and requires the ID token to carry `email_verified: true`. Discovery runs
  on first sign-in, so an unreachable issuer does not stop the server
  starting. Two options harden a company identity provider:
  - **`hostedDomains`** refuses sign-ins whose ID token lacks an `hd`
    (hosted domain) claim naming one of these domains. Google sets `hd` only
    for Google Workspace accounts, so this keeps out consumer Google accounts
    that someone registered with a company address. With a single domain,
    realm also passes it to Google as the `hd` hint, so the account chooser
    offers only that domain's accounts.
  - **`authoritativeDomains`** makes the provider the authority for email
    addresses in these domains; see [Roles](#roles).

  **`groupsClaim`** names the claim of the ID token that lists the user's
  groups, for [group grants](#groups). The claim can have any name; Auth0,
  for one, needs a URL-shaped name for custom claims. Many providers send
  groups only when asked, with a scope (Okta's `groups`, added to `scopes`
  above) or a setting of the client. Without `groupsClaim`, the provider's
  sign-ins have no groups.
- **`github`**: GitHub OAuth apps. GitHub is not OIDC, so realm reads the
  user's verified primary email, organization memberships, and teams from
  the GitHub API. It requests the scopes `read:user user:email read:org`.
  GitHub accepts any verified email and never re-checks it, so a GitHub
  primary email shows only that the user once controlled the address. It
  cannot be `authoritativeDomains` for a domain or have `hostedDomains`, and
  it has no `groupsClaim`: its sign-ins' groups are their teams.

Both use the authorization-code flow with PKCE, a `state` value bound to a
short-lived encrypted cookie, and (for OIDC) a nonce.

### Roles

| Role | May |
|---|---|
| `viewer` | read chambers and their history, and (as a viewer of every chamber) the catalog |
| `editor` | also create, change, delete, and restore chambers |
| `admin` | also manage API keys, stored grants, and the attribute catalog, and read and repair the access log (only on every chamber) |

A grant matches a user by verified **email**, email **domain**, **GitHub
organization** (GitHub sign-ins only), or **group** (see [Groups](#groups)).
Each role takes one grant or a list of them. A user's role on a chamber is the highest role among the grants that
match them and cover the chamber. A user matching no grant is refused at
sign-in.

**Roles on paths.** A grant covers every chamber unless it has `paths`, which
limit it to the chambers at and beneath them, as a key's path limits a key:
`/prod/tenants/` covers `/prod/tenants/` and `/prod/tenants/acme/`, but not
`/prod/tenants-old/`. A role never drops from a chamber to the chambers
beneath it. For example, one install's engineers own the release flags,
support edits only the tenant chambers, and a compliance owner edits only the
regulated values:

```json
"access": {
  "admins":  { "emails": ["owner@example.com"] },
  "editors": [
    { "githubOrgs": ["example-org"] },
    { "domains": ["example.com"], "paths": ["/prod/tenants/"] },
    { "emails": ["compliance@example.com"], "paths": ["/prod/regions/"] }
  ],
  "viewers": { "domains": ["example.com"] }
}
```

Everyone at `example.com` reads every chamber and changes the chambers
beneath `/prod/tenants/`. The engineers in `example-org` change every
chamber, and the compliance owner also changes the chambers beneath
`/prod/regions/`.

- **Admin grants cannot have `paths`.** What administrators manage belongs to
  the whole realm. The server refuses to start with such a grant; give the
  editor role on the paths instead.
- **Paths are checked when the server starts,** as a key's path is checked
  when the key is created: realm adds missing slashes and drops empty and `.`
  segments (`prod//tenants` is `/prod/tenants/`), and refuses a path [no
  chamber may have](../guide/flags.md#concepts) (with `..`, whitespace,
  control characters, or invalid UTF-8, too deep, or too long) and the
  reserved `/_realm/` prefix. It also refuses an empty path and an empty list,
  which might mean every chamber or none: leave `paths` out to cover every
  chamber, or write `"/"`. As everywhere in the config, it refuses
  unknown fields, so a misspelled `"path"` cannot quietly grant a role on
  every chamber.
- **Users with roles only on paths** (no grant without paths) may sign in,
  and may read only the chambers beneath their paths, like a key scoped
  beneath the root: not the chambers above, or the attribute catalog (whose
  labels can name every tenant). They may read the lineage of their
  chambers, parents included (`?inherit=layers`; see
  [API keys](#api-keys)). A `viewers` grant without paths lets them read
  everything.
- **The UI follows the role on each chamber** (from `/v1/auth/me`), and a
  chamber a user may not read links to the paths they may.

**Which provider may vouch for an email.** By default every provider may
vouch for every address, so with both a company IdP and GitHub configured,
someone whose GitHub primary email is `@example.com` (perhaps an address they
no longer control) matches `"domains": ["example.com"]`. To prevent that, list
the domain under the company provider's `authoritativeDomains`. Once any
provider claims a domain, email and domain grants for addresses in it match
only users who signed in through a provider that claims it. Addresses in
unclaimed domains still match through any provider, so existing configs keep
working. Organization and group grants are unaffected.

The session stores who signed in and through which provider, not their
roles. Roles are recomputed from the config (and the
[stored grants](#stored-grants)) on every request, so removing
someone's grant, or changing its paths, and restarting the server takes
effect immediately. So does removing a provider (its sessions end) or adding
`hostedDomains` to one (its sessions from other domains end).

**Groups, GitHub teams, and GitHub organizations** are read once, at
sign-in, and stored in the session. They are trusted for `groupsTTL`
(default `1h`). After that, a user who owes any of their roles, on any path,
to an organization or group grant must sign in again, which reads them
afresh, so someone removed from an organization or a group loses access
within that time. A user whose email and domain grants give them the same
roles keeps their session. After upgrading, sessions issued before this
check existed count as stale. `githubOrgsTTL` is the setting's old name and
is still accepted; the server refuses to start with both set.

The first administrator is whoever you list under `access.admins`. Installs
without sign-in start from the admin key instead.

### Groups

A grant may name groups from the identity provider, so membership is
managed where people already are:

```json
"editors": [
  { "groups": ["okta:release-engineers"], "paths": ["/prod/", "/staging/"] },
  { "groups": ["okta:developers"], "paths": ["/staging/"] }
],
"viewers": { "domains": ["example.com"] }
```

A group is written `<provider name>:<group>`. Where a sign-in's groups come
from:

- **OIDC:** the ID token's claim named by the provider's
  [`groupsClaim`](#providers).
- **GitHub:** the user's teams, `<org>/<team-slug>` (`github:example-org/release`),
  read with the `read:org` scope realm already requests, and only when some
  grant names a team. An organization that restricts OAuth apps, and hasn't
  approved realm's, may hide its teams.
- **Google:** its ID tokens carry no groups, so Google sign-ins rely on
  email and domain grants, stored grants included.

How group grants match:

- **One provider only.** A group matches only that provider's sign-ins, so
  nobody can sign in through another provider with a group of the same
  name. Renaming a provider breaks its group grants.
- **Exact values.** A group is written exactly as the provider sends it:
  Entra ID sends group object IDs (`entra:9f1c…`), and Keycloak sends full
  paths (`keycloak:/eng/release`). GitHub teams are the exception: GitHub
  names ignore case, so team grants do too.
- **No guessing.** When a provider can't send all of a user's groups, realm
  treats the user as having none and logs why. Past 200 groups, Entra ID
  sends a link to look them up instead (a distributed claim, named in
  `_claim_names`, or `hasgroups`). Okta fails the sign-in itself when its filter matches
  more than 100. realm reads at most 1,000 GitHub teams. A claim that is
  neither a list of strings nor a single string gives no groups either.
- **Admin grants** may name groups too.
- **Checked at startup.** The server refuses a group that could never
  match: one without a provider name, one naming a provider that isn't in
  `providers` or has no `groupsClaim`, a GitHub group that isn't
  `<org>/<team-slug>`, and a team of a GitHub provider whose `scopes` leave
  out `read:org`. A provider whose name has a `:` can't be named in groups.

**Sessions** keep only the groups that some grant names, so cookies stay
small: a cookie holds about 4 KB, and 200 Entra IDs take about 7 KB. Roles
are still recomputed on every request, so removing a grant takes effect at
once. A group granted later reaches its members when they next sign in.
Like organizations, groups are trusted for `groupsTTL` (see above).

**Upgrading.** Servers older than groups refuse a config that uses
`groups`, `groupsClaim`, or `groupsTTL`, as they refuse any unknown field,
so upgrade every replica before using them. A session that holds groups
loses them on an older replica, so its user gets fewer rights there, never
more.

Grants may also be stored in realm itself: see
[Stored grants](#stored-grants).

## API keys

A key has a **name**, an **access** level and a **path**. The access levels
are:

- `evaluate`, for browsers: it may only evaluate flags for a context
  (`POST /v1/evaluate/…`), which reveals values but never rules, so it is safe
  in front-end code. It cannot read chambers, history, or the catalog. See
  [evaluation.md](evaluation.md).
- `read`, for server SDKs: it may read and watch chambers and their history.
  A key scoped to the root path `/` may also read the attribute catalog.
- `write`, for automation: it may also change chambers.

Each level includes the ones before it, but `read` and `write` keys (and
admin keys) are secrets: the evaluate endpoint refuses them on requests from a
browser (those with an `Origin` header), so one cannot be shipped in
front-end code by mistake.

A key works only for chambers at its path or beneath it (`/prod/` covers
`/prod/` and `/prod/checkout/`, but not `/production/`). Keys cannot manage
keys, and only keys with the catalog capability may label catalog values
(see below).

A path limits what a key may read to the chambers at and beneath it, and
what those chambers are built from. A chamber inherits from its parents, so
a key that may read it receives their flags in its inherited view
(`GET /v1/chambers/<path>`), and may read its lineage
(`GET /v1/chambers/<path>?inherit=layers`), which lists each parent's own
flags, those that chambers below override included. That lets a backend
holding a key scoped to `/prod/tenants/` show where a tenant's value comes
from and what resetting it would serve. The parents themselves stay out of
reach: the key cannot read a parent's view, list the chambers beside its
own, or read a parent's history, which would show other tenants. Nor is it
told why a parent cannot be parsed, only that it cannot be. A signed-in user
who may read only beneath some paths reads the same.

A seal binds every writer below the chamber that seals the flag, admins
included: to change a sealed flag, write the chamber that seals it. A write
key scoped beneath that chamber gets `400` naming it, even though the key
cannot read it. The name is only a path, and the writer needs it to know whom
to ask.

The attribute catalog belongs to the whole realm, not to a chamber, and its
labels can name every tenant or location. So only `read` and `write` keys
scoped to `/` may read it. A key scoped to `/prod/` cannot, even though some
of the catalog's values may appear in `/prod/` chambers.

Changing the catalog is for administrators, except labeling values. An
admin may give a `read` or `write` key the **catalog capability** when
creating it (`"catalog": true`, or `--catalog` on the CLI), so that, for
example, onboarding automation can label each location it creates without
an admin key. Whatever its path, such a key may set and remove the labels
of the values it names (`PATCH /v1/catalog/<attribute>`). It cannot read
the catalog unless it is scoped to `/`, so it is answered with the labels of
those values only, and it cannot replace or remove a whole attribute, whose
other labels it may not see. `evaluate` keys are public, so they cannot have the capability.

Tokens look like `realm_key_<id>_<secret>`: an id of 16 hex digits, and a
secret of 64 ([Formats](#formats)). realm keeps only a SHA-256 hash of the
secret, in the signed [access log](#the-access-log), and shows the token
once, when the key is created.

Admins (signed-in admins, or an admin key) manage keys in the UI ("API keys"
in the side menu) or with the API:

```text
GET    /v1/keys           list keys (no secrets)
POST   /v1/keys           {"name": "checkout", "access": "read", "path": "/prod/"}
                          (add "catalog": true to let the key label catalog values)
                          (a write key may add "delegate": true: see Delegate keys)
DELETE /v1/keys/<id>      revoke
```

`realm client keys create|list|revoke` calls the same API, so a script holding
an admin key can provision keys:

```bash
export REALM_TOKEN=$REALM_ADMIN_KEY
realm client keys create --name ci --access write --path /prod/
realm client keys create --name onboarding --access write --path /prod/tenants/ --catalog
realm client keys list
realm client keys revoke <id>
```

The server that handles a change sees it immediately; other replicas sharing
the storage see new keys within 5 seconds and revocations within 30.

### The admin key

`adminKeyHashes` lists the hashes of keys with the administrator role, so a
server without sign-in still has a first credential, and automation can
manage keys without a person. An admin key is presented as a bearer token
like any API key and may do anything an admin user may (see
[Roles](#roles)). Keys it creates are ordinary stored keys (`evaluate`,
`read`, or `write`); there is no way to store another admin key.

The config holds each key's hash, never the key ([Admin keys](#admin-keys)),
and realm never writes either to storage. `realm generate admin-key` makes a
key and prints its hash. A reference to an unset variable is an error, so a
missing hash cannot silently switch a key off. To rotate a key, add the new
key's hash, move automation to the new key, then remove the old hash, each
step a config change on every replica. History records an admin key's
changes as `key:admin (<fingerprint>)`.

There is deliberately no command that writes keys straight into the storage
named by a config file. A second process writing the server's storage cannot
open BoltDB while the server holds it, and leaves a server using `cacheable`
storage serving stale keys from its cache. Every key change goes through a
running server instead.

### Using a key

```go
c, _ := client.NewHttpClient(&client.HttpClientConfig{
	Address: "https://realm.example.com",
	Token:   os.Getenv("REALM_TOKEN"),
})
rlm, _ := realm.NewRealm(realm.WithHttpClient(c), realm.WithPath("/prod/checkout/"))
```

The CLI reads `--token`, then `$REALM_TOKEN`, then `client.token` in the
config file.

### Delegate keys

A platform's backend often changes chambers for its own users: a location
manager changes a setting in the platform's UI, and the backend saves it
with a write key. History would name only the key, and the person who made
the change would be lost. A **delegate key** may also name the user it acts
for, and history records both.

An admin creates one with `"delegate": true` (in the UI, "May name the user
it acts for"; in the CLI, `--delegate`):

```bash
realm client keys create --name settings-api --access write --path /prod/tenants/ --delegate
```

Only write keys may be delegate keys (anything else is refused with `400`),
since only writes record history. The capability is fixed for the key's
life, and keys cannot be edited: to give an integration the capability,
create a delegate key and revoke its old key. Listings show it
(`"delegate": true` in `GET /v1/keys`, a `delegate` badge in the UI, the
`DELEGATE` column of `realm client keys list`), so admins can review which
keys hold it; a key can check its own in `GET /v1/auth/me`.

A delegate key names the user with a header on a chamber write (`POST`,
`PATCH`, or `DELETE` of `/v1/chambers/…`):

```text
X-Realm-On-Behalf-Of: manager@tenant.example
```

and history records it beside the key that authenticated:

```json
{ "revision": 12, "time": "…", "actor": "key:settings-api (3f9a1c2e7b4d8a60)",
  "onBehalfOf": "manager@tenant.example", "operation": "patch", "etag": "…" }
```

- The value is free-form (an email, a user ID, anything the platform uses).
  It is trimmed of surrounding whitespace, and must then be 1 to 256
  characters of UTF-8 without control characters (C0 and C1 controls, line
  and paragraph separators, bidirectional embeddings, overrides, and
  isolates), sent once. Otherwise
  the write is refused with `400` and nothing is written. A header that is
  present but blank is refused too: it signals a bug, not "no user".
- A delegate key's write without the header records the key alone, as
  writes a service makes for itself (scheduled jobs, migrations) should.
- With auth on, a write that sends the header from any other caller (a key
  without the capability, the admin key, a signed-in user) is refused with
  `403` before anything is written, so a misissued key fails on its first
  write rather than filling history with changes that name nobody. The UI
  never sends it. A write the caller may not make is refused as before,
  whatever the header says.
- A recursive delete records the user in the history of every chamber it
  deletes.
- With auth off, any caller may send it, and it is recorded as
  `X-Realm-Actor` is, so integrations can be built against
  `realm server --dev`.
- On every other route (reads, evaluations, `/v1/keys`, the catalog) the
  header has no effect.
- Restoring a revision in the UI is a new write by whoever restores it: it
  does not carry the old revision's `onBehalfOf`.

A Go service names the user with `client.WithOnBehalfOf`, a context option:
each request its `HttpClient` makes with the context carries the header, so
it needn't build requests by hand. A script passes `--on-behalf-of` to
`realm client put` or `realm client delete`:

```go
ctx = client.WithOnBehalfOf(ctx, "manager@tenant.example")
res, err := c.PerformRequest(ctx, http.MethodPatch, "/prod/tenants/t-42/", body)
```

```bash
realm client put /prod/tenants/t-42/ --file settings.json --on-behalf-of manager@tenant.example
```

Both send the name as given, a blank one included, so a user that went
missing (an unset variable, say) fails the write with `400` rather than
recording a change that names nobody. A write the service makes for itself
uses a context, or a command, that names no one.

**Trust.** realm records the claim and verifies nothing. The key's holder has
already authenticated its user, and verifying the name would mean knowing
every platform's identity provider. The named user gains no rights and loses
none: the key's access and path still decide what a write may do. So history
names the key first, as the party realm authenticated, and the user as the
key's claim, which the UI marks "named by the key, not verified by realm".
Grant the capability only to services trusted to name their users
truthfully: whoever holds a delegate key can record changes under any name.

**Who can read it.** The named user is visible to everyone who may read the
chamber's history, `read` keys included. History keeps the last 200
revisions of each chamber, outlives the chamber's deletion, and cannot be
edited, so a name stays readable until 200 newer revisions push it out.
Where that matters, as with personal data, name users by a stable opaque ID
rather than an email address.

**Upgrading replicas.** Replicas older than delegate keys undo them, so
release notes must say:

- An older replica decodes stored keys leniently. If it creates or revokes
  *any* key, it rewrites the stored keys without `delegate`, silently
  turning delegate keys back into ordinary ones; their writes that name a
  user then fail with `403`.
- An older replica ignores the header: a delegate key's write it serves
  records the key alone.
- An older replica that records a revision rewrites the history listing
  without the newer revisions' `onBehalfOf`. Each full revision
  (`?revision=<n>`) keeps it.
- So finish upgrading every replica before creating delegate keys, and don't
  manage keys while an older replica runs, including after a rollback.
  Creating a delegate key on an older server is safe: it refuses `delegate`
  as an unknown field (`400`) rather than creating an ordinary key.

## Endpoints

| Route | Auth | Purpose |
|---|---|---|
| `GET /v1/auth/me` | none | `{authEnabled, user, canEdit, isAdmin, providers}`; the UI starts here. `canEdit` says whether the caller may change every chamber; a signed-in user's `user.role` is their role on every chamber, and `user.paths` (`[{path, role}]`, sorted by path) their higher roles beneath paths. `accessLogProblem`, for admins only, says why [the access log](#the-access-log) failed its checks |
| `GET /v1/auth/login/<provider>?returnTo=/ui/…` | none | starts sign-in (`returnTo` must be a path under `/ui/`) |
| `GET /v1/auth/callback/<provider>` | none | finishes sign-in, sets the session cookie |
| `POST /v1/auth/logout` | none | clears the session cookie |
| `/v1/chambers/…`, `/v1/history/…` | key or session | read: `CanRead(path)` (`?inherit=layers` too: the lineage of a chamber is the reader's), write: `CanWrite(path)`; for users, by their role on the path (`RoleAt`). A write may send `X-Realm-On-Behalf-Of` only from a delegate key (`CanNameUser`; the name is checked by `ParseNamedUser`) |
| `POST /v1/evaluate/…` | key or session | `CanEvaluate(path)`: any key covering the path, any signed-in user who may read it; only evaluate keys when the request has an `Origin` header; CORS-enabled for bearer tokens |
| `/v1/catalog…` | key or session | read: `CanReadCatalog()`, so a signed-in user who may read every chamber, or a `read`/`write` key scoped to `/`; `PATCH`: `CanLabelCatalog()`, an admin or a key with the catalog capability; replace and delete: admin |
| `/v1/keys…` | admin session or an admin key | key management |
| `/v1/grants…` | admin session or an admin key | [stored grants](#stored-grants) |
| `GET /v1/access?before=&limit=`, `POST /v1/access/repair`, `POST /v1/access/checkpoint` | admin session or an admin key | the [access log](#the-access-log), its repair, and confirming what a fallback key signed |
| `/ui/` | none | static assets; the app shows the sign-in screen |

Routes are private by default: only the probes, the UI's static files,
`/v1/auth/`, and the API's contract are reachable without credentials
(`publicPaths` in `http/auth.go` lists them), so a new route needs no opt-in
to be protected. Requests with no credentials get `401`. Requests with credentials that lack
permission get `403`. When auth is on, history records the authenticated
identity (an email, `key:<name> (<key id>)`, or `key:admin (<fingerprint>)`) and ignores the self-reported
`X-Realm-Actor` header. A delegate key may also name the user it acts for,
which history records beside it as the key's claim: see
[Delegate keys](#delegate-keys).

## Security notes

- **CSRF.** The session cookie is `HttpOnly` and `SameSite=Lax`. On top of
  that, cookie-authenticated writes are refused when `Sec-Fetch-Site` says
  another site sent them, or when `Origin` does not match `externalURL`.
  Bearer-token requests are not subject to this check, since browsers never
  attach them on their own.
- **Stateless sessions.** Sessions are AES-GCM-encrypted cookies. Sign-out
  clears the cookie, but a copied cookie stays valid until it expires
  (`sessionTTL`). Revoke access by removing the user's grant.
- **Unverified emails** are refused, because access can be granted by email
  domain. A verified email is only as trustworthy as the provider behind it;
  use `authoritativeDomains` (and `hostedDomains` with Google) so domain
  grants depend on the company IdP alone.
- **Removal from an organization or a group** takes effect within
  `groupsTTL`, not immediately, because memberships are kept in the
  session.
- **Replicas.** Sessions work on any replica that shares `secret`. Key
  verification caches keys for up to 30 seconds per process. With the
  `postgres` or `etcd` backend, writes (concurrency checks, history, catalog, key
  creation) are checked in the database, so any number of replicas is safe;
  with other backends they are serialized per process (and, with `file`, across
  processes on one machine through a lock file), so run one replica.

### Hardening storage

realm trusts its storage. Whoever can write to it can, without signing in,
change chambers directly, rewrite their history, and make a revoked API key
or a removed stored grant [work again](#what-it-defends-against). The
[access log](#the-access-log) under `/_realm/access/` is signed, so they
cannot add a key or a grant of their own to it. Treat write access to
the storage as admin access to realm, and limit and watch it:

- **Only realm writes.** Give write access to realm's own identity alone:
  - `s3` and `gcs`: the IAM role or service account realm runs as.
  - `postgres`: the database user in its `url`, the only one with write
    privileges on the `realm_entries`, `realm_changes`, and `realm_revision`
    tables.
  - `etcd`: a user whose role covers only realm's `prefix`.
  - `file` and `boltdb`: the operating-system user realm runs as. realm
    creates their directories with mode `0700`, and boltdb's file with `0600`.

  People and pipelines change realm through its API, with keys or by
  signing in, not through the storage.
- **Audit other writers.** Record writes, and raise an alert when the writer
  is not realm. Cloud providers don't record object writes by default:
  - S3: turn on CloudTrail data events for the bucket.
  - GCS: turn on Data Access audit logs (`DATA_WRITE`) for the bucket.
  - Postgres: use the database's audit logging (such as `pgaudit`, or the
    managed service's).
- **Keep a way back.** So that a change made outside realm can be found and
  undone:
  - buckets: turn on object versioning.
  - Postgres: turn on point-in-time recovery.
  - etcd, and the files of `file` and `boltdb`: back them up.
- **Keep secrets out of reach.** `secret` forges any user's session and
  entries of the access log, and an admin key is an administrator. Keep
  them, and each provider's `clientSecret`, in a secret manager, reference
  them ([Supplying secrets](#supplying-secrets)), and let only realm's
  identity read them.
- **Review the config.** Whoever can change the config chooses the
  administrators. Keep it in version control, and change it through review.

## Groups, stored grants, and the access log

Status: **built**: groups, the access log, its signing key, stored grants,
and the Access page (described in [Groups](#groups),
[The access log](#the-access-log), [The signing key](#the-signing-key), and
[Stored grants](#stored-grants)). It changes one earlier decision: that roles are granted only in the config.

Two problems with grants in the config:

- **Size.** A large organization outgrows a config that lists people one by
  one.
- **Trust.** The config and the storage are each a way to take realm over.
  Whoever changes the config chooses the administrators. Before the
  access log, whoever wrote the storage could also add an API key, since realm
  accepted any key whose hash it found there.

This design keeps grants out of a large config in two ways, and makes every
access change traceable:

- **Groups** from the identity provider, so membership is managed where
  people already are.
- **Stored grants**, managed by administrators in the UI and the API, for
  what groups don't cover.
- An **access log** of every key, grant, and config change. It is signed,
  so someone who can only write the storage cannot add to it.

It applies to every identity provider and every storage backend. It lands
in this order: groups, then the access log and its signing key, then stored
grants. Signing with a KMS comes later, in [phase 2](#phase-2).

### What it defends against

| Who | What realm does |
|---|---|
| Someone who can write realm's storage, but doesn't hold realm's secrets | **Stops them from adding access.** They can't add an API key or a stored grant. **Doesn't stop them from undoing a removal.** By damaging the log, or putting back an older copy of it, they can make a revoked key or a removed grant work again: on a server that starts afterwards, or that had not yet read the removal, and, once an admin repairs a damaged log, on every server. They can also change what old entries say. realm [does not always notice](#the-access-log). |
| Someone who can change the config or the deployment | **Makes it visible.** The access log records the access settings of each config realm starts with. They choose the code and secrets realm runs with, so realm can't stop them. |
| An administrator, or an attacker inside a running server | **Makes it visible.** Every access change is a signed entry naming who made it. In phase 2, each signature also leaves a record in the KMS's audit log, outside realm. |
| Someone who writes chambers or their history in storage directly | **Not covered yet.** Chamber history may join the signed log later. |

realm accepts that whoever can write its storage can undo a removal, so
[only realm should](#hardening-storage). realm signed the older copy too, so
only a record kept outside the storage can show its age
([phase 2](#phase-2)). Refusing every key when the log is damaged would turn
one damaged entry into an outage of every application.

The signing key is derived from `secret`, so whoever holds `secret` can
forge entries. Until phase 2 moves it into a KMS, the log keeps people who can
write the storage from adding access, but not people who hold realm's
secrets.

### The access log

Every access change is an entry in one append-only log, stored under
`/_realm/access/`:

- an API key created or revoked
- a stored grant added or removed
- a config loaded: the auth settings that decide access (grants, and each
  provider's issuer, domains, and groups claim), with fingerprints of the
  admin key hashes and of the signing keys. It never holds a secret. A replica records
  one only when these settings differ from the last config recorded, so
  restarts and scaling add nothing.
- confirmations of the entries a fallback key signed, and repairs (both
  below)

Each entry holds:

- a sequence number and a time
- the actor, as chamber history names it
- what changed
- the hash of the entry before it
- a signature

realm's API keys and stored grants are whatever the log says. Signed
checkpoints of the whole state let a server start from the latest checkpoint
rather than the first entry: realm writes one every 100 entries. The log is
kept in full, and admins read it on the Access page, or with
`GET /v1/access`, newest first, a page at a time (`?before=<seq>&limit=<n>`,
50 entries by default, at most 200), which never shows keys' hashes.
`/v1/keys` works as before; only where keys are stored changes.

Each entry is stored at `/_realm/access/<seq>/` as its body, exactly as
signed, and the body's signature (ECDSA over its SHA-256, ASN.1, base64); its
hash is the SHA-256 of the body. `/_realm/access/` holds the newest entry's
number and hash, and the newest checkpoint's number. An entry and that head
are written in one `storage.Update`, version-checked on Postgres and etcd.

**Rollbacks.** Changing or deleting an entry breaks the chain. Restoring an
older copy of the log, or only of its head (to bring back a revoked key, say),
is caught by a running replica that had read past that copy, since it remembers
the newest entry it has seen. It keeps that newer state, refuses access
changes, and raises the alarm described below. It misses the rollback if,
before it reads the log again, another replica writes past that entry from the
older copy, a checkpoint included. A replica that starts has nothing to compare
the log with: until phase 2, it takes the older copy as it is, and raises no
alarm. After [restoring a backup](../guide/production.md#restore-a-backup) on
purpose, restart every replica.

realm logs the newest entry's number and hash at startup and on each change,
and returns them with the log (`newest`), so monitoring can compare.

**What is checked.** A server checks the entries it applies, and no others. One
that starts applies the log from its newest checkpoint on, and one that runs
applies only what is new. `GET /v1/access` and the Access page show older
entries without checking them, so whoever can write the storage can change what
those say, and realm does not report it.

**When an entry fails its signature or breaks the chain,** a server that applies
it:

- uses keys and grants as of the last good entry, and ignores the rest
  (marked `ignored` in `GET /v1/access`), so a key that one of them revoked,
  or a grant that one removed, works again
- logs an error, counts the failure in the OpenTelemetry counter
  `realm.access.log.failures`, by `reason` (`signature`, `chain`, or
  `rollback`), returns it as `problem` with the log, and shows admins a
  banner
- refuses access changes, with `409`, until an admin repairs the log

A replica that applied the entry before it was damaged notices nothing, and
still accepts access changes. The replicas that noticed ignore them, and a
repair made on one of those discards them. But if the replica that noticed
nothing writes a checkpoint first, as it does every 100 entries, every replica
moves past the failure and takes its state: those changes hold, the keys and
grants that came back stop working, and the alarm ends without a repair.

A repair (`POST /v1/access/repair`) writes a signed checkpoint of the good
state and records what it discarded (`discarded`). Every replica moves past
the failure once it reads that checkpoint, and takes its state. So the keys and
grants that came back work on every replica, even one that had read their
removal, until an admin revokes and removes them again. Those that the
discarded entries added are gone. A log that passes its checks has nothing to
repair, and neither does a rollback: both answer `409`. Restarting clears a
rollback, and the newer state with it, so
[save that first](../guide/authentication.md#when-an-older-log-was-put-back).

**When only the head is damaged,** so that it is gone or can't be read, or its
hash is not that of the entry it numbers, a server that starts reports a
`chain` failure at the entry after the newest. The head is not signed, and the
entries are, so every entry that passes its checks still counts, those after
the head's number included: the damage brings back no revoked key. A repair
discards nothing, and writes a new head. A running server can't tell a changed
head from a rollback: restart it, then repair. (A head that names an older
entry by its own hash is a rollback, which a server that starts can't notice.)

The same holds when entries fail their checks too, as in a log that was once
repaired, or whose first `secret` is gone. When the head names the wrong
checkpoint, a server looks for one among the newest 1,000 entries stored. It
passes over any that is older than the last good entry before it, because a
backup restored over a newer log leaves signed entries behind. So it can miss
the checkpoint when 1,000 entries or more are stored after it, or when the clock
of the server that wrote it was behind; it then uses the state as of the last
good entry. A repair writes after the newest entry stored, so it overwrites none
that the head leaves out.

realm does not refuse to start; otherwise anyone who can write the storage
could stop realm by changing one byte. Administrators in the config and
admin keys never depend on the log, so there is always a way in.

### The signing key

realm signs the log with an ECDSA P-256 key that it derives from `secret`
([The server secret](#the-server-secret)), so every replica holds the same
key. realm checks signatures itself, with the public key, so no request waits on
signing; it signs only when access changes. It signs through Go's
`crypto.Signer` (public key, sign), which a KMS key also offers. Entries,
and the config it records, name a key by its fingerprint: the first 16 hex
digits of the SHA-256 of its public key (PKIX DER). P-256 is the one algorithm every
KMS supports, hardware keys included, so phase 2's KMS keys are checked the
same way.

- realm ignores unsigned entries, entries whose signature fails, and
  entries signed by a key derived neither from `secret` nor from one of
  `fallbackSecrets`. `--dev` has no `auth` block, so it keeps no log.
- **Rotating it** is rotating `secret` ([Rotating](#rotating)). Since the
  newest checkpoint, `GET /v1/access` marks each entry a fallback key
  signed `unconfirmed`, and says the log is `awaitingConfirmation`. realm
  writes no periodic checkpoint meanwhile, since a checkpoint would adopt
  them, until an admin confirms them with `POST /v1/access/checkpoint`.

### Stored grants

A stored grant has a role and the fields of a grant in the config
(`emails`, `domains`, `githubOrgs`, `groups`, `paths`), and is checked the
same way: its paths are made canonical, and each of its groups must name a
provider of the running config that sends groups. Its role is `editor` or
`viewer`. The admin role comes only from the config, so an abused admin
session, or a leaked signing key, can grant at most editor and can never
take over keys and grants.

```text
GET    /v1/grants          stored and config grants (config grants read-only, "source": "config")
POST   /v1/grants          {"role": "editor", "groups": ["okta:release-engineers"], "paths": ["/prod/"]}
DELETE /v1/grants/<id>     remove
```

Each grant `GET` lists has a `role` and a `source`: `stored`, with its
`id`, `createdAt`, and `createdBy`, or `config`. `POST` answers `201` with
the stored grant, its values trimmed, and refuses (`400`) the admin role, a field a grant does
not have, an empty value, and a grant that names nobody. `DELETE` answers
`204`, or `404` for an `id` no stored grant has.

- **Who manages them:** only administrators, signed in or with an admin
  key. With auth off, `/v1/grants` answers `404`.
- **No editing:** remove a grant and add another, as with keys.
- **They add to the config's grants:** a user's role on a chamber is the
  highest that any matching grant gives. A user who matches only stored
  grants may sign in. A stored grant on a group reaches users already
  signed in when they next sign in, as a group granted in the config does
  (see [Groups](#groups)).
- **In the access log:** adding a grant is a `grantAdded` entry, removing
  one a `grantRemoved` entry, and checkpoints hold the grants
  (`state.grants`). Like keys, they are refused while the log fails its
  checks, and a repair keeps the grants of the last good entry.
- **Propagation:** a replica reads the log again for a signed-in user's
  request when it last read it more than 5 seconds ago, one request at a
  time (the others go on with what it read last, or wait for that read
  when it is 30 seconds old), and before signing anyone
  in, as it does for an unknown API key. So grants added and removed reach
  every replica within about 5 seconds of a request. A replica that has not
  read the log for 30 seconds, because storage fails, ignores stored grants,
  so users keep their config grants, until it reads the log again; after a
  failed read, it waits 5 seconds before the next.

The **Access page** (`/ui/_realm/access`: under `/_realm/`, which no
chamber's path can be) is for admins only. It lists:

- stored grants, which admins can add and remove
- the config's grants, read-only and marked as from the config
- the access log: who changed what, and when, config loads and their
  settings included, a page at a time. When the log fails its checks, the
  page says why, marks the entries ignored, and offers a repair (not for a
  rollback); every other page shows admins a banner, from
  `accessLogProblem` in `/v1/auth/me`. When entries a fallback key signed
  wait for confirmation, it marks them, with the key that signed each, and
  offers to confirm them.

It never shows key hashes.

### Upgrading

realm is not in production yet, so an install from before
[Secrets](#secrets) has no migration path: see
[Moving to it](#moving-to-it).

### Phase 2

Issue #253.

- **KMS signing keys:** Google Cloud KMS, AWS KMS, Azure Key Vault, and
  Vault Transit. The key never leaves the KMS, and each signature leaves a
  record in the KMS's audit log, as long as that log is on. Google Cloud KMS
  records signing only in Data Access audit logs, which are off by default,
  and Vault records nothing until an audit device is enabled.
- **A write-once copy of the log's newest hash,** outside realm's storage (a
  bucket with a locked retention policy, or S3 Object Lock in compliance
  mode). It catches a rollback even after every replica has restarted.
- **KMS keys in place of [`secret`](#secrets):** two of them, since a KMS
  key does one job. An AWS KMS P-256 key signs or agrees keys but never
  encrypts, and Google Cloud KMS key purposes and Vault Transit key types
  divide the same way. A P-256 key signs the log, and an encryption key
  encrypts realm's cookie keys, which realm makes and rotates itself. They
  are kept, encrypted, in the signed log, so whoever writes the storage
  can't put back an older one, such as one that leaked. The config then
  holds no secret at all.

Later, and not planned yet:

- chamber history in the signed log
- Google groups, read through its directory API
- administrators of a path

## Secrets

Status: **built**. It replaced `sessionSecret`, `signingKey`,
`previousSigningKeys`, `adoptUnsigned`, and `adminKey`. realm is not in
production yet, so it broke configs, API keys, access logs, and the name
history gives the admin key, rather than supporting old and new side by
side.

Before it, an install with sign-in needed up to three secrets that the
operator made for realm: `adminKey`, `sessionSecret`, and `signingKey`, a
multi-line PEM from `openssl genpkey`. Each provider's `clientSecret` comes
from the provider, and storage credentials come from the database or the
platform. This design changed how the config refers to those, and replaced
realm's own:

- **One secret per install.** A server holds one secret of realm's,
  `secret`, and derives from it a separate key for each purpose. The admin
  key stays with the automation that uses it, and the config lists only its
  hash.
- **No invented secrets.** Operators never make up a secret themselves.
  realm's CLI makes them, or any generator does, in a format realm checks.
- **Injected secrets.** The config holds references, never secret values,
  so it can be kept in version control and written by tools like Terraform.
  The platform puts each secret in realm's environment or in a file.
- **Signing always on.** With an `auth` block, the access log is always
  signed, so nobody who can only write the storage can add an API key.

### Settings

```json
"auth": {
  "secret": "${REALM_SECRET}",
  "adminKeyHashes": ["sha256:3efb6f962ef0d62f5d154466d42877ca464bed5a998252b475ecb6843c0e92da"],
  "externalURL": "https://realm.example.com",
  "access": { "admins": { "emails": ["owner@example.com"] } },
  "providers": [
    {
      "name": "google",
      "type": "oidc",
      "issuer": "https://accounts.google.com",
      "clientId": "1234.apps.googleusercontent.com",
      "clientSecret": "${file:/run/secrets/google_client_secret}"
    }
  ]
}
```

- **`secret`**: realm's one secret, `realm_secret_` followed by 64 letters
  and digits. Required in an `auth` block. It must be a reference
  ([below](#supplying-secrets)): realm refuses to start with a secret
  written into the config.
- **`fallbackSecrets`**: secrets whose keys realm still accepts in the
  access log, for [rotation](#rotating). realm never signs with them, and
  never opens a cookie with them. References only, like `secret`.
- **`adminKeyHashes`**: the hash of each admin key, `sha256:` followed by 64
  hex digits. A hash is not a secret, so it may be written into the config,
  or be a reference.
- **`clientSecret`**: as before, except that it, too, must be a reference.
- **Storage credentials**: a Postgres `url` that holds a password, and
  etcd's `password`, must be references too (see
  [Supplying secrets](#supplying-secrets)).

The block needs `secret`, plus providers, admin key hashes, or both. With
no providers, `externalURL` and `access` are not needed:

```json
"auth": { "secret": "${REALM_SECRET}", "adminKeyHashes": ["sha256:…"] }
```

### Formats

Every credential realm accepts starts with `realm_` and its kind. A leaked
one is easy to find with a pattern, and realm can tell the kinds apart:

| Kind | Format | Made by |
|---|---|---|
| Server secret | `realm_secret_`, then 64 of `A–Z`, `a–z`, `0–9` | the operator, with `realm generate secret` or any generator |
| Admin key | `realm_admin_`, then 64 of `A–Z`, `a–z`, `0–9` | the operator, with `realm generate admin-key` or any generator |
| API key | `realm_key_<id>_<secret>`: an id of 16 hex digits, and 64 hex digits | realm, when an admin creates the key |

realm refuses any value of the wrong kind, length, or characters. That
catches a passphrase, a value cut short, and a secret wired into the wrong
variable. It cannot prove that a value is random, and does not try:
whoever sets realm's secrets controls its config anyway, so the format
only needs to stop accidents. 64 random characters hold at least 256 bits,
whether they are hex digits (`openssl rand -hex 32`) or letters and digits
(a password generator with symbols turned off).

The formats have no checksum. GitHub's tokens carry one so that GitHub's
scanners can confirm a leaked token offline, across all of GitHub, and a
self-hosted realm has no such scanners. A checksum would also make every
tool that generates realm's secrets implement it. The prefix and the fixed
length already give scanners an exact pattern:
`realm_(secret|admin)_[A-Za-z0-9]{64}` and
`realm_key_[0-9a-f]{16}_[0-9a-f]{64}`.

### The server secret

realm derives each key it needs from `secret` with HKDF-SHA256 (RFC 5869),
under a label of its own, so no key serves two purposes:

- `realm cookie key v1`: 32 bytes, the AES-256-GCM key of session and
  sign-in cookies. It replaced `sessionSecret`.
- `realm access log signing key v1`: 40 bytes, reduced to an ECDSA P-256
  private key as FIPS 186-5 (A.2.1) does with extra random bits. It
  replaced `signingKey`, and its fingerprint is computed as that key's was,
  from its public key.

Every replica derives the same keys from the same secret, so replicas need
to share nothing else. realm never writes the secret, or a key derived from
it, to storage or to a log. `--dev` has no `auth` block, so it needs no
secret.

The secret should never leave the servers. If a request presents it as a
bearer token, realm refuses the request and logs an error saying that the
secret has leaked and must be rotated.

### Admin keys

The config lists the SHA-256 hash of each admin key, never the key:

- The key stays with the automation that uses it, so no server can leak it.
- The config holds no admin credential, so it can be kept in version
  control and reviewed, as [Hardening storage](#hardening-storage) advises.
- Listing several hashes lets the key be rotated without an outage.

An admin key is presented as a bearer token. realm refuses a token
that is not `realm_admin_` followed by 64 letters and digits before hashing
it, and compares the hash with each listed one in constant time. One round
of SHA-256 is enough for a key of 256 random bits. It would not be enough
for a password, but the format refuses passwords.

History names the admin key a change was made with, as
`key:admin (<fingerprint>)`, just as it names an API key
`key:<name> (<id>)`. The fingerprint is the one the log's config entries
record for the key's hash. The `key:admin` it replaced couldn't say which
key it was, which matters once there can be several.

### Supplying secrets

A value in the config may be a reference, which realm resolves once, at
startup:

- `${NAME}`, or `$NAME`: the environment variable `NAME`.
- `${file:/path}`: the contents of the file at that absolute path, with
  surrounding whitespace trimmed. This is for platforms that mount secrets
  as files: Kubernetes secret volumes, Docker and Compose secrets, systemd
  credentials, and Vault Agent.

References work in:

- `auth`: `secret`, `fallbackSecrets`, `adminKeyHashes`, and a provider's
  `clientSecret`
- storage: Postgres's `url`, and etcd's `password`
- a webhook: `url`, `secret`, and `fallbackSecrets`
- the CLI: `client.token`

The server refuses to start if a reference names an unset
or empty variable, or a file it cannot read. The error names the
reference, never the value. The CLI is lenient: an unset variable in
`client.token` means no token, so `realm client` still works
against a server without auth.

**Storage credentials.** Buckets (`s3`, `gcs`) authenticate as the
platform identity realm runs as, so their config holds no secret. A
Postgres password goes in `url`. Either make the whole `url` a reference (`"url": "${REALM_POSTGRES_URL}"`), or
leave the password out of it and let the driver read `PGPASSWORD` or a
passfile (`PGPASSFILE`). realm refuses to start with a `url` written into
the config that holds a password, in its user info or as a `password` or
`sslpassword` keyword. etcd's `password` must be a reference, like
`secret`.

Prefer files where the platform offers them. Environment variables are
easier to wire, but child processes inherit them, and tools often show them
(`docker inspect`, crash reports). A file is read once, and only realm's
user needs to be able to read it.

**Where a secret lives.** A secret manager holds each secret, and is the
one place it lives in full. Infrastructure code creates the secret's slot
and lets realm's identity read it. The platform puts the secret in realm's
environment or in a file, and the config references it.

**Making secrets:**

```bash
realm generate secret       # prints realm_secret_…
realm generate admin-key    # prints realm_admin_…, and its sha256: hash
```

Without realm installed:

```bash
echo "realm_secret_$(openssl rand -hex 32)"
key="realm_admin_$(openssl rand -hex 32)"
printf '%s' "$key" | shasum -a 256 | cut -d' ' -f1   # the hash, after sha256:
```

**With Terraform** (1.11 or later), make each secret an ephemeral value and
store it through a write-only argument, so it never reaches Terraform's
state or plan:

```hcl
ephemeral "random_password" "realm_secret" {
  length  = 64
  special = false
}

resource "aws_secretsmanager_secret" "realm_secret" {
  name = "realm/secret"
}

resource "aws_secretsmanager_secret_version" "realm_secret" {
  secret_id                = aws_secretsmanager_secret.realm_secret.id
  secret_string_wo         = "realm_secret_${ephemeral.random_password.realm_secret.result}"
  secret_string_wo_version = 1
}
```

- Other secret managers work the same way where their Terraform resources
  take write-only values, as Azure Key Vault's and SSM Parameter Store's do
  (`value_wo`).
- An admin key is made the same way, with `realm_admin_`. Its hash,
  `"sha256:${sha256(local.admin_key)}"`, is ephemeral too, because it is
  computed from an ephemeral value. Store the hash in a second slot and
  reference it in `adminKeyHashes`, or make the key outside Terraform and
  write its hash into the config.
- The key and its hash then sit in two slots, each written through its
  own `_wo_version`. An ephemeral value is new on every run, and a
  write-only argument is written only when its version changes, so bump
  both versions in the same run, or the stored key and hash stop matching.
- To rotate, make the new secret in a new slot, so that both exist while
  servers move over.
- Terraform's `random_password` resource, unlike the ephemeral one, keeps
  its value in state as plain text. Use it only if the state is protected
  as well as the secret.

### Rotating

**The secret.** Rotating `secret` changes every key derived from it.
Servers encrypt and open cookies with `secret` alone, so a rotation signs
everyone out, as changing `sessionSecret` did. `fallbackSecrets`
serve the access log alone: realm accepts the entries their keys signed,
but never signs with them, and adopts what they signed only once an admin
confirms it. Servers move to a new secret one at a time:

1. On every server, add the new secret to `fallbackSecrets`, so that every
   server accepts the entries the new secret's key will sign.
2. On every server, make the new secret `secret`, and move the old one to
   `fallbackSecrets`. Users sign in again; while servers move over, some
   may have to more than once.
3. Once every server runs step 2's config, an admin confirms the entries
   the old key signed since the newest checkpoint: on the Access page,
   which lists them with the key that signed each, or with
   `POST /v1/access/checkpoint`. realm writes a checkpoint signed with the
   new key, adopting them. Then remove the old secret.

A server never writes that checkpoint by itself, as it did on starting
with `previousSigningKeys`. A checkpoint re-signs everything it
covers, so after it, an entry forged with the old key can't be told from a
real one: someone has to look first. If the old secret is removed before
an admin confirms, the entries it signed fail their checks, and a repair
discards them.

**After a leak.** Whoever holds the old secret can forge anyone's session,
an admin's included, and through it create API keys and stored grants, and
change chambers. They can also sign entries of their own and write them to
the storage, if they can write it. So:

1. On every server, in one step, make the new secret `secret`, and list the
   old one in `fallbackSecrets`. Forged sessions stop working on each
   server as it restarts, and everyone signs in again. A server still on
   the old config rejects the entries the new key signs until it restarts,
   so restart them all together.
2. On the Access page, review the entries the old key signed, and the API
   keys and stored grants as they stand, since a checkpoint the old key
   signed could be forged too. Revoke the keys and remove the grants you
   don't recognize, and look through chamber history for changes you don't
   recognize.
3. Confirm the entries, as in step 3 above, and remove the old secret.

To trust nothing the old key signed, leave it out of `fallbackSecrets` in
step 1 instead. Every entry then fails its checks, and a repair leaves the
log with no API keys and no stored grants (see
[Moving to it](#moving-to-it) for keeping a way in).

**Admin keys.** Add the new key's hash to `adminKeyHashes`, move
automation to the new key, then remove the old hash. Each step is a config
change on every server.

### Signing always on

With an `auth` block, realm always has a signing key, so the parts of the
design that existed for unsigned logs went:

- the unsigned mode, and its startup warning
- `adoptUnsigned`
- the import of `/_realm/keys/`, and the copy kept current for older
  servers
- `previousSigningKeys`, which `fallbackSecrets` replaces
- the `409` that `/v1/grants` answers without a signing key, and the stored
  grants realm ignores without one: with auth on, stored grants always work
- the checkpoint a server writes by itself when it starts with entries a
  previous key signed. An admin confirms them instead, with the Access
  page or `POST /v1/access/checkpoint` (admins only), which answers `409`
  when no entry since the newest checkpoint was signed by a fallback key
  ([Rotating](#rotating))

A config entry of the access log records a fingerprint of each admin key
hash (`adminKeys`), and of the signing keys derived from `secret` and
`fallbackSecrets` (`signingKey`, `fallbackSigningKeys`). It never holds a
secret.

### Moving to it

realm is not in production yet, so there is no migration path:

- Replace `sessionSecret` and `signingKey` with `secret`, and `adminKey`
  with `adminKeyHashes`. Everyone signs in again.
- API keys in the old format (`realm_<id>_<secret>`) stop working. No
  entry of an existing access log passes its checks under the new signing
  key, so an admin repairs the log (the Access page, or
  `POST /v1/access/repair`). The repair leaves it with no API keys and no
  stored grants, and the admin makes them again.
- Users whose only role comes from a stored grant lose it with the
  repair. That is common with Google, which sends no groups. Before
  repairing, make sure the config grants someone the admin role or lists
  an admin key hash: admins in the config never depend on the log, so
  there is always a way in.

### What changes in what it defends against

[What it defends against](#what-it-defends-against) still holds, with
signing always on. In addition:

- Whoever holds `secret` can forge sessions and log entries, as whoever
  held `sessionSecret` and `signingKey` could. Keep it in a secret
  manager that only realm's identity can read.
- One secret ties the cookie key to the signing key: rotating one rotates
  both, and every rotation signs everyone out. The same servers hold both,
  from the same secret manager, so a leak of one is almost always a leak
  of both.
- A fallback secret never opens a cookie, so a leaked secret stops giving
  sessions on each server as soon as it is replaced there. What it signed
  in the log is adopted only after an admin has reviewed it.
- The formats stop accidents, not someone choosing a weak secret on
  purpose. That person controls the config anyway.

### Alternatives considered

- **realm makes its secret at first start and keeps it in storage.** Whoever
  can read the storage could forge sessions, and whoever can write it could
  replace the signing key, which exists to stop exactly them. A KMS makes
  this safe: see [Phase 2](#phase-2).
- **Deriving the admin key from `secret`.** The admin key could then be
  made only where the secret is, and could not be rotated without
  rotating the secret.
- **Deriving the cookie key from the PEM signing key.** It keeps the
  PEM, and stops working once the signing key moves into a KMS, which never
  lets it out.
- **Checksums:** see [Formats](#formats).

## Not yet built

- `realm login` for people using the CLI (OIDC device flow); the CLI uses keys.
- Administrators of a path, who would manage the keys scoped beneath it.
- Key expiry and last-used timestamps.
- For delegate keys: limiting whom a key may name (say, `*@tenant.example`),
  requiring the header on every write of a key, verified assertions (a
  signed token from the platform's identity provider, recorded beside
  `onBehalfOf` rather than changing what it means), filtering history by
  the user named, and recording the user in each write's access log line
  (whether in full or as a hash is open: logs are often kept longer, and
  seen more widely, than history).
