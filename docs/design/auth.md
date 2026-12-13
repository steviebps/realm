# Authentication and access

realm has two kinds of callers, and each authenticates differently:

| Caller | Credential | Can do |
|---|---|---|
| Applications (SDKs, browsers), automation, the CLI | **API key**, sent as `Authorization: Bearer realm_…` | `evaluate`, `read`, or `write` chambers at or beneath the key's **path**; with the **catalog** capability, also label catalog values |
| Headless installs and provisioning | the **admin key** declared in the config, sent the same way | everything an admin may do, including managing API keys |
| People using the UI | **Sign-in** with an OIDC provider or GitHub, kept in a session cookie | depends on their **role**: viewer, editor, or admin, on every chamber or on the chambers beneath some **paths** |

Authentication is **off unless the server config has an `auth` block**. Without
it the server is open to anyone who can reach it (it logs a warning at
startup), which keeps `realm server --dev` and existing installs working.

The code lives in `auth/` (keys, sessions, providers, roles) and
`http/auth.go` (middleware, `/v1/auth/me`, `/v1/keys`).

## Configuration

```json
{
  "server": {
    "storage": "s3",
    "options": { "bucket": "my-realm" },
    "auth": {
      "adminKey": "${REALM_ADMIN_KEY}",
      "externalURL": "https://realm.example.com",
      "sessionSecret": "${REALM_SESSION_SECRET}",
      "sessionTTL": "12h",
      "githubOrgsTTL": "1h",
      "access": {
        "admins":  { "emails": ["owner@example.com"] },
        "editors": [
          { "githubOrgs": ["example-org"] },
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

- **`adminKey`**: optional; see [The admin key](#the-admin-key).
- **`externalURL`**: the address users reach realm at. Sign-in callbacks are
  `<externalURL>/v1/auth/callback/<provider name>`; register that URL with each
  provider. When it is `https`, cookies are marked `Secure` and named with the
  `__Host-` prefix (`__Host-realm_session`), so a site on a sibling subdomain
  cannot plant one.
- **`sessionSecret`**: at least 32 characters, for example
  `openssl rand -hex 32`. It encrypts session cookies, so every replica must
  share it. Changing it signs everyone out.
- **Secrets** (`adminKey`, `sessionSecret`, `clientSecret`) may reference environment
  variables as `${NAME}`. This keeps them out of the config file and works
  with Docker and Kubernetes secrets. Only a reference that is the whole value
  expands, so a literal secret containing `$` is used as written.

The block needs `providers`, an `adminKey`, or both. With no providers nobody
can sign in, only API keys authenticate, and `externalURL`, `sessionSecret`,
and `access` are not needed:

```json
"auth": { "adminKey": "${REALM_ADMIN_KEY}" }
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
- **`github`**: GitHub OAuth apps. GitHub is not OIDC, so realm reads the
  user's verified primary email and organization memberships from the GitHub
  API. It requests the scopes `read:user user:email read:org`. GitHub accepts
  any verified email and never re-checks it, so a GitHub primary email shows
  only that the user once controlled the address. It cannot be
  `authoritativeDomains` for a domain or have `hostedDomains`.

Both use the authorization-code flow with PKCE, a `state` value bound to a
short-lived encrypted cookie, and (for OIDC) a nonce.

### Roles

| Role | May |
|---|---|
| `viewer` | read chambers and their history, and (as a viewer of every chamber) the catalog |
| `editor` | also create, change, delete, and restore chambers |
| `admin` | also manage API keys and the attribute catalog (only on every chamber) |

A grant matches a user by verified **email**, email **domain**, or **GitHub
organization** (GitHub sign-ins only). Each role takes one grant or a list of
them. A user's role on a chamber is the highest role among the grants that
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

- **Admin grants cannot have `paths`.** Administrators manage API keys and
  the attribute catalog, which belong to the whole realm. The server refuses
  to start with such a grant; give the editor role on the paths instead.
- **Paths are checked when the server starts,** as a key's path is checked
  when the key is created: realm adds missing slashes and drops empty and `.`
  segments (`prod//tenants` is `/prod/tenants/`), and refuses `..` and the
  reserved `/_realm/` prefix. It also refuses an empty path and an empty
  list, which might mean every chamber or none: leave `paths` out to cover
  every chamber, or write `"/"`. As everywhere in the config, it refuses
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
working. Organization grants are unaffected.

The session stores who signed in and through which provider, not their
roles. Roles are recomputed from the config on every request, so removing
someone's grant, or changing its paths, and restarting the server takes
effect immediately. So does removing a provider (its sessions end) or adding
`hostedDomains` to one (its sessions from other domains end).

**GitHub organization memberships** are read once, at sign-in, and stored in
the session. They are trusted for `githubOrgsTTL` (default `1h`). After that,
a user who owes any of their roles, on any path, to an organization grant
must sign in again, which reads their memberships afresh, so someone removed
from an organization loses access within that time. A user whose email and
domain grants give them the same roles keeps their session. After upgrading,
sessions issued before this check existed count as stale.

The first administrator is whoever you list under `access.admins`. Installs
without sign-in start from the admin key instead.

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

Each level includes the ones before it, but `read` and `write` keys (and the
admin key) are secrets: the evaluate endpoint refuses them on requests from a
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
the admin key. Whatever its path, such a key may set and remove the labels
of the values it names (`PATCH /v1/catalog/<attribute>`). It cannot read
the catalog unless it is scoped to `/`, so it is answered with the labels of
those values only, and it cannot replace or remove a whole attribute, whose
other labels it may not see. `evaluate` keys are public, so they cannot have the capability.

Tokens look like `realm_<id>_<secret>`. realm stores only a SHA-256 hash of
the secret, under the reserved `/_realm/keys/` prefix, and shows the token
once, when the key is created.

Admins (signed-in admins, or the admin key) manage keys in the UI ("API keys"
in the header) or with the API:

```text
GET    /v1/keys           list keys (no secrets)
POST   /v1/keys           {"name": "checkout", "access": "read", "path": "/prod/"}
                          (add "catalog": true to let the key label catalog values)
                          (a write key may add "delegate": true: see Delegate keys)
DELETE /v1/keys/<id>      revoke
```

`realm client keys create|list|revoke` calls the same API, so a script holding
the admin key can provision keys:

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

`adminKey` declares one key with the administrator role, so a server without
sign-in still has a first credential, and automation can manage keys without
a person. It is presented as a bearer token like any API key and may do
anything an admin user may: read and change every chamber, edit the catalog,
and create and revoke API keys. Keys it creates are ordinary stored keys
(`evaluate`, `read`, or `write`); there is no way to store another admin key,
so rotating the admin key revokes all administrator access by key.

It is never written to storage: at startup the server hashes it and compares
presented tokens against that hash in constant time. It must be at least 32
characters (`openssl rand -hex 32`). A `${NAME}` reference to an unset
variable is an error, so a missing secret cannot silently switch the admin key
off. To rotate or revoke it, change the value and restart every replica.
History records its changes as `key:admin`.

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
| `GET /v1/auth/me` | none | `{authEnabled, user, canEdit, isAdmin, providers}`; the UI starts here. `canEdit` says whether the caller may change every chamber; a signed-in user's `user.role` is their role on every chamber, and `user.paths` (`[{path, role}]`, sorted by path) their higher roles beneath paths |
| `GET /v1/auth/login/<provider>?returnTo=/ui/…` | none | starts sign-in (`returnTo` must be a path under `/ui/`) |
| `GET /v1/auth/callback/<provider>` | none | finishes sign-in, sets the session cookie |
| `POST /v1/auth/logout` | none | clears the session cookie |
| `/v1/chambers/…`, `/v1/history/…` | key or session | read: `CanRead(path)` (`?inherit=layers` too: the lineage of a chamber is the reader's), write: `CanWrite(path)`; for users, by their role on the path (`RoleAt`). A write may send `X-Realm-On-Behalf-Of` only from a delegate key (`CanNameUser`; the name is checked by `ParseNamedUser`) |
| `POST /v1/evaluate/…` | key or session | `CanEvaluate(path)`: any key covering the path, any signed-in user who may read it; only evaluate keys when the request has an `Origin` header; CORS-enabled for bearer tokens |
| `/v1/catalog…` | key or session | read: `CanReadCatalog()`, so a signed-in user who may read every chamber, or a `read`/`write` key scoped to `/`; `PATCH`: `CanLabelCatalog()`, an admin or a key with the catalog capability; replace and delete: admin |
| `/v1/keys…` | admin session or the admin key | key management |
| `/ui/` | none | static assets; the app shows the sign-in screen |

Routes are private by default: only `/healthz`, `/ui/`, and `/v1/auth/` are
reachable without credentials (`publicPaths` in `http/auth.go`), so a new
route needs no opt-in to be protected. Requests with no credentials get `401`. Requests with credentials that lack
permission get `403`. When auth is on, history records the authenticated
identity (an email, `key:<name> (<key id>)`, or `key:admin`) and ignores the self-reported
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
- **Organization removal** takes effect within `githubOrgsTTL`, not
  immediately, because memberships are cached in the session.
- **Replicas.** Sessions work on any replica that shares `sessionSecret`. Key
  verification caches keys for up to 30 seconds per process. With the
  `postgres` or `etcd` backend, writes (concurrency checks, history, catalog, key
  creation) are checked in the database, so any number of replicas is safe;
  with other backends they are serialized per process (and, with `file`, across
  processes on one machine through a lock file), so run one replica.

### Hardening storage

realm trusts its storage. Whoever can write to it can do what an
administrator can, without signing in: add an API key under `/_realm/keys/`
(realm accepts any key whose hash it finds there), change chambers directly,
and rewrite their history. Treat write access to the storage as admin access
to realm, and limit and watch it:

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
- **Keep secrets out of reach.** `sessionSecret` forges any user's session,
  and `adminKey` is an administrator. Keep them, and each provider's
  `clientSecret`, in a secret manager, reference them as `${NAME}`, and let
  only realm's identity read them.
- **Review the config.** Whoever can change the config chooses the
  administrators. Keep it in version control, and change it through review.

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
