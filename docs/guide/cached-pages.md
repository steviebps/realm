# Refresh cached pages

A website that caches the pages it builds from flags keeps showing the old
value after the flag's value changes. That happens in two ways, and each has
its own fix:

- **Someone changes a flag.** Nobody knows that ahead, so realm tells your
  website with a **webhook**: it calls when the values at some chamber paths
  may have changed, and your website drops the pages it built from them.
- **A scheduled rule starts or ends.** The SDK knows when, so your website
  asks it and lets the page expire then. realm makes no call for this.

The example is a Next.js 16 website with a page for each tenant and location,
which picks each page's chamber with a
[path template](flags.md#serve-many-tenants-and-locations). The steps are the
same for any website with a cache.

## Set it up

1. Make a secret. realm signs its calls with it, and your website checks them.
   Give it to both as `REALM_WEBHOOK_SECRET`:

   ```bash
   realm generate webhook-secret
   ```

2. Add the webhook to the server's config, with the chamber paths your website
   reads. The secret must be a reference, as here:

   ```json
   "server": {
     "webhooks": [
       {
         "name": "site",
         "url": "https://www.example.com/api/realm",
         "paths": ["/prod/tenants/"],
         "secret": "${REALM_WEBHOOK_SECRET}"
       }
     ]
   }
   ```

3. Turn on Next.js's `'use cache'`, and connect the website to realm:

   ```ts
   // next.config.ts
   import type { NextConfig } from 'next';

   const config: NextConfig = {
     cacheComponents: true, // turns on 'use cache'
     partialPrefetching: true, // without it, visitors can get values that the build saved
   };
   export default config;
   ```

   ```ts
   // app/realm.ts
   import { ServerClient } from '@steviebps/realm-sdk';

   export const realm = new ServerClient({
     address: process.env.REALM_ADDRESS!,
     token: process.env.REALM_TOKEN, // a read key, if the server has auth
     pathTemplate: '/prod/tenants/{tenantId}/{locationId}/',
   });

   // not in `next build`, which must not save flag values
   if (process.env.NEXT_PHASE !== 'phase-production-build') {
     await realm.start().catch(() => {}); // on failure, it retries; getters return fallbacks meanwhile
   }
   ```

   Next.js 16.5 can show a value that `next build` saved long after your
   website dropped the page. So the SDK doesn't start in the build: until it
   does, `validUntil` is the present, and Next.js doesn't save what expires so
   soon.

4. Tag each cached page with the chamber path it reads and every path above
   it, so that a call for any of them drops the page. Let the page expire when
   the next schedule starts or ends, if that is before its usual maximum age:

   ```ts
   // app/realm-cache.ts
   export function realmTags(path: string): string[] {
     const names = path.split('/').slice(0, -1); // path ends with a slash
     return names.map((_, i) => `realm:${names.slice(0, i + 1).join('/')}/`);
   }

   // the lifetime of Next.js's 'hours', or until validUntil if that is sooner
   export function realmLife(validUntil: Date | undefined) {
     // at least a second, as validUntil may have passed since you asked
     const left = validUntil ? Math.max(1, Math.floor((validUntil.getTime() - Date.now()) / 1000)) : Infinity;
     // stale: how long a visitor's browser may reuse the page, 30 at the least
     return { stale: 30, revalidate: Math.min(3600, left), expire: Math.min(86400, left) };
   }
   ```

   ```tsx
   // app/banner.tsx
   import { cacheLife, cacheTag } from 'next/cache';
   import { realm } from './realm';
   import { realmLife, realmTags } from './realm-cache';

   export async function Banner({ tenantId, locationId }: { tenantId: string; locationId: string }) {
     'use cache';
     const flags = realm.pin({ attributes: { tenantId, locationId } });
     cacheLife(realmLife(flags.validUntil()));
     cacheTag(...realmTags(`/prod/tenants/${tenantId}/${locationId}/`));
     return <p>{flags.string('banner', '')}</p>;
   }
   ```

   Fill in the whole path, as here, even when the tenant or location has no
   chamber of its own. Don't use `chamberPath(context)`: it returns the
   chamber the page got its values from, so the page would miss the call when
   someone creates a nearer one.

   Render the component inside `<Suspense>`, as in
   `<Suspense><Banner tenantId={…} locationId={…} /></Suspense>`. Next.js does
   not prerender what expires within five minutes. In the build every banner
   does, so without `<Suspense>`, `next build` fails.

5. Handle the call. Check its signature, drop the pages, then answer `2xx`.
   realm's calls follow the
   [Standard Webhooks](https://www.standardwebhooks.com/) specification, which
   has libraries for many languages. For this one, run
   `npm install standardwebhooks`:

   ```ts
   // app/api/realm/route.ts
   import { revalidateTag } from 'next/cache';
   import { Webhook } from 'standardwebhooks';
   import type { WebhookMessage } from '@steviebps/realm-sdk';

   const webhook = new Webhook(process.env.REALM_WEBHOOK_SECRET!);

   export async function POST(request: Request) {
     const body = await request.text(); // the exact bytes realm signed
     let message: WebhookMessage;
     try {
       message = webhook.verify(body, Object.fromEntries(request.headers)) as WebhookMessage;
     } catch {
       return new Response(null, { status: 401 });
     }
     if (message.type === 'chambers.changed') {
       for (const path of message.data.paths) {
         // without expire: 0, the next visitor still gets the old page
         revalidateTag(`realm:${path}`, { expire: 0 });
       }
     }
     return new Response(null, { status: 204 });
   }
   ```

6. Deploy the website, restart every realm server with the new config, and
   then clear the website's cache. realm calls only about changes made after
   that.

7. Try it: open a page, change its flag in the UI, wait five seconds, and
   reload. The page shows the new value.

## Keep pages current

For pages to stay current, your website must:

- **Keep its SDK streaming**, the default. realm waits two seconds after a
  change before it calls, so that the SDK has the new value first. An SDK that
  polls may not have it for minutes, and the page would be rebuilt with the old
  value.
- **Give cached pages a maximum age** too, as `realmLife` does here.
  It corrects a page that was built while the SDK was disconnected from realm.
- **Clear its cache when a change could have passed it by:**
  - After every deployment, if your build saves flag values (the one above
    doesn't). When someone changes a flag between the build and the
    deployment, realm calls the website that is still deployed, and the new
    one starts with the old value.
  - After you change a webhook's `name`, `url`, or `paths`, once every realm
    server runs the new config. Changes made meanwhile may be announced as the
    old config says, or not at all.
  - After you restore realm's storage from a backup, which makes no call.

  In Next.js, call a route handler of the website's own that checks a secret
  and runs `revalidateTag('realm:/prod/tenants/', { expire: 0 })`, once for
  each of the webhook's `paths`.
- **Drop the page from every instance's cache.** A call reaches one instance.
  If each instance of your website has a cache of its own, share the cache or
  pass the call on. For Next.js, refer to its
  [cache handlers](https://nextjs.org/docs/app/api-reference/config/next-config-js/cacheHandlers).
- **Drop the page from a CDN** too, if one caches your pages, and limit how
  long it keeps them. Next.js tells a CDN the page's whole lifetime, however
  little of it is left, so a CDN can keep a page past the start or end of a
  schedule.
- **Answer `2xx` only once the pages are dropped.** After any other answer,
  or none within 15 seconds, realm calls again until your website answers
  `2xx`, at most about 5 minutes apart. It may also repeat a call that worked,
  which must do no harm.

A page that is already open in a browser doesn't change by itself. Next.js also
reuses a page for up to 30 seconds when a visitor follows links on the website,
whatever the webhook dropped. For values that must change in front of the
visitor, use the [`BrowserClient`](../../sdk/typescript/README.md).

## When a page stays old

If a page stays old after a schedule starts or ends, check that it uses
`validUntil` (in Go, `ValidUntil`, called
[before you read the flags](go-sdk.md#cache-what-you-build-from-flags)).

If a page stays old after someone changes a flag, look at the server's log for
`webhook call`. It has a line for each call that worked, and says when your
website could not be reached or answered something other than `2xx`. When there
is no such line, the change was outside the webhook's `paths`, or `logLevel`
hides `info` lines. With several servers, one of them makes the calls, so look
in every server's log. For how realm sends calls, and how to replace the
secret, refer to
[docs/design/webhooks.md](../design/webhooks.md).
