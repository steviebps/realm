---
name: verify-realm
description: Try a change against a running realm server - start one with the UI, drive the CLI, the HTTP API, and the UI in a browser, and keep the commands, outputs, and screenshots as the PR's evidence. Use when "How a change is made" asks to exercise new behavior by hand, when make e2e does not reach it, or when asked to run, launch, or screenshot realm.
---

# Verify a change against a running realm

Tests show that the code does what the tests say. This shows that the
server, the CLI, and the UI do what the change claims, on the build a user
would run. `make e2e` already drives a real server through the paths
`scripts/e2e.sh` lists at its top; use this for what it does not reach.

## 1. Say what you will show

Before starting anything, write one line for each claim of the change: what
you will do, and what you expect to see. Include what must be refused (a
status, an error message, a disabled control), not only what must work. If
the change fixes a bug, the first line is the bug's own steps.

## 2. Start a server

```bash
./scripts/dev-server.sh <dir>          # anyone may read and write
./scripts/dev-server.sh --auth <dir>   # credentials required
```

Run it in the background and wait for its `ready:` line, about a minute:
it builds the UI and the binary from the working tree, so the server shows
the change. It prints its `pid:`, the `binary:`, a `config:` for the CLI,
the `log:`, and with `--auth` an admin key made for this run. It says so
at once when its port (18100) is taken; `--port` moves it.

Give each run a new `<dir>` of your own (in a cloud session, under the
scratchpad): the binary and `server.log` go there, and so should everything
you save. The UI is built in the working tree (`http/realm-ui/dist`), so
run one at a time in a checkout.

Storage is in memory, with inheritance on, and gone when the server stops.
A backend's own behavior, and several servers sharing one, are what
`make test-backends` checks; this script does not start them.

## 3. Drive it

Use the binary the script printed, with its config, and clear the two
variables that would override it, so that the CLI reaches this server and
no other:

```bash
unset REALM_ADDRESS REALM_TOKEN
export REALM_CONFIG=<dir>/client.json
echo '{"rules":{"new-checkout":{"type":"boolean","value":false,"sealed":true}}}' |
  <dir>/realm client put /prod/ -f -
<dir>/realm client get /prod/checkout/ ; echo "exit $?"
```

Over HTTP, `-i` keeps the status, which is evidence. A write is a `POST`
(replace) or a `PATCH` (merge), never a `PUT`:

```bash
curl -si <address>/v1/chambers/prod/checkout/
curl -si -X POST <address>/v1/chambers/prod/checkout/ -d '{"rules":{}}'
curl -si <address>/v1/history/prod/checkout/
curl -s -X POST <address>/v1/evaluate/prod/checkout/ -d '{"key":"user-1"}'
# a stream never ends: curl exits 28 when its time is up
curl -sN --max-time 5 '<address>/v1/chambers/prod/?watch=true' >stream.txt
```

`README.md` shows what a chamber holds, and the server describes every
route at `<address>/v1/docs` (`sdk/schema/openapi.json`).

With `--auth`, send a key: `REALM_TOKEN=<key>` for the CLI,
`-H "Authorization: Bearer <key>"` for curl. Make the keys a claim needs
with the admin key
(`realm client keys create --name … --access … --path …`), and show a key
out of scope being refused.

The UI is at `<address>/ui/`. Drive it in a browser, as a user would: find
things by role and label, and wait for what you are about to read. In a
cloud session Playwright and Chromium are installed (`require('playwright')`
resolves from any directory); elsewhere use the browser tool the session
has. This opens the child of the chamber written above, and waits for the
flag it inherits:

```js
const { chromium } = require('playwright');
(async () => {
  const browser = await chromium.launch();
  const page = await browser.newPage({ viewport: { width: 1280, height: 800 }, deviceScaleFactor: 2 });
  const errors = [];
  page.on('console', (m) => m.type() === 'error' && errors.push(m.text()));
  page.on('pageerror', (e) => errors.push(String(e)));
  await page.goto(process.argv[2] + '/ui/prod/checkout');
  await page.getByText('new-checkout').first().waitFor();
  console.log(await page.locator('main').innerText());
  await page.screenshot({ path: process.argv[3] + '/checkout.png' });
  console.log('console errors:', errors);
  await browser.close();
})();
```

With `--auth` nobody can sign in to the UI (no provider is configured), so
show a UI claim on a server without it.

## 4. Keep the evidence

For each line of step 1, keep the command and the output that shows it: the
response with its status, the CLI's output and exit code, the text the page
showed, a screenshot. A claim about what the server did (who made a change,
which route answered, a failure's reason) is in `server.log`: among its
debug lines, one with `"message":"request"` for each request, with its
`request_id`, `route`, `status`, the `actor` when the request named one,
and the `error` when it failed.

Read each output before calling it shown. A screenshot of the wrong page,
or a 200 whose body says nothing of the claim, shows nothing.

## 5. Stop it

Stop the script you started, by the process ID on its `pid:` line, and no
other server: it stops its own server with it. `<dir>` is kept.

## 6. Report

In the PR's Verification section, for each line of step 1: what you did,
and the line of output that shows it. Then say what you did not exercise,
and why. Send the user the screenshots; a pull request made through the API
cannot hold them.
