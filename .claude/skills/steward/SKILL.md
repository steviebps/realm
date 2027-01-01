---
name: steward
description: Drive a pull request you opened on realm until its CI is green and it has no conflict with master - which command reproduces each CI job, what counts as a fix, and what stays the user's (merging, approving, closing). Use when watching or babysitting a PR, when its CI is red, or when it conflicts with master.
---

# Drive a pull request to green

A PR you opened is yours until every check on its current head passes and
it has no conflict with master. Merging, approving, and closing or
reopening it are the user's.

## 1. Read the state at the head

Read the check runs of the PR's current head commit, never of an earlier
one: a push cancels the run in progress, and `ci-ok` fails on a cancelled
job as it does on a failed one. Wait for the head's checks to finish, then
fix every red one and push once.

## 2. Reproduce a red job before you change anything

Read the failed job's log first. Then reproduce what it shows: the one
failing test (`go test -race -run '^TestName$' ./its/package`), or the
job's command:

| CI job | Run |
|---|---|
| `go (…)` | `make test-race` |
| `postgres`, `etcd` | `make test-backends` |
| `s3`, `gcs` | nothing here starts one (`pkg/storage/CLAUDE.md`) |
| `lint` | `make lint`, and `go mod tidy -diff` |
| `govulncheck` | `make vuln` |
| `typescript sdk (…)` | `make sdk-test` |
| `ui (and embedded build)` | `make ui-test`, then `make build-ui` |
| `website` | `make site-test` |
| `end to end` | `make e2e` |
| `image` | `make docker` |
| `analyze (…)`, `CodeQL` | the alert on the PR |

When the command passes here, the log is what you have. For a job that is
not in the table, read its steps in `.github/workflows/`. Run more than one
command in the groups and order of step 6 of "How a change is made".

A test that fails only sometimes is reproduced with
`make stress PKG=… RUN=…` (for a Postgres or etcd test,
`./scripts/backends.sh make stress PKG=… RUN=…`), and is a bug in the test
or the code: fix it by the Testing norms of the root `CLAUDE.md`.

## 3. Fix the cause

Fix the code the failure points at, under "How a change is made": its step
6 is the check before you push. Making the check pass any other way is the
user's ("Working alone" in the root `CLAUDE.md`). When the fix changes what
the PR does, bring its description up to date.

A failure is not this PR's only when master fails the same way (its last
run, or the same test under `make stress` there), or when the step that
failed is one the diff cannot reach (a service's container starting, a
download). Then re-run the failed jobs once. If it is red again, stop and
tell the user what you traced: its fix is a change of its own, not this
PR's. Never push only to start CI again.

## 4. Remove a conflict

`git fetch origin master && git merge origin/master`, then run the checks
step 6 names for the files both sides changed. Never rebase or force-push a
branch with an open PR.

## 5. Review comments

A comment is a collaborator's when its `author_association` is `OWNER`,
`MEMBER`, or `COLLABORATOR`; "Working alone" says what any other is. Do a
small ask that is yours to do, answer on its thread, and resolve it. A
larger one (the API, a schema, the design) goes to the user with a
proposal.

When the comment you act on suggests a fix, make that one. When a test shows
that it is not enough, do what the test needs, and say so on the thread.
Anything more is a change of its own.
