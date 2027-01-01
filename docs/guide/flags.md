# Write flags

How to say who gets which value: the parts of a flag, the rules that target it,
and which chamber to put it in. The web UI writes flags for you; the examples
show the JSON behind them, which the CLI and the API take.

## Concepts

| Term | Meaning |
|---|---|
| **Chamber** | A namespace of flags at a path, for example `/prod/checkout/`. In JSON, `rules` maps each flag key to its flag. When the server's [`inheritable`](server.md#server-settings) setting is on, a chamber inherits the flags of its parent chambers. A path has at most 10 levels (`/prod/checkout/` has two) and 512 bytes, slashes included, and is UTF-8 text without whitespace, control characters, or `..`. |
| **Flag** | A `type` (`boolean`, `number`, `string`, or `custom`, which holds any JSON), a default `value` of that type (not `null`), and an ordered list of `targeting` rules. A flag with `"sealed": true` cannot be overridden by the chambers below its chamber. While a flag's targeting is turned off, its rules are kept in `pausedTargeting` instead. |
| **Targeting rule** | A `value`, with optional `clauses`, `rollout`, `schedule`, and `id`. All clauses must match, so a rule without clauses matches every context. |
| **Clause** | `{ "attribute", "op", "values" }`. A clause on an attribute that is not set never matches. |
| **Rollout** | `{ "percentage", "bucketBy", "seed" }`. Limits a rule to a sticky percentage of the matching contexts. |
| **Schedule** | `{ "start", "end" }`, RFC 3339 times with an offset, such as `{ "start": "2026-11-27T00:00:00-05:00" }`. Either may be left out, but not both. Limits a rule to one window that never repeats, from `start` until `end` (excluded), by the clock of the host that evaluates the flag. |
| **Evaluation context** | A `key` and a set of attributes that describe the subject of a request. |

## How realm evaluates a flag

realm goes through the targeting rules in order, and returns the value of the
first one that applies: all its clauses match, the context is in its rollout,
and the time is inside its schedule. If none applies, realm returns the default
`value` of the flag.

## Example flag

```json
{
  "rules": {
    "new-checkout": {
      "type": "boolean",
      "value": false,
      "targeting": [
        {
          "id": "pilot-locations",
          "clauses": [
            { "attribute": "environment", "op": "in", "values": ["prod"] },
            { "attribute": "locationId", "op": "in", "values": ["loc-123", "loc-456"] }
          ],
          "value": true
        },
        {
          "id": "gradual",
          "clauses": [{ "attribute": "version", "op": "semverGte", "values": ["v2.0.0"] }],
          "value": true,
          "rollout": { "percentage": 20, "bucketBy": "locationId" }
        }
      ]
    }
  }
}
```

In this example:

- Production contexts at `loc-123` and `loc-456` get `true`.
- 20% of the locations that run `v2.0.0` or later get `true`.
- All other contexts get `false`.

## Operators

| Operator | Matches when the attribute… |
|---|---|
| `in` | is equal to one of the values |
| `notIn` | is set and is not equal to any of the values |
| `startsWith` | starts with one of the values (for example, a build SHA prefix) |
| `semverGte` | is a semver version greater than or equal to the value (one value only) |
| `semverLte` | is a semver version less than or equal to the value (one value only) |

Refer to [docs/design/targeting.md](../design/targeting.md) for the full model.

## Rollouts

A rollout limits a rule to a percentage of the contexts that match it. A hash
of one attribute, `bucketBy`, decides which: the same context gets the same
answer each time, and raising the percentage keeps those already in.

`bucketBy` is `key` by default. To roll out to a full group at once, bucket on a
larger attribute, for example `locationId`. A context without the bucketing
attribute is never in a rollout, so give visitors who aren't signed in a
random visitor ID as their key; the TypeScript SDK keeps one in a cookie (see
[Visitors who aren't signed in](../design/targeting.md#visitors-who-arent-signed-in)).

## Descriptions and allowed values

A flag can say what it is for, who owns it, and whether it is `temporary` or
`permanent`, and can restrict the values it takes with `constraints`, a subset
of JSON Schema:

```json
"orders.holdHours": {
  "type": "number",
  "value": 24,
  "description": "How long an online order is held before its stock is released",
  "owner": "ordering",
  "lifecycle": "permanent",
  "constraints": { "minimum": 1, "maximum": 72, "multipleOf": 1 }
}
```

The server refuses a write whose default or targeting rule values (paused
too) fall outside a flag's constraints. With
[`inheritable`](server.md#server-settings), a flag's constraints also bind the
chambers below:

- A child chamber can tighten them but not loosen them.
- Changing them is refused while a chamber below serves a value they would
  refuse. A value that a [seal](#sealed-flags) hides is checked when the flag
  is unsealed.

Without `inheritable`, they bind their own chamber only. The supported keywords
are `type`, `enum`, `minimum`, `maximum`, `multipleOf`, `minLength`,
`maxLength`, `properties`, `required`, `additionalProperties`, and `items`;
refer to [docs/design/constraints.md](../design/constraints.md).

## Sealed flags

With `inheritable`, the nearest chamber that defines a flag wins, so anyone
who can write a child chamber can replace a parent's flag. To stop that, seal
the flag in the parent:

```json
{
  "rules": {
    "entitlement.onlineOrders": {
      "type": "boolean",
      "value": false,
      "sealed": true,
      "targeting": [
        { "clauses": [{ "attribute": "tenantId", "op": "in", "values": ["t-42"] }], "value": true }
      ]
    }
  }
}
```

- Every chamber below the parent serves the parent's definition. If several
  parents seal the flag, the farthest one wins.
- A write to a chamber below it that adds the flag, or changes the chamber's
  definition of it, fails with `400 Bad Request`. The error names the chamber
  that seals the flag. Admins get the same error.
- A definition saved below the parent before the seal is not served. It stays
  in its chamber until someone deletes it, and writes that leave it unchanged
  still succeed. `?inherit=layers` lists these definitions under `hidden`.
- To change the flag, edit it in the chamber that seals it, or unseal it there.
- Unsealing the flag, leaving it out of its chamber, or deleting that chamber
  serves the definitions the seal hid. If one breaks the `constraints` of a
  chamber above it, the write fails with `400 Bad Request`, naming it. Remove
  that definition first, or loosen the constraints in the same write.
- Without `inheritable`, `sealed` is stored but has no effect.

## Turning targeting off

To pull a feature in the middle of a rollout without losing the rollout, turn
the flag's targeting off. Its rules move from `targeting` to
`pausedTargeting`, and every context gets the default `value`:

```json
{
  "rules": {
    "checkout.newFlow": {
      "type": "boolean",
      "value": false,
      "pausedTargeting": [
        { "id": "pilots", "clauses": [{ "attribute": "locationId", "op": "in", "values": ["loc-123"] }], "value": true },
        { "id": "gradual", "value": true, "rollout": { "percentage": 25, "bucketBy": "locationId" } }
      ]
    }
  }
}
```

- To turn targeting back on, move the rules back to `targeting`. Rollouts are
  deterministic, so the same contexts get the feature again.
- In the web UI, use **Pause targeting** and **Resume targeting** in the menu
  beside the flag, or **Turn targeting off** in the flag editor. You can still
  edit the rules while targeting is off.
- SDKs that predate `pausedTargeting` ignore it. They see no `targeting`, so
  they serve the default too.
- A write with rules in both `targeting` and `pausedTargeting` fails with
  `400 Bad Request`.
- Turning targeting off changes only this chamber's definition. Chambers below
  it that override the flag still serve their own definitions. To turn the
  flag off everywhere below, seal it as well.

## Release flags and kill switches

Set your fallback to the safe state. The SDKs return it whenever they have no
value from realm: before the first load succeeds (for example, when realm is
unreachable as your service starts), and when the flag is missing or has
another type. For a release flag, the safe state is usually off, the code path
that is already in production.

A kill switch turns off a feature that is already live. Name it so that
`false` keeps the feature running (`search.disabled`, say). Make `false` its
default value and your fallback, and seal it in `/prod/` so no tenant's
chamber can override it. To pull the feature, set its `value` to `true` in
`/prod/`. Browser apps whose chambers inherit from `/prod/` receive its value
too; to keep a switch from them, seal it in a chamber that only your services
inherit from.

While realm is unreachable, a service that restarts gets the fallback, and so
runs a feature that you have pulled. To make that rare, refer to
[Services that restart during an outage](production.md#services-that-restart-during-an-outage).

## Serve many tenants and locations

A service that serves many tenants can keep one chamber per tenant and per
location, and read them all with one client. A layout that works well:

```text
/prod/                          release flags, kill switches, entitlements (rules on tenantId, locationId)
├── regions/<region>/           regulated values
└── tenants/<tenantId>/         tenant defaults
    └── <locationId>/           location overrides
```

Use one chamber per location, not one targeting rule per location. In a shared
chamber, every edit contends on one ETag (an edit made in the UI, or sent with
`If-Match`, fails with `412` if someone else saved first), and the change
history keeps only the last 200 edits of a chamber, so the edits of one location
push out the history of the others. Separate chambers also let you scope an API
key to one tenant. Flags that decide for many tenants at once, such as a release
or an entitlement, belong in `/prod/` as targeting rules on `tenantId` or
`locationId`. Chambers under `regions/` are not parents of the tenants'
chambers, so a service that needs them reads them with a second client.

To read every tenant's and location's chamber, give the SDK a path template
instead of a path. The SDK reads (or watches) every chamber below the
template's root, here `/prod/tenants/`, and picks the chamber for each
request from its attributes:

```go
rlm, err := realm.NewRealm(
	realm.WithHttpClient(c),
	realm.WithPathTemplate("/prod/tenants/{tenantId}/{locationId}/"),
)
// …
ctx := rlm.NewContextWithEvaluation(r.Context(), realm.EvaluationContext{
	Key:        userID,
	Attributes: map[string]string{"tenantId": tenantID, "locationId": locationID},
})
enabled, _ := rlm.Bool(ctx, "new-checkout", false)
log.Printf("flags from %s", rlm.ChamberPath(ctx)) // for example /prod/tenants/t-42/loc-7/
```

```ts
const realm = new ServerClient({
  address: 'https://realm.example.com',
  token: process.env.REALM_TOKEN, // a read key for /prod/tenants/
  pathTemplate: '/prod/tenants/{tenantId}/{locationId}/',
});
await realm.start().catch(() => {}); // on failure, it retries; getters return fallbacks meanwhile
realm.bool('new-checkout', { key: userId, attributes: { tenantId, locationId } }, false);
```

- **The deepest existing chamber wins.** A request gets the chamber of the
  deepest path that exists: a location without a chamber gets its tenant's,
  and a tenant without one gets the view of `/prod/tenants/` (which inherits
  `/prod/`). So you create a chamber only for a location that needs its own
  values. A missing or mistyped attribute falls back the same way, without
  an error: `ChamberPath(ctx)` in Go and `chamberPath(context)` in TypeScript
  return the path that a request got.
- **Every chamber inherits as usual**, so a location's chamber holds the
  flags of its tenant, of `/prod/`, and of `/`, and sealed flags stay sealed.
- **Size cap.** The server refuses a subtree with more than
  `maxSubtreeChambers` paths below its root (default 10,000; refer to
  [Server settings](server.md#server-settings)) with `413`. The SDK then keeps
  the chambers it has and retries. Raise the cap, or use a template with a
  deeper root.
- **On `s3` and `gcs`,** the server reads each chamber on its own, 50 at a time,
  and must finish within its 10-second request timeout. That allows about 10,000
  chambers when the bucket answers in 30 ms, and about 4,000 when it takes
  100 ms.
- The SDK's API key needs read access to the template's root.

For the HTTP API and the rules for templates, refer to
[docs/design/subtree.md](../design/subtree.md).

## What does not belong in realm

- **Secrets.** Every SDK that reads a chamber gets all of its flags, the web
  UI shows them, and the change history keeps them. Keep passwords, tokens,
  and keys in a secret manager.
- **Records that a database must constrain or join on**, such as the list of
  a tenant's locations or the data that other tables refer to. realm has no
  foreign keys, unique constraints, or queries across chambers. Keep those
  records in your database, and use realm for the flags that change how your
  service treats them.
