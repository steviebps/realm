# auth

What a change in `auth/` needs beyond the root `CLAUDE.md`. Paths here are
relative to `auth/` unless they start at the repository's root. The design
is `docs/design/auth.md`.

## What is here

- API keys and stored grants (`grants.go`), the signed access log that keeps
  them (`accesslog.go`) and its signing key (`signing.go`), the credential
  formats and what realm derives from `auth.secret` (`secrets.go`), sessions,
  OIDC / GitHub providers, roles
- `authtest/` is a fake OIDC issuer, and known secrets, for tests

## Domain vocabulary

- **Principal** (`auth/`) — the caller of a request: an API key (`Access`
  evaluate/read/write, `Path` scope, `Catalog`: may label catalog values,
  `Delegate`: may name the user a chamber write is for, as only delegate
  keys, or anyone with auth off, may; `auth.ParseNamedUser` checks the
  name), the config's admin key (`KindAdminKey`, `RoleAdmin`), a
  signed-in user (`Role` on every chamber, plus the higher roles of
  `Paths`; `RoleAt(path)` combines them; matched by email, domain, GitHub
  organization, or group, the last two read at sign-in, kept in the
  session (only the groups some grant names), and trusted for
  `groupsTTL`), or `auth.Anonymous`
  when the server has no `auth` config. Handlers read it with
  `auth.FromContext(ctx)` and check `CanEvaluate(path)` / `CanRead(path)` /
  `CanWrite(path)` / `CanReadCatalog()` / `CanLabelCatalog()` /
  `CanNameUser()` / `IsAdmin()`;
  whoever may read a chamber may read its lineage (`?inherit=layers`),
  parents included. Keys are kept, hashed, in the signed access log (`AccessLog`,
  `auth/accesslog.go`: entries at `/_realm/access/<seq>/`, each holding the
  hash of the one before and a signature from `auth/signing.go`; a server
  starts from the newest checkpoint, and ignores every entry from the
  first that fails its checks, refusing access changes
  (`ErrAccessChangesRefused`) until a repair; entries a fallback secret's
  key signed wait for an admin's `Confirm`); sessions are encrypted
  cookies; roles are recomputed on every request from the config and the
  stored grants (`Config.rolesFor`: each role in `AccessConfig` takes one
  `Grant` or a list, and a grant's `Paths` limit it; its `Groups`, checked
  by `grantGroups` at startup and when a grant is stored, match only the
  sign-ins of the provider they name; stored grants, `GrantStore` in
  `auth/grants.go`, count only with a signing key, from a view of the log
  read again for a request when older than 5 seconds, and not at all once
  it is 30 seconds old). The UI works out each chamber's
  controls from `/v1/auth/me` in `http/realm-ui/src/utils/access.ts`.
