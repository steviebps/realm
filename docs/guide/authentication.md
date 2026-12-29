# Authentication

> [!WARNING]
> If the server config has no `auth` block, all users that can connect to the
> server can read and change all flags.

Authentication has three parts:

- **Sign-in** for the web UI, with any OIDC provider or GitHub. Each user gets
  the role `viewer`, `editor`, or `admin`. A grant can give a role only on the
  chambers beneath some paths, so support can edit the tenant chambers while
  engineers edit everything.
- **API keys** for applications and automation. An `evaluate` key is for
  browsers: it can only evaluate flags, so you can put it in front-end code. It
  gets the value of every flag its chambers hold or inherit, so keep
  server-only flags in a chamber that browser apps do not inherit from (refer to
  [Evaluate keys](../design/evaluation.md#evaluate-keys)). A `read` key is
  for server SDKs. A `write` key is for automation. Keep `read` and `write`
  keys secret: the evaluation endpoint refuses them, like the admin
  key, with 403 on requests with an `Origin` header, which browsers send.
  A key gives access to its path and to all chambers below it. A `read` or
  `write` key made with `--catalog` may also label values in the attribute
  catalog, so automation can name the tenants or locations it creates.
- **An admin key**, whose hash the server config lists, for headless
  installs and automation. It can do everything an `admin` user can, including making and
  revoking API keys.

To turn authentication on, add an `auth` block to the server settings with
a server `secret`, and sign-in, an admin key, or both. Without sign-in,
nobody can use the web UI and only API keys work, which suits a container
that only serves SDKs.

realm makes its secrets, and the config refers to them, never holding them:
realm refuses to start with a secret written into it. Keep each in a secret
manager, and let the platform put it in realm's environment (`${NAME}`) or
in a file (`${file:/path}`):

```bash
realm generate secret      # realm_secret_…, which every server shares
realm generate admin-key   # realm_admin_…, then its sha256: hash
```

```json
"auth": {
  "secret": "${REALM_SECRET}",
  "adminKeyHashes": ["sha256:…"]
}
```

realm derives from `secret` the key of its cookies, and the key that signs
its access log. realm records every access change (a key created or
revoked, a grant stored or removed, a config loaded) in that log, and its
API keys and stored grants are what the log says, so someone who can write
realm's storage but doesn't hold the secret cannot add an API key. The
config lists only each admin key's hash. Admins read the log on the UI's
Access page (Access, in the user menu), or with `GET /v1/access`. To rotate
the secret, refer to [Rotating](../design/auth.md#rotating); for
Terraform and secret managers, to
[Supplying secrets](../design/auth.md#supplying-secrets).

| Role | Can |
|---|---|
| `viewer` | Read chambers and their history. |
| `editor` | Also create, change, delete, and restore chambers. |
| `admin` | Also manage API keys, stored grants, and the attribute catalog, and read the access log. Admin grants cannot be limited to `paths`. |

Sign-in needs `providers` (OIDC issuers or GitHub, each with a client ID and
secret), an `externalURL` whose `/v1/auth/callback/<provider name>` you
register with each provider, and `access`, whose grants give roles by
email, email domain, GitHub organization, or group (an OIDC provider's
groups claim, or GitHub teams). Admins may also store grants of the `editor` and
`viewer` roles, which add to the config's, with `POST /v1/grants` (and
remove them with `DELETE /v1/grants/<id>`), or on the UI's Access page;
`GET /v1/grants` lists them with the config's. A user who matches no grant cannot sign in. Refer to
[docs/design/auth.md](../design/auth.md#configuration),
[Groups](../design/auth.md#groups), and
[Stored grants](../design/auth.md#stored-grants).

## Make the first API key

Administrators who sign in manage keys in the web UI (**API keys** in the
header menu). Without the UI, use the admin key:

1. Make a server secret and an admin key. Keep the key for the automation
   that uses it, and give the secret and the key's hash to the server as
   environment variables:

   ```bash
   export REALM_SECRET=$(realm generate secret)
   { read -r REALM_ADMIN_KEY; read -r REALM_ADMIN_KEY_HASH; } < <(realm generate admin-key)
   export REALM_ADMIN_KEY_HASH
   ```

2. Refer to them in the server config, and start the server:

   ```json
   "auth": {
     "secret": "${REALM_SECRET}",
     "adminKeyHashes": ["${REALM_ADMIN_KEY_HASH}"]
   }
   ```

3. Make a key with `realm client keys`, which calls the running server:

   ```bash
   REALM_TOKEN=$REALM_ADMIN_KEY realm client keys create --name checkout --access read --path /prod/
   ```

4. Copy the token from the output. realm shows the token one time only and
   keeps only a hash of it.

Other key commands:

```bash
realm client keys list
realm client keys revoke <id>
```

The server accepts a new key immediately. With several replicas, the others
stop accepting a revoked key in 30 seconds or less.

The admin key is not stored: realm keeps a hash of it in memory. To change it,
change the variable and restart the server.

## Use an API key

The SDK and the CLI send the key as a bearer token
(`Authorization: Bearer realm_…`).

- **SDK:** set `Token` in `client.HttpClientConfig`.
- **CLI:** realm uses the first value it finds: `--token`, then `$REALM_TOKEN`,
  then `client.token` in the config file.

```bash
export REALM_ADDRESS=https://realm.example.com
export REALM_TOKEN=realm_…
realm client get /prod/checkout/
```
