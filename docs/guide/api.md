# CLI and HTTP API

You can change flags in three ways:

- **Web UI** at `/ui/`. Edit targeting and rollouts, examine a diff before you
  save, and restore an earlier version from the history.
- **CLI** with `realm client`.
- **HTTP API** at `/v1/chambers/<path>`.

<picture>
  <source media="(prefers-color-scheme: dark)" srcset="../assets/ui-editor-dark.webp">
  <img alt="The flag editor in the realm web UI, open beside the list: the flag drawn as it is edited, and under it a rule that serves true to 25% of the tenants on version 4.2.0 or later in production" src="../assets/ui-editor-light.webp">
</picture>

## CLI

`realm client` sends requests to a running server. realm uses the first server
address it finds: `--address`, then `$REALM_ADDRESS`, then `client.address` in
the [config file](server.md#where-realm-finds-its-config).

```bash
realm client list /                  # list the chambers below a path
realm client get /prod/checkout/     # show one chamber as JSON
realm client put /prod/checkout/     # make an empty chamber (fails if it exists)
realm client put /prod/checkout/ -f checkout.json  # create or replace from a file ("-" for stdin)
realm client delete /prod/checkout/  # delete a chamber (the chambers below it are kept)
realm client delete -r /prod/        # delete a chamber and every chamber below it
```

> [!NOTE]
> `realm client put -f` replaces the whole chamber. The file is validated
> first: an unknown field anywhere (a misspelled `schedule`, say) is an error,
> as is a name written twice in one object (a flag key, or a rule's
> `schedule`), as it is for every write to the server.

## HTTP API

The OpenAPI 3.2 document [`sdk/schema/openapi.json`](../../sdk/schema/openapi.json)
describes the API, including its server-sent event streams, and each server
serves it at `/v1/openapi.json`. Every API response links to it with a
`Link: </v1/openapi.json>; rel="describedby"` header.

| Request | Result |
|---|---|
| `GET /v1/chambers/<path>` | Returns the chamber, with the flags that it inherits. |
| `GET /v1/chambers/<path>?inherit=false` | Returns the chamber as stored, with an `ETag`. |
| `GET /v1/chambers/<path>?inherit=layers` | Returns the chamber and each parent chamber its inherited view consults, nearest first, and which chamber serves each flag (`sources`). Also returns the flags that parents seal (`sealedBy`) and the definitions that those seals hide (`hidden`). Needs read access to the chamber only, as for the inherited view: its parents are what it is built from. |
| `GET /v1/chambers/<path>?list=true` | Lists the chambers below the path. |
| `GET /v1/chambers/<path>?watch=true` | Streams the chamber as server-sent events. |
| `GET /v1/chambers/<path>?subtree=true` | Returns the chamber and every chamber below it, each with the flags that it inherits. Refer to [Serve many tenants and locations](flags.md#serve-many-tenants-and-locations). |
| `GET /v1/chambers/<path>?subtree=true&watch=true` | Streams the chambers of the subtree as server-sent events: each chamber, then `synced`, then each change. |
| `POST /v1/chambers/<path>` | Creates or replaces the chamber. |
| `PATCH /v1/chambers/<path>` | Merges the body into the chamber. |
| `DELETE /v1/chambers/<path>` | Deletes the chamber. The chambers below it are kept. |
| `DELETE /v1/chambers/<path>?recursive=true` | Deletes the chamber and every chamber below it in one change, and returns the deleted paths. Refused for `/`. |
| `GET /v1/history/<path>` | Returns the change history of the chamber. |
| `POST /v1/evaluate/<path>` | Evaluates every flag for the context in the body. Returns only the values. |
| `POST /v1/evaluate/<path>?watch=true` | Streams the evaluated values as server-sent events. |
| `GET /healthz` | Returns the health of the server. |
| `GET /readyz` | Returns whether the server should receive traffic. |
| `GET /v1/openapi.json` | Returns the OpenAPI document of the API, which describes every route above and the rest (the catalog, keys, and sign-in). |
| `GET /v1/docs` | Shows the OpenAPI document and the wire schema as a reference page: every operation, with an example `curl` command, and every type. |

**Writes are checked.** The server refuses a write with an unknown field, a
name repeated within an object, a value of the wrong type, or a value outside
the flag's constraints. Send `If-Match` and it also refuses a write based on a
stale read.

**Other languages** can call the evaluation endpoint directly:

```bash
curl -X POST http://localhost:8080/v1/evaluate/prod/web/ \
  -H "Authorization: Bearer $REALM_TOKEN" \
  -H 'Content-Type: application/json' \
  -d '{"key": "user-123", "attributes": {"tenantId": "acme"}}'
```

On storage that tracks revisions (`postgres`, `etcd`, and `boltdb` without a
cache), chamber reads and evaluations carry an `X-Realm-Revision` header, and
each event of a stream carries the same revision as its `id`. It is the
highest storage revision among the chamber and the parents its inherited view
merges, so a write to any of them changes it. A write that leaves a stream's
payload unchanged sends nothing, so a stream's last `id` may be older than the
chamber's revision while describing the same data. The revision names a
version of the chamber but does not order versions: deleting a parent chamber
can lower it.

To prevent lost updates, send `If-Match: <etag>` with a write. If the chamber
changed after you read it, the server returns `412 Precondition Failed`. To make
sure that you do not replace an existing chamber, send `If-None-Match: *`.
