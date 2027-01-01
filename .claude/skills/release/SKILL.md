---
name: release
description: Decide whether master is worth releasing, pick the version, tag it, watch the release workflow, and write the release notes. Pushing the tag publishes binaries, the Homebrew cask, the GHCR image, and the npm SDK, none of which can be taken back.
disable-model-invocation: true
argument-hint: "[version, e.g. v0.9.0 — optional]"
---

# Release realm

Read `docs/RELEASING.md` first. It holds the rules: versions, prereleases,
and what to do when a release fails. This skill holds the commands and the
points where you must stop and ask the user.

## 1. Is it worth releasing?

```bash
git fetch --tags origin
last=$(git tag --sort=-v:refname | grep -E '^v[0-9]+\.[0-9]+\.[0-9]+$' | head -1)
git log --no-merges --stat "$last"..origin/master
gh pr list --state merged --base master --limit 100 \
  --search "merged:>=$(git log -1 --format=%cI "$last")" --json number,title,body
```

It's worth a release if the commits include any fix, security fix, feature,
or behavior change that a user would notice, or a correction to what the
website shows, which reaches it only with a release: `site/`, `docs/guide/`,
the TypeScript SDK's README, and the README's "Quick start" and "Install".
Corrections alone make a patch. Other docs, rewording that corrects nothing,
tests, CI, or invisible refactors alone are not worth a release. If it isn't
worth one, say why and stop.

## 2. Is master green?

```bash
gh api "repos/steviebps/realm/commits/$(git rev-parse origin/master)/check-runs?check_name=ci-ok" \
  -q '.check_runs[] | .conclusion'
```

The result must be `success`. If it's missing, pending, or failing, stop and
report it. Don't rerun locally what this check covers: it includes the
end-to-end job (`scripts/e2e.sh`).

## 3. Pick the version

Classify each change by "Versions" in `docs/RELEASING.md`. If the user passed
a version, use it, but say so if it disagrees. Stop and ask the user before
any of these:

- **A major version.** Name each breaking commit and say why it breaks a
  caller. The user may prefer to revert it, deprecate first, or batch more
  breaks into the release. Never tag a major on your own judgment.
- **`v1.0.0`.** Confirm what it freezes (see "Cutting 1.0"), and suggest an
  rc first.
- **`v2.0.0` or later.** `go.mod` must already read
  `module github.com/steviebps/realm/vN`. If it doesn't, stop: `go get`
  would refuse the tag.
- **A release of an older line** (a fix for 1.x after 2.0). The user picks
  the release branch. Run every step against that branch's head instead of
  `origin/master`. The workflow keeps `latest` on the newest release (see
  the table under "Major versions 2 and up").

Tag an rc first ("Prereleases") if the release pipeline changed. This exits
non-zero when it did:

```bash
git diff --quiet "$last"..origin/master -- .github .goreleaser.yml Dockerfile sdk/typescript/package.json
```

## 4. Check this release's changes

Check out the commit you will tag (detached, so you can return to your
branch afterwards), build it, and start `realm server --dev --port <free
port>`. Exercise each behavior change and fix in the release by hand. Chamber
writes are `POST /v1/chambers/<path>`; evaluation is
`POST /v1/evaluate/<path>`. Stop the server when you're done.

## 5. Draft the notes before tagging

Write them to the scratchpad with these sections, in this order. Leave out
any section that would be empty.

- `## Breaking changes` (majors only): each break, and what a caller must
  change. From v2, include the new Go import path and any upgrade steps.
- `## New`: features, and measured performance gains with their numbers.
- `## Security`: what was exposed, to whom, and since when, plus what
  operators should do about it (such as rotating a secret).
- `## Behavior changes`: grouped under **Server**, **Go SDK**,
  **TypeScript SDK**, and **UI**. Say what callers see now, what they saw
  before, and whether stored data still reads.
- `## Documentation`: each statement that was wrong, and what is true.

Link docs at the tag (`blob/vX.Y.Z/...`). Keep consumer and company names
out of the notes.

## 6. Tag and push (needs the user's go-ahead in this conversation)

Confirm the version and commit with the user unless they already asked for
this release. Then tag the exact commit that CI checked:

```bash
git tag -a vX.Y.Z -m "vX.Y.Z" <master head sha>
git push origin vX.Y.Z
```

## 7. Watch the workflow

Run this in the background. It takes about 10 minutes, and ends when every
job has finished or only the website's job is left, waiting for approval
(`gh run watch` would not end then).

```bash
id=$(gh run list --workflow release.yml --branch vX.Y.Z --limit 1 --json databaseId -q '.[0].databaseId')
until gh run view "$id" --json status,jobs -q '.status == "completed" or
  ([.jobs[] | select(.status != "completed")] | length > 0 and all(.status == "waiting"))' | grep -qx true
do sleep 30; done
gh run view "$id" --json url,jobs -q '.url, (.jobs[] | "\(.name): \(.status) \(.conclusion)")'
```

If the `website` job is `waiting`, give the user the run's URL and ask them
to approve it. Never approve it yourself: the approval is there so that only
they can publish the site. Go on with step 8 meanwhile. If the job is
`skipped`, the website is not enabled, or this is not the newest release.

If a job fails, follow "If a release fails". Rerun with
`gh run rerun "$id" --failed`.

## 8. Verify and finish the notes

```bash
gh release view vX.Y.Z --json url,assets,body > release.json
jq -r '.url, (.assets|length)' release.json
npm view @steviebps/realm-sdk dist-tags --json
docker manifest inspect ghcr.io/steviebps/realm:X.Y.Z >/dev/null && echo image-ok
gh release edit vX.Y.Z --notes "$(cat notes.md; echo; jq -r .body release.json)"
```

The last command puts your notes above GoReleaser's `## Changelog`. Once the
`website` job has succeeded, check that the site answers:

```bash
curl -fsS -o /dev/null https://realmflags.com/ && echo website-ok
```

Report the release URL, what was published where, whether the website still
waits for the user's approval, and anything operators must act on.
