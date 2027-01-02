# Authentication

> [!WARNING]
> If the server config has no `auth` block, all users that can connect to the
> server can read and change all flags.

There are three ways in:

- **Sign-in** for the web UI, with any OIDC provider or GitHub. Each user gets
  one of three [roles](#roles), on every chamber or only beneath some paths, so
  support can edit the tenant chambers while engineers edit everything.
- **API keys** for applications and automation, of three
  [kinds](#kinds-of-api-key).
- **An admin key** for headless installs and automation. It can do everything an
  `admin` user can, including making and revoking API keys.

## Turn it on

1. Make a server secret and an admin key. Keep the admin key for the automation
   that uses it, and give the server the secret and the key's hash as
   environment variables:

   ```bash
   export REALM_SECRET=$(realm generate secret)
   { read -r REALM_ADMIN_KEY; read -r REALM_ADMIN_KEY_HASH; } < <(realm generate admin-key)
   export REALM_ADMIN_KEY_HASH
   ```

2. Refer to them under `server` in the config, and start the server:

   ```json
   "auth": {
     "secret": "${REALM_SECRET}",
     "adminKeyHashes": ["${REALM_ADMIN_KEY_HASH}"]
   }
   ```

   Every replica needs the same secret. realm refuses to start with a secret
   written into its config; one can also come from a file, as `${file:/path}`.
   For Terraform and secret managers, refer to
   [Supplying secrets](../design/auth.md#supplying-secrets).

3. To let people use the web UI, add [sign-in](#sign-in). The admin key is then
   optional. Without sign-in, nobody can use the web UI and only API keys work,
   which suits a server that only serves SDKs.

To change the admin key, change its hash and restart the server. To change the
secret, refer to [Rotating](../design/auth.md#rotating).

## Make an API key

Administrators who sign in make keys in the web UI (**API keys** in the side
menu). Without the UI, use the admin key with `realm client keys`, which calls
the running server:

```bash
REALM_TOKEN=$REALM_ADMIN_KEY realm client keys create --name checkout --access read --path /prod/
```

Copy the token from the output: realm shows it one time only, and keeps only a
hash of it. The other key commands are:

```bash
realm client keys list
realm client keys revoke <id>
```

The server accepts a new key immediately. With several replicas, the others
stop accepting a revoked key in 30 seconds or less, unless
[the access log is damaged](#when-the-access-log-is-damaged). A stream the key
already opened can go on for up to [25 minutes](production.md#streams).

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

## Kinds of API key

A key gives access to its path and to all chambers below it.

| Access | For | Can |
|---|---|---|
| `evaluate` | Browsers | Only evaluate flags, so you can put it in front-end code. It gets the value of every flag its chambers hold or inherit, so keep server-only flags in a chamber that browser apps do not inherit from (refer to [Evaluate keys](../design/evaluation.md#evaluate-keys)). |
| `read` | Server SDKs | Read chambers. Keep it secret. |
| `write` | Automation | Also change chambers. Keep it secret. |

The evaluation endpoint refuses `read`, `write`, and admin keys, with 403, on
requests with an `Origin` header, which browsers send. A `read` or `write` key
made with `--catalog` may also label values in the attribute catalog, so
automation can name the tenants or locations it creates.

## Roles

| Role | Can |
|---|---|
| `viewer` | Read chambers and their history, and, when not limited to `paths`, the attribute catalog. |
| `editor` | Also create, change, delete, and restore chambers. |
| `admin` | Also manage API keys, stored grants, and the attribute catalog, and read and repair the access log. Admin grants cannot be limited to `paths`. |

## Sign-in

Sign-in needs three settings under `auth`:

- `providers`: OIDC issuers or GitHub, each with a client ID and secret.
- `externalURL`: the server's address, whose
  `/v1/auth/callback/<provider name>` you register with each provider.
- `access`: grants, which give roles by email, email domain, GitHub
  organization, or group (an OIDC provider's groups claim, or GitHub teams). A
  user who matches no grant cannot sign in.

[Configuration](../design/auth.md#configuration) has an example with all three,
and [Groups](../design/auth.md#groups) says where each provider keeps them.

Admins may also store grants of the `editor` and `viewer` roles, which add to
the config's, on the UI's Access page or with `POST /v1/grants` (and remove
them with `DELETE /v1/grants/<id>`); `GET /v1/grants` lists them with the
config's. Refer to [Stored grants](../design/auth.md#stored-grants).

## The access log

realm records every access change (a key created or revoked, a grant stored or
removed, a config loaded) in a log that it signs with a key derived from the
server secret. Its API keys and stored grants are what the log says, so someone
who can write realm's storage but doesn't hold the secret cannot add an API
key. Admins read the log on the UI's Access page (**Access**, in the side menu),
or with `GET /v1/access`. Both show the newest entries first, a page at a time.
For the page after, choose **Older entries**, or add `?before=<seq>`, with the
lowest `seq` of the page before. Refer to
[The access log](../design/auth.md#the-access-log).

> [!WARNING]
> Someone who can write realm's storage can make a revoked API key or a removed
> grant work again, or change what old entries of the log say, and realm does not
> always notice. Let only realm write its storage. Refer to
> [Hardening storage](../design/auth.md#hardening-storage).

### When the access log is damaged

When a server reads a damaged entry, as it can when it starts, admins see a
banner, and the server ignores that entry and every later one. Keys that they
revoked and grants that they removed work again, and keys and grants that they
added stop working. That server refuses access changes until you repair the log
on the Access page. Other servers may still accept changes, but the repair
discards those too.

Repairing the log gives every server the same keys and grants. Right after a
repair, review every API key and stored grant: revoke or remove again those that
should not work, and make again those that are missing.

### When an older log was put back

When someone puts an older copy of the log in storage, a server that had read
the newer one shows admins a banner that says to restart it, and there is
nothing to repair. That server keeps the newer keys and grants only until it
restarts, so save them first:

1. From a server that shows this banner, save the lists that `GET /v1/keys` and
   `GET /v1/grants` return.
2. If you can, put the newer log back in storage.
3. Restart every server.
4. Compare the API keys and stored grants with the lists that you saved. Revoke
   or remove those that are not in the lists, and make again those that are
   missing.
