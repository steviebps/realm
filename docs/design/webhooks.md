# Webhooks: telling a website to refresh

Status: built ([#141](https://github.com/steviebps/realm/issues/141)):
`webhooks/`, and the notes in `http/write.go`. To set one up, follow
[Refresh cached pages](../guide/cached-pages.md).

A website that caches the pages it builds from flag values keeps showing the
old value after someone changes a flag, or after a scheduled rule starts or
ends. An SDK keeps the website's flags current, but nothing tells its page
cache that a page is out of date. The two cases differ in who knows:

- **Nobody knows ahead that someone will change a flag.** realm must tell the
  website. A **webhook** does: realm calls a URL when the values at some paths
  may have changed, and the website purges the pages it built from them.
- **The website's SDK already knows when a schedule starts or ends.** It holds
  the rules. So [the SDK says when](#schedules), and the website lets the page
  expire then. realm calls nobody.

## Goals

- Every change a webhook covers reaches its URL, even when the website, or
  realm, is down when the change is made.
- Scheduled rules refresh pages on time, even while realm is down.
- A burst of edits costs the website one call, not one per edit.
- A website that is down costs realm little, however long it stays down.
- An install without webhooks pays nothing.

## Non-goals

- **Sending what changed.** A call names paths. The website already has the
  values, through its SDK.
- **One call per change.** Changes to one path merge while they wait.
- **Webhooks managed through the API or the UI.** They live in the server's
  config (see [Security](#security)).

## One change, from save to refresh

A website caches pages for tenant `a`. Its webhook covers
`/prod/tenants/a/`.

1. Someone changes a flag at `/prod/tenants/a/loc-7/`. realm saves the
   chamber and, with it, a **note** that this path needs a refresh.
2. The **sender**, one of realm's replicas, sees the note. It waits until two
   seconds pass without another, so that the edits of one burst share a call.
3. The sender calls the website with the path.
4. The website purges its pages for that path and below, and answers `204`.
5. The sender deletes the note. After any other answer, or none, it keeps
   the note and calls again later.

## Configuration

```json
"server": {
  "webhooks": [
    {
      "name": "site",
      "url": "https://www.example.com/api/realm",
      "paths": ["/prod/tenants/"],
      "secret": "${REALM_SITE_WEBHOOK_SECRET}"
    }
  ]
}
```

| Setting | Meaning |
|---|---|
| `name` | Names the webhook in storage, logs, and metrics: up to 64 lowercase letters, digits, and `-`; unique. |
| `url` | Where realm calls: `https` or `http`. It may be a reference, for a URL that holds a token. |
| `paths` | The chamber paths the website uses. 1 to 500, and none below another. |
| `secret` | Signs the calls. It must be a reference ([Supplying secrets](auth.md#supplying-secrets)), and no two webhooks may share one. |
| `fallbackSecrets` | Optional. Secrets that also sign each call, for [rotation](#rotating-the-secret). References only. |

`realm generate webhook-secret` prints a secret: `whsec_`, then 32 random
bytes in base64. That is the format of
[Standard Webhooks](#signature), not realm's own `realm_…`, so that its
libraries accept it as it is. The server refuses to start with a webhook that
breaks any of these rules.

A new webhook covers the changes made from then on. **Purge the website once**
when every replica runs with it: a replica on the older config leaves no notes.

## What a webhook hears

A webhook hears every change that can alter a value at or below one of its
paths:

| The change | Webhook on `/prod/tenants/a/` | Path sent |
|---|---|---|
| At or below the webhook's path: `/prod/tenants/a/loc-7/` | Hears it | `/prod/tenants/a/loc-7/` |
| Above it, which its chambers inherit: `/prod/` | Hears it | `/prod/tenants/a/` |
| Beside it: `/prod/tenants/b/` | Does not | |

This is what a [subtree watch](subtree.md#watching-a-subtree) at the
webhook's path would be woken by. A change above the webhook's path is sent as
the webhook's path, so a website only ever gets paths within the ones it was
configured with.

- With `inheritable: false`, a write above the webhook's path alters nothing
  below, so only a recursive delete above it counts.
- realm does not work out whether a value really changed. A write that a
  nearer chamber overrides still causes a call, and a purge that wasn't
  needed.

## The call

```http
POST /api/realm HTTP/1.1
Content-Type: application/json
User-Agent: realm-webhooks
webhook-id: msg_Zk3vQ0p8…
webhook-timestamp: 1794147602
webhook-signature: v1,K5oZfzN95Z9UVu1EsfQmfVNQhnkZ2pj9o9NDN/H/pI4=

{"type":"chambers.changed","timestamp":"2026-11-08T14:20:00Z","data":{"paths":["/prod/tenants/a/loc-7/"]}}
```

- **`data.paths`**: values **at or below** each path may have changed. Paths
  are canonical and sorted, and none is below another. A call holds at most
  500; the rest follow in the next call.
- **`timestamp`**: when realm saved the newest of the changes.
- **`type`**: `chambers.changed`. A receiver answers `2xx` to a type it does
  not know, which a newer server may send.

There is nothing else in it: no flag keys, no values, and nothing about who
made the change.

### Signature

Calls follow the
[Standard Webhooks](https://github.com/standard-webhooks/standard-webhooks/blob/main/spec/standard-webhooks.md)
specification, so a website can check them with an existing library rather
than code of its own. The signature is the base64 HMAC-SHA256 of
`<webhook-id>.<webhook-timestamp>.<body>`. `webhook-timestamp` is the time of
the attempt, so that receivers can refuse an old call sent again.

`webhook-id` is derived from the notes the call carries, and which of them
had [settled](#sending). A retry of the same notes has the same id. A retry
that has picked up another change has a new one, and so does the second call
for a note that was first sent before it settled, so a receiver that skips ids
it has seen never skips a change.

### Rotating the secret

Each call carries one signature for `secret` and one for each fallback
secret, and a receiver accepts any that matches:

1. Make the new secret `secret`, and move the old one to `fallbackSecrets`.
2. Give the website the new secret.
3. Remove the old one from `fallbackSecrets`.

## Notes

A note is one entry in realm's storage for each webhook and changed path:

```text
/_realm/webhooks/notes/<name>/<path>/   {"id": "<random>", "time": "…"}
```

`chamberWriter.Write` puts it in the same `storage.Update` as the chamber and
its history. On Postgres, etcd, and boltdb they land together or not at all.
The other backends apply an update's entries one at a time, so there the note
goes first: a crash between the two costs a needless purge, where the other
order would leave a page out of date. The sender can then come across a note
whose chamber is not saved yet. It reads notes there with `storage.Update`,
whose lock on the note is free only once the write is done. On `s3`, `gcs`, and
`bigcache` that lock is the process's own, so it does not cover a second server
that runs during a restart.

A second change of the same path **replaces** the note, with a new id. Notes
therefore never outnumber the paths that have changed, and realm can keep
them for as long as a website is down. There is no queue to grow, and no age
at which realm gives up.

A change above a webhook's paths leaves one note too, for the changed path.
The sender works out from it [which of the webhook's paths to
send](#what-a-webhook-hears). A note for each of them would not fit in one
etcd transaction once a webhook lists more than about a hundred.

A recursive delete leaves one note, for the path it was asked to delete: the
website purges everything below it.

The key holds the path as it is, not escaped into one name: the `file`
backend keeps each part of a key as a file name, of 255 bytes at most, so it
would refuse the note of a long path whose chamber it can store.

### A change that lands during a call

The sender deletes a note only if it still has the id the call carried,
checked and deleted in one `storage.Update`:

1. A change to `/prod/tenants/a/` leaves note #1. The call fails.
2. The sender calls again, for note #1.
3. During that call, another change replaces note #1 with note #2.
4. The website answers `204`.
5. The sender finds note #2 where note #1 was, and keeps it.
6. The sender calls again, for note #2.

Deleting by path alone would drop note #2 at step 5. The website may have
rebuilt the page before the second change, and nothing would tell it to
purge again.

**The write must list the note's key among the keys its `Update` reads**, not
only return an op for it. On a backend that is neither `Transactional` nor a
`Locker` (`s3`, `gcs`, `bigcache`), `Update` locks only the keys it was given.
A write that leaves the note's key out can replace the note between the
sender's check and its delete, and the delete then removes the new note.

| When the change lands | What happens |
|---|---|
| While the sender waits to retry | The next call covers it. |
| During a call that succeeds | Its note stays, and another call follows. |
| During a call that fails | The next call covers it. |
| On another path | It has a note of its own, and the next call names both. |

## Sending

One sender works at a time, and it makes one call at a time for each webhook.
Webhooks don't wait for each other.

**When.** A note is *settled* once it has gone two seconds without being
replaced. The sender calls once every note a webhook has is settled, so that
a burst of edits to many paths is one call, or ten seconds after it first saw
the oldest, so that a script writing without pause cannot hold a refresh back.
A call carries the notes that are settled or ten seconds old. The sender
deletes only settled ones: one that was sent sooner is sent again once it
settles. A call can carry more notes than etcd changes in one transaction, so
the sender deletes them in batches.

**Waking up.** On `Watchable` storage the change feed reports each note,
whichever replica wrote it; on other storage the write wakes the sender
itself. The feed only ever wakes the sender. It lists the notes afresh
whenever it may not know every path that changed (after a change to `/`, which
means the feed may have missed some, after many changes at once, or after a
read that failed), whenever a replica becomes the sender, and every 5 minutes.
The last finds what nothing
reported: a change saved by a server that was stopping while the next one ran
already, on storage that only one should use, or during a fault of the change
feed.

**Answers.** A `2xx` within 15 seconds is a success. Anything else is a
failure, a redirect included: realm does not follow one.

**Retries.** After a failure, the sender waits about 5 seconds, then doubles
the wait up to 5 minutes, with jitter. It honors `Retry-After` up to 5
minutes, as the SDKs do. A new change does not cut the wait short, or frequent
edits would hammer a website that is already struggling. A website that comes
back therefore hears from realm within about 5 minutes.

A `410` is retried like any other failure. The webhook is in the config, so
the operator removes it there.

### One sender

On storage that several replicas share (`postgres`, `etcd`), the replicas
elect the sender with a lease, `/_realm/webhooks/sender/`:

- The sender renews the lease every 10 seconds, and starts no call once it
  has failed to for 20.
- Another replica takes over once it has seen the lease go unrenewed for 30
  seconds by its own clock. No replica compares its clock with another's.
- A server that shuts down releases the lease, so the next one starts at once.

A lease cannot rule out two senders for a moment: a paused process can wake
and finish a call after losing it. That is harmless. The website purges twice,
and the id check keeps either sender from deleting a note it did not send.

On other storage realm runs as one replica, which is always the sender and
keeps no lease.

## Schedules

When a rule's `schedule` starts or ends, values change with no write, and no
call. The SDKs that evaluate locally, the Go SDK and the `ServerClient`, tell
the application how long its values hold:

| SDK | Call | When no change is scheduled |
|---|---|---|
| TypeScript | `realm.pin(context).validUntil()` | `undefined` |
| Go | `rlm.ValidUntil(ctx)` | the zero `time.Time` |

1. At 1:00, the website builds a page. The SDK says its values hold until
   5:00, when a rule starts.
2. The website caches the page until 5:00.
3. The first visit after 5:00 finds no page, and builds one with the new value.

**What it returns.** The next time a schedule starts or ends in the chamber
that the context gets, parents' flags included. Evaluation streams re-send at
the same time (`nextScheduleChange` in `pkg/chamber.go`). Paused rules don't
count, since they are never evaluated.

**It covers the whole chamber**, not only the flags the page reads or the
rules that match its context. A page may therefore expire when none of its
values change, and be rebuilt as it was. A page that expires at the time it
was given never outlives a value it shows.

**The time comes before the values.** Suppose a page read its flags just
before 5:00, and asked for the time just after. It would hold the old values
and be told that nothing else is scheduled, so it would keep them.

- `pin` notes when it was called, and `validUntil` looks for the next change
  after that, so any later order is safe. This is why `validUntil` exists only
  there, and not on the `ServerClient`.
- In Go, pin a chamber to the context, and call `ValidUntil` before reading
  flags. A context pins a chamber but no time, since a long-lived one must
  still see schedules start and end.

If the time passes while the page is being built, the page expires at once,
which is a needless rebuild and not a stale page.

**While there is no chamber for the context**, before the SDK's first load
say, flags read as their fallbacks, and no call comes when the SDK does load.
The time returned is then the present, so a page built then expires at once.
Cached for the maximum age, it would outlast the outage of realm that the
website started in.

**Values can change sooner.** Someone may edit a flag, or the schedule itself.
That is a write, so the webhook calls, and the rebuilt page gets the new time.
`validUntil` does not replace the webhook.

**One clock.** The website's host judges when a rule starts, and when the page
expires. No clock of realm's is involved.

**Browsers are not told.** The `BrowserClient`, the evaluation endpoint, and
`ServerClient.initialState` do not carry the time. It would tell every visitor
that something is about to change, where
[evaluation](evaluation.md) reveals values and not rules. Browsers get the new
values on their stream at the time, as now.

Recurring schedules ([#140](https://github.com/steviebps/realm/issues/140))
will change how the next time is computed, now in both SDKs.

## What the website must do

**Have the new value before it rebuilds.** This is the one way a refresh can
fail without anyone noticing: the call arrives, the website purges, and the
next request rebuilds the page from an SDK that does not have the change yet.
The old value is cached again, and nothing calls a second time. Other
webhooks have the same race: Shopify's
[reached Next.js sites](https://github.com/vercel/commerce/issues/1239)
before its API served the change, and Sanity's Next.js helper sleeps three
seconds before it lets the site revalidate.

- **Use streaming**, the default in both SDKs. A change usually arrives well
  within the two seconds realm waits before it calls. With polling it can take
  15 minutes, so webhooks do not suit a website that polls.
- **Give cached pages a maximum age** as well. While a website's stream is
  down, its SDK can miss the two seconds. A maximum age bounds how long a page
  built then can last.

**Let each page expire when its values do.** Use the sooner of the page's
maximum age and `validUntil`, as `realmLife` does in the
[guide](../guide/cached-pages.md). Tried against Next.js 16.5,
this has traps, which the guide covers:

- **Keep flag values out of the build.** `next build` saves the values that
  the prerendered pages read in the route's fallback page as well. When a page
  is purged or expires, Next.js answers the next visitor from that fallback,
  without checking the saved values' tags or age: the visitor sees the value
  from the build. Without `partialPrefetching`, every visitor does. The guide
  doesn't start the SDK in a build, so `validUntil` is the present, the page
  expires at once, and nothing is saved.
- **Put the cached component inside `<Suspense>`.** Next.js does not
  prerender what expires within five minutes. In a build without flag values
  that is every such component. Without `<Suspense>`, `next build` fails, and a
  page that a webhook drops within five minutes of a schedule's start or end
  answers `500` until it has passed.
- **Shorten `expire`, not only `revalidate`.** After `revalidate` alone, the
  first visitor still gets the old page while a new one is built.
- **Never go below one second.** The time may have passed since the SDK was
  asked, which would make the age zero or negative. A page built in the last
  second before a change therefore shows the old value for up to a second
  after it.
- **Keep `stale` short.** It is how long a visitor's browser may reuse a page
  as they follow links, and no purge reaches it. Next.js uses 30 seconds at the
  least, and 5 minutes unless told.
- **Mind a CDN in front.** Next.js sends a prerendered page's whole lifetime
  as `s-maxage`, however much of it is left. A CDN can then keep the page for
  up to that long again. A website that sets its own headers can send
  `validUntil` as `Expires`, which is a time and not an age.

**Purge after what realm cannot announce:**

- **A deployment**, if the build saves flag values. A change made after the
  build and before the deployment is announced to the website still deployed,
  which answers `2xx`. The new one starts with the old value, and nothing
  calls it.
- **A change of the webhook's `name`, `url`, or `paths`.** While servers with
  the old config and the new one run side by side, either may be the sender.
  The old one calls the old `url`, and deletes notes of paths that only the
  new config lists. Notes belong to a webhook's name, so those left under an
  old name are never sent. A server that becomes the sender logs a warning
  with how many such notes there are.
- **A restored backup.** It changes values without a write through realm.

**Purge every instance's cache.** A load balancer hands the call to one
instance. In Next.js, for example, revalidation is local to the instance that
runs it unless the instances share a cache handler.

**Purge at or below each path.** With cache tags, tag each page with the
chamber path it asks for and every path above it. One tag then purges a whole
subtree. With a path template, that is the template with every value filled
in, not the chamber the context got (`chamberPath`): a page that got a parent's
values, because its own chamber did not exist, would otherwise miss the call
when someone creates that chamber. A Next.js route handler:

```ts
import { revalidateTag } from 'next/cache';
import { Webhook } from 'standardwebhooks';

const webhook = new Webhook(process.env.REALM_WEBHOOK_SECRET!);

export async function POST(request: Request) {
  const body = await request.text(); // the exact bytes realm signed
  let message: { type: string; data: { paths: string[] } };
  try {
    message = webhook.verify(body, Object.fromEntries(request.headers)) as typeof message;
  } catch {
    return new Response(null, { status: 401 });
  }
  if (message.type === 'chambers.changed') {
    for (const path of message.data.paths) {
      // expire: 0, or the next visitor still gets the old page
      revalidateTag(`realm:${path}`, { expire: 0 });
    }
  }
  return new Response(null, { status: 204 });
}
```

**Answer once the purge is done.** realm deletes the note on a `2xx`, so a
website that answers first and then fails to purge is not called again.
Purging twice must do no harm, since realm may repeat a call.

## Security

- **Who chooses the URL.** Only someone who edits the server's config, who
  controls the server anyway. realm therefore allows private addresses, where
  a website often is. A URL set through the API would let any admin make realm
  call hosts inside its network, which is why flag platforms that offer that
  must refuse private addresses, as Unleash does.
- **What an expiry reveals.** A page that expires at 5:00, by its
  `Cache-Control` or `Expires` header, hints that something changes then. A
  short maximum age hides the time until it is that close.
- **What a call reveals.** Chamber paths. Use `https` where paths are
  sensitive: the signature proves who sent a call and does not hide it.
- **What a forged note can do.** Someone who can write realm's storage can
  cause purges that weren't needed, and nothing more.
- **What realm logs.** The webhook's name, how many paths a call held, and why
  it failed. Never the URL or its host, either of which may hold a token, nor
  the website's own words, which may repeat it.

## Watching it work

| Metric | Holds |
|---|---|
| `realm.webhook.calls` | Calls made, by `webhook` and `outcome` (`ok`, `refused`, `unreachable`). |
| `realm.webhook.pending.age` | Seconds since the sender first saw the oldest note a webhook still has. It grows while a website cannot be reached. |

Each call that succeeds is logged. Failures are logged as the SDKs log theirs:
the first, the recovery, and repeats at most every 5 minutes. A webhook that
fails does not fail `/readyz`: the server can still serve flags. For the same
reason, a panic of the storage under the sender does not end the server. It is
one more failure, logged with its stack and tried again. As after any other, the
sender keeps the lease, so a replica that alone fails holds the calls up until
it recovers or stops.

## What it costs

- **Without webhooks**, nothing: no lease, no notes, no reads.
- **Each write** reads and writes one more small entry for each webhook that
  hears it. On etcd, each counts toward `--max-txn-ops` (128 by default).
- **The lease** is one small write every 10 seconds, and each other replica
  reads it as often. On Postgres and etcd it advances the storage revision, so
  revisions skip numbers more often. etcd keeps every version until it is
  compacted, about 1.3 MB of renewals a day.
- **Listing the notes**, for each webhook every 5 minutes, is one range read on
  Postgres and etcd. On S3 and GCS it is one listing, and a read of each note
  that waits, or two of a new one. A server that becomes the sender lists the
  notes of all webhooks once more, for the warning.
- **Schedules** cost the server nothing.

## Why it is built this way

**Notes, rather than the change feed.** The issue proposed sending from the
feed that drives the broker. A `Watch` reports only what is committed after
it is called, so a change made while no sender runs would never be sent. A
note saved with the change cannot be missed. This is the transactional outbox
pattern, with one entry per path instead of one per event.

**Retrying until it works.** Other flag platforms give up early. LaunchDarkly
[retries once](https://launchdarkly.com/docs/home/infrastructure/webhooks) and
says that delivery is not guaranteed. Unleash 8.4 retries once. A page that
missed its refresh stays out of date until something else purges it, so realm
keeps trying. It can afford to, because notes merge.

**An expiry, rather than a call, for schedules.** realm first called at each
start and end too. For that, the sender had to read every chamber the
webhooks hear, keep each one that has a schedule, and store how far it had
got, only to announce what the website's SDK knew. A call can also come late,
or not at all while realm is down. Content systems take the time from the
content: TYPO3 [computes a page's cache
lifetime](https://api.typo3.org/main/classes/TYPO3-CMS-Frontend-Cache-CacheLifetimeCalculator.html)
from the next start or end time of the records on it, and Drupal gives a page
the [lowest maximum
age](https://www.drupal.org/docs/drupal-apis/cache-api/cache-max-age) of its
parts.

What this gives up:

- The website must ask for the time wherever it caches. Where it forgets, the
  page stays old until its maximum age. The same is true of a forgotten tag
  and the webhook, so one helper can set both.
- A cache that cannot expire one page at its own time, or a site that rebuilds
  only when called, needs a short maximum age or a timer of its own. Drupal's
  own page cache is such a cache: it ignores the maximum age.

Keeping the calls as a second way would cover both, and hide a missing
`validUntil` until the day a call is late.

**A lease, rather than every replica calling.** Repeated calls are harmless,
so replicas could race, with a random delay to thin them out. But a website
that is down would then get every replica's retries. Client-go's
[leader election](https://pkg.go.dev/k8s.io/client-go/tools/leaderelection)
judges a lease the same way, by the local clock, and gives the same warning
that two leaders can overlap.

**No revision in the call.** A website could wait until its SDK's
`revision()` reached the call's. But a view's revision can go down after a
delete ([ARCHITECTURE.md](../ARCHITECTURE.md)), and some storage tracks none.
The website would need a timeout anyway. A field can be added later without
breaking a receiver.

## Build order

Each step is a pull request that starts from its failing tests.

1. **Calls after writes.**
   - Contract: `webhooks` in `sdk/schema/openapi.json`, the message in
     `realm.schema.json` and `sdk/typescript/src/types.ts`, and the reference
     page's renderer (`sdk/schema/docs`), which refuses a document member it
     does not know.
   - Code: a `webhooks/` package (notes, lease, sender, signature), the note
     in `http/write.go`, `server.webhooks` in `cmd/config.go`, and
     `realm generate webhook-secret`.
   - Tests: a change that lands during a call, on every backend; a sender that
     dies before, during, and after a call, on the shared backends; bursts,
     retries, and the lease on `testing/synctest`'s clock; a real call in
     `make e2e`, checked with the `standardwebhooks` library.
2. **Calls at schedule bounds**, including one that passes while no server is
   running. Step 5 removed them.
3. **A receiver guide**, [Refresh cached pages](../guide/cached-pages.md),
   from [What the website must do](#what-the-website-must-do).
4. **`validUntil`** in both SDKs.
   - Contract: `sdk/conformance/evaluation.json` gains the next change of a
     chamber at a given time, which both SDKs must agree on: starts, ends,
     several flags, paused rules, a bound at that very time, and none left.
   - Tests: a bound that passes between the pin and a read; a path template,
     where contexts get chambers with different schedules; and Go's reads,
     which must stay free of allocations.
5. **No calls at schedule bounds.** Remove what step 2 added, and add
   `validUntil`, `<Suspense>`, and the CDN's trap to the guide, run against a
   real Next.js website.

No release had webhooks before step 5, so it breaks no install. A server that
ran an unreleased build keeps one small unused entry,
`/_realm/webhooks/schedules/`.
