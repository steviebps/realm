# Releasing realm

One tag releases everything, at one version:

| Artifact | Where | Published by |
|---|---|---|
| Binaries for Linux, macOS, Windows, and a GitHub release with a changelog | [Releases](https://github.com/steviebps/realm/releases) | GoReleaser (`.goreleaser.yml`) |
| Homebrew cask | `steviebps/homebrew-realm` | GoReleaser |
| Container image (`linux/amd64`, `linux/arm64`), with provenance and an SBOM | `ghcr.io/steviebps/realm` | `docker/build-push-action` |
| TypeScript SDK, with npm provenance | [`@steviebps/realm-sdk`](https://www.npmjs.com/package/@steviebps/realm-sdk) | `npm publish`, once enabled (see [npm](#npm)) |
| The website, for the newest release only | <https://realmflags.com> | Wrangler, once enabled (see [The website](#the-website)) |

The archives and the image (in `/usr/share/doc/realm/`) also carry
`THIRD_PARTY_NOTICES.md`: the licenses of the Go modules and UI packages built
into realm, written by `go run ./scripts/notices` after the UI is built. The
running server serves the UI's part at `/ui/licenses.md`.

Pushing a tag such as `v0.3.0` runs `.github/workflows/release.yml`. It runs
every CI check again on the tagged commit (`ci.yml`), and only if they pass
does it publish the artifacts above, in parallel.

## Versions

realm follows [semantic versioning](https://semver.org). The Go module, the
server, the image, and the npm package share the version, even when only one
of them changed. So a change that breaks any one of them counts as breaking
for all of them.

### Before 1.0

- **Minor** (`v0.3.0`) for new features **and** for changes that can break a
  caller: a stricter API, a changed default, a removed field. List those under
  "Behavior changes" in the release notes.
- **Patch** (`v0.3.1`) for fixes that change nothing callers rely on.

### From 1.0

- **Major** (`v2.0.0`) for any change that can break a caller. That includes:
  - a removed or renamed Go export, or a changed Go signature,
  - a removed or renamed export of the TypeScript SDK,
  - a removed or renamed HTTP endpoint, field, or CLI flag,
  - a write the server used to accept and now refuses,
  - a changed default,
  - storage or config that the new version can no longer read.

  List them under "Breaking changes", each with what to change. Before
  breaking something, deprecate it in a minor release where you can: keep
  it working, mark it (`// Deprecated:` in Go, `@deprecated` in
  TypeScript), and say in the notes what replaces it.
- **Minor** (`v1.1.0`) for new features that leave every existing caller
  working: a new endpoint, option, operator, or field that older SDKs can
  ignore. Changes in behavior that a caller would notice but not break on,
  such as a new metric, go under "Behavior changes".
- **Patch** (`v1.0.1`) for fixes that change nothing callers rely on.

When unsure whether a change breaks a caller, treat it as breaking.

#### Cutting 1.0

`v1.0.0` promises that every later 1.x release keeps working for 1.x
callers. Tag it when the HTTP API, the stored chamber format, the config
file, and both SDKs' exported APIs are what you're willing to keep. Before
tagging it, remove whatever is deprecated rather than carry it through 1.x.
Consider an rc (`v1.0.0-rc.1`) first so users can try it. Nothing in the
pipeline changes for 1.0.

#### Major versions 2 and up

Each artifact handles a new major version differently:

- **Go module.** Go requires a module at major version 2 or higher to end
  its path with `/vN`. Before tagging `v2.0.0`, in one PR:
  - change `go.mod` to `module github.com/steviebps/realm/v2`,
  - rewrite every import in the repo,
  - update the paths in the README, the docs, and `go install` commands.

  Without this, `go get` refuses the tag. Users then switch their imports
  to `.../realm/v2/pkg`. The `v1` path keeps getting `v1.x` tags only if
  you maintain a release branch for it (below).
- **npm.** `@steviebps/realm-sdk@2.0.0` is published as `latest`. Callers on
  `^1` keep getting 1.x, so nothing else is needed.
- **Image.** Releases from 1.0 also tag the image with the major version
  (`ghcr.io/steviebps/realm:2`), and `latest` moves to the new major.
  Deployments that should stay on a major pin `:1`.
- **Homebrew.** The cask follows the newest release, so `brew upgrade`
  moves users to the new major. Put the upgrade steps in the release
  notes.

To ship fixes to an older major after a new one is out, branch from its
last tag (`release/v1` from `v1.4.2`), cherry-pick the fixes, and tag
`v1.4.3` on that branch. The release workflow runs on any version tag.

The workflow compares the tag with the repository's other release tags
(prereleases aside), so an older line's release never takes over what
belongs to the newest one:

| Published | Newest release | Newest of its major (`v1.4.3` after `v2.0.0`) | Older within its major (`v1.4.3` after `v1.5.0`) |
|---|---|---|---|
| GitHub release marked "Latest" | yes | no | no |
| Homebrew cask | updated | not updated | not updated |
| Image tags | `1.2.3`, `1.2`, `1`, `latest` | `1.4.3`, `1.4`, `1` | `1.4.3`, `1.4` |
| npm dist-tag | `latest` | `latest-1` | `backport` |

Users of an older major install it with `npm install @steviebps/realm-sdk@latest-1`,
or `@^1`.

## Cut a release

1. Make sure master is green (the `ci-ok` check) and holds what you want to
   ship.
2. Tag and push:

   ```bash
   git switch master && git pull
   git tag -a v0.3.0 -m "v0.3.0"
   git push origin v0.3.0
   ```

3. Watch the `release` workflow. Once the website is enabled, its job waits
   for you to approve it. When the workflow finishes, check the GitHub release
   notes and edit in the breaking changes (from 1.0) and behavior changes.

## Prereleases

Tag `v0.3.0-rc.1` (any `-suffix`) to try a release first. A prerelease:

- is marked as a prerelease on GitHub,
- does not update the Homebrew cask,
- gets only its own image tag (`0.3.0-rc.1`): not `0.3` or `latest`,
- is not marked as the latest release on GitHub,
- is published to npm under the `next` dist-tag, so `npm install` keeps
  getting the latest release.

Use one before any release that changes the release pipeline itself.

## If a release fails

Each artifact is its own job. If one fails after others succeeded, fix the
cause and re-run the failed jobs from the workflow run. Re-run only the
failed jobs: GoReleaser refuses to replace a file a release already has, and
npm refuses to republish a version. If something wrong shipped, publish a new
patch version instead of moving the tag.

## One-time setup

- **Homebrew tap token.** Create a fine-grained personal access token with
  access to `steviebps/homebrew-realm` only and the **Contents: read and
  write** permission. Save it as the repository secret
  `HOMEBREW_TAP_TOKEN`. Set a calendar reminder for its expiry. The old
  `PUBLISH_TOKEN` secret is no longer used and can be deleted.
- **GHCR.** The image is pushed with the workflow's own token. After the
  first push, set the package's visibility to public in its settings if it
  isn't already.
- **Who can release.** Anyone who can push a version tag can release. To
  limit that to yourself, add a tag ruleset under Settings → Rules →
  Rulesets: target `v*`, restrict creations, updates, and deletions, and put
  only the repository admin role on its bypass list.
- **Required check.** In branch protection for `master`, require the `ci-ok`
  status check. It passes only when every CI job passed.

## npm

The `npm` job is skipped until the repository variable `NPM_PUBLISH` is
`true`, so releases can ship the binaries and the image before the package
is set up on npm. To turn it on:

1. **Publish the first version from your machine.** npm only lets you add a
   trusted publisher to a package that already exists. Use a version that
   can't collide with a future tag, such as `0.0.1`. Pass
   `--provenance=false`: the package's `publishConfig` asks for provenance,
   which npm can only generate in CI.

   ```bash
   cd sdk/typescript && npm ci && npm version 0.0.1 --no-git-tag-version
   npm publish --access public --provenance=false
   git checkout package.json package-lock.json
   ```

2. **Add the trusted publisher, shortly before the next tag.** On
   npmjs.com, open the package's **Settings**:
   - Under **Trusted publishing**, choose GitHub Actions: organization or
     user `steviebps`, repository `realm`, workflow filename `release.yml`,
     no environment. Under **Allowed actions**, check **Allow `npm
     publish`** and leave **Allow `npm dist-tag`** unchecked. npm marks
     the first "Not recommended": without it, the workflow could only
     stage each version for a maintainer to approve on npmjs.com, and the
     release workflow publishes directly so that one tag releases
     everything. It sets the dist-tag (`latest` or `next`) as it
     publishes, so it never runs `npm dist-tag`.
   - Under **Publishing access**, choose "Require two-factor authentication
     and disallow tokens", then **Update Package Settings**. The trusted
     publisher still works: it authenticates with OIDC, not a token.

   A new trusted publisher expires if it doesn't publish within two days,
   so add it when you are about to release. If it lapses, delete it and
   add a new one.

3. **Enable the job.** Under Settings → Secrets and variables → Actions →
   Variables, add the repository variable `NPM_PUBLISH` with the value
   `true`.

Releases then need no npm token. Versions released while the job was
skipped are not on npm; the next tag publishes the SDK at that tag's
version.

## The website

The `website` job builds `site/` from the tag and publishes it at
<https://realmflags.com>, so its guides describe the newest release, not
`master`. A correction to a guide reaches the site with the next release. The
job is skipped until the repository variable `WEBSITE_PUBLISH` is `true`. To
turn it on:

1. Add `realmflags.com` to a Cloudflare account, and use Cloudflare's name
   servers for it.
2. In Cloudflare, make an account API token from the **Edit Cloudflare
   Workers** template, limited to that account and domain.
3. In this repository, under Settings → Environments, create `website`:
   - Add yourself as a required reviewer. Leave self-review allowed, or you
     can't approve your own release.
   - Don't let administrators bypass its rules.
   - Under deployment branches and tags, choose the selected ones, and add a
     tag rule for `v*`.
   - Add the secrets `CLOUDFLARE_API_TOKEN` and `CLOUDFLARE_ACCOUNT_ID` here,
     not to the repository: a workflow on any pushed branch can read the
     repository's secrets.
4. Under Settings → Secrets and variables → Actions → Variables, add
   `WEBSITE_PUBLISH` with the value `true`.

The next release publishes the site. `site/wrangler.jsonc` names the Worker
and the domain, and Wrangler creates both.
