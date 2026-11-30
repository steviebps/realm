---
name: release
description: Decide whether master is worth releasing, pick the version, tag it, watch the release workflow, and write the release notes. Pushing the tag publishes binaries, the Homebrew cask, the GHCR image, and the npm SDK, none of which can be taken back.
disable-model-invocation: true
argument-hint: "[version, e.g. v0.9.0 — optional]"
---

# Release realm

`docs/RELEASING.md` is the source of truth; read it if anything below seems
out of date. One tag `vX.Y.Z` releases everything in lockstep through
`.github/workflows/release.yml`.

## 1. Is it worth releasing?

```bash
git fetch --tags origin
last=$(git tag --sort=-v:refname | grep -E '^v[0-9]+\.[0-9]+\.[0-9]+$' | head -1)
git log --oneline --no-merges "$last"..origin/master
git diff --stat "$last"..origin/master
```

Read each non-merge commit (`git show --stat`) and its PR body (`gh pr view`).
Worth releasing: any fix, security fix, feature, or behavior change a user
would notice. Not worth it on its own: only docs, tests, CI, or refactors
with no visible change. If not worth it, say why and stop.

## 2. Is master green?

```bash
gh api repos/steviebps/realm/commits/$(git rev-parse origin/master)/check-runs \
  -q '.check_runs[] | [.name,.conclusion] | @tsv'
```

`ci-ok` must be `success` on master's head. If it is missing, pending, or
failing, stop and report.

## 3. Pick the version

Follow "Versions" in `docs/RELEASING.md`. The Go module, server, image, and
npm package share one version, so a break in any of them is a break for the
release.

- **Before 1.0:** use **minor** for any new feature **or** anything that can
  break a caller (a stricter write, a changed default, a removed field, a
  dropped build mode). Use **patch** only for fixes nothing relies on.
- **From 1.0:**
  - **Major** for anything that can break a caller: a removed or renamed Go
    or TypeScript export, a changed signature, endpoint, field, or CLI
    flag, a write that is now refused, a changed default, or storage or
    config the new version can't read.
  - **Minor** for features every existing caller survives.
  - **Patch** for fixes.
  - When unsure, treat the change as breaking.

If a commit would force a major version, stop and tell the user which commit
and why. Don't tag a major on your own judgment: they may prefer to revert,
deprecate first, or batch more breaks into it. Also check the following:

- **`v1.0.0`:** confirm with the user that the HTTP API, the stored format,
  the config, and both SDKs' APIs are what they're willing to keep. Suggest
  an rc first.
- **`v2.0.0` or later:** `go.mod` must already read
  `module github.com/steviebps/realm/vN`, with every import rewritten. If it
  doesn't, stop: `go get` would refuse the tag. Point the user to "Major
  versions 2 and up" in `docs/RELEASING.md`.
- **A tag on an older major's release branch** (such as `release/v1`): it
  would move npm's `latest`, the image's `latest`, and the Homebrew cask back
  to that line. Stop and plan that with the user before tagging.

If the user passed a version, use it, but say so if it disagrees with these
rules.

**Prerelease first?** Check whether the release pipeline changed since the
last tag:

```bash
git diff --stat "$last"..origin/master -- .github .goreleaser.yml Dockerfile sdk/typescript/package.json
```

If anything changed, tag `vX.Y.Z-rc.1` first, and tag the release only after
the rc succeeds.

## 4. Smoke the commit you will tag

For changes that touch the server or evaluation, build the commit and drive
it, as CLAUDE.md asks. Use a detached checkout, then return to the branch you
were on.

- Run `realm server --dev --port <free port>`.
- Write a chamber with `POST /v1/chambers/<path>`, not PUT.
- Read it back, call `POST /v1/evaluate/<path>`, and run `realm client get`.
- Exercise each behavior change in the release.

Stop the server when you're done.

## 5. Draft the notes before tagging

Write them to the scratchpad with these sections, in this order, leaving out
any that are empty:

- `## Breaking changes` (major releases only): each break, and what a
  caller must change. For `v2.0.0` and later, include the new Go import path
  and any upgrade steps for stored data or config.
- `## New`: features, and measured performance gains with their numbers.
- `## Security`: what leaked or was exposed, to whom, and since when. Include
  what operators should do about it, such as rotating a secret.
- `## Behavior changes`: grouped under **Server**, **Go SDK**,
  **TypeScript SDK**, and **UI**. Say what callers now see, what they saw
  before, and whether stored data still reads.

Link docs at the tag (`blob/vX.Y.Z/...`). Keep consumer and company names
out of the notes (realm is open source).

## 6. Tag and push (needs the user's go-ahead in this conversation)

Confirm the version and commit with the user unless they already asked for
this release. Then tag the exact commit that CI checked:

```bash
git tag -a vX.Y.Z -m "vX.Y.Z" <master head sha>
git push origin vX.Y.Z
```

Never move or delete a pushed tag. If something wrong shipped, release a new
patch.

## 7. Watch the workflow

```bash
id=$(gh run list --workflow release.yml --branch vX.Y.Z --limit 1 --json databaseId -q '.[0].databaseId')
gh run watch "$id" --exit-status --interval 30
```

Run this in the background; it takes about 10 minutes. If a job fails, fix
the cause and re-run **only the failed jobs** (`gh run rerun "$id" --failed`).
GoReleaser and npm refuse to publish the same version twice.

## 8. Verify and finish the notes

```bash
gh release view vX.Y.Z --json url,assets -q '.url, (.assets|length)'
npm view @steviebps/realm-sdk dist-tags --json
docker manifest inspect ghcr.io/steviebps/realm:X.Y.Z >/dev/null && echo image-ok
```

Put your draft above GoReleaser's `## Changelog`:

```bash
gh release view vX.Y.Z --json body -q .body > changelog.md
cat notes.md <(echo) changelog.md > full.md
gh release edit vX.Y.Z --notes-file full.md
```

Report the release URL, what was published where, and anything operators
must act on.
